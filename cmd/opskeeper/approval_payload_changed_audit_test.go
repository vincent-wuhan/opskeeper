package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	managerbizapproval "github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	modelapproval "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// This file guards the wiring of the fingerprint-drift audit hook
// (open-webui-adopt-governance).
//
// The approval usecase decides when an approval is voided because its payload
// drifted after signing. What it cannot do is record that decision: it does
// not own the ledger. So it reports through a callback, and the callback is
// this package's to build — which makes the row's content a wiring fact that
// lives in exactly one untested place unless something asserts on it.
//
// The three things worth pinning are the three an investigator relies on
// when they ask "my approval was accepted and then nothing ran":
//
//   - the row points at the approval (resource id), so it is findable from
//     the inbox;
//   - it carries both fingerprints, so "did the payload really change" is
//     answerable from the ledger alone;
//   - it carries NO actor, because nobody rejected it — a void dressed up
//     as a human rejection would send the investigator looking for a
//     colleague who never acted.
//
// and one thing worth pinning as absent: the payload itself. The approved
// payload is a command or a config body; the fingerprints answer the
// question without a second copy of it landing in a second table.

// recordingAuditer captures every event the hook emits.
type recordingAuditer struct {
	events []audit.Event
}

func (r *recordingAuditer) Emit(_ context.Context, ev audit.Event) {
	r.events = append(r.events, ev)
}

