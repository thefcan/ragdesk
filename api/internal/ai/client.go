// Package ai is an HTTP client for the Python AI service.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// ErrUnavailable reports that the AI service stayed unreachable after waking
// and retrying (e.g. a free-tier cold start that never came up in time).
var ErrUnavailable = errors.New("ai service unavailable")

const (
	// maxAttempts bounds how often a single logical request is tried.
	maxAttempts = 3
	// wakeProbeTimeout bounds a single wake probe. The platform edge holds
	// the GET until the instance is up (~20-30s observed); allow a slow
	// worst case.
	wakeProbeTimeout = 75 * time.Second
	// wakeBudget bounds the whole wake-and-wait loop, so an ingest worker
	// context without a deadline cannot poll forever.
	wakeBudget = 90 * time.Second
)

// Client calls the ragdesk AI service.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
	stream  *http.Client
	wake    *http.Client
	// base is the pooled transport behind http and stream; its idle
	// connections are dropped before a retry (see dropIdleConns).
	base *http.Transport

	// Backoff is the wait before the final retry attempt. Overridable in tests.
	Backoff time.Duration
	// wakePoll is the wait between wake probes when the edge answers
	// immediately instead of holding the probe. Shortened by tests.
	wakePoll time.Duration
}

// NewClient returns a Client targeting the AI service base URL. token is sent as
// a shared internal secret so the AI service can reject foreign callers.
func NewClient(baseURL, token string) *Client {
	// otelhttp transports propagate trace context to the AI service (no-op
	// unless tracing is configured).
	base := http.DefaultTransport.(*http.Transport).Clone()
	transport := otelhttp.NewTransport(base)
	// Wake probes must dial fresh: a keep-alive connection pooled before the
	// service slept keeps failing instantly without ever waking it.
	wakeBase := base.Clone()
	wakeBase.DisableKeepAlives = true
	return &Client{
		baseURL:  baseURL,
		token:    token,
		http:     &http.Client{Timeout: 120 * time.Second, Transport: transport},
		stream:   &http.Client{Transport: transport}, // no timeout; the request context governs streaming
		wake:     &http.Client{Timeout: wakeProbeTimeout, Transport: otelhttp.NewTransport(wakeBase)},
		base:     base,
		Backoff:  2 * time.Second,
		wakePoll: 3 * time.Second,
	}
}

func (c *Client) newRequest(ctx context.Context, path string, payload any) (*http.Request, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("X-Internal-Token", c.token)
	}
	return req, nil
}

// transientStatus reports whether a status came from the hosting platform's
// gateway rather than the AI app itself. Render's hibernation proxy answers
// 502/503/504 for a slept service; the AI app never emits these (its own
// failures are 401/422/500 and must surface immediately, not be retried).
func transientStatus(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

// drain discards a little of the body and closes it so the connection can be
// reused by the transport.
func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

// dropIdleConns evicts pooled keep-alive connections. A connection pooled
// before the service slept keeps producing instant 502s from the platform
// proxy without waking anything — retries must dial fresh.
func (c *Client) dropIdleConns() {
	if c.base != nil {
		c.base.CloseIdleConnections()
	}
}

// wakeAndWait wakes a slept instance and waits until it actually answers.
// Requests against a slept Render free-tier service fail instantly with 502
// and do NOT wake it; a GET on a fresh connection does — the edge either
// holds it until the instance is up or answers 502 immediately, in which
// case we poll until /healthz returns 200 or the budget runs out. Failure is
// non-fatal: the retry outcome is authoritative.
func (c *Client) wakeAndWait(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, wakeBudget)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/healthz", nil)
		if err != nil {
			aiWakes.WithLabelValues("error").Inc()
			return
		}
		resp, err := c.wake.Do(req)
		if err == nil {
			awake := resp.StatusCode == http.StatusOK
			drain(resp)
			if awake {
				aiWakes.WithLabelValues("ok").Inc()
				return
			}
		}
		select {
		case <-time.After(c.wakePoll):
		case <-ctx.Done():
			aiWakes.WithLabelValues("timeout").Inc()
			return
		}
	}
}

