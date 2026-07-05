const API_URL = process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:8080";
const AI_URL = process.env.NEXT_PUBLIC_AI_URL ?? "";

// Render's hibernation only wakes a slept free-tier service for requests that
// arrive from OUTSIDE: the api's own server-side calls (any method, fresh or
// pooled connections — verified live) fail fast with 502 and never trigger a
// wake. The browser IS outside, so a fire-and-forget ping from here starts
// the AI service while the user is still reading or typing; the api's
// wake-poll then holds the chat request until the service is up.
export function wakeAI(): void {
  if (!AI_URL) return;
  void fetch(`${AI_URL}/healthz`, { mode: "no-cors", cache: "no-store" }).catch(() => {
    // Best-effort: the answer path has its own retry.
  });
}

export type User = { id: string; email: string; created_at: string };
export type Workspace = {
  id: string;
  name: string;
  slug: string;
  owner_id: string;
  role?: string;
  plan?: string;
  subscription_status?: string;
  created_at: string;
};

function headers(token?: string): HeadersInit {
  const h: Record<string, string> = { "Content-Type": "application/json" };
  if (token) h.Authorization = `Bearer ${token}`;
  return h;
}

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

async function handle<T>(res: Response): Promise<T> {
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new ApiError((data as { error?: string }).error ?? `request failed (${res.status})`, res.status);
  }
  return data as T;
}

export function register(email: string, password: string, workspace?: string) {
  return fetch(`${API_URL}/auth/register`, {
    method: "POST",
    headers: headers(),
    body: JSON.stringify({ email, password, workspace }),
  }).then(handle<{ token: string; user: User; workspace: Workspace }>);
}

export function login(email: string, password: string) {
  return fetch(`${API_URL}/auth/login`, {
    method: "POST",
    headers: headers(),
    body: JSON.stringify({ email, password }),
  }).then(handle<{ token: string; user: User }>);
}

export function listWorkspaces(token: string) {
  return fetch(`${API_URL}/workspaces`, { headers: headers(token) }).then(
    handle<{ workspaces: Workspace[] }>,
  );
}

export function createWorkspace(token: string, name: string) {
  return fetch(`${API_URL}/workspaces`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ name }),
  }).then(handle<Workspace>);
}

export type Document = {
  id: string;
  workspace_id: string;
  title: string;
  status: string;
  chunk_count: number;
  error?: string;
  source_type?: string;
  source_url?: string;
  created_at: string;
};

export function listDocuments(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/documents`, {
    headers: headers(token),
  }).then(handle<{ documents: Document[] }>);
}

export function createDocument(token: string, workspaceId: string, title: string, content: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/documents`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ title, content }),
  }).then(handle<Document>);
}

export function startCrawl(token: string, workspaceId: string, url: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/crawls`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ url }),
  }).then(handle<{ status: string; url: string }>);
}

export function reingestDocument(token: string, workspaceId: string, docId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/documents/${docId}/reingest`, {
    method: "POST",
    headers: headers(token),
  }).then(handle<{ status: string }>);
}

export function deleteDocument(token: string, workspaceId: string, docId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/documents/${docId}`, {
    method: "DELETE",
    headers: headers(token),
  }).then(handle<Record<string, never>>);
}

export type Plan = {
  id: string;
  name: string;
  price_cents: number;
  max_documents: number;
  max_chat_per_month: number;
};

export type Billing = {
  plan: string;
  status: string;
  role: string;
  period: string;
  usage: { documents: number; chat_messages: number };
  limits: { documents: number; chat_messages: number };
  plans: Plan[];
  billing_enabled: boolean;
};

export function getBilling(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/billing`, {
    headers: headers(token),
  }).then(handle<Billing>);
}

export function checkout(token: string, workspaceId: string, plan: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/billing/checkout`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ plan }),
  }).then(handle<{ url: string; mode: string }>);
}

export function devConfirm(token: string, workspaceId: string, plan: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/billing/dev-confirm`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ plan }),
  }).then(handle<{ plan: string; status: string }>);
}

export function portal(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/billing/portal`, {
    method: "POST",
    headers: headers(token),
  }).then(handle<{ url: string }>);
}

export function devCancel(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/billing/dev-cancel`, {
    method: "POST",
    headers: headers(token),
  }).then(handle<{ plan: string; status: string }>);
}

export type Source = { document_id: string; title: string; snippet: string };

export type Conversation = {
  id: string;
  workspace_id: string;
  title: string;
  source: string;
  created_at: string;
  updated_at: string;
};

export type ConversationMessage = {
  id: string;
  role: "user" | "assistant";
  content: string;
  sources?: Source[];
  created_at: string;
};

