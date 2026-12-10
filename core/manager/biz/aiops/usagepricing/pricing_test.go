package usagepricing

import (
	"math"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

func f(v float64) *float64 { return &v }
func i(v int64) *int64     { return &v }

var jan1 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func stdPrice() *model.PriceTable {
	return &model.PriceTable{
		ProviderID: "p", Model: "m", WindowKey: model.PriceWindowStandard,
		InputPrice: f(2), OutputPrice: f(8), Currency: "USD",
		EffectiveFrom: jan1.Add(-time.Hour), Enabled: true,
	}
}

// discountPrice: 50% off, Sundays 00-06 UTC, effective since before jan1.
// jan1 2026 is a Thursday.
func discountPrice() *model.PriceTable {
	p := stdPrice()
	p.WindowKey = "off-peak"
	p.DiscountMultiplier = f(0.5)
	p.WindowDays = 1 // bit0 = Sunday
	p.WindowStartHour = 0
	p.WindowEndHour = 6
	return p
}

func near(t *testing.T, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("got nil, want %v", want)
	}
	if diff := math.Abs(*got - want); diff > 1e-12 {
		t.Fatalf("got %.15g, want %.15g (diff %g)", *got, want, diff)
	}
}

func TestComputeCost_AllSegmentsPriced(t *testing.T) {
	// 1.5M input @2 + 0.25M output @8 + 1M cache_read @0.2 + 0.5M cache_write @10
	p := stdPrice()
	p.CacheReadPrice, p.CacheWritePrice = f(0.2), f(10)
	got := ComputeCost(p, TokenCounts{Input: 1_500_000, Output: 250_000, CacheRead: i(1_000_000), CacheWrite: i(500_000)}, jan1)
	near(t, got, 3.0+2.0+0.2+5.0)
}

func TestComputeCost_PartialNullPrices(t *testing.T) {
	// cache segments NULL-priced: contribute 0 even though tokens exist.
	p := stdPrice()
	got := ComputeCost(p, TokenCounts{Input: 1_000_000, Output: 1_000_000, CacheRead: i(999_999), CacheWrite: i(5)}, jan1)
	near(t, got, 10.0)
}

func TestComputeCost_AllNullPricesReturnsNil(t *testing.T) {
	p := stdPrice()
	p.InputPrice, p.OutputPrice = nil, nil
	if got := ComputeCost(p, TokenCounts{Input: 10, Output: 10}, jan1); got != nil {
		t.Fatalf("all-NULL price: got %v, want nil (not priced)", *got)
	}
	if got := ComputeCost(nil, TokenCounts{Input: 10}, jan1); got != nil {
		t.Fatalf("nil price: got %v, want nil", *got)
	}
}

// "Not priced" (nil) and "priced to zero" (0) must stay distinguishable.
//
// Input / Output are non-nullable on the ledger (a failed attempt reports
// 0, not "unknown"), so with a price on either of them an attempt is
// always "priced". The nil case therefore needs a row whose ONLY priced
// segments are the nullable cache ones and an attempt that reported
// neither.
func TestComputeCost_NilVersusZero(t *testing.T) {
	cacheOnly := stdPrice()
	cacheOnly.InputPrice, cacheOnly.OutputPrice = nil, nil
	cacheOnly.CacheReadPrice = f(0.2)
	// CacheRead nil = provider did not report it: nothing priced applies.
	if got := ComputeCost(cacheOnly, TokenCounts{Input: 10, Output: 10, CacheRead: nil}, jan1); got != nil {
		t.Fatalf("no reported segment has a price: got %v, want nil", *got)
	}
	// CacheRead reported as 0: priced, and it came to zero.
	zero := ComputeCost(cacheOnly, TokenCounts{CacheRead: i(0)}, jan1)
	if zero == nil || *zero != 0 {
		t.Fatalf("reported-zero priced segment: got %v, want exactly 0", zero)
	}
	// An attempt with zero output against an output price is a priced 0
	// (a failed call), not "unpriced".
	outOnly := stdPrice()
	outOnly.InputPrice = nil
	if got := ComputeCost(outOnly, TokenCounts{Output: 0}, jan1); got == nil || *got != 0 {
		t.Fatalf("zero-token priced attempt: got %v, want 0", got)
	}
	// A literal 0 unit price prices to 0, not nil.
	free := stdPrice()
	free.InputPrice, free.OutputPrice = f(0), nil
	if got := ComputeCost(free, TokenCounts{Input: 5}, jan1); got == nil || *got != 0 {
		t.Fatalf("0 unit price: got %v, want 0", got)
	}
}

func TestComputeCost_UnreportedSegmentsNotBilled(t *testing.T) {
	p := stdPrice()
	p.CacheReadPrice = f(0.2)
	// CacheRead nil = provider did not report; not billed, not guessed.
	got := ComputeCost(p, TokenCounts{Input: 1_000_000, CacheRead: nil}, jan1)
	near(t, got, 2.0)
}