// TestPayloadChangedAuditSinkWritesTheDriftEvidence drives the real hook
// the way the usecase does — with the approval and the fingerprint it just
// recomputed — and checks the row against what the ledger needs.
func TestPayloadChangedAuditSinkWritesTheDriftEvidence(t *testing.T) {
	rec := &recordingAuditer{}
	sink := payloadChangedAuditSink(rec)

	approval := &modelapproval.Approval{
		ID:                         "apr_drift_1",
		Kind:                       "shell_command",
		ApprovedPayloadFingerprint: "aaaa1111ffff",
	}
	sink(context.Background(), approval, "bbbb2222eeee")

	if len(rec.events) != 1 {
		t.Fatalf("emitted %d events, want 1", len(rec.events))
	}
	ev := rec.events[0]

	if ev.Action != audit.ActionApprovalPayloadChanged {
		t.Errorf("action = %q, want %q", ev.Action, audit.ActionApprovalPayloadChanged)
	}
	if ev.ResourceType != audit.ResourceApproval {
		t.Errorf("resource type = %q, want %q", ev.ResourceType, audit.ResourceApproval)
	}
	// The resource id is how the row is found from the approval it is
	// about; an empty or synthetic one makes it unattributable.
	if ev.ResourceID != "apr_drift_1" {
		t.Errorf("resource id = %q, want the approval's id", ev.ResourceID)
	}
	if ev.ErrorCode != managerbizapproval.ReasonPayloadChanged {
		t.Errorf("error code = %q, want %q (the inbox keys on this exact string)",
			ev.ErrorCode, managerbizapproval.ReasonPayloadChanged)
	}

	// Encode the payload the way the ledger stores it, then read it back as
	// plain JSON: that checks what actually lands, not what the map says
	// before serialisation.
	raw, err := json.Marshal(ev.Payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	for key, want := range map[string]string{
		"approval_id":                  "apr_drift_1",
		"kind":                         "shell_command",
		"reason":                       managerbizapproval.ReasonPayloadChanged,
		"approved_payload_fingerprint": "aaaa1111ffff",
		"current_payload_fingerprint":  "bbbb2222eeee",
	} {
		if v, _ := got[key].(string); v != want {
			t.Errorf("payload[%q] = %v, want %q", key, got[key], want)
		}
	}

	// A system void has no actor. This is the property that keeps it from
	// reading as a rejection somebody typed.
	if ev.UserID != nil {
		t.Errorf("user id = %v, want nil: an automatic void has no actor", *ev.UserID)
	}
}

// TestPayloadChangedAuditSinkNeverCarriesThePayload is the absence half.
// The sink is handed the whole approval, payload included; if a future edit
// adds a "helpful" copy of that payload to the row, this is what turns red.
// It checks the serialised row rather than the map's keys so a nested or
// renamed field cannot slip past a key comparison.
func TestPayloadChangedAuditSinkNeverCarriesThePayload(t *testing.T) {
	rec := &recordingAuditer{}
	sink := payloadChangedAuditSink(rec)

	// A distinctive marker rather than a credential-shaped string: what
	// this test needs is a payload that cannot appear in the row by
	// accident, and a token-shaped fixture tripped the open-source gate's
	// credential scan on the way in. The payload's sensitivity is the
	// reason for the assertion; its shape is not part of it.
	const payloadMarker = "PAYLOAD-BODY-MUST-NOT-REACH-THE-AUDIT-ROW"
	sink(context.Background(), &modelapproval.Approval{
		ID:                         "apr_drift_2",
		Kind:                       "shell_command",
		PayloadJSON:                `{"unit":"nginx","marker":"` + payloadMarker + `"}`,
		ApprovedPayloadFingerprint: "aaaa1111ffff",
	}, "bbbb2222eeee")

	if len(rec.events) != 1 {
		t.Fatalf("emitted %d events, want 1", len(rec.events))
	}
	raw, err := json.Marshal(rec.events[0])
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if s := string(raw); containsAny(s, payloadMarker, `"unit"`) {
		t.Errorf("the audit row carries the approved payload itself:\n%s", s)
	}
}

// TestPayloadChangedAuditSinkDropsAnUnattributableRow: an approval with no
// id has nothing for the row to point at. Writing it would put a row in the
// ledger that names no approval, which is worse than a missing row because
// it looks like a record.
func TestPayloadChangedAuditSinkDropsAnUnattributableRow(t *testing.T) {
	rec := &recordingAuditer{}
	sink := payloadChangedAuditSink(rec)

	sink(context.Background(), nil, "bbbb2222eeee")
	sink(context.Background(), &modelapproval.Approval{ID: "", Kind: "shell_command"}, "bbbb2222eeee")

	if len(rec.events) != 0 {
		t.Fatalf("emitted %d events for approvals with no id, want 0", len(rec.events))
	}
}

// TestPayloadChangedAuditSinkToleratesAnUnwiredLedger: the composition root
// may legitimately have no audit usecase (a deployment without the ledger).
// The hook must still be callable, because the usecase holds it and calls it
// mid-void — a nil dereference there would turn a completed void into a
// panic on the executor's goroutine.
func TestPayloadChangedAuditSinkToleratesAnUnwiredLedger(t *testing.T) {
	sink := payloadChangedAuditSink(nil)

	// Must not panic. There is nothing to assert afterwards except that
	// control reached here.
	sink(context.Background(), &modelapproval.Approval{ID: "apr_drift_4"}, "bbbb2222eeee")
}

// containsAny reports whether s holds any of the needles.
func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if n != "" && len(n) <= len(s) && indexOf(s, n) >= 0 {
			return true
		}
	}
	return false
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestMainWiresThePayloadChangedHookOntoTheApprovals is the half the four
// tests above cannot do: they call the sink and prove what it writes, but
// they cannot prove anything hands it to the approval usecase.
//
// It was measured. With `OnPayloadChanged(...)` deleted from main.go, `go
// build` passed and all four hook tests stayed green — because they never
// go through main.go. In that state a drifting approval is still voided and
// still rejected, and nothing is written to the ledger: the operator who
// approved it sees it turn into a rejection with no record of why. That is
// the exact state the hook shipped in, so it is a state the tests must be
// able to see.
//
// The assertion is textual, against main.go's own source, following the
// convention this package uses for wirings no compiler checks
// (report_runner_wiring_test.go). It checks two things, because either one
// alone leaves a way to be green and broken:
//
//   - the approval usecase's builder chain calls OnPayloadChanged, and
//   - the callback it passes is built by payloadChangedAuditSink — a
//     different callback (a log line, an empty func) would satisfy the
//     first check and write nothing.
//
// It also requires the auditer handed in to be the audit usecase main
// actually built, named auditUC. Passing some other value is not wrong in
// principle, but a typo that passed a nil or a different type would
// silently write to nowhere, and there is exactly one ledger.
func TestMainWiresThePayloadChangedHookOntoTheApprovals(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	text := string(src)

	const construction = "managerbizapproval.NewUsecase("
	at := strings.Index(text, construction)
	if at < 0 {
		t.Fatal("main.go no longer constructs the approval usecase with managerbizapproval.NewUsecase.\n" +
			"If that moved, move this guard with it — it is the only check that the " +
			"fingerprint-drift audit hook is wired.")
	}
	if strings.Count(text, construction) > 1 {
		t.Fatalf("main.go constructs the approval usecase in %d places; this guard reads only "+
			"the first", strings.Count(text, construction))
	}

	// The builder chain ends at the statement's closing paren and newline;
	// read to there rather than by line count so a field added to the chain
	// does not silently move the hook out from under the guard.
	end := strings.Index(text[at:], "\n\n")
	if end < 0 {
		end = len(text[at:])
	}
	chain := text[at : at+end]

	if !strings.Contains(chain, "OnPayloadChanged(") {
		t.Fatal("the approval usecase is built without OnPayloadChanged in main.go.\n" +
			"A drifting approval is then voided with no audit row: the operator who " +
			"approved it watches it become a rejection and the ledger cannot say why.")
	}
	if !strings.Contains(chain, "OnPayloadChanged(payloadChangedAuditSink(auditUC))") {
		t.Errorf("OnPayloadChanged is wired, but not to payloadChangedAuditSink(auditUC):\n\n%s\n\n"+
			"The callback must be the audited sink built on the ledger main.go actually owns, "+
			"or the hook fires and writes nowhere.", chain)
	}
}
