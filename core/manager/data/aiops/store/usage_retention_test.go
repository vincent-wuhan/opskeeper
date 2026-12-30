package store

import (
	"context"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

func retentionRow(ts time.Time, provider, modelName, source, status string, in, out int64) *model.UsageRecord {
	cost := 0.25
	r := &model.UsageRecord{
		TS:              ts,
		Source:          source,
		SessionID:       "s1",
		ProviderID:      provider,
		ModelRequested:  modelName,
		ModelServed:     modelName,
		InputTokens:     in,
		OutputTokens:    out,
		CostReportedUSD: &cost,
		Status:          status,
	}
	return r
}

// TestRollupAndPruneArchivesCompleteDays — rows on days before the cutoff
// are folded into ai_usage_daily (by day × provider × model × source ×
// status) and deleted from the hot table; rows on/after the cutoff stay.
func TestRollupAndPruneArchivesCompleteDays(t *testing.T) {
	db, repo := newUsageDB(t)
	ctx := context.Background()
	day1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	rows := []*model.UsageRecord{
		retentionRow(day1, "openai", "gpt-4o", "chat", model.UsageStatusOK, 100, 50),
		retentionRow(day1.Add(time.Hour), "openai", "gpt-4o", "chat", model.UsageStatusOK, 10, 5),
		retentionRow(day1.Add(2*time.Hour), "openai", "gpt-4o", "chat", model.UsageStatusError, 0, 0),
		retentionRow(day2, "anthropic", "claude", "investigator", model.UsageStatusOK, 7, 3),
		retentionRow(recent, "openai", "gpt-4o", "chat", model.UsageStatusOK, 1, 1),
	}
	if err := repo.BatchInsert(ctx, rows, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	cutoff := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	out, err := repo.RollupAndPrune(ctx, cutoff)
	if err != nil {
		t.Fatalf("RollupAndPrune: %v", err)
	}
	if out.Days != 2 || out.RowsDeleted != 4 {
		t.Errorf("rollup = %+v, want 2 days / 4 rows deleted", out)
	}
	// Archive rows.
	var dailies []model.UsageDaily
	if err := db.Order("day, provider_id, status").Find(&dailies).Error; err != nil {
		t.Fatalf("list daily: %v", err)
	}
	byKey := map[string]model.UsageDaily{}
	for _, d := range dailies {
		byKey[d.Day+"/"+d.ProviderID+"/"+d.Status] = d
	}
	ok := byKey["2026-12-01/openai/ok"]
	if ok.Requests != 2 || ok.Errors != 0 || ok.InputTokens != 110 || ok.OutputTokens != 55 || ok.CostUSD != 0.5 {
		t.Errorf("day1 ok bucket = %+v", ok)
	}
	errBucket := byKey["2026-12-01/openai/error"]
	if errBucket.Requests != 1 || errBucket.Errors != 1 {
		t.Errorf("day1 error bucket = %+v", errBucket)
	}
	if _, has := byKey["2026-12-02/anthropic/ok"]; !has {
		t.Errorf("day2 anthropic bucket missing: %+v", byKey)
	}
	// Hot rows: only the recent one stays.
	var n int64
	db.Model(&model.UsageRecord{}).Count(&n)
	if n != 1 {
		t.Errorf("hot rows after prune = %d, want 1", n)
	}
	// Idempotent: a second run with the same cutoff does nothing.
	out2, err := repo.RollupAndPrune(ctx, cutoff)
	if err != nil {
		t.Fatalf("second RollupAndPrune: %v", err)
	}
	if out2.Days != 0 || out2.RowsDeleted != 0 {
		t.Errorf("second run = %+v, want no-op", out2)
	}
	var n2 int64
	db.Model(&model.UsageDaily{}).Count(&n2)
	if n2 != int64(len(dailies)) {
		t.Errorf("daily rows after re-run = %d, want %d", n2, len(dailies))
	}
}

// TestRollupAndPruneKeepsPartialDay — a day that ends at or after the
// cutoff is a partial day inside the hot window; it must be left alone.
func TestRollupAndPruneKeepsPartialDay(t *testing.T) {
	db, repo := newUsageDB(t)
	ctx := context.Background()
	day := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := repo.BatchInsert(ctx, []*model.UsageRecord{
		retentionRow(day, "openai", "gpt-4o", "chat", model.UsageStatusOK, 1, 1),
	}, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	// Cutoff is noon on the same day: the day is not complete before it.
	out, err := repo.RollupAndPrune(ctx, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("RollupAndPrune: %v", err)
	}
	if out.Days != 0 || out.RowsDeleted != 0 {
		t.Errorf("partial day rolled up: %+v", out)
	}
	var n int64
	db.Model(&model.UsageRecord{}).Count(&n)
	if n != 1 {
		t.Errorf("hot rows = %d, want 1 (kept)", n)
	}
}
