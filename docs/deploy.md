# Deploying ragdesk

ragdesk ships its own delivery pipeline. Every push to `main` builds and
publishes both service images; from there you can run the stack anywhere that
takes a container, or one-click the included Render Blueprint.

## Continuous delivery — container images (GHCR)

The [`CD`](../.github/workflows/cd.yml) workflow builds and pushes the API and
AI images to the GitHub Container Registry on every push to `main` and on
version tags (`v*`). No extra account or cost — public packages.

```
ghcr.io/thefcan/ragdesk-api:latest      # also :sha-<commit> and :<semver>
ghcr.io/thefcan/ragdesk-ai:latest
```

Pull and run them anywhere:

```bash
docker pull ghcr.io/thefcan/ragdesk-api:latest
docker pull ghcr.io/thefcan/ragdesk-ai:latest
```

> First publish: the packages are created private. Make them public (or grant
> your host pull access) under the repo's *Packages* settings.

## One-click deploy — Render Blueprint ($0)

[`render.yaml`](../render.yaml) describes a Redis-compatible Key Value store,
the API, the AI service and the web app — all on Render's free tier. Postgres
comes from elsewhere, for a reason worth knowing: **Render's free Postgres
expires after 30 days.** When it does, the instance stops and its internal
hostname stops resolving, so every service that migrates on boot crash-loops on
`no such host` until someone opens the logs. A free Postgres that does not
expire keeps the whole stack at $0 without that cliff.

1. **Fork** this repo.
2. **Create a free Postgres with pgvector** — [Neon](https://neon.tech) or
   [Supabase](https://supabase.com) both work; the schema needs the `vector`
   extension, and the migrations create it themselves on first boot. Copy the
   connection string, and make sure it:
   - ends with **`?sslmode=require`** — Render's own database URL did not need
     it, a hosted one does, and without it the failure looks identical to a
     missing database;
   - uses the provider's **pooled** host if it offers one — free instances cap
     connections below what several services reconnecting after a cold start
     will ask for.
3. In Render: **New → Blueprint**, connect your fork. Render reads `render.yaml`
   and provisions every service, prompting for the values marked `sync: false`
   — `DATABASE_URL` among them.

   > Paste the **same** connection string for **both** `ragdesk-ai` and
   > `ragdesk-api`. They share one database and nothing verifies that they
   > agree, so a typo in one produces a half-working stack. An environment
   > group would carry the value once, but Render ignores `sync: false` inside
   > a group, and a database URL is not something to commit to the repo.
4. `REDIS_URL`, `JWT_SECRET` and the shared `AI_INTERNAL_TOKEN` are still wired
   **automatically**.
5. After the first deploy, set these URL values (they depend on the hostnames
   Render assigns) and redeploy:

   | Service | Variable | Value |
   |---------|----------|-------|
   | ragdesk-api | `AI_SERVICE_URL` | `https://ragdesk-ai.onrender.com` |
   | ragdesk-api | `CORS_ALLOWED_ORIGINS` | `https://ragdesk-web.onrender.com` |
   | ragdesk-api | `WEB_BASE_URL` | `https://ragdesk-web.onrender.com` |
   | ragdesk-web | `NEXT_PUBLIC_API_URL` | `https://ragdesk-api.onrender.com` |

6. Open the web URL and register. 🎉

> Render's free services sleep when idle, so the first request after a quiet
> spell waits on a cold start — fine for a demo. For always-on, bump the
> relevant plans. The database is no longer on that clock: it lives outside
> Render precisely so nothing expires out from under the stack.

## Embedding the widget

Workspace → **Embed widget** mints a key with an origin allowlist and shows a
copy-paste snippet:

```html
<script src="https://ragdesk-web.onrender.com/widget.js" async
        data-key="rdw_…"
        data-api="https://ragdesk-api.onrender.com"
        data-ai="https://ragdesk-ai.onrender.com"></script>
```

`data-ai` is optional but recommended on free-tier deploys: the widget pings
the AI service from the visitor's browser when the panel opens, which is the
only kind of request that wakes a slept instance (see below). The trust model
is documented in [SECURITY.md](../SECURITY.md#widget-trust-model).

## Cold starts

Free services spin down after ~15 minutes idle, and — verified live — Render
only wakes a slept service for **external** requests: server-to-server calls
(any method, fresh or pooled connections) fail instantly with 502 from the
hibernation proxy and never trigger a wake. So the wake-up is split across
the two places that can do their part:

- **The browser fires the spark**: the web app pings the AI service's
  `/healthz` (`no-cors`, fire-and-forget) when the chat or documents page
  opens and on every send — a browser request is external, so it wakes the
  service while the user is still typing.
- **The api waits and retries**: on a transient 502/503/504 it drops stale
  pooled connections, polls `GET /healthz` on fresh connections until the
  service actually answers (90s budget), then retries — streaming a
  `{"type":"status","content":"waking"}` event so the UI can say what is
  happening.

Expect the **first message after idle to take ~20–60 s**; everything after
that is instant. Wake behavior is observable at `/metrics` via
`ragdesk_ai_wakes_total`, `ragdesk_ai_retries_total` and
`ragdesk_ai_upstream_errors_total`.

A keep-warm cron was considered and deliberately skipped: pinging the AI
service around the clock (~730 instance-hours/month) would consume Render's
~750 free hours on its own and suspend the whole stack before month-end — a
strictly worse failure than a one-minute cold start. Revisit only as a
business-hours ping if the UX ever demands it.

## Real LLM answers

The Blueprint defaults to the deterministic **`fake`** providers so it runs at
$0 with no model server. The AI layer is provider-agnostic
([`ai/app/embeddings.py`](../ai/app/embeddings.py),
[`ai/app/chat.py`](../ai/app/chat.py)).

To get **real answers for free**, plug in Google **Gemini** (free tier). One key
serves both capabilities, and `gemini-embedding-001` is requested at 768
dimensions — it matches the schema, so there is no migration. On `ragdesk-ai`:

| Variable | Value |
|----------|-------|
| `EMBEDDING_PROVIDER` | `gemini` |
| `CHAT_PROVIDER` | `gemini` |
| `GEMINI_API_KEY` | your key from <https://aistudio.google.com/apikey> |

Embeddings and chat are independent — mix providers freely. Prefer a different
chat model? Set `CHAT_PROVIDER=groq` with a `GROQ_API_KEY` (Groq's free,
OpenAI-compatible API) and keep Gemini for embeddings.

Redeploy — no other code changes. Prefer a fully local model? Set the providers
to `ollama` instead and point `OLLAMA_BASE_URL` at your Ollama host.

## Real billing (optional)

To switch billing from `$0` dev mode to Stripe **test mode**, set
`STRIPE_SECRET_KEY`, `STRIPE_PRICE_PRO` and `STRIPE_WEBHOOK_SECRET` on
`ragdesk-api`, then add a Stripe webhook endpoint pointing at
`https://ragdesk-api.onrender.com/billing/webhook`.

## Other hosts

The GHCR images run on any container platform — Fly.io, Railway, a VPS with
`docker compose`, or Kubernetes. Point each service at a Postgres (with
pgvector) and a Redis, mirror the env vars from
[`.env.example`](../.env.example), and you're up. The web app also deploys
cleanly to Vercel (set `NEXT_PUBLIC_API_URL` to your API URL).
