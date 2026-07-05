"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { useParams, useRouter } from "next/navigation";
import Link from "next/link";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import {
  chat,
  wakeAI,
  listConversations,
  getConversation,
  deleteConversation,
  ApiError,
  type Source,
  type Conversation,
} from "@/lib/api";
import { getToken, clearToken } from "@/lib/auth";

type Message = {
  role: "user" | "assistant";
  content: string;
  sources?: Source[];
  error?: string;
  // The failed question can be resent (upstream was waking/interrupted).
  retryable?: boolean;
  // The AI service is cold-starting; the answer will follow, just slower.
  waking?: boolean;
};

const EXAMPLES = [
  "Summarise the key points",
  "What are the main risks?",
  "List any action items or deadlines",
];

// Scroll a cited source card into view and flash it, so a [1] click lands
// exactly on the passage it came from.
function focusSource(id: string) {
  const el = document.getElementById(id);
  if (!el) return;
  el.scrollIntoView({ behavior: "smooth", block: "center" });
  el.classList.add("ring-2", "ring-indigo-400");
  window.setTimeout(() => el.classList.remove("ring-2", "ring-indigo-400"), 1400);
}

export default function ChatPage() {
  const router = useRouter();
  const { id: workspaceId } = useParams<{ id: string }>();

  const [messages, setMessages] = useState<Message[]>([]);
  const [input, setInput] = useState("");
  const [streaming, setStreaming] = useState(false);
  const [conversationId, setConversationId] = useState<string | null>(null);
  const [conversations, setConversations] = useState<Conversation[]>([]);
  const [drawerOpen, setDrawerOpen] = useState(false);

  const threadRef = useRef<HTMLDivElement>(null);
  const formRef = useRef<HTMLFormElement>(null);
  const taRef = useRef<HTMLTextAreaElement>(null);
  const bootRef = useRef(false);

  // Reflect the open thread in the URL so a refresh (or a shared link)
  // returns to it.
  function setURLConversation(id: string | null) {
    const url = new URL(window.location.href);
    if (id) url.searchParams.set("c", id);
    else url.searchParams.delete("c");
    window.history.replaceState(null, "", url.toString());
  }

  const refreshConversations = useCallback(async () => {
    const token = getToken();
    if (!token) return;
    try {
      const data = await listConversations(token, workspaceId);
      setConversations(data.conversations);
    } catch {
      // The sidebar is auxiliary; chatting must keep working without it.
    }
  }, [workspaceId]);

  const openConversation = useCallback(
    async (id: string) => {
      const token = getToken();
      if (!token) return;
      try {
        const data = await getConversation(token, workspaceId, id);
        setConversationId(id);
        setURLConversation(id);
        setMessages(
          data.messages.map((m) => ({
            role: m.role,
            content: m.content,
            sources: m.sources ?? undefined,
          })),
        );
      } catch (err) {
        if (err instanceof ApiError && err.status === 401) {
          clearToken();
          router.push("/login");
          return;
        }
        // Gone or foreign: fall back to a fresh thread.
        setConversationId(null);
        setURLConversation(null);
        setMessages([]);
        void refreshConversations();
      }
    },
    [workspaceId, router, refreshConversations],
  );

  // On first open: start waking the (possibly slept) AI service — only a
  // browser-originated request can wake it, and by the time the first
  // question is sent it is usually already up — then load the thread list
  // and resume the conversation from the URL, if any.
  useEffect(() => {
    if (bootRef.current) return;
    bootRef.current = true;
    wakeAI();
    void refreshConversations();
    const fromURL = new URLSearchParams(window.location.search).get("c");
    if (fromURL) void openConversation(fromURL);
  }, [refreshConversations, openConversation]);

  // Stick to the bottom while new tokens stream in — unless the user has
  // scrolled up to re-read, in which case leave them where they are.
  useEffect(() => {
    const el = threadRef.current;
    if (!el) return;
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 140;
    if (nearBottom) el.scrollTop = el.scrollHeight;
  }, [messages]);

  function patchLast(patch: (m: Message) => Message) {
    setMessages((prev) => {
      if (prev.length === 0) return prev;
      const next = prev.slice();
      next[next.length - 1] = patch(next[next.length - 1]);
      return next;
    });
  }

  function autosize(ta: HTMLTextAreaElement) {
    ta.style.height = "auto";
    ta.style.height = `${Math.min(ta.scrollHeight, 160)}px`;
  }

  // run streams one answer into the (already appended) last assistant bubble.
  // Follow-up context is rebuilt server-side from the conversation, so the
  // client only names the thread it is in.
  async function run(q: string, convID: string | null) {
    const token = getToken();
    if (!token) return;
    wakeAI(); // the tab may have idled long enough for the service to sleep again
    setStreaming(true);
    try {
      await chat(
        token,
        workspaceId,
        q,
        {
          onMeta: (id) => {
            setConversationId(id);
            setURLConversation(id);
          },
          onStatus: (st) => {
            if (st === "waking") patchLast((m) => ({ ...m, waking: true }));
          },
          onSources: (s) => patchLast((m) => ({ ...m, sources: s, waking: false })),
          onToken: (t) => patchLast((m) => ({ ...m, content: m.content + t, waking: false })),
          onError: (msg, retryable) =>
            patchLast((m) => ({ ...m, error: msg, retryable, waking: false })),
        },
        convID ?? undefined,
      );
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        clearToken();
        router.push("/login");
        return;
      }
      // Network failures and gateway/rate-limit statuses are worth a retry;
      // client errors (quota reached, question too long) are not.
      const retryable = !(err instanceof ApiError) || err.status >= 429;
      patchLast((m) => ({
        ...m,
        error: err instanceof Error ? err.message : "chat failed",
        retryable,
        waking: false,
      }));
    } finally {
      setStreaming(false);
      void refreshConversations(); // titles and ordering follow activity
    }
  }

  async function send(raw: string) {
    const q = raw.trim();
    if (!q || streaming || !getToken()) return;

    setMessages((prev) => [
      ...prev,
      { role: "user", content: q },
      { role: "assistant", content: "" },
    ]);
    setInput("");
    if (taRef.current) taRef.current.style.height = "auto";
    await run(q, conversationId);
  }

  // retry resends the last question into the same bubble. It issues a fresh
  // request (and is metered as one); only offered on the trailing message.
  async function retry() {
    if (streaming || messages.length < 2) return;
    const question = messages[messages.length - 2];
    if (question.role !== "user") return;
    patchLast(() => ({ role: "assistant", content: "" }));
    await run(question.content, conversationId);
  }

  function onSubmit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    void send(input);
  }

  function onKeyDown(e: React.KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      formRef.current?.requestSubmit();
    }
  }

  function newChat() {
    setConversationId(null);
    setURLConversation(null);
    setMessages([]);
    setInput("");
    if (taRef.current) taRef.current.style.height = "auto";
    taRef.current?.focus();
  }

  async function removeConversation(id: string) {
    const token = getToken();
    if (!token) return;
    try {
      await deleteConversation(token, workspaceId, id);
    } catch {
      return; // keep the entry; a refresh will reconcile
    }
    setConversations((prev) => prev.filter((c) => c.id !== id));
    if (conversationId === id) newChat();
  }

  function onLogout() {
    clearToken();
    router.push("/login");
  }

  return (
    <div className="flex h-[100dvh] bg-slate-50">
      <aside className="hidden w-64 shrink-0 flex-col border-r border-slate-200 bg-white md:flex">
        <ConversationList
          conversations={conversations}
          activeId={conversationId}
          onNew={newChat}
          onOpen={(id) => void openConversation(id)}
          onDelete={(id) => void removeConversation(id)}
        />
      </aside>

      {drawerOpen && (
        <div className="fixed inset-0 z-40 md:hidden" role="dialog" aria-label="Conversations">
          <button
            aria-label="Close conversations"
            onClick={() => setDrawerOpen(false)}
            className="absolute inset-0 bg-slate-900/40"
          />
          <div className="absolute inset-y-0 left-0 flex w-72 max-w-[85vw] flex-col bg-white shadow-xl">
            <ConversationList
              conversations={conversations}
              activeId={conversationId}
              onNew={() => {
                newChat();
                setDrawerOpen(false);
              }}
              onOpen={(id) => {
                void openConversation(id);
                setDrawerOpen(false);
              }}
              onDelete={(id) => void removeConversation(id)}
            />
          </div>
        </div>
      )}

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="shrink-0 border-b border-slate-200 bg-white">
        <div className="mx-auto flex max-w-3xl items-center justify-between px-6 py-4">
          <div className="flex items-center gap-3">
            <Link
              href={`/workspaces/${workspaceId}`}
              className="text-sm text-slate-400 hover:text-slate-700"
              title="Back to documents"
            >
              ←
            </Link>
            <button
              onClick={() => setDrawerOpen(true)}
              className="rounded-lg border border-slate-200 px-2.5 py-1 text-sm text-slate-600 hover:bg-slate-100 md:hidden"
              aria-label="Open conversations"
            >
              ☰
            </button>
            <Link href="/dashboard" className="text-lg font-bold tracking-tight">
              rag<span className="text-indigo-600">desk</span>
            </Link>
          </div>
          <div className="flex items-center gap-1">
            {messages.length > 0 && (
              <button
                onClick={newChat}
                className="rounded-lg px-3 py-1.5 text-sm font-medium text-slate-600 hover:bg-slate-100 md:hidden"
              >
                New chat
              </button>
            )}
            <button
              onClick={onLogout}
              className="rounded-lg px-3 py-1.5 text-sm font-medium text-slate-600 hover:bg-slate-100"
            >
              Sign out
            </button>
          </div>
        </div>
      </header>

      <div ref={threadRef} className="flex-1 overflow-y-auto">
        <div className="mx-auto max-w-3xl px-6 py-8">
          {messages.length === 0 ? (
            <EmptyState onPick={(q) => void send(q)} />
          ) : (
            <div className="space-y-6">
              {messages.map((m, i) =>
                m.role === "user" ? (
                  <UserBubble key={i} content={m.content} />
                ) : (
                  <AssistantBubble
                    key={i}
                    message={m}
                    index={i}
                    thinking={streaming && i === messages.length - 1}
                    onRetry={
                      !streaming && m.retryable && i === messages.length - 1
                        ? () => void retry()
                        : undefined
                    }
                  />
                ),
              )}
            </div>
          )}
        </div>
      </div>

      <div className="shrink-0 border-t border-slate-200 bg-white">
        <form ref={formRef} onSubmit={onSubmit} className="mx-auto max-w-3xl px-6 py-4">
          <div className="flex items-end gap-2 rounded-2xl border border-slate-300 bg-white px-3 py-1.5 shadow-sm focus-within:border-indigo-500 focus-within:ring-2 focus-within:ring-indigo-200">
            <textarea
              ref={taRef}
              value={input}
              onChange={(e) => {
                setInput(e.target.value);
                autosize(e.target);
              }}
              onKeyDown={onKeyDown}
              rows={1}
              placeholder="Ask anything about your documents…"
              className="max-h-40 flex-1 resize-none bg-transparent py-1.5 leading-6 outline-none placeholder:text-slate-400"
            />
            <button
              type="submit"
              disabled={streaming || !input.trim()}
              aria-label="Send"
              className="mb-0.5 flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-indigo-600 text-white transition hover:bg-indigo-700 disabled:opacity-40"
            >
              {streaming ? <Spinner /> : <SendIcon />}
            </button>
          </div>
          <p className="mt-1.5 text-center text-xs text-slate-400">
            Enter to send · Shift+Enter for a new line · answers are grounded in your documents
          </p>
        </form>
      </div>
      </div>
    </div>
  );
}

