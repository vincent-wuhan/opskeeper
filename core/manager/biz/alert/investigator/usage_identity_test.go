package investigator

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
	pigmodel "github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"

	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
)

// These tests pin where an incident investigator's model call's usage
// identity comes from (change ai-usage-identity, group A).
//
// The ledger decorator reads the identity off the call's context. Until
// this change neither of this package's two model calls stamped anything,
// although both hold the incident in hand the whole time, so both were
// written to the ledger with no incident and no role.
//
// The role is NOT Config.AgentName. That is the persona the spawned
// investigator runs as; these two calls are the verification and the
// report extraction that run around it. Recording them under the persona's
// name would bill the investigator for work it did not do, so each call
// site carries its own role.
//
// This package is in the alert domain and aiops is not a declared edge
// from here, so the stamps use core/domain directly rather than the
// aiops/basetool re-export the chat runtime uses. Same functions, same
// context key.

// identitySummarizer records the usage identity on each call's context.
type identitySummarizer struct {
	mu   sync.Mutex
	seen []domain.UsageIdentity
}

func (f *identitySummarizer) Complete(ctx context.Context, _ pigmodel.Request) (*pigai.AssistantMessage, error) {
	f.mu.Lock()
	f.seen = append(f.seen, domain.UsageIdentityFromContext(ctx))
	f.mu.Unlock()
	return replyOf("最终根因：根因A\n支撑证据：容量指标"), nil
}

func (f *identitySummarizer) snapshot() []domain.UsageIdentity {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.UsageIdentity(nil), f.seen...)
}

// TestHypothesisVerificationStampsTheIncidentItVerifies: the verifier's
// model call is attributed to the incident under investigation, in the
// alert domain's own spelling of its id.
func TestHypothesisVerificationStampsTheIncidentItVerifies(t *testing.T) {
	llm := &identitySummarizer{}
	uc := &Usecase{log: slog.Default(), cfg: Config{}, summarizer: llm}
	results := []hypothesisResult{{Angle: "容量", Answer: "根因A"}}

	_ = uc.verifyHypotheses(context.Background(), &alertmodel.Incident{ID: 7}, results, "zh")

	seen := llm.snapshot()
	if len(seen) != 1 {
		t.Fatalf("model calls = %d, want 1", len(seen))
	}
	if seen[0].IncidentID != "7" {
		t.Errorf("incident id = %q, want 7", seen[0].IncidentID)
	}
	if seen[0].AgentRole != UsageRoleHypothesisVerifier {
		t.Errorf("agent role = %q, want %q", seen[0].AgentRole, UsageRoleHypothesisVerifier)
	}
}

// TestReportExtractionStampsTheIncidentItReportsOn: same for the report
// extractor. Its signature takes the incident by value, which makes it no
// less the incident being reported on.
func TestReportExtractionStampsTheIncidentItReportsOn(t *testing.T) {
	llm := &identitySummarizer{}
	uc := &Usecase{log: slog.Default(), cfg: Config{}, summarizer: llm}

	_ = uc.extractStructured(context.Background(), alertmodel.Incident{ID: 9}, "结论: 根因A", 3, "zh")

	seen := llm.snapshot()
	if len(seen) != 1 {
		t.Fatalf("model calls = %d, want 1", len(seen))
	}
	if seen[0].IncidentID != "9" {
		t.Errorf("incident id = %q, want 9", seen[0].IncidentID)
	}
	if seen[0].AgentRole != UsageRoleReportExtractor {
		t.Errorf("agent role = %q, want %q", seen[0].AgentRole, UsageRoleReportExtractor)
	}
}

// TestUsageRolesAreNotThePersona: the two roles are distinct from each
// other and from the investigator persona, so a cost breakdown can tell
// the spawned investigator's own spend from the verification and the
// extraction around it.
func TestUsageRolesAreNotThePersona(t *testing.T) {
	persona := "incident-investigator" // Config.AgentName at the composition root
	roles := map[string]bool{UsageRoleHypothesisVerifier: true, UsageRoleReportExtractor: true}
	if len(roles) != 2 {
		t.Fatalf("the verifier and the extractor share one role; the ledger could not tell them apart")
	}
	if roles[persona] {
		t.Fatalf("a model call's role is the persona name %q; that would bill the investigator for work it did not do", persona)
	}
}

// TestStampsKeepWhatTheCallerAlreadyPutThere: a caller that states a user
// on the context has it survive both stamps — each sets the incident and
// the role and keeps the rest.
func TestStampsKeepWhatTheCallerAlreadyPutThere(t *testing.T) {
	llm := &identitySummarizer{}
	uc := &Usecase{log: slog.Default(), cfg: Config{}, summarizer: llm}
	ctx := domain.WithUsageIdentity(context.Background(), domain.UsageIdentity{UserID: "42"})

	_ = uc.verifyHypotheses(ctx, &alertmodel.Incident{ID: 7}, []hypothesisResult{{Angle: "容量", Answer: "根因A"}}, "zh")
	_ = uc.extractStructured(ctx, alertmodel.Incident{ID: 7}, "结论: 根因A", 3, "zh")

	for i, seen := range llm.snapshot() {
		if seen.UserID != "42" {
			t.Errorf("call %d: user id = %q; stamping erased what the caller stated", i, seen.UserID)
		}
		if seen.IncidentID != "7" {
			t.Errorf("call %d: incident id = %q, want 7", i, seen.IncidentID)
		}
	}
}
