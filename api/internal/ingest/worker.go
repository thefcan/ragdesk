// Package ingest provides the asynchronous job queue and worker. Work
// (document ingestion, crawls) is enqueued in Postgres and processed with
// FOR UPDATE SKIP LOCKED: claim deletes the row, and recovery re-enqueues
// from domain state, so a crash between claim and completion loses nothing.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/crawl"
	"github.com/thefcan/ragdesk/api/internal/store"
)

// Job kinds understood by the worker.
const (
	KindIngest = "ingest"
)

type ingestPayload struct {
	DocumentID string `json:"document_id"`
}

// Queue enqueues asynchronous work.
type Queue struct {
	store *store.Store
}

// NewQueue returns a Queue backed by the Postgres jobs table.
func NewQueue(st *store.Store) *Queue { return &Queue{store: st} }

// Enqueue schedules a document for ingestion.
func (q *Queue) Enqueue(ctx context.Context, documentID string) error {
	return q.store.EnqueueJob(ctx, KindIngest, ingestPayload{DocumentID: documentID}, 0)
}

// Worker consumes the job queue.
type Worker struct {
	queue *Queue
	store *store.Store
	ai    *ai.Client
	log   *slog.Logger

	// Fetcher downloads pages for crawl jobs; tests swap in one that may
	// reach localhost.
	Fetcher *crawl.Fetcher

	// RetryDelays are the waits between ingestion attempts while the AI
	// service is unavailable (each attempt already includes the client's own
	// wake-and-retry). Retrying blocks the single worker, so the schedule is
	// short and bounded. Overridable in tests.
	RetryDelays []time.Duration
	// PollInterval is how long the worker sleeps when the queue is empty.
	PollInterval time.Duration
}

// NewWorker builds a Worker.
func NewWorker(st *store.Store, aiClient *ai.Client, log *slog.Logger) *Worker {
	return &Worker{
		queue:        NewQueue(st),
		store:        st,
		ai:           aiClient,
		log:          log,
		Fetcher:      crawl.NewFetcher(),
		RetryDelays:  []time.Duration{30 * time.Second, time.Minute},
		PollInterval: 2 * time.Second,
	}
}

// Run recovers any pending work, then polls the queue until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	w.log.Info("job worker started")
	w.Recover(ctx)
	for {
		if ctx.Err() != nil {
			w.log.Info("job worker stopped")
			return
		}
		job, err := w.store.ClaimJob(ctx)
		if err != nil {
			if ctx.Err() != nil {
				w.log.Info("job worker stopped")
				return
			}
			w.log.Warn("claim job", slog.Any("err", err))
			w.sleep(ctx, time.Second)
			continue
		}
		if job == nil {
			w.sleep(ctx, w.PollInterval)
			continue
		}
		w.Dispatch(ctx, *job)
	}
}

func (w *Worker) sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

// Dispatch routes one claimed job to its handler.
func (w *Worker) Dispatch(ctx context.Context, job store.Job) {
	switch job.Kind {
	case KindIngest:
		var p ingestPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			w.log.Error("ingest payload", slog.Any("err", err))
			return
		}
		w.Process(ctx, p.DocumentID)
	case KindCrawl:
		w.processCrawl(ctx, job)
	default:
		w.log.Warn("unknown job kind", slog.String("kind", job.Kind))
	}
}

// Recover re-enqueues documents left pending (e.g. by a crash mid-job).
// Ingestion is idempotent, so re-processing an in-flight document is harmless.
func (w *Worker) Recover(ctx context.Context) {
	ids, err := w.store.PendingDocumentIDs(ctx)
	if err != nil {
		w.log.Error("ingest recover", slog.Any("err", err))
		return
	}
	for _, id := range ids {
		if err := w.queue.Enqueue(ctx, id); err != nil {
			w.log.Warn("ingest recover enqueue", slog.String("document_id", id), slog.Any("err", err))
		}
	}
	if len(ids) > 0 {
		w.log.Info("requeued pending documents", slog.Int("count", len(ids)))
	}
}

// Process ingests a single document, updating its status. Transient AI
// unavailability (a free-tier cold start, a blip) is retried on a short
// schedule instead of failing the document; permanent errors fail it
// immediately as before.
func (w *Worker) Process(ctx context.Context, documentID string) {
	workspaceID, text, err := w.store.DocumentText(ctx, documentID)
	if err != nil {
		w.log.Error("ingest: load document", slog.String("document_id", documentID), slog.Any("err", err))
		return
	}

	var count int
	for attempt := 0; ; attempt++ {
		count, err = w.ai.Ingest(ctx, documentID, workspaceID, text)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			// Shutting down: leave the document pending so Recover requeues
			// it on the next start instead of marking it failed spuriously.
			w.log.Warn("ingest: interrupted by shutdown", slog.String("document_id", documentID))
			return
		}
		if !errors.Is(err, ai.ErrUnavailable) || attempt >= len(w.RetryDelays) {
			w.log.Error("ingest: ai", slog.String("document_id", documentID), slog.Any("err", err))
			reason := "ingestion failed"
			if errors.Is(err, ai.ErrUnavailable) {
				reason = "ingestion failed: assistant service unavailable"
			}
			if mErr := w.store.MarkDocumentFailed(ctx, documentID, reason); mErr != nil {
				w.log.Error("ingest: mark failed", slog.Any("err", mErr))
			}
			return
		}
		delay := w.RetryDelays[attempt]
		w.log.Warn("ingest: ai unavailable, retrying",
			slog.String("document_id", documentID),
			slog.Int("attempt", attempt+1),
			slog.Duration("delay", delay),
			slog.Any("err", err))
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return // stays pending; Recover requeues on next start
		}
	}

	if err := w.store.MarkDocumentReady(ctx, documentID, count); err != nil {
		w.log.Error("ingest: mark ready", slog.Any("err", err))
		return
	}
	w.log.Info("ingest complete", slog.String("document_id", documentID), slog.Int("chunks", count))
}
