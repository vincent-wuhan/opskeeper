// ledger_sink_adapter.go bridges the two type families the ai-observability
// ledger spans (PR 波次B integration): otelgenai's LedgerRecord — the shape
// the Completer decorator observes at the span boundary, defined in
// core/manager/observability — and usagewriter's *model.UsageRecord, the
// persisted row. The bridge lives here rather than on either side because
// modulecheck pins each side to its own dependency lane (observability may
// not reach manager/model; usagewriter may not reach otelgenai), and the
// composition root is the one place both are already visible.
package main

import (
	"context"
	"time"

	basetool "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/basetool"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagewriter"
	"github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/manager/observability/otelgenai"
)

// ledgerSink adapts otelgenai.LedgerSink onto usagewriter.Writer. The Writer
// owns queueing and flush policy; the adapter only translates field-by-field,
// with no policy of its own.
type ledgerSink struct {
	writer *usagewriter.Writer
}

var _ otelgenai.LedgerSink = (*ledgerSink)(nil)

func newLedgerSink(w *usagewriter.Writer) otelgenai.LedgerSink {
	return &ledgerSink{writer: w}
}

// Capture translates one observed LedgerRecord into a persisted row and
// hands it to the writer's queue. Nil records are dropped silently — the
// decorator never produces one, but the adapter is also the boundary a
// future second producer (higress, 3.3) would arrive through, and a nil
// there should not panic the streaming goroutine.
func (s *ledgerSink) Capture(ctx context.Context, rec *otelgenai.LedgerRecord) {
	if s == nil || s.writer == nil || rec == nil {
		return
	}
	s.writer.Capture(ctx, usageRecordOf(rec))
}

func usageRecordOf(rec *otelgenai.LedgerRecord) *aiops.UsageRecord {
	row := &aiops.UsageRecord{
		TS:              time.Now().UTC(),
		RouteID:         rec.RouteID,
		Attempt:         rec.Attempt,
		Source:          rec.Source,
		SessionID:       rec.SessionID,
		TaskID:          rec.TaskID,
		IncidentID:      rec.IncidentID,
		UserID:          rec.UserID,
		AgentRole:       rec.AgentRole,
		ProviderID:      rec.ProviderID,
		KeyFingerprint:  rec.KeyFingerprint,
		ModelRequested:  rec.ModelRequested,
		ModelServed:     rec.ModelServed,
		ModelUpstream:   rec.ModelUpstream,
		InputTokens:     rec.InputTokens,
		OutputTokens:    rec.OutputTokens,
		CacheReadTokens: rec.CacheReadTokens,
		CacheWriteTokens: rec.CacheWriteTokens,
		ReasoningTokens: rec.ReasoningTokens,
		TotalMs:         rec.TotalMs,
		TTFTMs:          rec.TTFTMs,
		CostReportedUSD: rec.CostReportedUSD,
		Status:          rec.Status,
		ErrorClass:      rec.ErrorClass,
		RetryAfterMs:    rec.RetryAfterMs,
		Incomplete:      rec.Incomplete,
		SpanID:          rec.SpanID,
	}
	// Identity is stamped by the caller-side ctx propagation (D3); when
	// nothing was stamped the decorator already wrote "unattributed" into
	// SessionID — the adapter passes it through verbatim so the coverage
	// ratio counts it the way the design defines.
	if rec.ModelUpstream == "" {
		row.ModelUpstream = rec.ModelServed
	}
	return row
}

// compile-time guard that the identity helper set is still the one the
// decorator reads (they share the ctx keys via core/domain).
var _ = basetool.WithUsageIdentity
