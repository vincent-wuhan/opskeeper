package pigruntimedata

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	glog "gorm.io/gorm/logger"

	bizpigruntime "github.com/vincent-wuhan/opskeeper/core/manager/biz/pigruntime"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// This package had no tests: the gateway's suite drives it through an
// in-memory fake, so what the real store accepts was never asserted. The
// `admitted` status is the reason to start — it is a value the column's
// CHECK-free definition and the model's closed set have to agree on, and a
// status that validates in the model but cannot be stored would fail only
// in production, on the row the adjudication channel tries to conclude.

func newLedgerDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: glog.Default.LogMode(glog.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := MigrateToolCallTable(db); err != nil {
		t.Fatalf("migrate tool calls: %v", err)
	}
	return db
}

func aStart(decision string) bizpigruntime.ToolCallStart {
	return bizpigruntime.ToolCallStart{
		RuntimeID:        "rt-1",
		TaskID:           "task-1",
		TenantID:         "tenant-1",
		IncidentID:       "inc-1",
		StableToolID:     "opskeeper.host.status",
		ToolClass:        "read",
		CallerRole:       "investigator",
		ParametersSHA256: strings.Repeat("a", 64),
		StartedAt:        time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC),
		Decision:         decision,
	}
}

func loadCall(t *testing.T, db *gorm.DB, id string) model.ToolCallRecord {
	t.Helper()
	var rec model.ToolCallRecord
	if err := db.Where("id = ?", id).First(&rec).Error; err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	return rec
}

// TestRecordEndStoresTheAdmittedStatus: the status the adjudication channel
// concludes with round-trips through the real store.
func TestRecordEndStoresTheAdmittedStatus(t *testing.T) {
	db := newLedgerDB(t)
	store := NewToolCallLedgerStore(db)
	ctx := context.Background()

	id, err := store.RecordStart(ctx, aStart(model.ToolCallDecisionAllowed))
	if err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	ended := time.Date(2026, 12, 23, 1, 0, 1, 0, time.UTC)
	if err := store.RecordEnd(ctx, bizpigruntime.ToolCallEnd{
		ID: id, Status: model.ToolCallStatusAdmitted, EndedAt: ended,
	}); err != nil {
		t.Fatalf("RecordEnd with admitted: %v", err)
	}

	rec := loadCall(t, db, id)
	if rec.Status != model.ToolCallStatusAdmitted {
		t.Errorf("stored status = %q, want admitted", rec.Status)
	}
	if rec.EndedAt == nil || !rec.EndedAt.Equal(ended) {
		t.Errorf("stored ended_at = %v, want %v", rec.EndedAt, ended)
	}
	if rec.Decision != model.ToolCallDecisionAllowed {
		t.Errorf("decision was changed by the end: %q", rec.Decision)
	}
	// The row still validates as a whole after the end was applied.
	if err := rec.Validate(); err != nil {
		t.Errorf("the concluded row does not validate: %v", err)
	}
}

// TestRecordStartLeavesAnAllowedRowOpen: an allowed row starts as
// dispatched with no end — it is the channels that conclude it.
func TestRecordStartLeavesAnAllowedRowOpen(t *testing.T) {
	db := newLedgerDB(t)
	store := NewToolCallLedgerStore(db)

	id, err := store.RecordStart(context.Background(), aStart(model.ToolCallDecisionAllowed))
	if err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	rec := loadCall(t, db, id)
	if rec.Status != model.ToolCallStatusDispatched || rec.EndedAt != nil {
		t.Errorf("a fresh allowed row = (%q, ended=%v), want (dispatched, nil)", rec.Status, rec.EndedAt)
	}
}

// TestRecordStartConcludesABlockedRowImmediately: a blocked decision is a
// terminal fact at the start; no channel will execute it.
func TestRecordStartConcludesABlockedRowImmediately(t *testing.T) {
	db := newLedgerDB(t)
	store := NewToolCallLedgerStore(db)

	start := aStart(model.ToolCallDecisionBlocked)
	start.DenyReason = "role_not_allowed"
	id, err := store.RecordStart(context.Background(), start)
	if err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	rec := loadCall(t, db, id)
	if rec.Status != model.ToolCallStatusBlocked || rec.EndedAt == nil {
		t.Errorf("a blocked row = (%q, ended=%v), want (blocked, set)", rec.Status, rec.EndedAt)
	}
}

// TestRecordEndRefusesAnUnknownRow: a conclusion with no start is an error
// rather than a silent no-op — a ledger that drops an end reports a call
// as in flight forever.
func TestRecordEndRefusesAnUnknownRow(t *testing.T) {
	store := NewToolCallLedgerStore(newLedgerDB(t))
	err := store.RecordEnd(context.Background(), bizpigruntime.ToolCallEnd{
		ID: "no-such-row", Status: model.ToolCallStatusAdmitted, EndedAt: time.Now(),
	})
	if err == nil {
		t.Fatal("RecordEnd for an unknown id returned nil")
	}
}

// TestRecordStartRejectsAnInconsistentRowBeforeStoring: the store validates
// with the model's rules, so an admitted-with-blocked-decision row never
// reaches the table.
func TestRecordStartRejectsAnInconsistentRowBeforeStoring(t *testing.T) {
	db := newLedgerDB(t)
	store := NewToolCallLedgerStore(db)
	// A blocked decision without a reason is inconsistent by the model's rule.
	start := aStart(model.ToolCallDecisionBlocked)
	if _, err := store.RecordStart(context.Background(), start); err == nil {
		t.Fatal("an inconsistent row was stored")
	}
	var n int64
	_ = db.Model(&model.ToolCallRecord{}).Count(&n).Error
	if n != 0 {
		t.Errorf("rows = %d after a rejected start, want 0", n)
	}
}
