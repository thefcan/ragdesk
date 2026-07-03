package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/redis/go-redis/v9"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/auth"
	"github.com/thefcan/ragdesk/api/internal/billing"
	"github.com/thefcan/ragdesk/api/internal/server"
	"github.com/thefcan/ragdesk/api/internal/store"
)

func newTestServer(t *testing.T, aiURL string) http.Handler {
	h, _ := newTestServerAndPool(t, aiURL)
	return h
}

// newTestServerAndPool builds the test server and also returns the pool, so
// tests that need to seed rows directly (e.g. plan-limit fixtures) can do so.
func newTestServerAndPool(t *testing.T, aiURL string) (http.Handler, *pgxpool.Pool) {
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
		`TRUNCATE users, workspaces, workspace_members, documents, chunks, usage_counters, processed_webhook_events RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
	t.Cleanup(func() { _ = rdb.Close() })
	// Rate-limit counters live in Redis and are keyed by path+IP, which every
	// httptest request shares — clear them so one test's auth requests cannot
	// 429 the next test's registration. Fail open like the limiter itself:
	// without a Redis (CI runs none) nothing is counted, so nothing needs
	// clearing.
	iter := rdb.Scan(context.Background(), 0, "rl:*", 0).Iterator()
	for iter.Next(context.Background()) {
		_ = rdb.Del(context.Background(), iter.Val()).Err()
	}
	_ = iter.Err()
	iss := auth.NewIssuer("test-secret", time.Hour)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := server.New(st, rdb, iss, ai.NewClient(aiURL, ""), billing.Noop{}, []string{"*"}, "http://localhost:3000", log).Handler()
	return h, pool
}

func TestMetricsEndpoint(t *testing.T) {
	h := newTestServer(t, "")

	// Exercise a route so a per-route HTTP metric is recorded.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ragdesk_http_requests_total") {
		t.Fatal("/metrics is missing the ragdesk_http_requests_total series")
	}
}

func TestAPIDocs(t *testing.T) {
	h := newTestServer(t, "")

	spec := httptest.NewRecorder()
	h.ServeHTTP(spec, httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil))
	if spec.Code != http.StatusOK {
		t.Fatalf("/openapi.yaml status = %d, want 200", spec.Code)
	}
	if !strings.Contains(spec.Body.String(), "openapi:") {
		t.Fatal("/openapi.yaml does not look like an OpenAPI document")
	}

	docs := httptest.NewRecorder()
	h.ServeHTTP(docs, httptest.NewRequest(http.MethodGet, "/docs", nil))
	if docs.Code != http.StatusOK {
		t.Fatalf("/docs status = %d, want 200", docs.Code)
	}
	if !strings.Contains(docs.Body.String(), "swagger-ui") {
		t.Fatal("/docs is not rendering Swagger UI")
	}
}

func doJSON(t *testing.T, h http.Handler, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

func TestAuthAndWorkspaceHTTP(t *testing.T) {
	h := newTestServer(t, "http://unused")
	cred := map[string]any{"email": "alice@example.com", "password": "supersecret"}

	// Register -> 201 with a token and a bootstrapped workspace.
	code, body := doJSON(t, h, http.MethodPost, "/auth/register", "", cred)
	if code != http.StatusCreated {
		t.Fatalf("register status = %d, body %v", code, body)
	}
	token, _ := body["token"].(string)
	if token == "" {
		t.Fatal("register returned no token")
	}

	// Workspace list without a token -> 401.
	if code, _ := doJSON(t, h, http.MethodGet, "/workspaces", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list status = %d, want 401", code)
	}

	// Authenticated list -> the single bootstrapped workspace.
	code, body = doJSON(t, h, http.MethodGet, "/workspaces", token, nil)
	if code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	if wss, _ := body["workspaces"].([]any); len(wss) != 1 {
		t.Fatalf("got %d workspaces, want 1", len(wss))
	}

	// Login with the right password -> 200 + token.
	if code, body := doJSON(t, h, http.MethodPost, "/auth/login", "", cred); code != http.StatusOK || body["token"] == "" {
		t.Fatalf("login status = %d, body %v", code, body)
	}

	// Login with a wrong password -> 401.
	bad := map[string]any{"email": "alice@example.com", "password": "nope"}
	if code, _ := doJSON(t, h, http.MethodPost, "/auth/login", "", bad); code != http.StatusUnauthorized {
		t.Fatalf("bad login status = %d, want 401", code)
	}

	// Create a second workspace -> 201.
	if code, _ := doJSON(t, h, http.MethodPost, "/workspaces", token, map[string]any{"name": "Team Space"}); code != http.StatusCreated {
		t.Fatalf("create workspace status = %d, want 201", code)
	}
}

func TestDocumentSizeLimit(t *testing.T) {
	h := newTestServer(t, "http://unused")
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	ws, _ := body["workspace"].(map[string]any)
	wsID, _ := ws["id"].(string)
	if token == "" || wsID == "" {
		t.Fatalf("register did not return token/workspace: %v", body)
	}

	big := strings.Repeat("a", (1<<20)+1) // just over 1 MiB
	code, _ := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/documents", token,
		map[string]any{"title": "big", "content": big})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized document status = %d, want 413", code)
	}
}

func TestChatStreaming(t *testing.T) {
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"sources","sources":[{"document_id":"d","title":"Doc","snippet":"x"}]}`+"\n")
		_, _ = io.WriteString(w, `{"type":"token","content":"Hello"}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h := newTestServer(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	ws, _ := body["workspace"].(map[string]any)
	wsID, _ := ws["id"].(string)
	if token == "" || wsID == "" {
		t.Fatalf("register did not return token/workspace: %v", body)
	}

	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(`{"question":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d", rec.Code)
	}
	out := rec.Body.String()
	for _, want := range []string{`"type":"sources"`, `"content":"Hello"`, `"type":"done"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("stream missing %q; got %s", want, out)
		}
	}

	// A non-member must not be able to query the workspace.
	req2 := httptest.NewRequest(http.MethodPost, "/workspaces/00000000-0000-0000-0000-000000000000/chat", strings.NewReader(`{"question":"hi"}`))
	req2.Header.Set("Authorization", "Bearer "+token)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("foreign workspace chat status = %d, want 404", rec2.Code)
	}
}

// TestChatStreamIsNotBuffered guards the streaming path: tokens must reach the
// client while the AI service is still producing, not after the handler
// returns. It fails if the chat route is ever wrapped in buffering middleware
// such as http.TimeoutHandler.
func TestChatStreamIsNotBuffered(t *testing.T) {
	const holdBack = 750 * time.Millisecond
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"token","content":"early"}`+"\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		time.Sleep(holdBack)
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h := newTestServer(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	ws, _ := body["workspace"].(map[string]any)
	wsID, _ := ws["id"].(string)
	if token == "" || wsID == "" {
		t.Fatalf("register did not return token/workspace: %v", body)
	}

	// Streaming needs a real connection; httptest.NewRecorder only shows the
	// final body, so serve over TCP and read the response incrementally.
	srv := httptest.NewServer(h)
	defer srv.Close()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/workspaces/"+wsID+"/chat", strings.NewReader(`{"question":"hi"}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d, want 200", resp.StatusCode)
	}

	rd := bufio.NewReader(resp.Body)
	first, err := rd.ReadString('\n')
	if err != nil {
		t.Fatalf("read first line: %v", err)
	}
	firstAt := time.Now()
	if !strings.Contains(first, `"early"`) {
		t.Fatalf("first line = %q, want the early token", first)
	}
	rest, err := io.ReadAll(rd)
	if err != nil {
		t.Fatalf("read rest: %v", err)
	}
	if !strings.Contains(string(rest), `"type":"done"`) {
		t.Fatalf("stream missing done event; got %q", rest)
	}
	// Measure the gap BETWEEN the two lines, not from the request start:
	// pre-handler latency (e.g. the rate limiter dialing an absent Redis in
	// CI) must not count. Streamed, the gap tracks the server's holdBack;
	// buffered, both lines arrive together and the gap collapses to ~0.
	if gap := time.Since(firstAt); gap < holdBack/2 {
		t.Fatalf("done arrived only %v after the first token (want >= %v); the chat stream is being buffered", gap, holdBack/2)
	}
}

