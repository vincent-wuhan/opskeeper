package usageanomaly

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
)

// fakeLedger feeds CostWindow from a queue and remembers the windows it
// was asked for; TopCostContributors answers the two configured buckets.
type fakeLedger struct {
	costs    []float64
	topByDim map[string][]Contribution
	windows  [][2]time.Time
	dimCalls []string
	costErr  error
	topErr   error
}

func (f *fakeLedger) CostWindow(_ context.Context, from, to time.Time) (float64, error) {
	f.windows = append(f.windows, [2]time.Time{from, to})
	if f.costErr != nil {
		return 0, f.costErr
	}
	if len(f.costs) == 0 {
		return 0, nil
	}
	v := f.costs[0]
	f.costs = f.costs[1:]
	return v, nil
}

func (f *fakeLedger) TopCostContributors(_ context.Context, dimension string, _, _ time.Time, _ int) ([]Contribution, error) {
	f.dimCalls = append(f.dimCalls, dimension)
	if f.topErr != nil {
		return nil, f.topErr
	}
	return f.topByDim[dimension], nil
}

type fakeAlerts struct {
	inputs []alert.FiringInput
}

func (f *fakeAlerts) RecordFiring(_ context.Context, in alert.FiringInput) (*alert.FiringResult, error) {
	f.inputs = append(f.inputs, in)
	return &alert.FiringResult{}, nil
}

var t0 = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// TestEvaluateOnceAlertsWhenCostSpikes — current 10 USD over 24h against
// a 7-day baseline of 2 USD/day: ratio 5, over the 2.0 threshold. The
// alert carries the ratio and the top model / session (the scenario of
// the ai-cost-governance spec).
func TestEvaluateOnceAlertsWhenCostSpikes(t *testing.T) {
	t.Parallel()
	l := &fakeLedger{
		costs: []float64{10.0, 14.0}, // current, baseline total (14 / 7 = 2/day)
		topByDim: map[string][]Contribution{
			DimensionModel:   {{Key: "claude-opus", CostUSD: 7.5}},
			DimensionSession: {{Key: "sess-42", CostUSD: 6.0}},
		},
	}
	alerts := &fakeAlerts{}
	u := NewUsecase(l, Config{}, nil)
	u.SetAlertRecorder(alerts)

	res, err := u.EvaluateOnce(context.Background(), t0)
	if err != nil {
		t.Fatalf("EvaluateOnce: %v", err)
	}
	if !res.Anomalous || !res.Alerted {
		t.Fatalf("res = %+v, want anomalous + alerted", res)
	}
	if res.CurrentUSD != 10.0 || res.BaselineUSD != 2.0 || res.Ratio != 5.0 {
		t.Errorf("current/baseline/ratio = %v/%v/%v, want 10/2/5", res.CurrentUSD, res.BaselineUSD, res.Ratio)
	}
	if res.WindowTo != t0 || res.WindowFrom != t0.Add(-24*time.Hour) {
		t.Errorf("window = [%v, %v), want [t0-24h, t0)", res.WindowFrom, res.WindowTo)
	}
	if res.BaselineTo != t0.Add(-24*time.Hour) || res.BaselineFrom != t0.Add(-8*24*time.Hour) {
		t.Errorf("baseline = [%v, %v), want [t0-8d, t0-24h)", res.BaselineFrom, res.BaselineTo)
	}
	if res.TopModel == nil || res.TopModel.Key != "claude-opus" {
		t.Errorf("TopModel = %+v, want claude-opus", res.TopModel)
	}
	if res.TopSession == nil || res.TopSession.Key != "sess-42" {
		t.Errorf("TopSession = %+v, want sess-42", res.TopSession)
	}
	if len(alerts.inputs) != 1 {
		t.Fatalf("alerts = %d, want 1", len(alerts.inputs))
	}
	in := alerts.inputs[0]
	if in.Rule != AlertRule || !strings.Contains(in.Summary, "5.0x") {
		t.Errorf("alert rule/summary = %q / %q", in.Rule, in.Summary)
	}
	if in.DedupeKey != "ai_cost_anomaly:2026-12-26" {
		t.Errorf("dedupe key = %q, want ai_cost_anomaly:2026-12-26", in.DedupeKey)
	}
	if in.Annotations["top_model"] != "claude-opus" || in.Annotations["top_session"] != "sess-42" {
		t.Errorf("annotations = %v, want top_model/top_session", in.Annotations)
	}
	if in.Annotations["ratio"] != "5.00" {
		t.Errorf("ratio annotation = %q, want 5.00", in.Annotations["ratio"])
	}
}

// TestEvaluateOnceNotAnomalousBelowThreshold — the four gates that keep a
// quiet day quiet: ratio under threshold, cost under the floor, zero
// baseline, and a clean window.
func TestEvaluateOnceNotAnomalousBelowThreshold(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		costs    []float64 // current, baselineTotal
		wantAnom bool
	}{
		{"ratio 1.5 below 2.0", []float64{3.0, 14.0}, false},
		{"current under floor", []float64{0.5, 0.5}, false},
		{"zero baseline", []float64{5.0, 0}, false},
		{"ratio exactly 2.0", []float64{4.0, 14.0}, true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := &fakeLedger{costs: tc.costs}
			alerts := &fakeAlerts{}
			u := NewUsecase(l, Config{}, nil)
			u.SetAlertRecorder(alerts)
			res, err := u.EvaluateOnce(context.Background(), t0)
			if err != nil {
				t.Fatalf("EvaluateOnce: %v", err)
			}
			if res.Anomalous != tc.wantAnom {
				t.Errorf("Anomalous = %v, want %v (res %+v)", res.Anomalous, tc.wantAnom, res)
			}
			if tc.wantAnom && len(alerts.inputs) != 1 {
				t.Errorf("alerts = %d, want 1", len(alerts.inputs))
			}
			if !tc.wantAnom && len(alerts.inputs) != 0 {
				t.Errorf("alerts = %d, want 0 for a non-anomalous pass", len(alerts.inputs))
			}
		})
	}
}

// TestEvaluateOnceWithoutRecorderSkipsInsteadOfFailing — a detector
// wired without the alert loop still evaluates; the pass reports the
// anomaly and names the skip.
func TestEvaluateOnceWithoutRecorderSkipsInsteadOfFailing(t *testing.T) {
	t.Parallel()
	l := &fakeLedger{costs: []float64{10.0, 14.0}}
	u := NewUsecase(l, Config{}, nil)
	res, err := u.EvaluateOnce(context.Background(), t0)
	if err != nil {
		t.Fatalf("EvaluateOnce: %v", err)
	}
	if !res.Anomalous || res.Alerted {
		t.Errorf("Anomalous/Alerted = %v/%v, want true/false", res.Anomalous, res.Alerted)
	}
	if res.Skipped != "alert_loop_not_wired" {
		t.Errorf("Skipped = %q, want alert_loop_not_wired", res.Skipped)
	}
}

// TestAlertDedupeKeyIsStableWithinTheDay — two passes on the same UTC day
// must land on one incident; the next day opens a new one.
func TestAlertDedupeKeyIsStableWithinTheDay(t *testing.T) {
	t.Parallel()
	noon := AlertDedupeKey(t0)
	late := AlertDedupeKey(t0.Add(11 * time.Hour))
	if noon != late {
		t.Errorf("same-day keys differ: %q vs %q", noon, late)
	}
	next := AlertDedupeKey(t0.Add(24 * time.Hour))
	if next == noon {
		t.Errorf("next-day key collides with today: %q", next)
	}
}
