package store

import (
	"context"

	"gorm.io/gorm"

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
