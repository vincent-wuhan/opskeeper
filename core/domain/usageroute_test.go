package domain

import (
	"context"
	"testing"
)

func TestUsageRouteRoundTrip(t *testing.T) {
	ctx := WithUsageRoute(context.Background(), "rt-1")
	ctx = WithUsageAttempt(ctx, 2)
	r := UsageRouteFromContext(ctx)
	if r.RouteID != "rt-1" || r.Attempt != 2 {
		t.Fatalf("UsageRouteFromContext = %+v, want {rt-1 2}", r)
	}
}

func TestUsageRouteStampsDoNotEraseEachOther(t *testing.T) {
	// WithUsageRoute after an attempt keeps the attempt (and the reverse).
	ctx := WithUsageAttempt(WithUsageRoute(context.Background(), "rt-1"), 3)
	ctx = WithUsageRoute(ctx, "rt-2")
	r := UsageRouteFromContext(ctx)
	if r.RouteID != "rt-2" || r.Attempt != 3 {
		t.Fatalf("UsageRouteFromContext = %+v, want {rt-2 3}", r)
	}
}

func TestUsageRouteEmptyStampsAreNoOps(t *testing.T) {
	base := WithUsageRoute(context.Background(), "rt-1")
	if got := UsageRouteFromContext(WithUsageRoute(base, "")); got.RouteID != "rt-1" {
		t.Fatalf("empty route erased the route: %+v", got)
	}
	if got := UsageRouteFromContext(WithUsageAttempt(base, 0)); got.IsZero() || got.RouteID != "rt-1" || got.Attempt != 0 {
		t.Fatalf("attempt<=0 changed the route: %+v", got)
	}
	if got := UsageRouteFromContext(context.Background()); !got.IsZero() {
		t.Fatalf("background ctx yielded %+v, want zero", got)
	}
}
