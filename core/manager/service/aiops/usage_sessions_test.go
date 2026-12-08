package aiops

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
)

// fakeSessionReader serves canned rows and records the filter it got.
type fakeSessionReader struct {
	rows   []SessionRow
	filter SessionFilter
	calls  int
}

func (f *fakeSessionReader) ListSessionRows(_ context.Context, q SessionFilter) ([]SessionRow, error) {
	f.filter = q
	f.calls++
	return f.rows, nil
}

func sessRow(session string, ts time.Time) SessionRow {
	return SessionRow{
		SessionID: session, RouteID: "r-" + session, Source: UsageSourceChat,
		UserID: "u1", ProviderID: "openai",
		ModelRequested: "gpt-test", ModelServed: "gpt-test",
		InputTokens: 100, OutputTokens: 40,
		TS: ts, Status: UsageStatusOK,
	}
}

// TestSessionAggregation_TokensCostTurnsModels pins the per-session
// arithmetic: token sums, D4 dual cost with source tagging, turn count =
// distinct routes, model dedupe, active span.
func TestSessionAggregation_TokensCostTurnsModels(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	cacheRead := int64(30)
	reported, computed := 0.02, 0.03
	total1, total2 := int64(1000), int64(2000)
	rows := []SessionRow{
		{
			SessionID: "s1", RouteID: "r1", Source: UsageSourceChat, UserID: "u1",
			ProviderID: "openai", ModelServed: "gpt-a",
			InputTokens: 100, OutputTokens: 40, CacheReadTokens: &cacheRead,
			CostReportedUSD: &reported, TotalMs: &total1,
			TS: base, Status: UsageStatusOK,
		},
		{
			SessionID: "s1", RouteID: "r2", Source: UsageSourceChat, UserID: "u1",
			ProviderID: "openai", ModelServed: "gpt-b",
			InputTokens: 50, OutputTokens: 10,
			CostComputedUSD: &computed, TotalMs: &total2,
			TS: base.Add(2 * time.Minute), Status: UsageStatusOK,
		},
	}
	f := &fakeSessionReader{rows: rows}
	rep, err := BuildSessionReport(context.Background(), f, SessionQuery{
		From: base.Add(-time.Hour), To: base.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("BuildSessionReport: %v", err)
	}
	if len(rep.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(rep.Sessions))
	}
	b := rep.Sessions[0]
	if b.SessionID != "s1" || b.Requests != 2 || b.Errors != 0 {
		t.Fatalf("bucket = %+v", b)
	}
	if b.Turns != 2 {
		t.Errorf("turns = %d, want 2 (distinct routes)", b.Turns)
	}
	if b.Tokens == nil || b.Tokens.Input == nil || *b.Tokens.Input != 150 ||
		b.Tokens.Output == nil || *b.Tokens.Output != 50 ||
		b.Tokens.CacheRead == nil || *b.Tokens.CacheRead != 30 {
		t.Errorf("tokens = %+v", b.Tokens)
	}
	if b.Tokens != nil && (b.Tokens.CacheWrite != nil || b.Tokens.Reasoning != nil) {
		t.Errorf("unobserved token segments must be omitted: %+v", b.Tokens)
	}
	if b.Cost == nil {
		t.Fatalf("cost missing")
	}
	if b.Cost.CostSource != "reported" || b.Cost.CostUSD == nil || *b.Cost.CostUSD != reported+computed {
		t.Errorf("cost = %+v, want reported-led eff %.4f", b.Cost, reported+computed)
	}
	if b.Cost.CostReportedUSD == nil || b.Cost.CostComputedUSD == nil {
		t.Errorf("dual values missing: %+v", b.Cost)
	}
	if !reflect.DeepEqual(b.Models, []string{"gpt-a", "gpt-b"}) {
		t.Errorf("models = %v", b.Models)
	}
	if b.ActiveMs == nil || *b.ActiveMs != 120_000 {
		t.Errorf("active_ms = %v, want 120000", b.ActiveMs)
	}
}

// TestSessionAggregation_ComputedCostSource: only-computed rows tag the
// effective cost source as "computed" (D4 回退并标记来源).
func TestSessionAggregation_ComputedCostSource(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	computed := 0.01
	rows := []SessionRow{{
		SessionID: "s1", RouteID: "r1", UserID: "u1",
		CostComputedUSD: &computed, TS: base, Status: UsageStatusOK,
	}}
	rep, err := BuildSessionReport(context.Background(), &fakeSessionReader{rows: rows},
		SessionQuery{From: base.Add(-time.Hour), To: base.Add(time.Hour)})
	if err != nil {
		t.Fatalf("BuildSessionReport: %v", err)
	}
	if c := rep.Sessions[0].Cost; c == nil || c.CostSource != "computed" || *c.CostUSD != computed {
		t.Errorf("cost = %+v, want computed %.4f", c, computed)
	}
}