function ConversationList({
  conversations,
  activeId,
  onNew,
  onOpen,
  onDelete,
}: {
  conversations: Conversation[];
  activeId: string | null;
  onNew: () => void;
  onOpen: (id: string) => void;
  onDelete: (id: string) => void;
}) {
  return (
    <>
      <div className="p-3">
        <button
          onClick={onNew}
          className="w-full rounded-lg bg-indigo-600 py-2 text-sm font-semibold text-white transition hover:bg-indigo-700"
        >
          New chat
        </button>
      </div>
      <nav className="flex-1 space-y-0.5 overflow-y-auto px-2 pb-4">
        {conversations.length === 0 ? (
          <p className="px-2 pt-2 text-xs text-slate-400">Your conversations will appear here.</p>
        ) : (
          conversations.map((c) => (
            <div
              key={c.id}
              className={`group flex items-center rounded-lg text-sm ${
                c.id === activeId
                  ? "bg-indigo-50 text-indigo-700"
                  : "text-slate-700 hover:bg-slate-100"
              }`}
            >
              <button
                onClick={() => onOpen(c.id)}
                className="flex min-w-0 flex-1 items-center gap-1.5 px-3 py-2 text-left"
                title={c.title}
              >
                <span className="min-w-0 flex-1 truncate">{c.title}</span>
                {c.source !== "app" && (
                  <span className="shrink-0 rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-medium uppercase tracking-wide text-slate-500">
                    {c.source}
                  </span>
                )}
              </button>
              <button
                onClick={() => onDelete(c.id)}
                aria-label="Delete conversation"
                title="Delete conversation"
                className="mr-1 hidden h-6 w-6 shrink-0 items-center justify-center rounded text-slate-400 hover:bg-slate-200 hover:text-slate-700 group-hover:flex"
              >
                ×
              </button>
            </div>
          ))
        )}
      </nav>
    </>
  );
}

