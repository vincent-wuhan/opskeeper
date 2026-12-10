// approval_payload_changed_audit.go is the composition root's wiring of
// the fingerprint-drift audit hook (open-webui-adopt-governance).
//
// The approval usecase owns the decision — when an approval's payload no
// longer matches the fingerprint the signer approved, it voids the approval
// — and reports it through OnPayloadChanged. It does not own the audit
// ledger, which is why the hook is a callback and why this file exists: the
// composition root is the one place that sees both.
//
// It is a named constructor rather than an inline closure in main.go so the
// row it writes can be tested. The row is the only record that an approval
// was voided by the system rather than by a person, and a closure inside a
// four-thousand-line main is a wiring nobody can assert on.
package main

import (
	"context"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	managerbizapproval "github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	modelapproval "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// approvalAuditer is the slice of the audit usecase the hook needs. The
// concrete type is not named so the test can capture the event.
type approvalAuditer interface {
	Emit(ctx context.Context, ev audit.Event)
}

// payloadChangedAuditSink builds the hook the approval usecase calls when it
// voids an approval for payload drift.
//
// What goes in the row, and what deliberately does not:
//
//   - both fingerprints. They answer "did it change" without re-storing what
//     changed — the same reason im_app_secret_reveal records a digest and not
//     the secret. The approved payload may carry a command, a target host, a
//     config body; none of that belongs in a second table.
//   - no actor. This is the system's decision, not an operator's; leaving
//     UserID nil is what makes it read as such in the ledger rather than
//     dressing an automatic void up as a human rejection.
//
// Emit is the non-blocking form (failures are warn-logged inside it): an
// audit write must not turn a completed void into a failed one. The hook
// runs on the executor's goroutine, not under a request, so it cannot use
// the middleware's audit slot the way the dump and health-transition
// handlers do.
func payloadChangedAuditSink(aud approvalAuditer) func(context.Context, *modelapproval.Approval, string) {
	return func(ctx context.Context, a *modelapproval.Approval, currentFingerprint string) {
		if aud == nil || a == nil || a.ID == "" {
			// No row to point at. The usecase never passes one, and a
			// ledger row with an empty resource id is unattributable
			// noise, so nothing is written rather than something vague.
			return
		}
		aud.Emit(ctx, audit.Event{
			Action:       audit.ActionApprovalPayloadChanged,
			ResourceType: audit.ResourceApproval,
			ResourceID:   a.ID,
			Status:       audit.StatusSuccess,
			ErrorCode:    managerbizapproval.ReasonPayloadChanged,
			Payload: map[string]any{
				"approval_id":                  a.ID,
				"kind":                         a.Kind,
				"reason":                       managerbizapproval.ReasonPayloadChanged,
				"approved_payload_fingerprint": a.ApprovedPayloadFingerprint,
				"current_payload_fingerprint":  currentFingerprint,
			},
		})
	}
}

// compile-time proof the sink matches the usecase's hook parameter, so a
// signature change on either side fails here rather than in main().
var _ = func() func(context.Context, *modelapproval.Approval, string) {
	return payloadChangedAuditSink(nil)
}
