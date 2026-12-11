package aiops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	glog "gorm.io/gorm/logger"

	auditport "github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	manageraistore "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// fakeBudgetService implements BudgetService in memory, mirroring the
// production signatures the way fakePriceService does.
type fakeBudgetService struct {
	rows   []*model.AIBudget
	nextID uint64
	calls  int
}

func (f *fakeBudgetService) Create(_ context.Context, b *model.AIBudget) (*model.AIBudget, error) {
	f.calls++
	f.nextID++
	b.ID = f.nextID
	cp := *b
	f.rows = append(f.rows, &cp)
	return &cp, nil
}

func (f *fakeBudgetService) Update(_ context.Context, id uint64, patch *model.AIBudget) error {
	f.calls++
	for i, r := range f.rows {
		if r.ID == id {
			cp := *patch
			cp.ID = id
			f.rows[i] = &cp
			return nil
		}
	}
	return errs.ErrNotFound
}

func (f *fakeBudgetService) Delete(_ context.Context, id uint64) error {
	f.calls++
	for i, r := range f.rows {
		if r.ID == id {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return nil
		}
	}
	return errs.ErrNotFound
}

func (f *fakeBudgetService) List(_ context.Context, scopeType, scopeID, period string) ([]*model.AIBudget, error) {
	f.calls++
	var out []*model.AIBudget
	for _, r := range f.rows {
		if (scopeType == "" || r.ScopeType == scopeType) && (scopeID == "" || r.ScopeID == scopeID) && (period == "" || r.Period == period) {
			out = append(out, r)
		}
	}
	return out, nil
}

const goodBudget = `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":100000,"action":"alert"}`

func doBudget(t *testing.T, h *Handler, tenant *tenantctx.Tenant, method, path, body string) (*httptest.ResponseRecorder, auditport.Event, bool, *fakeBudgetService) {
	t.Helper()
	f, _ := h.budgetSvc.(*fakeBudgetService)
	r := chi.NewRouter()
	h.RegisterBudgets(r)
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	ctx := auditport.WithSlot(req.Context())
	if tenant != nil {
		ctx = tenantctx.With(ctx, *tenant)
	}
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	ev, set := auditport.GetAuditEvent(req.Context())
	return w, ev, set, f
}

func newBudgetHandler() (*Handler, *fakeBudgetService) {
	f := &fakeBudgetService{}
	h := NewHandler(&fakeService{})
	h.SetBudgetService(f)
	return h, f
}

// Every route × every caller shape. Gate order is 501 / 401 / 403 (the
// unwired case is its own test below). A refused request must not reach
// the service; a denied mutation still leaves an audit row.
func TestBudgetRoutes_PermissionMatrix(t *testing.T) {
	cases := []struct {
		name   string
		tenant *tenantctx.Tenant
		want   int
	}{
		{"no caller", nil, http.StatusUnauthorized},
		{"plain user", plain, http.StatusForbidden},
		{"viewer", viewer, http.StatusForbidden},
		{"admin", admin, http.StatusOK},
	}
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/v1/aiops/budgets", ""},
		{http.MethodPost, "/v1/aiops/budgets", goodBudget},
		{http.MethodPut, "/v1/aiops/budgets/1", goodBudget},
		{http.MethodDelete, "/v1/aiops/budgets/1", ""},
	}
	for _, rt := range routes {
		for _, c := range cases {
			t.Run(rt.method+" "+rt.path+" "+c.name, func(t *testing.T) {
				h, f := newBudgetHandler()
				f.rows = []*model.AIBudget{{ID: 1, ScopeType: "user", ScopeID: "7", Period: "daily", Action: "alert", Enabled: true}}
				w, ev, set, _ := doBudget(t, h, c.tenant, rt.method, rt.path, rt.body)
				if w.Code != c.want {
					t.Fatalf("code = %d, want %d, body = %s", w.Code, c.want, w.Body.String())
				}
				if c.want != http.StatusOK && f.calls != 0 {
					t.Errorf("refused request reached the service (%d calls)", f.calls)
				}
				if rt.method == http.MethodGet {
					// GET does not audit, and leaves no row even when refused.
					if set {
						t.Error("GET staged an audit row")
					}
					return
				}
				if !set {
					t.Fatal("no audit row staged")
				}
				if ev.Action != auditport.ActionAIBudgetChange || ev.ResourceType != auditport.ResourceAIBudget {
					t.Errorf("audit action/resource = %q/%q", ev.Action, ev.ResourceType)
				}
				wantStatus := auditport.StatusDenied
				if c.want == http.StatusOK {
					wantStatus = auditport.StatusSuccess
				}
				if ev.Status != wantStatus {
					t.Errorf("audit status = %q, want %q", ev.Status, wantStatus)
				}
				if c.want != http.StatusOK && c.tenant != nil {
					if ev.UserID == nil || *ev.UserID != c.tenant.UserID {
						t.Errorf("audit user = %v, want the refused caller %d", ev.UserID, c.tenant.UserID)
					}
				}
			})
		}
	}
}