function EmptyState({ onPick }: { onPick: (q: string) => void }) {
  return (
    <div className="mt-8 text-center">
      <div className="mx-auto flex h-14 w-14 items-center justify-center rounded-2xl bg-indigo-100 text-xl font-bold text-indigo-700">
        rd
      </div>
      <h1 className="mt-4 text-2xl font-bold text-slate-900">Ask your documents</h1>
      <p className="mx-auto mt-1 max-w-md text-sm text-slate-500">
        Grounded answers with citations you can click to jump straight to the source.
      </p>
      <div className="mt-6 flex flex-wrap justify-center gap-2">
        {EXAMPLES.map((ex) => (
          <button
            key={ex}
            onClick={() => onPick(ex)}
            className="rounded-full border border-slate-200 bg-white px-4 py-2 text-sm text-slate-700 shadow-sm transition hover:border-indigo-300 hover:bg-indigo-50 hover:text-indigo-700"
          >
            {ex}
          </button>
        ))}
      </div>
    </div>
  );
}

function UserBubble({ content }: { content: string }) {
  return (
    <div className="flex justify-end">
      <p className="max-w-[80%] whitespace-pre-wrap rounded-2xl bg-indigo-600 px-4 py-2.5 text-white">
        {content}
      </p>
    </div>
  );
}

