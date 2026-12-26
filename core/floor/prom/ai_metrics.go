package prom

import (
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
)

// AI usage metric families — the in-memory projection of the AI usage
// ledger (ai-observability D8 / task 8.1).
//
// The ledger tables are the source of truth; these series exist so the
// existing Prometheus/Grafana stack can alert and graph on the same
// numbers without a join. Label cardinality is a whitelist, fixed here:
//
//	provider, model, source, consumer, status — the five bounded dims
//
// session_id / user_id / task_id are deliberately NOT labels: they are
// high-cardinality ids and "who spent what" is answered by the ledger's
// query API, not by PromQL (D8: 高基数把 Prometheus 打爆 → 白名单 + API).
var (
	// AIUsageTokensTotal counts provider-reported tokens per ledger row.
	// Labels: provider, model, source, consumer, status, direction
	// (input | output). Only provider-reported segments are counted — a
	// missing segment is not a free segment (the ledger's own D4 rule).
	AIUsageTokensTotal *prometheus.CounterVec

	// AIUsageCostUSDTotal counts the ledger's cost snapshot for each row
	// (ai-observability D4: cost_reported_usd preferred, cost_computed_usd
	// fallback) — the USD amount per provider/model/source/consumer/status.
	// Same bounded label whitelist as AIUsageTokensTotal (no session/user).
	AIUsageCostUSDTotal *prometheus.CounterVec

	// AIRequestDurationSeconds observes one settled attempt's total_ms
	// (wall clock from call start to settled reply), by provider/model/
	// source/status. Rows whose total_ms is NULL are not observed: the
	// ledger records "not measured" honestly and so does the histogram.
	AIRequestDurationSeconds *prometheus.HistogramVec

	// AIProviderHealth is the current classified health of each provider
	// (healthy | degraded | unreachable), set whenever the provider
	// health read path classifies it. `state` is a closed three-value set;
	// the previous state's series is removed on every set so exactly one
	// state reads 1 per provider.
	AIProviderHealth *prometheus.GaugeVec
)

// aiRequestDurationBuckets covers fast chat calls through slow streamed
// completions (same shape as llmCallBuckets: seconds).
var aiRequestDurationBuckets = []float64{0.1, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}

// registerAIMetrics registers the AI usage metric families on the shared
// registry. Called from RegisterManagerMetrics; package globals, like the
// rest of the manager's self-observation metrics.
func registerAIMetrics(registerer prometheus.Registerer, log *slog.Logger) {
	tokens := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "ai_usage_tokens_total",
			Help: "AI ledger token segments counted at flush time, by provider, model, source, consumer, status and direction (input|output).",
		},
		[]string{"provider", "model", "source", "consumer", "status", "direction"},
	)
	dur := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "ai_request_duration_seconds",
			Help:    "AI provider attempt wall-clock duration (total_ms) in seconds, by provider, model, source and status.",
			Buckets: aiRequestDurationBuckets,
		},
		[]string{"provider", "model", "source", "status"},
	)
	cost := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "ai_usage_cost_usd_total",
			Help: "AI ledger cost in USD (reported preferred, computed fallback) counted at flush time, by provider, model, source, consumer and status.",
		},
		[]string{"provider", "model", "source", "consumer", "status"},
	)
	health := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "ai_provider_health",
			Help: "AI provider health classification (healthy|degraded|unreachable) — 1 for the current state, removed before each set.",
		},
		[]string{"provider", "state"},
	)
	AIUsageTokensTotal = registerOrExistingCounterVec(registerer, tokens, log)
	AIUsageCostUSDTotal = registerOrExistingCounterVec2(registerer, cost, log, "ai_usage_cost_usd_total")
	AIRequestDurationSeconds = registerOrExistingHistogramVec(registerer, dur, log)
	AIProviderHealth = registerOrExistingGaugeVec(registerer, health, log)
}

// ObserveAIUsage records one ledger row into the metric families. Callers
// pass only the whitelisted labels; a nil totalMs means the ledger did not
// measure the duration and nothing is observed there.
func ObserveAIUsage(provider, model, source, consumer, status string, inputTokens, outputTokens int64, totalMs *int64) {
	if AIUsageTokensTotal != nil {
		if inputTokens > 0 {
			AIUsageTokensTotal.WithLabelValues(provider, model, source, consumer, status, "input").Add(float64(inputTokens))
		}
		if outputTokens > 0 {
			AIUsageTokensTotal.WithLabelValues(provider, model, source, consumer, status, "output").Add(float64(outputTokens))
		}
	}
	if AIRequestDurationSeconds != nil && totalMs != nil && *totalMs > 0 {
		AIRequestDurationSeconds.WithLabelValues(provider, model, source, status).Observe(float64(*totalMs) / 1000)
	}
}

// ObserveAICost records the USD cost of one ledger row. A non-positive
// cost is not observed: a counter that adds 0 is a series nobody needs.
func ObserveAICost(provider, model, source, consumer, status string, costUSD float64) {
	if AIUsageCostUSDTotal == nil || costUSD <= 0 {
		return
	}
	AIUsageCostUSDTotal.WithLabelValues(provider, model, source, consumer, status).Add(costUSD)
}

// SetAIProviderHealth records the current health classification for one
// provider. The provider's previous state series is deleted first so
// exactly one state reads 1 per provider. Empty provider or state is a
// no-op (nothing to classify).
func SetAIProviderHealth(provider, state string) {
	if AIProviderHealth == nil || provider == "" || state == "" {
		return
	}
	AIProviderHealth.DeletePartialMatch(prometheus.Labels{"provider": provider})
	AIProviderHealth.WithLabelValues(provider, state).Set(1)
}
