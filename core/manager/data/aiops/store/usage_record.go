package store

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagealert"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usageanomaly"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagewriter"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// usage_record.go — gorm persistence for ai_usage_records (ai-observability
// D1 / tasks 1.2). Satisfies usagewriter.Repo so the async writer in
// biz/aiops/usagewriter can be wired to the same *gorm.DB the rest of the
// aiops stores share. Read-side queries (tasks 1.5) are not here yet.

// UsageRecordRepo is the gorm-backed usagewriter.Repo.
type UsageRecordRepo struct {
	db *gorm.DB
}

// NewUsageRecordRepo wires the gorm DB.
func NewUsageRecordRepo(db *gorm.DB) *UsageRecordRepo { return &UsageRecordRepo{db: db} }

// NewUsageRepo is the wire-ready constructor: cmd/opskeeper binds this at
// assembly time to hand the usagewriter.Writer its Repo without exposing
// the concrete type to the composition root.
func NewUsageRepo(db *gorm.DB) usagewriter.Repo { return NewUsageRecordRepo(db) }

var _ usagewriter.Repo = (*UsageRecordRepo)(nil)

// BatchInsert persists up to batchSize rows per statement, in order, in
// one transaction per chunk. GORM's CreateInBatches chunks internally;
// the loop makes the per-chunk transaction explicit so a failed chunk
// fails as a unit and the writer counts its rows as dropped.
func (r *UsageRecordRepo) BatchInsert(ctx context.Context, rows []*model.UsageRecord, batchSize int) error {
	if len(rows) == 0 {
		return nil
	}
	if batchSize <= 0 {
		batchSize = len(rows)
	}
	db := r.db.WithContext(ctx)
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		if err := db.Transaction(func(tx *gorm.DB) error {
			return tx.Create(&chunk).Error
		}); err != nil {
			return err
		}
	}
	return nil
}

// ---------- read side (ai-observability tasks 2.1 / 3.1 / 3.3) ----------

// UsageSessionRow is one GROUP BY session_id bucket as the store folds it.
// The service layer owns the arithmetic (usage_sessions.go); the store only
// narrows the scan to the columns the fold reads. SessionID is the stored
// value — "unattributed" arrives as its sentinel, the service re-buckets it.
type UsageSessionRow struct {
	SessionID string
	RouteID   string
	Source    string
	// Identity chain, needed for the unattributed share and the per-session
	// attribution view (D3).
	UserID      string
	ConsumerKey string
	TaskID      string

	ProviderID     string
	ModelRequested string
	ModelServed    string

	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	ReasoningTokens  *int64

	CostReportedUSD *float64
	CostComputedUSD *float64

	TTFTMs  *int64
	TotalMs *int64

	Status     string
	ErrorClass string
	Incomplete bool

	TS time.Time
}

// sessionRowSelector is the column list every read-side query selects. A
// struct scan keeps the SELECT and the Go shape in one place so adding a
// column touches one line per site.
const sessionRowSelector = `session_id, route_id, source, user_id, consumer_key, task_id,
	provider_id, model_requested, model_served,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
	cost_reported_usd, cost_computed_usd, ttft_ms, total_ms, status, error_class, incomplete, ts`

