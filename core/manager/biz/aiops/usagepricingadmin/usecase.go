// Package usagepricingadmin is the management use case for ai_price_tables
// (ai-observability task 4.1): CRUD plus the effective-interval invariant.
// It is the admin-plane counterpart of biz/aiops/usagepricing, which is
// the write-time calculator; the two never import each other, they only
// share the model.
package usagepricingadmin

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// Repo is the persistence contract (data/aiops/store).
type Repo interface {
	Create(ctx context.Context, p *model.PriceTable) error
	Get(ctx context.Context, id uint64) (*model.PriceTable, error)
	// ListForKey returns every row — enabled or not — sharing p's
	// (provider_id, model, window_key). Used only by the overlap check.
	ListForKey(ctx context.Context, providerID, model, windowKey string) ([]*model.PriceTable, error)
	// ListByFilter returns rows matching the list filters (empty = any).
	ListByFilter(ctx context.Context, providerID, model string) ([]*model.PriceTable, error)
	Update(ctx context.Context, id uint64, patch *model.PriceTable) error
	Delete(ctx context.Context, id uint64) error
}

// Usecase is the price-table facade.
type Usecase struct{ repo Repo }

// NewUsecase wires the repo.
func NewUsecase(repo Repo) *Usecase { return &Usecase{repo: repo} }

// Create validates and stores a new price row.
func (u *Usecase) Create(ctx context.Context, p *model.PriceTable) (*model.PriceTable, error) {
	if p == nil {
		return nil, fmt.Errorf("%w: nil price", errs.ErrInvalid)
	}
	if err := Validate(p); err != nil {
		return nil, err
	}
	if err := u.checkOverlap(ctx, 0, p); err != nil {
		return nil, err
	}
	if err := u.repo.Create(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// Update replaces the editable fields of one row and re-checks the
// interval invariant against its new neighbours.
func (u *Usecase) Update(ctx context.Context, id uint64, patch *model.PriceTable) error {
	if patch == nil {
		return fmt.Errorf("%w: nil patch", errs.ErrInvalid)
	}
	if err := Validate(patch); err != nil {
		return err
	}
	if _, err := u.repo.Get(ctx, id); err != nil {
		return err
	}
	return u.checkOverlapThenUpdate(ctx, id, patch)
}

func (u *Usecase) checkOverlapThenUpdate(ctx context.Context, id uint64, patch *model.PriceTable) error {
	if err := u.checkOverlap(ctx, id, patch); err != nil {
		return err
	}
	return u.repo.Update(ctx, id, patch)
}

func (u *Usecase) Delete(ctx context.Context, id uint64) error { return u.repo.Delete(ctx, id) }

func (u *Usecase) Get(ctx context.Context, id uint64) (*model.PriceTable, error) {
	return u.repo.Get(ctx, id)
}

// List returns rows, optionally narrowed to one provider and/or model.
func (u *Usecase) List(ctx context.Context, providerID, model string) ([]*model.PriceTable, error) {
	return u.repo.ListByFilter(ctx, providerID, model)
}

// Validate normalises and checks one row. It mutates p: defaults are
// filled in (currency USD, timezone UTC, window key "standard").
func Validate(p *model.PriceTable) error {
	p.ProviderID = strings.TrimSpace(p.ProviderID)
	p.Model = strings.TrimSpace(p.Model)
	p.WindowKey = strings.TrimSpace(p.WindowKey)
	if p.ProviderID == "" {
		return fmt.Errorf("%w: provider_id required", errs.ErrInvalid)
	}
	if p.Model == "" {
		return fmt.Errorf("%w: model required", errs.ErrInvalid)
	}
	if p.WindowKey == "" {
		p.WindowKey = model.PriceWindowStandard
	}
	if p.Currency = strings.ToUpper(strings.TrimSpace(p.Currency)); p.Currency == "" {
		p.Currency = model.PriceCurrencyDefault
	}
	if p.WindowTZ == "" {
		p.WindowTZ = model.PriceTZDefault
	}
	if p.EffectiveFrom.IsZero() {
		return fmt.Errorf("%w: effective_from required", errs.ErrInvalid)
	}
	if p.EffectiveTo != nil && p.EffectiveTo.Before(p.EffectiveFrom) {
		return fmt.Errorf("%w: effective_to must not be before effective_from", errs.ErrInvalid)
	}
	for name, v := range map[string]*float64{
		"input_price": p.InputPrice, "output_price": p.OutputPrice,
		"cache_read_price": p.CacheReadPrice, "cache_write_price": p.CacheWritePrice,
	} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0) {
			return fmt.Errorf("%w: %s must be a finite, non-negative number", errs.ErrInvalid, name)
		}
	}
	if p.InputPrice == nil && p.OutputPrice == nil && p.CacheReadPrice == nil && p.CacheWritePrice == nil {
		return fmt.Errorf("%w: at least one unit price is required", errs.ErrInvalid)
	}
	return validateWindow(p)
}

