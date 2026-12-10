package usagepricingadmin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

type fakeRepo struct {
	rows   []*model.PriceTable
	nextID uint64
}

func (f *fakeRepo) Create(_ context.Context, p *model.PriceTable) error {
	f.nextID++
	p.ID = f.nextID
	f.rows = append(f.rows, p)
	return nil
}

func (f *fakeRepo) Get(_ context.Context, id uint64) (*model.PriceTable, error) {
	for _, r := range f.rows {
		if r.ID == id {
			return r, nil
		}
	}
	return nil, errs.ErrNotFound
}

func (f *fakeRepo) ListByFilter(_ context.Context, providerID, modelID string) ([]*model.PriceTable, error) {
	var out []*model.PriceTable
	for _, r := range f.rows {
		if (providerID == "" || r.ProviderID == providerID) && (modelID == "" || r.Model == modelID) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeRepo) ListForKey(_ context.Context, providerID, modelID, windowKey string) ([]*model.PriceTable, error) {
	var out []*model.PriceTable
	for _, r := range f.rows {
		if r.ProviderID == providerID && r.Model == modelID && r.WindowKey == windowKey {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeRepo) Update(_ context.Context, id uint64, patch *model.PriceTable) error {
	for i, r := range f.rows {
		if r.ID == id {
			patch.ID = id
			f.rows[i] = patch
			return nil
		}
	}
	return errs.ErrNotFound
}

func (f *fakeRepo) Delete(_ context.Context, id uint64) error {
	for i, r := range f.rows {
		if r.ID == id {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return nil
		}
	}
	return errs.ErrNotFound
}

var (
	jan = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	feb = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	mar = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	apr = time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	may = time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
)

func fp(v float64) *float64 { return &v }

func price(from time.Time, to *time.Time) *model.PriceTable {
	return &model.PriceTable{ProviderID: "openai", Model: "gpt-x", InputPrice: fp(2), OutputPrice: fp(8), EffectiveFrom: from, EffectiveTo: to, Enabled: true}
}

func TestCreate_RejectsOverlappingIntervals(t *testing.T) {
	cases := []struct {
		name  string
		exist *model.PriceTable
		new   *model.PriceTable
	}{
		{"new inside existing", price(jan, &may), price(feb, &mar)},
		{"new spans existing", price(feb, &mar), price(jan, &may)},
		{"new straddles the end", price(jan, &mar), price(feb, &apr)},
		{"new straddles the start", price(feb, &apr), price(jan, &mar)},
		{"existing open-ended", price(jan, nil), price(feb, nil)},
		{"new open-ended over existing", price(jan, &mar), price(feb, nil)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := &fakeRepo{}
			u := NewUsecase(repo)
			if _, err := u.Create(context.Background(), c.exist); err != nil {
				t.Fatalf("seed: %v", err)
			}
			_, err := u.Create(context.Background(), c.new)
			if !errors.Is(err, errs.ErrConflict) {
				t.Fatalf("Create err = %v, want ErrConflict", err)
			}
			if len(repo.rows) != 1 {
				t.Fatalf("rows = %d, want 1 (the overlapping row must not be stored)", len(repo.rows))
			}
		})
	}
}

// Touching intervals are the normal shape of a revision and are allowed.
func TestCreate_AllowsAdjacentIntervals(t *testing.T) {
	repo := &fakeRepo{}
	u := NewUsecase(repo)
	if _, err := u.Create(context.Background(), price(jan, &mar)); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := u.Create(context.Background(), price(mar, nil)); err != nil {
		t.Fatalf("adjacent [Mar,∞) after [Jan,Mar): %v, want accepted", err)
	}
}

// The invariant is per (provider, model, window): the same interval under a
// different key is a separate row, not a conflict.
func TestCreate_OverlapIsPerMatchKey(t *testing.T) {
	repo := &fakeRepo{}
	u := NewUsecase(repo)
	base := price(jan, nil)
	if _, err := u.Create(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	otherModel := price(jan, nil)
	otherModel.Model = "gpt-y"
	if _, err := u.Create(context.Background(), otherModel); err != nil {
		t.Fatalf("different model, same interval: %v, want accepted", err)
	}
	otherProvider := price(jan, nil)
	otherProvider.ProviderID = "anthropic"
	if _, err := u.Create(context.Background(), otherProvider); err != nil {
		t.Fatalf("different provider, same interval: %v, want accepted", err)
	}
	otherWindow := price(jan, nil)
	otherWindow.WindowKey = "off-peak"
	if _, err := u.Create(context.Background(), otherWindow); err != nil {
		t.Fatalf("different window, same interval: %v, want accepted", err)
	}
}

// A row must not conflict with itself when it is updated in place.
func TestUpdate_ExcludesItselfAndChecksNeighbours(t *testing.T) {
	repo := &fakeRepo{}
	u := NewUsecase(repo)
	a, _ := u.Create(context.Background(), price(jan, &mar))
	if _, err := u.Create(context.Background(), price(mar, nil)); err != nil {
		t.Fatal(err)
	}

	// Keep A's own interval: fine, it is only touching itself.
	same := price(jan, &mar)
	if err := u.Update(context.Background(), a.ID, same); err != nil {
		t.Fatalf("updating a row to its own interval: %v, want accepted", err)
	}
	// Grow A into B's interval: refused.
	grown := price(jan, &apr)
	err := u.Update(context.Background(), a.ID, grown)
	if !errors.Is(err, errs.ErrConflict) {
		t.Fatalf("Update err = %v, want ErrConflict", err)
	}
	if !repo.rows[0].EffectiveTo.Equal(mar) {
		t.Fatal("a refused update must not modify the row")
	}
	if err := u.Update(context.Background(), 999, price(jan, nil)); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("Update of missing row = %v, want ErrNotFound", err)
	}
}

func TestValidate_RejectsBadRows(t *testing.T) {
	cases := []struct {
		name string
		mut  func(p *model.PriceTable)
	}{
		{"no provider", func(p *model.PriceTable) { p.ProviderID = " " }},
		{"no model", func(p *model.PriceTable) { p.Model = "" }},
		{"no effective_from", func(p *model.PriceTable) { p.EffectiveFrom = time.Time{} }},
		{"to before from", func(p *model.PriceTable) { p.EffectiveTo = &jan; p.EffectiveFrom = feb }},
		{"all prices NULL", func(p *model.PriceTable) { p.InputPrice, p.OutputPrice = nil, nil }},
		{"negative price", func(p *model.PriceTable) { p.OutputPrice = fp(-1) }},
		{"multiplier without days", func(p *model.PriceTable) { p.DiscountMultiplier = fp(0.5); p.WindowKey = "off-peak" }},
		{"days without multiplier", func(p *model.PriceTable) { p.WindowDays = 1; p.WindowKey = "off-peak" }},
		{"multiplier > 1", func(p *model.PriceTable) { offPeak(p); p.DiscountMultiplier = fp(1.5) }},
		{"multiplier 0", func(p *model.PriceTable) { offPeak(p); p.DiscountMultiplier = fp(0) }},
		{"days out of range", func(p *model.PriceTable) { offPeak(p); p.WindowDays = 0x80 }},
		{"empty window", func(p *model.PriceTable) { offPeak(p); p.WindowStartHour, p.WindowEndHour = 3, 3 }},
		{"end hour 0", func(p *model.PriceTable) { offPeak(p); p.WindowStartHour, p.WindowEndHour = 22, 0 }},
		{"start hour 24", func(p *model.PriceTable) { offPeak(p); p.WindowStartHour, p.WindowEndHour = 24, 6 }},
		{"bad timezone", func(p *model.PriceTable) { offPeak(p); p.WindowTZ = "Mars/Olympus" }},
		{"discount on the standard key", func(p *model.PriceTable) {
			p.DiscountMultiplier, p.WindowDays = fp(0.5), 1
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := price(jan, nil)
			c.mut(p)
			err := Validate(p)
			if !errors.Is(err, errs.ErrInvalid) {
				t.Fatalf("Validate err = %v, want ErrInvalid", err)
			}
		})
	}
}

func offPeak(p *model.PriceTable) {
	p.WindowKey = "off-peak"
	p.DiscountMultiplier = fp(0.5)
	p.WindowDays = 1
	p.WindowStartHour, p.WindowEndHour = 22, 6 // wraps midnight: valid
}

func TestValidate_AcceptsAndDefaults(t *testing.T) {
	p := &model.PriceTable{ProviderID: " p ", Model: " m ", InputPrice: fp(2), EffectiveFrom: jan}
	if err := Validate(p); err != nil {
		t.Fatalf("minimal row: %v", err)
	}
	if p.ProviderID != "p" || p.Model != "m" {
		t.Errorf("ids not trimmed: %q %q", p.ProviderID, p.Model)
	}
	if p.WindowKey != model.PriceWindowStandard || p.Currency != model.PriceCurrencyDefault || p.WindowTZ != model.PriceTZDefault {
		t.Errorf("defaults not applied: window=%q currency=%q tz=%q", p.WindowKey, p.Currency, p.WindowTZ)
	}
	// lower-case currency is normalised
	q := &model.PriceTable{ProviderID: "p", Model: "m", OutputPrice: fp(1), Currency: "usd", EffectiveFrom: jan}
	if err := Validate(q); err != nil || q.Currency != "USD" {
		t.Fatalf("currency normalisation: %q %v", q.Currency, err)
	}
	wrapped := &model.PriceTable{ProviderID: "p", Model: "m", InputPrice: fp(2), EffectiveFrom: jan}
	offPeak(wrapped)
	if err := Validate(wrapped); err != nil {
		t.Fatalf("valid wrapping off-peak window: %v", err)
	}
	// zero price is a real price (a free tier), not "invalid"
	free := &model.PriceTable{ProviderID: "p", Model: "m", InputPrice: fp(0), EffectiveFrom: jan}
	if err := Validate(free); err != nil {
		t.Fatalf("0 unit price: %v", err)
	}
}

func TestCRUD_RoundTrip(t *testing.T) {
	repo := &fakeRepo{}
	u := NewUsecase(repo)
	ctx := context.Background()
	created, err := u.Create(ctx, price(jan, nil))
	if err != nil || created.ID == 0 {
		t.Fatalf("Create: %v id=%d", err, created.ID)
	}
	got, err := u.Get(ctx, created.ID)
	if err != nil || got.ID != created.ID {
		t.Fatalf("Get: %v", err)
	}
	list, _ := u.List(ctx, "openai", "")
	if len(list) != 1 {
		t.Fatalf("List by provider = %d, want 1", len(list))
	}
	if l, _ := u.List(ctx, "anthropic", ""); len(l) != 0 {
		t.Fatalf("List other provider = %d, want 0", len(l))
	}
	upd := price(feb, nil)
	upd.Enabled = false
	if err := u.Update(ctx, created.ID, upd); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, _ = u.Get(ctx, created.ID)
	if got.Enabled || !got.EffectiveFrom.Equal(feb) {
		t.Fatalf("update not persisted: %+v", got)
	}
	if err := u.Delete(ctx, created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := u.Get(ctx, created.ID); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("Get after delete = %v, want ErrNotFound", err)
	}
	if _, err := u.Create(ctx, nil); !errors.Is(err, errs.ErrInvalid) {
		t.Fatalf("Create(nil) = %v, want ErrInvalid", err)
	}
	if err := u.Update(ctx, 1, nil); !errors.Is(err, errs.ErrInvalid) {
		t.Fatalf("Update(nil) = %v, want ErrInvalid", err)
	}
}
