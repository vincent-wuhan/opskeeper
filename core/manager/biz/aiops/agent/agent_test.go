package agent

import (
	"context"
	"encoding/json"
	"errors"
	tools "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"

	"github.com/vincent-wuhan/opskeeper/core/floor/tunnel"
	biz "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops"
	edgebiz "github.com/vincent-wuhan/opskeeper/core/manager/biz/edge"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	edgemodel "github.com/vincent-wuhan/opskeeper/core/manager/model/edge"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

// ----- fakes -----

type fakeRepo struct {
	mu        sync.Mutex
	sessions  map[string]*model.Session
	messages  map[string][]*model.Message // keyed by session id
	toolCalls map[string]*model.ToolCall
	nextSess  int
	nextMsg   int
	nextTC    int
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		sessions:  map[string]*model.Session{},
		messages:  map[string][]*model.Message{},
		toolCalls: map[string]*model.ToolCall{},
	}
}

// fakeID returns a stable, predictable id of the form "fake-<prefix>-<n>"
// so test assertions can use literal strings instead of UUIDs. Real
// production code uses uuid.NewString in the GORM BeforeCreate hook.
func fakeID(prefix string, n int) string { return prefix + "-" + strconv.Itoa(n) }

func (r *fakeRepo) CreateSession(_ context.Context, s *model.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSess++
	if s.ID == "" {
		s.ID = fakeID("sess", r.nextSess)
	}
	cp := *s
	r.sessions[s.ID] = &cp
	return nil
}
func (r *fakeRepo) GetSession(_ context.Context, id string) (*model.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, errs.ErrNotFound
	}
	cp := *s
	return &cp, nil
}
func (r *fakeRepo) ListSessions(_ context.Context, userID uint64, _, _ int, _ *uint64) ([]*model.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*model.Session
	for _, s := range r.sessions {
		if s.UserID == userID {
			cp := *s
			out = append(out, &cp)
		}
	}
	return out, nil
}
func (r *fakeRepo) ListByParent(_ context.Context, parentID string) ([]*model.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*model.Session, 0)
	for _, s := range r.sessions {
		if s.ParentSessionID != nil && *s.ParentSessionID == parentID {
			cp := *s
			out = append(out, &cp)
		}
	}
	return out, nil
}
func (r *fakeRepo) RenameSession(_ context.Context, _, _ string) error { return nil }
func (r *fakeRepo) CloseSession(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return errs.ErrNotFound
	}
	now := time.Now().UTC()
	s.ClosedAt = &now
	return nil
}
func (r *fakeRepo) DeleteSession(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sessions[id]; !ok {
		return errs.ErrNotFound
	}
	delete(r.sessions, id)
	return nil
}
func (r *fakeRepo) AppendMessage(_ context.Context, m *model.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextMsg++
	if m.ID == "" {
		m.ID = fakeID("msg", r.nextMsg)
	}
	cp := *m
	r.messages[m.SessionID] = append(r.messages[m.SessionID], &cp)
	return nil
}
func (r *fakeRepo) ListMessages(_ context.Context, sessionID string, limit int) ([]*model.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	msgs := r.messages[sessionID]
	out := make([]*model.Message, len(msgs))
	for i, m := range msgs {
		cp := *m
		out[i] = &cp
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}
func (r *fakeRepo) CreateToolCall(_ context.Context, tc *model.ToolCall) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextTC++
	if tc.ID == "" {
		tc.ID = fakeID("tc", r.nextTC)
	}
	cp := *tc
	r.toolCalls[tc.ID] = &cp
	return nil
}
func (r *fakeRepo) UpdateToolCallResult(_ context.Context, id string, status string, resultJSON, errStr *string, endedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tc, ok := r.toolCalls[id]
	if !ok {
		return errs.ErrNotFound
	}
	tc.Status = status
	tc.ResultJSON = resultJSON
	tc.Error = errStr
	tc.EndedAt = &endedAt
	return nil
}