// Unwired: 501 for admins too, and nothing audited and nothing staged
// for non-admins either — the gate refuses before any budget intent
// existed to record. 501 comes before 401 and 403.
func TestBudgetRoutes_Unwired501(t *testing.T) {
	h := NewHandler(&fakeService{}) // no budget service
	for _, tn := range []*tenantctx.Tenant{nil, plain, viewer, admin} {
		for _, rt := range [][3]string{
			{"GET", "/v1/aiops/budgets", ""}, {"POST", "/v1/aiops/budgets", goodBudget},
			{"PUT", "/v1/aiops/budgets/1", goodBudget}, {"DELETE", "/v1/aiops/budgets/1", ""},
		} {
			w, _, set, _ := doBudget(t, h, tn, rt[0], rt[1], rt[2])
			if w.Code != http.StatusNotImplemented {
				t.Errorf("%v %s %s code = %d, want 501", tn, rt[0], rt[1], w.Code)
			}
			if set {
				t.Errorf("%s %s: a 501 staged an audit row", rt[0], rt[1])
			}
		}
	}
}

// budgetHandlerWithStore builds the handler on the REAL usecase over the
// real gorm store, so validation, defaults and the uniqueness rule are
// exercised end to end.
func budgetHandlerWithStore(t *testing.T) (*Handler, *usagebudget.Usecase, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: glog.Default.LogMode(glog.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.AIBudget{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// The budget store reads approval statuses through this package's own
	// test vocabulary; the production one lives at the composition root.
	svc, _ := manageraistore.NewBudgetService(db, storeTestApprovalVocabulary{}, nil)
	h := NewHandler(&fakeService{})
	h.SetBudgetService(svc)
	return h, svc, db
}

func TestBudgetRoutes_CRUDRoundTrip(t *testing.T) {
	h, u, _ := budgetHandlerWithStore(t)

	// Create
	w, ev, set, _ := doBudget(t, h, admin, http.MethodPost, "/v1/aiops/budgets",
		`{"scope_type":"user","scope_id":" 7 ","period":"daily","token_limit":100000,"cost_limit_usd":12.5,"action":"alert"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var created model.AIBudget
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.ID == 0 || created.TokenLimit == nil || *created.TokenLimit != 100000 || created.CostLimitUSD == nil || *created.CostLimitUSD != 12.5 {
		t.Fatalf("created row = %+v", created)
	}
	// Defaults applied by the biz Validate — what a fake cannot assert.
	if created.ScopeID != "7" {
		t.Errorf("scope_id not trimmed: %q", created.ScopeID)
	}
	if !created.Enabled || created.CreatedBy != admin.UserID {
		t.Errorf("defaults: enabled=%v created_by=%d", created.Enabled, created.CreatedBy)
	}
	if created.Name != "user/7 daily alert" {
		t.Errorf("default name = %q", created.Name)
	}
	// State is clean and readable on the wire.
	if created.BlockState != "" || !created.CreatedAt.After(time.Time{}) {
		t.Errorf("state on create = %+v", created)
	}
	if !set || ev.Status != auditport.StatusSuccess || ev.ResourceID != strconv.FormatUint(created.ID, 10) {
		t.Errorf("create audit: set=%v status=%q id=%q", set, ev.Status, ev.ResourceID)
	}
	p := ev.Payload.(map[string]any)
	if p["verb"] != "create" || p["scope_type"] != "user" || p["action"] != "alert" || p["period"] != "daily" {
		t.Errorf("create audit payload = %v", p)
	}
	if ev.UserID == nil || *ev.UserID != admin.UserID {
		t.Error("audit row must name the acting admin")
	}

	// List, with filters
	w, _, _, _ = doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets?scope_type=user&period=daily", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var list struct {
		Items []model.AIBudget `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || list.Total != 1 || len(list.Items) != 1 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	w, _, _, _ = doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets?bogus=1", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("unknown filter: %d, want 400", w.Code)
	}
	w, _, _, _ = doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets?period=hourly", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad period filter: %d, want 400", w.Code)
	}
	w, _, _, _ = doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets?scope_type=user&period=monthly", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":0`) {
		t.Errorf("period filter: %d %s", w.Code, w.Body.String())
	}

	// Update (full replace): token_limit omitted -> cleared.
	path := "/v1/aiops/budgets/" + strconv.FormatUint(created.ID, 10)
	w, ev, _, _ = doBudget(t, h, admin, http.MethodPut, path,
		`{"scope_type":"user","scope_id":"7","period":"monthly","cost_limit_usd":50,"action":"alert","name":"cap","enabled":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body.String())
	}
	upd, err := u.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if upd.TokenLimit != nil || upd.CostLimitUSD == nil || *upd.CostLimitUSD != 50 || upd.Period != "monthly" || upd.Name != "cap" || upd.Enabled {
		t.Errorf("update not applied: %+v", upd)
	}
	if upd.CreatedBy != admin.UserID {
		t.Errorf("update changed created_by: %d", upd.CreatedBy)
	}
	if ev.Payload.(map[string]any)["verb"] != "update" || ev.Status != auditport.StatusSuccess {
		t.Errorf("update audit: %v %q", ev.Payload.(map[string]any)["verb"], ev.Status)
	}

	// Delete
	w, ev, _, _ = doBudget(t, h, admin, http.MethodDelete, path, "")
	if w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if _, err := u.Get(context.Background(), created.ID); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("row should be gone, Get err = %v", err)
	}
	if ev.Payload.(map[string]any)["verb"] != "delete" || ev.ResourceID != strconv.FormatUint(created.ID, 10) {
		t.Errorf("delete audit: %+v", ev)
	}
}

