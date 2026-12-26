// cost_anomaly_wiring.go wires the AI cost-anomaly detector loop
// (ai-observability 4.6). The detector itself owns no goroutine (see the
// usageanomaly package doc) — the loop lives here in main's scope, next
// to the budget loop it mirrors: same alert closure (alertUC), same
// "warn and keep ticking" error policy.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	gdatabase "gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/floor/config"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usageanomaly"
	managerbizalert "github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
)

// costAnomalyEvalInterval resolves the detector tick. Default 1h: the
// detector compares rolling 24h windows against a 7-day daily baseline,
// so a finer tick buys nothing but a hotter query.
func costAnomalyEvalInterval(cfg *config.Config) time.Duration {
	if v := os.Getenv("OPSKEEPER_AI_COST_ANOMALY_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return time.Hour
}

// startCostAnomalyLoop builds the detector over the shared usage repo and
// starts its ticker on ctx. Returns the usecase (a nil db yields nil — the
// loop is simply not started). The first pass runs immediately, like the
// budget loop: a restart should not wait a whole hour to notice a spike.
func startCostAnomalyLoop(ctx context.Context, db *gdatabase.DB, alerts *managerbizalert.Usecase, cfg *config.Config, log *slog.Logger) *usageanomaly.Usecase {
	if db == nil {
		return nil
	}
	log = log.With(slog.String("comp", "ai-cost-anomaly"))
	u := usageanomaly.NewUsecase(manageraiopsdata.NewUsageRecordRepo(db), usageanomaly.Config{}, log)
	if alerts != nil {
		u.SetAlertRecorder(alerts)
	}
	interval := costAnomalyEvalInterval(cfg)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			if _, err := u.EvaluateOnce(ctx, time.Now().UTC()); err != nil {
				log.Warn("ai cost anomaly evaluation failed", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return u
}