// scanSessionRows runs sel on the ledger with the shared selector and
// returns the folded rows.
func (r *UsageRecordRepo) scanSessionRows(ctx context.Context, sel func(*gorm.DB) *gorm.DB) ([]UsageSessionRow, error) {
	db := r.db.WithContext(ctx).
		Table("ai_usage_records").
		Select(sessionRowSelector)
	db = sel(db)
	if db.Error != nil {
		return nil, db.Error
	}
	var rows []UsageSessionRow
	if err := db.Scan(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// SessionFilter is the read-side filter set for the session aggregation
// (task 2.1). Empty string = any. From/To are the half-open window
// [From, To) and are always applied.
type SessionFilter struct {
	From    time.Time
	To      time.Time
	Session string
	Source  string
	// SessionPresent toggles the session filter — the empty session id is
	// a legal ask ("the unattributed bucket"), so presence is carried by
	// a bool rather than by a sentinel string.
	SessionPresent bool
}

// ListSessionRows reads the ledger window for the session projection
// (task 2.1). Ordered by ts so the service's min/max span is exact over
// rows in any driver order; the fold itself is order-insensitive anyway.
func (r *UsageRecordRepo) ListSessionRows(ctx context.Context, f SessionFilter) ([]UsageSessionRow, error) {
	return r.scanSessionRows(ctx, func(db *gorm.DB) *gorm.DB {
		q := db.Where("ts >= ? AND ts < ?", f.From, f.To)
		if f.SessionPresent {
			q = q.Where("session_id = ?", f.Session)
		}
		if f.Source != "" {
			q = q.Where("source = ?", f.Source)
		}
		return q.Order("ts")
	})
}

// ProviderWindowRow is the per-provider aggregate the health and stats
// queries read (tasks 3.1 / 3.3). One row per provider_id over the
// window; the heavy percentiles are computed by the service over the
// latency samples, so the store carries them as arrays.
type ProviderWindowRow struct {
	ProviderID string
	RouteID    string
	Attempt    int

	TTFTMs  *int64
	TotalMs *int64

	Status     string
	ErrorClass string
	Incomplete bool

	TS time.Time
}

// ListProviderWindowRows reads the raw attempt rows for one provider over
// [From, To). Raw rows rather than a GROUP BY because every metric here
// (percentiles, failover chains, error-class distribution) needs the
// individual attempts; the window is per-provider and bounded, so the row
// count is the provider's own traffic, not the table's.
func (r *UsageRecordRepo) ListProviderWindowRows(ctx context.Context, providerID string, from, to time.Time) ([]ProviderWindowRow, error) {
	db := r.db.WithContext(ctx).
		Table("ai_usage_records").
		Select(`provider_id, route_id, attempt, ttft_ms, total_ms, status, error_class, incomplete, ts`).
		Where("ts >= ? AND ts < ?", from, to)
	if providerID != "" {
		db = db.Where("provider_id = ?", providerID)
	}
	db = db.Order("ts")
	if db.Error != nil {
		return nil, db.Error
	}
	var rows []ProviderWindowRow
	if err := db.Scan(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListProviderIDs returns the distinct provider ids present in the window
// — the health query's roster (task 3.1). Providers with no traffic in
// the window are absent by construction; the registry read (task 3.4)
// decides what to do with a provider the directory no longer knows.
func (r *UsageRecordRepo) ListProviderIDs(ctx context.Context, from, to time.Time) ([]string, error) {
	db := r.db.WithContext(ctx).
		Table("ai_usage_records").
		Distinct("provider_id").
		Where("ts >= ? AND ts < ? AND provider_id <> ''", from, to)
	if db.Error != nil {
		return nil, db.Error
	}
	var ids []string
	if err := db.Scan(&ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// ---------- health state anchor (task 3.1) ----------

// GetProviderHealthState reads the last classified state for one provider.
// gorm.ErrRecordNotFound means "never observed" — the caller treats it as
// "no previous state", not an error.
func (r *UsageRecordRepo) GetProviderHealthState(ctx context.Context, providerID string) (*model.ProviderHealthState, error) {
	var st model.ProviderHealthState
	err := r.db.WithContext(ctx).Where("provider_id = ?", providerID).First(&st).Error
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// UpsertProviderHealthState writes the state anchor, overwriting
// state/since on conflict. "Since stability on an unchanged state" is the
// CALLER's job — the health service only upserts when its classification
// differs from the anchor (provider_health.go), so a same-state
// re-observation never reaches this method.
func (r *UsageRecordRepo) UpsertProviderHealthState(ctx context.Context, st *model.ProviderHealthState) error {
	now := time.Now().UTC()
	return r.db.WithContext(ctx).Exec(`
		INSERT INTO ai_provider_health_states (provider_id, state, since, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (provider_id) DO UPDATE SET
			state = excluded.state, since = excluded.since, updated_at = excluded.updated_at`,
		st.ProviderID, st.State, st.Since, now).Error
}

// ---------- read side (ai-observability tasks 4.4 / 4.5: budgets) ----------

// ScopeUsage is usagebudget.ScopeUsage; the evaluator's ledger read is
// declared there and folded here, so the interface and its only
// implementation cannot drift apart.
type ScopeUsage = usagebudget.ScopeUsage

// ScopeUsage aggregates the ledger for one scope over the half-open
// window [from, to). scopeType is one of model.BudgetScope* and scopeID
// the id as the ledger column stores it; both are bound as parameters,
// never interpolated into SQL.
//
// "team" is not a ledger column — it answers zero usage (see
// model/aiops/budget.go).
func (r *UsageRecordRepo) ScopeUsage(ctx context.Context, scopeType, scopeID string, from, to time.Time) (ScopeUsage, error) {
	if scopeID == "" || scopeType == model.BudgetScopeTeam {
		return ScopeUsage{}, nil
	}
	col, ok := budgetScopeColumn(scopeType)
	if !ok {
		return ScopeUsage{}, fmt.Errorf("%w: unknown budget scope type %q", errs.ErrInvalid, scopeType)
	}
	var row struct {
		Tokens      int64
		CostUSD     float64
		CostUnknown int64
	}
	err := r.db.WithContext(ctx).Table("ai_usage_records").
		Select(`COALESCE(SUM(input_tokens + output_tokens +
			COALESCE(cache_read_tokens, 0) + COALESCE(cache_write_tokens, 0) +
			COALESCE(reasoning_tokens, 0)), 0) AS tokens,
			COALESCE(SUM(COALESCE(cost_reported_usd, cost_computed_usd)), 0) AS cost_usd,
			SUM(CASE WHEN cost_reported_usd IS NULL AND cost_computed_usd IS NULL THEN 1 ELSE 0 END) AS cost_unknown`).
		Where("ts >= ? AND ts < ? AND "+col+" = ?", from, to, scopeID).
		Scan(&row).Error
	if err != nil {
		return ScopeUsage{}, err
	}
	// COUNT(*) is taken separately: folding it into the aggregate above
	// would make the no-rows case indistinguishable from one row with no
	// cost, and the two are different answers to a cost budget.
	var n int64
	if err := r.db.WithContext(ctx).Table("ai_usage_records").
		Where("ts >= ? AND ts < ? AND "+col+" = ?", from, to, scopeID).
		Count(&n).Error; err != nil {
		return ScopeUsage{}, err
	}
	return ScopeUsage{
		Tokens:    row.Tokens,
		CostUSD:   row.CostUSD,
		CostKnown: n > 0 && row.CostUnknown < n,
	}, nil
}

// budgetScopeColumn maps a budget scope to the ledger column it selects
// on. It is the only place the two vocabularies are joined.
func budgetScopeColumn(scopeType string) (string, bool) {
	switch scopeType {
	case model.BudgetScopeUser:
		return "user_id", true
	case model.BudgetScopeTask:
		return "task_id", true
	case model.BudgetScopeIncident:
		return "incident_id", true
	case model.BudgetScopeConsumer:
		return "consumer_key", true
	}
	return "", false
}

// CostWindow sums the ledger's cost snapshot in [from, to) — reported
// preferred, computed fallback, the same COALESCE the budget fold and the
// usage API read (D4). It is the cost-anomaly detector's current/baseline
// read (ai-observability 4.6).
func (r *UsageRecordRepo) CostWindow(ctx context.Context, from, to time.Time) (float64, error) {
	var row struct{ CostUSD float64 }
	err := r.db.WithContext(ctx).Table("ai_usage_records").
		Select("COALESCE(SUM(COALESCE(cost_reported_usd, cost_computed_usd)), 0) AS cost_usd").
		Where("ts >= ? AND ts < ?", from, to).
		Scan(&row).Error
	if err != nil {
		return 0, err
	}
	return row.CostUSD, nil
}

// TopCostContributors returns the largest cost buckets in [from, to) for
// one of the usageanomaly.Dimension* names (model | session), cost desc.
// The model bucket is ModelServed, falling back to ModelRequested — the
// same identity rule the session views use.
func (r *UsageRecordRepo) TopCostContributors(ctx context.Context, dimension string, from, to time.Time, limit int) ([]usageanomaly.Contribution, error) {
	var bucketExpr string
	switch dimension {
	case usageanomaly.DimensionModel:
		bucketExpr = "COALESCE(NULLIF(model_served, ''), model_requested)"
	case usageanomaly.DimensionSession:
		bucketExpr = "session_id"
	default:
		return nil, fmt.Errorf("%w: unknown dimension %q", errs.ErrInvalid, dimension)
	}
	if limit <= 0 {
		limit = 1
	}
	var rows []struct {
		Bucket  string
		CostUSD float64
	}
	err := r.db.WithContext(ctx).Table("ai_usage_records").
		Select(bucketExpr+" AS bucket, COALESCE(SUM(COALESCE(cost_reported_usd, cost_computed_usd)), 0) AS cost_usd").
		Where("ts >= ? AND ts < ?", from, to).
		Group(bucketExpr).
		Order("cost_usd DESC").
		Limit(limit).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]usageanomaly.Contribution, 0, len(rows))
	for _, row := range rows {
		out = append(out, usageanomaly.Contribution{Key: row.Bucket, CostUSD: row.CostUSD})
	}
	return out, nil
}

var _ usageanomaly.Ledger = (*UsageRecordRepo)(nil)

// SessionFailures returns per-session attempt and error counts in
// [from, to) for sessions with at least minAttempts rows — the
// session-failure-rate detector's read (ai-observability 7.1). The
// unattributed bucket is excluded: it is every caller without a session,
// not one session's failure rate.
func (r *UsageRecordRepo) SessionFailures(ctx context.Context, from, to time.Time, minAttempts int) ([]usagealert.SessionFailure, error) {
	if minAttempts <= 0 {
		minAttempts = 1
	}
	var rows []struct {
		SessionID string
		Attempts  int64
		Errors    int64
	}
	err := r.db.WithContext(ctx).Table("ai_usage_records").
		Select("session_id, COUNT(*) AS attempts, SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS errors", model.UsageStatusError).
		Where("ts >= ? AND ts < ? AND session_id <> '' AND session_id <> ?", from, to, model.UsageSessionUnattributed).
		Group("session_id").
		Having("COUNT(*) >= ?", minAttempts).
		Order("errors DESC, session_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]usagealert.SessionFailure, 0, len(rows))
	for _, row := range rows {
		out = append(out, usagealert.SessionFailure{SessionID: row.SessionID, Attempts: row.Attempts, Errors: row.Errors})
	}
	return out, nil
}

var _ usagealert.SessionFailureSource = (*UsageRecordRepo)(nil)
