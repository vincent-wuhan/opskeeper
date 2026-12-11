package loop

import (
	"context"
	"sync"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/observability/otelgenai"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
	pigmodel "github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

// These tests pin where a loop model call's usage identity comes from
// (change ai-usage-identity, group A).
//
// The ledger decorator reads the identity off the call's context and from
// nowhere else. Until this change no loop code stamped it, so every loop
// model call was written to the ledger as unattributed with no incident,
// no phase and the wrong source — and nothing failed, because an absent
// identity is a valid state for the ledger. These tests are what makes its
// absence a failure.
//
// The identity is set in two places, each because only it knows its half:
//
//   - the orchestrator stamps the incident id once, before dispatching a
//     phase. Every worker, and every model call inside one, inherits it.
//     The alternative — threading it through five Planner call sites and
//     five Executor call sites — is ten places to forget, and Executor's
//     signature does not carry an incident at all.
//
//   - LLMCaller.Call stamps the phase name. Only the caller knows which
//     phase it is calling for, and it knows it for every caller at once.
//
// Both stamps are narrow: each sets one field and keeps what the outer
// scope already put there.

// identityCapturingLLM records the identity on the context of every
// model call it is asked to make.
type identityCapturingLLM struct {
	mu    sync.Mutex
	seen  []domain.UsageIdentity
	roles []string // Phase as CallInput named it, per call
}

func (f *identityCapturingLLM) Complete(ctx context.Context, _ pigmodel.Request) (*pigai.AssistantMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, domain.UsageIdentityFromContext(ctx))
	// AssistantTurn is how the sibling fake builds a reply; "{}" satisfies
	// the "{}" schema these tests pass, so Call returns no error and the
	// assertion is about the identity rather than about a schema failure.
	reply := pigmodel.AssistantTurn("{}")
	return &reply, nil
}

func (f *identityCapturingLLM) snapshot() []domain.UsageIdentity {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.UsageIdentity(nil), f.seen...)
}

// TestLLMCallerStampsThePhaseItIsCalledFor: the phase name reaches the
// model call as the agent role, for each phase a loop can call under.
func TestLLMCallerStampsThePhaseItIsCalledFor(t *testing.T) {
	for _, phase := range append(append([]Phase{}, allForwardPhases...), PhaseFailed, PhaseAborted) {
		t.Run(string(phase), func(t *testing.T) {
			llm := &identityCapturingLLM{}
			caller := NewLLMCaller(llm)

			// No identity on the incoming context: the caller must add
			// its own half rather than rely on one being there.
			if _, err := caller.Call(context.Background(), CallInput{Phase: phase, Prompt: "p", OutputSchema: "{}"}); err != nil {
				t.Fatalf("Call(%s): %v", phase, err)
			}
			seen := llm.snapshot()
			if len(seen) != 1 {
				t.Fatalf("model calls = %d, want 1", len(seen))
			}
			if seen[0].AgentRole != string(phase) {
				t.Errorf("agent role = %q, want the phase %q — without it a per-phase cost breakdown is not a query the ledger can answer", seen[0].AgentRole, phase)
			}
		})
	}
}

// TestLLMCallerKeepsTheIncidentTheOrchestratorStamped: the phase stamp is
// narrow. An incident id already on the context survives the call, so the
// two halves compose instead of one erasing the other.
func TestLLMCallerKeepsTheIncidentTheOrchestratorStamped(t *testing.T) {
	llm := &identityCapturingLLM{}
	caller := NewLLMCaller(llm)
	ctx := domain.WithUsageIncident(context.Background(), "inc-42")

	if _, err := caller.Call(ctx, CallInput{Phase: PhaseInvestigated, Prompt: "p", OutputSchema: "{}"}); err != nil {
		t.Fatalf("Call: %v", err)
	}
	seen := llm.snapshot()
	if len(seen) != 1 {
		t.Fatalf("model calls = %d, want 1", len(seen))
	}
	if seen[0].IncidentID != "inc-42" {
		t.Errorf("incident id = %q, want inc-42: stamping the phase erased the incident", seen[0].IncidentID)
	}
	if seen[0].AgentRole != string(PhaseInvestigated) {
		t.Errorf("agent role = %q, want %q", seen[0].AgentRole, PhaseInvestigated)
	}
}

// identityReadingWorker is a phase worker whose Planner, Executor and
// Verifier each record the identity on the context they were handed, and
// make no model call. What is under test is the context the orchestrator
// passes down, so nothing downstream of the dispatch may be needed. Its
// Verifier returns a failing verdict so the walk ends after this one phase
// and the recorded contexts describe exactly one dispatch.
type identityReadingWorker struct {
	plannerSeen  domain.UsageIdentity
	executorSeen domain.UsageIdentity
	verifierSeen domain.UsageIdentity
}

