package usagepricing

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

type fakeSource struct {
	rows   []*model.PriceTable
	err    error
	calls  atomic.Int64
	loaded chan struct{}
}

func (s *fakeSource) ListEnabled(context.Context) ([]*model.PriceTable, error) {
	s.calls.Add(1)
	if s.loaded != nil {
		select {
		case s.loaded <- struct{}{}:
		default:
		}
	}
	return s.rows, s.err
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func row(provider, modelID, window string, from time.Time, to *time.Time, mult *float64) *model.PriceTable {
	return &model.PriceTable{
		ProviderID: provider, Model: modelID, WindowKey: window,
		InputPrice: f(2), OutputPrice: f(8), Currency: "USD",
		EffectiveFrom: from, EffectiveTo: to, Enabled: true, DiscountMultiplier: mult,
	}
}

var (
	t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	t2 = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
)

func TestResolve_EffectiveIntervalBoundaries(t *testing.T) {
	src := &fakeSource{rows: []*model.PriceTable{
		row("p", "m", "standard", t1, &t2, nil), // [Feb, Mar)
	}}
	c := NewCachedResolver(src, time.Hour, quiet())
	resolve := func(at time.Time) *model.PriceTable {
		p, err := c.Resolve("p", "m", at)
		if err != nil {
			t.Fatalf("Resolve(%v): %v", at, err)
		}
		return p
	}
	if p := resolve(t0); p != nil {
		t.Errorf("before effective_from: got row, want nil (not in effect yet)")
	}
	if p := resolve(t1); p == nil {
		t.Error("at == effective_from: want the row (half-open, start inclusive)")
	}
	if p := resolve(t2.Add(-time.Nanosecond)); p == nil {
		t.Error("just before effective_to: want the row")
	}
	if p := resolve(t2); p != nil {
		t.Error("at == effective_to: want nil, the interval is half-open")
	}
}

func TestResolve_RevisionPicksTheRowInEffect(t *testing.T) {
	src := &fakeSource{rows: []*model.PriceTable{
		row("p", "m", "standard", t0, &t1, nil), // old price
		row("p", "m", "standard", t1, nil, nil), // revision, open-ended
	}}
	c := NewCachedResolver(src, time.Hour, quiet())
	old, _ := c.Resolve("p", "m", t0.Add(time.Minute))
	recent, _ := c.Resolve("p", "m", t1)
	if old == nil || recent == nil || old.EffectiveFrom.Equal(recent.EffectiveFrom) {
		t.Fatalf("expected two different revisions, got %v / %v", old, recent)
	}
}

func TestResolve_OpenEndMeansStillInEffect(t *testing.T) {
	src := &fakeSource{rows: []*model.PriceTable{row("p", "m", "standard", t0, nil, nil)}}
	c := NewCachedResolver(src, time.Hour, quiet())
	p, err := c.Resolve("p", "m", time.Now().Add(10*365*24*time.Hour))
	if err != nil || p == nil {
		t.Fatalf("open-ended row must resolve far in the future: %v %v", p, err)
	}
}

func TestResolve_NoPriceIsNilNil(t *testing.T) {
	src := &fakeSource{rows: []*model.PriceTable{
		row("p", "m", "standard", t1, nil, nil), // not yet in effect at t0
	}}
	c := NewCachedResolver(src, time.Hour, quiet())
	for _, k := range [][2]string{{"p", "m"}, {"p", "other"}, {"other", "m"}} {
		p, err := c.Resolve(k[0], k[1], t0)
		if err != nil || p != nil {
			t.Errorf("Resolve(%q,%q) = %v, %v; want nil, nil", k[0], k[1], p, err)
		}
	}
}

// Phase-1 rate window: the discounted row wins inside its window; the
// standard row prices the attempt outside it. Both share one effective
// interval, which is why window_key is part of the match key.
func TestResolve_DiscountWindowSelectsRow(t *testing.T) {
	off := row("p", "m", "off-peak", t0, nil, f(0.5))
	off.WindowDays, off.WindowStartHour, off.WindowEndHour = 1, 0, 6 // Sun 00-06 UTC
	src := &fakeSource{rows: []*model.PriceTable{row("p", "m", "standard", t0, nil, nil), off}}
	c := NewCachedResolver(src, time.Hour, quiet())
	sunday := time.Date(2026, 1, 4, 3, 0, 0, 0, time.UTC)
	in, _ := c.Resolve("p", "m", sunday)
	out, _ := c.Resolve("p", "m", t0)
	if in == nil || in.WindowKey != "off-peak" {
		t.Errorf("inside window: got %+v, want the off-peak row", in)
	}
	if out == nil || out.WindowKey != "standard" {
		t.Errorf("outside window: got %+v, want the standard row", out)
	}
	// And the amount follows the selected row.
	near(t, ComputeCost(in, TokenCounts{Input: 1_000_000}, sunday), 1.0)
	near(t, ComputeCost(out, TokenCounts{Input: 1_000_000}, t0), 2.0)
}

func TestCachedResolver_NoDBQueryPerRowWithinTTL(t *testing.T) {
	src := &fakeSource{rows: []*model.PriceTable{row("p", "m", "standard", t0, nil, nil)}}
	c := NewCachedResolver(src, time.Hour, quiet())
	for i := 0; i < 500; i++ {
		if _, err := c.Resolve("p", "m", t0); err != nil {
			t.Fatal(err)
		}
	}
	if n := src.calls.Load(); n != 1 {
		t.Fatalf("ListEnabled called %d times for 500 resolves, want exactly 1", n)
	}
}

// An explicit short TTL does refresh: price changes take effect after it.
func TestCachedResolver_RefreshesAfterTTL(t *testing.T) {
	src := &fakeSource{rows: []*model.PriceTable{row("p", "m", "standard", t0, nil, nil)}}
	c := NewCachedResolver(src, 20*time.Millisecond, quiet())
	if p, _ := c.Resolve("p", "m", t0); p == nil {
		t.Fatal("first resolve should hit")
	}
	src.rows = nil // table emptied
	time.Sleep(40 * time.Millisecond)
	if p, err := c.Resolve("p", "m", t0); err != nil || p != nil {
		t.Fatalf("after TTL the emptied table must yield nil, got %v %v", p, err)
	}
	if n := src.calls.Load(); n != 2 {
		t.Fatalf("ListEnabled calls = %d, want 2", n)
	}
}

func TestCachedResolver_KeepsSnapshotOnRefreshFailure(t *testing.T) {
	src := &fakeSource{rows: []*model.PriceTable{row("p", "m", "standard", t0, nil, nil)}}
	c := NewCachedResolver(src, 20*time.Millisecond, quiet())
	c.Resolve("p", "m", t0)
	src.err = errors.New("db down")
	time.Sleep(40 * time.Millisecond)
	if p, err := c.Resolve("p", "m", t0); err != nil || p == nil {
		t.Fatalf("a failed refresh must keep the previous snapshot, got %v %v", p, err)
	}
	// ...and must not re-query on every row afterwards.
	before := src.calls.Load()
	for i := 0; i < 50; i++ {
		c.Resolve("p", "m", t0)
	}
	if src.calls.Load() != before {
		t.Fatal("failed refresh should be retried only after the TTL, not per row")
	}
}

func TestCachedResolver_FirstLoadFailureYieldsNoPrice(t *testing.T) {
	src := &fakeSource{err: errors.New("db down")}
	c := NewCachedResolver(src, time.Hour, quiet())
	p, err := c.Resolve("p", "m", t0)
	if err != nil || p != nil {
		t.Fatalf("first-load failure: got %v, %v; want nil, nil (unpriced, not an error)", p, err)
	}
}
