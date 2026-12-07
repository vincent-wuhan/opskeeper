// Package usageledgercheck is the gate form of the usage ledger's
// self-reconciliation (ai-observability task 1.6).
//
// The checks themselves live beside the ledger's domain
// (core/manager/biz/aiops/usagerecon) because that is where a cron job
// will call them. This package is the CI throat: it runs the checks over
// a synthetic ledger and asserts INVARIANTS — a clean ledger passes, each
// of the three constructed breaks is caught, and the three breaks are
// distinguishable from one another. It asserts no production number
// (the ledgercheck / deadcode gate rule: tests assert invariants, not
// numbers).
//
// SCOPE: wave-1 reconciliation is ledger self-check, not span diff — see
// usagerecon's package comment for the ruling and why it is deferred.
package usageledgercheck

import (
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagerecon"
)

var gateBase = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func gateRow(min int, mutate func(*usagerecon.Row)) usagerecon.Row {
	r := usagerecon.Row{
		ID:      "g-" + string(rune('A'+min%26)) + string(rune('a'+min/26)),
		Ts:      gateBase.Add(time.Duration(min) * time.Minute),
		RouteID: "rt-" + string(rune('A'+min%26)) + string(rune('a'+min/26)),
		Attempt: 1, SpanID: "sp", SessionID: "s1",
		InputTokens: 100, OutputTokens: 40, ReportedTotal: 140,
	}
	if mutate != nil {
		mutate(&r)
	}
	return r
}

func count(fs []usagerecon.Finding, k usagerecon.Kind) int {
	n := 0
	for _, f := range fs {
		if f.Kind == k {
			n++
		}
	}
	return n
}

// TestRecon_CleanLedgerPasses is the gate's own control: with no break
// present the report is OK and empty. A checker that cannot pass is not
// a gate, it is an outage.
func TestRecon_CleanLedgerPasses(t *testing.T) {
	var rows []usagerecon.Row
	for i := 0; i < 200; i++ {
		rows = append(rows, gateRow(i, nil))
	}
	rep := usagerecon.Check(rows, usagerecon.Options{})
	if !rep.OK() || len(rep.Findings) != 0 {
		t.Fatalf("clean ledger: ok=%v findings=%+v", rep.OK(), rep.Findings)
	}
}

// TestRecon_EveryBreakIsCaught walks the three wave-1 scenarios the task
// names: a route_id attempt break, a token/total disagreement, and an
// unattributed surge. Each must yield exactly one finding of its own
// kind — never another kind (the checks must not mask each other).
func TestRecon_EveryBreakIsCaught(t *testing.T) {
	t.Run("attempt chain break", func(t *testing.T) {
		rows := []usagerecon.Row{
			gateRow(1, func(r *usagerecon.Row) { r.RouteID = "rt-broken"; r.Attempt = 1 }),
			gateRow(2, func(r *usagerecon.Row) { r.RouteID = "rt-broken"; r.Attempt = 3 }),
		}
		fs := usagerecon.Check(rows, usagerecon.Options{}).Findings
		if count(fs, usagerecon.KindAttemptGap) != 1 || len(fs) != 1 {
			t.Fatalf("want one attempt_gap, got %+v", fs)
		}
	})
	t.Run("token split vs reported_total", func(t *testing.T) {
		rows := []usagerecon.Row{gateRow(1, func(r *usagerecon.Row) { r.ReportedTotal = 50 })}
		fs := usagerecon.Check(rows, usagerecon.Options{}).Findings
		if count(fs, usagerecon.KindTokenMismatch) != 1 || len(fs) != 1 {
			t.Fatalf("want one token_mismatch, got %+v", fs)
		}
	})
	t.Run("unattributed surge", func(t *testing.T) {
		var rows []usagerecon.Row
		for i := 0; i < 60; i++ { // window 1: fully attributed
			rows = append(rows, gateRow(i, nil))
		}
		for i := 0; i < 60; i++ { // window 2: fully unattributed
			rows = append(rows, gateRow(60+i, func(r *usagerecon.Row) { r.SessionID = "" }))
		}
		fs := usagerecon.Check(rows, usagerecon.Options{}).Findings
		if count(fs, usagerecon.KindCoverageDrift) != 1 || len(fs) != 1 {
			t.Fatalf("want one coverage_drift, got %+v", fs)
		}
	})
}

// TestRecon_FindingsAreSerializableShape: the gate and any future alert
// key on Kind / Severity strings; they are a closed vocabulary that must
// not drift silently.
func TestRecon_FindingVocabulary(t *testing.T) {
	want := map[usagerecon.Kind]bool{
		usagerecon.KindAttemptGap:    true,
		usagerecon.KindTokenMismatch: true,
		usagerecon.KindCoverageDrift: true,
	}
	got := map[usagerecon.Kind]bool{}
	for _, f := range usagerecon.Check([]usagerecon.Row{
		gateRow(1, func(r *usagerecon.Row) { r.RouteID = "x"; r.Attempt = 2 }),
		gateRow(2, func(r *usagerecon.Row) { r.ReportedTotal = 1 }),
	}, usagerecon.Options{}).Findings {
		got[f.Kind] = true
	}
	for k := range got {
		if !want[k] {
			t.Errorf("finding kind %q not in the closed vocabulary", k)
		}
	}
}
