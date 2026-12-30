// ledger_retention_wiring.go drives the usage-ledger retention sweep
// (ai-observability 8.3): hourly, archive complete UTC days older than the
// retention window into ai_usage_daily and delete them from
// ai_usage_records. Mirrors the ai_call_dumps sweeper: one pass at boot,
// then a ticker, failures log and the next tick retries.
package main

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"time"

	gdatabase "gorm.io/gorm"

	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
)

// DefaultUsageRetentionDays is the hot-data retention window when
// OPSKEEPER_AI_USAGE_RETENTION_DAYS is unset. 90 days: the Open Question
// asked 30 or 90 — 90 keeps a quarter of trend in the per-attempt table
// while the archive keeps the daily rollup forever.
const DefaultUsageRetentionDays = 90

// usageRetentionDays reads OPSKEEPER_AI_USAGE_RETENTION_DAYS. A value
// <= 0 disables the sweep (retention off: keep every row), which is an
// explicit operator choice — unset means the default.
func usageRetentionDays() int {
	if v := os.Getenv("OPSKEEPER_AI_USAGE_RETENTION_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return DefaultUsageRetentionDays
}

// startUsageRetentionLoop runs one sweep at boot and then hourly until
// ctx is done. A disabled retention (days <= 0) leaves the loop out.
func startUsageRetentionLoop(ctx context.Context, db *gdatabase.DB, log *slog.Logger) {
	if db == nil {
		return
	}
	days := usageRetentionDays()
	if days <= 0 {
		log.Info("ai usage ledger retention disabled (OPSKEEPER_AI_USAGE_RETENTION_DAYS<=0)")
		return
	}
	repo := manageraiopsdata.NewUsageRecordRepo(db)
	log = log.With(slog.String("comp", "ai-usage-retention"))
	sweep := func() {
		cutoff := time.Now().UTC().AddDate(0, 0, -days)
		out, err := repo.RollupAndPrune(ctx, cutoff)
		if err != nil {
			log.Warn("ai usage ledger retention sweep failed", slog.Any("err", err))
			return
		}
		if out.Days > 0 || out.RowsDeleted > 0 {
			log.Info("ai usage ledger retention sweep",
				slog.Int("days_archived", out.Days),
				slog.Int64("rows_deleted", out.RowsDeleted),
				slog.Int("retention_days", days))
		}
	}
	go func() {
		sweep()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				sweep()
			}
		}
	}()
}