func (w *identityReadingWorker) Phase() Phase { return PhaseDetected }

func (w *identityReadingWorker) Planner(ctx context.Context, _ PlanInput) (Plan, error) {
	w.plannerSeen = domain.UsageIdentityFromContext(ctx)
	return Plan{}, nil
}

func (w *identityReadingWorker) Executor(ctx context.Context, _ Plan) (ExecResult, error) {
	w.executorSeen = domain.UsageIdentityFromContext(ctx)
	return ExecResult{}, nil
}

func (w *identityReadingWorker) Verifier(ctx context.Context, _ ExecResult) (Verdict, error) {
	w.verifierSeen = domain.UsageIdentityFromContext(ctx)
	return Verdict{OK: false, Confidence: 1, Reasons: []string{"identity test: stop after one phase"}}, nil
}

func (w *identityReadingWorker) VerifierTimeoutMs() int { return 1000 }

// walkOneIdentityPhase runs walkPhases from the phase the test worker is
// registered under, with nothing on the incoming context, and returns what
// the worker saw. It calls walkPhases directly rather than Run: Run adds an
// advisory lock and event persistence, and a failure in either would be
// reported here as a missing identity.
func walkOneIdentityPhase(t *testing.T, incidentID string) identityReadingWorker {
	t.Helper()
	w := &identityReadingWorker{}
	o, err := NewOrchestrator(OrchestratorDeps{
		Locker:         stubLocker{},
		WorkerRegistry: NewWorkerRegistry(map[Phase]PhaseWorker{PhaseDetected: w}),
	})
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	_, _, _ = o.(*orchestrator).walkPhases(context.Background(), RunOptions{
		IncidentID:  incidentID,
		TenantID:    "tenant-1",
		TriggeredBy: "alert",
	}, PhaseDetected)
	return *w
}

// TestOrchestratorStampsTheIncidentBeforeDispatchingAPhase: all three
// halves of a phase see the run's incident id. The Executor is the one
// that matters most: its signature carries only a Plan, so a worker handed
// no identity on the context has no other way to learn the incident it is
// working on — which is exactly why every loop model call used to be
// written to the ledger with no incident.
func TestOrchestratorStampsTheIncidentBeforeDispatchingAPhase(t *testing.T) {
	seen := walkOneIdentityPhase(t, "42")

	for name, got := range map[string]domain.UsageIdentity{
		"Planner":  seen.plannerSeen,
		"Executor": seen.executorSeen,
		"Verifier": seen.verifierSeen,
	} {
		if got.IncidentID != "42" {
			t.Errorf("%s saw incident id %q, want 42", name, got.IncidentID)
		}
	}
}

// TestOrchestratorDoesNotInheritARunIdentityAcrossRuns: the stamp belongs
// to the run. A walk for one incident must not see the incident of a
// previous walk through the same orchestrator — the orchestrator is
// reused across runs, and state kept on it would write one incident's
// identity onto another's ledger rows.
func TestOrchestratorDoesNotInheritARunIdentityAcrossRuns(t *testing.T) {
	if first := walkOneIdentityPhase(t, "101").plannerSeen.IncidentID; first != "101" {
		t.Fatalf("first walk saw %q, want 101", first)
	}
	if got := walkOneIdentityPhase(t, "102").plannerSeen.IncidentID; got != "102" {
		t.Errorf("second walk saw %q, want 102: one run's identity leaked into the next", got)
	}
}

// TestOrchestratorLeavesTheCallersIncidentWhenTheRunHasNone: an empty
// IncidentID stamps nothing. The stamp helper already ignores an empty id,
// so this pins that an identity the CALLER put on the context is not
// erased or overwritten by a run that names no incident.
func TestOrchestratorLeavesTheCallersIncidentWhenTheRunHasNone(t *testing.T) {
	w := &identityReadingWorker{}
	o, err := NewOrchestrator(OrchestratorDeps{
		Locker:         stubLocker{},
		WorkerRegistry: NewWorkerRegistry(map[Phase]PhaseWorker{PhaseDetected: w}),
	})
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	ctx := domain.WithUsageIncident(context.Background(), "from-caller")
	_, _, _ = o.(*orchestrator).walkPhases(ctx, RunOptions{TenantID: "tenant-1"}, PhaseDetected)

	if got := w.executorSeen.IncidentID; got != "from-caller" {
		t.Errorf("executor saw incident id %q, want the caller's from-caller", got)
	}
}

