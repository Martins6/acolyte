// Package bridge is the authenticated HTTP/SSE API between the OpenCode plugin
// and the Go sidecar. It binds loopback only and requires a per-start bearer
// token on every route.
package bridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/martins6/acolyte/internal/delivery"
	"github.com/martins6/acolyte/internal/plugin"
	"github.com/martins6/acolyte/internal/presence"
)

// ServerConfig configures a bridge Server.
type workspaceContextKey struct{}

// WorkspaceFromContext returns the calling workspace forwarded by the plugin.
func WorkspaceFromContext(ctx context.Context) string {
	v, _ := ctx.Value(workspaceContextKey{}).(string)
	return v
}

type ServerConfig struct {
	Registry     *plugin.Registry
	Hub          *EventHub
	Token        string
	Version      string
	Workspace    string
	MaxBodyBytes int64
	Deliveries   *delivery.Store
	Presence     *presence.Store
	Reply        ReplyService
	Now          func() time.Time
}

// ReplyService prepares and sends user-authored replies to deliveries.
type ReplyService interface {
	PrepareReply(ctx context.Context, deliveryID string) (map[string]any, error)
	SendReply(ctx context.Context, req delivery.ReplyRequest) (map[string]any, error)
}

// Server serves the bridge HTTP API.
type Server struct {
	cfg ServerConfig
	hub *EventHub
	mux *http.ServeMux
}

// NewServer validates config and builds the bridge handler.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Registry == nil {
		return nil, errors.New("bridge: registry is required")
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("bridge: token is required")
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = plugin.DefaultMaxBodyBytes
	}
	hub := cfg.Hub
	if hub == nil {
		hub = NewEventHub(128)
	}
	s := &Server{cfg: cfg, hub: hub, mux: http.NewServeMux()}
	s.routes()
	return s, nil
}

// Handler returns the authenticated HTTP handler.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
		if workspace := strings.TrimSpace(r.Header.Get("X-Acolyte-Workspace")); workspace != "" {
			r = r.WithContext(context.WithValue(r.Context(), workspaceContextKey{}, workspace))
		}
		s.mux.ServeHTTP(w, r)
	})
}

// Hub exposes the server event hub (used by the sidecar to publish events).
func (s *Server) Hub() *EventHub {
	return s.hub
}

func (s *Server) authorized(r *http.Request) bool {
	header := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	got := strings.TrimPrefix(header, prefix)
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.Token)) == 1
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /v1/catalog", s.handleCatalog)
	s.mux.HandleFunc("POST /v1/tools/{name}", s.handleTool)
	s.mux.HandleFunc("POST /v1/commands/{name}", s.handleCommand)
	s.mux.HandleFunc("GET /v1/events", s.handleEvents)
	s.mux.HandleFunc("POST /v1/deliveries", s.handleDeliveryAdd)
	s.mux.HandleFunc("POST /v1/deliveries/list", s.handleDeliveryList)
	s.mux.HandleFunc("POST /v1/deliveries/mark-read", s.handleDeliveryMarkRead)
	s.mux.HandleFunc("POST /v1/deliveries/prepare-reply", s.handleDeliveryPrepareReply)
	s.mux.HandleFunc("POST /v1/deliveries/reply", s.handleDeliveryReply)
	s.mux.HandleFunc("POST /v1/presence/register", s.handlePresenceRegister)
	s.mux.HandleFunc("POST /v1/presence/heartbeat", s.handlePresenceHeartbeat)
	s.mux.HandleFunc("POST /v1/presence/unregister", s.handlePresenceUnregister)
	s.mux.HandleFunc("POST /v1/presence/list", s.handlePresenceList)
	s.mux.HandleFunc("POST /v1/notify/claim", s.handleNotifyClaim)
	s.mux.HandleFunc("POST /v1/notify/result", s.handleNotifyResult)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"version":   s.cfg.Version,
		"protocol":  plugin.BridgeProtocolVersion,
		"workspace": s.cfg.Workspace,
	})
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.cfg.Registry.Catalog())
}

func (s *Server) handleTool(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	result, err := s.cfg.Registry.CallTool(r.Context(), name, body)
	if err != nil {
		writeHandlerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	result, err := s.cfg.Registry.CallCommand(r.Context(), name, body)
	if err != nil {
		writeHandlerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) readBody(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	limited := http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("request body exceeds %d bytes", s.cfg.MaxBodyBytes))
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "body_read_failed", "could not read request body")
		return nil, false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return json.RawMessage(`{}`), true
	}
	if !json.Valid(raw) {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body is not valid JSON")
		return nil, false
	}
	return json.RawMessage(raw), true
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	var since uint64
	if raw := r.URL.Query().Get("since"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_since", "since must be a non-negative integer revision")
			return
		}
		since = parsed
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "stream_unsupported", "response writer cannot stream")
		return
	}
	replay, ch, cancel := s.hub.Subscribe(since)
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	for _, ev := range replay {
		if err := writeEvent(w, ev); err != nil {
			return
		}
	}
	flusher.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := writeEvent(w, ev); err != nil {
				return
			}
			flusher.Flush()
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeEvent(w io.Writer, ev Event) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Revision, ev.Type, payload)
	return err
}

func writeHandlerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, plugin.ErrToolNotFound), errors.Is(err, plugin.ErrCommandNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, plugin.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "handler_error", err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