func TestDiscount_InsideAndOutsideWindow(t *testing.T) {
	p := discountPrice()
	sunday := time.Date(2026, 1, 4, 3, 0, 0, 0, time.UTC) // Sunday 03:00
	thursday := jan1
	tokens := TokenCounts{Input: 1_000_000}

	near(t, ComputeCost(p, tokens, sunday), 1.0)   // 2 * 0.5
	near(t, ComputeCost(p, tokens, thursday), 2.0) // outside window, full price
	// Standard row is never "in window": multiplier ignored.
	if InWindow(stdPrice(), sunday) {
		t.Fatal("standard row reported in a discount window")
	}
}

func TestInWindow_Boundaries(t *testing.T) {
	p := discountPrice()
	sun := func(h, m int) time.Time { return time.Date(2026, 1, 4, h, m, 0, 0, time.UTC) }
	cases := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"start inclusive", sun(0, 0), true},
		{"just before end", sun(5, 59), true},
		{"end exclusive", sun(6, 0), false},
		{"mid day", sun(15, 0), false},
		{"right day, wrong hour prev evening", sun(23, 0), false},
	}
	for _, c := range cases {
		if got := InWindow(p, c.at); got != c.want {
			t.Errorf("%s: InWindow = %v, want %v", c.name, got, c.want)
		}
	}
	// Saturday 23:00 is not Sunday.
	if InWindow(p, time.Date(2026, 1, 3, 23, 0, 0, 0, time.UTC)) {
		t.Error("Saturday is not in a Sunday-only window")
	}
}

// A window of 22..06 wraps midnight: its head belongs to the PREVIOUS day.
func TestInWindow_WrapsMidnight(t *testing.T) {
	p := discountPrice()
	p.WindowDays = 1 << 5 // Friday only
	p.WindowStartHour, p.WindowEndHour = 22, 6
	fri := func(h int) time.Time { return time.Date(2026, 1, 2, h, 0, 0, 0, time.UTC) } // Friday
	sat := func(h int) time.Time { return time.Date(2026, 1, 3, h, 0, 0, 0, time.UTC) }
	cases := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"Fri 23:00 tail", fri(23), true},
		{"Sat 02:00 head (owned by Friday)", sat(2), true},
		{"Sat 06:00 end exclusive", sat(6), false},
		{"Fri 12:00", fri(12), false},
		{"Thu 23:00", time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC), false},
	}
	for _, c := range cases {
		if got := InWindow(p, c.at); got != c.want {
			t.Errorf("%s: InWindow = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestInWindow_Timezone(t *testing.T) {
	p := discountPrice()
	// Sunday 00-06 in Asia/Shanghai = Saturday 16:00..22:00 UTC.
	p.WindowTZ = "Asia/Shanghai"
	if !InWindow(p, time.Date(2026, 1, 3, 16, 0, 0, 0, time.UTC)) {
		t.Error("Sat 16:00 UTC is Sunday 00:00 in Shanghai: want in window")
	}
	if InWindow(p, time.Date(2026, 1, 3, 15, 59, 0, 0, time.UTC)) {
		t.Error("Sat 15:59 UTC is still Saturday in Shanghai")
	}
	// A garbage zone falls back to full price, never to a discount.
	p.WindowTZ = "Mars/Olympus"
	if InWindow(p, time.Date(2026, 1, 4, 3, 0, 0, 0, time.UTC)) {
		t.Error("unusable timezone must not discount")
	}
}

func TestComputeCost_PrecisionAndRounding(t *testing.T) {
	p := stdPrice()
	// 1 token @ 2/1M = 2e-6 exactly representable only approximately in binary.
	near(t, ComputeCost(p, TokenCounts{Input: 1}, jan1), 2e-6)
	// Rounding: 10 decimal places, half away from zero. 333 tokens @1/1M
	// with a 0.5 multiplier = 1.665e-4; force a value at the rounding edge.
	edge := stdPrice()
	one := 1.0
	edge.InputPrice = &one
	// 1_000_000_005 tokens would be 1005.000000 ; instead test the edge
	// directly through round10.
	if got := round10(0.12345678945); got != 0.1234567895 {
		t.Errorf("round10 half-up: got %.12f, want 0.1234567895", got)
	}
	if got := round10(-0.12345678945); got != -0.1234567895 {
		t.Errorf("round10 half away from zero (negative): got %.12f", got)
	}
	if got := round10(2.0000000000000004e-06); got != 2e-06 {
		t.Errorf("round10 strips representation noise: got %g", got)
	}
	// A realistic bill keeps well beyond cents of precision.
	near(t, ComputeCost(edge, TokenCounts{Input: 333}, jan1), 3.33e-4)
}
