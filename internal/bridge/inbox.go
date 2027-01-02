package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/martins6/acolyte/internal/delivery"
	"github.com/martins6/acolyte/internal/presence"
)

func (s *Server) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) requireDelivery(w http.ResponseWriter) (*delivery.Store, bool) {
	if s.cfg.Deliveries == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "delivery store is not configured")
		return nil, false
	}
	return s.cfg.Deliveries, true
}

func (s *Server) requirePresence(w http.ResponseWriter) (*presence.Store, bool) {
	if s.cfg.Presence == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "presence store is not configured")
		return nil, false
	}
	return s.cfg.Presence, true
}

func (s *Server) handleDeliveryAdd(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requireDelivery(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req delivery.Delivery
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	d, created, err := store.Add(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	if created {
		s.hub.Publish("inbox.updated", map[string]any{"deliveryId": d.ID, "revision": d.Revision})
	}
	writeJSON(w, http.StatusOK, map[string]any{"delivery": d, "created": created})
}

func (s *Server) handleDeliveryList(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requireDelivery(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
		Agent     string `json:"agent"`
		After     int64  `json:"after"`
		Limit     int    `json:"limit"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	list, rev, err := store.List(delivery.ListFilter{
		Workspace: req.Workspace,
		Agent:     req.Agent,
		After:     req.After,
		Limit:     req.Limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if list == nil {
		list = []delivery.Delivery{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": list, "revision": rev})
}

func (s *Server) handleDeliveryMarkRead(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requireDelivery(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		ID       string `json:"id"`
		ClientID string `json:"clientId"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ID == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", "id is required")
		return
	}
	now := s.now()
	if err := store.MarkRead(req.ID, now); err != nil {
		if errors.Is(err, delivery.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if req.ClientID != "" {
		_ = store.RecordAck(req.ID, req.ClientID, "read", "", now)
	}
	s.hub.Publish("inbox.updated", map[string]any{"deliveryId": req.ID, "read": true})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) requireReply(w http.ResponseWriter) (ReplyService, bool) {
	if s.cfg.Reply == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "reply service is not configured")
		return nil, false
	}
	return s.cfg.Reply, true
}

func replyErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, delivery.ErrNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, delivery.ErrInvalidReply):
		return http.StatusBadRequest, "invalid_input"
	default:
		return http.StatusBadGateway, "reply_failed"
	}
}