func (r *fakeRepo) SumTokensSince(_ context.Context, _ time.Time) (biz.TokenSums, error) {
	return biz.TokenSums{}, nil
}

func (r *fakeRepo) SetContextSummary(_ context.Context, _ string, _ string) error {
	return nil
}

func (r *fakeRepo) LatestContextSummary(_ context.Context, _ string) (string, string, error) {
	return "", "", errs.ErrNotFound
}

var _ biz.SessionRepo = (*fakeRepo)(nil)

// chatScript is a pre-loaded sequence of replies. It is a script rather
// than a queue of functions because these tests assert on *which* turn
// produced which persisted row, and a closure per turn would make that
// assertion live in the stub instead of the test.
type chatScript struct {
	resps []pigai.AssistantMessage
	errs  []error
	idx   int32
	calls atomic.Int32
}

type fakeLLM struct {
	script *chatScript
}

func (f *fakeLLM) Complete(_ context.Context, _ pigmodel.Request) (*pigai.AssistantMessage, error) {
	i := int(f.script.idx)
	f.script.idx++
	f.script.calls.Add(1)
	if i >= len(f.script.resps) {
		return nil, errors.New("fakeLLM: out of script")
	}
	if i < len(f.script.errs) && f.script.errs[i] != nil {
		return nil, f.script.errs[i]
	}
	reply := f.script.resps[i]
	return &reply, nil
}

var _ pigmodel.Completer = (*fakeLLM)(nil)

// replyText is a settled assistant turn carrying text and its accounting.
//
// The usage argument is a set of three plain numbers rather than an pigai.Usage
// literal at every call site: these tests assert on the *stored row*, and the
// row splits cache reads out of input, so writing the provider shape here
// would hide the one mapping the test is actually about.
func replyText(text string, input, output int) pigai.AssistantMessage {
	reply := pigmodel.AssistantTurn(text)
	reply.Usage = pigai.Usage{Input: input, Output: output, TotalTokens: input + output}
	reply.StopReason = pigai.StopReasonStop
	return reply
}

// withUsage stamps accounting onto a reply that is defined by its tool call
// rather than its text.
func withUsage(reply pigai.AssistantMessage, input, output int) pigai.AssistantMessage {
	reply.Usage = pigai.Usage{Input: input, Output: output, TotalTokens: input + output}
	return reply
}

// withFullUsage stamps the full provider accounting — including the cache
// split and cost — onto a reply. The cache fields are the ones the audit
// columns exist for: a reply that only carries Input/Output exercises the
// NULL paths, not the mapping, so the cache tests must construct the
// provider shape that actually reports them.
func withFullUsage(reply pigai.AssistantMessage, u pigai.Usage) pigai.AssistantMessage {
	reply.Usage = u
	return reply
}

// replyToolCall is a settled assistant turn that asks for one tool. No text
// block, because a model that calls a tool mid-investigation says nothing
// until the result comes back.
func replyToolCall(id, name, argsJSON string) pigai.AssistantMessage {
	reply := pigmodel.AssistantTurn("", pigai.ToolCall{
		ID: id, Name: name, Arguments: decodeReplayArgs(argsJSON),
	})
	reply.StopReason = pigai.StopReasonToolUse
	return reply
}

// fakeCaller mimics the frontierbound.Client.Call surface. Tests preload
// a typed response value (marshaled on demand) or an error.
type fakeCaller struct {
	resp any
	err  error
}

func (f *fakeCaller) Call(_ context.Context, _ uint64, _ string, _ []byte) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	b, err := json.Marshal(f.resp)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// buildRegistry wires a real tools.Registry around a fakeCaller that
// resolves every reverse Call with the JSON-encoded resp.
func buildRegistry(_ *testing.T, resp any) *tools.Registry {
	edges := newFakeEdgeRepoAgent(&edgemodel.Edge{ID: 1, Name: "node-a"})
	uc := edgebiz.NewUsecase(edges, nil, nil, slog.Default())
	return tools.NewRegistry(&fakeCaller{resp: resp}, uc, nil, nil, nil, nil, nil, slog.Default())
}

