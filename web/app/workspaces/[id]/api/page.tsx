"use client";

import { useCallback, useEffect, useState } from "react";
import { useParams, useRouter } from "next/navigation";
import Link from "next/link";
import { listAPIKeys, createAPIKey, revokeAPIKey, ApiError, type APIKey } from "@/lib/api";
import { getToken, clearToken } from "@/lib/auth";

const API_URL = process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:8080";
const ALL_SCOPES = ["chat", "documents"] as const;

function curlExample(secret: string): string {
  return `curl -N ${API_URL}/v1/chat \\\n  -H "Authorization: Bearer ${secret}" \\\n  -H "Content-Type: application/json" \\\n  -d '{"question":"How do I install?"}'`;
}

export default function APIKeysPage() {
  const router = useRouter();
  const { id: workspaceId } = useParams<{ id: string }>();

  const [keys, setKeys] = useState<APIKey[]>([]);
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<string[]>([...ALL_SCOPES]);
  const [freshKey, setFreshKey] = useState<APIKey | null>(null);
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);

  const load = useCallback(() => {
    const token = getToken();
    if (!token) {
      router.push("/login");
      return;
    }
    listAPIKeys(token, workspaceId)
      .then((data) => setKeys(data.api_keys ?? []))
      .catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 401) {
          clearToken();
          router.push("/login");
          return;
        }
        setError(err instanceof Error ? err.message : "failed to load API keys");
      })
      .finally(() => setLoading(false));
  }, [router, workspaceId]);

  useEffect(() => {
    load();
  }, [load]);

  function toggleScope(scope: string) {
    setScopes((prev) =>
      prev.includes(scope) ? prev.filter((s) => s !== scope) : [...prev, scope],
    );
  }

  async function onCreate(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const token = getToken();
    if (!token) return;
    setError("");
    setSubmitting(true);
    try {
      const key = await createAPIKey(token, workspaceId, name.trim(), scopes);
      setFreshKey(key);
      setCopied(false);
      setName("");
      setScopes([...ALL_SCOPES]);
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
      await revokeAPIKey(token, workspaceId, id);
      if (freshKey?.id === id) setFreshKey(null);
      load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "failed to revoke key");
    }
  }

  async function copySecret() {
    if (!freshKey?.key) return;
    try {
      await navigator.clipboard.writeText(freshKey.key);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    } catch {
      // Clipboard can be unavailable; the secret is still selectable.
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
          <span className="text-sm font-medium text-slate-500">API keys</span>
        </div>
      </header>

      <main className="mx-auto max-w-3xl space-y-8 px-6 py-8">
        <section className="rounded-2xl border border-slate-200 bg-white p-6 shadow-sm">
          <h1 className="text-lg font-bold text-slate-900">Programmatic access</h1>
          <p className="mt-1 text-sm text-slate-500">
            Push documents from your docs pipeline and ask questions from any backend via{" "}
            <code className="rounded bg-slate-100 px-1 py-0.5 text-xs">/v1</code>. Keys are
            secrets: we store only a hash, and the full key is shown once — right after you
            create it.
          </p>

          <form onSubmit={onCreate} className="mt-5 space-y-3">
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="Key name (e.g. CI pipeline)"
              className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-200"
            />
            <div className="flex items-center gap-4">
              {ALL_SCOPES.map((s) => (
                <label key={s} className="flex items-center gap-2 text-sm text-slate-700">
                  <input
                    type="checkbox"
                    checked={scopes.includes(s)}
                    onChange={() => toggleScope(s)}
                    className="h-4 w-4 rounded border-slate-300 text-indigo-600 focus:ring-indigo-500"
                  />
                  {s}
                </label>
              ))}
            </div>
            <button
              type="submit"
              disabled={submitting || !name.trim() || scopes.length === 0}
              className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-semibold text-white transition hover:bg-indigo-700 disabled:opacity-40"
            >
              {submitting ? "Creating…" : "Create key"}
            </button>
          </form>
          {error && (
            <p className="mt-3 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700">{error}</p>
          )}
        </section>

        {freshKey?.key && (
          <section className="rounded-2xl border border-amber-300 bg-amber-50 p-5 shadow-sm">
            <div className="flex items-center justify-between gap-3">
              <p className="text-sm font-semibold text-amber-900">
                Copy your key now — it will not be shown again.
              </p>
              <button
                onClick={() => void copySecret()}
                className="shrink-0 rounded-lg bg-amber-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-amber-700"
              >
                {copied ? "Copied!" : "Copy key"}
              </button>
            </div>
            <p className="mt-2 select-all break-all rounded-lg bg-white px-3 py-2 font-mono text-xs text-slate-800">
              {freshKey.key}
            </p>
            <pre className="mt-3 overflow-x-auto rounded-lg bg-slate-900 p-3 text-xs leading-relaxed text-slate-100">
              {curlExample(freshKey.key)}
            </pre>
          </section>
        )}

        <section className="space-y-3">
          {loading ? (
            <p className="text-sm text-slate-400">Loading…</p>
          ) : keys.length === 0 ? (
            <p className="text-sm text-slate-400">No API keys yet.</p>
          ) : (
            keys.map((k) => (
              <div
                key={k.id}
                className="flex items-center justify-between gap-3 rounded-2xl border border-slate-200 bg-white p-4 shadow-sm"
              >
                <div className="min-w-0">
                  <p className="font-semibold text-slate-900">
                    {k.name}{" "}
                    {k.revoked_at && (
                      <span className="ml-1 rounded bg-red-50 px-2 py-0.5 text-xs font-medium text-red-600">
                        revoked
                      </span>
                    )}
                  </p>
                  <p className="mt-0.5 font-mono text-xs text-slate-500">{k.key_prefix}</p>
                  <p className="mt-1 text-xs text-slate-400">
                    Scopes: {k.scopes.join(", ")}
                    {k.last_used_at
                      ? ` · last used ${new Date(k.last_used_at).toLocaleString()}`
                      : " · never used"}
                  </p>
                </div>
                {!k.revoked_at && (
                  <button
                    onClick={() => void onRevoke(k.id)}
                    className="shrink-0 rounded-lg border border-red-200 px-3 py-1.5 text-xs font-semibold text-red-600 hover:bg-red-50"
                  >
                    Revoke
                  </button>
                )}
              </div>
            ))
          )}
        </section>
      </main>
    </div>
  );
}
