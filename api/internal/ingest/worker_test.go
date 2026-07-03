package ingest_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/ingest"
	"github.com/thefcan/ragdesk/api/internal/store"
)

// newDocFixture prepares a clean store holding one pending document and
// returns the store, the owning user id and the document.
func newDocFixture(t *testing.T) (*store.Store, string, store.Document) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping integration test")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	st := store.New(pool)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE users, workspaces, workspace_members, documents, chunks RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice@example.com", "h")
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, u.ID, "WS", "ws")
	if err != nil {
		t.Fatalf("workspace: %v", err)
	}
	doc, err := st.CreateDocument(ctx, u.ID, ws.ID, "Doc", "some text to ingest", -1)
	if err != nil {
		t.Fatalf("document: %v", err)
	}
	return st, u.ID, doc
}

// documentAfter fetches the document's current row.
func documentAfter(t *testing.T, st *store.Store, userID string, doc store.Document) store.Document {
	t.Helper()
	docs, err := st.ListDocuments(context.Background(), userID, doc.WorkspaceID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(docs) != 1 {
		t.Fatalf("got %d documents, want 1", len(docs))
	}
	return docs[0]
}

func TestWorkerProcess(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping integration test")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	st := store.New(pool)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE users, workspaces, workspace_members, documents, chunks RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice@example.com", "h")
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, u.ID, "WS", "ws")
	if err != nil {
		t.Fatalf("workspace: %v", err)
	}
	doc, err := st.CreateDocument(ctx, u.ID, ws.ID, "Doc", "some text to ingest", -1)
	if err != nil {
		t.Fatalf("document: %v", err)
	}

	// Fake AI service returns a fixed chunk count.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"chunk_count": 3}`))
	}))
	defer srv.Close()

	worker := ingest.NewWorker(nil, st, ai.NewClient(srv.URL, ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.Process(ctx, doc.ID)

	docs, err := st.ListDocuments(ctx, u.ID, ws.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(docs) != 1 || docs[0].Status != "ready" || docs[0].ChunkCount != 3 {
		t.Fatalf("after process: %+v, want ready/3", docs)
	}
}

func TestWorkerRecoverRequeuesPending(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping integration test")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	st := store.New(pool)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE users, workspaces, workspace_members, documents, chunks RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice@example.com", "h")
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, u.ID, "WS", "ws")
	if err != nil {
		t.Fatalf("workspace: %v", err)
	}
	doc, err := st.CreateDocument(ctx, u.ID, ws.ID, "Doc", "text", -1) // stays pending
	if err != nil {
		t.Fatalf("document: %v", err)
	}

	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})

	worker := ingest.NewWorker(rdb, st, ai.NewClient("http://unused", ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.Recover(ctx)

	queued, err := rdb.LRange(ctx, "ragdesk:ingest", 0, -1).Result()
	if err != nil {
		t.Fatalf("lrange: %v", err)
	}
	if len(queued) != 1 || queued[0] != doc.ID {
		t.Fatalf("queue = %v, want [%s]", queued, doc.ID)
	}
}

// slepyAI mimics a Render free-tier AI service: /ingest answers with the given
// statuses in order (0 = success), /healthz always succeeds.
type sleepyAI struct {
	ingestStatus []int
	ingestCalls  atomic.Int32
	healthCalls  atomic.Int32
}

func (m *sleepyAI) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			m.healthCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		case "/ingest":
			n := int(m.ingestCalls.Add(1))
			if n <= len(m.ingestStatus) && m.ingestStatus[n-1] != 0 {
				w.WriteHeader(m.ingestStatus[n-1])
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"chunk_count":2}`)
		}
	}))
}

func newFastClient(url string) *ai.Client {
	c := ai.NewClient(url, "")
	c.Backoff = time.Millisecond
	return c
}

func TestWorkerRetriesTransientIngestFailure(t *testing.T) {
	st, userID, doc := newDocFixture(t)
	// The client's own three attempts all hit 502 (-> ErrUnavailable), then
	// the worker's second attempt succeeds on the fourth POST overall.
	mock := &sleepyAI{ingestStatus: []int{502, 502, 502}}
	srv := mock.server()
	defer srv.Close()

	worker := ingest.NewWorker(nil, st, newFastClient(srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.RetryDelays = []time.Duration{0}
	worker.Process(context.Background(), doc.ID)

	got := documentAfter(t, st, userID, doc)
	if got.Status != "ready" || got.ChunkCount != 2 {
		t.Fatalf("after process: %+v, want ready/2", got)
	}
	if calls := mock.ingestCalls.Load(); calls != 4 {
		t.Fatalf("ingest POSTs = %d, want 4 (3 failed client attempts, then success)", calls)
	}
	if calls := mock.healthCalls.Load(); calls != 1 {
		t.Fatalf("healthz calls = %d, want 1 (wake in the first client round only)", calls)
	}
}

func TestWorkerMarksFailedAfterRetriesExhausted(t *testing.T) {
	st, userID, doc := newDocFixture(t)
	mock := &sleepyAI{ingestStatus: []int{502, 502, 502, 502, 502, 502}}
	srv := mock.server()
	defer srv.Close()

	worker := ingest.NewWorker(nil, st, newFastClient(srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.RetryDelays = []time.Duration{0}
	worker.Process(context.Background(), doc.ID)

	got := documentAfter(t, st, userID, doc)
	if got.Status != "failed" {
		t.Fatalf("status = %q, want failed", got.Status)
	}
	if !strings.Contains(got.Error, "unavailable") {
		t.Fatalf("error = %q, want it to mention unavailability", got.Error)
	}
	if calls := mock.ingestCalls.Load(); calls != 6 {
		t.Fatalf("ingest POSTs = %d, want 6 (2 worker attempts x 3 client attempts)", calls)
	}
}

func TestWorkerMarksFailedImmediatelyOnPermanentError(t *testing.T) {
	st, userID, doc := newDocFixture(t)
	mock := &sleepyAI{ingestStatus: []int{http.StatusInternalServerError}}
	srv := mock.server()
	defer srv.Close()

	worker := ingest.NewWorker(nil, st, newFastClient(srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.RetryDelays = []time.Duration{0}
	worker.Process(context.Background(), doc.ID)

	got := documentAfter(t, st, userID, doc)
	if got.Status != "failed" {
		t.Fatalf("status = %q, want failed", got.Status)
	}
	if calls := mock.ingestCalls.Load(); calls != 1 {
		t.Fatalf("ingest POSTs = %d, want 1 (no retry on permanent errors)", calls)
	}
	if calls := mock.healthCalls.Load(); calls != 0 {
		t.Fatalf("healthz calls = %d, want 0", calls)
	}
}
