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
		`TRUNCATE users, workspaces, workspace_members, documents, chunks, usage_counters, processed_webhook_events, jobs RESTART IDENTITY CASCADE`); err != nil {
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
	if strings.Contains(first, `"meta"`) { // conversation id announcement precedes tokens
		if first, err = rd.ReadString('\n'); err != nil {
			t.Fatalf("read token line: %v", err)
		}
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

// metaConversationID extracts the conversation id from the stream's meta event.
func metaConversationID(t *testing.T, stream string) string {
	t.Helper()
	for _, line := range strings.Split(stream, "\n") {
		var ev struct {
			Type           string `json:"type"`
			ConversationID string `json:"conversation_id"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "meta" {
			return ev.ConversationID
		}
	}
	t.Fatalf("stream has no meta event: %s", stream)
	return ""
}

// TestChatCreatesAndResumesConversation covers the server-side history flow:
// the first message opens a thread (meta event), turns are persisted, and a
// follow-up with conversation_id gets its context from the transcript.
func TestChatCreatesAndResumesConversation(t *testing.T) {
	turns := make(chan int, 2)
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			History []struct{ Role, Content string } `json:"history"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		turns <- len(body.History)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"sources","sources":[{"document_id":"d","title":"Doc","snippet":"x"}]}`+"\n")
		_, _ = io.WriteString(w, `{"type":"token","content":"Answer."}`+"\n")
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

	send := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// First message: no conversation_id -> a thread is opened server-side.
	rec := send(`{"question":"What is the refund window?"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("first chat status = %d", rec.Code)
	}
	convID := metaConversationID(t, rec.Body.String())
	if convID == "" {
		t.Fatal("meta event carried no conversation id")
	}
	if n := <-turns; n != 0 {
		t.Fatalf("first message sent %d history turns, want 0", n)
	}

	// Follow-up in the same thread: history is rebuilt from the transcript.
	rec = send(`{"question":"And for annual plans?","conversation_id":"` + convID + `"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("follow-up status = %d", rec.Code)
	}
	if got := metaConversationID(t, rec.Body.String()); got != convID {
		t.Fatalf("follow-up meta conversation = %s, want %s", got, convID)
	}
	if n := <-turns; n != 2 {
		t.Fatalf("follow-up sent %d history turns, want 2 (user+assistant)", n)
	}

	// The transcript now holds all four turns, with citations on answers.
	code, out := doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/conversations/"+convID, token, nil)
	if code != http.StatusOK {
		t.Fatalf("get conversation status = %d", code)
	}
	msgs, _ := out["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("transcript has %d messages, want 4", len(msgs))
	}
	last, _ := msgs[3].(map[string]any)
	if last["role"] != "assistant" || last["sources"] == nil {
		t.Fatalf("last turn = %v, want an assistant turn with sources", last)
	}

	// And the thread shows up in the listing with a derived title.
	code, out = doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/conversations", token, nil)
	if code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	convs, _ := out["conversations"].([]any)
	if len(convs) != 1 {
		t.Fatalf("listed %d conversations, want 1", len(convs))
	}
	first, _ := convs[0].(map[string]any)
	if first["title"] != "What is the refund window?" {
		t.Fatalf("title = %v, want the opening question", first["title"])
	}
}

// TestChatFailedAnswerIsNotPersisted keeps failed turns out of the transcript
// and dedups the user turn when the same question is retried.
func TestChatFailedAnswerIsNotPersisted(t *testing.T) {
	var calls atomic.Int32
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError) // permanent -> no wake/retry
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"sources","sources":[]}`+"\n")
		_, _ = io.WriteString(w, `{"type":"token","content":"Recovered."}`+"\n")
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

	send := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Failing first attempt: user turn persisted, assistant turn NOT.
	rec := send(`{"question":"Will this fail?"}`)
	convID := metaConversationID(t, rec.Body.String())
	if !strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatalf("expected an error event, got %s", rec.Body.String())
	}
	code, out := doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/conversations/"+convID, token, nil)
	if code != http.StatusOK {
		t.Fatalf("get conversation status = %d", code)
	}
	msgs, _ := out["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("after failure transcript has %d messages, want 1 (just the user turn)", len(msgs))
	}

	// Retry of the same question: user turn must not duplicate.
	rec = send(`{"question":"Will this fail?","conversation_id":"` + convID + `"}`)
	if strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatalf("retry should have succeeded, got %s", rec.Body.String())
	}
	_, out = doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/conversations/"+convID, token, nil)
	msgs, _ = out["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("after retry transcript has %d messages, want 2 (deduped user + assistant)", len(msgs))
	}
}

// TestConversationTenantIsolationHTTP keeps one tenant's threads invisible to another.
func TestConversationTenantIsolationHTTP(t *testing.T) {
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"token","content":"ok"}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h := newTestServer(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	aliceToken, _ := body["token"].(string)
	ws, _ := body["workspace"].(map[string]any)
	aliceWS, _ := ws["id"].(string)

	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+aliceWS+"/chat", strings.NewReader(`{"question":"secret"}`))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	convID := metaConversationID(t, rec.Body.String())

	_, body = doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "mallory@example.com", "password": "supersecret",
	})
	malloryToken, _ := body["token"].(string)
	malloryWS, _ := body["workspace"].(map[string]any)["id"].(string)

	// Mallory cannot see or delete Alice's thread — via Alice's workspace id
	// (not a member) or her own (wrong workspace).
	for _, path := range []string{
		"/workspaces/" + aliceWS + "/conversations",
		"/workspaces/" + aliceWS + "/conversations/" + convID,
		"/workspaces/" + malloryWS + "/conversations/" + convID,
	} {
		if code, _ := doJSON(t, h, http.MethodGet, path, malloryToken, nil); code != http.StatusNotFound {
			t.Fatalf("GET %s as mallory = %d, want 404", path, code)
		}
	}
	if code, _ := doJSON(t, h, http.MethodDelete, "/workspaces/"+malloryWS+"/conversations/"+convID, malloryToken, nil); code != http.StatusNotFound {
		t.Fatalf("foreign delete = %d, want 404", code)
	}
	// Chatting into someone else's conversation id is a 404 too.
	req = httptest.NewRequest(http.MethodPost, "/workspaces/"+malloryWS+"/chat",
		strings.NewReader(`{"question":"peek","conversation_id":"`+convID+`"}`))
	req.Header.Set("Authorization", "Bearer "+malloryToken)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("chat into foreign conversation = %d, want 404", rec.Code)
	}

	// The owner can delete their thread.
	if code, _ := doJSON(t, h, http.MethodDelete, "/workspaces/"+aliceWS+"/conversations/"+convID, aliceToken, nil); code != http.StatusNoContent {
		t.Fatalf("owner delete = %d, want 204", code)
	}
}

