package aiops

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	biz "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// traceSessions is a SessionRepo double that serves a fixed session +
// message list for the trace service tests.
type traceSessions struct {
	sessions map[string]*model.Session
	msgs     map[string][]*model.Message
	kids     map[string][]*model.Session
}

func (m *traceSessions) GetSession(_ context.Context, id string) (*model.Session, error) {
	s, ok := m.sessions[id]
	if !ok {
		return nil, errs.ErrNotFound
	}
	return s, nil
}

func (m *traceSessions) ListMessages(_ context.Context, sessionID string, _ int) ([]*model.Message, error) {
	return m.msgs[sessionID], nil
}

func (m *traceSessions) ListByParent(_ context.Context, parentID string) ([]*model.Session, error) {
	return m.kids[parentID], nil
}

// The remaining SessionRepo methods are dead weight for the trace path;
// the service never calls them here.
func (m *traceSessions) CreateSession(context.Context, *model.Session) error { return nil }
func (m *traceSessions) ListSessions(context.Context, uint64, int, int, *uint64) ([]*model.Session, error) {
	return nil, nil
}
func (m *traceSessions) CloseSession(context.Context, string) error     { return nil }
func (m *traceSessions) RenameSession(context.Context, string, string) error { return nil }
func (m *traceSessions) DeleteSession(context.Context, string) error    { return nil }
func (m *traceSessions) AppendMessage(context.Context, *model.Message) error {
	return nil
}
func (m *traceSessions) CreateToolCall(context.Context, *model.ToolCall) error { return nil }
func (m *traceSessions) UpdateToolCallResult(context.Context, string, string, *string, *string, time.Time) error {
	return nil
}
func (m *traceSessions) SumTokensSince(context.Context, time.Time) (biz.TokenSums, error) {
	return biz.TokenSums{}, nil
}
func (m *traceSessions) SetContextSummary(_ context.Context, _ string, _ string) error {
	return nil
}

func (m *traceSessions) LatestContextSummary(_ context.Context, _ string) (string, string, error) {
	return "", "", errs.ErrNotFound
}

// seedSession returns a repo with one session owned by uid.
func seedSession(uid uint64) *traceSessions {
	return &traceSessions{
		sessions: map[string]*model.Session{
			"s1": {ID: "s1", UserID: uid, Title: "audit me"},
		},
		msgs: map[string][]*model.Message{},
		kids: map[string][]*model.Session{},
	}
}

// msg builds a message row for a repo. defaults to role=assistant.
func (m *traceSessions) msg(id string, role string, mutate func(*model.Message)) *model.Message {
	if role == "" {
		role = model.RoleAssistant
	}
	row := &model.Message{ID: id, SessionID: "s1", Role: role, CreatedAt: time.Now().UTC()}
	if mutate != nil {
		mutate(row)
	}
	m.msgs["s1"] = append(m.msgs["s1"], row)
	return row
}

func intPtr(v int) *int { return &v }

func i64Ptr(v int64) *int64    { return &v }
func f64Ptr(v float64) *float64 { return &v }
func strPtr(v string) *string  { return &v }

// assertNil asserts a typed pointer is nil. Reflection is required:
// passing a nil *TraceTokens as `any` produces a non-nil interface
// value carrying a typed nil, which a plain `!= nil` check would
// misread as "present".
func assertNil(t *testing.T, name string, got any) {
	t.Helper()
	if v := reflect.ValueOf(got); v.Kind() == reflect.Pointer && !v.IsNil() {
		t.Errorf("%s: expected absent (nil), got %v", name, v.Interface())
	}
}

func assertEqInt(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s: expected %d, got absent", name, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %d, want %d", name, *got, want)
	}
}

func assertEqFloat(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s: expected %v, got absent", name, want)
		return
	}
	if diff := *got - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("%s = %v, want %v", name, *got, want)
	}
}

