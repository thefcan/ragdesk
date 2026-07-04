package server

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/thefcan/ragdesk/api/internal/store"
)

// handleListConversations returns the workspace's threads, newest activity first.
func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	convs, err := s.store.ListConversations(r.Context(), userID, workspaceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": convs})
}

// handleGetConversation returns one thread with its full transcript.
func (s *Server) handleGetConversation(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")
	conversationID := chi.URLParam(r, "convId")

	conv, err := s.store.GetConversation(r.Context(), userID, workspaceID, conversationID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "conversation not found")
			return
		}
		s.serverError(w, err)
		return
	}
	msgs, err := s.store.ConversationMessages(r.Context(), userID, workspaceID, conversationID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation": conv, "messages": msgs})
}

// handleDeleteConversation removes a thread and its messages.
func (s *Server) handleDeleteConversation(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")
	conversationID := chi.URLParam(r, "convId")

	if err := s.store.DeleteConversation(r.Context(), userID, workspaceID, conversationID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "conversation not found")
			return
		}
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
