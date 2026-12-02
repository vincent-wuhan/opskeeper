package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/dumpsink"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// call_dump.go — gorm persistence for ai_call_dumps (ai-session-audit
// tasks 2.2/2.3). Satisfies dumpsink.Repo so the async writer in
// biz/aiops/dumpsink can be wired to the same *gorm.DB the rest of the
// aiops stores share.

// CallDumpRepo is the gorm-backed dumpsink.Repo.
type CallDumpRepo struct {
	db *gorm.DB
}

// NewCallDumpRepo wires the gorm DB.
func NewCallDumpRepo(db *gorm.DB) *CallDumpRepo { return &CallDumpRepo{db: db} }

// NewDumpSinkRepo is the wire-ready constructor: cmd/opskeeper binds
// this at assembly time to hand the dumpsink.Writer its Repo without
// exposing the concrete type to the composition root.
func NewDumpSinkRepo(db *gorm.DB) dumpsink.Repo { return NewCallDumpRepo(db) }

var _ dumpsink.Repo = (*CallDumpRepo)(nil)

// Insert persists one dump row. The writer is the only caller and
// serializes through its single flusher goroutine, so no upsert or
// conflict handling is needed — each row carries a fresh UUID.
func (r *CallDumpRepo) Insert(ctx context.Context, d *model.CallDump) error {
	return r.db.WithContext(ctx).Create(d).Error
}

// DeleteExpired removes rows whose expires_at is before cutoff (the
// TTL sweeper's now) and reports how many were removed. Indexed on
// expires_at, so this is a range delete regardless of table size.
func (r *CallDumpRepo) DeleteExpired(ctx context.Context, cutoff time.Time) (int64, error) {
	res := r.db.WithContext(ctx).
		Where("expires_at < ?", cutoff).
		Delete(&model.CallDump{})
	return res.RowsAffected, res.Error
}

// CountBySession returns the number of dump rows for a session. Used by
// tests today; the trace API's capabilities block (tasks 3.x) reads the
// same number to decide whether the dump drawer has rows to open.
func (r *CallDumpRepo) CountBySession(ctx context.Context, sessionID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&model.CallDump{}).
		Where("session_id = ?", sessionID).
		Count(&n).Error
	return n, err
}

// ReadByMessageID returns the dump row captured for messageID, or
// errs.ErrNotFound when none matches. This is the read half of the
// trace dump endpoint's seam (service DumpReader adapts this method —
// integration wave wiring in cmd/opskeeper). The write path serializes
// through dumpsink's single flusher, so a capture that is still queued
// simply reads as not-found until it lands; the API layers that on top
// of flag-off with the same 404, which is the non-leaking answer the
// spec asks for.
func (r *CallDumpRepo) ReadByMessageID(ctx context.Context, messageID string) (*model.CallDump, error) {
	var row model.CallDump
	err := r.db.WithContext(ctx).
		Where("message_id = ?", messageID).
		Order("ts DESC").
		First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.ErrNotFound
		}
		return nil, err
	}
	return &row, nil
}
