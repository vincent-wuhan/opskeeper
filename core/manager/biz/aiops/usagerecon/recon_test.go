package usagerecon

import (
	"testing"
	"time"
)

// Tests assert invariants, not production numbers (the ledgercheck /
// deadcode gate style): every constructed break is found, a clean
// ledger yields nothing, and the checks are indifferent to input order.

var base = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func row(minute int, mutate func(*Row)) Row {
	r := Row{
		ID:      "r-" + string(rune('A'+minute%26)) + string(rune('a'+minute/26)),
		Ts:      base.Add(time.Duration(minute) * time.Minute),
		RouteID: "rt-1", Attempt: 1, SpanID: "sp",
		SessionID:   "s1",
		InputTokens: 100, OutputTokens: 40, ReportedTotal: 140,
	}
	if mutate != nil {
		mutate(&r)
	}
	return r
}

func only(fs []Finding, k Kind) []Finding {
	var out []Finding
	for _, f := range fs {
		if f.Kind == k {
			out = append(out, f)
		}
	}
	return out
}

func countKind(fs []Finding, k Kind) int { return len(only(fs, k)) }

// ---------- attempt chain ----------

func cleanChain(route string, n int, offset int) []Row {
	rows := make([]Row, 0, n)
	for i := 1; i <= n; i++ {
		a := i
		rows = append(rows, row(offset+i, func(r *Row) { r.RouteID = route; r.Attempt = a }))
	}
	return rows
}

func TestAttemptChains_CleanYieldsNothing(t *testing.T) {
	rows := append(cleanChain("rt-1", 1, 0), cleanChain("rt-2", 3, 10)...)
	rows = append(rows, cleanChain("rt-3", 5, 20)...)
	if fs := AttemptChains(rows); len(fs) != 0 {
		t.Fatalf("clean chains produced findings: %+v", fs)
	}
}

func TestAttemptChains_MissingAttemptIsFound(t *testing.T) {
	rows := cleanChain("rt-1", 4, 0)
	// Drop attempt 3 — the ledger lost a write.
	rows = append(rows[:2], rows[3:]...)
	fs := AttemptChains(rows)
	if countKind(fs, KindAttemptGap) != 1 {
		t.Fatalf("want exactly one gap finding, got %+v", fs)
	}
	f := fs[0]
	if f.RouteID != "rt-1" || f.Severity != SeverityError {
		t.Errorf("finding = %+v", f)
	}
	if f.Observed == nil || *f.Observed != 3 {
		t.Errorf("observed = %v, want the missing attempt number 3", f.Observed)
	}
}

func TestAttemptChains_DuplicateAttemptIsFound(t *testing.T) {
	rows := cleanChain("rt-1", 3, 0)
	rows = append(rows, row(9, func(r *Row) { r.RouteID = "rt-1"; r.Attempt = 2 }))
	fs := AttemptChains(rows)
	if countKind(fs, KindAttemptGap) != 1 {
		t.Fatalf("want one duplicate finding, got %+v", fs)
	}
	if fs[0].Observed == nil || *fs[0].Observed != 2 {
		t.Errorf("observed = %v, want count 2", fs[0].Observed)
	}
}

func TestAttemptChains_NotStartingAtOneIsFound(t *testing.T) {
	rows := cleanChain("rt-1", 3, 0)
	rows = append(rows, row(9, func(r *Row) { r.RouteID = "rt-2"; r.Attempt = 2 }))
	if countKind(AttemptChains(rows), KindAttemptGap) != 1 {
		t.Fatal("chain starting at 2 not flagged")
	}
}

func TestAttemptChains_UnroutedRowsIgnoredAndOrderIndifferent(t *testing.T) {
	rows := cleanChain("rt-1", 4, 0)
	rows = append(rows,
		row(50, func(r *Row) { r.RouteID = "" }), // not routed: nothing to chain
	)
	// Reverse order — the grouping must not depend on arrival order.
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	if fs := AttemptChains(rows); len(fs) != 0 {
		t.Fatalf("unordered clean input produced findings: %+v", fs)
	}
}

// ---------- token coherence ----------

func TestTokenCoherence_CleanYieldsNothing(t *testing.T) {
	rows := []Row{
		row(0, nil), // split == reported
		// reported > split: reasoning tokens folded into the total by the
		// provider — the documented, legitimate shape.
		row(1, func(r *Row) { r.ReportedTotal = 1000 }),
		// provider silent: nothing to disagree with.
		row(2, func(r *Row) { r.ReportedTotal = 0 }),
	}
	if fs := TokenCoherence(rows, 0.05); len(fs) != 0 {
		t.Fatalf("clean rows produced findings: %+v", fs)
	}
}

func TestTokenCoherence_SplitExceedsReportedIsFound(t *testing.T) {
	// split 140 vs reported 100 → 40% over, far past 5%.
	rows := []Row{row(0, func(r *Row) { r.ReportedTotal = 100 })}
	fs := TokenCoherence(rows, 0.05)
	if len(fs) != 1 || fs[0].Kind != KindTokenMismatch || fs[0].Severity != SeverityError {
		t.Fatalf("mismatch not found: %+v", fs)
	}
	if fs[0].Observed == nil || *fs[0].Observed != 140 || fs[0].Expected == nil || *fs[0].Expected != 100 {
		t.Errorf("observed/expected = %v/%v", fs[0].Observed, fs[0].Expected)
	}
}

