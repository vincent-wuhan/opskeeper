package usagewriter

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// fakePricer stands in for the cached resolver. It records the `at` it was
// asked about so the test can pin "the row's own TS is the lookup time".
type fakePricer struct {
	price *model.PriceTable
	err   error
	ats   []time.Time
	mu    chan struct{} // serialises ats; the writer is single-flusher but stay honest
	calls atomic.Int64
}

func newFakePricer(p *model.PriceTable, err error) *fakePricer {
	return &fakePricer{price: p, err: err, mu: make(chan struct{}, 1)}
}

func (f *fakePricer) Resolve(_, _ string, at time.Time) (*model.PriceTable, error) {
	f.calls.Add(1)
	f.mu <- struct{}{}
	f.ats = append(f.ats, at)
	<-f.mu
	return f.price, f.err
}

func pricedRow(ts time.Time, in, out int64) *model.UsageRecord {
	r := rec("s1", in)
	r.TS = ts
	r.OutputTokens = out
	r.Currency = model.UsageCurrencyDefault
	return r
}

func usdPrice() *model.PriceTable {
	ip, op := 2.0, 8.0
	return &model.PriceTable{ProviderID: "openai", Model: "gpt-test", Currency: "USD", Enabled: true,
		InputPrice: &ip, OutputPrice: &op}
}

// A priced row carries cost_computed_usd = tokens/1e6 * unit price.
func TestWriterPricer_FillsComputedCost(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond, Pricer: newFakePricer(usdPrice(), nil)}, nil)
	ts := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	w.Capture(context.Background(), pricedRow(ts, 1_500_000, 250_000))
	w.Close()

	rows := repo.rows()
	if len(rows) != 1 {
		t.Fatalf("rows written = %d, want 1", len(rows))
	}
	c := rows[0].CostComputedUSD
	if c == nil {
		t.Fatal("cost_computed_usd is nil, want a value")
	}
	if want := 1.5*2 + 0.25*8; math.Abs(*c-want) > 1e-9 {
		t.Fatalf("cost_computed_usd = %v, want %v", *c, want)
	}
}

// "按当时价目快照算定": the lookup uses the row's TS, not flush-time now.
func TestWriterPricer_UsesRowTimestamp(t *testing.T) {
	repo := &fakeRepo{}
	fp := newFakePricer(usdPrice(), nil)
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 100, FlushInterval: time.Hour, Pricer: fp}, nil)
	ts := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC) // long before now
	w.Capture(context.Background(), pricedRow(ts, 10, 10))
	w.Close() // drain-on-close flushes the partial batch
	if len(fp.ats) != 1 {
		t.Fatalf("Resolve calls = %d, want 1", len(fp.ats))
	}
	if !fp.ats[0].Equal(ts) {
		t.Fatalf("Resolve asked about %v, want the row's TS %v", fp.ats[0], ts)
	}
}

// No Pricer: the column stays NULL and behaviour is that of the old writer.
func TestWriterPricer_NilPricerLeavesColumnNull(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, on(), nil)
	w.Capture(context.Background(), pricedRow(time.Now(), 1_000_000, 1_000_000))
	w.Close()
	rows := repo.rows()
	if len(rows) != 1 || rows[0].CostComputedUSD != nil {
		t.Fatalf("rows = %d, computed = %v; want 1 row with NULL cost", len(rows), rows[0].CostComputedUSD)
	}
	if w.Dropped() != 0 || w.Written() != 1 {
		t.Fatalf("written = %d dropped = %d, want 1 / 0", w.Written(), w.Dropped())
	}
}

// nil-safe: a nil *Writer with the interface satisfied must not panic.
func TestWriterPricer_NilWriterSafe(t *testing.T) {
	var w *Writer
	w.Capture(context.Background(), pricedRow(time.Now(), 1, 1)) // must not panic
	w.Close()
}

