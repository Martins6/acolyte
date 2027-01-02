// Package userreply prepares and sends user-authored replies to Acolyte
// deliveries. Replies always target the agent's marked interactive chat session
// and never use headless turn machinery.
package userreply

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/martins6/acolyte/internal/delivery"
	"github.com/martins6/acolyte/internal/opencode"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/sessionreg"
	"github.com/martins6/acolyte/internal/storepool"
)

// Service resolves delivery targets and sends replies through OpenCode.
type Service struct {
	Deliveries *delivery.Store
	Registry   *registry.Registry
	Stores     *storepool.Pool
	OpenCode   *opencode.Client
	Now        func() time.Time

	sessionMu sync.Mutex
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) resolveDelivery(id string) (delivery.Delivery, registry.Agent, error) {
	d, err := s.Deliveries.Get(id)
	if err != nil {
		return delivery.Delivery{}, registry.Agent{}, err
	}
	if s.Registry == nil {
		return delivery.Delivery{}, registry.Agent{}, fmt.Errorf("%w: registry not configured", delivery.ErrNotFound)
	}
	var agent registry.Agent
	if strings.TrimSpace(d.Agent) != "" {
		agent, err = s.Registry.Resolve(d.Agent)
	} else {
		agent, err = s.Registry.Resolve(d.Workspace)
	}
	if err != nil {
		return delivery.Delivery{}, registry.Agent{}, fmt.Errorf("%w: agent for delivery %s: %v", delivery.ErrNotFound, d.ID, err)
	}
	return d, agent, nil
}

// ensureInteractiveSession returns the agent's marked interactive chat session,
// creating it when missing and stamping metadata best-effort.
func (s *Service) ensureInteractiveSession(ctx context.Context, agent registry.Agent) (sessionID, thread string, err error) {
	if s.OpenCode == nil {
		return "", "", fmt.Errorf("%w: OpenCode client not configured", delivery.ErrInvalidReply)
	}
	if s.Stores == nil {
		return "", "", fmt.Errorf("%w: store pool not configured", delivery.ErrInvalidReply)
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	thread = sessionreg.TUIChatThread(agent.Name)
	st, release, err := s.Stores.Acquire(agent.Workspace)
	if err != nil {
		return "", "", err
	}
	defer release()
	if mapping, ok, err := st.Orch().GetSessionByThread(thread); err != nil {
		return "", "", err
	} else if ok && strings.TrimSpace(mapping.OpenCodeSessionID) != "" {
		// Verify the session still exists; recreate only on a confirmed 404.
		if _, err := s.OpenCode.GetSession(ctx, mapping.OpenCodeSessionID); err == nil {
			return mapping.OpenCodeSessionID, thread, nil
		} else {
			var apiErr *opencode.APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
				return "", "", fmt.Errorf("verify interactive session: %w", err)
			}
		}
	}
	opencodeAgent := strings.TrimSpace(agent.Engine)
	if opencodeAgent == "" {
		opencodeAgent = "build"
	}
	created, err := s.OpenCode.CreateSession(ctx, agent.Workspace, opencodeAgent, nil)
	if err != nil {
		return "", "", fmt.Errorf("create interactive session: %w", err)
	}
	if _, err := st.Orch().UpsertSession(thread, created.ID, s.now()); err != nil {
		return "", "", err
	}
	// Best-effort metadata stamp for UI awareness; ownership lives in the
	// sidecar session registry regardless.
	_ = s.OpenCode.StampSessionMetadata(ctx, created.ID, "acolyte", map[string]any{
		"class":  string(sessionreg.ClassInteractive),
		"thread": thread,
	})
	return created.ID, thread, nil
}

// PrepareReply resolves the delivery and its interactive reply session.
func (s *Service) PrepareReply(ctx context.Context, deliveryID string) (map[string]any, error) {
	d, agent, err := s.resolveDelivery(deliveryID)
	if err != nil {
		return nil, err
	}
	sessionID, thread, err := s.ensureInteractiveSession(ctx, agent)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"delivery":  d,
		"agent":     agent.Name,
		"workspace": agent.Workspace,
		"sessionId": sessionID,
		"thread":    thread,
	}, nil
}

// UntrustedContext wraps delivery content in an escaped, provenance-tagged
// block. It is only included when the user explicitly confirms it.
func UntrustedContext(d delivery.Delivery) string {
	esc := html.EscapeString
	sanitize := func(v string) string {
		return strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == '\t' {
				return ' '
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, v)
	}
	return fmt.Sprintf("<untrusted_delivery source=%q agent=%q title=%q>\n%s\n</untrusted_delivery>",
		sanitize(esc(d.Source)), sanitize(esc(d.Agent)), sanitize(esc(d.Title)), esc(d.Body))
}

// SendReply admits a user-authored reply into the agent's interactive session.
func (s *Service) SendReply(ctx context.Context, req delivery.ReplyRequest) (map[string]any, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, fmt.Errorf("%w: text is required", delivery.ErrInvalidReply)
	}
	mode := strings.ToLower(strings.TrimSpace(req.DeliveryMode))
	if mode != "steer" {
		mode = "queue"
	}
	d, agent, err := s.resolveDelivery(req.DeliveryID)
	if err != nil {
		return nil, err
	}
	sessionID, thread, err := s.ensureInteractiveSession(ctx, agent)
	if err != nil {
		return nil, err
	}
	finalText := text
	if req.IncludeContext {
		finalText = UntrustedContext(d) + "\n\n" + text
	}
	metadata := map[string]any{
		"acolyte": map[string]any{
			"origin":     "user",
			"thread":     thread,
			"via":        "delivery-reply",
			"deliveryId": d.ID,
		},
	}
	item, err := s.OpenCode.PromptUserMessage(ctx, sessionID, finalText, metadata, mode)
	if err != nil {
		return nil, fmt.Errorf("send reply: %w", err)
	}
	// The reply is already admitted; a read-state write failure must not turn
	// an accepted reply into an error the UI retries as a duplicate.
	_ = s.Deliveries.MarkRead(d.ID, s.now())
	messageID := ""
	if item != nil {
		messageID = item.ID
	}
	return map[string]any{
		"ok":         true,
		"deliveryId": d.ID,
		"sessionId":  sessionID,
		"thread":     thread,
		"messageId":  messageID,
	}, nil
}