func TestTokenCoherence_WithinToleranceIsNotAFinding(t *testing.T) {
	// split 140 vs reported 134 → 4.5% over — inside 5%.
	rows := []Row{row(0, func(r *Row) { r.ReportedTotal = 134 })}
	if fs := TokenCoherence(rows, 0.05); len(fs) != 0 {
		t.Fatalf("inside tolerance flagged: %+v", fs)
	}
	// Same row, tighter tolerance → found. Proves the knob is read.
	if fs := TokenCoherence(rows, 0.01); len(fs) != 1 {
		t.Fatal("tighter tolerance did not flag the same row")
	}
}

// ---------- coverage drift ----------

// driftRows builds two full hourly windows: hour 0 with unattributed
// share `a`, hour 1 with share `b`, each `n` rows.
func driftRows(n int, a, b float64) []Row {
	var rows []Row
	for i := 0; i < n; i++ {
		rows = append(rows, row(i, func(r *Row) {
			r.RouteID = "rt-h0-" + string(rune('A'+i%26)) + string(rune('a'+i/26))
			if float64(i) < float64(n)*a {
				r.SessionID = ""
			}
		}))
	}
	for i := 0; i < n; i++ {
		rows = append(rows, row(60+i, func(r *Row) {
			r.RouteID = "rt-h1-" + string(rune('A'+i%26)) + string(rune('a'+i/26))
			if float64(i) < float64(n)*b {
				r.SessionID = ""
			}
		}))
	}
	return rows
}

// TestCoverageDrift_SentinelSessionIsUnattributed: the store writes
// "unattributed" into session_id when no identity was passed — that row
// must count toward the unattributed share, not be mistaken for a session.
func TestCoverageDrift_SentinelSessionIsUnattributed(t *testing.T) {
	var rows []Row
	for i := 0; i < 60; i++ {
		rows = append(rows, row(i, nil))
	}
	for i := 0; i < 60; i++ {
		rows = append(rows, row(60+i, func(r *Row) { r.SessionID = "unattributed" }))
	}
	if countKind(CoverageDrift(rows, 0.20, 30), KindCoverageDrift) != 1 {
		t.Fatal("sentinel rows were counted as attributed; a real drift went unseen")
	}
}

func TestCoverageDrift_StableYieldsNothing(t *testing.T) {
	if fs := CoverageDrift(driftRows(100, 0.10, 0.12), 0.20, 30); len(fs) != 0 {
		t.Fatalf("stable coverage produced findings: %+v", fs)
	}
}

func TestCoverageDrift_SuddenRiseIsFound(t *testing.T) {
	fs := CoverageDrift(driftRows(100, 0.05, 0.60), 0.20, 30)
	if len(fs) != 1 || fs[0].Kind != KindCoverageDrift {
		t.Fatalf("drift not found: %+v", fs)
	}
	f := fs[0]
	if f.Severity != SeverityWarning {
		t.Errorf("drift is a signal to look, not proof of loss; severity = %s", f.Severity)
	}
	if want := base.Add(time.Hour); !f.WindowStart.Equal(want) {
		t.Errorf("window_start = %s, want the second window %s", f.WindowStart, want)
	}
	if f.Observed == nil || f.Expected == nil || *f.Observed-*f.Expected <= 0.20 {
		t.Errorf("observed/expected = %v/%v", f.Observed, f.Expected)
	}
}

func TestCoverageDrift_ImprovementIsNotADrift(t *testing.T) {
	// Share falling is the good direction — not a finding.
	if fs := CoverageDrift(driftRows(100, 0.60, 0.05), 0.20, 30); len(fs) != 0 {
		t.Fatalf("improvement flagged as drift: %+v", fs)
	}
}

func TestCoverageDrift_ThinWindowsAreNoise(t *testing.T) {
	// 3 rows per window moving 1/3 → 2/3: a 33-point swing on three
	// rows must not fire (minRows gates both sides).
	if fs := CoverageDrift(driftRows(3, 1.0/3.0, 2.0/3.0), 0.20, 30); len(fs) != 0 {
		t.Fatalf("thin window flagged: %+v", fs)
	}
}

// ---------- Check (all three) ----------

func TestCheck_CleanLedgerIsOK(t *testing.T) {
	rep := Check(driftRows(100, 0.05, 0.05), Options{})
	if !rep.OK() || len(rep.Findings) != 0 {
		t.Fatalf("clean ledger: ok=%v findings=%+v", rep.OK(), rep.Findings)
	}
	if rep.RowsChecked != 200 {
		t.Errorf("rows_checked = %d", rep.RowsChecked)
	}
}

func TestCheck_EveryBreakIsFoundAndReportIsNotOK(t *testing.T) {
	rows := driftRows(100, 0.05, 0.60) // drift
	// A chain with a hole: attempts 1 and 3, no 2.
	chain := cleanChain("rt-x", 3, 5)
	rows = append(rows, chain[0], chain[2])
	// A corrupt row.
	rows = append(rows, row(40, func(r *Row) { r.RouteID = "rt-z"; r.ReportedTotal = 10 }))
	rep := Check(rows, Options{})
	for _, k := range []Kind{KindAttemptGap, KindTokenMismatch, KindCoverageDrift} {
		if countKind(rep.Findings, k) != 1 {
			t.Errorf("kind %s: want 1 finding, got %+v", k, rep.Findings)
		}
	}
	if rep.OK() {
		t.Error("report with error-severity findings must not be OK")
	}
}

func TestOptions_ZeroValueUsable(t *testing.T) {
	o := Options{}.withDefaults()
	if o.TokenTolerance <= 0 || o.DriftThreshold <= 0 || o.DriftMinRows <= 0 {
		t.Errorf("zero options not defaulted: %+v", o)
	}
}