// publicChat posts to the widget endpoint with the given Origin header.
func publicChat(t *testing.T, h http.Handler, origin, payload string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/public/chat", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestWidgetPublicChatFlow covers the embed path end to end: mint a key,
// chat from an allowed origin without any auth, resume the same widget
// conversation, and see the thread land in the owner's conversation list.
func TestWidgetPublicChatFlow(t *testing.T) {
	turns := make(chan int, 2)
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			History []struct{ Role, Content string } `json:"history"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		turns <- len(body.History)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"sources","sources":[]}`+"\n")
		_, _ = io.WriteString(w, `{"type":"token","content":"Widget answer."}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h := newTestServer(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	wsID, _ := body["workspace"].(map[string]any)["id"].(string)

	code, keyBody := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/widget-keys", token,
		map[string]any{"name": "Docs", "allowed_origins": []string{"https://Docs.Acme.com/"}})
	if code != http.StatusCreated {
		t.Fatalf("create key status = %d, body %v", code, keyBody)
	}
	widgetKey, _ := keyBody["key"].(string)
	origins, _ := keyBody["allowed_origins"].([]any)
	if len(origins) != 1 || origins[0] != "https://docs.acme.com" {
		t.Fatalf("origins = %v, want normalized https://docs.acme.com", origins)
	}

	// Visitor asks from the allowed origin — no Authorization header at all.
	rec := publicChat(t, h, "https://docs.acme.com",
		`{"widget_key":"`+widgetKey+`","question":"How do I install?"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("public chat status = %d, body %s", rec.Code, rec.Body.String())
	}
	convID := metaConversationID(t, rec.Body.String())
	if !strings.Contains(rec.Body.String(), "Widget answer.") {
		t.Fatalf("stream missing the answer: %s", rec.Body.String())
	}
	if n := <-turns; n != 0 {
		t.Fatalf("first widget question sent %d history turns, want 0", n)
	}

	// Follow-up resumes the widget thread with server-side history.
	rec = publicChat(t, h, "https://docs.acme.com",
		`{"widget_key":"`+widgetKey+`","question":"And after that?","conversation_id":"`+convID+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("widget follow-up status = %d", rec.Code)
	}
	if n := <-turns; n != 2 {
		t.Fatalf("widget follow-up sent %d history turns, want 2", n)
	}

	// The owner sees the widget thread, tagged with its source.
	code, out := doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/conversations", token, nil)
	if code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	convs, _ := out["conversations"].([]any)
	if len(convs) != 1 {
		t.Fatalf("owner sees %d conversations, want 1", len(convs))
	}
	if src := convs[0].(map[string]any)["source"]; src != "widget" {
		t.Fatalf("conversation source = %v, want widget", src)
	}
}

// TestWidgetPublicChatGates locks down the public endpoint: origin allowlist,
// unknown/revoked keys, in-app thread isolation and the plan quota.
func TestWidgetPublicChatGates(t *testing.T) {
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"token","content":"ok"}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h, pool := newTestServerAndPool(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	wsID, _ := body["workspace"].(map[string]any)["id"].(string)

	_, keyBody := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/widget-keys", token,
		map[string]any{"name": "Docs", "allowed_origins": []string{"https://docs.acme.com"}})
	widgetKey, _ := keyBody["key"].(string)
	keyID, _ := keyBody["id"].(string)

	ask := `{"widget_key":"` + widgetKey + `","question":"hi"}`

	if rec := publicChat(t, h, "", ask); rec.Code != http.StatusForbidden {
		t.Fatalf("missing origin status = %d, want 403", rec.Code)
	}
	if rec := publicChat(t, h, "https://evil.example.com", ask); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong origin status = %d, want 403", rec.Code)
	}
	if rec := publicChat(t, h, "https://docs.acme.com", `{"widget_key":"rdw_nope","question":"hi"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown key status = %d, want 401", rec.Code)
	}

	// An in-app conversation id must never resolve on the public path.
	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(`{"question":"private"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	appConv := metaConversationID(t, rec.Body.String())
	if rec := publicChat(t, h, "https://docs.acme.com",
		`{"widget_key":"`+widgetKey+`","question":"peek","conversation_id":"`+appConv+`"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("in-app thread via widget status = %d, want 404", rec.Code)
	}

	// Quota: seed the workspace to its monthly cap and expect 402.
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO usage_counters (workspace_id, period, metric, count) VALUES ($1, $2, 'chat_messages', 1000000)
		 ON CONFLICT (workspace_id, period, metric) DO UPDATE SET count = EXCLUDED.count`,
		wsID, time.Now().UTC().Format("2006-01")); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	if rec := publicChat(t, h, "https://docs.acme.com", ask); rec.Code != http.StatusPaymentRequired {
		t.Fatalf("over-quota status = %d, want 402", rec.Code)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM usage_counters WHERE workspace_id = $1`, wsID); err != nil {
		t.Fatalf("reset usage: %v", err)
	}

	// Revoked keys stop working immediately.
	if code, _ := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/widget-keys/"+keyID+"/revoke", token, nil); code != http.StatusNoContent {
		t.Fatalf("revoke status = %d, want 204", code)
	}
	if rec := publicChat(t, h, "https://docs.acme.com", ask); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key status = %d, want 401", rec.Code)
	}

	// Management requires owner/admin: a fresh outsider cannot mint keys here.
	_, body = doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "mallory@example.com", "password": "supersecret",
	})
	malloryToken, _ := body["token"].(string)
	if code, _ := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/widget-keys", malloryToken,
		map[string]any{"name": "x", "allowed_origins": []string{"https://a.example"}}); code != http.StatusNotFound {
		t.Fatalf("outsider create key status = %d, want 404", code)
	}
	// Bad origins are rejected up front.
	if code, _ := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/widget-keys", token,
		map[string]any{"name": "x", "allowed_origins": []string{"ftp://files.acme.com"}}); code != http.StatusBadRequest {
		t.Fatalf("ftp origin status = %d, want 400", code)
	}
}

// v1Request hits the programmatic API with an rd_live_ secret.
func v1Request(t *testing.T, h http.Handler, method, path, secret, payload string) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if payload != "" {
		body = strings.NewReader(payload)
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestV1APIKeyFlow exercises the programmatic surface end to end: mint a key
// (secret shown once), push a document, chat with follow-up context, and see
// the api-sourced thread in the owner's list.
func TestV1APIKeyFlow(t *testing.T) {
	turns := make(chan int, 2)
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			History []struct{ Role, Content string } `json:"history"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		turns <- len(body.History)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"sources","sources":[]}`+"\n")
		_, _ = io.WriteString(w, `{"type":"token","content":"API answer."}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h := newTestServer(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	wsID, _ := body["workspace"].(map[string]any)["id"].(string)

	code, keyBody := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/api-keys", token,
		map[string]any{"name": "CI", "scopes": []string{"chat", "documents"}})
	if code != http.StatusCreated {
		t.Fatalf("create key status = %d, body %v", code, keyBody)
	}
	secret, _ := keyBody["key"].(string)
	if !strings.HasPrefix(secret, "rd_live_") {
		t.Fatalf("secret = %q", secret)
	}
	// Listings never reveal the secret again.
	_, listBody := doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/api-keys", token, nil)
	items, _ := listBody["api_keys"].([]any)
	if len(items) != 1 {
		t.Fatalf("api_keys = %v", listBody)
	}
	if k, _ := items[0].(map[string]any); k["key"] != nil && k["key"] != "" {
		t.Fatalf("listing leaked the secret: %v", k["key"])
	}

	// Push a document programmatically (a docs pipeline would do this in CI).
	rec := v1Request(t, h, http.MethodPost, "/v1/documents", secret,
		`{"title":"Guide","content":"install with npm"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("v1 create document status = %d, body %s", rec.Code, rec.Body.String())
	}
	rec = v1Request(t, h, http.MethodGet, "/v1/documents", secret, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Guide"`) {
		t.Fatalf("v1 list status = %d, body %s", rec.Code, rec.Body.String())
	}

	// Chat + follow-up with server-side history under source=api.
	rec = v1Request(t, h, http.MethodPost, "/v1/chat", secret, `{"question":"How to install?"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("v1 chat status = %d, body %s", rec.Code, rec.Body.String())
	}
	convID := metaConversationID(t, rec.Body.String())
	if n := <-turns; n != 0 {
		t.Fatalf("first api question sent %d history turns, want 0", n)
	}
	rec = v1Request(t, h, http.MethodPost, "/v1/chat", secret,
		`{"question":"And then?","conversation_id":"`+convID+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("v1 follow-up status = %d", rec.Code)
	}
	if n := <-turns; n != 2 {
		t.Fatalf("api follow-up sent %d history turns, want 2", n)
	}

	code, out := doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/conversations", token, nil)
	if code != http.StatusOK {
		t.Fatalf("owner list status = %d", code)
	}
	convs, _ := out["conversations"].([]any)
	if len(convs) != 1 || convs[0].(map[string]any)["source"] != "api" {
		t.Fatalf("owner conversations = %v, want one api-sourced thread", convs)
	}
}

// TestV1AuthScopesAndIsolation locks the programmatic surface down.
func TestV1AuthScopesAndIsolation(t *testing.T) {
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	wsID, _ := body["workspace"].(map[string]any)["id"].(string)

	// No key / a JWT is not an API key.
	if rec := v1Request(t, h, http.MethodPost, "/v1/chat", "", `{"question":"x"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no key status = %d, want 401", rec.Code)
	}
	if rec := v1Request(t, h, http.MethodPost, "/v1/chat", token, `{"question":"x"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("jwt-as-key status = %d, want 401", rec.Code)
	}

	// Scope enforcement: a chat-only key cannot touch documents.
	_, keyBody := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/api-keys", token,
		map[string]any{"name": "chat only", "scopes": []string{"chat"}})
	chatOnly, _ := keyBody["key"].(string)
	keyID, _ := keyBody["id"].(string)
	if rec := v1Request(t, h, http.MethodPost, "/v1/documents", chatOnly, `{"title":"t","content":"c"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("chat-only on documents status = %d, want 403", rec.Code)
	}

	// Channel isolation: an in-app thread never resolves for the api channel.
	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(`{"question":"private"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	appConv := metaConversationID(t, rec.Body.String())
	if rec := v1Request(t, h, http.MethodPost, "/v1/chat", chatOnly,
		`{"question":"peek","conversation_id":"`+appConv+`"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("app thread via v1 status = %d, want 404", rec.Code)
	}

	// Unknown scopes are rejected at mint time.
	if code, _ := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/api-keys", token,
		map[string]any{"name": "bad", "scopes": []string{"admin"}}); code != http.StatusBadRequest {
		t.Fatalf("bad scope status = %d, want 400", code)
	}

	// Revocation cuts programmatic access immediately.
	if code, _ := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/api-keys/"+keyID+"/revoke", token, nil); code != http.StatusNoContent {
		t.Fatalf("revoke status = %d, want 204", code)
	}
	if rec := v1Request(t, h, http.MethodPost, "/v1/chat", chatOnly, `{"question":"x"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key status = %d, want 401", rec.Code)
	}
}

// TestStartCrawlEndpoint queues crawl jobs and rejects unsafe URLs up front.
func TestStartCrawlEndpoint(t *testing.T) {
	h, pool := newTestServerAndPool(t, "http://unused")
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	wsID, _ := body["workspace"].(map[string]any)["id"].(string)

	code, out := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/crawls", token,
		map[string]any{"url": "https://docs.acme.com/sitemap.xml"})
	if code != http.StatusAccepted {
		t.Fatalf("crawl status = %d, body %v", code, out)
	}
	var kind, payload string
	if err := pool.QueryRow(context.Background(), `SELECT kind, payload::text FROM jobs WHERE kind = 'crawl'`).Scan(&kind, &payload); err != nil {
		t.Fatalf("job row: %v", err)
	}
	if kind != "crawl" || !strings.Contains(payload, "docs.acme.com") {
		t.Fatalf("job = %s %s", kind, payload)
	}

	// SSRF and scheme guards reject before anything is queued.
	for _, bad := range []string{"http://127.0.0.1/admin", "http://169.254.169.254/", "ftp://x", "nope"} {
		if code, _ := doJSON(t, h, http.MethodPost, "/workspaces/"+wsID+"/crawls", token,
			map[string]any{"url": bad}); code != http.StatusBadRequest {
			t.Fatalf("crawl %q status = %d, want 400", bad, code)
		}
	}
	// Foreign workspaces stay invisible.
	if code, _ := doJSON(t, h, http.MethodPost, "/workspaces/00000000-0000-0000-0000-000000000000/crawls", token,
		map[string]any{"url": "https://docs.acme.com"}); code != http.StatusNotFound {
		t.Fatalf("foreign crawl status = %d, want 404", code)
	}
}

// TestInsightsEndpoint verifies the quality metrics reflect real transcripts.
func TestInsightsEndpoint(t *testing.T) {
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"sources","sources":[{"document_id":"d","title":"Doc","snippet":"x"}]}`+"\n")
		_, _ = io.WriteString(w, `{"type":"token","content":"Cited answer [1]."}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
	}))
	defer aiSrv.Close()

	h := newTestServer(t, aiSrv.URL)
	_, body := doJSON(t, h, http.MethodPost, "/auth/register", "", map[string]any{
		"email": "alice@example.com", "password": "supersecret",
	})
	token, _ := body["token"].(string)
	wsID, _ := body["workspace"].(map[string]any)["id"].(string)

	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+wsID+"/chat", strings.NewReader(`{"question":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d", rec.Code)
	}

	code, out := doJSON(t, h, http.MethodGet, "/workspaces/"+wsID+"/insights", token, nil)
	if code != http.StatusOK {
		t.Fatalf("insights status = %d, body %v", code, out)
	}
	for field, want := range map[string]float64{
		"questions": 1, "answers": 1, "cited_answers": 1, "sourced_answers": 1, "unanswered": 0,
	} {
		if got, _ := out[field].(float64); got != want {
			t.Fatalf("%s = %v, want %v (body %v)", field, out[field], want, out)
		}
	}
	channels, _ := out["channels"].([]any)
	if len(channels) != 1 || channels[0].(map[string]any)["source"] != "app" {
		t.Fatalf("channels = %v", channels)
	}

	// Foreign workspaces stay invisible.
	if code, _ := doJSON(t, h, http.MethodGet, "/workspaces/00000000-0000-0000-0000-000000000000/insights", token, nil); code != http.StatusNotFound {
		t.Fatalf("foreign insights status = %d, want 404", code)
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