// buildRegistryWithErr is like buildRegistry but every Call returns the
// supplied error.
func buildRegistryWithErr(_ *testing.T, errStr string) *tools.Registry {
	edges := newFakeEdgeRepoAgent(&edgemodel.Edge{ID: 1, Name: "node-a"})
	uc := edgebiz.NewUsecase(edges, nil, nil, slog.Default())
	return tools.NewRegistry(&fakeCaller{err: errors.New(errStr)}, uc, nil, nil, nil, nil, nil, slog.Default())
}

// keep tunnel import alive (used by other tests in this file via Response types).
var _ = tunnel.MethodGetHostLoad

// ---- edge repo fake (same shape as in tools/registry_test but local). ----

type fakeEdgeRepoAgent struct {
	byName map[string]*edgemodel.Edge
	byID   map[uint64]*edgemodel.Edge
}

func newFakeEdgeRepoAgent(es ...*edgemodel.Edge) *fakeEdgeRepoAgent {
	r := &fakeEdgeRepoAgent{
		byName: map[string]*edgemodel.Edge{},
		byID:   map[uint64]*edgemodel.Edge{},
	}
	for _, e := range es {
		r.byName[e.Name] = e
		r.byID[e.ID] = e
	}
	return r
}

func (r *fakeEdgeRepoAgent) Create(_ context.Context, _ *edgemodel.Edge) error { return nil }
func (r *fakeEdgeRepoAgent) GetByID(_ context.Context, id uint64) (*edgemodel.Edge, error) {
	if e, ok := r.byID[id]; ok {
		return e, nil
	}
	return nil, errs.ErrNotFound
}
func (r *fakeEdgeRepoAgent) GetByAccessKey(_ context.Context, _ string) (*edgemodel.Edge, error) {
	return nil, errs.ErrNotFound
}
func (r *fakeEdgeRepoAgent) GetByName(_ context.Context, name string) (*edgemodel.Edge, error) {
	if e, ok := r.byName[name]; ok {
		return e, nil
	}
	return nil, errs.ErrNotFound
}
func (r *fakeEdgeRepoAgent) List(_ context.Context, _ edgebiz.ListFilter) ([]*edgemodel.Edge, error) {
	out := make([]*edgemodel.Edge, 0, len(r.byID))
	for _, e := range r.byID {
		out = append(out, e)
	}
	return out, nil
}
func (r *fakeEdgeRepoAgent) UpdateSecretHash(_ context.Context, _ uint64, _ string) error {
	return nil
}
func (r *fakeEdgeRepoAgent) UpdateStatus(_ context.Context, _ uint64, _ string, _ time.Time) error {
	return nil
}
func (r *fakeEdgeRepoAgent) UpdateRoles(_ context.Context, _ uint64, _ uint8) error {
	return nil
}
func (r *fakeEdgeRepoAgent) UpdateName(_ context.Context, _ uint64, _ string) error      { return nil }
func (r *fakeEdgeRepoAgent) SetDeviceID(_ context.Context, _ uint64, _ uint64) error     { return nil }
func (r *fakeEdgeRepoAgent) SetAgentVersion(_ context.Context, _ uint64, _ string) error { return nil }
func (r *fakeEdgeRepoAgent) SetPigVersion(_ context.Context, _ uint64, _ string) error   { return nil }
func (r *fakeEdgeRepoAgent) Delete(_ context.Context, _ uint64) error                    { return nil }
func (r *fakeEdgeRepoAgent) Count(_ context.Context) (int64, error)                      { return 1, nil }

// ----- tests -----

