package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/thefcan/ragdesk/api/internal/crawl"
	"github.com/thefcan/ragdesk/api/internal/store"
)

// handleStartCrawl queues a URL (a docs page or a sitemap.xml) for crawling.
// Pages become documents and flow through the normal ingestion pipeline; the
// worker enforces SSRF limits again at fetch time.
func (s *Server) handleStartCrawl(w http.ResponseWriter, r *http.Request) {
	userID := userIDFrom(r.Context())
	workspaceID := chi.URLParam(r, "id")

	if _, err := s.store.GetWorkspaceForUser(r.Context(), userID, workspaceID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		s.serverError(w, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	u, err := crawl.ValidateURL(req.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := s.queue.EnqueueCrawl(r.Context(), workspaceID, u.String(), false); err != nil {
		s.serverError(w, err)
		return
	}
	s.log.Info("crawl queued", slog.String("workspace_id", workspaceID), slog.String("url", u.String()))
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued", "url": u.String()})
}
