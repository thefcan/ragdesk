// Package server wires the HTTP router, middleware and dependencies.
package server

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"

	"github.com/thefcan/ragdesk/api/internal/ai"
	"github.com/thefcan/ragdesk/api/internal/auth"
	"github.com/thefcan/ragdesk/api/internal/billing"
	"github.com/thefcan/ragdesk/api/internal/ingest"
	"github.com/thefcan/ragdesk/api/internal/store"
)

// Server holds the router and its backing dependencies.
type Server struct {
	router     *chi.Mux
	store      *store.Store
	rdb        *redis.Client
	issuer     *auth.Issuer
	ai         *ai.Client
	queue      *ingest.Queue
	billing    billing.Provider
	origins    []string
	webBaseURL string
	log        *slog.Logger
}

// New constructs a Server with production middleware and routes registered.
func New(st *store.Store, rdb *redis.Client, iss *auth.Issuer, aiClient *ai.Client, billingProvider billing.Provider, corsOrigins []string, webBaseURL string, log *slog.Logger) *Server {
	s := &Server{
		router:     chi.NewRouter(),
		store:      st,
		rdb:        rdb,
		issuer:     iss,
		ai:         aiClient,
		queue:      ingest.NewQueue(st),
		billing:    billingProvider,
		origins:    corsOrigins,
		webBaseURL: webBaseURL,
		log:        log,
	}
	s.routes()
	return s
}

// Request deadlines. chi's Timeout middleware only sets a context deadline and
// never buffers the ResponseWriter, so streaming responses keep flushing; do
// not replace it with http.TimeoutHandler, which buffers and breaks streaming.
const (
	// requestTimeout bounds every non-streaming request.
	requestTimeout = 60 * time.Second
	// chatTimeout bounds a chat request end-to-end. It must fit waking a slept
	// free-tier AI service (~20-75s observed) plus a retry and the LLM
	// generation itself, which the general budget does not.
	chatTimeout = 180 * time.Second
)