// The core guarantee: a pricing error leaves computed NULL but the row is
// still written. "定价失败不能丢账".
func TestWriterPricer_ErrorDoesNotLoseRow(t *testing.T) {
	repo := &fakeRepo{}
	fp := newFakePricer(nil, errors.New("price db exploded"))
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond, Pricer: fp}, nil)
	for i := 0; i < 3; i++ {
		w.Capture(context.Background(), pricedRow(time.Now(), 100, 100))
	}
	w.Close()

	rows := repo.rows()
	if len(rows) != 3 {
		t.Fatalf("rows written = %d, want 3 — pricing failure lost ledger rows", len(rows))
	}
	for i, r := range rows {
		if r.CostComputedUSD != nil {
			t.Errorf("row %d: computed = %v, want NULL after a pricing error", i, *r.CostComputedUSD)
		}
	}
	if w.Dropped() != 0 {
		t.Errorf("Dropped() = %d, want 0: a pricing error is not a dropped row", w.Dropped())
	}
	if w.Written() != 3 {
		t.Errorf("Written() = %d, want 3", w.Written())
	}
}

// No price for the model is the normal unpriced state: NULL, not 0.
func TestWriterPricer_NoPriceLeavesNullNotZero(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond, Pricer: newFakePricer(nil, nil)}, nil)
	w.Capture(context.Background(), pricedRow(time.Now(), 1_000_000, 1_000_000))
	w.Close()
	rows := repo.rows()
	if len(rows) != 1 || rows[0].CostComputedUSD != nil {
		t.Fatalf("unpriced model: rows = %d computed = %v, want NULL (not 0)", len(rows), rows[0].CostComputedUSD)
	}
}

// A reported cost is never overwritten by a computed one: both columns
// coexist (D4 dual value).
func TestWriterPricer_DoesNotTouchReportedCost(t *testing.T) {
	repo := &fakeRepo{}
	reported := 0.4242
	r := pricedRow(time.Now(), 1_000_000, 0)
	r.CostReportedUSD = &reported
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond, Pricer: newFakePricer(usdPrice(), nil)}, nil)
	w.Capture(context.Background(), r)
	w.Close()
	got := repo.rows()[0]
	if got.CostReportedUSD == nil || *got.CostReportedUSD != reported {
		t.Fatalf("reported cost = %v, want %v untouched", got.CostReportedUSD, reported)
	}
	if got.CostComputedUSD == nil {
		t.Fatal("computed cost should be filled alongside the reported one")
	}
}

func TestWriterPricer_FallsBackToRequestedModel(t *testing.T) {
	repo := &fakeRepo{}
	fp := newFakePricer(usdPrice(), nil)
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond, Pricer: fp}, nil)
	r := pricedRow(time.Now(), 1_000_000, 0)
	r.ModelRequested = "gpt-test"
	r.ModelServed = "" // provider reported nothing; fall back to what was asked
	w.Capture(context.Background(), r)
	w.Close()
	if fp.calls.Load() != 1 {
		t.Fatalf("Resolve calls = %d, want 1 via the ModelRequested fallback", fp.calls.Load())
	}
	if c := repo.rows()[0].CostComputedUSD; c == nil {
		t.Fatal("row priced through ModelRequested should carry a computed cost")
	}
}

// A non-USD price cannot be written into cost_computed_usd: NULL rather
// than a silent unit error.
func TestWriterPricer_SkipsNonUSDPrice(t *testing.T) {
	repo := &fakeRepo{}
	ip := 2.0
	cny := &model.PriceTable{ProviderID: "openai", Model: "gpt-test", Currency: "CNY", Enabled: true, InputPrice: &ip}
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond, Pricer: newFakePricer(cny, nil)}, nil)
	w.Capture(context.Background(), pricedRow(time.Now(), 1_000_000, 0))
	w.Close()
	rows := repo.rows()
	if len(rows) != 1 || rows[0].CostComputedUSD != nil {
		t.Fatalf("CNY price: rows = %d computed = %v, want 1 row with NULL", len(rows), rows[0].CostComputedUSD)
	}
}

// A row with no provider id is not priced and does not reach the pricer.
func TestWriterPricer_SkipsRowWithoutProvider(t *testing.T) {
	repo := &fakeRepo{}
	fp := newFakePricer(usdPrice(), nil)
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond, Pricer: fp}, nil)
	r := pricedRow(time.Now(), 1_000_000, 0)
	r.ProviderID = ""
	w.Capture(context.Background(), r)
	w.Close()
	if fp.calls.Load() != 0 {
		t.Fatalf("Resolve calls = %d, want 0 for a row with no provider", fp.calls.Load())
	}
	if len(repo.rows()) != 1 {
		t.Fatal("row should still be written")
	}
}
