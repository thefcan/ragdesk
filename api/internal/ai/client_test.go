package ai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(url string) *Client {
	c := NewClient(url, "")
	c.Backoff = time.Millisecond
	c.wakePoll = time.Millisecond
	return c
}

// mockAI is a scriptable AI service: chatStatus[i] is the status for the i-th
// POST /chat (0 or missing means stream a canned answer); same for ingest and
// for /healthz wake probes.
type mockAI struct {
	t            *testing.T
	chatStatus   []int
	ingestStatus []int
	healthStatus []int
	chatCalls    atomic.Int32
	ingestCalls  atomic.Int32
	healthCalls  atomic.Int32
}

func (m *mockAI) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			n := int(m.healthCalls.Add(1))
			if n <= len(m.healthStatus) && m.healthStatus[n-1] != 0 {
				w.WriteHeader(m.healthStatus[n-1])
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/chat":
			n := int(m.chatCalls.Add(1))
			if n <= len(m.chatStatus) && m.chatStatus[n-1] != 0 {
				w.WriteHeader(m.chatStatus[n-1])
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = io.WriteString(w, `{"type":"sources","sources":[]}`+"\n")
			_, _ = io.WriteString(w, `{"type":"token","content":"hi"}`+"\n")
			_, _ = io.WriteString(w, `{"type":"done"}`+"\n")
		case "/ingest":
			n := int(m.ingestCalls.Add(1))
			if n <= len(m.ingestStatus) && m.ingestStatus[n-1] != 0 {
				w.WriteHeader(m.ingestStatus[n-1])
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"chunk_count":3}`)
		default:
			m.t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestChatWakesAndRetriesAfter502(t *testing.T) {
	m := &mockAI{t: t, chatStatus: []int{http.StatusBadGateway}}
	srv := m.server()
	defer srv.Close()

	rec := httptest.NewRecorder()
	if err := newTestClient(srv.URL).Chat(context.Background(), "ws", "q", nil, rec); err != nil {
		t.Fatalf("chat: %v", err)
	}
	out := rec.Body.String()
	if !strings.HasPrefix(out, `{"type":"status","content":"waking"}`) {
		t.Fatalf("stream must start with the waking status; got %q", out)
	}
	for _, want := range []string{`"type":"sources"`, `"content":"hi"`, `"type":"done"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("stream missing %s; got %q", want, out)
		}
	}
	if strings.Contains(out, `"type":"error"`) {
		t.Fatalf("unexpected error event in %q", out)
	}
	if got := m.chatCalls.Load(); got != 2 {
		t.Fatalf("chat POSTs = %d, want 2", got)
	}
	if got := m.healthCalls.Load(); got != 1 {
		t.Fatalf("healthz calls = %d, want 1", got)
	}
}

// TestChatPollsHealthUntilAwakeBeforeRetry mirrors the live failure mode: the
// edge answers wake probes with instant 502s at first (nothing is held), so
// the client must keep probing on fresh connections until /healthz really
// answers 200, and only then retry the chat request.
func TestChatPollsHealthUntilAwakeBeforeRetry(t *testing.T) {
	m := &mockAI{
		t:            t,
		chatStatus:   []int{http.StatusBadGateway},
		healthStatus: []int{http.StatusBadGateway, http.StatusServiceUnavailable}, // third probe answers 200
	}
	srv := m.server()
	defer srv.Close()

	rec := httptest.NewRecorder()
	if err := newTestClient(srv.URL).Chat(context.Background(), "ws", "q", nil, rec); err != nil {
		t.Fatalf("chat: %v", err)
	}
	out := rec.Body.String()
	if !strings.HasPrefix(out, `{"type":"status","content":"waking"}`) {
		t.Fatalf("stream must start with the waking status; got %q", out)
	}
	if !strings.Contains(out, `"type":"done"`) || strings.Contains(out, `"type":"error"`) {
		t.Fatalf("want a clean answer after the wake; got %q", out)
	}
	if got := m.healthCalls.Load(); got != 3 {
		t.Fatalf("healthz probes = %d, want 3 (poll until 200)", got)
	}
	if got := m.chatCalls.Load(); got != 2 {
		t.Fatalf("chat POSTs = %d, want 2 (retry only after the service woke)", got)
	}
}