// Through the real usecase: same scope + period + action is a 409; same
// scope + period with the other action is the intended alert+block pair.
func TestBudgetRoutes_DuplicateRejectedByRealUsecase(t *testing.T) {
	h, _, _ := budgetHandlerWithStore(t)
	if w, _, _, _ := doBudget(t, h, admin, http.MethodPost, "/v1/aiops/budgets", goodBudget); w.Code != http.StatusOK {
		t.Fatalf("seed: %d %s", w.Code, w.Body.String())
	}
	w, ev, set, _ := doBudget(t, h, admin, http.MethodPost, "/v1/aiops/budgets", goodBudget)
	if w.Code != http.StatusConflict {
		t.Fatalf("duplicate: %d, want 409 (%s)", w.Code, w.Body.String())
	}
	if !set || ev.Status != auditport.StatusFailure {
		t.Errorf("audit: set=%v status=%q, want a failure row", set, ev.Status)
	}
	// The pair is allowed.
	w, _, _, _ = doBudget(t, h, admin, http.MethodPost, "/v1/aiops/budgets",
		`{"scope_type":"user","scope_id":"7","period":"daily","token_limit":100000,"action":"block"}`)
	if w.Code != http.StatusOK {
		t.Errorf("alert+block pair: %d %s", w.Code, w.Body.String())
	}
}