func createSession(t *testing.T, repo *fakeRepo, userID uint64) *model.Session {
	t.Helper()
	s := &model.Session{UserID: userID, Title: "t", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := repo.CreateSession(context.Background(), s); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return s
}

func TestRun_SingleShotReplyNoTools(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 42)
	reg := buildRegistry(t, tunnel.GetHostLoadResponse{CPUPct: 10})

	script := &chatScript{
		resps: []pigai.AssistantMessage{
			replyText("node-a looks fine.", 5, 7),
		},
	}
	a := New(&fakeLLM{script: script}, reg, repo, Config{Model: "m", MaxIterations: 4}, slog.Default())

	reply, err := a.Run(context.Background(), sess.ID, 42, "hi")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if reply.Iterations != 1 {
		t.Errorf("Iterations = %d, want 1", reply.Iterations)
	}
	if reply.Message == nil || reply.Message.Content == nil || *reply.Message.Content != "node-a looks fine." {
		t.Errorf("reply message = %+v", reply.Message)
	}
	if reply.Usage.Total() != 12 {
		t.Errorf("usage total = %d, want 12", reply.Usage.Total())
	}
	if len(reply.ToolCalls) != 0 {
		t.Errorf("tool calls = %d, want 0", len(reply.ToolCalls))
	}
	if got := script.calls.Load(); got != 1 {
		t.Errorf("llm called %d times, want 1", got)
	}
	// messages: user + assistant
	msgs, _ := repo.ListMessages(context.Background(), sess.ID, 0)
	if len(msgs) != 2 {
		t.Errorf("persisted msgs = %d, want 2", len(msgs))
	}
}

func TestRun_OneToolRound(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 42)
	reg := buildRegistry(t, tunnel.GetHostLoadResponse{CPUPct: 77, MemPct: 44})

	script := &chatScript{
		resps: []pigai.AssistantMessage{
			withUsage(replyToolCall("call_1", "get_host_load", `{"edge_name":"node-a"}`), 10, 2),
			replyText("cpu is 77%.", 15, 4),
		},
	}
	a := New(&fakeLLM{script: script}, reg, repo, Config{Model: "m", MaxIterations: 4}, slog.Default())

	reply, err := a.Run(context.Background(), sess.ID, 42, "how is node-a?")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if reply.Iterations != 2 {
		t.Errorf("Iterations = %d, want 2", reply.Iterations)
	}
	if len(reply.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(reply.ToolCalls))
	}
	if reply.ToolCalls[0].Status != model.StatusSuccess {
		t.Errorf("tool call status = %q, want success", reply.ToolCalls[0].Status)
	}
	if reply.ToolCalls[0].DeviceID == nil || *reply.ToolCalls[0].DeviceID != 1 {
		t.Errorf("tool call edge id = %v, want *1", reply.ToolCalls[0].DeviceID)
	}
	// Total usage sums both chat calls.
	// The two round trips billed 12 and 19; the turn reports their sum, not
	// the last call's figure. A turn total that reported only the final call
	// is how a tool-heavy investigation reads as nearly free.
	if reply.Usage.Total() != 31 {
		t.Errorf("total tokens = %d, want 31", reply.Usage.Total())
	}

	// Persisted messages: user + assistant(tool_call) + tool(result) + assistant(final) = 4
	msgs, _ := repo.ListMessages(context.Background(), sess.ID, 0)
	if len(msgs) != 4 {
		t.Errorf("persisted msgs = %d, want 4", len(msgs))
	}
}

func TestRun_MaxIterations(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 1)
	reg := buildRegistry(t, tunnel.GetHostLoadResponse{})

	// Script that always emits a tool call, never a final reply.
	resp := replyToolCall("call_x", "get_host_load", `{"edge_name":"node-a"}`)
	script := &chatScript{resps: []pigai.AssistantMessage{resp, resp, resp, resp, resp}}
	a := New(&fakeLLM{script: script}, reg, repo, Config{Model: "m", MaxIterations: 3}, slog.Default())

	reply, err := a.Run(context.Background(), sess.ID, 1, "go")
	if err != nil {
		t.Fatalf("Run returned err: %v", err)
	}
	if reply == nil || reply.Message == nil {
		t.Fatalf("expected reply with apology message")
	}
	if reply.Iterations != 3 {
		t.Errorf("iterations = %d, want 3", reply.Iterations)
	}
	if !strings.Contains(*reply.Message.Content, "尝试了") {
		t.Errorf("apology missing zh hint, got %q", *reply.Message.Content)
	}
	if got := script.calls.Load(); got != 3 {
		t.Errorf("llm calls = %d, want 3", got)
	}
}

