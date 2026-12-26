package domain

import "context"

// UsageRoute is the route identity a caller that retries a model call knows
// about one logical request (ai-observability D5, tasks 3.2): the route id
// every attempt of that request shares, and the 1-based attempt ordinal
// within it.
//
// Why it travels on the call's context: the retry loop is the only party
// that knows "this is a retry" — the ledger decorator sees one settled
// attempt at a time and the provider never retries between models. So the
// caller that decides to retry mints the route id once before its loop and
// stamps the attempt ordinal per try; the ledger read path
// (manager/observability/otelgenai) copies both onto the row.
//
// The two fields have different defaults, both meaning "not stamped":
//
//   - Empty RouteID falls back to the decorator's own mint (the span trace
//     id) — the single-attempt case needs no caller cooperation.
//   - Attempt 0 means "no attempt chain was declared". A caller that
//     retries stamps 1 for its first try, 2 for the first retry, and so on;
//     the reconciliation job (biz/aiops/usagerecon) chains rows that carry
//     an attempt >= 1 and skips the rest.
type UsageRoute struct {
	// RouteID ties every attempt of one logical request together (D5).
	RouteID string
	// Attempt is the 1-based ordinal within the route: 1 for the first
	// try, 2 for the first retry, and so on. 0 = not in a chain.
	Attempt int
}

// IsZero reports whether no field is set. The ledger treats a zero route
// exactly like an absent one.
func (r UsageRoute) IsZero() bool { return r == UsageRoute{} }

type usageRouteCtxKeyT struct{}

var usageRouteCtxKey = usageRouteCtxKeyT{}

// WithUsageRoute stamps the route id a retry loop minted for one logical
// request. An empty id is a no-op: it does not erase a route an outer
// scope already stamped.
func WithUsageRoute(ctx context.Context, routeID string) context.Context {
	if routeID == "" {
		return ctx
	}
	r := UsageRouteFromContext(ctx)
	r.RouteID = routeID
	return context.WithValue(ctx, usageRouteCtxKey, r)
}

// WithUsageAttempt stamps the 1-based attempt ordinal within the route.
// A value <= 0 is a no-op (0 means "not in a chain", nothing to stamp).
func WithUsageAttempt(ctx context.Context, attempt int) context.Context {
	if attempt <= 0 {
		return ctx
	}
	r := UsageRouteFromContext(ctx)
	r.Attempt = attempt
	return context.WithValue(ctx, usageRouteCtxKey, r)
}

// UsageRouteFromContext returns the route stamped on ctx, or the zero
// UsageRoute when none was. The reader decides what a zero means per
// field (the ledger: empty RouteID → span trace id; Attempt 0 → no chain).
func UsageRouteFromContext(ctx context.Context) UsageRoute {
	if ctx == nil {
		return UsageRoute{}
	}
	r, _ := ctx.Value(usageRouteCtxKey).(UsageRoute)
	return r
}
