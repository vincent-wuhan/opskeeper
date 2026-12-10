package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagepricing"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagepricingadmin"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

func newPriceDB(t *testing.T) (*PriceTableRepo, context.Context) {
	t.Helper()
	db, _ := newUsageDB(t) // runs Migrate, which now includes ai_price_tables
	return NewPriceTableRepo(db), context.Background()
}

func pfp(v float64) *float64     { return &v }
func ptp(v time.Time) *time.Time { return &v }

func samplePrice(provider, modelID string, from time.Time) *model.PriceTable {
	return &model.PriceTable{
		ProviderID: provider, Model: modelID, WindowKey: model.PriceWindowStandard,
		InputPrice: pfp(2), OutputPrice: pfp(8), CacheReadPrice: pfp(0.2),
		Currency: "USD", EffectiveFrom: from, Enabled: true, CreatedBy: 7,
	}
}

// Migrate is idempotent with the price table registered: a second run
// converges and keeps rows.
func TestPriceMigrateIdempotent(t *testing.T) {
	repo, ctx := newPriceDB(t)
	if err := repo.Create(ctx, samplePrice("openai", "gpt-x", time.Now())); err != nil {
		t.Fatalf("seed: %v", err)
	}
	db := repo.db
	for i := 0; i < 2; i++ {
		if err := Migrate(db); err != nil {
			t.Fatalf("Migrate run %d: %v", i+2, err)
		}
	}
	rows, err := repo.ListByFilter(ctx, "openai", "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("after re-migrate rows = %d err = %v, want 1", len(rows), err)
	}
	// The unique index the overlap rationale relies on exists.
	idxs, err := db.Migrator().GetIndexes(&model.PriceTable{})
	if err != nil {
		t.Fatalf("GetIndexes: %v", err)
	}
	found := false
	for _, ix := range idxs {
		unique, ok := ix.Unique()
		if ok && unique && ix.Name() == "idx_ai_price_key" {
			found = true
		}
	}
	if !found {
		t.Errorf("unique index idx_ai_price_key missing; got %v", idxs)
	}
}

func TestPriceRepo_CRUDAndNullableRoundTrip(t *testing.T) {
	repo, ctx := newPriceDB(t)
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := samplePrice("openai", "gpt-x", from)
	p.CacheWritePrice = nil // stays NULL
	if err := repo.Create(ctx, p); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if p.ID == 0 {
		t.Fatal("Create did not set the id")
	}
	got, err := repo.Get(ctx, p.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.InputPrice == nil || *got.InputPrice != 2 || got.OutputPrice == nil || *got.OutputPrice != 8 {
		t.Fatalf("prices did not round-trip: %v %v", got.InputPrice, got.OutputPrice)
	}
	if got.CacheWritePrice != nil {
		t.Fatalf("cache_write_price = %v, want NULL", *got.CacheWritePrice)
	}
	if got.CacheReadPrice == nil || *got.CacheReadPrice != 0.2 {
		t.Fatalf("cache_read_price = %v, want 0.2", got.CacheReadPrice)
	}
	if !got.EffectiveFrom.Equal(from) || got.EffectiveTo != nil {
		t.Fatalf("effective interval did not round-trip: %v %v", got.EffectiveFrom, got.EffectiveTo)
	}
	if got.CreatedBy != 7 || got.CreatedAt.IsZero() {
		t.Fatalf("audit columns: created_by=%d created_at=%v", got.CreatedBy, got.CreatedAt)
	}
	if _, err := repo.Get(ctx, 9999); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("Get missing = %v, want ErrNotFound", err)
	}

	// Full replace, including clearing a price back to NULL.
	patch := samplePrice("openai", "gpt-x", from)
	patch.OutputPrice = nil
	patch.Enabled = false
	if err := repo.Update(ctx, p.ID, patch); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, _ = repo.Get(ctx, p.ID)
	if got.OutputPrice != nil {
		t.Fatalf("after clearing: output_price = %v, want NULL", *got.OutputPrice)
	}
	if got.Enabled {
		t.Fatal("enabled should be false after update")
	}
	if got.ID != p.ID {
		t.Fatal("update must not change the id")
	}
	if err := repo.Update(ctx, 9999, patch); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("Update missing = %v, want ErrNotFound", err)
	}
	if err := repo.Update(ctx, p.ID, nil); !errors.Is(err, errs.ErrInvalid) {
		t.Fatalf("Update nil = %v, want ErrInvalid", err)
	}
	if err := repo.Create(ctx, nil); !errors.Is(err, errs.ErrInvalid) {
		t.Fatalf("Create nil = %v, want ErrInvalid", err)
	}
	if err := repo.Delete(ctx, p.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := repo.Delete(ctx, p.ID); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("Delete twice = %v, want ErrNotFound", err)
	}
}