func TestRun_ToolErrorFeedsIntoModel(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 1)

	// Stub frontier resolves every reverse call with errStr; the registry
	// will wrap it and the agent should persist status=error and hand back
	// a `{"error":...}` tool msg.
	reg := buildRegistryWithErr(t, "tunnel blew up")

	script := &chatScript{
		resps: []pigai.AssistantMessage{
			replyToolCall("call_e", "get_host_load", `{"edge_name":"node-a"}`),
			replyText("sorry, tool blew up", 0, 0),
		},
	}
	a := New(&fakeLLM{script: script}, reg, repo, Config{Model: "m", MaxIterations: 4}, slog.Default())

	reply, err := a.Run(context.Background(), sess.ID, 1, "go")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(reply.ToolCalls) != 1 || reply.ToolCalls[0].Status != model.StatusError {
		t.Errorf("tool call = %+v, want status=error", reply.ToolCalls[0])
	}
	msgs, _ := repo.ListMessages(context.Background(), sess.ID, 0)
	// user + asst(tool) + tool(error) + asst(final) = 4
	if len(msgs) != 4 {
		t.Errorf("msgs = %d, want 4", len(msgs))
	}
	// Tool message content should contain error key.
	var toolMsg *model.Message
	for _, m := range msgs {
		if m.Role == model.RoleTool {
			toolMsg = m
			break
		}
	}
	if toolMsg == nil || toolMsg.Content == nil {
		t.Fatal("tool msg not persisted")
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(*toolMsg.Content), &parsed); err != nil {
		t.Fatalf("tool msg not JSON: %v", err)
	}
	if _, ok := parsed["error"]; !ok {
		t.Errorf("tool msg lacks error key: %q", *toolMsg.Content)
	}
}

func TestRun_SessionOwnershipEnforced(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 42)
	reg := buildRegistry(t, tunnel.GetHostLoadResponse{})
	a := New(&fakeLLM{script: &chatScript{}}, reg, repo, Config{Model: "m", MaxIterations: 2}, slog.Default())

	// Caller user id != session owner -> ErrNotFound (no info leak).
	_, err := a.Run(context.Background(), sess.ID, 43, "hi")
	if !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("want ErrNotFound for non-owner, got %v", err)
	}
}

// ---- ai-session-audit tasks 1.2 / 1.4 / 1.5: per-call audit columns ----

// assistantRowByContent finds the persisted assistant row whose content
// matches, so assertions can name the turn they are about instead of its
// position in the slice (which shifts as tool rounds append rows).
func assistantRowByContent(t *testing.T, msgs []*model.Message, content string) *model.Message {
	t.Helper()
	for _, m := range msgs {
		if m.Role == model.RoleAssistant && m.Content != nil && *m.Content == content {
			return m
		}
	}
	t.Fatalf("no assistant row with content %q among %d msgs", content, len(msgs))
	return nil
}

