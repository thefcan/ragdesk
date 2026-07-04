package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/thefcan/ragdesk/api/internal/billing"
	"github.com/thefcan/ragdesk/api/internal/crawl"
	"github.com/thefcan/ragdesk/api/internal/store"
)

// KindCrawl fetches one URL — a sitemap fans out into per-page crawl jobs, a
// page becomes (or refreshes) a document and queues its ingestion.
const KindCrawl = "crawl"

type crawlPayload struct {
	WorkspaceID string `json:"workspace_id"`
	URL         string `json:"url"`
	// FromSitemap marks fan-out pages: they never fan out again themselves,
	// so a sitemap linking to sitemaps cannot recurse.
	FromSitemap bool `json:"from_sitemap,omitempty"`
}

// EnqueueCrawl schedules a URL (page or sitemap) for crawling.
func (q *Queue) EnqueueCrawl(ctx context.Context, workspaceID, url string, fromSitemap bool) error {
	return q.store.EnqueueJob(ctx, KindCrawl,
		crawlPayload{WorkspaceID: workspaceID, URL: url, FromSitemap: fromSitemap}, 0)
}

// processCrawl handles one claimed crawl job.
func (w *Worker) processCrawl(ctx context.Context, job store.Job) {
	var p crawlPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		w.log.Error("crawl payload", slog.Any("err", err))
		return
	}
	logAttrs := []any{slog.String("workspace_id", p.WorkspaceID), slog.String("url", p.URL)}

	body, contentType, err := w.Fetcher.Get(ctx, p.URL)
	if err != nil {
		// One delayed retry covers transient blips; SSRF-blocked or dead
		// hosts fail for good on the second pass.
		if job.Attempts < 1 && ctx.Err() == nil && !errors.Is(err, crawl.ErrBlockedHost) {
			w.log.Warn("crawl fetch failed, will retry", append(logAttrs, slog.Any("err", err))...)
			if rErr := w.store.RequeueJob(ctx, job, 30*time.Second); rErr != nil {
				w.log.Error("crawl requeue", slog.Any("err", rErr))
			}
			return
		}
		w.log.Error("crawl fetch failed", append(logAttrs, slog.Any("err", err))...)
		return
	}

	if !p.FromSitemap && crawl.LooksLikeSitemap(p.URL, contentType, body) {
		pages := crawl.ParseSitemap(body)
		for _, loc := range pages {
			if err := w.queue.EnqueueCrawl(ctx, p.WorkspaceID, loc, true); err != nil {
				w.log.Warn("crawl fan-out enqueue", slog.String("url", loc), slog.Any("err", err))
			}
		}
		w.log.Info("crawl sitemap fanned out", append(logAttrs, slog.Int("pages", len(pages)))...)
		return
	}

	title, text := crawl.ExtractText(body)
	if strings.TrimSpace(text) == "" {
		w.log.Warn("crawl produced no text", logAttrs...)
		return
	}
	if title == "" {
		title = p.URL
	}

	ws, err := w.store.WorkspaceByID(ctx, p.WorkspaceID)
	if err != nil {
		w.log.Error("crawl workspace lookup", append(logAttrs, slog.Any("err", err))...)
		return
	}
	plan := billing.PlanByID(ws.Plan)
	doc, err := w.store.UpsertCrawledDocument(ctx, p.WorkspaceID, p.URL, title, text, plan.MaxDocuments)
	if errors.Is(err, store.ErrLimitReached) {
		w.log.Warn("crawl page skipped: document limit reached", logAttrs...)
		return
	}
	if err != nil {
		w.log.Error("crawl upsert", append(logAttrs, slog.Any("err", err))...)
		return
	}
	if err := w.queue.Enqueue(ctx, doc.ID); err != nil {
		w.log.Warn("crawl enqueue ingest", slog.String("document_id", doc.ID), slog.Any("err", err))
	}
	w.log.Info("crawl page stored", append(logAttrs, slog.String("document_id", doc.ID))...)
}
