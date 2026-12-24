// usage_observer_adapter.go bridges the chat kernel's usage observation port
// (ai-observability group B) onto the same ledger writer every other model
// caller goes through.
//
// The kernel reports what one settled model call cost through ports.UsageObserver
// (pigagent Deps.Observe); the decorator writes rows through usagewriter.Writer
// from the Completer path. Chat was the one model caller that reached neither —
// the chat kernel calls the provider directly and does not pass through the
// decorator, so the largest source of model spend in the deployment was the one
// path the ledger could not see. This adapter is the second half of closing that.
//
// It lives at the composition root for the same reason ledger_sink_adapter.go
// does: the two type families it spans (pigagent's ports.ModelCallUsage and
// usagewriter's *model.UsageRecord) are each pinned to their own dependency lane
// and the composition root is the one place both are already visible.
//
// Identity (D3): the row's identity chain is read off the turn ctx the
// observation arrives on — the kernel forwards the ctx chatruntime stamped with
// stampUsageIdentity. An absent identity reads as "unattributed", never a guess;
// that is the ledger's own convention, and chat arriving as unattributed would
// make the coverage ratio (the thing that says "which caller forgot to stamp")
// readable rather than hidden.
//
// The fields the kernel cannot know are left empty on purpose: a chat model call
// has no route id (that is the HTTP request's), no span (no OTel span wraps the
// kernel's provider call), and no key fingerprint (the stream options carry the
// key, and the kernel does not read them). Zero values are honest here; guessing
// them would be the worse lie.
package main

import (
	"context"
	"strings"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagewriter"
	"github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/manager/observability/otelgenai"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
	"github.com/vincent-wuhan/opskeeper/core/ports"
)

// usageObserver adapts ports.UsageObserver onto the ledger writer.
type usageObserver struct {
	writer *usagewriter.Writer
}

// newUsageObserver wraps the writer the ledger completer already shares. A nil
// writer yields nil, which leaves the kernel's Observe unset: the kernel runs
// exactly as pre-observation builds did. The ledger flag is the same one that
// arms the completer's decorator, so chat and the other paths arm together.
func newUsageObserver(w *usagewriter.Writer) ports.UsageObserver {
	if w == nil {
		return nil
	}
	return &usageObserver{writer: w}
}

// Observe writes one ledger row for one settled chat model call.
//
// The error is swallowed by the kernel before it matters here (the provider has
// already been paid), but returning it keeps this an honest implementation of
// the port; the writer itself counts what it dropped.
func (o *usageObserver) Observe(ctx context.Context, sessionID string, usage ports.ModelCallUsage) error {
	if o == nil || o.writer == nil {
		return nil
	}
	row := &aiops.UsageRecord{
		TS:             time.Now().UTC(),
		Attempt:        0,
		Source:         aiops.UsageSourceChat,
		SessionID:      sessionID,
		ProviderID:     usage.ProviderID,
		ModelRequested: usage.ModelRequested,
		ModelServed:    usage.ModelServed,
		InputTokens:    int64(usage.InputTokens),
		OutputTokens:   int64(usage.OutputTokens),
		Status:         aiops.UsageStatusOK,
		AgentRole:      "",
	}
	if sessionID == "" {
		// The kernel passes the turn's session; an empty one means nobody
		// stamped it, and the ledger's own convention for that is the
		// unattributed bucket — the coverage metric counts it.
		row.SessionID = otelgenai.LedgerSessionUnattributed
	}

	// Cache segments are pointers on the ledger because "provider did not
	// report" and "provider reported zero" price differently (D4). The
	// kernel's value type cannot say "absent"; a zero segment from chat is
	// therefore recorded as zero, which is the honest reading of a kernel
	// that did observe the call it is reporting on.
	if usage.CacheReadTokens != 0 {
		v := int64(usage.CacheReadTokens)
		row.CacheReadTokens = &v
	}
	if usage.CacheWriteTokens != 0 {
		v := int64(usage.CacheWriteTokens)
		row.CacheWriteTokens = &v
	}
	if usage.CostUSD != 0 {
		v := usage.CostUSD
		row.CostReportedUSD = &v
	}
	if usage.TotalMs != ports.Unobserved {
		v := usage.TotalMs
		row.TotalMs = &v
	}
	if usage.TTFTMs != ports.Unobserved {
		v := usage.TTFTMs
		row.TTFTMs = &v
	}
	if usage.Failed {
		row.Status = aiops.UsageStatusError
		// The row has no error-message column: the class is the whole record
		// of why it failed, which is why the class is worth deriving carefully
		// (see classifyChatError). The message itself is not persisted.
		row.ErrorClass = classifyChatError(usage.ErrorMessage)
	}

	// The identity chain the adapter is named for. Read off ctx and nowhere
	// else; an absent chain reads as the zero values the row already holds.
	if id := domain.UsageIdentityFromContext(ctx); !id.IsZero() {
		if id.SessionID != "" {
			row.SessionID = id.SessionID
		}
		row.TaskID = id.TaskID
		row.IncidentID = id.IncidentID
		row.UserID = id.UserID
		row.AgentRole = id.AgentRole
	}
	o.writer.Capture(ctx, row)
	return nil
}

// classifyChatError maps the reply's error text onto the ledger's closed
// five-way error class (pigmodel.ErrorClass*). The reply carries no HTTP
// status as a field, but PiG writes it into the text ("anthropic: HTTP 403: …"),
// so the status is parsed back out and fed to the same classifier the decorator
// uses (ClassifyUpstreamError). Without it every chat failure would land on
// upstream_error, and the error-class breakdown would say chat only ever saw
// generic failures.
func classifyChatError(message string) string {
	if message == "" {
		return ""
	}
	return pigmodel.ClassifyUpstreamError(httpStatusIn(message), message)
}

// httpStatusIn pulls the first plausible HTTP status out of a provider error
// text. PiG writes "anthropic: HTTP 403: forbidden: …" and "HTTP 429: …";
// the number after "HTTP " is the status. Anything else yields 0, which the
// classifier treats as "no status" and classifies by the text alone.
func httpStatusIn(message string) int {
	const marker = "HTTP "
	i := strings.Index(message, marker)
	if i < 0 {
		return 0
	}
	rest := message[i+len(marker):]
	n := 0
	for j := 0; j < len(rest) && j < 3 && rest[j] >= '0' && rest[j] <= '9'; j++ {
		n = n*10 + int(rest[j]-'0')
	}
	if n >= 100 && n <= 599 {
		return n
	}
	return 0
}

// Compile-time proof the adapter satisfies the kernel's port.
var _ ports.UsageObserver = (*usageObserver)(nil)
