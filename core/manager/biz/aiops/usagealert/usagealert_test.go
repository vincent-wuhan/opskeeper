package usagealert

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
)

type fakeHealth struct {
	items []ProviderHealth
}

func (f *fakeHealth) ProviderHealth(_ context.Context, _ time.Time) ([]ProviderHealth, error) {
	return f.items, nil
}

type fakeFailures struct {
	rows []SessionFailure
	from time.Time
	to   time.Time
}

func (f *fakeFailures) SessionFailures(_ context.Context, from, to time.Time, _ int) ([]SessionFailure, error) {
	f.from, f.to = from, to
	return f.rows, nil
}

type fakeRecorder struct {
	firings  []alert.FiringInput
	resolved []string
}

func (f *fakeRecorder) RecordFiring(_ context.Context, in alert.FiringInput) (*alert.FiringResult, error) {
	f.firings = append(f.firings, in)
	return &alert.FiringResult{}, nil
}

func (f *fakeRecorder) SystemResolveIncident(_ context.Context, dedupeKey, _ string, _ time.Time) (bool, error) {
	f.resolved = append(f.resolved, dedupeKey)
	return true, nil
}

var ta0 = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

// TestProviderUnreachableFiresOnlyAfterSustain — a provider classified
// unreachable for longer than the sustain threshold fires one incident
// (rule ai_provider_unreachable, dedupe per provider); a fresh
// unreachable state does not.
func TestProviderUnreachableFiresOnlyAfterSustain(t *testing.T) {
	t.Parallel()
	health := &fakeHealth{items: []ProviderHealth{
		{ProviderID: "sustained", State: HealthStateUnreachable, StateSince: ta0.Add(-15 * time.Minute), Requests: 8, Errors: 8},
		{ProviderID: "fresh", State: HealthStateUnreachable, StateSince: ta0.Add(-2 * time.Minute), Requests: 3, Errors: 3},
	}}
	rec := &fakeRecorder{}
	u := NewUsecase(health, nil, Config{UnreachableSustain: 10 * time.Minute}, nil)
	u.SetAlertRecorder(rec)

	out, err := u.EvaluateProviderHealth(context.Background(), ta0)
	if err != nil {
		t.Fatalf("EvaluateProviderHealth: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("alerts = %d, want 2 providers evaluated", len(out))
	}
	if !out[0].Fired || out[1].Fired {
		t.Errorf("Fired = %v/%v, want true/false (sustained vs fresh)", out[0].Fired, out[1].Fired)
	}
	if len(rec.firings) != 1 {
		t.Fatalf("firings = %d, want 1", len(rec.firings))
	}
	in := rec.firings[0]
	if in.Rule != RuleProviderUnreachable || in.DedupeKey != "ai_provider_unreachable:sustained" {
		t.Errorf("rule/dedupe = %q / %q", in.Rule, in.DedupeKey)
	}
	if !strings.Contains(in.Summary, "sustained") || in.Labels["provider_id"] != "sustained" {
		t.Errorf("summary/labels = %q / %v", in.Summary, in.Labels)
	}
	if in.Annotations["requests"] != "8" || in.Annotations["errors"] != "8" {
		t.Errorf("annotations = %v", in.Annotations)
	}
}

// TestProviderRecoveryResolvesTheOpenIncident — a non-unreachable state
// resolves the provider's unreachable incident through the alert loop.
func TestProviderRecoveryResolvesTheOpenIncident(t *testing.T) {
	t.Parallel()
	health := &fakeHealth{items: []ProviderHealth{
		{ProviderID: "openai", State: "healthy", StateSince: ta0.Add(-time.Hour)},
	}}
	rec := &fakeRecorder{}
	u := NewUsecase(health, nil, Config{}, nil)
	u.SetAlertRecorder(rec)

	out, err := u.EvaluateProviderHealth(context.Background(), ta0)
	if err != nil {
		t.Fatalf("EvaluateProviderHealth: %v", err)
	}
	if out[0].Fired {
		t.Error("healthy provider fired an incident")
	}
	if len(rec.firings) != 0 {
		t.Errorf("firings = %d, want 0", len(rec.firings))
	}
	if len(rec.resolved) != 1 || rec.resolved[0] != "ai_provider_unreachable:openai" {
		t.Errorf("resolved = %v, want [ai_provider_unreachable:openai]", rec.resolved)
	}
}

// TestSessionFailureRateFiresAndRecovers — a session above the failure
// ratio fires (rule ai_session_failure_rate, per-session dedupe); a
// session below it resolves its open incident.
func TestSessionFailureRateFiresAndRecovers(t *testing.T) {
	t.Parallel()
	failures := &fakeFailures{rows: []SessionFailure{
		{SessionID: "bad-session", Attempts: 10, Errors: 7},
		{SessionID: "ok-session", Attempts: 12, Errors: 1},
	}}
	rec := &fakeRecorder{}
	u := NewUsecase(nil, failures, Config{FailureWindow: 30 * time.Minute}, nil)
	u.SetAlertRecorder(rec)

	out, err := u.EvaluateSessionFailure(context.Background(), ta0)
	if err != nil {
		t.Fatalf("EvaluateSessionFailure: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("alerts = %d, want 2 sessions", len(out))
	}
	if !out[0].Fired || out[1].Fired {
		t.Errorf("Fired = %v/%v, want true/false", out[0].Fired, out[1].Fired)
	}
	if out[0].Rate != 0.7 {
		t.Errorf("rate = %v, want 0.7", out[0].Rate)
	}
	if failures.from != ta0.Add(-30*time.Minute) || !failures.to.Equal(ta0) {
		t.Errorf("window = [%v, %v), want [t0-30m, t0)", failures.from, failures.to)
	}
	if len(rec.firings) != 1 {
		t.Fatalf("firings = %d, want 1", len(rec.firings))
	}
	in := rec.firings[0]
	if in.Rule != RuleSessionFailureRate || in.DedupeKey != "ai_session_failure_rate:bad-session" {
		t.Errorf("rule/dedupe = %q / %q", in.Rule, in.DedupeKey)
	}
	if in.Annotations["failure_rate"] != "0.7000" || in.Labels["session_id"] != "bad-session" {
		t.Errorf("annotations/labels = %v / %v", in.Annotations, in.Labels)
	}
	if len(rec.resolved) != 1 || rec.resolved[0] != "ai_session_failure_rate:ok-session" {
		t.Errorf("resolved = %v, want [ai_session_failure_rate:ok-session]", rec.resolved)
	}
}

// TestWithoutRecorderReportsSkipped — an anomaly without the alert loop
// wired is reported and skipped, not failed.
func TestWithoutRecorderReportsSkipped(t *testing.T) {
	t.Parallel()
	u := NewUsecase(nil, &fakeFailures{rows: []SessionFailure{{SessionID: "s", Attempts: 10, Errors: 10}}}, Config{}, nil)
	out, err := u.EvaluateSessionFailure(context.Background(), ta0)
	if err != nil {
		t.Fatalf("EvaluateSessionFailure: %v", err)
	}
	if out[0].Fired || out[0].Skipped != "alert_loop_not_wired" {
		t.Errorf("Fired/Skipped = %v/%q, want false/alert_loop_not_wired", out[0].Fired, out[0].Skipped)
	}
}
