package usagepricing

import (
	"context"
	"log/slog"
	"sync"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// DefaultCacheTTL is how long a price snapshot stays in effect for
// resolution after the table changed. A price edit therefore reaches the
// ledger within 30s — not on the next write, and not instantly either.
const DefaultCacheTTL = 30 * time.Second

// PriceSource is the whole-table read the cache refreshes from. The gorm
// store in data/aiops/store satisfies it structurally.
type PriceSource interface {
	// ListEnabled returns every enabled row, any provider, any window.
	ListEnabled(ctx context.Context) ([]*model.PriceTable, error)
}

// CachedResolver is the Resolver for the ledger flush path.
//
// The trade-off, stated once: Resolve runs once per ledger row on the
// single flush goroutine, and that goroutine is also what drains the
// bounded queue. A database round trip per row there would turn a price
// lookup into back-pressure on the LLM call path (queue fills, records
// drop). So the table is read whole — it is tens of rows, not millions —
// and held in memory.
//
// The cost is staleness bounded by the TTL: a price created, edited or
// disabled up to TTL before an attempt may not be applied to it, and the
// row is priced by the previous snapshot (or left NULL if there was none
// — that is NOT repaired later). We accept this because a price row
// carries effective_from, which an operator normally sets at a boundary
// well outside 30s; and because "priced slightly late by the previous
// table" beats "ledger rows dropped because pricing was slow". A restart
// rebuilds the cache cold.
//
// Safety properties:
//   - Resolve never queries the database per row; the only query is the
//     TTL refresh, at most one per TTL.
//   - A failed refresh keeps the previous snapshot and logs a warning: a
//     wobble in the DB must not make rows unpriced. On the FIRST load a
//     failure yields an empty snapshot and Resolve answers (nil, nil) —
//     rows stay NULL, nothing is dropped, and the next expiry retries.
//   - Refresh is single-flight: one goroutine reloads, others keep using
//     the snapshot they hold. No lock is held across the source read.
type CachedResolver struct {
	src PriceSource
	ttl time.Duration
	log *slog.Logger

	mu        sync.RWMutex
	byKey     map[string][]*model.PriceTable
	refreshed time.Time // when the snapshot was last loaded or load attempted
	loaded    bool      // a load has been attempted at all

	loading sync.Mutex
}

// NewCachedResolver builds the resolver. ttl <= 0 selects DefaultCacheTTL.
func NewCachedResolver(src PriceSource, ttl time.Duration, log *slog.Logger) *CachedResolver {
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	if log == nil {
		log = slog.Default()
	}
	return &CachedResolver{
		src: src,
		ttl: ttl,
		log: log.With(slog.String("comp", "ai-usagepricing")),
	}
}

var _ Resolver = (*CachedResolver)(nil)

// Resolve returns the price in effect at `at`, or (nil, nil) for "no price".
//
// Selection, in order:
//  1. exact (provider_id, model) match;
//  2. the row's effective interval contains `at` — half-open
//     [EffectiveFrom, EffectiveTo): `at` == EffectiveFrom is in; `at` ==
//     EffectiveTo is out, and the row starting then is in;
//  3. among the rows left (phase 1: a windowless standard row and an
//     off-peak row), one whose discount window contains `at` wins over
//     the standard row; otherwise the standard row.
//
// If the table holds overlapping intervals for one key — which the
// usecase refuses on write — the row with the latest EffectiveFrom wins,
// i.e. the newest revision.
func (c *CachedResolver) Resolve(providerID, modelID string, at time.Time) (*model.PriceTable, error) {
	c.ensureFresh()
	key := providerID + "\x00" + modelID
	c.mu.RLock()
	rows := c.byKey[key]
	var std, win *model.PriceTable
	for _, p := range rows {
		if !inEffect(p, at) {
			continue
		}
		if InWindow(p, at) {
			if win == nil || p.EffectiveFrom.After(win.EffectiveFrom) {
				win = p
			}
			continue
		}
		// Outside its window a discounted row is not full price; it is
		// simply not applicable, and the standard row prices the attempt.
		if p.WindowKey != model.PriceWindowStandard {
			continue
		}
		if std == nil || p.EffectiveFrom.After(std.EffectiveFrom) {
			std = p
		}
	}
	c.mu.RUnlock()
	if win != nil {
		return win, nil
	}
	return std, nil
}

// inEffect is the half-open effective-interval test.
func inEffect(p *model.PriceTable, at time.Time) bool {
	if p == nil || !p.Enabled {
		return false
	}
	if at.Before(p.EffectiveFrom) {
		return false
	}
	return p.EffectiveTo == nil || at.Before(*p.EffectiveTo)
}

// ensureFresh reloads the snapshot when it is older than the TTL. The
// expiry decision uses wall now, never the attempt time: rows drained
// from the queue carry past timestamps, and one of them must not make
// every lookup look stale and re-query.
func (c *CachedResolver) ensureFresh() {
	if c.fresh(time.Now()) {
		return
	}
	c.loading.Lock()
	defer c.loading.Unlock()
	if c.fresh(time.Now()) {
		return
	}
	rows, err := c.src.ListEnabled(context.Background())
	if err != nil {
		// Keep the previous snapshot: rows priced a moment ago stay
		// priceable. Bump the timestamp so the retry is due after the TTL,
		// not on the next row.
		c.mu.Lock()
		c.loaded = true
		c.refreshed = time.Now()
		c.mu.Unlock()
		c.log.Warn("ai price table cache refresh failed; keeping previous snapshot",
			slog.Any("err", err))
		return
	}
	byKey := make(map[string][]*model.PriceTable, len(rows))
	for _, p := range rows {
		k := p.ProviderID + "\x00" + p.Model
		byKey[k] = append(byKey[k], p)
	}
	c.mu.Lock()
	c.byKey = byKey
	c.loaded = true
	c.refreshed = time.Now()
	c.mu.Unlock()
}

func (c *CachedResolver) fresh(now time.Time) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.loaded && now.Sub(c.refreshed) < c.ttl
}
