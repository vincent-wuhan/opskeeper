// Package usagepricing is the write-side price snapshot calculator for the
// ai_usage_records ledger (ai-observability D4, task 4.2).
//
// D4: "成本在写入时按当时价目快照算定，价目修订不重写历史". Two halves:
//
//   - ComputeCost is a pure function: a resolved price, a token count and
//     an instant go in, a USD amount (or nil) comes out. No I/O.
//   - Resolver is the port that answers "which price was in effect for
//     (provider, model) at instant T". The ledger writer calls it on its
//     flush goroutine, so an implementation must NOT query the database
//     per row — see CachedResolver.
//
// The package sits in biz/aiops beside usagewriter (its only in-tree
// caller) and imports only the model package, so the layer rules
// (biz <- data, service -> biz) stay intact. It does not import
// usagewriter: the writer declares the Pricer interface itself and this
// package satisfies it structurally, the same direction data satisfies
// biz.
package usagepricing

import (
	"math"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// tokensPerUnit is the denominator of the unit-price convention: every
// *_price column on ai_price_tables is the price of this many tokens.
const tokensPerUnit = 1_000_000

// TokenCounts is the token split of one attempt. A nil segment means the
// provider did not report it. It is NOT billed: an unreported segment is
// not a free one, and guessing its size would invent money. (A segment
// the provider reported as zero arrives as a pointer to 0 and is billed
// as zero, which is the same number by an honest route.)
type TokenCounts struct {
	Input      int64
	Output     int64
	CacheRead  *int64
	CacheWrite *int64
}

// TokenCountsOf projects a ledger row onto the billable segments. Reasoning
// is deliberately absent: no phase-1 price row carries a reasoning unit
// price, and PiG's UsageCost has no reasoning line either.
func TokenCountsOf(r *model.UsageRecord) TokenCounts {
	if r == nil {
		return TokenCounts{}
	}
	return TokenCounts{
		Input:      r.InputTokens,
		Output:     r.OutputTokens,
		CacheRead:  r.CacheReadTokens,
		CacheWrite: r.CacheWriteTokens,
	}
}

// Resolver answers "which price was in effect at this instant".
//
// Contract: (nil, nil) means "no price" — unknown provider/model, nothing
// in effect at `at`, or only disabled rows. That is a normal answer, not
// an error, and the writer leaves cost_computed_usd NULL for it.
//
// An implementation called from the ledger flush path must be fast and
// must not fail the write: the writer treats any returned error as "leave
// the column NULL, log a warning, insert the row anyway".
type Resolver interface {
	Resolve(providerID, model string, at time.Time) (*model.PriceTable, error)
}

// InWindow reports whether the price row's discount window contains t.
// A row with no multiplier, no days, or an unusable timezone is never in
// a window — a misconfigured window falls back to full price rather than
// silently discounting.
//
// The window is evaluated in the row's own timezone (window_tz), because
// a provider quotes its off-peak hours on ITS clock. Hours are
// [start, end) with end exclusive; a window whose start is past its end
// wraps midnight (22..06), and the early-morning head then belongs to the
// PREVIOUS weekday — Friday 22:00..06:00 is Friday-evening plus
// Saturday-00:00-to-06:00, and Saturday 23:00 is outside it.
func InWindow(p *model.PriceTable, t time.Time) bool {
	if p == nil || p.DiscountMultiplier == nil || p.WindowDays == 0 {
		return false
	}
	if p.WindowStartHour < 0 || p.WindowStartHour > 23 || p.WindowEndHour < 1 || p.WindowEndHour > 24 {
		return false
	}
	loc := time.UTC
	if p.WindowTZ != "" {
		l, err := time.LoadLocation(p.WindowTZ)
		if err != nil {
			return false
		}
		loc = l
	}
	local := t.In(loc)
	hour := local.Hour()
	start, end := p.WindowStartHour, p.WindowEndHour
	if start < end {
		// Same-day window: the owning day is local's own.
		if hour < start || hour >= end {
			return false
		}
		return p.WindowDays&(1<<uint(local.Weekday())) != 0
	}
	if start == end {
		return false // empty window; Validate refuses it, do not discount
	}
	// Wrapping window. Decide membership on a clock shifted BACK by
	// `start` hours, which moves the window's start to 00:00 and makes it
	// contiguous. A time before `start` lands on the previous day of that
	// shifted clock — exactly the day that owns the window's early-morning
	// head — so one weekday test on the shifted time covers both ends.
	shifted := local.Add(-time.Duration(start) * time.Hour)
	span := end - start + 24 // window length in hours, <= 24
	if shifted.Hour() >= span {
		return false
	}
	return p.WindowDays&(1<<uint(shifted.Weekday())) != 0
}

// ComputeCost prices one attempt. It is a pure function of its arguments.
//
// cost = Σ tokens_segment / 1e6 × unit_price_segment, each term × the
// row's multiplier when `at` falls inside the row's off-peak window.
//
// Return values, and why each is distinct:
//
//	nil — "not priced". p is nil, p prices nothing (all four unit prices
//	       NULL), or no reported token segment has a unit price. The
//	       ledger column is nullable precisely so this is not a 0.
//	0.0 — "priced, and it came to zero": a segment with a unit price was
//	       reported as 0 tokens, or the unit prices are literally 0.
//
// The result is rounded to 10 decimal places (a sub-femtodollar of a 1M
// token bill; float64 carries ~15 significant digits, so the rounding
// removes only binary representation noise like 2.0000000000000004e-06).
// Rounding happens once, on the sum, not per term. Storage is DOUBLE.
func ComputeCost(p *model.PriceTable, tokens TokenCounts, at time.Time) *float64 {
	if p == nil {
		return nil
	}
	mult := 1.0
	if InWindow(p, at) {
		mult = *p.DiscountMultiplier
	}
	var sum float64
	priced := false
	add := func(price *float64, count *int64) {
		if price == nil || count == nil {
			return
		}
		priced = true
		sum += float64(*count) / tokensPerUnit * *price
	}
	add(p.InputPrice, &tokens.Input)
	add(p.OutputPrice, &tokens.Output)
	add(p.CacheReadPrice, tokens.CacheRead)
	add(p.CacheWritePrice, tokens.CacheWrite)
	if !priced {
		return nil
	}
	out := round10(sum * mult)
	return &out
}

// round10 rounds v to 10 decimal places, half away from zero.
func round10(v float64) float64 {
	const scale = 1e10
	return math.Round(v*scale) / scale
}
