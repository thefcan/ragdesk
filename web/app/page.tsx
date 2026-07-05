import Link from "next/link";

const API_URL = process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:8080";

const CHANNELS = [
  {
    title: "In-app chat",
    desc: "A full chat workspace with persistent conversations, clickable [n] citations and follow-up context rebuilt server-side.",
    code: null,
  },
  {
    title: "Embeddable widget",
    desc: "One script tag puts “Ask AI” on your docs site. Origin-allowlisted keys, XSS-safe rendering, visitors keep their thread.",
    code: `<script src="…/widget.js" data-key="rdw_…" async></script>`,
  },
  {
    title: "Programmatic API",
    desc: "Scoped rd_live_ keys let your CI push docs and your backend ask questions — same grounded answers, same quotas.",
    code: `curl ${API_URL}/v1/chat -H "Authorization: Bearer rd_live_…"`,
  },
];

const STEPS = [
  {
    t: "1 · Bring your docs",
    d: "Crawl a page or a sitemap (re-crawls refresh, never duplicate), upload PDFs and text, or push from CI via the API.",
  },
  {
    t: "2 · We index them",
    d: "Pages are cleaned, chunked and embedded into pgvector — isolated per workspace, always.",
  },
  {
    t: "3 · Users get answers",
    d: "Grounded, cited, streamed. You watch citation and retrieval rates on the built-in insights page.",
  },
];

const TRUST = [
  { t: "Citations by construction", d: "Answers are grounded in retrieved chunks and cite their sources — hallucinations have nowhere to hide." },
  { t: "Tenant isolation everywhere", d: "Membership is enforced inside every query; widget and API channels can never touch in-app threads." },
  { t: "Hardened edges", d: "SSRF-guarded crawler, origin-allowlisted widget keys, hashed API secrets, rate limits on every public path." },
  { t: "Built-in quality insights", d: "Citation rate, retrieval rate, unanswered questions and per-channel volume — computed from real transcripts." },
];

const PLANS = [
  {
    name: "Free",
    price: "$0",
    tagline: "Everything you need to ship “Ask AI” on a small docs site.",
    features: ["25 documents", "100 questions / month", "All three channels", "Quality insights"],
    cta: "Start free",
    highlight: false,
  },
  {
    name: "Pro",
    price: "$29",
    tagline: "For growing docs and real traffic.",
    features: ["1,000 documents", "5,000 questions / month", "All three channels", "Priority answer capacity"],
    cta: "Upgrade in-app",
    highlight: true,
  },
];