// ---------------------------------------------------------------------------
// SessionTrace: authorization
// ---------------------------------------------------------------------------

func TestSessionTrace_OwnerSeesTimeline(t *testing.T) {
	store := seedSession(7)
	store.msg("m1", "", nil)
	svc := NewWithKernel(nil, nil, KernelLegacy, store, nil, nil)

	out, err := svc.SessionTrace(context.Background(), Caller{UserID: 7}, "s1")
	if err != nil {
		t.Fatalf("SessionTrace: %v", err)
	}
	if out.SessionID != "s1" || len(out.Turns) != 1 || out.Turns[0].MessageID != "m1" {
		t.Fatalf("trace = %+v", out)
	}
}

func TestSessionTrace_NonOwnerGetsNotFound(t *testing.T) {
	store := seedSession(7)
	store.msg("m1", "", nil)
	svc := NewWithKernel(nil, nil, KernelLegacy, store, nil, nil)

	// Same semantics as ListMessages: non-owner, non-admin → ErrNotFound
	// (404), never ErrForbidden — no existence leak.
	_, err := svc.SessionTrace(context.Background(), Caller{UserID: 99}, "s1")
	if !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSessionTrace_AdminReadsForeignSession(t *testing.T) {
	store := seedSession(7)
	store.msg("m1", "", nil)
	svc := NewWithKernel(nil, nil, KernelLegacy, store, nil, nil)

	out, err := svc.SessionTrace(context.Background(), Caller{UserID: 1, Role: RoleAdmin}, "s1")
	if err != nil {
		t.Fatalf("admin trace: %v", err)
	}
	if len(out.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(out.Turns))
	}
}

