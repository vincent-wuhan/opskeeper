package store

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// usage_retention.go — the retention window and the downsampled archive
// (ai-observability 8.3).
//
// Hot rows (ai_usage_records) are kept for the retention window; older
// complete UTC days are folded into ai_usage_daily (one row per day ×
// provider × model × source × status) and then deleted. The fold is
// per-day and in a transaction: a day is either fully archived-and-deleted
// or not yet touched, so a crash between the two halves cannot double
// count or lose rows.
//
// Only days that END before the cutoff are archived: a day still inside
// the hot window is left alone (its rows may still be appended to).

// RetentionRollup is what one sweep did.
type RetentionRollup struct {
	// Days is the number of UTC days folded into ai_usage_daily.
	Days int
	// RowsDeleted is the number of hot rows removed after archiving.
	RowsDeleted int64
}

// dailyBucket is one aggregated archive row before it is written.
type dailyBucket struct {
	ProviderID   string
	Model        string
	Source       string
	Status       string
	Requests     int64
	Errors       int64
	InputTokens  int64
	OutputTokens int64
	CostUSD      float64
}

// RollupAndPrune archives every complete UTC day before cutoff into
// ai_usage_daily and deletes those days' rows from ai_usage_records.
// Returns how many days were archived and how many hot rows were deleted.
// Idempotent: re-running with the same cutoff is a no-op (the rows are
// already gone and the upsert is an assignment, not an add).
func (r *UsageRecordRepo) RollupAndPrune(ctx context.Context, cutoff time.Time) (RetentionRollup, error) {
	var out RetentionRollup
	// Only whole days strictly before the cutoff are archived.
	cut := cutoff.UTC().Truncate(24 * time.Hour)
	if cut.IsZero() || cut.Year() < 2000 {
		return out, nil
	}
	// Find the earliest hot row before the cutoff to know where to start.
	// Read one row (rather than MIN(ts)) because the timestamp column's
	// driver type differs across dialects and a row scan goes through
	// GORM's own time handling on all of them.
	var first model.UsageRecord
	if err := r.db.WithContext(ctx).
		Where("ts < ?", cut).
		Order("ts").
		Limit(1).
		Find(&first).Error; err != nil {
		return out, err
	}
	if first.ID == "" {
		return out, nil
	}
	day := first.TS.UTC().Truncate(24 * time.Hour)
	for ; day.Before(cut); day = day.Add(24 * time.Hour) {
		next := day.Add(24 * time.Hour)
		var buckets []dailyBucket
		err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Table("ai_usage_records").
				Select(`provider_id AS provider_id,
					COALESCE(NULLIF(model_served, ''), model_requested) AS model,
					source AS source,
					status AS status,
					COUNT(*) AS requests,
					SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS errors,
					COALESCE(SUM(input_tokens), 0) AS input_tokens,
					COALESCE(SUM(output_tokens), 0) AS output_tokens,
					COALESCE(SUM(COALESCE(cost_reported_usd, cost_computed_usd)), 0) AS cost_usd`,
					model.UsageStatusError).
				Where("ts >= ? AND ts < ?", day, next).
				Group("provider_id, COALESCE(NULLIF(model_served, ''), model_requested), source, status").
				Scan(&buckets).Error; err != nil {
				return err
			}
			if len(buckets) > 0 {
				rows := make([]model.UsageDaily, 0, len(buckets))
				for _, b := range buckets {
					rows = append(rows, model.UsageDaily{
						Day:          day.Format("2006-01-02"),
						ProviderID:   b.ProviderID,
						Model:        b.Model,
						Source:       b.Source,
						Status:       b.Status,
						Requests:     b.Requests,
						Errors:       b.Errors,
						InputTokens:  b.InputTokens,
						OutputTokens: b.OutputTokens,
						CostUSD:      b.CostUSD,
						UpdatedAt:    time.Now().UTC(),
					})
				}
				if err := tx.Clauses(clause.OnConflict{
					Columns: []clause.Column{
						{Name: "day"}, {Name: "provider_id"}, {Name: "model"},
						{Name: "source"}, {Name: "status"},
					},
					DoUpdates: clause.AssignmentColumns([]string{
						"requests", "errors", "input_tokens", "output_tokens", "cost_usd", "updated_at",
					}),
				}).Create(&rows).Error; err != nil {
					return err
				}
			}
			res := tx.Where("ts >= ? AND ts < ?", day, next).Delete(&model.UsageRecord{})
			if res.Error != nil {
				return res.Error
			}
			out.RowsDeleted += res.RowsAffected
			return nil
		})
		if err != nil {
			return out, err
		}
		if len(buckets) > 0 {
			out.Days++
		}
	}
	return out, nil
}
