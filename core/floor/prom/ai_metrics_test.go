package prom

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// findFamily returns the gathered metric family by name, or nil.
func findFamily(t *testing.T, reg *prometheus.Registry, name string) *dto.MetricFamily {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() == name {
			return f
		}
	}
	return nil
}

// TestAIMetricsFamiliesAreRegistered — the three ledger-projection
// families exist once RegisterManagerMetrics ran (D8 / task 8.1).
func TestAIMetricsFamiliesAreRegistered(t *testing.T) {
	reg := prometheus.NewRegistry()
	RegisterManagerMetrics(reg, nil)
	ObserveAIUsage("openai", "gpt-x", "chat", "acme", "ok", 11, 7, int64Ptr(1500))
	ObserveAICost("openai", "gpt-x", "chat", "acme", "ok", 0.25)
	SetAIProviderHealth("openai", "healthy")

	for _, name := range []string{"ai_usage_tokens_total", "ai_usage_cost_usd_total", "ai_request_duration_seconds", "ai_provider_health"} {
		if findFamily(t, reg, name) == nil {
			t.Errorf("family %q not gathered after registration", name)
		}
	}
}

// TestAIUsageTokensCarriesOnlyTheWhitelistedLabels — provider, model,
// source, consumer, status, direction. The session/user ids are not
// labels (高基数不进 PromQL — D8).
func TestAIUsageTokensCarriesOnlyTheWhitelistedLabels(t *testing.T) {
	reg := prometheus.NewRegistry()
	RegisterManagerMetrics(reg, nil)
	ObserveAIUsage("openai", "gpt-x", "chat", "acme", "ok", 11, 7, int64Ptr(1500))

	f := findFamily(t, reg, "ai_usage_tokens_total")
	if f == nil {
		t.Fatal("ai_usage_tokens_total missing")
	}
	if len(f.Metric) != 2 {
		t.Fatalf("token series = %d, want 2 (input + output)", len(f.Metric))
	}
	for _, m := range f.Metric {
		labels := map[string]string{}
		for _, l := range m.Label {
			labels[l.GetName()] = l.GetValue()
		}
		for _, forbidden := range []string{"session_id", "session", "user_id", "task_id"} {
			if _, ok := labels[forbidden]; ok {
				t.Errorf("forbidden high-cardinality label %q present: %v", forbidden, labels)
			}
		}
		for _, want := range []string{"provider", "model", "source", "consumer", "status", "direction"} {
			if _, ok := labels[want]; !ok {
				t.Errorf("missing whitelist label %q: %v", want, labels)
			}
		}
	}
}

// TestAIProviderHealthKeepsOneStatePerProvider — setting a new state
// removes the previous one so exactly one state reads 1 per provider.
func TestAIProviderHealthKeepsOneStatePerProvider(t *testing.T) {
	reg := prometheus.NewRegistry()
	RegisterManagerMetrics(reg, nil)
	SetAIProviderHealth("openai", "healthy")
	SetAIProviderHealth("openai", "degraded")
	SetAIProviderHealth("anthropic", "healthy")

	f := findFamily(t, reg, "ai_provider_health")
	if f == nil {
		t.Fatal("ai_provider_health missing")
	}
	if len(f.Metric) != 2 {
		t.Fatalf("health series = %d, want 2 (one per provider)", len(f.Metric))
	}
	for _, m := range f.Metric {
		labels := map[string]string{}
		for _, l := range m.Label {
			labels[l.GetName()] = l.GetValue()
		}
		if labels["provider"] == "openai" && labels["state"] != "degraded" {
			t.Errorf("openai state = %q, want degraded after the second set", labels["state"])
		}
		if m.GetGauge().GetValue() != 1 {
			t.Errorf("gauge value = %v, want 1", m.GetGauge().GetValue())
		}
	}
}

func int64Ptr(v int64) *int64 { return &v }

// TestAICostCountsOnlyPositiveAmounts — the cost counter adds the USD
// snapshot of a row; a zero/negative cost is not observed.
func TestAICostCountsOnlyPositiveAmounts(t *testing.T) {
	reg := prometheus.NewRegistry()
	RegisterManagerMetrics(reg, nil)
	ObserveAICost("openai", "gpt-x", "chat", "acme", "ok", 0.25)
	ObserveAICost("openai", "gpt-x", "chat", "acme", "ok", 0)

	f := findFamily(t, reg, "ai_usage_cost_usd_total")
	if f == nil {
		t.Fatal("ai_usage_cost_usd_total missing")
	}
	if len(f.Metric) != 1 {
		t.Fatalf("cost series = %d, want 1 (the zero-cost call must not open a series)", len(f.Metric))
	}
	if got := f.Metric[0].GetCounter().GetValue(); got != 0.25 {
		t.Errorf("cost = %v, want 0.25", got)
	}
}