func TestSessionTrace_MissingSession(t *testing.T) {
	svc := NewWithKernel(nil, nil, KernelLegacy, seedSession(7), nil, nil)
	_, err := svc.SessionTrace(context.Background(), Caller{UserID: 7}, "nope")
	if !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// ---------------------------------------------------------------------------
// buildSessionTrace: aggregates
// ---------------------------------------------------------------------------

func TestTraceAggregates_SumsAndRatio(t *testing.T) {
	// Two turns + one user row + tool calls.
	msgs := []*model.Message{
		{ID: "u1", Role: model.RoleUser, CreatedAt: time.Now().UTC()},
		{
			ID: "a1", Role: model.RoleAssistant,
			PromptTokens: intPtr(100), CompletionTokens: intPtr(50),
			CacheReadTokens: intPtr(200), CacheWriteTokens: intPtr(10),
			ReportedTotalTokens: intPtr(360), CostUSD: f64Ptr(0.5), DurationMs: i64Ptr(800),
			CreatedAt: time.Now().UTC(),
		},
		{
			ID: "a2", Role: model.RoleAssistant,
			PromptTokens: intPtr(80), CompletionTokens: intPtr(30),
			CacheReadTokens: intPtr(100), CacheWriteTokens: intPtr(0),
			CostUSD: f64Ptr(0.25), DurationMs: i64Ptr(400),
			CreatedAt: time.Now().UTC().Add(2 * time.Second),
			ToolCalls: []model.ToolCall{
				{ID: "tc1", ToolName: "cloud_bash", Status: model.StatusSuccess,
					StartedAt: time.Now().UTC(), EndedAt: ptrTime(time.Now().UTC().Add(120 * time.Millisecond))},
				{ID: "tc2", ToolName: "alert_query", Status: model.StatusError,
					StartedAt: time.Now().UTC(), Error: strPtr("boom")},
			},
		},
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	agg := trace.Aggregates

	if agg.Turns != 2 || agg.LLMCalls != 2 {
		t.Errorf("turns/llm_calls = %d/%d, want 2/2", agg.Turns, agg.LLMCalls)
	}
	if agg.ToolCalls != 2 {
		t.Errorf("tool_calls = %d, want 2", agg.ToolCalls)
	}
	if agg.TokensTotal == nil {
		t.Fatal("tokens_total absent, want present")
	}
	assertEqInt(t, "tokens_total.input", agg.TokensTotal.Input, 180)
	assertEqInt(t, "tokens_total.output", agg.TokensTotal.Output, 80)
	assertEqInt(t, "tokens_total.cache_read", agg.TokensTotal.CacheRead, 300)
	assertEqInt(t, "tokens_total.cache_write", agg.TokensTotal.CacheWrite, 10)
	assertEqInt(t, "tokens_total.reported_total", agg.TokensTotal.ReportedTotal, 360)
	assertEqFloat(t, "cost_total", agg.CostTotal, 0.75)
	// ratio = 300 / (180 + 300 + 10) = 0.61016949...
	if agg.CacheHitRatio == nil {
		t.Fatal("cache_hit_ratio absent, want present")
	}
	want := 300.0 / 490.0
	if diff := *agg.CacheHitRatio - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("cache_hit_ratio = %v, want %v", *agg.CacheHitRatio, want)
	}
	if agg.WallMs == nil {
		t.Fatal("wall_ms absent, want present (two turns)")
	}

	// Per-turn projection: seq numbers 1..2 over assistant rows only;
	// the interleaved user row must not consume a seq.
	if trace.Turns[0].Seq != 1 || trace.Turns[1].Seq != 2 {
		t.Errorf("seqs = %d,%d want 1,2", trace.Turns[0].Seq, trace.Turns[1].Seq)
	}
	if trace.Turns[1].Model != nil {
		t.Errorf("model should be absent when column is NULL, got %q", *trace.Turns[1].Model)
	}
	t2 := trace.Turns[1]
	if t2.Tokens == nil || t2.Tokens.Input == nil || *t2.Tokens.Input != 80 {
		t.Errorf("turn2 tokens.input = %+v, want 80", t2.Tokens)
	}
	if len(t2.ToolCalls) != 2 {
		t.Fatalf("turn2 tool_calls = %d, want 2", len(t2.ToolCalls))
	}
	if t2.ToolCalls[0].DurationMs == nil || *t2.ToolCalls[0].DurationMs != 120 {
		t.Errorf("tc1 duration = %v, want 120", t2.ToolCalls[0].DurationMs)
	}
	if t2.ToolCalls[1].Error == nil || *t2.ToolCalls[1].Error != "boom" {
		t.Errorf("tc2 error = %v, want boom", t2.ToolCalls[1].Error)
	}
	if t2.ToolCalls[1].DurationMs != nil {
		t.Errorf("tc2 (error, no ended_at) duration should be absent, got %d", *t2.ToolCalls[1].DurationMs)
	}
}

func TestTraceAggregates_NullRowsProduceNoRatio(t *testing.T) {
	// Spec 场景 "无缓存数据不造假": every row NULL on the audit columns
	// (upgrade-prior rows) → no tokens_total, no ratio, no cost, no wall.
	msgs := []*model.Message{
		{ID: "a1", Role: model.RoleAssistant, CreatedAt: time.Now().UTC()},
		{ID: "a2", Role: model.RoleAssistant, CreatedAt: time.Now().UTC()},
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	agg := trace.Aggregates

	if agg.Turns != 2 || agg.LLMCalls != 2 {
		t.Errorf("turns/llm_calls = %d/%d, want 2/2", agg.Turns, agg.LLMCalls)
	}
	assertNil(t, "tokens_total", agg.TokensTotal)
	assertNil(t, "cache_hit_ratio", agg.CacheHitRatio)
	assertNil(t, "cost_total", agg.CostTotal)
	turn := trace.Turns[0]
	assertNil(t, "turn.tokens", turn.Tokens)
	assertNil(t, "turn.cost_usd", turn.CostUSD)
	assertNil(t, "turn.duration_ms", turn.DurationMs)
	assertNil(t, "turn.request_id", turn.RequestID)
	assertNil(t, "turn.model", turn.Model)
}

func TestTraceAggregates_PartialNullNoZero(t *testing.T) {
	// One observed row + one NULL row: sums cover only the observed one,
	// but a component NULL across ALL rows must stay absent — never a 0.
	now := time.Now().UTC()
	msgs := []*model.Message{
		{
			ID: "a1", Role: model.RoleAssistant,
			PromptTokens: intPtr(10), CompletionTokens: intPtr(5),
			// no cache columns at all
			CreatedAt: now,
		},
		{ID: "a2", Role: model.RoleAssistant, CreatedAt: now}, // fully NULL
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	agg := trace.Aggregates

	if agg.TokensTotal == nil {
		t.Fatal("tokens_total absent, want input/output present")
	}
	assertEqInt(t, "input", agg.TokensTotal.Input, 10)
	assertEqInt(t, "output", agg.TokensTotal.Output, 5)
	assertNil(t, "cache_read", agg.TokensTotal.CacheRead)
	assertNil(t, "cache_write", agg.TokensTotal.CacheWrite)
	assertNil(t, "cache_hit_ratio", agg.CacheHitRatio)
	assertNil(t, "cost_total", agg.CostTotal)
}

func TestTraceAggregates_ZeroObservedIsZeroNotAbsent(t *testing.T) {
	// The inverse case of the NULL story: an OBSERVED zero (provider
	// reported cache_read=0 — happens with caching providers that read
	// nothing) is a fact and must be reported as 0, not folded into
	// "absent". Only the write path folds 0 to NULL (intPtrIfPositive);
	// a stored 0 is an honest observed zero.
	msgs := []*model.Message{
		{
			ID: "a1", Role: model.RoleAssistant,
			PromptTokens: intPtr(10), CompletionTokens: intPtr(5),
			CacheReadTokens: intPtr(0), CacheWriteTokens: intPtr(0),
			CostUSD: f64Ptr(0), DurationMs: i64Ptr(0),
			CreatedAt: time.Now().UTC(),
		},
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	agg := trace.Aggregates
	if agg.TokensTotal == nil || agg.TokensTotal.CacheRead == nil || *agg.TokensTotal.CacheRead != 0 {
		t.Fatalf("cache_read = %+v, want observed 0", agg.TokensTotal)
	}
	// ratio: all three components observed, but denom = 15 > 0 and
	// cache_read = 0 → an honest 0%.
	assertEqFloat(t, "cache_hit_ratio", agg.CacheHitRatio, 0)
	assertEqFloat(t, "cost_total", agg.CostTotal, 0)
}

func TestTraceAggregates_ZeroDenominatorNoRatio(t *testing.T) {
	// All three cache/input components observed but the denominator is
	// 0 (every observed value 0): division would NaN — ratio absent.
	msgs := []*model.Message{
		{
			ID: "a1", Role: model.RoleAssistant,
			PromptTokens: intPtr(0), CacheReadTokens: intPtr(0), CacheWriteTokens: intPtr(0),
			CreatedAt: time.Now().UTC(),
		},
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	assertNil(t, "cache_hit_ratio", trace.Aggregates.CacheHitRatio)
}

func TestTrace_WallMsSingleTurnWithoutDurationAbsent(t *testing.T) {
	// One turn, no duration: no honest wall clock exists → absent.
	msgs := []*model.Message{
		{ID: "a1", Role: model.RoleAssistant, CreatedAt: time.Now().UTC()},
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	assertNil(t, "wall_ms", trace.Aggregates.WallMs)
}

func TestTrace_WallMsSingleTurnWithDuration(t *testing.T) {
	// One turn with duration 800ms → wall_ms = 800 (the call IS the wall).
	msgs := []*model.Message{
		{ID: "a1", Role: model.RoleAssistant, DurationMs: i64Ptr(800), CreatedAt: time.Now().UTC()},
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	assertEqInt(t, "wall_ms", trace.Aggregates.WallMs, 800)
}

func TestTrace_CapabilitiesFlagAndRole(t *testing.T) {
	msgs := []*model.Message{{ID: "a1", Role: model.RoleAssistant, CreatedAt: time.Now().UTC()}}
	cases := []struct {
		name        string
		isAdmin     bool
		dumpEnabled bool
		wantDump    bool
		wantRead    bool
	}{
		{"flag off admin", true, false, false, false},
		{"flag off user", false, false, false, false},
		{"flag on user", false, true, true, false},
		{"flag on admin", true, true, true, true},
	}
	for _, c := range cases {
		trace := buildSessionTrace("s1", msgs, nil, c.isAdmin, c.dumpEnabled)
		if trace.Capabilities.DumpEnabled != c.wantDump {
			t.Errorf("%s: dump_enabled = %v, want %v", c.name, trace.Capabilities.DumpEnabled, c.wantDump)
		}
		if trace.Capabilities.CanReadDump != c.wantRead {
			t.Errorf("%s: can_read_dump = %v, want %v", c.name, trace.Capabilities.CanReadDump, c.wantRead)
		}
	}
}

func TestTrace_ChildrenOneLevel(t *testing.T) {
	msgs := []*model.Message{{ID: "a1", Role: model.RoleAssistant, CreatedAt: time.Now().UTC()}}
	closed := time.Now().UTC()
	kids := []*model.Session{
		{ID: "k1", AgentID: strPtr("incident-investigator"), Title: "RCA 1", CreatedAt: time.Now().UTC()},
		{ID: "k2", Title: "worker 2", ClosedAt: &closed, CreatedAt: time.Now().UTC()},
	}
	trace := buildSessionTrace("s1", msgs, kids, false, false)
	if len(trace.Children) != 2 {
		t.Fatalf("children = %d, want 2", len(trace.Children))
	}
	c1 := trace.Children[0]
	if c1.SessionID != "k1" || c1.Agent == nil || *c1.Agent != "incident-investigator" || c1.Title != "RCA 1" {
		t.Errorf("child1 = %+v", c1)
	}
	if c1.Status != "open" {
		t.Errorf("child1 status = %q, want open", c1.Status)
	}
	if trace.Children[1].Status != "closed" {
		t.Errorf("child2 status = %q, want closed", trace.Children[1].Status)
	}
	if trace.Children[1].Agent != nil {
		t.Errorf("child2 agent should be absent, got %q", *trace.Children[1].Agent)
	}
}

// ---------------------------------------------------------------------------
// ReadCallDump: the gate chain
// ---------------------------------------------------------------------------

// fakeDumpReader is a DumpReader test double.
type fakeDumpReader struct {
	view       *DumpView
	err        error
	lastCallID string
}

func (f *fakeDumpReader) ReadByMessageID(_ context.Context, messageID string) (*DumpView, error) {
	f.lastCallID = messageID
	return f.view, f.err
}

func TestReadCallDump_GateMatrix(t *testing.T) {
	newStore := func() *traceSessions {
		s := seedSession(7)
		s.msg("m1", "", nil)
		return s
	}
	view := &DumpView{DumpID: "d1", SessionID: "s1"}

	cases := []struct {
		name    string
		caller  Caller
		flag    func(context.Context) bool
		reader  DumpReader
		wantErr error
	}{
		{
			name:    "owner non-admin flag on → 404 (admin-only)",
			caller:  Caller{UserID: 7},
			flag:    func(context.Context) bool { return true },
			reader:  &fakeDumpReader{view: view},
			wantErr: errs.ErrNotFound,
		},
		{
			name:    "non-owner admin flag on → dump readable",
			caller:  Caller{UserID: 1, Role: RoleAdmin},
			flag:    func(context.Context) bool { return true },
			reader:  &fakeDumpReader{view: view},
			wantErr: nil,
		},
		{
			name:    "non-owner non-admin flag on → 404 (session gate first)",
			caller:  Caller{UserID: 99},
			flag:    func(context.Context) bool { return true },
			reader:  &fakeDumpReader{view: view},
			wantErr: errs.ErrNotFound,
		},
		{
			name:    "admin flag off → 404",
			caller:  Caller{UserID: 1, Role: RoleAdmin},
			flag:    func(context.Context) bool { return false },
			reader:  &fakeDumpReader{view: view},
			wantErr: errs.ErrNotFound,
		},
		{
			name:    "admin flag provider nil → 404",
			caller:  Caller{UserID: 1, Role: RoleAdmin},
			flag:    nil,
			reader:  &fakeDumpReader{view: view},
			wantErr: errs.ErrNotFound,
		},
		{
			name:    "admin flag on reader nil → 404",
			caller:  Caller{UserID: 1, Role: RoleAdmin},
			flag:    func(context.Context) bool { return true },
			reader:  nil,
			wantErr: errs.ErrNotFound,
		},
		{
			name:    "admin flag on, row missing → 404",
			caller:  Caller{UserID: 1, Role: RoleAdmin},
			flag:    func(context.Context) bool { return true },
			reader:  &fakeDumpReader{err: ErrDumpUnavailable},
			wantErr: errs.ErrNotFound,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc := NewWithKernel(nil, nil, KernelLegacy, newStore(), nil, nil)
			if c.flag != nil {
				svc.SetDumpFlagProvider(c.flag)
			}
			if c.reader != nil {
				svc.SetDumpReader(c.reader)
			}
			out, err := svc.ReadCallDump(context.Background(), c.caller, "s1", "m1")
			if c.wantErr == nil {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				if out.DumpID != "d1" {
					t.Errorf("dump id = %q, want d1", out.DumpID)
				}
				return
			}
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if out != nil {
				t.Errorf("view returned alongside error: %+v", out)
			}
		})
	}
}

func TestReadCallDump_CrossSessionRejected(t *testing.T) {
	store := seedSession(7)
	store.msg("m1", "", nil)
	svc := NewWithKernel(nil, nil, KernelLegacy, store, nil, nil)
	svc.SetDumpFlagProvider(func(context.Context) bool { return true })
	// The dump row carries a DIFFERENT session id than the route — the
	// caller must not cross-read s2's dump through s1's route.
	svc.SetDumpReader(&fakeDumpReader{view: &DumpView{DumpID: "d1", SessionID: "s2"}})

	_, err := svc.ReadCallDump(context.Background(), Caller{UserID: 1, Role: RoleAdmin}, "s1", "m1")
	if !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound for cross-session dump", err)
	}
}

func TestReadCallDump_StorageErrorPropagates(t *testing.T) {
	store := seedSession(7)
	store.msg("m1", "", nil)
	svc := NewWithKernel(nil, nil, KernelLegacy, store, nil, nil)
	svc.SetDumpFlagProvider(func(context.Context) bool { return true })
	boom := errors.New("db gone")
	svc.SetDumpReader(&fakeDumpReader{err: boom})

	_, err := svc.ReadCallDump(context.Background(), Caller{UserID: 1, Role: RoleAdmin}, "s1", "m1")
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped storage error", err)
	}
}

// ---------------------------------------------------------------------------
// ServiceDumpReader adapter
// ---------------------------------------------------------------------------

func TestServiceDumpReader_UnwiredIsUnavailable(t *testing.T) {
	var r *ServiceDumpReader
	_, err := r.ReadByMessageID(context.Background(), "m1")
	if !errors.Is(err, ErrDumpUnavailable) {
		t.Fatalf("err = %v, want ErrDumpUnavailable", err)
	}
}

func TestServiceDumpReader_MapsNotFoundToUnavailable(t *testing.T) {
	r := NewServiceDumpReader(dumpReadRepoFake{err: errs.ErrNotFound})
	_, err := r.ReadByMessageID(context.Background(), "m1")
	if !errors.Is(err, ErrDumpUnavailable) {
		t.Fatalf("err = %v, want ErrDumpUnavailable", err)
	}
}

func TestServiceDumpReader_ProjectsRow(t *testing.T) {
	now := time.Now().UTC()
	dur := int64(42)
	row := &model.CallDump{
		ID:            "d1",
		SessionID:     "s1",
		MessageID:     strPtr("m1"),
		TS:            now,
		Provider:      "openai",
		Model:         "gpt-4o",
		URL:           "https://api.openai.com/v1/chat/completions",
		Status:        model.DumpStatusOK,
		DurationMs:    &dur,
		PayloadSha256: "abc",
	}
	r := NewServiceDumpReader(dumpReadRepoFake{row: row})
	v, err := r.ReadByMessageID(context.Background(), "m1")
	if err != nil {
		t.Fatalf("ReadByMessageID: %v", err)
	}
	if v.DumpID != "d1" || v.Provider != "openai" || !v.Truncated == false {
		t.Errorf("view = %+v", v)
	}
	if v.TransportMeta == nil || v.TransportMeta.Method != "POST" || v.TransportMeta.URL != row.URL {
		t.Errorf("transport meta = %+v", v.TransportMeta)
	}
	if v.Payload != nil {
		t.Errorf("payload should be absent when row has none, got %d bytes", len(*v.Payload))
	}
}

func TestDumpViewOf_TruncatedRowNoPayload(t *testing.T) {
	row := &model.CallDump{
		ID: "d2", Truncated: true, Status: model.DumpStatusError,
		Error: strPtr("boom"),
	}
	v := dumpViewOf(row)
	if !v.Truncated {
		t.Error("truncated flag lost")
	}
	if v.Payload != nil {
		t.Error("truncated row must project no payload")
	}
	if v.TransportMeta == nil || v.TransportMeta.Error != "boom" {
		t.Errorf("transport meta = %+v", v.TransportMeta)
	}
}

// dumpReadRepoFake stands in for *store.CallDumpRepo behind the adapter.
type dumpReadRepoFake struct {
	row *model.CallDump
	err error
}

func (f dumpReadRepoFake) ReadByMessageID(context.Context, string) (*model.CallDump, error) {
	return f.row, f.err
}

func ptrTime(t time.Time) *time.Time { return &t }

// TestTraceJSON_NullTurnOmitsFields locks the omitempty contract at the
// wire layer: an upgrade-prior (all-NULL) row must serialise a turn
// WITHOUT the audit keys and aggregates WITHOUT cache_hit_ratio /
// tokens_total / cost_total. The FE renders absence as 无数据; a
// present-but-zero key would read as an observed zero. Spec 场景
// "无缓存数据不造假" pinned at the byte level, not just the struct.
func TestTraceJSON_NullTurnOmitsFields(t *testing.T) {
	msgs := []*model.Message{
		{ID: "a1", Role: model.RoleAssistant, CreatedAt: time.Now().UTC()},
	}
	trace := buildSessionTrace("s1", msgs, nil, false, false)
	b, err := json.Marshal(trace)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(b)
	for _, banned := range []string{
		`"cost_usd"`, `"duration_ms"`, `"request_id"`, `"tokens"`,
		`"cache_hit_ratio"`, `"tokens_total"`, `"cost_total"`, `"wall_ms"`,
	} {
		if strings.Contains(s, banned) {
			t.Errorf("NULL row emitted %s in %s", banned, s)
		}
	}
	for _, want := range []string{
		`"seq":1`, `"message_id":"a1"`, `"role":"assistant"`,
		`"turns"`, `"aggregates"`, `"children"`, `"capabilities"`,
		`"dump_enabled"`, `"can_read_dump"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
}