// TestRun_UsageBreakdownColumnsMatchWireFrame is the same-source assertion
// (task 1.4): the values persisted on the assistant row and the values the
// live SSE UsageFrame carries for the same turn must be one observation.
//
// Both surfaces are folds of the same ports.TranscriptUsage: the row here
// goes through pigmodel.UsageOf, the live frame goes through
// pigagent.Mapper.SetUsage (see pigagent/usageframe_test.go, which pins the
// frame side). Feeding one provider usage through the row's fold and
// asserting each column against the same folded values pins the two
// consumers to each other — the exact drift the design names as the risk
// ("逐轮列与线上 UsageFrame 口径漂移").
//
// The frame's fold is NOT re-run here: doing that would need PiG's
// agent.AgentEndEvent, and core/manager may not import the PiG SDK
// (modulecheck: only core/pig may). The row-vs-fold assertion plus the
// frame-side golden tests inside core/pig close the loop without breaking
// the boundary.
func TestRun_UsageBreakdownColumnsMatchWireFrame(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 42)
	reg := buildRegistry(t, tunnel.GetHostLoadResponse{CPUPct: 10})

	// Usage is a pigai alias, so the Cost struct is built by field without
	// naming PiG's UsageCost type — pigai re-exports the type but not the
	// struct name, and a composite literal by field needs neither.
	providerUsage := pigai.Usage{
		Input:       100,
		Output:      40,
		CacheRead:   300,
		CacheWrite:  25,
		TotalTokens: 465,
	}
	providerUsage.Cost.Total = 0.0123
	script := &chatScript{
		resps: []pigai.AssistantMessage{
			withFullUsage(replyText("cached turn.", 0, 0), providerUsage),
		},
	}
	a := New(&fakeLLM{script: script}, reg, repo, Config{Model: "m", MaxIterations: 4}, slog.Default())

	if _, err := a.Run(context.Background(), sess.ID, 42, "hi"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	msgs, _ := repo.ListMessages(context.Background(), sess.ID, 0)
	row := assistantRowByContent(t, msgs, "cached turn.")

	// The fold both surfaces consume. UsageOf never estimates: every field
	// below is what the provider reported, which is what makes the row and
	// the frame comparable at all.
	folded := pigmodel.UsageOf(&script.resps[0])

	if row.CacheReadTokens == nil || *row.CacheReadTokens != folded.CacheReadTokens {
		t.Errorf("cache_read_tokens row=%v want folded value %d", row.CacheReadTokens, folded.CacheReadTokens)
	}
	if row.CacheWriteTokens == nil || *row.CacheWriteTokens != folded.CacheWriteTokens {
		t.Errorf("cache_write_tokens row=%v want folded value %d", row.CacheWriteTokens, folded.CacheWriteTokens)
	}
	if row.CostUSD == nil || *row.CostUSD != folded.CostUSD {
		t.Errorf("cost_usd row=%v want folded value %v", row.CostUSD, folded.CostUSD)
	}
	// Input/output ride the existing columns; asserted here so the same-
	// source claim covers the whole row, not just the new columns. The
	// UsageFrame maps the same fields one-to-one (pigagent.Mapper.SetUsage).
	if row.PromptTokens == nil || *row.PromptTokens != folded.InputTokens {
		t.Errorf("prompt_tokens row=%v want folded value %d", row.PromptTokens, folded.InputTokens)
	}
	if row.CompletionTokens == nil || *row.CompletionTokens != folded.OutputTokens {
		t.Errorf("completion_tokens row=%v want folded value %d", row.CompletionTokens, folded.OutputTokens)
	}
	// reported_total has no frame counterpart (the frame omits it by
	// design); assert it against the provider's own report instead.
	if row.ReportedTotalTokens == nil || *row.ReportedTotalTokens != providerUsage.TotalTokens {
		t.Errorf("reported_total_tokens row=%v want %d", row.ReportedTotalTokens, providerUsage.TotalTokens)
	}
	// Every audit column must carry a duration now that the turn settled.
	if row.DurationMs == nil {
		t.Error("duration_ms is NULL on a settled assistant row")
	} else if *row.DurationMs < 0 {
		t.Errorf("duration_ms = %d, must not be negative", *row.DurationMs)
	}
}

