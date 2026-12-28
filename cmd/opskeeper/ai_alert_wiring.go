// ai_alert_wiring.go wires the AI-observability alert sources (task 7.1)
// into the existing alert loop: the provider unreachable-sustain source
// and the session failure-rate source. The cost-anomaly source lives in
// cost_anomaly_wiring.go (4.6). Both loops follow the same shape — a pure
// detector in biz/aiops, a ticker here in main's scope, the shared
// alertUC as the recorder — so the one alert loop owns dedupe, notify,
// acknowledge, silence, investigation and recovery.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	gdatabase "gorm.io/gorm"

	managersvcaiops "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"

	"github.com/vincent-wuhan/opskeeper/core/floor/config"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagealert"
	managerbizalert "github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
)

// providerHealthForAlert adapts the aiops service's ProviderHealth report
// onto usagealert.ProviderHealthSource. The report's classification and
// anchor (StateSince) are the single implementation — this loop does not
// re-derive health from raw rows.
type providerHealthForAlert struct {
	svc *managersvcaiops.Service
}

func (a providerHealthForAlert) ProviderHealth(ctx context.Context, now time.Time) ([]usagealert.ProviderHealth, error) {
	if a.svc == nil {
		return nil, nil
	}
	report, err := a.svc.ProviderHealth(ctx, managersvcaiops.ProviderHealthQuery{
		From: now.Add(-time.Hour), To: now, Window: "1h",
	}, nil)
	if err != nil {
		return nil, err
	}
	out := make([]usagealert.ProviderHealth, 0, len(report.Providers))
	for _, p := range report.Providers {
		out = append(out, usagealert.ProviderHealth{
			ProviderID: p.ProviderID, State: p.State, StateSince: p.StateSince,
			Requests: p.Requests, Errors: p.Errors,
		})
	}
	return out, nil
}

// aiAlertInterval resolves the alert-source tick. Default 5m: provider
// patients are measured on sliding windows and the unreachable sustain
// is minutes-scale.
func aiAlertInterval() time.Duration {
	if v := os.Getenv("OPSKEEPER_AI_ALERT_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return 5 * time.Minute
}

// startAIAlertLoops builds the two AI alert sources over the shared
// services and starts one ticker on ctx. The first pass runs immediately,
// like the budget and cost-anomaly loops.
func startAIAlertLoops(ctx context.Context, db *gdatabase.DB, aiopsSvc *managersvcaiops.Service, alerts *managerbizalert.Usecase, cfg *config.Config, log *slog.Logger) *usagealert.Usecase {
	if db == nil {
		return nil
	}
	_ = cfg
	log = log.With(slog.String("comp", "ai-alert-sources"))
	u := usagealert.NewUsecase(
		providerHealthForAlert{svc: aiopsSvc},
		manageraiopsdata.NewUsageRecordRepo(db),
		usagealert.Config{},
		log,
	)
	if alerts != nil {
		u.SetAlertRecorder(alerts)
	}
	interval := aiAlertInterval()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			now := time.Now().UTC()
			if _, err := u.EvaluateProviderHealth(ctx, now); err != nil {
				log.Warn("ai provider health alert evaluation failed", "err", err)
			}
			if _, err := u.EvaluateSessionFailure(ctx, now); err != nil {
				log.Warn("ai session failure alert evaluation failed", "err", err)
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