// doWithWake performs a request, waking the AI service and retrying on
// transient gateway failures: after the first failure it wakes the service
// (calling onWake first, if set), after the second it backs off briefly. A
// response with a non-transient status is returned as-is for the caller to
// judge. Callers must not retry once they have consumed the response body.
func (c *Client) doWithWake(ctx context.Context, hc *http.Client, endpoint string, build func() (*http.Request, error), onWake func()) (*http.Response, error) {
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			aiRetries.WithLabelValues(endpoint).Inc()
		}
		req, err := build()
		if err != nil {
			return nil, err
		}
		resp, err := hc.Do(req)
		switch {
		case err != nil && ctx.Err() != nil:
			// Cancelled or out of time: not transient, and waking is pointless.
			return nil, err
		case err != nil:
			lastErr = err
		case transientStatus(resp.StatusCode):
			drain(resp)
			lastErr = fmt.Errorf("upstream status %d", resp.StatusCode)
		default:
			return resp, nil
		}

		aiUpstreamErrors.WithLabelValues(endpoint).Inc()
		if attempt == maxAttempts {
			break
		}
		if attempt == 1 {
			if onWake != nil {
				onWake()
			}
			c.dropIdleConns()
			c.wakeAndWait(ctx)
			continue
		}
		select {
		case <-time.After(c.Backoff):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("%w after %d attempts: %v", ErrUnavailable, maxAttempts, lastErr)
}

type ingestRequest struct {
	DocumentID  string `json:"document_id"`
	WorkspaceID string `json:"workspace_id"`
	Text        string `json:"text"`
}

type ingestResponse struct {
	ChunkCount int `json:"chunk_count"`
}

// Ingest asks the AI service to chunk, embed and store a document.
func (c *Client) Ingest(ctx context.Context, documentID, workspaceID, text string) (int, error) {
	build := func() (*http.Request, error) {
		return c.newRequest(ctx, "/ingest", ingestRequest{DocumentID: documentID, WorkspaceID: workspaceID, Text: text})
	}
	resp, err := c.doWithWake(ctx, c.http, "ingest", build, nil)
	if err != nil {
		return 0, fmt.Errorf("ai ingest: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("ai ingest: unexpected status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var out ingestResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, err
	}
	return out.ChunkCount, nil
}

// ChatTurn is one prior message in the conversation, forwarded to the AI
// service so follow-up questions can be resolved against earlier turns.
type ChatTurn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	WorkspaceID string     `json:"workspace_id"`
	Question    string     `json:"question"`
	History     []ChatTurn `json:"history,omitempty"`
}

// streamEvent is one NDJSON line emitted by the api itself (the AI service's
// own events are proxied through verbatim).
type streamEvent struct {
	Type      string `json:"type"`
	Content   string `json:"content,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
}

// Chat streams a RAG answer from the AI service straight through to w (NDJSON).
// history carries prior turns for follow-up context. A slept AI service is
// woken and the request retried; the client is kept informed with a
// {"type":"status","content":"waking"} event, and every failure ends the
// stream with a well-formed error event.
func (c *Client) Chat(ctx context.Context, workspaceID, question string, history []ChatTurn, w http.ResponseWriter) error {
	flusher, _ := w.(http.Flusher)
	emit := func(ev streamEvent) {
		b, err := json.Marshal(ev)
		if err != nil {
			return
		}
		_, _ = w.Write(append(b, '\n'))
		if flusher != nil {
			flusher.Flush()
		}
	}

	build := func() (*http.Request, error) {
		return c.newRequest(ctx, "/chat", chatRequest{WorkspaceID: workspaceID, Question: question, History: history})
	}
	// Emitted only when a wake actually happens, so warm-path streams stay
	// byte-identical; it also puts an early byte on the wire while the wake
	// GET holds the request for up to ~75s.
	onWake := func() {
		emit(streamEvent{Type: "status", Content: "waking"})
	}

	resp, err := c.doWithWake(ctx, c.stream, "chat", build, onWake)
	if err != nil {
		if errors.Is(err, ErrUnavailable) {
			emit(streamEvent{Type: "error", Content: "the assistant is waking up and did not respond in time; please retry", Retryable: true})
		} else {
			emit(streamEvent{Type: "error", Content: "the assistant is unavailable"})
		}
		return fmt.Errorf("ai chat: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		emit(streamEvent{Type: "error", Content: "the assistant is unavailable"})
		return fmt.Errorf("ai chat: unexpected status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}

	buf := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			// The upstream died mid-answer. Never retry here — part of the
			// answer is already out — but tell the client instead of silently
			// truncating. (A no-op if the reader itself disconnected.)
			emit(streamEvent{Type: "error", Content: "the answer was interrupted; please retry", Retryable: true})
			return fmt.Errorf("ai chat: stream interrupted: %w", rerr)
		}
	}
}