func TestChatForwardsSanitizedHistory(t *testing.T) {
	turns := make(chan int, 1)
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			History []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"history"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		turns <- len(body.History)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"token","content":"ok"}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h := newTestServer(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	ws, _ := body["workspace"].(map[string]any)
	wsID, _ := ws["id"].(string)

	// Two valid turns, plus an unknown role and a blank turn that must be dropped.
	payload := `{"question":"and on Pro?","history":[` +
		`{"role":"user","content":"How many docs on Free?"},` +
		`{"role":"assistant","content":"25 documents."},` +
		`{"role":"system","content":"drop me"},` +
		`{"role":"user","content":"   "}]}`
	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d", rec.Code)
	}
	select {
	case n := <-turns:
		if n != 2 {
			t.Fatalf("AI service received %d history turns, want 2 (invalid role + blank dropped)", n)
		}
	default:
		t.Fatal("AI service was not called")
	}
}

// TestChatWakesSleepingAIAndMetersOnce drives the full router against an AI
// service whose first response is the instant 502 a sleeping free-tier
// instance produces: the api must wake it (GET /healthz), retry, stream the
// answer — and meter the message exactly once despite the internal retry.
func TestChatWakesSleepingAIAndMetersOnce(t *testing.T) {
	var chatCalls, healthCalls int32
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			atomic.AddInt32(&healthCalls, 1)
			w.WriteHeader(http.StatusOK)
		case "/chat":
			if atomic.AddInt32(&chatCalls, 1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = io.WriteString(w, `{"type":"sources","sources":[]}`+"\n")
			_, _ = io.WriteString(w, `{"type":"token","content":"Hello"}`+"\n")
			_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
		}
	}))
	defer aiSrv.Close()

	h, pool := newTestServerAndPool(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	ws, _ := body["workspace"].(map[string]any)
	wsID, _ := ws["id"].(string)
	if token == "" || wsID == "" {
		t.Fatalf("register did not return token/workspace: %v", body)
	}

	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(`{"question":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d, want 200", rec.Code)
	}
	out := rec.Body.String()
	for _, want := range []string{`{"type":"status","content":"waking"}`, `"content":"Hello"`, `"type":"done"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("stream missing %s; got %s", want, out)
		}
	}
	if strings.Contains(out, `"type":"error"`) {
		t.Fatalf("unexpected error event: %s", out)
	}
	if got := atomic.LoadInt32(&chatCalls); got != 2 {
		t.Fatalf("AI /chat calls = %d, want 2 (fail, then retry after wake)", got)
	}
	if got := atomic.LoadInt32(&healthCalls); got != 1 {
		t.Fatalf("AI /healthz calls = %d, want 1", got)
	}

	// The internal retry must not double-meter the message.
	var count int
	err := pool.QueryRow(context.Background(),
		`SELECT count FROM usage_counters WHERE workspace_id = $1 AND metric = 'chat_messages'`, wsID).Scan(&count)
	if err != nil {
		t.Fatalf("usage query: %v", err)
	}
	if count != 1 {
		t.Fatalf("chat_messages usage = %d, want exactly 1", count)
	}
}

func TestChatQuestionSizeLimit(t *testing.T) {
	h := newTestServer(t, "http://unused")
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	ws, _ := body["workspace"].(map[string]any)
	wsID, _ := ws["id"].(string)

	big := strings.Repeat("q", (4<<10)+1) // just over 4 KiB
	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat",
		strings.NewReader(`{"question":"`+big+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized question status = %d, want 413", rec.Code)
	}
}
