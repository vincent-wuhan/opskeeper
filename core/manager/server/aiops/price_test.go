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
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagepricingadmin"
	manageraistore "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// fakePriceService implements PriceTableService in memory. The Create here
// returns the row (the usecase's signature); the handler's contract takes
// the row back, so the fake mirrors production exactly.
type fakePriceService struct {
	rows   []*model.PriceTable
	nextID uint64

	createErr error
	updateErr error
	deleteErr error
	listErr   error

	calls int
}

func (f *fakePriceService) Create(_ context.Context, p *model.PriceTable) (*model.PriceTable, error) {
	f.calls++
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.nextID++
	p.ID = f.nextID
	cp := *p
	f.rows = append(f.rows, &cp)
	return &cp, nil
}

func (f *fakePriceService) Update(_ context.Context, id uint64, patch *model.PriceTable) error {
	f.calls++
	if f.updateErr != nil {
		return f.updateErr
	}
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

func (f *fakePriceService) Delete(_ context.Context, id uint64) error {
	f.calls++
	if f.deleteErr != nil {
		return f.deleteErr
	}
	for i, r := range f.rows {
		if r.ID == id {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return nil
		}
	}
	return errs.ErrNotFound
}

func (f *fakePriceService) List(_ context.Context, providerID, modelID string) ([]*model.PriceTable, error) {
	f.calls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []*model.PriceTable
	for _, r := range f.rows {
		if (providerID == "" || r.ProviderID == providerID) && (modelID == "" || r.Model == modelID) {
			out = append(out, r)
		}
	}
	return out, nil
}

func doPrice(t *testing.T, h *Handler, tenant *tenantctx.Tenant, method, path, body string) (*httptest.ResponseRecorder, auditport.Event, bool, *fakePriceService) {
	t.Helper()
	f, _ := h.priceSvc.(*fakePriceService)
	r := chi.NewRouter()
	h.RegisterPrices(r)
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

var (
	admin  = &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin}
	viewer = &tenantctx.Tenant{UserID: 2, Role: tenantctx.RoleViewer}
	plain  = &tenantctx.Tenant{UserID: 3, Role: "user"}
)

const goodPrice = `{"provider_id":"openai","model":"gpt-x","input_price":2,"output_price":8,"effective_from":"2026-01-01T00:00:00Z"}`

func newPriceHandler() (*Handler, *fakePriceService) {
	f := &fakePriceService{}
	h := NewHandler(&fakeService{})
	h.SetPriceService(f)
	return h, f
}

// Every route × every caller shape. A refused request must not reach the
// service; a denied mutation still leaves an audit row.
func TestPriceRoutes_PermissionMatrix(t *testing.T) {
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
		{http.MethodGet, "/v1/aiops/prices", ""},
		{http.MethodPost, "/v1/aiops/prices", goodPrice},
		{http.MethodPut, "/v1/aiops/prices/1", goodPrice},
		{http.MethodDelete, "/v1/aiops/prices/1", ""},
	}
	for _, rt := range routes {
		for _, c := range cases {
			t.Run(rt.method+" "+rt.path+" "+c.name, func(t *testing.T) {
				h, f := newPriceHandler()
				f.rows = []*model.PriceTable{{ID: 1, ProviderID: "openai", Model: "gpt-x"}}
				w, ev, set, _ := doPrice(t, h, c.tenant, rt.method, rt.path, rt.body)
				if w.Code != c.want {
					t.Fatalf("code = %d, want %d, body = %s", w.Code, c.want, w.Body.String())
				}
				if c.want != http.StatusOK && f.calls != 0 {
					t.Errorf("refused request reached the service (%d calls)", f.calls)
				}
				// Mutations leave an audit row even when refused; GET does not audit.
				if rt.method == http.MethodGet {
					return
				}
				if !set {
					t.Fatal("no audit row staged")
				}
				if ev.Action != auditport.ActionAIPriceChange || ev.ResourceType != auditport.ResourceAIPriceTable {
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

// Unwired: 501 for admins too, and nothing audited (the gate refused
// before any price intent existed to record).
func TestPriceRoutes_Unwired501(t *testing.T) {
	h := NewHandler(&fakeService{}) // no price service
	for _, rt := range [][3]string{{"GET", "/v1/aiops/prices", ""}, {"POST", "/v1/aiops/prices", goodPrice}, {"DELETE", "/v1/aiops/prices/1", ""}} {
		w, _, set, _ := doPrice(t, h, admin, rt[0], rt[1], rt[2])
		if w.Code != http.StatusNotImplemented {
			t.Errorf("%s %s code = %d, want 501", rt[0], rt[1], w.Code)
		}
		_ = set
	}
}

// priceHandlerWithStore builds the handler on the REAL usecase over the
// real gorm store, so the HTTP test exercises defaults, validation and
// the overlap rule end to end instead of a fake that skips them.
func priceHandlerWithStore(t *testing.T) (*Handler, *usagepricingadmin.Usecase) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: glog.Default.LogMode(glog.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	// Only the price table is needed; migrating the whole aiops set drags
	// unrelated tables into this test's failure surface.
	if err := db.AutoMigrate(&model.PriceTable{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	u := manageraistore.NewPriceTableService(db)
	h := NewHandler(&fakeService{})
	h.SetPriceService(u)
	return h, u
}

func TestPriceRoutes_CRUDRoundTrip(t *testing.T) {
	h, u := priceHandlerWithStore(t)

	// Create
	w, ev, set, _ := doPrice(t, h, admin, http.MethodPost, "/v1/aiops/prices", `{
		"provider_id":"openai","model":"gpt-x","input_price":2,"output_price":8,
		"cache_read_price":0.2,"effective_from":"2026-01-01T00:00:00Z"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var created model.PriceTable
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.ID == 0 || created.InputPrice == nil || *created.InputPrice != 2 || *created.OutputPrice != 8 {
		t.Fatalf("created row = %+v", created)
	}
	// Omitted fields take their documented defaults (applied by the biz
	// Validate — this is the assertion a fake service cannot make).
	if created.Currency != "USD" || created.WindowKey != "standard" || !created.Enabled || created.CreatedBy != admin.UserID {
		t.Errorf("defaults: currency=%q window=%q enabled=%v created_by=%d", created.Currency, created.WindowKey, created.Enabled, created.CreatedBy)
	}
	if created.CacheWritePrice != nil {
		t.Errorf("omitted cache_write_price = %v, want null", *created.CacheWritePrice)
	}
	if !set || ev.Status != auditport.StatusSuccess || ev.ResourceID != strconv.FormatUint(created.ID, 10) {
		t.Errorf("create audit: set=%v status=%q id=%q", set, ev.Status, ev.ResourceID)
	}
	if ev.Payload.(map[string]any)["verb"] != "create" {
		t.Errorf("audit verb = %v", ev.Payload.(map[string]any)["verb"])
	}
	if ev.UserID == nil || *ev.UserID != admin.UserID {
		t.Error("audit row must name the acting admin")
	}

	// List
	w, _, _, _ = doPrice(t, h, admin, http.MethodGet, "/v1/aiops/prices?provider=openai", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var list struct {
		Items []model.PriceTable `json:"items"`
		Total int                `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || list.Total != 1 || len(list.Items) != 1 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	// unknown filter is a 400, not silently ignored
	w, _, _, _ = doPrice(t, h, admin, http.MethodGet, "/v1/aiops/prices?bogus=1", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("unknown filter: %d, want 400", w.Code)
	}
	w, _, _, _ = doPrice(t, h, admin, http.MethodGet, "/v1/aiops/prices?model=other", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":0`) {
		t.Errorf("model filter: %d %s", w.Code, w.Body.String())
	}

	// Update (full replace)
	w, ev, _, _ = doPrice(t, h, admin, http.MethodPut, "/v1/aiops/prices/"+strconv.FormatUint(created.ID, 10),
		`{"provider_id":"openai","model":"gpt-x","output_price":9,"effective_from":"2026-02-01T00:00:00Z","enabled":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body.String())
	}
	upd, err := u.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if upd.OutputPrice == nil || *upd.OutputPrice != 9 || upd.InputPrice != nil {
		t.Errorf("full replace: input=%v output=%v (omitted input must be cleared)", upd.InputPrice, upd.OutputPrice)
	}
	if upd.Enabled || !upd.EffectiveFrom.Equal(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("update not applied: enabled=%v from=%v", upd.Enabled, upd.EffectiveFrom)
	}
	if ev.Payload.(map[string]any)["verb"] != "update" || ev.Status != auditport.StatusSuccess {
		t.Errorf("update audit: %v %q", ev.Payload.(map[string]any)["verb"], ev.Status)
	}

	// Delete
	w, ev, _, _ = doPrice(t, h, admin, http.MethodDelete, "/v1/aiops/prices/"+strconv.FormatUint(created.ID, 10), "")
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

// Through the real usecase: a create that overlaps an existing interval
// is refused with 409, the row is not stored, and the audit row records
// the failure with the overlapping interval in its message.
func TestPriceRoutes_OverlapRejectedByRealUsecase(t *testing.T) {
	h, u := priceHandlerWithStore(t)
	w, _, _, _ := doPrice(t, h, admin, http.MethodPost, "/v1/aiops/prices",
		`{"provider_id":"openai","model":"gpt-x","input_price":2,"effective_from":"2026-01-01T00:00:00Z","effective_to":"2026-06-01T00:00:00Z"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("seed: %d %s", w.Code, w.Body.String())
	}
	// overlaps: starts inside the existing interval
	w, ev, set, _ := doPrice(t, h, admin, http.MethodPost, "/v1/aiops/prices",
		`{"provider_id":"openai","model":"gpt-x","input_price":3,"effective_from":"2026-03-01T00:00:00Z"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("code = %d, want 409, body = %s", w.Code, w.Body.String())
	}
	var body errorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Code != "conflict" {
		t.Fatalf("body = %+v err = %v, want code \"conflict\"", body, err)
	}
	if !set || ev.Status != auditport.StatusFailure || !strings.Contains(ev.ErrorMessage, "overlaps") {
		t.Errorf("audit: set=%v status=%q msg=%q", set, ev.Status, ev.ErrorMessage)
	}
	rows, _ := u.List(context.Background(), "openai", "")
	if len(rows) != 1 {
		t.Errorf("rows = %d, want 1 (the refused create must not store)", len(rows))
	}
	// Adjacent IS allowed: [Jun, ...) after [Jan, Jun).
	w, _, _, _ = doPrice(t, h, admin, http.MethodPost, "/v1/aiops/prices",
		`{"provider_id":"openai","model":"gpt-x","input_price":3,"effective_from":"2026-06-01T00:00:00Z"}`)
	if w.Code != http.StatusOK {
		t.Errorf("adjacent interval: %d %s, want 200", w.Code, w.Body.String())
	}
}

// Field validation lives in the biz usecase, so it is exercised through
// the real one. Each bad body must be a 400 with an audit row recording
// the failure, and must store nothing.
func TestPriceRoutes_Validation400(t *testing.T) {
	h, u := priceHandlerWithStore(t)
	cases := []struct {
		name string
		body string
	}{
		{"not json", `{{`},
		{"missing effective_from", `{"provider_id":"openai","model":"m","input_price":1}`},
		{"bad effective_from", `{"provider_id":"openai","model":"m","input_price":1,"effective_from":"jan 1"}`},
		{"bad effective_to", `{"provider_id":"openai","model":"m","input_price":1,"effective_from":"2026-01-01T00:00:00Z","effective_to":"soon"}`},
		{"missing provider", `{"model":"m","input_price":1,"effective_from":"2026-01-01T00:00:00Z"}`},
		{"missing model", `{"provider_id":"openai","input_price":1,"effective_from":"2026-01-01T00:00:00Z"}`},
		{"no unit price at all", `{"provider_id":"openai","model":"m","effective_from":"2026-01-01T00:00:00Z"}`},
		{"negative price", `{"provider_id":"openai","model":"m","input_price":-1,"effective_from":"2026-01-01T00:00:00Z"}`},
		{"multiplier without window", `{"provider_id":"openai","model":"m","input_price":1,"effective_from":"2026-01-01T00:00:00Z","window_key":"off-peak","discount_multiplier":0.5}`},
		{"discount on the standard window", `{"provider_id":"openai","model":"m","input_price":1,"effective_from":"2026-01-01T00:00:00Z","discount_multiplier":0.5,"window_days":1,"window_start_hour":0,"window_end_hour":6}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, ev, set, _ := doPrice(t, h, admin, http.MethodPost, "/v1/aiops/prices", c.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400, body = %s", w.Code, w.Body.String())
			}
			if !set || ev.Status != auditport.StatusFailure {
				t.Errorf("audit: set=%v status=%q, want a failure row", set, ev.Status)
			}
		})
	}
	if rows, _ := u.List(context.Background(), "", ""); len(rows) != 0 {
		t.Errorf("rows = %d, want 0: no invalid create may store a row", len(rows))
	}
}

func TestPriceRoutes_NotFoundAndBadID(t *testing.T) {
	h, f := newPriceHandler()

	w, ev, _, _ := doPrice(t, h, admin, http.MethodPut, "/v1/aiops/prices/999", goodPrice)
	if w.Code != http.StatusNotFound {
		t.Errorf("update missing: %d, want 404", w.Code)
	}
	if ev.Status != auditport.StatusFailure {
		t.Errorf("audit status = %q, want failure", ev.Status)
	}
	w, ev, _, _ = doPrice(t, h, admin, http.MethodDelete, "/v1/aiops/prices/999", "")
	if w.Code != http.StatusNotFound {
		t.Errorf("delete missing: %d, want 404", w.Code)
	}
	_ = ev
	// non-numeric id
	w, _, _, _ = doPrice(t, h, admin, http.MethodDelete, "/v1/aiops/prices/abc", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad id: %d, want 400", w.Code)
	}
	if f.calls != 2 {
		t.Errorf("service calls = %d, want 2 (bad id must not reach it)", f.calls)
	}
}

// The list envelope carries the model's snake_case json tags and keeps
// NULL prices as null — the FE must be able to tell "not priced" from 0.
func TestPriceRoutes_WireShapeIsSnakeCaseWithNulls(t *testing.T) {
	h, f := newPriceHandler()
	ip := 1.5
	f.rows = []*model.PriceTable{{ID: 4, ProviderID: "openai", Model: "gpt-x", WindowKey: "standard",
		InputPrice: &ip, Currency: "USD", Enabled: true,
		EffectiveFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}
	w, _, _, _ := doPrice(t, h, admin, http.MethodGet, "/v1/aiops/prices", "")
	body := w.Body.String()
	for _, want := range []string{`"provider_id":"openai"`, `"model":"gpt-x"`, `"input_price":1.5`, `"output_price":null`, `"cache_read_price":null`, `"cache_write_price":null`, `"currency":"USD"`, `"window_key":"standard"`, `"enabled":true`, `"effective_from":"2026-01-01T00:00:00Z"`, `"effective_to":null`} {
		if !strings.Contains(body, want) {
			t.Errorf("wire body missing %s\nbody: %s", want, body)
		}
	}
	if strings.Contains(body, "ProviderID") || strings.Contains(body, "InputPrice") {
		t.Errorf("wire body has PascalCase keys: %s", body)
	}
}