func (s *Server) handleDeliveryPrepareReply(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.requireReply(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ID == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", "id is required")
		return
	}
	result, err := svc.PrepareReply(r.Context(), req.ID)
	if err != nil {
		status, code := replyErrorStatus(err)
		writeError(w, status, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeliveryReply(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.requireReply(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req delivery.ReplyRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	result, err := svc.SendReply(r.Context(), req)
	if err != nil {
		status, code := replyErrorStatus(err)
		writeError(w, status, code, err.Error())
		return
	}
	s.hub.Publish("inbox.updated", map[string]any{"deliveryId": req.DeliveryID, "read": true, "reply": true})
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handlePresenceRegister(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePresence(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var client presence.Client
	if err := json.Unmarshal(body, &client); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	now := s.now()
	if err := store.Register(client, now); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	s.hub.Publish("presence.updated", map[string]any{"clientId": client.ClientID})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "lastSeen": now})
}

func (s *Server) handlePresenceHeartbeat(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePresence(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		ClientID        string         `json:"clientId"`
		InstallID       string         `json:"installId"`
		IncarnationID   string         `json:"incarnationId"`
		Surface         string         `json:"surface"`
		Server          string         `json:"server"`
		Location        string         `json:"location"`
		Workspace       string         `json:"workspace"`
		Focused         *bool          `json:"focused"`
		Hidden          *bool          `json:"hidden"`
		Minimized       *bool          `json:"minimized"`
		ActiveSessionID *string        `json:"activeSessionId"`
		Capabilities    map[string]any `json:"capabilities"`
		Visible         *bool          `json:"visible"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ClientID == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", "clientId is required")
		return
	}
	now := s.now()
	var present bool
	var err error
	partial := req.Focused != nil || req.Hidden != nil || req.Minimized != nil || req.ActiveSessionID != nil ||
		req.Location != "" || req.Workspace != "" || req.Surface != "" || req.Server != "" || req.Visible != nil
	if partial {
		var client presence.Client
		var found bool
		var getErr error
		if req.InstallID != "" || req.IncarnationID != "" {
			client, found, getErr = store.GetByKey(presence.RowKey(presence.Client{
				ClientID:      req.ClientID,
				InstallID:     req.InstallID,
				IncarnationID: req.IncarnationID,
				Surface:       req.Surface,
				Server:        req.Server,
				Location:      req.Location,
			}))
		} else {
			client, found, getErr = store.Get(req.ClientID)
		}
		if getErr != nil {
			writeError(w, http.StatusInternalServerError, "store_error", getErr.Error())
			return
		}
		if !found {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "present": false})
			return
		}
		if req.Surface != "" {
			client.Surface = req.Surface
		}
		if req.Server != "" {
			client.Server = req.Server
		}
		if req.Location != "" {
			client.Location = req.Location
		}
		if req.Workspace != "" {
			client.Workspace = req.Workspace
		}
		if req.Focused != nil {
			client.Focused = *req.Focused
		}
		if req.Hidden != nil {
			client.Hidden = *req.Hidden
		}
		if req.Minimized != nil {
			client.Minimized = *req.Minimized
		}
		if req.ActiveSessionID != nil {
			client.ActiveSessionID = *req.ActiveSessionID
		}
		if req.Visible != nil {
			client.Hidden = !*req.Visible
		}
		if req.Capabilities != nil {
			client.Capabilities = req.Capabilities
		}
		client.LastSeen = now
		present, err = store.UpdateFields(client, now)
	} else {
		present, err = store.Heartbeat(req.ClientID, now)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if present {
		s.hub.Publish("presence.updated", map[string]any{"clientId": req.ClientID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "present": present})
}

func (s *Server) handlePresenceUnregister(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePresence(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		ClientID string `json:"clientId"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ClientID == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", "clientId is required")
		return
	}
	if err := store.Unregister(req.ClientID); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	s.hub.Publish("presence.updated", map[string]any{"clientId": req.ClientID, "removed": true})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePresenceList(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePresence(w)
	if !ok {
		return
	}
	clients, err := store.List(s.now())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if clients == nil {
		clients = []presence.Client{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"clients": clients})
}

func (s *Server) handleNotifyClaim(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requireDelivery(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		ID           string `json:"id"`
		ClientID     string `json:"clientId"`
		LeaseSeconds int    `json:"leaseSeconds"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ID == "" || req.ClientID == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", "id and clientId are required")
		return
	}
	lease := req.LeaseSeconds
	if lease <= 0 || lease > 300 {
		lease = 30
	}
	now := s.now()
	if err := store.Claim(req.ID, req.ClientID, now.Add(time.Duration(lease)*time.Second), now); err != nil {
		if errors.Is(err, delivery.ErrClaimed) {
			writeError(w, http.StatusConflict, "already_claimed", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "leaseUntil": now.Add(time.Duration(lease) * time.Second)})
}

func (s *Server) handleNotifyResult(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requireDelivery(w)
	if !ok {
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		ID       string `json:"id"`
		ClientID string `json:"clientId"`
		Result   string `json:"result"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ID == "" || req.ClientID == "" || req.Result == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", "id, clientId and result are required")
		return
	}
	now := s.now()
	if err := store.ClaimResult(req.ID, req.ClientID, req.Result, req.Reason, now); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	s.hub.Publish("inbox.updated", map[string]any{"deliveryId": req.ID, "notify": req.Result})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
