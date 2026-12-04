package basetool

import (
	"context"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
)

func TestUsageIdentityStampReadRoundTrip(t *testing.T) {
	want := domain.UsageIdentity{
		SessionID: "sess-1", TaskID: "task-2", IncidentID: "inc-3",
		UserID: "42", AgentRole: "default",
	}
	ctx := WithUsageIdentity(context.Background(), want)
	if got := UsageIdentityFromContext(ctx); got != want {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
}

func TestUsageIdentityAbsentIsZero(t *testing.T) {
	if got := UsageIdentityFromContext(context.Background()); !got.IsZero() {
		t.Fatalf("unstamped ctx = %+v, want zero", got)
	}
	if got := UsageIdentityFromContext(nil); !got.IsZero() {
		t.Fatalf("nil ctx = %+v, want zero", got)
	}
}

// A zero stamp must not erase what an outer scope put there.
func TestUsageIdentityZeroStampInherits(t *testing.T) {
	outer := WithUsageIdentity(context.Background(), domain.UsageIdentity{SessionID: "sess-1"})
	inner := WithUsageIdentity(outer, domain.UsageIdentity{})
	if got := UsageIdentityFromContext(inner); got.SessionID != "sess-1" {
		t.Fatalf("zero stamp erased parent: %+v", got)
	}
}

func TestUsageIncidentNarrowStampKeepsRest(t *testing.T) {
	ctx := WithUsageIdentity(context.Background(), domain.UsageIdentity{SessionID: "s", UserID: "7"})
	ctx = WithUsageIncident(ctx, "inc-9")
	ctx = WithUsageAgentRole(ctx, "rca")
	got := UsageIdentityFromContext(ctx)
	want := domain.UsageIdentity{SessionID: "s", IncidentID: "inc-9", UserID: "7", AgentRole: "rca"}
	if got != want {
		t.Fatalf("narrow stamps = %+v, want %+v", got, want)
	}
	// Empty narrow stamps are no-ops.
	ctx2 := WithUsageIncident(ctx, "")
	ctx2 = WithUsageAgentRole(ctx2, "")
	if got := UsageIdentityFromContext(ctx2); got != want {
		t.Fatalf("empty narrow stamp changed identity: %+v", got)
	}
	// Narrow stamps on an unstamped ctx still land.
	ctx3 := WithUsageIncident(context.Background(), "inc-1")
	if got := UsageIdentityFromContext(ctx3); got.IncidentID != "inc-1" || got.SessionID != "" {
		t.Fatalf("narrow stamp on bare ctx = %+v", got)
	}
}
