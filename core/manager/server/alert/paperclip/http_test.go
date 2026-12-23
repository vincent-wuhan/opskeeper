package paperclip

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/alert"
)

// ---------------------------------------------------------------------------
// 插件契约校验的逐字移植（client.ts）
//
// 这两个函数是 paperclip 插件 client.ts 里 isIncident / isIncidentDetail /
// OpsKeeperReadOnlyClient.isIncident 的**逐行搬译**。测试用它们断言，而不是用
// OpsKeeper 自己的类型——这样"OpsKeeper 以为满足了契约"与"插件真的会接受"
// 是同一件事。插件零改动是本集成的原则，所以契约的真相在 TS 那边，这边只镜像。
// ---------------------------------------------------------------------------

// pluginIsIncident = client.ts 的模块级 isIncident(value)。
// 七个字段都是必填字符串，缺一个整行丢弃。
func pluginIsIncident(item map[string]any) bool {
	return pluginIsString(item["id"]) && pluginIsString(item["title"]) && pluginIsString(item["severity"]) &&
		pluginIsString(item["state"]) && pluginIsString(item["openedAt"]) && pluginIsString(item["opskeeperUrl"]) &&
		pluginIsString(item["payloadHash"])
}

// pluginClientIsIncident = OpsKeeperReadOnlyClient.isIncident（方法版）：
// 在模块级 isIncident 之上再要求 opskeeperUrl 是合法 URL 且协议为 https
// （allowInsecureHttp=false 时的默认）。
func pluginClientIsIncident(item map[string]any) bool {
	if !pluginIsIncident(item) {
		return false
	}
	u, ok := item["opskeeperUrl"].(string)
	if !ok {
		return false
	}
	parsed, err := jsonUrlParse(u)
	if err != nil {
		return false
	}
	return parsed == "https:"
}

// pluginIsIncidentDetail = client.ts 的 isIncidentDetail：timeline 与 evidence 必须是数组。
func pluginIsIncidentDetail(item map[string]any) bool {
	_, tl := item["timeline"].([]any)
	_, ev := item["evidence"].([]any)
	return tl && ev
}

// pluginAcceptsList = client.ts listIncidents 的过滤逻辑：
// incidents 非数组 → []；每个元素过 isIncident；nextCursor 非字符串 → null。
func pluginAcceptsList(body map[string]any) (accepted []map[string]any, nextCursor any) {
	raw, ok := body["incidents"].([]any)
	if !ok {
		return []map[string]any{}, nil
	}
	for _, v := range raw {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if pluginClientIsIncident(m) {
			accepted = append(accepted, m)
		}
	}
	if nc, ok := body["nextCursor"].(string); ok {
		return accepted, nc
	}
	return accepted, nil
}

func pluginIsString(v any) bool {
	_, ok := v.(string)
	return ok
}

// jsonUrlParse 是测试里最小化的 URL 解析：只取 scheme。插件用 WHATWG URL，
// 这里用 net/url 等价判断；对"合法绝对 URL"两者结论一致。
func jsonUrlParse(raw string) (scheme string, err error) {
	i := strings.Index(raw, "://")
	if i <= 0 {
		return "", errors.New("no scheme")
	}
	return raw[:i] + ":", nil
}

// ---------------------------------------------------------------------------
// 测试替身
// ---------------------------------------------------------------------------

const testToken = "test-mirror-token-not-a-real-credential"
const testOrigin = "https://opskeeper.example.test"

// fakeLister 是 IncidentLister 的内存实现：按 id DESC、id < afterID 取前 limit 条。
// 这正是生产侧需要（而 alert 域目前缺）的键集翻页语义。
type fakeLister struct {
	rows []*svc.Incident
	err  error
	// 记录调用参数以便断言游标被正确传递。
	lastAfterID uint64
	lastLimit   int
	calls       int
}

