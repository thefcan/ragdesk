package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/billing"
	"github.com/thefcan/ragdesk/api/internal/store"
)

const (
	maxWidgetOrigins = 10
	// Per-key ceiling on widget questions, on top of the per-IP limit — a
	// single embedded site cannot silently burn the workspace's whole quota.
	widgetKeyRateLimit  = 60
	widgetKeyRateWindow = time.Minute
)

// normalizeOrigin canonicalizes an origin to scheme://host[:port]. Only http
// and https are meaningful for a browser Origin header.
func normalizeOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", errors.New("not a valid origin")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("origin must be http or https")
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}

// handleCreateWidgetKey mints a key. Owner/admin only (enforced in the store).
func (s *Server) handleCreateWidgetKey(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		Name           string   `json:"name"`
		AllowedOrigins []string `json:"allowed_origins"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	if len(req.AllowedOrigins) == 0 {
		writeError(w, http.StatusBadRequest, "at least one allowed origin is required")
		return
	}
	if len(req.AllowedOrigins) > maxWidgetOrigins {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("at most %d origins per key", maxWidgetOrigins))
		return
	}
	origins := make([]string, 0, len(req.AllowedOrigins))
	for _, o := range req.AllowedOrigins {
		normalized, err := normalizeOrigin(o)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid origin %q: %s", o, err))
			return
		}
		origins = append(origins, normalized)
	}

	key, err := s.store.CreateWidgetKey(r.Context(), userID, workspaceID, req.Name, origins)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "workspace not found")
		case errors.Is(err, store.ErrForbidden):
			writeError(w, http.StatusForbidden, "only owners and admins can manage widget keys")
		default:
			s.serverError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, key)
}

func (s *Server) handleListWidgetKeys(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	keys, err := s.store.ListWidgetKeys(r.Context(), userID, workspaceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"widget_keys": keys})
}

func (s *Server) handleRevokeWidgetKey(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")
	keyID := chi.URLParam(r, "keyId")

	if err := s.store.RevokeWidgetKey(r.Context(), userID, workspaceID, keyID); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "widget key not found")
		case errors.Is(err, store.ErrForbidden):
			writeError(w, http.StatusForbidden, "only owners and admins can manage widget keys")
		default:
			s.serverError(w, err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePublicChat answers a visitor question through an embedded widget.
// There is no user auth: the widget key names the workspace, and the gates
// are the key's origin allowlist, per-IP and per-key rate limits, and the
// workspace's plan quota. Widget conversations are strictly separated from
// in-app threads.
func (s *Server) handlePublicChat(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxQuestionBytes+2048)
	var req struct {
		WidgetKey      string `json:"widget_key"`
		Question       string `json:"question"`
		ConversationID string `json:"conversation_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "message too long")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" {
		writeError(w, http.StatusBadRequest, "question is required")
		return
	}
	if len(req.Question) > maxQuestionBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "question too long (max 4 KB)")
		return
	}

	key, err := s.store.ActiveWidgetKey(r.Context(), strings.TrimSpace(req.WidgetKey))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "invalid widget key")
			return
		}
		s.serverError(w, err)
		return
	}

	// The Origin header is the widget's gate: browsers always send it on
	// cross-site POSTs, and it must match the key's allowlist exactly.
	origin, err := normalizeOrigin(r.Header.Get("Origin"))
	if err != nil {
		writeError(w, http.StatusForbidden, "an allowed browser origin is required")
		return
	}
	allowed := false
	for _, o := range key.AllowedOrigins {
		if o == origin {
			allowed = true
			break
		}
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "origin not allowed for this widget key")
		return
	}

	// Per-key budget on top of the router's per-IP limit.
	if !s.allowRate(r.Context(), "rl:widget:"+key.ID, widgetKeyRateLimit, widgetKeyRateWindow) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "this widget is receiving too many questions, please retry shortly")
		return
	}

	// Widget questions draw from the workspace's plan quota.
	ws, err := s.store.WorkspaceByID(r.Context(), key.WorkspaceID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	plan := billing.PlanByID(ws.Plan)
	period := usagePeriod()
	if plan.MaxChatPerMonth >= 0 {
		used, err := s.store.CurrentUsage(r.Context(), key.WorkspaceID, "chat_messages", period)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if used >= plan.MaxChatPerMonth {
			writeError(w, http.StatusPaymentRequired, "this assistant is over its monthly quota")
			return
		}
	}

	// Resolve the widget-sourced thread (never an in-app one).
	var history []ai.ChatTurn
	conversationID := strings.TrimSpace(req.ConversationID)
	if conversationID != "" {
		if _, err := s.store.WidgetConversation(r.Context(), key.WorkspaceID, conversationID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "conversation not found")
				return
			}
			s.serverError(w, err)
			return
		}
		turns, err := s.store.RecentTurns(r.Context(), conversationID, maxHistoryTurns)
		if err != nil {
			s.log.Warn("load widget history", slog.String("conversation_id", conversationID), slog.Any("err", err))
		}
		for _, t := range turns {
			history = append(history, ai.ChatTurn{Role: t.Role, Content: t.Content})
		}
		history = sanitizeHistory(history)
	} else {
		conv, err := s.store.CreateWidgetConversation(r.Context(), key.WorkspaceID, conversationTitle(req.Question))
		if err != nil {
			s.serverError(w, err)
			return
		}
		conversationID = conv.ID
	}

	s.persistUserTurn(r.Context(), conversationID, req.Question, history)
	if _, err := s.store.IncrementUsage(r.Context(), key.WorkspaceID, "chat_messages", period); err != nil {
		s.log.Warn("increment widget usage", slog.String("workspace_id", key.WorkspaceID), slog.Any("err", err))
	}

	s.streamAnswer(w, r, key.WorkspaceID, conversationID, req.Question, history)
}