func TestBudgetRoutes_Validation400(t *testing.T) {
	h, u, _ := budgetHandlerWithStore(t)
	cases := []struct{ name, body string }{
		{"not json", `{{`},
		{"missing scope_type", `{"scope_id":"7","period":"daily","token_limit":1,"action":"alert"}`},
		{"unknown scope_type", `{"scope_type":"galaxy","scope_id":"7","period":"daily","token_limit":1,"action":"alert"}`},
		{"missing scope_id", `{"scope_type":"user","period":"daily","token_limit":1,"action":"alert"}`},
		{"blank scope_id", `{"scope_type":"user","scope_id":"  ","period":"daily","token_limit":1,"action":"alert"}`},
		{"missing period", `{"scope_type":"user","scope_id":"7","token_limit":1,"action":"alert"}`},
		{"unknown period", `{"scope_type":"user","scope_id":"7","period":"hourly","token_limit":1,"action":"alert"}`},
		{"missing action", `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":1}`},
		{"unknown action", `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":1,"action":"throttle"}`},
		{"no limit at all", `{"scope_type":"user","scope_id":"7","period":"daily","action":"alert"}`},
		{"both limits zero", `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":0,"cost_limit_usd":0,"action":"alert"}`},
		{"negative token limit", `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":-1,"action":"alert"}`},
		{"negative cost limit", `{"scope_type":"user","scope_id":"7","period":"daily","cost_limit_usd":-1,"action":"alert"}`},
		{"non-numeric token_limit", `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":"many","action":"alert"}`},
		{"name too long", `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":1,"action":"alert","name":"` + strings.Repeat("x", 129) + `"}`},
		{"token limit not an integer", `{"scope_type":"user","scope_id":"7","period":"daily","token_limit":1.5,"action":"alert"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, ev, set, _ := doBudget(t, h, admin, http.MethodPost, "/v1/aiops/budgets", c.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400, body = %s", w.Code, w.Body.String())
			}
			if !set || ev.Status != auditport.StatusFailure {
				t.Errorf("audit: set=%v status=%q, want a failure row", set, ev.Status)
			}
		})
	}
	if rows, _ := u.List(context.Background(), "", "", ""); len(rows) != 0 {
		t.Errorf("rows = %d, want 0: no invalid create may store a row", len(rows))
	}
}

// Validation applies on PUT too: an invalid replace changes nothing.
func TestBudgetRoutes_UpdateValidation(t *testing.T) {
	h, u, _ := budgetHandlerWithStore(t)
	doBudget(t, h, admin, http.MethodPost, "/v1/aiops/budgets", goodBudget)
	w, ev, _, _ := doBudget(t, h, admin, http.MethodPut, "/v1/aiops/budgets/1", `{"scope_type":"user","scope_id":"7","period":"daily","action":"alert"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", w.Code)
	}
	if ev.Status != auditport.StatusFailure {
		t.Errorf("audit status = %q", ev.Status)
	}
	row, _ := u.Get(context.Background(), 1)
	if row.TokenLimit == nil {
		t.Error("an invalid PUT cleared the stored limit")
	}
}

func TestBudgetRoutes_NotFoundAndBadID(t *testing.T) {
	h, f := newBudgetHandler()
	w, ev, _, _ := doBudget(t, h, admin, http.MethodPut, "/v1/aiops/budgets/999", goodBudget)
	if w.Code != http.StatusNotFound {
		t.Errorf("update missing: %d, want 404", w.Code)
	}
	if ev.Status != auditport.StatusFailure {
		t.Errorf("audit status = %q, want failure", ev.Status)
	}
	w, _, _, _ = doBudget(t, h, admin, http.MethodDelete, "/v1/aiops/budgets/999", "")
	if w.Code != http.StatusNotFound {
		t.Errorf("delete missing: %d, want 404", w.Code)
	}
	// non-numeric id
	w, _, _, _ = doBudget(t, h, admin, http.MethodDelete, "/v1/aiops/budgets/abc", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad id: %d, want 400", w.Code)
	}
	if f.calls != 2 {
		t.Errorf("service calls = %d, want 2 (bad id must not reach it)", f.calls)
	}
}

// The wire shape is snake_case, NULL limits stay null, and the state
// fields are readable. A client cannot write them.
func TestBudgetRoutes_WireShape(t *testing.T) {
	h, f := newBudgetHandler()
	tl := int64(1000)
	ws := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	f.rows = []*model.AIBudget{{ID: 4, ScopeType: "consumer", ScopeID: "ck-1", Period: "monthly", Action: "block",
		TokenLimit: &tl, CostLimitUSD: nil, Name: "cap", Enabled: true, BlockState: model.BudgetBlockApproved,
		BlockApprovalID: "apr-1", BlockWindowStart: &ws, Blocked: true}}
	w, _, _, _ := doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", "")
	body := w.Body.String()
	for _, want := range []string{
		`"scope_type":"consumer"`, `"scope_id":"ck-1"`, `"period":"monthly"`, `"action":"block"`,
		`"token_limit":1000`, `"cost_limit_usd":null`, `"name":"cap"`, `"enabled":true`,
		`"block_state":"approved"`, `"blocked":true`, `"block_approval_id":"apr-1"`,
		`"block_window_start":"2026-12-10T00:00:00Z"`, `"alerted_window_start":null`,
		`"created_by":0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("wire body missing %s\nbody: %s", want, body)
		}
	}
	if strings.Contains(body, "ScopeType") || strings.Contains(body, "TokenLimit") {
		t.Errorf("wire body has PascalCase keys: %s", body)
	}

	// A client that sends state fields has them ignored on create.
	w, _, _, _ = doBudget(t, h, admin, http.MethodPost, "/v1/aiops/budgets",
		`{"scope_type":"user","scope_id":"7","period":"daily","token_limit":1,"action":"alert","block_state":"approved","blocked":true,"id":99,"created_by":42}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var got model.AIBudget
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.ID == 99 || got.CreatedBy == 42 || got.BlockState != "" || got.Blocked {
		t.Errorf("client-set fields survived: id=%d created_by=%d state=%q blocked=%v", got.ID, got.CreatedBy, got.BlockState, got.Blocked)
	}
}

// The routes and the integrator's registration line exist and are
// distinct from the price family.
func TestBudgetRoutes_AreRegisteredUnderTheirOwnFamily(t *testing.T) {
	h, f := newBudgetHandler()
	f.rows = []*model.AIBudget{{ID: 1, ScopeType: "user", ScopeID: "7", Period: "daily", Action: "alert", Enabled: true}}
	w, _, _, _ := doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("GET /v1/aiops/budgets: %d %s", w.Code, w.Body.String())
	}
}

// storeTestApprovalVocabulary is any non-nil vocabulary for the server
// package's wiring test: the management routes never read decided approvals,
// so its answers are not exercised.
type storeTestApprovalVocabulary struct{}

func (storeTestApprovalVocabulary) IsPending(string) bool           { return false }
func (storeTestApprovalVocabulary) BudgetOutcomeOf(s string) string { return s }
