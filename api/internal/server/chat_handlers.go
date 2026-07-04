package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/billing"
	"github.com/thefcan/ragdesk/api/internal/store"
)

const (
	// maxQuestionBytes caps a chat question to bound prompt size and LLM cost.
	maxQuestionBytes = 4 << 10 // 4 KiB
	// maxHistoryTurns / maxHistoryBytes bound how much prior conversation a
	// client can replay for follow-up context, so the prompt stays cheap.
	maxHistoryTurns = 10
	maxHistoryBytes = 12 << 10 // 12 KiB across all turns
)

// sanitizeHistory keeps only well-formed, recent conversation turns within the
// size budget. It drops unknown roles and empty content, keeps the most recent
// maxHistoryTurns, then trims the oldest turns until under maxHistoryBytes.
func sanitizeHistory(in []ai.ChatTurn) []ai.ChatTurn {
	cleaned := make([]ai.ChatTurn, 0, len(in))
	for _, t := range in {
		if t.Role != "user" && t.Role != "assistant" {
			continue
		}
		content := strings.TrimSpace(t.Content)
		if content == "" {
			continue
		}
		cleaned = append(cleaned, ai.ChatTurn{Role: t.Role, Content: content})
	}
	if len(cleaned) > maxHistoryTurns {
		cleaned = cleaned[len(cleaned)-maxHistoryTurns:]
	}
	total := 0
	for _, t := range cleaned {
		total += len(t.Content)
	}
	for total > maxHistoryBytes && len(cleaned) > 0 {
		total -= len(cleaned[0].Content)
		cleaned = cleaned[1:]
	}
	return cleaned
}

// conversationTitle derives a thread title from its opening question.
func conversationTitle(question string) string {
	const maxTitle = 80
	title := strings.Join(strings.Fields(question), " ")
	if len(title) > maxTitle {
		title = strings.TrimSpace(title[:maxTitle]) + "…"
	}
	return title
}

// captureStream tees the NDJSON response so the assistant's turn can be
// persisted after streaming ends. The copy is capped: a runaway upstream can
// not balloon memory, it only loses persistence of the overflow.
type captureStream struct {
	http.ResponseWriter
	buf bytes.Buffer
}

const maxCaptureBytes = 1 << 20 // 1 MiB

func (c *captureStream) Write(p []byte) (int, error) {
	if c.buf.Len() < maxCaptureBytes {
		c.buf.Write(p)
	}
	return c.ResponseWriter.Write(p)
}