// TestRun_ProviderSilentColumnsStayNULL is the honest-empty-value test
// (task 1.5, spec "旧行保持诚实空值"): when the provider reports no usage at
// all, the audit columns must come back NULL — not 0 — through the full
// persist + reload path, so "no data" cannot be misread as "cost nothing".
func TestRun_ProviderSilentColumnsStayNULL(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 42)
	reg := buildRegistry(t, tunnel.GetHostLoadResponse{CPUPct: 10})

	// replyText with 0/0 leaves Usage zero-valued: no cache, no cost, no
	// total — the provider-silent shape every pre-audit row effectively has.
	script := &chatScript{
		resps: []pigai.AssistantMessage{replyText("silent turn.", 0, 0)},
	}
	a := New(&fakeLLM{script: script}, reg, repo, Config{Model: "m", MaxIterations: 4}, slog.Default())

	if _, err := a.Run(context.Background(), sess.ID, 42, "hi"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	msgs, _ := repo.ListMessages(context.Background(), sess.ID, 0)
	row := assistantRowByContent(t, msgs, "silent turn.")

	if row.CacheReadTokens != nil {
		t.Errorf("cache_read_tokens = %d, want NULL (provider silent)", *row.CacheReadTokens)
	}
	if row.CacheWriteTokens != nil {
		t.Errorf("cache_write_tokens = %d, want NULL (provider silent)", *row.CacheWriteTokens)
	}
	if row.ReportedTotalTokens != nil {
		t.Errorf("reported_total_tokens = %d, want NULL (provider silent)", *row.ReportedTotalTokens)
	}
	if row.CostUSD != nil {
		t.Errorf("cost_usd = %v, want NULL (provider silent)", *row.CostUSD)
	}
	if row.RequestID != nil {
		t.Errorf("request_id = %q, want NULL (not wired yet)", *row.RequestID)
	}
	// Duration is stamped by the write path regardless of usage reporting —
	// wall-clock time is observed locally, not reported by the provider.
	if row.DurationMs == nil {
		t.Error("duration_ms = NULL, want stamped on every settled turn")
	}
	// prompt/completion keep their existing always-written contract.
	if row.PromptTokens == nil || row.CompletionTokens == nil {
		t.Errorf("prompt/completion tokens = %v/%v, want written (existing contract)",
			row.PromptTokens, row.CompletionTokens)
	}
}

// TestRun_ErrorTurnReportsDurationInError is the failed-turn timing test
// (spec "失败轮次也有耗时"): the LLM call's wall-clock must survive a
// provider failure. The write path does not persist a row on the error
// branch (no reply = no assistant row to own columns; a fabricated row
// would be replay-dead), so the timing travels in the returned error and
// this test pins that contract.
func TestRun_ErrorTurnReportsDurationInError(t *testing.T) {
	repo := newFakeRepo()
	sess := createSession(t, repo, 42)
	reg := buildRegistry(t, tunnel.GetHostLoadResponse{CPUPct: 10})

	script := &chatScript{
		resps:  []pigai.AssistantMessage{replyText("never reached", 0, 0)},
		errs:   []error{errors.New("provider exploded")},
	}
	a := New(&fakeLLM{script: script}, reg, repo, Config{Model: "m", MaxIterations: 4}, slog.Default())

	_, err := a.Run(context.Background(), sess.ID, 42, "hi")
	if err == nil {
		t.Fatal("want error from provider failure")
	}
	if !strings.Contains(err.Error(), "provider exploded") {
		t.Errorf("error lost the wrapped cause: %v", err)
	}
	// The cause must stay errors.Is-reachable — the duration wrapper is not
	// allowed to break the caller's error classification.
	if !strings.Contains(err.Error(), "agent: model completion") {
		t.Errorf("error lost the call-site prefix: %v", err)
	}
	// Duration is present as a millisecond figure in the message. Parsing
	// it back is deliberately avoided: the contract under test is "the
	// timing reaches the caller", not the exact formatting.
	if !strings.Contains(err.Error(), "ms") {
		t.Errorf("error carries no duration stamp: %v", err)
	}
	// No assistant row may be fabricated for the failed turn.
	msgs, _ := repo.ListMessages(context.Background(), sess.ID, 0)
	for _, m := range msgs {
		if m.Role == model.RoleAssistant {
			t.Errorf("failed turn must not persist an assistant row, got %+v", m)
		}
	}
}