function AssistantBubble({
  message,
  index,
  thinking,
  onRetry,
}: {
  message: Message;
  index: number;
  thinking: boolean;
  onRetry?: () => void;
}) {
  // Turn each [n] citation marker into a clickable anchor scoped to this turn.
  const withCitations = message.content.replace(
    /\[(\d+)\](?!\()/g,
    (_, n: string) => `[${n}](#cite-${index}-${n})`,
  );

  const components: Components = {
    a({ href, children }) {
      const cite = /^#cite-(\d+)-(\d+)$/.exec(href ?? "");
      if (cite) {
        const n = cite[2];
        return (
          <sup>
            <button
              type="button"
              onClick={() => focusSource(`src-${index}-${n}`)}
              className="mx-0.5 rounded bg-indigo-100 px-1 text-[0.7em] font-semibold text-indigo-700 hover:bg-indigo-200"
              title={`Jump to source ${n}`}
            >
              {n}
            </button>
          </sup>
        );
      }
      return (
        <a href={href} target="_blank" rel="noreferrer" className="text-indigo-600 underline">
          {children}
        </a>
      );
    },
  };

  return (
    <div className="flex gap-3">
      <div className="flex h-9 w-9 flex-shrink-0 items-center justify-center rounded-xl bg-indigo-100 text-sm font-bold text-indigo-700">
        rd
      </div>
      <div className="min-w-0 flex-1 rounded-2xl border border-slate-200 bg-white px-4 py-3 shadow-sm">
        {message.content ? (
          <div className="prose prose-sm prose-slate max-w-none prose-headings:mt-3 prose-headings:mb-1 prose-p:my-2 prose-li:my-0.5 prose-pre:my-2">
            <ReactMarkdown remarkPlugins={[remarkGfm]} components={components}>
              {withCitations}
            </ReactMarkdown>
          </div>
        ) : message.waking ? (
          <div className="flex items-center gap-3 py-1">
            <ThinkingDots />
            <p className="text-sm text-slate-500">
              Waking up the assistant — free services sleep when idle; this can take up to a
              minute.
            </p>
          </div>
        ) : thinking ? (
          <ThinkingDots />
        ) : null}

        {message.error && (
          <div className="mt-2 flex items-center justify-between gap-3 rounded-lg bg-red-50 px-3 py-2">
            <p className="text-sm text-red-700">{message.error}</p>
            {onRetry && (
              <button
                type="button"
                onClick={onRetry}
                className="shrink-0 rounded-md border border-red-200 bg-white px-2.5 py-1 text-xs font-semibold text-red-700 transition hover:bg-red-100"
              >
                Retry
              </button>
            )}
          </div>
        )}

        {message.sources && message.sources.length > 0 && (
          <div className="mt-4 border-t border-slate-100 pt-3">
            <p className="mb-2 text-xs font-semibold uppercase tracking-wide text-slate-400">
              Sources
            </p>
            <ul className="space-y-2">
              {message.sources.map((s, i) => (
                <li
                  key={`${s.document_id}-${i}`}
                  id={`src-${index}-${i + 1}`}
                  className="scroll-mt-24 rounded-lg bg-slate-50 px-3 py-2 transition-shadow"
                >
                  <p className="text-sm font-medium text-slate-800">
                    <span className="text-indigo-600">[{i + 1}]</span> {s.title}
                  </p>
                  <p className="mt-0.5 line-clamp-2 text-xs text-slate-500">{s.snippet}</p>
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </div>
  );
}

function ThinkingDots() {
  return (
    <div className="flex gap-1 py-1.5" aria-label="Thinking">
      <span className="h-2 w-2 animate-bounce rounded-full bg-slate-300 [animation-delay:-0.3s]" />
      <span className="h-2 w-2 animate-bounce rounded-full bg-slate-300 [animation-delay:-0.15s]" />
      <span className="h-2 w-2 animate-bounce rounded-full bg-slate-300" />
    </div>
  );
}

function SendIcon() {
  return (
    <svg viewBox="0 0 24 24" className="h-5 w-5" fill="none" stroke="currentColor" strokeWidth="2">
      <path strokeLinecap="round" strokeLinejoin="round" d="M5 12h14M13 6l6 6-6 6" />
    </svg>
  );
}

function Spinner() {
  return (
    <svg viewBox="0 0 24 24" className="h-5 w-5 animate-spin" fill="none" stroke="currentColor" strokeWidth="2">
      <path strokeLinecap="round" d="M12 3a9 9 0 1 0 9 9" />
    </svg>
  );
}
