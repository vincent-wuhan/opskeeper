// recon.go — the three wave-1 ledger self-checks (see doc.go for the
// scope ruling that makes these, and not a span diff, "对账" in wave 1).
package usagerecon

import (
	"sort"
	"time"
)

// Kind enumerates the finding classes. Each maps to one check; the
// string is what a gate or an alert keys on.
type Kind string

const (
	// KindAttemptGap: a route_id's attempt numbers are not exactly 1..n
	// (a hole, a duplicate, or not starting at 1).
	KindAttemptGap Kind = "attempt_gap"
	// KindTokenMismatch: a row's five-way split disagrees with its
	// provider-reported total beyond tolerance.
	KindTokenMismatch Kind = "token_mismatch"
	// KindCoverageDrift: the unattributed share jumped between two
	// consecutive windows.
	KindCoverageDrift Kind = "coverage_drift"
)

// Severity of a finding. A drift is a warning (it is a signal to look,
// not proof of loss); a dropped attempt or a corrupt row is an error.
type Severity string

const (
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Finding is one reconciliation result.
type Finding struct {
	Kind     Kind     `json:"kind"`
	Severity Severity `json:"severity"`
	// RouteID / RecordID locate the row(s) involved; empty when the
	// check is window-level (coverage drift, which uses WindowStart).
	RouteID  string `json:"route_id,omitempty"`
	RecordID string `json:"record_id,omitempty"`
	// WindowStart is the hour bin a coverage-drift finding belongs to.
	WindowStart time.Time `json:"window_start,omitempty"`
	// Detail is the operator-facing sentence.
	Detail string `json:"detail"`
	// Observed / Expected carry the numbers behind Detail when there
	// are any (attempt number, token totals, ratio); nil otherwise.
	Observed *float64 `json:"observed,omitempty"`
	Expected *float64 `json:"expected,omitempty"`
}

// Row is the reconciliation input — the ledger columns the checks read,
// flattened. Deliberately NOT the service's UsageRecord nor the store's
// model: recon sits in biz, which must not import service, and the
// LEDGER workstream owns the model. A store satisfies RowLister by
// copying these fields; the shape is small on purpose.
type Row struct {
	ID      string
	Ts      time.Time
	RouteID string
	Attempt int
	SpanID  string

	// Identity chain presence (D3) — only "was it set" matters here.
	// SessionID == "unattributed" is the store's sentinel for "nobody
	// told us" and reads as NOT set. UserID is the stored string.
	SessionID   string
	TaskID      string
	IncidentID  string
	UserID      string
	ConsumerKey string

	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens, ReasoningTokens int64
	// ReportedTotal is the provider's own total; 0 = provider silent.
	ReportedTotal int64
}

// unattributedSession is model.UsageSessionUnattributed by value (biz
// here does not import the model on purpose; see Row).
const unattributedSession = "unattributed"

// attributed mirrors the service's IsAttributed rule (any member of the
// identity chain, sentinel session = none). Kept as a copy rather than
// a shared import: biz must not depend on service, and the two must
// agree — the gate test pins it.
func (r Row) attributed() bool {
	hasSession := r.SessionID != "" && r.SessionID != unattributedSession
	return hasSession || r.TaskID != "" || r.IncidentID != "" ||
		r.UserID != "" || r.ConsumerKey != ""
}

// RowLister is the narrow read port a scheduled job would implement
// (the LEDGER store). Pure functions below take slices; the listener
// shape is here so wave 2's cron wiring has a seam to fill.
type RowLister interface {
	ListReconRows(from, to time.Time) ([]Row, error)
}

// Options tunes the checks. Zero value is usable: TokenTolerance and
// DriftThreshold are clamped to their defaults.
type Options struct {
	// TokenTolerance is the fraction of reported_total by which the
	// split sum may exceed the reported total before it counts as a
	// mismatch. Reported < split happens legitimately: some providers
	// bill reasoning tokens folded into the total without naming them,
	// so reported >= split is fine; reported < split means the split
	// double-counted. Default 0.05.
	TokenTolerance float64
	// DriftThreshold is the absolute change in unattributed share
	// between consecutive windows that raises KindCoverageDrift.
	// Default 0.20 (20 points).
	DriftThreshold float64
	// DriftMinRows is the minimum rows in a window for its share to
	// count; a window thinner than this is skipped (three rows moving
	// from 1/3 to 2/3 unattributed is not drift, it is noise).
	// Default 30.
	DriftMinRows int
}

func (o Options) withDefaults() Options {
	if o.TokenTolerance <= 0 {
		o.TokenTolerance = 0.05
	}
	if o.DriftThreshold <= 0 {
		o.DriftThreshold = 0.20
	}
	if o.DriftMinRows <= 0 {
		o.DriftMinRows = 30
	}
	return o
}

// Report is the full result over one run.
type Report struct {
	Findings []Finding `json:"findings"`
	// RowsChecked is the input size (after dropping nils).
	RowsChecked int `json:"rows_checked"`
}

// OK reports whether the run found nothing at error severity.
func (r Report) OK() bool {
	for _, f := range r.Findings {
		if f.Severity == SeverityError {
			return false
		}
	}
	return true
}

// Check runs all three checks over rows (any order). Pure.
func Check(rows []Row, opt Options) Report {
	opt = opt.withDefaults()
	rep := Report{Findings: []Finding{}, RowsChecked: len(rows)}
	rep.Findings = append(rep.Findings, AttemptChains(rows)...)
	rep.Findings = append(rep.Findings, TokenCoherence(rows, opt.TokenTolerance)...)
	rep.Findings = append(rep.Findings, CoverageDrift(rows, opt.DriftThreshold, opt.DriftMinRows)...)
	return rep
}

// ---------- 1. attempt-chain continuity ----------

// AttemptChains groups rows by route_id and verifies the attempts are
// exactly 1..n: no hole, no duplicate, starting at 1. This is the
// ledger-side half of "span 有账无": every attempt wrote a span, so a
// missing attempt number is a ledger row that was dropped. Rows with an
// empty route_id are skipped (not routed = nothing to chain).
func AttemptChains(rows []Row) []Finding {
	type chain struct {
		counts map[int]int
		min    int
		max    int
	}
	chains := map[string]*chain{}
	for _, r := range rows {
		if r.RouteID == "" || r.Attempt <= 0 {
			continue
		}
		c, ok := chains[r.RouteID]
		if !ok {
			c = &chain{counts: map[int]int{}, min: r.Attempt, max: r.Attempt}
			chains[r.RouteID] = c
		}
		c.counts[r.Attempt]++
		if r.Attempt < c.min {
			c.min = r.Attempt
		}
		if r.Attempt > c.max {
			c.max = r.Attempt
		}
	}
	routes := make([]string, 0, len(chains))
	for id := range chains {
		routes = append(routes, id)
	}
	sort.Strings(routes)
	var out []Finding
	for _, id := range routes {
		c := chains[id]
		if c.min != 1 {
			out = append(out, Finding{
				Kind: KindAttemptGap, Severity: SeverityError, RouteID: id,
				Detail:   "attempt chain does not start at 1",
				Observed: f64(float64(c.min)), Expected: f64(1),
			})
		}
		for a := c.min; a <= c.max; a++ {
			n, ok := c.counts[a]
			switch {
			case !ok:
				out = append(out, Finding{
					Kind: KindAttemptGap, Severity: SeverityError, RouteID: id,
					Detail:   "attempt number missing from chain",
					Observed: f64(float64(a)), Expected: f64(1),
				})
			case n > 1:
				out = append(out, Finding{
					Kind: KindAttemptGap, Severity: SeverityError, RouteID: id,
					Detail:   "attempt number written more than once",
					Observed: f64(float64(n)), Expected: f64(1),
				})
			}
		}
	}
	return out
}

// ---------- 2. token split vs reported_total ----------

// TokenCoherence flags rows whose five-way split sum EXCEEDS the
// provider-reported total by more than tolerance. The reverse (reported
// > split) is the documented reasoning-token fold and is not a finding.
// Rows with ReportedTotal == 0 are "provider silent" and skipped — there
// is nothing to disagree with.
func TokenCoherence(rows []Row, tolerance float64) []Finding {
	var out []Finding
	for _, r := range rows {
		if r.ReportedTotal <= 0 {
			continue
		}
		split := r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens + r.ReasoningTokens
		excess := float64(split-r.ReportedTotal) / float64(r.ReportedTotal)
		if excess > tolerance {
			out = append(out, Finding{
				Kind: KindTokenMismatch, Severity: SeverityError,
				RouteID: r.RouteID, RecordID: r.ID,
				Detail:   "token split sum exceeds provider-reported total beyond tolerance",
				Observed: f64(float64(split)), Expected: f64(float64(r.ReportedTotal)),
			})
		}
	}
	return out
}

// ---------- 3. identity-coverage drift ----------

// CoverageDrift bins rows into fixed windows of width and compares the
// unattributed share of each non-empty window with the previous one. A
// window thinner than minRows is skipped on both sides (it neither
// raises nor anchors a drift). Drift is reported as a warning.
func CoverageDrift(rows []Row, threshold float64, minRows int) []Finding {
	const width = time.Hour
	type bin struct {
		total, unattributed int
	}
	bins := map[time.Time]*bin{}
	for _, r := range rows {
		start := r.Ts.Truncate(width)
		b, ok := bins[start]
		if !ok {
			b = &bin{}
			bins[start] = b
		}
		b.total++
		if !r.attributed() {
			b.unattributed++
		}
	}
	starts := make([]time.Time, 0, len(bins))
	for s := range bins {
		starts = append(starts, s)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })

	var out []Finding
	var prev *bin
	for _, s := range starts {
		b := bins[s]
		if b.total < minRows {
			continue
		}
		share := float64(b.unattributed) / float64(b.total)
		if prev != nil {
			prevShare := float64(prev.unattributed) / float64(prev.total)
			if share-prevShare > threshold {
				out = append(out, Finding{
					Kind: KindCoverageDrift, Severity: SeverityWarning,
					WindowStart: s,
					Detail:      "unattributed share jumped between consecutive windows",
					Observed:    f64(share), Expected: f64(prevShare),
				})
			}
		}
		prev = b
	}
	return out
}

func f64(v float64) *float64 { return &v }
