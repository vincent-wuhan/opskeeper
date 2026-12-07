// ledger_completer.go assembles the usage-ledger Completer for the
// ai-observability change (tasks 1.2/1.3 wiring). Split from main.go so the
// flag logic, the sink adapter and the Completer construction sit in one
// readable place — main.go's model-plane section stays a one-line call.
package main

import (
	"context"
	"log/slog"

	pigmodel "github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagewriter"
	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	"github.com/vincent-wuhan/opskeeper/core/manager/observability/otelgenai"
	"github.com/vincent-wuhan/opskeeper/core/domains/biz/setting"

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
// choice as the dump hook's transport — turning capture ON after a boot
// with it off needs a restart, while turning it OFF takes effect on the
// next call (the decorator still runs, the flag-on writer keeps queueing,
// and the Capture site re-checks nothing because the writer was built
// enabled; the restart asymmetry is the price of a default path that
// never allocates).
func newLedgerCompleter(
	registry pigmodel.Completer,
	db *gorm.DB,
	settingSvc *setting.Service,
	rootCtx context.Context,
	log *slog.Logger,
) pigmodel.Completer {
	if !settingSvc.AgentUsageLedgerEnabled(rootCtx) {
		return otelgenai.NewClient(registry)
	}
	writer := usagewriter.New(manageraiopsdata.NewUsageRepo(db), usagewriter.Config{Enabled: true}, log.With(slog.String("comp", "usage-ledger")))
	// Close is deferred by the caller that owns the process lifetime;
	// main.go registers it next to the model registry's own Close.
	go func() {
		<-rootCtx.Done()
		writer.Close()
	}()
	log.Info("llm: usage ledger capture armed (admin flag on); rows persist to ai_usage_records with batched flush")
	return otelgenai.NewClientWithLedger(registry, newLedgerSink(writer), "chat")
}
