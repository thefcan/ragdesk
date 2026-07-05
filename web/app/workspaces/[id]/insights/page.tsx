"use client";

import { useCallback, useEffect, useState } from "react";
import { useParams, useRouter } from "next/navigation";
import Link from "next/link";
import { getInsights, ApiError, type Insights } from "@/lib/api";
import { getToken, clearToken } from "@/lib/auth";

function pct(part: number, whole: number): string {
  if (whole === 0) return "—";
  return `${Math.round((part / whole) * 100)}%`;
}

function StatTile({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="rounded-2xl border border-slate-200 bg-white p-5 shadow-sm">
      <p className="text-xs font-semibold uppercase tracking-wide text-slate-400">{label}</p>
      <p className="mt-1 text-3xl font-bold tabular-nums text-slate-900">{value}</p>
      {hint && <p className="mt-1 text-xs text-slate-400">{hint}</p>}
    </div>
  );
}

export default function InsightsPage() {
  const router = useRouter();
  const { id: workspaceId } = useParams<{ id: string }>();
  const [data, setData] = useState<Insights | null>(null);
  const [error, setError] = useState("");

  const load = useCallback(() => {
    const token = getToken();
    if (!token) {
      router.push("/login");
      return;
    }
    getInsights(token, workspaceId)
      .then(setData)
      .catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 401) {
          clearToken();
          router.push("/login");
          return;
        }
        setError(err instanceof Error ? err.message : "failed to load insights");
      });
  }, [router, workspaceId]);

  useEffect(() => {
    load();
  }, [load]);

  const answered = data ? data.questions - data.unanswered : 0;
  const failedDocs = data?.documents.find((d) => d.status === "failed")?.count ?? 0;
  const maxDaily = data ? Math.max(1, ...data.daily.map((d) => d.questions)) : 1;
  const maxChannel = data ? Math.max(1, ...data.channels.map((c) => c.questions)) : 1;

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
          <span className="text-sm font-medium text-slate-500">Insights</span>
        </div>
      </header>

      <main className="mx-auto max-w-3xl space-y-8 px-6 py-8">
        {error && <p className="rounded-lg bg-red-50 px-4 py-2 text-sm text-red-700">{error}</p>}
        {!data && !error && <p className="text-sm text-slate-400">Loading…</p>}

        {data && data.questions === 0 ? (
          <div className="rounded-2xl border border-slate-200 bg-white p-8 text-center shadow-sm">
            <p className="font-semibold text-slate-800">No questions yet</p>
            <p className="mt-1 text-sm text-slate-500">
              Ask something in chat, embed the widget or call the v1 API — quality metrics
              appear here as transcripts accumulate.
            </p>
          </div>
        ) : (
          data && (
            <>
              <section>
                <h1 className="text-lg font-bold text-slate-900">Answer quality</h1>
                <p className="mt-0.5 text-sm text-slate-500">
                  Computed live from your conversation transcripts across all channels.
                </p>
                <div className="mt-4 grid grid-cols-2 gap-3 md:grid-cols-4">
                  <StatTile label="Questions" value={String(data.questions)} hint="all time" />
                  <StatTile
                    label="Answered"
                    value={pct(answered, data.questions)}
                    hint={data.unanswered > 0 ? `${data.unanswered} unanswered` : "every question answered"}
                  />
                  <StatTile
                    label="Cited answers"
                    value={pct(data.cited_answers, data.answers)}
                    hint="carry [n] citations"
                  />
                  <StatTile
                    label="Grounded answers"
                    value={pct(data.sourced_answers, data.answers)}
                    hint={`avg ${data.avg_sources.toFixed(1)} sources`}
                  />
                </div>
                {failedDocs > 0 && (
                  <p className="mt-3 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700">
                    ⚠ {failedDocs} document{failedDocs > 1 ? "s" : ""} failed ingestion — retry
                    from the documents page so answers can use them.
                  </p>
                )}
              </section>

              <section className="rounded-2xl border border-slate-200 bg-white p-5 shadow-sm">
                <h2 className="text-sm font-semibold text-slate-800">Questions · last 14 days</h2>
                {data.daily.length === 0 ? (
                  <p className="mt-3 text-sm text-slate-400">No questions in the last 14 days.</p>
                ) : (
                  <div className="mt-4 flex h-28 items-end gap-1.5">
                    {data.daily.map((d) => {
                      const day = new Date(d.day);
                      const label = `${day.toLocaleDateString(undefined, { month: "short", day: "numeric" })} — ${d.questions} question${d.questions === 1 ? "" : "s"}`;
                      return (
                        <div
                          key={d.day}
                          title={label}
                          className="group flex flex-1 flex-col items-center gap-1"
                        >
                          <span className="text-[10px] tabular-nums text-slate-400 opacity-0 transition group-hover:opacity-100">
                            {d.questions}
                          </span>
                          <div
                            className="w-full max-w-8 rounded-t bg-indigo-500 transition group-hover:bg-indigo-600"
                            style={{ height: `${Math.max(6, (d.questions / maxDaily) * 84)}px` }}
                          />
                          <span className="text-[10px] text-slate-400">{day.getDate()}</span>
                        </div>
                      );
                    })}
                  </div>
                )}
              </section>

              <section className="rounded-2xl border border-slate-200 bg-white p-5 shadow-sm">
                <h2 className="text-sm font-semibold text-slate-800">Questions by channel</h2>
                <div className="mt-4 space-y-2.5">
                  {data.channels.map((c) => (
                    <div key={c.source} className="flex items-center gap-3" title={`${c.source}: ${c.questions}`}>
                      <span className="w-16 shrink-0 text-xs font-medium capitalize text-slate-600">
                        {c.source}
                      </span>
                      <div className="h-3 flex-1 overflow-hidden rounded bg-slate-100">
                        <div
                          className="h-full rounded bg-indigo-500"
                          style={{ width: `${(c.questions / maxChannel) * 100}%` }}
                        />
                      </div>
                      <span className="w-8 shrink-0 text-right text-xs tabular-nums text-slate-600">
                        {c.questions}
                      </span>
                    </div>
                  ))}
                </div>
              </section>

              <section className="rounded-2xl border border-slate-200 bg-white p-5 shadow-sm">
                <h2 className="text-sm font-semibold text-slate-800">Documents</h2>
                <div className="mt-3 flex flex-wrap gap-4 text-sm">
                  {data.documents.length === 0 && (
                    <span className="text-slate-400">No documents yet.</span>
                  )}
                  {data.documents.map((d) => (
                    <span key={d.status} className="text-slate-700">
                      <b className="tabular-nums">{d.count}</b>{" "}
                      <span
                        className={
                          d.status === "failed"
                            ? "text-red-600"
                            : d.status === "pending"
                              ? "text-amber-600"
                              : "text-emerald-600"
                        }
                      >
                        {d.status === "ready" ? "✓" : d.status === "pending" ? "…" : "✗"} {d.status}
                      </span>
                    </span>
                  ))}
                </div>
              </section>
            </>
          )
        )}
      </main>
    </div>
  );
}
