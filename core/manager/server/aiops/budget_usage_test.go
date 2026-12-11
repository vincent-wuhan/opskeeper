package aiops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// These tests cover the list's `usage` annotation (ai-observability 4.3).
//
// The console shows a progress bar per budget: consumed versus limit in the
// current window. The figure comes from a separate read-only port rather
// than from the budget service, so what matters here is the join and its
// failure behaviour — that the right figure lands on the right row, that an
// unmeasurable row is visibly unmeasured rather than zero, and that a
// ledger problem degrades the list instead of taking the whole budget page
// down with it.

// fakeMeasurer answers a fixed set of measurements, or fails.
type fakeMeasurer struct {
	measured []usagebudget.Measurement
	err      error
	calls    int
}

func (f *fakeMeasurer) Measure(_ context.Context, _ time.Time) ([]usagebudget.Measurement, error) {
	f.calls++
	return f.measured, f.err
}

// listRow is the wire shape a console reads: the budget's own fields plus
// an optional usage annotation.
type listRow struct {
	ID     uint64  `json:"id"`
	Name   string  `json:"name"`
	Action string  `json:"action"`
	Blocked bool    `json:"blocked"`
	Usage  *struct {
		Tokens      int64   `json:"tokens"`
		CostUSD     float64 `json:"cost_usd"`
		CostKnown   bool    `json:"cost_known"`
		WindowStart string  `json:"window_start"`
		WindowEnd   string  `json:"window_end"`
	} `json:"usage"`
}

func listRows(t *testing.T, body string) []listRow {
	t.Helper()
	var resp struct {
		Items []listRow `json:"items"`
		Total int       `json:"total"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("unmarshal list: %v\nbody: %s", err, body)
	}
	if resp.Total != len(resp.Items) {
		t.Fatalf("total = %d but %d rows: the envelope disagrees with itself", resp.Total, len(resp.Items))
	}
	return resp.Items
}

func seedBudget(t *testing.T, f *fakeBudgetService, scopeID string, id uint64) {
	t.Helper()
	b := &model.AIBudget{ScopeType: "user", ScopeID: scopeID, Period: "daily", Action: model.BudgetActionAlert, Enabled: true}
	b.ID = id
	f.rows = append(f.rows, b)
}

// TestBudgetListCarriesEachRowsOwnUsage: two budgets, two figures. The join
// is by budget id, and a figure on the wrong row is worse than no figure —
// an operator would read one scope's spend as another's.
func TestBudgetListCarriesEachRowsOwnUsage(t *testing.T) {
	h, svc := newBudgetHandler()
	seedBudget(t, svc, "alpha", 1)
	seedBudget(t, svc, "beta", 2)
	win := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	m := &fakeMeasurer{measured: []usagebudget.Measurement{
		// Deliberately out of row order: the join must not rely on position.
		{BudgetID: 2, Tokens: 9000, CostKnown: true, CostUSD: 0.9, WindowStart: win, WindowEnd: win.Add(24 * time.Hour)},
		{BudgetID: 1, Tokens: 120, CostKnown: false, WindowStart: win, WindowEnd: win.Add(24 * time.Hour)},
	}}
	h.SetBudgetMeasurer(m)

	w, _, _, _ := doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	rows := listRows(t, w.Body.String())
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}

	if rows[0].Usage == nil || rows[1].Usage == nil {
		t.Fatalf("a measured row carries no usage: %+v", rows)
	}
	if rows[0].Usage.Tokens != 120 {
		t.Errorf("row 1 tokens = %d, want 120 — the figure landed on the wrong row", rows[0].Usage.Tokens)
	}
	if rows[0].Usage.CostKnown {
		t.Errorf("row 1 CostKnown = true, want false: no ledger row in its window carried a cost")
	}
	if rows[1].Usage.Tokens != 9000 || !rows[1].Usage.CostKnown || rows[1].Usage.CostUSD != 0.9 {
		t.Errorf("row 2 usage = %+v, want 9000 tokens and USD 0.9 known", *rows[1].Usage)
	}
	// The window is labelled in UTC so the page can say what the figure covers.
	if rows[0].Usage.WindowStart != "2026-12-10T00:00:00Z" || rows[0].Usage.WindowEnd != "2026-12-11T00:00:00Z" {
		t.Errorf("row 1 window = [%s, %s), want the UTC day", rows[0].Usage.WindowStart, rows[0].Usage.WindowEnd)
	}

	// The budget's own fields are unchanged by the wrapper: the console
	// reads them off the same object as before `usage` existed.
	if rows[0].ID != 1 || rows[0].Action != model.BudgetActionAlert || rows[0].Blocked {
		t.Errorf("row 1 budget fields = %+v; embedding must not alter them", rows[0])
	}
}

// TestBudgetListWithoutAMeasurerHasNoUsageField: unwired, the row carries no
// `usage` key at all — not `null`, not zeros. The console distinguishes
// "not measured" (no bar) from "measured zero" (an empty bar), and only the
// first is true here.
func TestBudgetListWithoutAMeasurerHasNoUsageField(t *testing.T) {
	h, svc := newBudgetHandler()
	seedBudget(t, svc, "alpha", 1)

	w, _, _, _ := doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"usage"`) {
		t.Errorf("an unwired measurer emitted a usage field; the page would draw a bar for a figure nobody computed:\n%s", w.Body.String())
	}
	if rows := listRows(t, w.Body.String()); len(rows) != 1 || rows[0].ID != 1 {
		t.Errorf("rows = %+v; budgets must still list without a measurer", rows)
	}
}

