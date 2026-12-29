// ledger_completer.go assembles the usage-ledger Completer for the
// ai-observability change (tasks 1.2/1.3 wiring). Split from main.go so the
// flag logic, the sink adapter and the Completer construction sit in one
// readable place — main.go's model-plane section stays a one-line call.
package main

import (
	"context"
	"log/slog"

	pigmodel "github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"

	"github.com/vincent-wuhan/opskeeper/core/domains/biz/setting"
	"github.com/vincent-wuhan/opskeeper/core/floor/prom"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagereport"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagewriter"
	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/manager/observability/otelgenai"
	"github.com/vincent-wuhan/opskeeper/core/ports"

	"gorm.io/gorm"
)

// newLedgerCompleter wraps the model registry with the ai-observability
// ledger when the admin flag is on at boot. Flag off (the default) builds
// the plain decorator — byte-identical to pre-ledger builds. The sink
// adapter (ledgerSink) translates otelgenai's LedgerRecord onto the
// persisted row shape; see ledger_sink_adapter.go.
//
// Why the flag is read at boot: the queue is the feature. A boot with the
// flag off must not grow a buffered writer it never drains, so — same
// choice as the dump hook's transport — the flag is read once, here, and
// the Capture site never re-reads it: turning capture ON **or OFF** after
// a boot takes effect only after a restart. (An earlier version of this
// comment claimed OFF took effect on the next call; nothing re-checks the
// setting per call, so that was wrong.) The price of a default path that
// never allocates. The console switch says the same thing in its own
// wording ("takes effect after a restart").
// newLedgerCompleter 返回装饰过的 Completer，以及同一个账本写入器上的
// 用量观测器（ai-observability B 组）。
//
// 观测器第二个返回的原因是 chat 的模型调用不从 Completer 走：chat kernel
// 直接调 provider，只有它自己的结算点知道这次调用花了多少。它经
// ports.UsageObserver 报出来，装配根把观测器接到 kernel 的 Deps 上。两者
// 共用同一个 usagewriter.Writer，所以 chat 的行和 investigator / loop 的行
// 落在同一张表、同一套批量与失败计数里。
//
// 开关关闭时两者都是"不接线"的形态：Completer 不带账本，观测器为 nil
// （kernel 不观测）。同一行的开关同时管住两条路径。
func newLedgerCompleter(
	registry pigmodel.Completer,
	db *gorm.DB,
	settingSvc *setting.Service,
	rootCtx context.Context,
	log *slog.Logger,
) (pigmodel.Completer, ports.UsageObserver, *usagereport.Usecase) {
	if !settingSvc.AgentUsageLedgerEnabled(rootCtx) {
		return otelgenai.NewClient(registry), nil, nil
	}
	// Cost slice (ai-observability 4.2): the writer prices each row at
	// flush time against the table in effect at the row's own TS — the
	// D4 "priced at write time, revisions never rewrite history" rule.
	// The resolver caches the whole table (TTL 0 = 30s default): pricing
	// runs on the flush goroutine, and a per-row DB read there would make
	// price lookup the ledger's bottleneck. Trade-off — a price edit is
	// visible to computation at most 30s late — is recorded in
	// usagepricing/cached.go.
	// Pricer failure never drops a row (usagewriter.price: warn + NULL).
	writer := usagewriter.New(manageraiopsdata.NewUsageRepo(db), usagewriter.Config{
		Enabled: true,
		Pricer:  manageraiopsdata.NewUsagePricer(db, 0, log.With(slog.String("comp", "usage-pricing"))),
		// Ledger write also feeds the in-memory metric families
		// (ai-observability D8 / task 8.1). Labels stay on the whitelist —
		// provider, model, source, consumer, status — never session/user.
		Metrics: func(r *aiopsmodel.UsageRecord) {
			model := r.ModelServed
			if model == "" {
				model = r.ModelRequested
			}
			prom.ObserveAIUsage(r.ProviderID, model, r.Source, r.ConsumerKey, r.Status,
				r.InputTokens, r.OutputTokens, r.TotalMs)
			// Cost snapshot: reported preferred, computed fallback (D4).
			cost := 0.0
			if r.CostReportedUSD != nil {
				cost = *r.CostReportedUSD
			} else if r.CostComputedUSD != nil {
				cost = *r.CostComputedUSD
			}
			prom.ObserveAICost(r.ProviderID, model, r.Source, r.ConsumerKey, r.Status, cost)
		},
	}, log.With(slog.String("comp", "usage-ledger")))
	// Close is deferred by the caller that owns the process lifetime;
	// main.go registers it next to the model registry's own Close.
	go func() {
		<-rootCtx.Done()
		writer.Close()
	}()
	log.Info("llm: usage ledger capture armed (admin flag on); rows persist to ai_usage_records with batched flush")
	// The gateway writes through the same writer (ai-observability 5.2):
	// one queue, one flush path, one pricing snapshot.
	return otelgenai.NewClientWithLedger(registry, newLedgerSink(writer), "chat"), newUsageObserver(writer), usagereport.NewUsecase(writer)
}