export default function Home() {
  return (
    <div className="flex min-h-screen flex-col bg-white">
      <header className="mx-auto flex w-full max-w-6xl items-center justify-between px-6 py-5">
        <span className="text-xl font-bold tracking-tight">
          rag<span className="text-indigo-600">desk</span>
        </span>
        <nav className="flex items-center gap-1 text-sm sm:gap-3">
          <a href="#pricing" className="hidden rounded-lg px-3 py-2 font-medium text-slate-600 hover:bg-slate-100 sm:block">
            Pricing
          </a>
          <a
            href={`${API_URL}/docs`}
            target="_blank"
            rel="noreferrer"
            className="hidden rounded-lg px-3 py-2 font-medium text-slate-600 hover:bg-slate-100 sm:block"
          >
            API docs
          </a>
          <Link href="/login" className="rounded-lg px-4 py-2 font-medium text-slate-700 hover:bg-slate-100">
            Sign in
          </Link>
          <Link href="/register" className="rounded-lg bg-indigo-600 px-4 py-2 font-medium text-white hover:bg-indigo-700">
            Get started
          </Link>
        </nav>
      </header>

      <main className="flex-1">
        <section className="mx-auto flex w-full max-w-6xl flex-col items-center px-6 pb-20 pt-16 text-center">
          <span className="mb-5 inline-flex items-center gap-2 rounded-full border border-indigo-200 bg-indigo-50 px-4 py-1.5 text-sm font-medium text-indigo-700">
            ✨ “Ask AI” for your product docs
          </span>
          <h1 className="max-w-3xl text-5xl font-extrabold tracking-tight text-slate-900 sm:text-6xl">
            Your docs, answering questions.
          </h1>
          <p className="mt-6 max-w-2xl text-lg text-slate-600">
            ragdesk turns your documentation into grounded, <span className="font-semibold text-slate-800">cited answers</span> —
            in your app, on your docs site through a one-line widget, and from your CI or backend through an API.
          </p>
          <div className="mt-9 flex items-center gap-4">
            <Link href="/register" className="rounded-xl bg-indigo-600 px-6 py-3 font-semibold text-white shadow-sm hover:bg-indigo-700">
              Create your workspace
            </Link>
            <a href="#channels" className="rounded-xl border border-slate-300 bg-white px-6 py-3 font-semibold text-slate-700 hover:bg-slate-50">
              See the channels
            </a>
          </div>
          <p className="mt-4 text-xs text-slate-400">Free plan, no card. Crawl your docs and embed the widget in minutes.</p>
        </section>

        <section id="channels" className="border-t border-slate-100 bg-slate-50 py-16">
          <div className="mx-auto w-full max-w-6xl px-6">
            <h2 className="text-center text-2xl font-bold text-slate-900">One assistant, three channels</h2>
            <p className="mx-auto mt-2 max-w-xl text-center text-sm text-slate-500">
              The same grounded answers and quotas everywhere your users ask.
            </p>
            <div className="mt-10 grid gap-6 md:grid-cols-3">
              {CHANNELS.map((c) => (
                <div key={c.title} className="flex flex-col rounded-2xl border border-slate-200 bg-white p-6 text-left shadow-sm">
                  <h3 className="font-semibold text-slate-900">{c.title}</h3>
                  <p className="mt-2 flex-1 text-sm text-slate-600">{c.desc}</p>
                  {c.code && (
                    <pre className="mt-4 overflow-x-auto rounded-lg bg-slate-900 p-3 text-[11px] leading-relaxed text-slate-100">
                      {c.code}
                    </pre>
                  )}
                </div>
              ))}
            </div>
          </div>
        </section>

        <section className="py-16">
          <div className="mx-auto w-full max-w-6xl px-6">
            <h2 className="text-center text-2xl font-bold text-slate-900">How it works</h2>
            <div className="mt-10 grid gap-6 md:grid-cols-3">
              {STEPS.map((s) => (
                <div key={s.t} className="rounded-2xl border border-slate-200 bg-white p-6 text-left shadow-sm">
                  <h3 className="font-semibold text-indigo-700">{s.t}</h3>
                  <p className="mt-2 text-sm text-slate-600">{s.d}</p>
                </div>
              ))}
            </div>
          </div>
        </section>

        <section id="pricing" className="border-t border-slate-100 bg-slate-50 py-16">
          <div className="mx-auto w-full max-w-4xl px-6">
            <h2 className="text-center text-2xl font-bold text-slate-900">Simple pricing</h2>
            <p className="mx-auto mt-2 max-w-md text-center text-sm text-slate-500">
              Start free, upgrade when your docs get popular. Quotas are enforced per workspace.
            </p>
            <div className="mt-10 grid gap-6 md:grid-cols-2">
              {PLANS.map((p) => (
                <div
                  key={p.name}
                  className={`flex flex-col rounded-2xl border bg-white p-7 text-left shadow-sm ${
                    p.highlight ? "border-indigo-300 ring-2 ring-indigo-100" : "border-slate-200"
                  }`}
                >
                  <div className="flex items-baseline justify-between">
                    <h3 className="text-lg font-bold text-slate-900">{p.name}</h3>
                    <p className="text-3xl font-extrabold text-slate-900">
                      {p.price}
                      <span className="text-sm font-medium text-slate-400">/mo</span>
                    </p>
                  </div>
                  <p className="mt-1 text-sm text-slate-500">{p.tagline}</p>
                  <ul className="mt-5 flex-1 space-y-2 text-sm text-slate-700">
                    {p.features.map((f) => (
                      <li key={f} className="flex items-center gap-2">
                        <span className="text-indigo-600">✓</span> {f}
                      </li>
                    ))}
                  </ul>
                  <Link
                    href="/register"
                    className={`mt-6 rounded-xl px-5 py-2.5 text-center font-semibold ${
                      p.highlight
                        ? "bg-indigo-600 text-white hover:bg-indigo-700"
                        : "border border-slate-300 text-slate-700 hover:bg-slate-50"
                    }`}
                  >
                    {p.cta}
                  </Link>
                </div>
              ))}
            </div>
          </div>
        </section>

        <section className="py-16">
          <div className="mx-auto w-full max-w-6xl px-6">
            <h2 className="text-center text-2xl font-bold text-slate-900">Built like you&apos;d build it</h2>
            <div className="mt-10 grid gap-6 sm:grid-cols-2">
              {TRUST.map((f) => (
                <div key={f.t} className="rounded-2xl border border-slate-200 bg-white p-6 text-left shadow-sm">
                  <h3 className="font-semibold text-slate-900">{f.t}</h3>
                  <p className="mt-2 text-sm text-slate-600">{f.d}</p>
                </div>
              ))}
            </div>
            <p className="mt-6 text-center text-sm text-slate-500">
              The security model is public —{" "}
              <a
                href="https://github.com/thefcan/ragdesk/blob/main/SECURITY.md"
                target="_blank"
                rel="noreferrer"
                className="font-medium text-indigo-600 hover:underline"
              >
                read SECURITY.md
              </a>
              .
            </p>
          </div>
        </section>
      </main>

      <footer className="border-t border-slate-100">
        <div className="mx-auto flex w-full max-w-6xl flex-col items-center justify-between gap-2 px-6 py-8 text-sm text-slate-400 sm:flex-row">
          <span>ragdesk — Go · Python · Next.js · Postgres/pgvector</span>
          <a
            href="https://github.com/thefcan/ragdesk"
            target="_blank"
            rel="noreferrer"
            className="hover:text-slate-600"
          >
            github.com/thefcan/ragdesk
          </a>
        </div>
      </footer>
    </div>
  );
}
