package ai

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Registered on the default registry, which /metrics already serves. Labelled
// by endpoint ("chat"/"ingest") only, so cardinality stays bounded.
var (
	aiUpstreamErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "ragdesk_ai_upstream_errors_total",
		Help: "Transient gateway failures observed when calling the AI service, by endpoint.",
	}, []string{"endpoint"})

	aiWakes = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "ragdesk_ai_wakes_total",
		Help: "Wake-and-wait attempts against a slept AI service, by outcome (ok, timeout, error).",
	}, []string{"outcome"})

	aiRetries = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "ragdesk_ai_retries_total",
		Help: "Requests re-attempted against the AI service after a wake or backoff, by endpoint.",
	}, []string{"endpoint"})
)