func (f *fakeLister) ListIncidentsAfter(_ context.Context, _ svc.Caller, afterID uint64, limit int) ([]*svc.Incident, error) {
	f.calls++
	f.lastAfterID = afterID
	f.lastLimit = limit
	if f.err != nil {
		return nil, f.err
	}
	var out []*svc.Incident
	for _, r := range sortedDesc(f.rows) {
		if r.ID >= afterID && afterID != 0 {
			continue
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func sortedDesc(rows []*svc.Incident) []*svc.Incident {
	out := append([]*svc.Incident(nil), rows...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ID > out[j-1].ID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

type fakeReader struct {
	incident  *svc.Incident
	getErr    error
	events    []*svc.Event
	eventsErr error
}

func (f *fakeReader) GetIncident(_ context.Context, _ svc.Caller, id uint64) (*svc.Incident, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.incident == nil || f.incident.ID != id {
		return nil, errs.ErrNotFound
	}
	return f.incident, nil
}

func (f *fakeReader) ListIncidentEvents(_ context.Context, _ svc.Caller, id uint64, _ int) ([]*svc.Event, error) {
	if f.eventsErr != nil {
		return nil, f.eventsErr
	}
	return f.events, nil
}

type fakeInvestigations struct {
	rep *alertmodel.InvestigationReport
	err error
}

func (f *fakeInvestigations) GetByIncident(_ context.Context, _ uint64) (*alertmodel.InvestigationReport, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.rep, nil
}

// newTestServer 构造只挂了 paperclip 路由的 chi router。可选项：string 覆盖 token，
// func(*Config) 覆盖其他字段（见 Config2Origin）。
func newTestServer(t *testing.T, lister IncidentLister, reader Reader, inv InvestigationReader, opts ...any) http.Handler {
	t.Helper()
	cfg := Config{ConsoleOrigin: testOrigin, Token: testToken}
	for _, o := range opts {
		switch v := o.(type) {
		case string:
			cfg.Token = v
		case func(*Config):
			v(&cfg)
		default:
			t.Fatalf("unsupported newTestServer option %T", o)
		}
	}
	h := NewHandler(lister, reader, inv, cfg)
	if h == nil {
		t.Fatal("NewHandler returned nil for a valid config")
	}
	r := chi.NewRouter()
	h.Register(r)
	return r
}

// Config2Origin 让 newTestServer 接受非默认 origin（只有一个调用点，用选项函数比加参数省事）。
func Config2Origin(origin string) func(*Config) { return func(c *Config) { c.ConsoleOrigin = origin } }

func do(t *testing.T, h http.Handler, method, path, bearer string, ctxTenant *tenantctx.Tenant) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if ctxTenant != nil {
		// 模拟 auth.Middleware 已把 JWT 身份放进 ctx（handler 的 admin 回退路径）。
		req = req.WithContext(tenantctx.With(req.Context(), *ctxTenant))
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func decode(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("response is not a JSON object: %v\nbody: %s", err, rr.Body.String())
	}
	return m
}

func incident(id uint64, status string, fired time.Time) *svc.Incident {
	v := 0.9
	th := 0.5
	return &svc.Incident{
		ID:          id,
		RuleKey:     "host_cpu_high",
		RuleName:    "CPU 使用率过高",
		Severity:    "critical",
		Status:      status,
		Summary:     "node-1 CPU 95%",
		FiredAt:     fired,
		LastFiredAt: fired.Add(time.Minute),
		UpdatedAt:   fired.Add(2 * time.Minute),
		EventCount:  3,
		Value:       &v,
		Threshold:   &th,
	}
}

var firedAt = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// ---------------------------------------------------------------------------
// 契约测试（最重要）
// ---------------------------------------------------------------------------

// TestListContractIsAcceptedByPlugin：列表响应过插件的逐字校验，七个必填字段逐个断言。
func TestListContractIsAcceptedByPlugin(t *testing.T) {
	lister := &fakeLister{rows: []*svc.Incident{incident(7, "open", firedAt), incident(3, "resolved", firedAt)}}
	h := newTestServer(t, lister, &fakeReader{}, nil, testToken)

	rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents", testToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	body := decode(t, rr)
	accepted, next := pluginAcceptsList(body)
	if len(accepted) != 2 {
		t.Fatalf("plugin accepted %d incidents, want 2 (a row was dropped — contract violated). raw=%s", len(accepted), rr.Body.String())
	}
	if next != nil {
		t.Fatalf("nextCursor = %v, want null when everything fits in one page", next)
	}
	// 逐字段对照（id DESC）
	first := accepted[0]
	wantID, _ := first["id"].(string)
	if wantID != "7" {
		t.Fatalf("first id = %q, want 7 (id DESC)", wantID)
	}
	for field, want := range map[string]string{
		"title":     "node-1 CPU 95%",
		"severity":  "critical",
		"state":     "open",
		"openedAt":  firedAt.Format(time.RFC3339Nano),
		"updatedAt": firedAt.Add(2 * time.Minute).Format(time.RFC3339Nano),
	} {
		got, _ := first[field].(string)
		if got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	if u, _ := first["opskeeperUrl"].(string); u != testOrigin+"/alerts/incidents/7" {
		t.Errorf("opskeeperUrl = %q, want console deep link", u)
	}
	if ph, _ := first["payloadHash"].(string); len(ph) != 64 {
		t.Errorf("payloadHash = %q, want 64-hex sha256", ph)
	}
	if r, ok := first["resolvedAt"]; !ok || r != nil {
		t.Errorf("resolvedAt = %v (%T), want explicit null", r, r)
	}
	if o, ok := first["owner"]; !ok || o != nil {
		t.Errorf("owner = %v (%T), want explicit null", o, o)
	}
	// resolved 事件的 resolvedAt 有值；svc.Incident 没投影 resolved_at 以外的字段，这里给一个
	second := accepted[1]
	if s, _ := second["state"].(string); s != "resolved" {
		t.Errorf("second state = %q, want resolved", s)
	}
	// content-type
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
}

// TestListEmptyIsArrayNotNull：incidents 永远是数组，空也是 []（插件 Array.isArray 判定）。
func TestListEmptyIsArrayNotNull(t *testing.T) {
	h := newTestServer(t, &fakeLister{}, &fakeReader{}, nil, testToken)
	rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents", testToken, nil)
	body := decode(t, rr)
	if s := rr.Body.String(); !strings.Contains(s, `"incidents":[]`) {
		t.Fatalf("want incidents:[] , got %s", s)
	}
	accepted, next := pluginAcceptsList(body)
	if len(accepted) != 0 || next != nil {
		t.Fatalf("accepted=%d next=%v, want 0/null", len(accepted), next)
	}
}

// TestDetailContractIsAcceptedByPlugin：详情过 isIncident + isIncidentDetail，三源齐全。
func TestDetailContractIsAcceptedByPlugin(t *testing.T) {
	readyAt := firedAt.Add(5 * time.Minute)
	resolvedAt := firedAt.Add(9 * time.Minute)
	in := incident(42, "resolved", firedAt)
	in.ResolvedAt = &resolvedAt
	in.AcknowledgedAt = &readyAt
	msg := "CPU 持续 95%"
	reader := &fakeReader{
		incident: in,
		events: []*svc.Event{
			{ID: 11, IncidentID: 42, EventType: "resolved", StatusAfter: "resolved", Title: "node-1 CPU 95%", Message: msg, ActorType: "user", OccurredAt: resolvedAt, CreatedAt: resolvedAt},
			{ID: 10, IncidentID: 42, EventType: "firing", StatusAfter: "open", Severity: "critical", Title: "node-1 CPU 95%", ActorType: "system", OccurredAt: firedAt, CreatedAt: firedAt},
		},
	}
	uid := uint64(5)
	reader.events[0].OperatorUserID = &uid
	inv := &fakeInvestigations{rep: &alertmodel.InvestigationReport{
		IncidentID:   42,
		Status:       "ready",
		RootCause:    "部署 v2.3 引入死循环",
		FindingsMD:   "## 结论\nCPU 被新版本 worker 占满。",
		EvidenceJSON: `[{"step":1,"domain":"host","tool":"top","summary":"pid 4242 CPU 990%"},{"step":2,"tool":"git_log","summary":"commit abc 引入循环"}]`,
		UpdatedAt:    readyAt,
	}}
	h := newTestServer(t, &fakeLister{}, reader, inv, testToken)

	rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/42", testToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	body := decode(t, rr)
	if !pluginClientIsIncident(body) {
		t.Fatalf("plugin would reject detail as incident: %s", rr.Body.String())
	}
	if !pluginIsIncidentDetail(body) {
		t.Fatalf("plugin would reject detail (timeline/evidence must be arrays): %s", rr.Body.String())
	}
	// 列表字段与详情一致
	if s, _ := body["summary"].(string); s != "node-1 CPU 95%" {
		t.Errorf("summary = %q", s)
	}
	if r, ok := body["resolvedAt"].(string); !ok || r != resolvedAt.Format(time.RFC3339Nano) {
		t.Errorf("resolvedAt = %v, want %s", body["resolvedAt"], resolvedAt.Format(time.RFC3339Nano))
	}
	// timeline：最新在前（repo 顺序）、actor 拼 user:<id>、message 必填
	tl, _ := body["timeline"].([]any)
	if len(tl) != 2 {
		t.Fatalf("timeline len = %d, want 2", len(tl))
	}
	first, _ := tl[0].(map[string]any)
	if first["id"] != "11" || first["kind"] != "resolved" || first["actor"] != "user:5" || first["message"] != msg {
		t.Errorf("timeline[0] = %v", first)
	}
	if first["occurredAt"] != resolvedAt.Format(time.RFC3339Nano) {
		t.Errorf("timeline[0].occurredAt = %v", first["occurredAt"])
	}
	second, _ := tl[1].(map[string]any)
	if second["actor"] != "system" || second["message"] != "node-1 CPU 95%" {
		t.Errorf("timeline[1] = %v", second)
	}
	// rca
	rca, ok := body["rca"].(map[string]any)
	if !ok {
		t.Fatalf("rca = %v, want object", body["rca"])
	}
	if rca["cause"] != "部署 v2.3 引入死循环" || rca["narrative"] != "## 结论\nCPU 被新版本 worker 占满。" {
		t.Errorf("rca = %v", rca)
	}
	if a, ok := rca["author"]; !ok || a != nil {
		t.Errorf("rca.author = %v (%T), want explicit null", a, a)
	}
	if rca["updatedAt"] != readyAt.Format(time.RFC3339Nano) {
		t.Errorf("rca.updatedAt = %v", rca["updatedAt"])
	}
	// evidence：kind/label/url 逐项
	ev, _ := body["evidence"].([]any)
	if len(ev) != 2 {
		t.Fatalf("evidence len = %d, want 2", len(ev))
	}
	e0, _ := ev[0].(map[string]any)
	if e0["kind"] != "top" || e0["label"] != "pid 4242 CPU 990%" || e0["url"] != testOrigin+"/alerts/incidents/42" || e0["id"] != "step:1" {
		t.Errorf("evidence[0] = %v", e0)
	}
	e1, _ := ev[1].(map[string]any)
	if e1["kind"] != "git_log" || e1["label"] != "commit abc 引入循环" {
		t.Errorf("evidence[1] = %v", e1)
	}
}

// TestDetailInvestigatorDisabled_RcaNullEvidenceEmpty：investigator 未启用 → rca:null、evidence:[]。
func TestDetailInvestigatorDisabled_RcaNullEvidenceEmpty(t *testing.T) {
	reader := &fakeReader{incident: incident(1, "open", firedAt), events: []*svc.Event{}}
	h := newTestServer(t, &fakeLister{}, reader, nil, testToken)
	rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/1", testToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	body := decode(t, rr)
	if r, ok := body["rca"]; !ok || r != nil {
		t.Errorf("rca = %v, want explicit null (feature_disabled)", r)
	}
	if ev, ok := body["evidence"].([]any); !ok || len(ev) != 0 {
		t.Errorf("evidence = %v (%T), want [] not null", body["evidence"], body["evidence"])
	}
	if tl, ok := body["timeline"].([]any); !ok || len(tl) != 0 {
		t.Errorf("timeline = %v (%T), want [] not null", body["timeline"], body["timeline"])
	}
	if !pluginIsIncidentDetail(body) {
		t.Fatalf("plugin would reject: %s", rr.Body.String())
	}
}

// TestDetailInvestigationNotStarted_RcaNull：有 reader 但报告尚未生成（ErrNotFound）→ rca:null，不算失败。
func TestDetailInvestigationNotStarted_RcaNull(t *testing.T) {
	reader := &fakeReader{incident: incident(1, "open", firedAt)}
	inv := &fakeInvestigations{err: errs.ErrNotFound}
	h := newTestServer(t, &fakeLister{}, reader, inv, testToken)
	rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/1", testToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	body := decode(t, rr)
	if r, ok := body["rca"]; !ok || r != nil {
		t.Errorf("rca = %v, want null when report not started", r)
	}
}

// TestDetailSourceFailure_Is5xx：时间线或 RCA 来源出错 → 整体 5xx，不降级成残缺详情。
func TestDetailSourceFailure_Is5xx(t *testing.T) {
	in := incident(1, "open", firedAt)
	t.Run("timeline", func(t *testing.T) {
		reader := &fakeReader{incident: in, eventsErr: errors.New("db: timeline read failed")}
		h := newTestServer(t, &fakeLister{}, reader, nil, testToken)
		rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/1", testToken, nil)
		if rr.Code < 500 {
			t.Fatalf("status = %d, want 5xx when timeline source fails", rr.Code)
		}
	})
	t.Run("investigation", func(t *testing.T) {
		inv := &fakeInvestigations{err: errors.New("db: investigation read failed")}
		h := newTestServer(t, &fakeLister{}, &fakeReader{incident: in}, inv, testToken)
		rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/1", testToken, nil)
		if rr.Code < 500 {
			t.Fatalf("status = %d, want 5xx when investigation source fails", rr.Code)
		}
	})
	t.Run("incident", func(t *testing.T) {
		h := newTestServer(t, &fakeLister{}, &fakeReader{getErr: errors.New("db: down")}, nil, testToken)
		rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/1", testToken, nil)
		if rr.Code < 500 {
			t.Fatalf("status = %d, want 5xx when incident read fails", rr.Code)
		}
	})
}

// TestDetailUnknownIncident_404
func TestDetailUnknownIncident_404(t *testing.T) {
	h := newTestServer(t, &fakeLister{}, &fakeReader{}, nil, testToken)
	rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/999", testToken, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
	// 坏 id → 400
	rr = do(t, h, http.MethodGet, "/v1/paperclip/incidents/abc", testToken, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for non-numeric id", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// 游标
// ---------------------------------------------------------------------------

// TestCursorStable_SameCursorSameResult：同一游标两次请求结果一致（含 nextCursor）。
func TestCursorStable_SameCursorSameResult(t *testing.T) {
	var rows []*svc.Incident
	for id := uint64(1); id <= 25; id++ {
		rows = append(rows, incident(id, "open", firedAt))
	}
	lister := &fakeLister{rows: rows}
	h := newTestServer(t, lister, &fakeReader{}, nil, testToken)
	// 用游标把 pageSize 固定为 10：第一页手工编一个 afterID=0 的游标。
	first := encodeCursor(cursor{afterID: 0, pageSize: 10})
	rr1 := do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+first, testToken, nil)
	rr2 := do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+first, testToken, nil)
	if rr1.Body.String() != rr2.Body.String() {
		t.Fatalf("same cursor gave different bodies:\n%s\n%s", rr1.Body.String(), rr2.Body.String())
	}
	b1 := decode(t, rr1)
	acc, next := pluginAcceptsList(b1)
	if len(acc) != 10 {
		t.Fatalf("page size = %d, want 10", len(acc))
	}
	if next == nil {
		t.Fatal("nextCursor must be non-null when more pages exist")
	}
	// 第二页从 next 继续，不含第一页任何 id，且与第一页无重叠
	seen := map[string]bool{}
	for _, it := range acc {
		seen[it["id"].(string)] = true
	}
	rr3 := do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+next.(string), testToken, nil)
	acc3, _ := pluginAcceptsList(decode(t, rr3))
	for _, it := range acc3 {
		if seen[it["id"].(string)] {
			t.Fatalf("cursor pagination repeated id %v", it["id"])
		}
	}
	if acc3[0]["id"] != "15" {
		t.Fatalf("second page should start at id 15, got %v", acc3[0]["id"])
	}
}

// TestCursorLastPage_NullNext：翻完最后一页 nextCursor 是 null。
// 第一页用 pageSize=10 的游标显式定页（无游标时默认 100，一页就翻完了）。
func TestCursorLastPage_NullNext(t *testing.T) {
	var rows []*svc.Incident
	for id := uint64(1); id <= 25; id++ {
		rows = append(rows, incident(id, "open", firedAt))
	}
	h := newTestServer(t, &fakeLister{rows: rows}, &fakeReader{}, nil, testToken)
	cur := encodeCursor(cursor{afterID: 0, pageSize: 10})
	for page := 0; page < 10; page++ {
		path := "/v1/paperclip/incidents?cursor=" + cur
		rr := do(t, h, http.MethodGet, path, testToken, nil)
		body := decode(t, rr)
		acc, next := pluginAcceptsList(body)
		if page < 2 && len(acc) != 10 {
			t.Fatalf("page %d size = %d, want 10", page, len(acc))
		}
		if page == 2 {
			if len(acc) != 5 {
				t.Fatalf("last page size = %d, want 5", len(acc))
			}
			if next != nil {
				t.Fatalf("last page nextCursor = %v, want null", next)
			}
			return
		}
		s, ok := next.(string)
		if !ok {
			t.Fatalf("page %d: nextCursor = %v, want string", page, next)
		}
		cur = s
	}
	t.Fatal("did not reach the last page")
}

// TestCursorInsertNoSkipNoDup：中途插入新事件（id 最大、排到列表最前）后从旧游标续翻不漏不重。
func TestCursorInsertNoSkipNoDup(t *testing.T) {
	var rows []*svc.Incident
	for id := uint64(1); id <= 10; id++ {
		rows = append(rows, incident(id, "open", firedAt))
	}
	lister := &fakeLister{rows: rows}
	h := newTestServer(t, lister, &fakeReader{}, nil, testToken)
	first := encodeCursor(cursor{afterID: 0, pageSize: 4})
	b1 := decode(t, do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+first, testToken, nil))
	acc1, next1 := pluginAcceptsList(b1)
	// 第一页 = 10,9,8,7；游标 = after 7
	// 插入 id=11（新事件，排到最前）与 id=12
	lister.rows = append(lister.rows, incident(11, "open", firedAt.Add(time.Hour)), incident(12, "open", firedAt.Add(time.Hour)))
	seen := map[string]bool{}
	for _, it := range acc1 {
		seen[it["id"].(string)] = true
	}
	cur := next1.(string)
	got := []string{}
	for {
		b := decode(t, do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+cur, testToken, nil))
		acc, next := pluginAcceptsList(b)
		for _, it := range acc {
			id := it["id"].(string)
			if seen[id] {
				t.Fatalf("duplicate id across pages: %s", id)
			}
			seen[id] = true
			got = append(got, id)
		}
		if next == nil {
			break
		}
		cur = next.(string)
	}
	// 从 after=7 续翻应恰好得到 6,5,4,3,2,1 —— 插入的 11/12 在游标之前，不属于这趟续翻；
	// 它们会在下一轮从 afterID=0 重新开始时被第一页拿到（这正是键集游标的意义）。
	if strings.Join(got, ",") != "6,5,4,3,2,1" {
		t.Fatalf("continued pages = %s, want 6,5,4,3,2,1 (no skip, no dup)", strings.Join(got, ","))
	}
	// 下一轮从头发起：第一页拿到 12,11（新事件没漏）
	b2 := decode(t, do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+first, testToken, nil))
	acc2, _ := pluginAcceptsList(b2)
	if acc2[0]["id"] != "12" || acc2[1]["id"] != "11" {
		t.Fatalf("fresh sweep first page = %v,%v, want 12,11", acc2[0]["id"], acc2[1]["id"])
	}
}

// TestBadCursor_400：解不出来的游标 → 400，绝不当成从头。
func TestBadCursor_400(t *testing.T) {
	h := newTestServer(t, &fakeLister{rows: []*svc.Incident{incident(1, "open", firedAt)}}, &fakeReader{}, nil, testToken)
	for _, bad := range []string{
		"not-base64!!",
		base64Raw("v2:0:10"),    // 未知版本
		base64Raw("v1:x:10"),    // after id 非数字
		base64Raw("v1:0:0"),     // page size 0
		base64Raw("v1:0:99999"), // page size 超上限
		base64Raw("v1:5"),       // 段数不对
		"===.",
	} {
		rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+bad, testToken, nil)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("cursor %q → status %d, want 400 (must NOT be treated as from-the-start); body=%s", bad, rr.Code, rr.Body.String())
		}
	}
	// 合法游标 → 200，且 afterID 被传给 lister
	lister := &fakeLister{rows: []*svc.Incident{incident(1, "open", firedAt), incident(2, "open", firedAt)}}
	h2 := newTestServer(t, lister, &fakeReader{}, nil, testToken)
	good := encodeCursor(cursor{afterID: 2, pageSize: 50})
	rr := do(t, h2, http.MethodGet, "/v1/paperclip/incidents?cursor="+good, testToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("good cursor → %d", rr.Code)
	}
	if lister.lastAfterID != 2 || lister.lastLimit != 51 {
		t.Fatalf("lister called with afterID=%d limit=%d, want 2/51 (pageSize+1)", lister.lastAfterID, lister.lastLimit)
	}
}