export function listConversations(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/conversations`, {
    headers: headers(token),
  }).then(handle<{ conversations: Conversation[] }>);
}

export function getConversation(token: string, workspaceId: string, conversationId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/conversations/${conversationId}`, {
    headers: headers(token),
  }).then(handle<{ conversation: Conversation; messages: ConversationMessage[] }>);
}

export function deleteConversation(token: string, workspaceId: string, conversationId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/conversations/${conversationId}`, {
    method: "DELETE",
    headers: headers(token),
  }).then(handle<Record<string, never>>);
}

export type Insights = {
  questions: number;
  answers: number;
  unanswered: number;
  cited_answers: number;
  sourced_answers: number;
  avg_sources: number;
  channels: { source: string; questions: number }[];
  documents: { status: string; count: number }[];
  daily: { day: string; questions: number }[];
};

export function getInsights(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/insights`, {
    headers: headers(token),
  }).then(handle<Insights>);
}

export type WidgetKey = {
  id: string;
  workspace_id: string;
  key: string;
  name: string;
  allowed_origins: string[];
  created_at: string;
  revoked_at?: string | null;
};

export function listWidgetKeys(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/widget-keys`, {
    headers: headers(token),
  }).then(handle<{ widget_keys: WidgetKey[] }>);
}

export function createWidgetKey(
  token: string,
  workspaceId: string,
  name: string,
  allowedOrigins: string[],
) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/widget-keys`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ name, allowed_origins: allowedOrigins }),
  }).then(handle<WidgetKey>);
}

export function revokeWidgetKey(token: string, workspaceId: string, keyId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/widget-keys/${keyId}/revoke`, {
    method: "POST",
    headers: headers(token),
  }).then(handle<Record<string, never>>);
}

export type APIKey = {
  id: string;
  workspace_id: string;
  key?: string; // full secret — present only in the creation response
  key_prefix: string;
  name: string;
  scopes: string[];
  created_at: string;
  last_used_at?: string | null;
  revoked_at?: string | null;
};

export function listAPIKeys(token: string, workspaceId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/api-keys`, {
    headers: headers(token),
  }).then(handle<{ api_keys: APIKey[] }>);
}

export function createAPIKey(token: string, workspaceId: string, name: string, scopes: string[]) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/api-keys`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ name, scopes }),
  }).then(handle<APIKey>);
}

export function revokeAPIKey(token: string, workspaceId: string, keyId: string) {
  return fetch(`${API_URL}/workspaces/${workspaceId}/api-keys/${keyId}/revoke`, {
    method: "POST",
    headers: headers(token),
  }).then(handle<Record<string, never>>);
}

type ChatHandlers = {
  // Which conversation this exchange belongs to (a new one is created
  // server-side when the request carries no conversation_id).
  onMeta?: (conversationId: string) => void;
  onSources?: (sources: Source[]) => void;
  onToken?: (token: string) => void;
  // A "waking" status means the AI service is cold-starting; the answer will
  // follow, just slower than usual.
  onStatus?: (status: string) => void;
  onError?: (message: string, retryable?: boolean) => void;
};

export async function chat(
  token: string,
  workspaceId: string,
  question: string,
  handlers: ChatHandlers,
  conversationId?: string,
): Promise<void> {
  const res = await fetch(`${API_URL}/workspaces/${workspaceId}/chat`, {
    method: "POST",
    headers: headers(token),
    body: JSON.stringify({ question, conversation_id: conversationId }),
  });
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new ApiError((data as { error?: string }).error ?? `chat failed (${res.status})`, res.status);
  }
  const reader = res.body?.getReader();
  if (!reader) return;

  const decoder = new TextDecoder();
  let buffer = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    const lines = buffer.split("\n");
    buffer = lines.pop() ?? "";
    for (const line of lines) {
      if (!line.trim()) continue;
      let parsed: unknown;
      try {
        parsed = JSON.parse(line);
      } catch {
        continue; // never let one malformed line kill the whole answer
      }
      const event = parsed as {
        type: string;
        conversation_id?: string;
        sources?: Source[];
        content?: string;
        retryable?: boolean;
      };
      if (event.type === "meta" && event.conversation_id) handlers.onMeta?.(event.conversation_id);
      else if (event.type === "sources") handlers.onSources?.(event.sources ?? []);
      else if (event.type === "token") handlers.onToken?.(event.content ?? "");
      else if (event.type === "status") handlers.onStatus?.(event.content ?? "");
      else if (event.type === "error")
        handlers.onError?.(event.content ?? "the assistant is unavailable", event.retryable);
    }
  }
}