// TestSessionAggregation_TurnCountsRoutelessRows pins the
// never-undercount rule: rows without route_id each count one turn.
func TestSessionAggregation_TurnCountsRoutelessRows(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	rows := []SessionRow{
		{SessionID: "s1", UserID: "u1", TS: base, Status: UsageStatusOK},
		{SessionID: "s1", UserID: "u1", TS: base.Add(time.Second), Status: UsageStatusOK},
		// Two rows of ONE failover chain share a route → still one turn.
		{SessionID: "s1", RouteID: "r9", UserID: "u1", TS: base.Add(2 * time.Second), Status: UsageStatusOK},
		{SessionID: "s1", RouteID: "r9", UserID: "u1", TS: base.Add(3 * time.Second), Status: UsageStatusOK},
	}
	rep, _ := BuildSessionReport(context.Background(), &fakeSessionReader{rows: rows},
		SessionQuery{From: base.Add(-time.Hour), To: base.Add(time.Hour)})
	if got := rep.Sessions[0].Turns; got != 3 {
		t.Errorf("turns = %d, want 3 (2 routeless + 1 chain)", got)
	}
}

// TestSessionAggregation_UnattributedBucket pins the D3 grouping: sentinel
// and identity-less rows land in the unattributed summary, never in a
// session bucket, and the ratio is over all window rows.
func TestSessionAggregation_UnattributedBucket(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	rows := []SessionRow{
		sessRow("s1", base),
		sessRow(UsageUnattributed, base.Add(time.Second)),
		{SessionID: "", UserID: "", TS: base.Add(2 * time.Second), Status: UsageStatusOK}, // no identity at all
		// Gateway consumer key alone counts as ATTRIBUTED.
		{SessionID: "", ConsumerKey: "ck1", ProviderID: "openai", TS: base.Add(3 * time.Second), Status: UsageStatusOK},
	}
	rep, _ := BuildSessionReport(context.Background(), &fakeSessionReader{rows: rows},
		SessionQuery{From: base.Add(-time.Hour), To: base.Add(time.Hour)})
	if len(rep.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2 (s1 + the consumer-key row's empty id)", len(rep.Sessions))
	}
	ua := rep.Unattributed
	if ua == nil {
		t.Fatalf("unattributed summary missing")
	}
	if ua.Rows != 2 {
		t.Errorf("unattributed rows = %d, want 2", ua.Rows)
	}
	if ua.SessionsSeen != 1 {
		t.Errorf("unattributed sessions_seen = %d, want 1", ua.SessionsSeen)
	}
	if ua.Ratio == nil || *ua.Ratio != 0.5 {
		t.Errorf("ratio = %v, want 0.5", ua.Ratio)
	}
}

// TestSessionAggregation_EmptyWindow: no rows → no buckets, no ratio, no
// fabricated zeros (空窗不造 0).
func TestSessionAggregation_EmptyWindow(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	rep, _ := BuildSessionReport(context.Background(), &fakeSessionReader{},
		SessionQuery{From: base, To: base.Add(time.Hour)})
	if len(rep.Sessions) != 0 || rep.Unattributed != nil {
		t.Errorf("empty window must produce nothing fabricated: %+v", rep)
	}
}

// TestSessionAggregation_LimitAndOrder pins the stable sort and the cap.
func TestSessionAggregation_LimitAndOrder(t *testing.T) {
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	var rows []SessionRow
	for _, s := range []string{"s3", "s1", "s2"} {
		rows = append(rows, sessRow(s, base))
	}
	rep, _ := BuildSessionReport(context.Background(), &fakeSessionReader{rows: rows},
		SessionQuery{From: base.Add(-time.Hour), To: base.Add(time.Hour), Limit: 2})
	if len(rep.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2 (limit)", len(rep.Sessions))
	}
	if rep.Sessions[0].SessionID != "s1" || rep.Sessions[1].SessionID != "s2" {
		t.Errorf("order = %s,%s; want s1,s2", rep.Sessions[0].SessionID, rep.Sessions[1].SessionID)
	}
}

// TestUsageSessions_NilReader501 locks the nil-safe contract.
func TestUsageSessions_NilReader501(t *testing.T) {
	s := &Service{}
	_, err := s.UsageSessions(context.Background(), SessionQuery{})
	if !errors.Is(err, errs.ErrNotWiredYet) {
		t.Fatalf("err = %v, want ErrNotWiredYet", err)
	}
}
