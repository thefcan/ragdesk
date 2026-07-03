// Package ingest provides the document-ingestion queue and worker. Uploads are
// enqueued in Redis and processed asynchronously: load text -> AI chunk+embed
// -> update document status.
package ingest

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/store"
)

const queueKey = "ragdesk:ingest"

// Queue enqueues documents for ingestion.
type Queue struct {
	rdb *redis.Client
}

// NewQueue returns a Queue backed by Redis.
func NewQueue(rdb *redis.Client) *Queue { return &Queue{rdb: rdb} }

// Enqueue schedules a document for ingestion.
func (q *Queue) Enqueue(ctx context.Context, documentID string) error {
	return q.rdb.LPush(ctx, queueKey, documentID).Err()
}

// Worker consumes the ingestion queue.
type Worker struct {
	rdb   *redis.Client
	queue *Queue
	store *store.Store
	ai    *ai.Client
	log   *slog.Logger

	// RetryDelays are the waits between ingestion attempts while the AI
	// service is unavailable (each attempt already includes the client's own
	// wake-and-retry). Retrying blocks the single worker, so the schedule is
	// short and bounded. Overridable in tests.
	RetryDelays []time.Duration
}

// NewWorker builds a Worker.
func NewWorker(rdb *redis.Client, st *store.Store, aiClient *ai.Client, log *slog.Logger) *Worker {
	return &Worker{
		rdb:         rdb,
		queue:       NewQueue(rdb),
		store:       st,
		ai:          aiClient,
		log:         log,
		RetryDelays: []time.Duration{30 * time.Second, time.Minute},
	}
}

// Run recovers any pending work, then consumes the queue until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	w.log.Info("ingest worker started")
	w.Recover(ctx)
	for {
		if ctx.Err() != nil {
			w.log.Info("ingest worker stopped")
			return
		}
		res, err := w.rdb.BRPop(ctx, 5*time.Second, queueKey).Result()
		if err != nil {
			if errors.Is(err, redis.Nil) {
				continue // idle timeout
			}
			if ctx.Err() != nil {
				w.log.Info("ingest worker stopped")
				return
			}
			w.log.Warn("ingest dequeue", slog.Any("err", err))
			time.Sleep(time.Second)
			continue
		}
		w.Process(ctx, res[1])
	}
}

// Recover re-enqueues documents left pending (e.g. by a crash). Ingestion is
// idempotent, so re-processing an in-flight document is harmless.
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
