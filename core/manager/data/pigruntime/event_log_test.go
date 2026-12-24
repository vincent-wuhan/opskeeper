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
)

// The append-only runtime event stream (pig-runtime-adapter 6.2 / D 组).
//
// Registration, heartbeats, progress, cancellation and terminals are
// facts about a runtime's execution that today land in derived rows
// (runtimemgmt_runtimes, runtimemgmt_task_results) but nowhere in order
// and nowhere append-only: the registration row is upserted over, the
// terminal result is a single row, and progress is dropped entirely.
// 6.2 asks for the stream itself — registration, capability, drift,
// tool-call, cancellation, rollback and terminal events with
// incident/task/trace correlation, append-only.
//
// The shape follows loop_event_log's actual practice (not its SQL
// reference file): append-only is held by the repo offering no
// Update/Delete, a unique idempotency key, and a reviewer-facing SQL
// file with the triggers for DBA review. The events are the same
// LifecycleEvents the sink already normalizes — the stream is written
// at the same entry point, one row per event, in event order.

func newEventDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: glog.Default.LogMode(glog.Silent)})
	if err != nil {
		t.Fatalf("sqlite: %v", err)
	}
	if err := MigrateRuntimeEventTable(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func ev(seq int64, typ bizpigruntime.LifecycleEventType, at time.Time) bizpigruntime.LifecycleEvent {
	return bizpigruntime.LifecycleEvent{
		Sequence:   seq,
		RuntimeID:  "runtime-pig-1",
		TenantID:   "tenant-1",
		TaskID:     "task-1",
		Type:       typ,
		OccurredAt: at,
	}
}

// One event, one row, in the order applied.
func TestEveryEventLandsAsARowInOrder(t *testing.T) {
	store := NewRuntimeEventStore(newEventDB(t))
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	done := ev(4, bizpigruntime.LifecycleEventFailed, at.Add(3*time.Minute))
	done.Terminal = &bizpigruntime.TerminalResult{
		State: bizpigruntime.TerminalFailed, FailureReason: "rate limited",
		Sanitized: true, CompletedAt: at.Add(3 * time.Minute),
	}
	events := []bizpigruntime.LifecycleEvent{
		ev(1, bizpigruntime.LifecycleEventRegistered, at),
		ev(2, bizpigruntime.LifecycleEventHeartbeat, at.Add(time.Minute)),
		ev(3, bizpigruntime.LifecycleEventProgress, at.Add(2*time.Minute)),
		done,
	}
	for _, e := range events {
		if _, err := store.Append(context.Background(), e, "run-1"); err != nil {
			t.Fatalf("Append(%d): %v", e.Sequence, err)
		}
	}
	rows, err := store.List(context.Background(), "runtime-pig-1", 100)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != len(events) {
		t.Fatalf("rows = %d, want %d — the stream is the events, none dropped", len(rows), len(events))
	}
	for i, e := range events {
		if rows[i].Sequence != e.Sequence || rows[i].EventType != string(e.Type) {
			t.Errorf("row %d = (seq %d, %q), want (seq %d, %q)", i, rows[i].Sequence, rows[i].EventType, e.Sequence, e.Type)
		}
	}
}

// The idempotency key: the same (run, sequence) appended twice lands
// once — the consumer loop's retry after a write error must not fork
// the stream.
func TestReplayOfTheSameEventLandsOnce(t *testing.T) {
	store := NewRuntimeEventStore(newEventDB(t))
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	e := ev(1, bizpigruntime.LifecycleEventRegistered, at)
	for i := 0; i < 3; i++ {
		if _, err := store.Append(context.Background(), e, "run-1"); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	rows, _ := store.List(context.Background(), "runtime-pig-1", 100)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1: a retried write forked the stream", len(rows))
	}
}

// Progress events are dropped by the derived-row writer and were never
// visible anywhere; in the stream they are first-class rows with their
// detail text (PiG's refusal reasons, stop reasons, error messages).
func TestProgressEventsCarryTheirDetail(t *testing.T) {
	store := NewRuntimeEventStore(newEventDB(t))
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	e := ev(3, bizpigruntime.LifecycleEventProgress, at)
	e.Detail = "pig turn error: HTTP 429: rate limit exceeded"
	if _, err := store.Append(context.Background(), e, "run-1"); err != nil {
		t.Fatalf("Append: %v", err)
	}
	rows, _ := store.List(context.Background(), "runtime-pig-1", 100)
	if len(rows) != 1 || rows[0].Detail != e.Detail {
		t.Fatalf("row = %+v, want the progress detail preserved", rows)
	}
}

// The terminal row carries the terminal facts the derived row holds —
// state, sanitized, failure reason — so the stream alone can answer
// "what happened to this task".
func TestTerminalEventsCarryTheTerminalFacts(t *testing.T) {
	store := NewRuntimeEventStore(newEventDB(t))
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	e := ev(4, bizpigruntime.LifecycleEventFailed, at)
	e.Terminal = &bizpigruntime.TerminalResult{
		State:         bizpigruntime.TerminalFailed,
		FailureReason: "pig turn error: HTTP 429",
		Sanitized:     true,
		CompletedAt:   at,
	}
	if _, err := store.Append(context.Background(), e, "run-1"); err != nil {
		t.Fatalf("Append: %v", err)
	}
	rows, _ := store.List(context.Background(), "runtime-pig-1", 100)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].TerminalState != "failed" || rows[0].FailureReason != e.Terminal.FailureReason || !rows[0].Sanitized {
		t.Errorf("terminal row = (%q, %q, sanitized=%v), want the terminal facts", rows[0].TerminalState, rows[0].FailureReason, rows[0].Sanitized)
	}
}