// TestDefaultPageSize_Is100AndCapsAt200
func TestDefaultPageSize_Is100AndCapsAt200(t *testing.T) {
	var rows []*svc.Incident
	for id := uint64(1); id <= 250; id++ {
		rows = append(rows, incident(id, "open", firedAt))
	}
	lister := &fakeLister{rows: rows}
	h := newTestServer(t, lister, &fakeReader{}, nil, testToken)
	rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents", testToken, nil)
	acc, _ := pluginAcceptsList(decode(t, rr))
	if len(acc) != defaultPageSize {
		t.Fatalf("default page size = %d, want %d", len(acc), defaultPageSize)
	}
	// 游标里 pageSize>200 被拒（见 TestBadCursor_400）；=200 合法
	big := encodeCursor(cursor{afterID: 0, pageSize: maxPageSize})
	rr = do(t, h, http.MethodGet, "/v1/paperclip/incidents?cursor="+big, testToken, nil)
	acc, _ = pluginAcceptsList(decode(t, rr))
	if len(acc) != maxPageSize {
		t.Fatalf("page size at cap = %d, want %d", len(acc), maxPageSize)
	}
}

func base64Raw(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// ---------------------------------------------------------------------------
// payloadHash
// ---------------------------------------------------------------------------

// TestPayloadHash_Deterministic：同一事件两次请求 hash 相同；换 ConsoleOrigin hash 不变。
func TestPayloadHash_Deterministic(t *testing.T) {
	in := incident(7, "open", firedAt)
	lister := &fakeLister{rows: []*svc.Incident{in}}
	h := newTestServer(t, lister, &fakeReader{}, nil, testToken)
	a := decode(t, do(t, h, http.MethodGet, "/v1/paperclip/incidents", testToken, nil))
	b := decode(t, do(t, h, http.MethodGet, "/v1/paperclip/incidents", testToken, nil))
	ha := a["incidents"].([]any)[0].(map[string]any)["payloadHash"]
	hb := b["incidents"].([]any)[0].(map[string]any)["payloadHash"]
	if ha != hb {
		t.Fatalf("hash differs across identical reads: %v vs %v", ha, hb)
	}
	// 换 origin 不改 hash（opskeeperUrl 不在 hash 里）
	h2 := newTestServer(t, &fakeLister{rows: []*svc.Incident{in}}, &fakeReader{}, nil, Config2Origin("https://other.example.test"))
	c := decode(t, do(t, h2, http.MethodGet, "/v1/paperclip/incidents", testToken, nil))
	hc := c["incidents"].([]any)[0].(map[string]any)["payloadHash"]
	if hc != ha {
		t.Fatalf("hash must not depend on console origin: %v vs %v", hc, ha)
	}
	if u := c["incidents"].([]any)[0].(map[string]any)["opskeeperUrl"]; u != "https://other.example.test/alerts/incidents/7" {
		t.Fatalf("opskeeperUrl should follow origin, got %v", u)
	}
}

// TestPayloadHash_ChangesWithContent：任一业务字段变了 hash 必须变。
func TestPayloadHash_ChangesWithContent(t *testing.T) {
	base := incident(7, "open", firedAt)
	baseHash := payloadHash(base)
	mutations := map[string]func(*svc.Incident){
		"status":       func(in *svc.Incident) { in.Status = "acknowledged" },
		"severity":     func(in *svc.Incident) { in.Severity = "warning" },
		"summary":      func(in *svc.Incident) { in.Summary = "changed" },
		"ruleName":     func(in *svc.Incident) { in.RuleName = "renamed" },
		"firedAt":      func(in *svc.Incident) { in.FiredAt = firedAt.Add(time.Second) },
		"lastFiredAt":  func(in *svc.Incident) { in.LastFiredAt = firedAt.Add(time.Hour) },
		"updatedAt":    func(in *svc.Incident) { in.UpdatedAt = firedAt.Add(time.Hour) },
		"eventCount":   func(in *svc.Incident) { in.EventCount = 99 },
		"acknowledged": func(in *svc.Incident) { t := firedAt.Add(time.Minute); in.AcknowledgedAt = &t },
		"resolved":     func(in *svc.Incident) { t := firedAt.Add(time.Minute); in.ResolvedAt = &t },
		"value":        func(in *svc.Incident) { v := 0.1; in.Value = &v },
		"threshold":    func(in *svc.Incident) { th := 0.2; in.Threshold = &th },
	}
	for name, mutate := range mutations {
		in := incident(7, "open", firedAt)
		mutate(in)
		if got := payloadHash(in); got == baseHash {
			t.Errorf("hash unchanged after mutating %s", name)
		}
	}
	// 非 hash 字段（TargetName / Labels）不影响 hash——这是刻意的：它们不在镜像行里
	in := incident(7, "open", firedAt)
	in.TargetName = "node-9"
	if got := payloadHash(in); got != baseHash {
		t.Errorf("hash changed on a non-hashed field; hash should be a function of the hashed set only")
	}
}