// TestUsageIncidentIDFilesARunUnderAnIncidentOnlyWhenItIsOne: the table
// for the rule the ledger's incident_id column rests on. The same
// RunOptions slot carries an alert incident id, a chat conversation id, or
// a harness / MCP id depending on the entry path, so the id alone says
// nothing; both the entry label and the id's shape have to agree.
//
// The chat-promoted row is the one this rule exists for: chatdiagnose
// hands the conversation id in under IncidentID, and writing that into
// incident_id would file a conversation's model spend under an incident
// that does not exist — with nothing downstream able to tell.
func TestUsageIncidentIDFilesARunUnderAnIncidentOnlyWhenItIsOne(t *testing.T) {
	cases := []struct {
		name       string
		incidentID string
		trigger    string
		want       string
	}{
		{"alert entry, numeric id", "42", "alert", "42"},
		{"alert entry, id with surrounding space is normalised", " 42 ", "alert", "42"},
		{"chat-promoted: the id is a conversation id", "0b7b1c2e-4d3a-4b21-9a55-6f0d2c8e5a11", "chat", ""},
		{"chat-promoted: a numeric id is still not an incident", "42", "chat", ""},
		{"harness run", "inc-bridge-1", "harness", ""},
		{"mcp investigation: not stated to be an alert incident", "42", "mcp", ""},
		{"alert entry but id is not numeric", "inc-bridge-1", "alert", ""},
		{"alert entry but id is zero", "0", "alert", ""},
		{"alert entry but id overflows uint64", "18446744073709551616", "alert", ""},
		{"alert entry but id is empty", "", "alert", ""},
		{"no entry label at all", "42", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := usageIncidentID(RunOptions{IncidentID: c.incidentID, TriggeredBy: c.trigger})
			if got != c.want {
				t.Errorf("usageIncidentID(IncidentID=%q, TriggeredBy=%q) = %q, want %q",
					c.incidentID, c.trigger, got, c.want)
			}
		})
	}
}

// TestAWalkForAChatPromotedRunStampsNoIncident: the rule, seen from the
// worker's side. A run that carries a conversation id must reach the phase
// with no incident on the context — blank, not the conversation id.
func TestAWalkForAChatPromotedRunStampsNoIncident(t *testing.T) {
	w := &identityReadingWorker{}
	o, err := NewOrchestrator(OrchestratorDeps{
		Locker:         stubLocker{},
		WorkerRegistry: NewWorkerRegistry(map[Phase]PhaseWorker{PhaseDetected: w}),
	})
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	_, _, _ = o.(*orchestrator).walkPhases(context.Background(), RunOptions{
		IncidentID:  "0b7b1c2e-4d3a-4b21-9a55-6f0d2c8e5a11",
		TenantID:    "tenant-1",
		TriggeredBy: "chat",
	}, PhaseDetected)

	if got := w.executorSeen.IncidentID; got != "" {
		t.Errorf("a chat-promoted run reached the Executor with incident id %q; the ledger would file a conversation's spend under an incident", got)
	}
}

// TestEveryRealLoopPhaseIsFiledUnderLoopByTheLedger: the decorator matches
// loop phases by a copied list of names (it cannot import this package).
// This walks the phases this package actually declares, so a phase added
// here without being taught to the decorator fails here — in the package
// that added it — rather than later as loop usage quietly filed as chat.
func TestEveryRealLoopPhaseIsFiledUnderLoopByTheLedger(t *testing.T) {
	// Every phase this package declares: its own forward list, plus the
	// two terminal phases. Enumerated rather than spelled out here — an
	// earlier version of this test listed them by hand and omitted
	// PhaseRecovered, which is exactly the phase a hand-written list drops.
	phases := append(append([]Phase{}, allForwardPhases...), PhaseFailed, PhaseAborted)
	if len(phases) < 9 {
		t.Fatalf("phases = %d; the enumeration lost some", len(phases))
	}
	for _, phase := range phases {
		// End to end: a real caller, a real decorator, a capturing sink.
		llm := &ledgerFilingLLM{}
		caller := NewLLMCaller(otelgenai.NewClientWithLedger(llm, llm, "chat"))
		if _, err := caller.Call(context.Background(), CallInput{Phase: phase, Prompt: "p", OutputSchema: "{}"}); err != nil {
			t.Fatalf("Call(%s): %v", phase, err)
		}
		if got := llm.filed; got != "loop" {
			t.Errorf("phase %q was filed under source %q, want loop", phase, got)
		}
	}
}

// ledgerFilingLLM is a model that is also the ledger sink, and records the
// source each of its calls was filed under.
type ledgerFilingLLM struct {
	filed string
}

func (f *ledgerFilingLLM) Complete(context.Context, pigmodel.Request) (*pigai.AssistantMessage, error) {
	reply := pigmodel.AssistantTurn("{}")
	return &reply, nil
}

func (f *ledgerFilingLLM) Capture(_ context.Context, r *otelgenai.LedgerRecord) { f.filed = r.Source }