// TestBudgetListSurvivesAMeasurementFailure: the ledger being unreadable
// must not stop an operator from seeing or later editing their budgets.
// The list answers 200 with the rows intact and no usage.
func TestBudgetListSurvivesAMeasurementFailure(t *testing.T) {
	h, svc := newBudgetHandler()
	seedBudget(t, svc, "alpha", 1)
	h.SetBudgetMeasurer(&fakeMeasurer{err: errors.New("ledger unavailable")})

	w, _, _, _ := doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list with a failing measurer: %d %s\nbudgets must stay reachable when the ledger is not", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"usage"`) {
		t.Errorf("a failed measurement produced a usage field:\n%s", w.Body.String())
	}
	if rows := listRows(t, w.Body.String()); len(rows) != 1 {
		t.Errorf("rows = %d, want 1", len(rows))
	}
}

// TestBudgetListUsesThePartialResultOfAFailedMeasurement: Measure reports
// the budgets it could read alongside the error for the ones it could not.
// The readable rows keep their figures; only the failed row is unmeasured.
func TestBudgetListUsesThePartialResultOfAFailedMeasurement(t *testing.T) {
	h, svc := newBudgetHandler()
	seedBudget(t, svc, "alpha", 1)
	seedBudget(t, svc, "beta", 2)
	win := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	h.SetBudgetMeasurer(&fakeMeasurer{
		measured: []usagebudget.Measurement{{BudgetID: 1, Tokens: 42, WindowStart: win, WindowEnd: win.Add(24 * time.Hour)}},
		err:      errors.New("budget 2 (user beta daily): ledger unavailable"),
	})

	w, _, _, _ := doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	rows := listRows(t, w.Body.String())
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].Usage == nil || rows[0].Usage.Tokens != 42 {
		t.Errorf("row 1 usage = %+v; one unreadable budget must not cost the readable one its figure", rows[0].Usage)
	}
	if rows[1].Usage != nil {
		t.Errorf("row 2 usage = %+v; a budget whose read failed is unmeasured, not zero", *rows[1].Usage)
	}
}

// TestBudgetListOmitsUsageForABudgetWithNoWindow: Measure reports a budget
// whose period is undeclared with zero-valued bounds. Its figure measures
// nothing, so it is left off rather than labelled "0001-01-01".
func TestBudgetListOmitsUsageForABudgetWithNoWindow(t *testing.T) {
	h, svc := newBudgetHandler()
	seedBudget(t, svc, "alpha", 1)
	h.SetBudgetMeasurer(&fakeMeasurer{measured: []usagebudget.Measurement{
		{BudgetID: 1, Tokens: 7, WindowStart: time.Time{}, WindowEnd: time.Time{}},
	}})

	w, _, _, _ := doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"usage"`) {
		t.Errorf("a budget with no window got a usage block:\n%s", w.Body.String())
	}
	// Only the usage block is inspected for the zero time. The rows here are
	// seeded straight into the fake, so their created_at / updated_at are
	// zero too — that is the fixture, not the handler, and a real row gets
	// its timestamps from the database. An earlier version of this test
	// scanned the whole body and went red on those columns.
	if rows := listRows(t, w.Body.String()); len(rows) != 1 || rows[0].Usage != nil {
		t.Errorf("rows = %+v; the budget with no window must carry no usage", rows)
	}
}

// TestBudgetListMeasuresOncePerRequest: Measure is one call for the whole
// list, not one per row. A per-row read would turn a long budget list into
// a ledger query fan-out on every page load.
func TestBudgetListMeasuresOncePerRequest(t *testing.T) {
	h, svc := newBudgetHandler()
	for _, id := range []uint64{1, 2, 3} {
		seedBudget(t, svc, "s", id)
	}
	m := &fakeMeasurer{}
	h.SetBudgetMeasurer(m)

	if _, _, _, _ = doBudget(t, h, admin, http.MethodGet, "/v1/aiops/budgets", ""); m.calls != 1 {
		t.Fatalf("Measure called %d times for one list request, want 1", m.calls)
	}
}

// TestBudgetListDoesNotMeasureForANonAdmin: the gate refuses before any
// budget work happens, so a refused caller cannot drive ledger reads.
func TestBudgetListDoesNotMeasureForANonAdmin(t *testing.T) {
	h, svc := newBudgetHandler()
	seedBudget(t, svc, "alpha", 1)
	m := &fakeMeasurer{}
	h.SetBudgetMeasurer(m)

	w, _, _, _ := doBudget(t, h, plain, http.MethodGet, "/v1/aiops/budgets", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin list: %d, want 403", w.Code)
	}
	if m.calls != 0 {
		t.Errorf("Measure called %d time(s) for a refused request", m.calls)
	}
}
