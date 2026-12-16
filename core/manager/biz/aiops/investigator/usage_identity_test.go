package investigator

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
	pigmodel "github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/basetool"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
)

// These tests pin where an investigator model call's usage identity comes
// from (change ai-usage-identity, group A).
//
// The ledger decorator reads the identity off the call's context and from
// nowhere else. Until this change the investigator stamped nothing: its
// context is derived from context.Background() with only a timeout, so the
// incident it was investigating — which it holds in its hand the whole
// time — never reached the model call, and every investigator row was
// written to the ledger with no incident and no role.
//
// The stamps are narrow — one sets the incident, one sets the role — for
// the same reason the alert investigator's are: the wide WithUsageIdentity
// replaces the whole identity, and would erase anything an outer scope
// stated. The sibling package found that the hard way; see the note in
// its stampUsageIdentity.

// identityLLM records the usage identity on the context of each call.
type identityLLM struct {
	mu   sync.Mutex
	seen []domain.UsageIdentity
}

func (f *identityLLM) Complete(ctx context.Context, _ pigmodel.Request) (*pigai.AssistantMessage, error) {
	f.mu.Lock()
	f.seen = append(f.seen, domain.UsageIdentityFromContext(ctx))
	f.mu.Unlock()
	reply := pigmodel.AssistantTurn("{}")
	return &reply, nil
}

func (f *identityLLM) snapshot() []domain.UsageIdentity {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.UsageIdentity(nil), f.seen...)
}

// TestInvestigatorStampsTheIncidentItIsInvestigating: the incident id on
// the model call is the incident under investigation, as the alert domain
// spells it — decimal, the same string the loop stamps for an alert-entry
// run, so the two paths aggregate under one incident.
func TestInvestigatorStampsTheIncidentItIsInvestigating(t *testing.T) {
	llm := &identityLLM{}
	inv := New(llm, &fakeTools{bundle: json.RawMessage(`{"incident":{"id":7}}`)}, &fakeWriter{},
		Config{Workers: 1, QueueDepth: 4}, newQuietLogger())

	inv.InvestigateAsync(&model.Incident{ID: 7, Rule: "cpu_high", Severity: "critical", Status: model.IncidentStatusOpen})
	inv.Close() // drains in-flight goroutines

	seen := llm.snapshot()
	if len(seen) == 0 {
		t.Fatal("the model was never called; the assertion below would be vacuous")
	}
	for i, id := range seen {
		if id.IncidentID != "7" {
			t.Errorf("call %d: incident id = %q, want 7 — the investigator knows the incident and did not pass it on", i, id.IncidentID)
		}
		if id.AgentRole != UsageAgentRole {
			t.Errorf("call %d: agent role = %q, want %q", i, id.AgentRole, UsageAgentRole)
		}
		if id.SessionID != "" {
			t.Errorf("call %d: session id = %q, want empty: an investigator has no chat session and must not claim one", i, id.SessionID)
		}
	}
}

// TestInvestigatorStampsEachInvestigationsOwnIncident: one investigator
// serves many incidents on a worker pool. A stamp kept on the Investigator
// rather than on the call's context would put one incident's id on
// another's ledger rows.
func TestInvestigatorStampsEachInvestigationsOwnIncident(t *testing.T) {
	llm := &identityLLM{}
	inv := New(llm, &fakeTools{bundle: json.RawMessage(`{"incident":{"id":1}}`)}, &fakeWriter{},
		Config{Workers: 2, QueueDepth: 8}, newQuietLogger())

	inv.InvestigateAsync(&model.Incident{ID: 11, Rule: "cpu_high", Status: model.IncidentStatusOpen})
	inv.InvestigateAsync(&model.Incident{ID: 12, Rule: "cpu_high", Status: model.IncidentStatusOpen})
	inv.Close()

	got := map[string]bool{}
	for _, id := range llm.snapshot() {
		got[id.IncidentID] = true
	}
	if !got["11"] || !got["12"] {
		t.Errorf("incidents seen on the model calls = %v, want both 11 and 12", got)
	}
}

// TestUsageAgentRoleIsTheSpellingTheDesignNamed: the constant exists so
// the package and its callers share one definition. This pins that the
// one definition carries the value the usage-identity design named, so a
// rename cannot silently split "investigator" into two ledger values.
func TestUsageAgentRoleIsTheSpellingTheDesignNamed(t *testing.T) {
	if UsageAgentRole != "investigator" {
		t.Fatalf("UsageAgentRole = %q; the usage-identity design and the existing ledger rows name this role \"investigator\"", UsageAgentRole)
	}
}

// TestInvestigatorStampsAreNarrow: an identity the caller stated on the
// way in survives. runOne derives its context from Background today, so
// this cannot be driven through InvestigateAsync; the property is pinned
// where the stamps are defined to be narrow, by applying the same two
// calls the stamp site makes to a context that already carries a user id.
//
// If the stamp site is ever changed back to the wide WithUsageIdentity,
// this is the test that should be rewritten to drive it end to end — not
// deleted.
func TestInvestigatorStampsAreNarrow(t *testing.T) {
	ctx := basetool.WithUsageIdentity(context.Background(), domain.UsageIdentity{UserID: "42"})
	ctx = basetool.WithUsageIncident(ctx, strconv.FormatUint(uint64(7), 10))
	ctx = basetool.WithUsageAgentRole(ctx, UsageAgentRole)

	got := domain.UsageIdentityFromContext(ctx)
	if got.UserID != "42" || got.IncidentID != "7" || got.AgentRole != UsageAgentRole {
		t.Errorf("identity = %+v; want user 42, incident 7, role %q — a narrow stamp must keep what the caller stated", got, UsageAgentRole)
	}
}