func validateWindow(p *model.PriceTable) error {
	hasMult := p.DiscountMultiplier != nil
	hasDays := p.WindowDays != 0
	switch {
	case !hasMult && !hasDays:
		return nil
	case hasMult && !hasDays:
		return fmt.Errorf("%w: discount_multiplier requires a window (window_days/start/end)", errs.ErrInvalid)
	case !hasMult && hasDays:
		return fmt.Errorf("%w: a window requires discount_multiplier", errs.ErrInvalid)
	}
	if p.WindowKey == model.PriceWindowStandard {
		return fmt.Errorf("%w: a discounted row needs a window_key other than %q", errs.ErrInvalid, model.PriceWindowStandard)
	}
	if *p.DiscountMultiplier <= 0 || *p.DiscountMultiplier > 1 {
		return fmt.Errorf("%w: discount_multiplier must be in (0, 1]", errs.ErrInvalid)
	}
	if p.WindowDays < 0 || p.WindowDays > 0x7F {
		return fmt.Errorf("%w: window_days is a 7-bit weekday mask (bit0 = Sunday)", errs.ErrInvalid)
	}
	if p.WindowStartHour < 0 || p.WindowStartHour > 23 || p.WindowEndHour < 1 || p.WindowEndHour > 24 || p.WindowStartHour == p.WindowEndHour {
		return fmt.Errorf("%w: window hours must satisfy 0 <= start <= 23, 1 <= end <= 24, start != end (start > end wraps past midnight)", errs.ErrInvalid)
	}
	if _, err := time.LoadLocation(p.WindowTZ); err != nil {
		return fmt.Errorf("%w: window_tz must be an IANA zone", errs.ErrInvalid)
	}
	return nil
}

// endOf renders a row's effective_to for an error message ("open" when
// the row is still in effect).
func endOf(p *model.PriceTable) string {
	if p.EffectiveTo == nil {
		return "open"
	}
	return p.EffectiveTo.Format(time.RFC3339)
}

// checkOverlap enforces the interval invariant for the row about to be
// written, excluding the row itself on update. See rationale.go
func (u *Usecase) checkOverlap(ctx context.Context, excludeID uint64, p *model.PriceTable) error {
	siblings, err := u.repo.ListForKey(ctx, p.ProviderID, p.Model, p.WindowKey)
	if err != nil {
		return err
	}
	for _, s := range siblings {
		if s.ID == excludeID {
			continue
		}
		if intervalsOverlap(p, s) {
			return fmt.Errorf("%w: effective interval overlaps price row #%d [%s, %s) for provider %q model %q window %q",
				errs.ErrConflict, s.ID, s.EffectiveFrom.Format(time.RFC3339), endOf(s), p.ProviderID, p.Model, p.WindowKey)
		}
	}
	return nil
}

// intervalsOverlap is the half-open-interval overlap test:
// aStart < bEnd && bStart < aEnd, with a NULL end meaning +infinity.
// Two half-open intervals that merely touch ([A,B) and [B,C)) do NOT
// overlap — that adjacency is the normal shape of a price revision.
func intervalsOverlap(a, b *model.PriceTable) bool {
	if a.EffectiveTo != nil && !b.EffectiveFrom.Before(*a.EffectiveTo) {
		return false // b starts at or after a ends
	}
	if b.EffectiveTo != nil && !a.EffectiveFrom.Before(*b.EffectiveTo) {
		return false // a starts at or after b ends
	}
	return true
}
