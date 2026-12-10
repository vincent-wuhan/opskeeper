package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagepricing"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagepricingadmin"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// price_table.go — gorm persistence for ai_price_tables (ai-observability
// D4 / tasks 4.1-4.2). Dumb storage: field validation and the
// effective-interval overlap check live in biz/aiops/usagepricingadmin,
// never here. Satisfies usagepricing.PriceSource for the cached resolver.

// PriceTableRepo is the gorm-backed price table store. Concurrency-safe.
type PriceTableRepo struct{ db *gorm.DB }

// NewPriceTableRepo builds the repo around an opened *gorm.DB.
func NewPriceTableRepo(db *gorm.DB) *PriceTableRepo { return &PriceTableRepo{db: db} }

var _ usagepricing.PriceSource = (*PriceTableRepo)(nil)

// NewPriceTableService is the wire-ready constructor for the composition
// root: the management usecase plus its repo in one call, so main.go
// binds the admin API with
//
//	priceSvc := store.NewPriceTableService(db)
//	aiopsHandler.SetPriceService(priceSvc)
//	aiopsHandler.RegisterPrices(protected)
//
// and nothing else. It returns the biz type (not an interface) so the
// caller's two uses — the server's PriceTableService and, if a rebuild
// hook is ever wanted, cache invalidation — both type-check against the
// concrete usecase.
func NewPriceTableService(db *gorm.DB) *usagepricingadmin.Usecase {
	return usagepricingadmin.NewUsecase(NewPriceTableRepo(db))
}

// NewUsagePricer is the wire-ready constructor for the ledger's write-time
// pricing: a cached resolver over the price table. One line in main.go /
// ledger_completer.go:
//
//	usagewriter.Config{Enabled: true, Pricer: store.NewUsagePricer(db, 0, log)}
//
// ttl <= 0 selects usagepricing.DefaultCacheTTL.
func NewUsagePricer(db *gorm.DB, ttl time.Duration, log *slog.Logger) usagepricing.Resolver {
	return usagepricing.NewCachedResolver(NewPriceTableRepo(db), ttl, log)
}

// isDupKey reports a unique-violation. The stores here are opened without
// gorm's TranslateError, so a duplicate does NOT arrive as
// gorm.ErrDuplicatedKey — it arrives as the driver's own text: SQLite
// says "constraint failed ... UNIQUE", MySQL says "Duplicate entry". The
// translation config is the composition root's, not this package's, so
// both shapes are recognised rather than assumed away.
func isDupKey(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "Duplicate entry") ||
		strings.Contains(msg, "duplicate key value violates")
}

// Create inserts a new price row. The exact-duplicate case (same
// provider/model/window/effective_from) surfaces as ErrConflict — from
// isDupKey, because the unique index catches it first. The interval
// check that index cannot express lives in the usecase.
func (r *PriceTableRepo) Create(ctx context.Context, p *model.PriceTable) error {
	if p == nil {
		return fmt.Errorf("%w: nil price", errs.ErrInvalid)
	}
	if err := r.db.WithContext(ctx).Create(p).Error; err != nil {
		if isDupKey(err) {
			return fmt.Errorf("%w: a price row with this provider/model/window/effective_from already exists", errs.ErrConflict)
		}
		return err
	}
	return nil
}

// Get returns one row by id.
func (r *PriceTableRepo) Get(ctx context.Context, id uint64) (*model.PriceTable, error) {
	var p model.PriceTable
	if err := r.db.WithContext(ctx).First(&p, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

// ListForKey returns every row (enabled or not) sharing one
// (provider, model, window) match key — the overlap check's read.
func (r *PriceTableRepo) ListForKey(ctx context.Context, providerID, modelID, windowKey string) ([]*model.PriceTable, error) {
	var out []*model.PriceTable
	err := r.db.WithContext(ctx).
		Where("provider_id = ? AND model = ? AND window_key = ?", providerID, modelID, windowKey).
		Order("effective_from ASC").Find(&out).Error
	return out, err
}

// ListByFilter returns rows narrowed to one provider and/or model.
func (r *PriceTableRepo) ListByFilter(ctx context.Context, providerID, modelID string) ([]*model.PriceTable, error) {
	var out []*model.PriceTable
	q := r.db.WithContext(ctx)
	if providerID != "" {
		q = q.Where("provider_id = ?", providerID)
	}
	if modelID != "" {
		q = q.Where("model = ?", modelID)
	}
	err := q.Order("provider_id ASC, model ASC, window_key ASC, effective_from ASC").Find(&out).Error
	return out, err
}

// ListEnabled is the cached resolver's whole-table read.
func (r *PriceTableRepo) ListEnabled(ctx context.Context) ([]*model.PriceTable, error) {
	var out []*model.PriceTable
	err := r.db.WithContext(ctx).Where("enabled = ?", true).
		Order("provider_id ASC, model ASC, window_key ASC, effective_from ASC").Find(&out).Error
	return out, err
}

// Update writes every editable column from patch by id, including setting a
// unit price back to NULL: the statement names the columns and uses the
// patch's pointer values, so a NULL in the patch is a NULL in the table.
func (r *PriceTableRepo) Update(ctx context.Context, id uint64, patch *model.PriceTable) error {
	if patch == nil {
		return fmt.Errorf("%w: nil patch", errs.ErrInvalid)
	}
	res := r.db.WithContext(ctx).Model(&model.PriceTable{}).Where("id = ?", id).Updates(map[string]any{
		"provider_id":         patch.ProviderID,
		"model":               patch.Model,
		"window_key":          patch.WindowKey,
		"input_price":         patch.InputPrice,
		"output_price":        patch.OutputPrice,
		"cache_read_price":    patch.CacheReadPrice,
		"cache_write_price":   patch.CacheWritePrice,
		"currency":            patch.Currency,
		"discount_multiplier": patch.DiscountMultiplier,
		"window_days":         patch.WindowDays,
		"window_start_hour":   patch.WindowStartHour,
		"window_end_hour":     patch.WindowEndHour,
		"window_tz":           patch.WindowTZ,
		"effective_from":      patch.EffectiveFrom,
		"effective_to":        patch.EffectiveTo,
		"enabled":             patch.Enabled,
	})
	if res.Error != nil {
		if isDupKey(res.Error) {
			return fmt.Errorf("%w: a price row with this provider/model/window/effective_from already exists", errs.ErrConflict)
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.ErrNotFound
	}
	return nil
}

func (r *PriceTableRepo) Delete(ctx context.Context, id uint64) error {
	res := r.db.WithContext(ctx).Where("id = ?", id).Delete(&model.PriceTable{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.ErrNotFound
	}
	return nil
}
