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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/ingest"
	"github.com/thefcan/ragdesk/api/internal/store"
)

// newDocFixture prepares a clean store holding one pending document and
// returns the store, its pool, the owning user id and the document.
func newDocFixture(t *testing.T) (*store.Store, *pgxpool.Pool, string, store.Document) {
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
		`TRUNCATE users, workspaces, workspace_members, documents, chunks, jobs RESTART IDENTITY CASCADE`); err != nil {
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
	return st, pool, u.ID, doc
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
	st, _, userID, doc := newDocFixture(t)

	// Fake AI service returns a fixed chunk count.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"chunk_count": 3}`))
	}))
	defer srv.Close()

	worker := ingest.NewWorker(st, ai.NewClient(srv.URL, ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.Process(context.Background(), doc.ID)

	got := documentAfter(t, st, userID, doc)
	if got.Status != "ready" || got.ChunkCount != 3 {
		t.Fatalf("after process: %+v, want ready/3", got)
	}
}

// TestQueueRoundTripThroughDispatch drives the Postgres-backed queue end to
// end: enqueue, claim (which deletes the row), dispatch, document ready.
func TestQueueRoundTripThroughDispatch(t *testing.T) {
	st, pool, userID, doc := newDocFixture(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"chunk_count": 2}`))
	}))
	defer srv.Close()

	if err := ingest.NewQueue(st).Enqueue(ctx, doc.ID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	job, err := st.ClaimJob(ctx)
	if err != nil || job == nil {
		t.Fatalf("claim = %+v, %v", job, err)
	}
	if job.Kind != ingest.KindIngest || !strings.Contains(string(job.Payload), doc.ID) {
		t.Fatalf("job = %+v", job)
	}
	// Claiming removed the row; nothing else is due.
	if second, _ := st.ClaimJob(ctx); second != nil {
		t.Fatalf("second claim = %+v, want nil", second)
	}

	worker := ingest.NewWorker(st, ai.NewClient(srv.URL, ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.Dispatch(ctx, *job)

	got := documentAfter(t, st, userID, doc)
	if got.Status != "ready" || got.ChunkCount != 2 {
		t.Fatalf("after dispatch: %+v, want ready/2", got)
	}

	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&left); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if left != 0 {
		t.Fatalf("jobs left = %d, want 0", left)
	}
}

func TestWorkerRecoverRequeuesPending(t *testing.T) {
	st, pool, _, doc := newDocFixture(t) // stays pending
	ctx := context.Background()

	worker := ingest.NewWorker(st, ai.NewClient("http://unused", ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.Recover(ctx)

	var kind, payload string
	if err := pool.QueryRow(ctx, `SELECT kind, payload::text FROM jobs`).Scan(&kind, &payload); err != nil {
		t.Fatalf("job row: %v", err)
	}
	if kind != ingest.KindIngest || !strings.Contains(payload, doc.ID) {
		t.Fatalf("recovered job = %s %s, want ingest for %s", kind, payload, doc.ID)
	}
}

// TestCrawlSitemapFansOutAndIngestsPages drives a full crawl: the sitemap job
// fans out into page jobs, pages are extracted and stored as documents, their
// ingest jobs run, and a re-crawl refreshes instead of duplicating.
func TestCrawlSitemapFansOutAndIngestsPages(t *testing.T) {
	st, pool, userID, seedDoc := newDocFixture(t)
	ctx := context.Background()

	// The fixture's pending upload would interfere with counting; finish it.
	if err := st.MarkDocumentReady(ctx, seedDoc.ID, 1); err != nil {
		t.Fatalf("seed ready: %v", err)
	}

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0"?><urlset><url><loc>`+
				"http://"+r.Host+`/a</loc></url><url><loc>http://`+r.Host+`/b</loc></url></urlset>`)
		case "/a":
			_, _ = io.WriteString(w, `<html><head><title>Page A</title></head><body><p>Alpha content here.</p></body></html>`)
		case "/b":
			_, _ = io.WriteString(w, `<html><head><title>Page B</title></head><body><p>Beta content here.</p></body></html>`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer site.Close()

	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"chunk_count":1}`)
	}))
	defer aiSrv.Close()

	worker := ingest.NewWorker(st, ai.NewClient(aiSrv.URL, ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.Fetcher.AllowPrivate = true // the fake site lives on localhost

	if err := ingest.NewQueue(st).EnqueueCrawl(ctx, seedDoc.WorkspaceID, site.URL+"/sitemap.xml", false); err != nil {
		t.Fatalf("enqueue crawl: %v", err)
	}
	// Drain the queue: sitemap -> 2 page crawls -> 2 ingests.
	for i := 0; i < 20; i++ {
		job, err := st.ClaimJob(ctx)
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if job == nil {
			break
		}
		worker.Dispatch(ctx, *job)
	}

	docs, err := st.ListDocuments(ctx, userID, seedDoc.WorkspaceID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(docs) != 3 { // seed upload + two crawled pages
		t.Fatalf("documents = %d, want 3: %+v", len(docs), docs)
	}
	crawled := map[string]store.Document{}
	for _, d := range docs {
		if d.SourceType == "crawl" {
			crawled[d.Title] = d
		}
	}
	if len(crawled) != 2 {
		t.Fatalf("crawled docs = %v, want Page A and Page B", crawled)
	}
	for _, title := range []string{"Page A", "Page B"} {
		d := crawled[title]
		if d.Status != "ready" || d.SourceURL == "" {
			t.Fatalf("crawled %q = %+v, want ready with source_url", title, d)
		}
	}

	// Re-crawling page A refreshes the same document (no duplicate row).
	if err := ingest.NewQueue(st).EnqueueCrawl(ctx, seedDoc.WorkspaceID, site.URL+"/a", true); err != nil {
		t.Fatalf("re-crawl enqueue: %v", err)
	}
	for i := 0; i < 5; i++ {
		job, _ := st.ClaimJob(ctx)
		if job == nil {
			break
		}
		worker.Dispatch(ctx, *job)
	}
	var docCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM documents WHERE workspace_id = $1`, seedDoc.WorkspaceID).Scan(&docCount); err != nil {
		t.Fatalf("count: %v", err)
	}
	if docCount != 3 {
		t.Fatalf("after re-crawl documents = %d, want still 3 (upsert, not duplicate)", docCount)
	}
}

// sleepyAI mimics a Render free-tier AI service: /ingest answers with the given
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
	st, _, userID, doc := newDocFixture(t)
	// The client's own three attempts all hit 502 (-> ErrUnavailable), then
	// the worker's second attempt succeeds on the fourth POST overall.
	mock := &sleepyAI{ingestStatus: []int{502, 502, 502}}
	srv := mock.server()
	defer srv.Close()

	worker := ingest.NewWorker(st, newFastClient(srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	st, _, userID, doc := newDocFixture(t)
	mock := &sleepyAI{ingestStatus: []int{502, 502, 502, 502, 502, 502}}
	srv := mock.server()
	defer srv.Close()

	worker := ingest.NewWorker(st, newFastClient(srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	st, _, userID, doc := newDocFixture(t)
	mock := &sleepyAI{ingestStatus: []int{http.StatusInternalServerError}}
	srv := mock.server()
	defer srv.Close()

	worker := ingest.NewWorker(st, newFastClient(srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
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
