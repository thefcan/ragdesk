package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/billing"
	"github.com/thefcan/ragdesk/api/internal/store"
)

const apiKeyCtxKey ctxKey = "apiKey"

// Per-key ceiling on programmatic chat, mirroring the widget budget.
const (
	apiKeyRateLimit  = 60
	apiKeyRateWindow = time.Minute
)

// requireAPIKey authenticates `Authorization: Bearer rd_live_…` against the
// hashed key store and demands the given scope. The key (with its workspace)
// lands in the request context.
func (s *Server) requireAPIKey(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || !strings.HasPrefix(secret, "rd_live_") {
				writeError(w, http.StatusUnauthorized, "missing API key")
				return
			}
			key, err := s.store.ActiveAPIKeyByHash(r.Context(), store.HashAPIKey(secret))
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					writeError(w, http.StatusUnauthorized, "invalid API key")
					return
				}
				s.serverError(w, err)
				return
			}
			if !key.HasScope(scope) {
				writeError(w, http.StatusForbidden, fmt.Sprintf("this API key lacks the %q scope", scope))
				return
			}
			s.store.TouchAPIKey(r.Context(), key.ID)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), apiKeyCtxKey, key)))
		})
	}
}

func apiKeyFrom(ctx context.Context) store.APIKey {
	k, _ := ctx.Value(apiKeyCtxKey).(store.APIKey)
	return k
}

// resolveChannelThread finds (or starts) the channel's thread and rebuilds
// its history — shared by the widget and v1 chat paths, which must each stay
// inside their own conversation source.
func (s *Server) resolveChannelThread(ctx context.Context, workspaceID, conversationID, question, source string) (string, []ai.ChatTurn, error) {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		conv, err := s.store.CreateConversationFrom(ctx, workspaceID, conversationTitle(question), source)
		if err != nil {
			return "", nil, err
		}
		return conv.ID, nil, nil
	}
	if _, err := s.store.ConversationFrom(ctx, workspaceID, conversationID, source); err != nil {
		return "", nil, err
	}
	turns, err := s.store.RecentTurns(ctx, conversationID, maxHistoryTurns)
	if err != nil {
		s.log.Warn("load channel history", slog.String("conversation_id", conversationID), slog.Any("err", err))
	}
	var history []ai.ChatTurn
	for _, t := range turns {
		history = append(history, ai.ChatTurn{Role: t.Role, Content: t.Content})
	}
	return conversationID, sanitizeHistory(history), nil
}

// handleV1Chat answers a programmatic question under the caller's API key.
func (s *Server) handleV1Chat(w http.ResponseWriter, r *http.Request) {
	key := apiKeyFrom(r.Context())

	r.Body = http.MaxBytesReader(w, r.Body, maxQuestionBytes+2048)
	var req struct {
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
			writeError(w, http.StatusPaymentRequired, "monthly chat quota reached for this workspace")
			return
		}
	}

	conversationID, history, err := s.resolveChannelThread(r.Context(), key.WorkspaceID, req.ConversationID, req.Question, "api")
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "conversation not found")
			return
		}
		s.serverError(w, err)
		return
	}

	s.persistUserTurn(r.Context(), conversationID, req.Question, history)
	if _, err := s.store.IncrementUsage(r.Context(), key.WorkspaceID, "chat_messages", period); err != nil {
		s.log.Warn("increment api usage", slog.String("workspace_id", key.WorkspaceID), slog.Any("err", err))
	}

	s.streamAnswer(w, r, key.WorkspaceID, conversationID, req.Question, history)
}

// handleV1CreateDocument uploads a document programmatically (e.g. a docs
// pipeline pushing content from CI).
func (s *Server) handleV1CreateDocument(w http.ResponseWriter, r *http.Request) {
	key := apiKeyFrom(r.Context())

	r.Body = http.MaxBytesReader(w, r.Body, maxDocumentBytes+4096)
	var req struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "document too large (max 1 MB)")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || strings.TrimSpace(req.Content) == "" {
		writeError(w, http.StatusBadRequest, "title and content are required")
		return
	}
	if len(req.Content) > maxDocumentBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "document too large (max 1 MB)")
		return
	}

	ws, err := s.store.WorkspaceByID(r.Context(), key.WorkspaceID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	plan := billing.PlanByID(ws.Plan)
	doc, err := s.store.CreateDocumentInWorkspace(r.Context(), key.WorkspaceID, req.Title, req.Content, plan.MaxDocuments)
	if errors.Is(err, store.ErrLimitReached) {
		writeError(w, http.StatusPaymentRequired,
			fmt.Sprintf("document limit reached (%d) on the %s plan", plan.MaxDocuments, plan.Name))
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	if err := s.queue.Enqueue(r.Context(), doc.ID); err != nil {
		s.log.Warn("enqueue ingestion", slog.String("document_id", doc.ID), slog.Any("err", err))
	}
	writeJSON(w, http.StatusCreated, doc)
}

// handleV1ListDocuments lists the workspace's documents for the key holder.
func (s *Server) handleV1ListDocuments(w http.ResponseWriter, r *http.Request) {
	key := apiKeyFrom(r.Context())
	docs, err := s.store.ListDocumentsInWorkspace(r.Context(), key.WorkspaceID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": docs})
}

// --- key management (session-authenticated) ---

var validAPIScopes = map[string]bool{"chat": true, "documents": true}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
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
	if len(req.Scopes) == 0 {
		req.Scopes = []string{"chat", "documents"}
	}
	for _, sc := range req.Scopes {
		if !validAPIScopes[sc] {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown scope %q (valid: chat, documents)", sc))
			return
		}
	}

	key, err := s.store.CreateAPIKey(r.Context(), userID, workspaceID, req.Name, req.Scopes)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "workspace not found")
		case errors.Is(err, store.ErrForbidden):
			writeError(w, http.StatusForbidden, "only owners and admins can manage API keys")
		default:
			s.serverError(w, err)
		}
		return
	}
	// The full secret rides on this response only; it is never retrievable.
	writeJSON(w, http.StatusCreated, key)
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	keys, err := s.store.ListAPIKeys(r.Context(), userID, workspaceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api_keys": keys})
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")
	keyID := chi.URLParam(r, "keyId")

	if err := s.store.RevokeAPIKey(r.Context(), userID, workspaceID, keyID); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "API key not found")
		case errors.Is(err, store.ErrForbidden):
			writeError(w, http.StatusForbidden, "only owners and admins can manage API keys")
		default:
			s.serverError(w, err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