// Flush keeps the writer streaming-transparent (the AI client type-asserts).
func (c *captureStream) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// parseCapturedAnswer reassembles the assistant's answer and its citation
// cards from the streamed NDJSON lines.
func parseCapturedAnswer(raw []byte) (content string, sources json.RawMessage) {
	var b strings.Builder
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev struct {
			Type    string          `json:"type"`
			Content string          `json:"content"`
			Sources json.RawMessage `json:"sources"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			continue // partial trailing line (capture cap); skip
		}
		switch ev.Type {
		case "token":
			b.WriteString(ev.Content)
		case "sources":
			if len(ev.Sources) > 0 {
				sources = ev.Sources
			}
		}
	}
	return b.String(), sources
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	// Tenant isolation: only members may query a workspace.
	ws, err := s.store.GetWorkspaceForUser(r.Context(), userID, workspaceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		s.serverError(w, err)
		return
	}

	// Plan enforcement: cap chat messages per billing period (metered usage).
	plan := billing.PlanByID(ws.Plan)
	period := usagePeriod()
	if plan.MaxChatPerMonth >= 0 {
		used, err := s.store.CurrentUsage(r.Context(), workspaceID, "chat_messages", period)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if used >= plan.MaxChatPerMonth {
			writeError(w, http.StatusPaymentRequired,
				fmt.Sprintf("monthly chat limit reached (%d) on the %s plan; upgrade for more", plan.MaxChatPerMonth, plan.Name))
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxQuestionBytes+maxHistoryBytes+2048)
	var req struct {
		Question       string `json:"question"`
		ConversationID string `json:"conversation_id"`
		// Legacy: clients predating server-side history replay it themselves.
		// Ignored whenever a conversation_id is provided.
		History []ai.ChatTurn `json:"history"`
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

	// Resolve the thread: resume one, or open one titled after the question.
	// History comes from the server-side transcript; the request's history is
	// only honoured for legacy clients that manage threads themselves.
	var history []ai.ChatTurn
	conversationID := strings.TrimSpace(req.ConversationID)
	if conversationID != "" {
		if _, err := s.store.GetConversation(r.Context(), userID, workspaceID, conversationID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "conversation not found")
				return
			}
			s.serverError(w, err)
			return
		}
		turns, err := s.store.RecentTurns(r.Context(), conversationID, maxHistoryTurns)
		if err != nil {
			s.log.Warn("load history", slog.String("conversation_id", conversationID), slog.Any("err", err))
		}
		for _, t := range turns {
			history = append(history, ai.ChatTurn{Role: t.Role, Content: t.Content})
		}
		history = sanitizeHistory(history) // re-apply the byte budget
	} else {
		conv, err := s.store.CreateConversation(r.Context(), userID, workspaceID, conversationTitle(req.Question), "app")
		if err != nil {
			s.serverError(w, err)
			return
		}
		conversationID = conv.ID
		history = sanitizeHistory(req.History)
	}

	s.persistUserTurn(r.Context(), conversationID, req.Question, history)

	// Meter the accepted message before answering. Counting here (rather than on
	// success) makes the limit robust to clients that disconnect mid-stream.
	if _, err := s.store.IncrementUsage(r.Context(), workspaceID, "chat_messages", period); err != nil {
		s.log.Warn("increment chat usage", slog.String("workspace_id", workspaceID), slog.Any("err", err))
	}

	s.streamAnswer(w, r, workspaceID, conversationID, req.Question, history)
}

// persistUserTurn records the user's message — unless it is a retry of the
// immediately preceding question, which would duplicate it in the transcript.
func (s *Server) persistUserTurn(ctx context.Context, conversationID, question string, history []ai.ChatTurn) {
	if n := len(history); n > 0 && history[n-1].Role == "user" && history[n-1].Content == question {
		return
	}
	if _, err := s.store.AppendMessage(ctx, conversationID, "user", question, nil); err != nil {
		s.log.Warn("persist user turn", slog.String("conversation_id", conversationID), slog.Any("err", err))
	}
}

// streamAnswer announces the thread in a meta event (unknown event types are
// ignored by older clients), streams the AI's answer through, and persists
// the assistant's turn only when an answer actually arrived — a failed turn
// stays out of the transcript so a retry reads naturally. Shared by the
// in-app and public widget chat paths.
func (s *Server) streamAnswer(w http.ResponseWriter, r *http.Request, workspaceID, conversationID, question string, history []ai.ChatTurn) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	meta, _ := json.Marshal(map[string]string{"type": "meta", "conversation_id": conversationID})
	_, _ = w.Write(append(meta, '\n'))

	cw := &captureStream{ResponseWriter: w}
	streamErr := s.ai.Chat(r.Context(), workspaceID, question, history, cw)
	if streamErr != nil {
		s.log.Error("chat stream", slog.String("workspace_id", workspaceID), slog.Any("err", streamErr))
	}

	if content, sources := parseCapturedAnswer(cw.buf.Bytes()); streamErr == nil && strings.TrimSpace(content) != "" {
		if _, err := s.store.AppendMessage(r.Context(), conversationID, "assistant", content, sources); err != nil {
			s.log.Warn("persist assistant turn", slog.String("conversation_id", conversationID), slog.Any("err", err))
		}
	}
}