// An exact duplicate start is a conflict from the unique index alone.
func TestPriceRepo_DuplicateStartIsConflict(t *testing.T) {
	repo, ctx := newPriceDB(t)
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := repo.Create(ctx, samplePrice("openai", "gpt-x", from)); err != nil {
		t.Fatal(err)
	}
	err := repo.Create(ctx, samplePrice("openai", "gpt-x", from))
	if !errors.Is(err, errs.ErrConflict) {
		t.Fatalf("duplicate start = %v, want ErrConflict", err)
	}
	// Same start, different window key: a distinct row.
	off := samplePrice("openai", "gpt-x", from)
	off.WindowKey = "off-peak"
	if err := repo.Create(ctx, off); err != nil {
		t.Fatalf("same start under another window key: %v, want accepted", err)
	}
}

func TestPriceRepo_ListFiltersAndEnabled(t *testing.T) {
	repo, ctx := newPriceDB(t)
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	repo.Create(ctx, samplePrice("openai", "gpt-x", from))
	b := samplePrice("openai", "gpt-y", from)
	repo.Create(ctx, b)
	repo.Create(ctx, samplePrice("anthropic", "claude", from))

	all, _ := repo.ListByFilter(ctx, "", "")
	if len(all) != 3 {
		t.Fatalf("all = %d, want 3", len(all))
	}
	byP, _ := repo.ListByFilter(ctx, "openai", "")
	if len(byP) != 2 {
		t.Fatalf("provider filter = %d, want 2", len(byP))
	}
	byM, _ := repo.ListByFilter(ctx, "", "gpt-y")
	if len(byM) != 1 || byM[0].Model != "gpt-y" {
		t.Fatalf("model filter = %d, want just gpt-y", len(byM))
	}
	// ordered for a stable listing
	if all[0].ProviderID != "anthropic" {
		t.Errorf("list not ordered by provider: first = %q", all[0].ProviderID)
	}

	// ListEnabled excludes disabled rows — what the resolver reads.
	dis := samplePrice("openai", "gpt-y", from)
	dis.Enabled = false
	if err := repo.Update(ctx, b.ID, dis); err != nil {
		t.Fatal(err)
	}
	en, _ := repo.ListEnabled(ctx)
	if len(en) != 2 {
		t.Fatalf("enabled = %d, want 2", len(en))
	}
	// ListForKey ignores enabled: the overlap check must see disabled rows
	// too, or re-enabling one could create an overlap.
	k, _ := repo.ListForKey(ctx, "openai", "gpt-y", model.PriceWindowStandard)
	if len(k) != 1 {
		t.Fatalf("ListForKey = %d, want 1 including disabled", len(k))
	}
}

// The two wire constructors return things that satisfy their ports.
func TestPriceWireConstructors(t *testing.T) {
	db, _ := newUsageDB(t)
	svc := NewPriceTableService(db)
	var _ PriceTableService = svc
	var _ usagepricingadmin.Repo = NewPriceTableRepo(db)
	var _ usagepricing.Resolver = NewUsagePricer(db, time.Minute, nil)
}

// PriceTableService is the server's contract, restated here so the
// constructor's return type is pinned to it at compile time.
type PriceTableService interface {
	Create(ctx context.Context, p *model.PriceTable) (*model.PriceTable, error)
	Update(ctx context.Context, id uint64, patch *model.PriceTable) error
	Delete(ctx context.Context, id uint64) error
	List(ctx context.Context, providerID, model string) ([]*model.PriceTable, error)
}

// End to end through the real store: create a price, then resolve it with
// the cached resolver and compute what the ledger would store.
func TestPrice_ResolveThroughRealStore(t *testing.T) {
	db, _ := newUsageDB(t)
	repo := NewPriceTableRepo(db)
	ctx := context.Background()
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := samplePrice("openai", "gpt-x", from)
	if err := repo.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	res := NewUsagePricer(db, time.Hour, nil)
	at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	got, err := res.Resolve("openai", "gpt-x", at)
	if err != nil || got == nil {
		t.Fatalf("Resolve: %v %v", got, err)
	}
	c := usagepricing.ComputeCost(got, usagepricing.TokenCounts{Input: 1_000_000, Output: 1_000_000}, at)
	if c == nil || *c != 10 {
		t.Fatalf("computed = %v, want 10", c)
	}
	if other, _ := res.Resolve("openai", "nope", at); other != nil {
		t.Fatal("unknown model should resolve to nil")
	}
}