// Correlation: the stream answers "this task / this tenant", the two
// axes the design names (incident rides on the task's pinned scope).
func TestEventsAreQueryableByTaskAndTenant(t *testing.T) {
	store := NewRuntimeEventStore(newEventDB(t))
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	other := ev(1, bizpigruntime.LifecycleEventRegistered, at)
	other.TaskID, other.TenantID = "task-2", "tenant-2"
	_, _ = store.Append(context.Background(), other, "run-2")
	_, _ = store.Append(context.Background(), ev(1, bizpigruntime.LifecycleEventRegistered, at), "run-1")

	mine, err := store.ListByTask(context.Background(), "task-1", 10)
	if err != nil {
		t.Fatalf("ListByTask: %v", err)
	}
	if len(mine) != 1 || mine[0].TaskID != "task-1" {
		t.Fatalf("task filter = %d rows, want 1 for task-1", len(mine))
	}
}

// The store offers no Update or Delete: append-only is the repo's
// discipline (the same contract loop_event_log's repo documents — its
// SQL triggers exist only in the reviewer-facing .sql file), held by
// the method set and the unique idempotency key above.

// Health facts ride the row: the stream is the audit of what the
// runtime was seen to be, not only what it did.
func TestHeartbeatEventsCarryHealth(t *testing.T) {
	store := NewRuntimeEventStore(newEventDB(t))
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	e := ev(2, bizpigruntime.LifecycleEventHeartbeat, at)
	e.Health = &bizpigruntime.HealthReport{
		Status:           bizpigruntime.HealthDegraded,
		ActiveExecutions: 2,
		Reason:           "capabilities empty",
	}
	if _, err := store.Append(context.Background(), e, "run-1"); err != nil {
		t.Fatalf("Append: %v", err)
	}
	rows, _ := store.List(context.Background(), "runtime-pig-1", 100)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].HealthStatus != "degraded" || rows[0].HealthReason != "capabilities empty" {
		t.Errorf("health on row = (%q, %q), want the observed health", rows[0].HealthStatus, rows[0].HealthReason)
	}
}

// Capability observations on a registered event persist as the drift
// evidence the design's "capability" events name.
func TestCapabilityObservationsPersistAsJSON(t *testing.T) {
	store := NewRuntimeEventStore(newEventDB(t))
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	e := ev(1, bizpigruntime.LifecycleEventRegistered, at)
	e.Capabilities = []bizpigruntime.CapabilityObservation{{
		RuntimeToolID: "pig.host.status", StableToolID: "opskeeper.host.status",
		Name: "Host Status", Class: bizpigruntime.ToolClassReadOnly, AllowedInScope: true,
	}}
	if _, err := store.Append(context.Background(), e, "run-1"); err != nil {
		t.Fatalf("Append: %v", err)
	}
	rows, _ := store.List(context.Background(), "runtime-pig-1", 100)
	if len(rows) != 1 || !strings.Contains(rows[0].CapabilitiesJSON, "opskeeper.host.status") {
		t.Fatalf("capabilities on row = %q, want the observations persisted", rows[0].CapabilitiesJSON)
	}
}
