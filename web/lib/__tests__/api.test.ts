import { afterEach, describe, expect, it, vi } from "vitest";

import * as api from "../api";
import { ApiError, type Source } from "../api";

// ── helpers ──────────────────────────────────────────────────────────────────

function jsonResponse(body: unknown, ok = true, status = 200): Response {
  return {
    ok,
    status,
    json: () => Promise.resolve(body),
  } as unknown as Response;
}

function stubFetch(res: Response) {
  const mock = vi
    .fn<(input: string, init?: RequestInit) => Promise<Response>>()
    .mockResolvedValue(res);
  vi.stubGlobal("fetch", mock);
  return mock;
}

function streamOf(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      controller.close();
    },
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

// ── request construction ─────────────────────────────────────────────────────

describe("api client requests", () => {
  it("login() posts credentials as JSON and returns the parsed body", async () => {
    const mock = stubFetch(
      jsonResponse({ token: "t", user: { id: "1", email: "a@b.co", created_at: "2026" } }),
    );

    const out = await api.login("a@b.co", "pw");
    expect(out.token).toBe("t");

    const [url, init] = mock.mock.calls[0];
    expect(url).toMatch(/\/auth\/login$/);
    expect(init?.method).toBe("POST");
    expect(JSON.parse(init?.body as string)).toEqual({ email: "a@b.co", password: "pw" });

    const headers = init?.headers as Record<string, string>;
    expect(headers["Content-Type"]).toBe("application/json");
    expect(headers.Authorization).toBeUndefined();
  });

  it("register() forwards the optional workspace name", async () => {
    const mock = stubFetch(jsonResponse({ token: "t", user: {}, workspace: {} }));
    await api.register("a@b.co", "pw", "Acme");

    const init = mock.mock.calls[0][1];
    expect(JSON.parse(init?.body as string)).toEqual({
      email: "a@b.co",
      password: "pw",
      workspace: "Acme",
    });
  });

  it("attaches a Bearer token on authenticated calls", async () => {
    const mock = stubFetch(jsonResponse({ workspaces: [] }));
    await api.listWorkspaces("tok123");

    const headers = mock.mock.calls[0][1]?.headers as Record<string, string>;
    expect(headers.Authorization).toBe("Bearer tok123");
  });

  it("createDocument() targets the workspace documents endpoint", async () => {
    const mock = stubFetch(
      jsonResponse({
        id: "d1",
        workspace_id: "w1",
        title: "T",
        status: "queued",
        chunk_count: 0,
        created_at: "x",
      }),
    );

    await api.createDocument("tok", "w1", "T", "body text");

    const [url, init] = mock.mock.calls[0];
    expect(url).toMatch(/\/workspaces\/w1\/documents$/);
    expect(init?.method).toBe("POST");
    expect(JSON.parse(init?.body as string)).toEqual({ title: "T", content: "body text" });
  });

  it("deleteDocument() issues a DELETE to the document URL", async () => {
    const mock = stubFetch(jsonResponse({}));
    await api.deleteDocument("tok", "w1", "d1");

    const [url, init] = mock.mock.calls[0];
    expect(url).toMatch(/\/workspaces\/w1\/documents\/d1$/);
    expect(init?.method).toBe("DELETE");
  });
});

// ── error handling ───────────────────────────────────────────────────────────

describe("api error handling", () => {
  it("throws ApiError carrying the server message and status", async () => {
    stubFetch(jsonResponse({ error: "bad credentials" }, false, 401));
    await expect(api.login("a", "b")).rejects.toMatchObject({
      name: "ApiError",
      status: 401,
      message: "bad credentials",
    });
  });

  it("falls back to a generic message when no error field is present", async () => {
    stubFetch(jsonResponse({}, false, 500));
    await expect(api.listWorkspaces("t")).rejects.toMatchObject({
      status: 500,
      message: "request failed (500)",
    });
  });

  it("tolerates a non-JSON error body", async () => {
    const res = {
      ok: false,
      status: 502,
      json: () => Promise.reject(new Error("not json")),
    } as unknown as Response;
    stubFetch(res);
    await expect(api.listWorkspaces("t")).rejects.toMatchObject({ status: 502 });
  });

  it("ApiError is a real Error subclass", () => {
    const err = new ApiError("x", 400);
    expect(err).toBeInstanceOf(Error);
    expect(err.name).toBe("ApiError");
    expect(err.status).toBe(400);
  });
});

// ── streaming chat ───────────────────────────────────────────────────────────

describe("chat streaming", () => {
  it("dispatches sources, token and error events from the NDJSON stream", async () => {
    const body = streamOf([
      JSON.stringify({
        type: "sources",
        sources: [{ document_id: "d", title: "T", snippet: "s" }],
      }) + "\n",
      JSON.stringify({ type: "token", content: "Hel" }) + "\n",
      JSON.stringify({ type: "token", content: "lo" }) + "\n",
      JSON.stringify({ type: "error", content: "boom" }) + "\n",
    ]);
    stubFetch({ ok: true, body } as unknown as Response);

    const sources: Source[] = [];
    const tokens: string[] = [];
    const errors: string[] = [];

    await api.chat("tok", "w1", "q?", {
      onSources: (s) => sources.push(...s),
      onToken: (t) => tokens.push(t),
      onError: (e) => errors.push(e),
    });

    expect(sources).toHaveLength(1);
    expect(sources[0].title).toBe("T");
    expect(tokens.join("")).toBe("Hello");
    expect(errors).toEqual(["boom"]);
  });

  it("throws ApiError when the chat request is not ok", async () => {
    stubFetch({
      ok: false,
      status: 500,
      json: () => Promise.resolve({ error: "unavailable" }),
    } as unknown as Response);

    await expect(api.chat("t", "w", "q", {})).rejects.toMatchObject({
      status: 500,
      message: "unavailable",
    });
  });
});