func (s *Server) routes() {
	r := s.router
	r.Use(middleware.RequestID)
	// middleware.RealIP is intentionally omitted: it trusts client-supplied
	// X-Forwarded-For / X-Real-IP headers and is spoofable (chi GHSA advisories).
	r.Use(middleware.Recoverer)
	r.Use(s.metrics)
	r.Use(s.requestLogger)

	// App routes: CORS restricted to the web app's origins.
	r.Group(func(r chi.Router) {
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins:   s.origins,
			AllowedMethods:   []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions},
			AllowedHeaders:   []string{"Authorization", "Content-Type"},
			AllowCredentials: false,
			MaxAge:           300,
		}))

		// Everything except the streaming chat shares the general deadline. The
		// Stripe webhook in particular must answer fast, so it stays here.
		r.Group(func(r chi.Router) {
			r.Use(middleware.Timeout(requestTimeout))

			r.Get("/healthz", s.handleHealth)
			r.Get("/readyz", s.handleReady)
			r.Get("/version", s.handleVersion)
			// Prometheus scrape target (Go runtime, process and per-route HTTP metrics).
			r.Handle("/metrics", promhttp.Handler())
			// Interactive API reference (Swagger UI) + the raw OpenAPI spec.
			r.Get("/docs", s.handleDocs)
			r.Get("/openapi.yaml", s.handleOpenAPISpec)

			// Stripe webhook: public (Stripe signs the payload) and verified inside.
			r.Post("/billing/webhook", s.handleStripeWebhook)

			r.Route("/auth", func(r chi.Router) {
				r.Use(s.rateLimit(10, time.Minute))
				r.Post("/register", s.handleRegister)
				r.Post("/login", s.handleLogin)
			})

			r.Group(func(r chi.Router) {
				r.Use(s.requireAuth)
				r.Get("/workspaces", s.handleListWorkspaces)
				r.Post("/workspaces", s.handleCreateWorkspace)
				r.Get("/workspaces/{id}", s.handleGetWorkspace)
				r.Get("/workspaces/{id}/members", s.handleListMembers)
				r.Post("/workspaces/{id}/members", s.handleAddMember)
				r.Get("/workspaces/{id}/documents", s.handleListDocuments)
				r.Post("/workspaces/{id}/documents", s.handleCreateDocument)
				r.Post("/workspaces/{id}/documents/{docId}/reingest", s.handleReingestDocument)
				r.Post("/workspaces/{id}/crawls", s.handleStartCrawl)
				r.Delete("/workspaces/{id}/documents/{docId}", s.handleDeleteDocument)
				r.Get("/workspaces/{id}/conversations", s.handleListConversations)
				r.Get("/workspaces/{id}/conversations/{convId}", s.handleGetConversation)
				r.Delete("/workspaces/{id}/conversations/{convId}", s.handleDeleteConversation)
				r.Get("/workspaces/{id}/widget-keys", s.handleListWidgetKeys)
				r.Post("/workspaces/{id}/widget-keys", s.handleCreateWidgetKey)
				r.Post("/workspaces/{id}/widget-keys/{keyId}/revoke", s.handleRevokeWidgetKey)
				r.Get("/workspaces/{id}/api-keys", s.handleListAPIKeys)
				r.Post("/workspaces/{id}/api-keys", s.handleCreateAPIKey)
				r.Post("/workspaces/{id}/api-keys/{keyId}/revoke", s.handleRevokeAPIKey)
				r.Get("/workspaces/{id}/insights", s.handleInsights)
				r.Get("/workspaces/{id}/billing", s.handleGetBilling)
				r.Post("/workspaces/{id}/billing/checkout", s.handleCheckout)
				r.Post("/workspaces/{id}/billing/portal", s.handlePortal)
				r.Post("/workspaces/{id}/billing/dev-confirm", s.handleDevConfirm)
				r.Post("/workspaces/{id}/billing/dev-cancel", s.handleDevCancel)
			})
		})

		// The chat stream gets its own, longer deadline (see chatTimeout).
		r.Group(func(r chi.Router) {
			r.Use(middleware.Timeout(chatTimeout))
			r.Use(s.requireAuth)
			r.With(s.userRateLimit(20, time.Minute)).Post("/workspaces/{id}/chat", s.handleChat)
		})
	})

	// Public widget endpoint: embedded on customer sites, so CORS must admit
	// any origin at the protocol level — preflights carry no body, hence no
	// widget key to check against. The real gate is in the handler: the
	// request's Origin must match the key's allowlist exactly, plus per-IP
	// and per-key rate limits and the workspace's plan quota.
	r.Group(func(r chi.Router) {
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins:   []string{"*"},
			AllowedMethods:   []string{http.MethodPost, http.MethodOptions},
			AllowedHeaders:   []string{"Content-Type"},
			AllowCredentials: false,
			MaxAge:           300,
		}))
		r.Use(middleware.Timeout(chatTimeout))
		r.With(s.rateLimit(30, time.Minute)).Post("/public/chat", s.handlePublicChat)
	})

	// Programmatic v1 API: server-to-server, authenticated by hashed API keys
	// with per-endpoint scopes (no CORS — not a browser surface).
	r.Group(func(r chi.Router) {
		r.Use(middleware.Timeout(chatTimeout))
		r.Use(s.requireAPIKey("chat"))
		r.With(s.rateLimitBy(apiKeyRateLimit, apiKeyRateWindow, func(r *http.Request) string {
			return apiKeyFrom(r.Context()).ID
		})).Post("/v1/chat", s.handleV1Chat)
	})
	r.Group(func(r chi.Router) {
		r.Use(middleware.Timeout(requestTimeout))
		r.Use(s.requireAPIKey("documents"))
		r.Post("/v1/documents", s.handleV1CreateDocument)
		r.Get("/v1/documents", s.handleV1ListDocuments)
	})
}

// Handler exposes the configured http.Handler.
func (s *Server) Handler() http.Handler {
	return s.router
}
