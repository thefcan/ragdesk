package server

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/thefcan/ragdesk/api/internal/store"
)

// handleInsights reports the workspace's answer-quality and usage metrics,
// computed live from the persisted transcripts.
func (s *Server) handleInsights(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	insights, err := s.store.WorkspaceInsights(r.Context(), userID, workspaceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, insights)
}