func TestChatEmitsRetryableErrorWhenAIStaysDown(t *testing.T) {
	m := &mockAI{t: t, chatStatus: []int{502, 502, 502}}
	srv := m.server()
	defer srv.Close()

	rec := httptest.NewRecorder()
	err := newTestClient(srv.URL).Chat(context.Background(), "ws", "q", nil, rec)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"retryable":true`) || !strings.Contains(out, `"type":"error"`) {
		t.Fatalf("stream missing retryable error event; got %q", out)
	}
	if got := m.chatCalls.Load(); got != 3 {
		t.Fatalf("chat POSTs = %d, want 3", got)
	}
	if got := m.healthCalls.Load(); got != 1 {
		t.Fatalf("healthz calls = %d, want 1 (wake only after the first failure)", got)
	}
}

func TestChatDoesNotRetryNon5xxGatewayStatus(t *testing.T) {
	m := &mockAI{t: t, chatStatus: []int{http.StatusInternalServerError}}
	srv := m.server()
	defer srv.Close()

	rec := httptest.NewRecorder()
	err := newTestClient(srv.URL).Chat(context.Background(), "ws", "q", nil, rec)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want an unexpected-status 500 error", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Fatalf("a 500 from the AI app must not be classified transient: %v", err)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"type":"error"`) || strings.Contains(out, `"retryable"`) {
		t.Fatalf("want a non-retryable error event; got %q", out)
	}
	if got := m.chatCalls.Load(); got != 1 {
		t.Fatalf("chat POSTs = %d, want 1 (no retry on app errors)", got)
	}
	if got := m.healthCalls.Load(); got != 0 {
		t.Fatalf("healthz calls = %d, want 0", got)
	}
}

func TestChatNoRetryAfterStreamStarted(t *testing.T) {
	var chatCalls, healthCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			healthCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		case "/chat":
			chatCalls.Add(1)
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = io.WriteString(w, `{"type":"sources","sources":[]}`+"\n")
			w.(http.Flusher).Flush()
			// Kill the connection mid-answer.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	err := newTestClient(srv.URL).Chat(context.Background(), "ws", "q", nil, rec)
	if err == nil {
		t.Fatal("want an error for an interrupted stream")
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"type":"sources"`) {
		t.Fatalf("the partial stream must be preserved; got %q", out)
	}
	if !strings.Contains(out, "interrupted") || !strings.Contains(out, `"retryable":true`) {
		t.Fatalf("want a retryable interrupted-error event; got %q", out)
	}
	if got := chatCalls.Load(); got != 1 {
		t.Fatalf("chat POSTs = %d, want 1 (never retry after bytes flowed)", got)
	}
	if got := healthCalls.Load(); got != 0 {
		t.Fatalf("healthz calls = %d, want 0", got)
	}
}

func TestChatStopsWhenContextCancelled(t *testing.T) {
	m := &mockAI{t: t}
	srv := m.server()
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	err := newTestClient(srv.URL).Chat(ctx, "ws", "q", nil, rec)
	if err == nil {
		t.Fatal("want an error for a cancelled context")
	}
	if errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancellation must not be classified as unavailability: %v", err)
	}
	if got := m.healthCalls.Load(); got != 0 {
		t.Fatalf("healthz calls = %d, want 0 (no wake on cancellation)", got)
	}
}

func TestIngestWakesAndRetriesAfter502(t *testing.T) {
	m := &mockAI{t: t, ingestStatus: []int{http.StatusBadGateway}}
	srv := m.server()
	defer srv.Close()

	count, err := newTestClient(srv.URL).Ingest(context.Background(), "doc", "ws", "text")
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if count != 3 {
		t.Fatalf("chunk count = %d, want 3", count)
	}
	if got := m.ingestCalls.Load(); got != 2 {
		t.Fatalf("ingest POSTs = %d, want 2", got)
	}
	if got := m.healthCalls.Load(); got != 1 {
		t.Fatalf("healthz calls = %d, want 1", got)
	}
}

func TestIngestReturnsErrUnavailableAfterRetries(t *testing.T) {
	m := &mockAI{t: t, ingestStatus: []int{502, 502, 502}}
	srv := m.server()
	defer srv.Close()

	_, err := newTestClient(srv.URL).Ingest(context.Background(), "doc", "ws", "text")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if got := m.ingestCalls.Load(); got != 3 {
		t.Fatalf("ingest POSTs = %d, want 3", got)
	}
}

func TestIngestDoesNotRetryOn500(t *testing.T) {
	m := &mockAI{t: t, ingestStatus: []int{http.StatusInternalServerError}}
	srv := m.server()
	defer srv.Close()

	_, err := newTestClient(srv.URL).Ingest(context.Background(), "doc", "ws", "text")
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want an unexpected-status 500 error", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Fatalf("a 500 from the AI app must not be classified transient: %v", err)
	}
	if got := m.ingestCalls.Load(); got != 1 {
		t.Fatalf("ingest POSTs = %d, want 1", got)
	}
	if got := m.healthCalls.Load(); got != 0 {
		t.Fatalf("healthz calls = %d, want 0", got)
	}
}
