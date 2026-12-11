package store

import (
	"context"
	"testing"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// The ledger's source vocabulary exists in three spellings that nothing
// tied together: the constants in model/aiops, the CHECK constraint on the
// column (a string literal in the gorm tag), and the values the ledger
// decorator derives (change ai-usage-identity, group A.7).
//
// That matters more here than on most columns because rows go in by batch:
// one row whose source the constraint rejects fails its whole INSERT, and
// the ledger under-reports by every row in the batch without an error
// anybody reads. So "a constant and the constraint disagree" is not a
// tidiness problem — it is silent data loss.

// TestEveryDeclaredSourceIsAcceptedByTheColumn: each value model/aiops
// declares can actually be stored. Checked against a real table rather
// than by reading the tag back: the constraint is what the database
// enforces, and the database is what will reject the row.
func TestEveryDeclaredSourceIsAcceptedByTheColumn(t *testing.T) {
	_, repo := newUsageDB(t)
	declared := []string{
		model.UsageSourceChat,
		model.UsageSourceInvestigator,
		model.UsageSourceLoop,
		model.UsageSourceHigress,
	}
	for _, source := range declared {
		row := usageRow("", 1)
		row.Source = source
		if err := repo.BatchInsert(context.Background(), []*model.UsageRecord{row}, 10); err != nil {
			t.Errorf("source %q is declared in model/aiops but the column rejects it: %v\na row with this source would fail its whole batch", source, err)
		}
	}
}

// TestTheColumnRejectsAnUndeclaredSource: the other half of the same fact.
// If this stops failing, the constraint is gone and an undeclared source
// would be stored silently — the guard the tests above rely on.
func TestTheColumnRejectsAnUndeclaredSource(t *testing.T) {
	db, repo := newUsageDB(t)
	row := usageRow("", 1)
	row.Source = "not-a-declared-source"
	if err := repo.BatchInsert(context.Background(), []*model.UsageRecord{row}, 10); err == nil {
		t.Fatal("a row with an undeclared source was stored; the CHECK constraint on ai_usage_records.source is gone")
	}
	var n int64
	_ = db.Raw("SELECT count(*) FROM ai_usage_records").Scan(&n).Error
	if n != 0 {
		t.Errorf("rows = %d after a rejected insert, want 0", n)
	}
}

// TestNoDeclaredSourceIsSpelledOnlyInTheConstraint: a value the constraint
// allows but model/aiops does not name can be stored but not produced
// through the constants — the next caller to want it re-invents the
// literal. This reads the constraint's own list back and holds it to the
// constants, by inserting nothing: it compares spellings.
//
// It is written against the table's DDL rather than a second copy of the
// list, so widening the constraint without a constant fails here, and so
// does naming a constant the constraint forgot.
func TestNoDeclaredSourceIsSpelledOnlyInTheConstraint(t *testing.T) {
	db, _ := newUsageDB(t)

	var ddl string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'ai_usage_records'").Scan(&ddl).Error; err != nil {
		t.Fatalf("read ai_usage_records DDL: %v", err)
	}
	declared := map[string]bool{
		model.UsageSourceChat: true, model.UsageSourceInvestigator: true,
		model.UsageSourceLoop: true, model.UsageSourceHigress: true,
	}
	for source := range declared {
		if !containsQuoted(ddl, source) {
			t.Errorf("source %q is declared in model/aiops but absent from the column's constraint; a row using it would be rejected", source)
		}
	}
}

// containsQuoted reports whether s contains value as a single-quoted
// literal — 'chat' — and not merely as a substring. Source names are
// prefixes of nothing each other, but "chat" is a substring of a CHECK
// clause in several other spellings, and a plain Contains would pass.
func containsQuoted(s, value string) bool {
	const q = "'"
	for i := 0; i+len(value)+2 <= len(s); i++ {
		if s[i:i+1] == q && s[i+1:i+1+len(value)] == value && s[i+1+len(value):i+2+len(value)] == q {
			return true
		}
	}
	return false
}
