"use client";

import { useCallback, useEffect, useState } from "react";
import { useParams, useRouter } from "next/navigation";
import Link from "next/link";
import {
  listWidgetKeys,
  createWidgetKey,
  revokeWidgetKey,
  ApiError,
  type WidgetKey,
} from "@/lib/api";
import { getToken, clearToken } from "@/lib/auth";

const API_URL = process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:8080";
const AI_URL = process.env.NEXT_PUBLIC_AI_URL ?? "";

function embedSnippet(key: string): string {
  const webOrigin = typeof window === "undefined" ? "" : window.location.origin;
  const ai = AI_URL ? `\n        data-ai="${AI_URL}"` : "";
  return `<script src="${webOrigin}/widget.js" async\n        data-key="${key}"\n        data-api="${API_URL}"${ai}></script>`;
}

export default function WidgetPage() {
  const router = useRouter();
  const { id: workspaceId } = useParams<{ id: string }>();

  const [keys, setKeys] = useState<WidgetKey[]>([]);
  const [name, setName] = useState("");
  const [origins, setOrigins] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [copiedId, setCopiedId] = useState("");

  const load = useCallback(() => {
    const token = getToken();
    if (!token) {
      router.push("/login");
      return;
    }
    listWidgetKeys(token, workspaceId)
      .then((data) => setKeys(data.widget_keys ?? []))
      .catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 401) {
          clearToken();
          router.push("/login");
          return;
        }
        setError(err instanceof Error ? err.message : "failed to load widget keys");
      })
      .finally(() => setLoading(false));
  }, [router, workspaceId]);

  useEffect(() => {
    load();
  }, [load]);

  async function onCreate(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const token = getToken();
    if (!token) return;
    const list = origins
      .split(/[\n,]/)
      .map((o) => o.trim())
      .filter(Boolean);
    setError("");
    setSubmitting(true);
    try {
      await createWidgetKey(token, workspaceId, name.trim(), list);
      setName("");
      setOrigins("");
      load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "failed to create key");
    } finally {
      setSubmitting(false);
    }
  }

  async function onRevoke(id: string) {
    const token = getToken();
    if (!token) return;
    setError("");
    try {
      await revokeWidgetKey(token, workspaceId, id);
      load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "failed to revoke key");
    }
  }

  async function copySnippet(k: WidgetKey) {
    try {
      await navigator.clipboard.writeText(embedSnippet(k.key));
      setCopiedId(k.id);
      window.setTimeout(() => setCopiedId(""), 1600);
    } catch {
      // Clipboard can be unavailable; the snippet is still selectable below.
    }
  }

  return (
    <div className="min-h-screen bg-slate-50">
      <header className="border-b border-slate-200 bg-white">
        <div className="mx-auto flex max-w-3xl items-center justify-between px-6 py-4">
          <div className="flex items-center gap-3">
            <Link
              href={`/workspaces/${workspaceId}`}
              className="text-sm text-slate-400 hover:text-slate-700"
              title="Back to documents"
            >
              ←
            </Link>
            <Link href="/dashboard" className="text-lg font-bold tracking-tight">
              rag<span className="text-indigo-600">desk</span>
            </Link>
          </div>
          <span className="text-sm font-medium text-slate-500">Embed widget</span>
        </div>
      </header>

      <main className="mx-auto max-w-3xl space-y-8 px-6 py-8">
        <section className="rounded-2xl border border-slate-200 bg-white p-6 shadow-sm">
          <h1 className="text-lg font-bold text-slate-900">Put “Ask AI” on your site</h1>
          <p className="mt-1 text-sm text-slate-500">
            Mint a key, paste one script tag into your docs, and visitors get grounded answers
            from this workspace. The key is public by design — access is controlled by the
            origin allowlist, rate limits and your plan quota.
          </p>

          <form onSubmit={onCreate} className="mt-5 space-y-3">
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="Key name (e.g. Docs site)"
              className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-200"
            />
            <textarea
              value={origins}
              onChange={(e) => setOrigins(e.target.value)}
              rows={2}
              placeholder={"Allowed origins, one per line (e.g. https://docs.acme.com)"}
              className="w-full resize-y rounded-lg border border-slate-300 px-3 py-2 text-sm outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-200"
            />
            <button
              type="submit"
              disabled={submitting || !name.trim() || !origins.trim()}
              className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-semibold text-white transition hover:bg-indigo-700 disabled:opacity-40"
            >
              {submitting ? "Creating…" : "Create key"}
            </button>
          </form>
          {error && (
            <p className="mt-3 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700">{error}</p>
          )}
        </section>

        <section className="space-y-4">
          {loading ? (
            <p className="text-sm text-slate-400">Loading…</p>
          ) : keys.length === 0 ? (
            <p className="text-sm text-slate-400">No widget keys yet.</p>
          ) : (
            keys.map((k) => (
              <div key={k.id} className="rounded-2xl border border-slate-200 bg-white p-5 shadow-sm">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <p className="font-semibold text-slate-900">
                      {k.name}{" "}
                      {k.revoked_at && (
                        <span className="ml-1 rounded bg-red-50 px-2 py-0.5 text-xs font-medium text-red-600">
                          revoked
                        </span>
                      )}
                    </p>
                    <p className="mt-0.5 truncate font-mono text-xs text-slate-500">{k.key}</p>
                    <p className="mt-1 text-xs text-slate-400">
                      Origins: {k.allowed_origins.join(", ")}
                    </p>
                  </div>
                  {!k.revoked_at && (
                    <div className="flex shrink-0 gap-2">
                      <button
                        onClick={() => void copySnippet(k)}
                        className="rounded-lg border border-slate-200 px-3 py-1.5 text-xs font-semibold text-slate-700 hover:bg-slate-50"
                      >
                        {copiedId === k.id ? "Copied!" : "Copy embed code"}
                      </button>
                      <button
                        onClick={() => void onRevoke(k.id)}
                        className="rounded-lg border border-red-200 px-3 py-1.5 text-xs font-semibold text-red-600 hover:bg-red-50"
                      >
                        Revoke
                      </button>
                    </div>
                  )}
                </div>
                {!k.revoked_at && (
                  <pre className="mt-3 overflow-x-auto rounded-lg bg-slate-900 p-3 text-xs leading-relaxed text-slate-100">
                    {embedSnippet(k.key)}
                  </pre>
                )}
              </div>
            ))
          )}
        </section>
      </main>
    </div>
  );
}
