// Package usagereport is the write side of the AI usage ledger for
// producers that are NOT the model-call path: the AI gateway pushing its
// usage back to the manager (ai-observability 5.1/5.2).
//
// 5.1's finding drives the shape: there is no gateway data plane to poll
// (the repo's `higress-console` is a consumer-resolver control plane, not
// a usage data plane, and no Higress gateway is deployed), so the only
// workable protocol is PUSH — the gateway reports each settled call.
//
// The report is a narrow, honest subset of the ledger row: who called
// (consumer), which model, how many tokens, how long. It is deliberately
// NOT a general "write any row" API: the source is fixed to
// `higress`, the identity chain is what the gateway knows (consumer key
// and, when present, the session), and the timestamp comes from the
// reporter (the manager stamps its own arrival time otherwise, which
// would make a delayed report land in the wrong window).
package usagereport

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// ErrInvalidReport is what a malformed report maps to.
var ErrInvalidReport = errs.ErrInvalid

// Report is one gateway-settled call as the gateway knows it.
//
// Every field is optional except ConsumerKey and Tokens: a report without
// a consumer cannot be attributed to anyone, and a report without tokens
// says nothing about spend.
type Report struct {
	// ConsumerKey identifies the gateway consumer (the Higress consumer
	// name / API-key id). Required: it is the dimension 5.2 exists for.
	ConsumerKey string `json:"consumer_key"`
	// ProviderID / ModelRequested / ModelServed are the model identity,
	// spelled the ledger's way (three levels, D1).
	ProviderID     string `json:"provider_id,omitempty"`
	ModelRequested string `json:"model_requested,omitempty"`
	ModelServed    string `json:"model_served,omitempty"`
	// InputTokens / OutputTokens are the provider-reported counts.
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	// TotalMs is the wall-clock duration of the call, milliseconds.
	TotalMs *int64 `json:"total_ms,omitempty"`
	// SessionID / TaskID / IncidentID / UserID are the identity chain the
	// gateway happens to know. Empty is honest, not an error: the ledger
	// files an unattributed session as such.
	SessionID   string `json:"session_id,omitempty"`
	TaskID      string `json:"task_id,omitempty"`
	IncidentID  string `json:"incident_id,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	AgentRole   string `json:"agent_role,omitempty"`
	// RouteID ties the gateway's own attempts of one logical request
	// together (D5). Optional: without it the row stands alone.
	RouteID string `json:"route_id,omitempty"`
	// Attempt is the 1-based ordinal within the route. 0 = not a chain.
	Attempt int `json:"attempt,omitempty"`
	// Status is "ok" | "error"; ErrorClass is the ledger's closed five-way
	// class when the call failed.
	Status     string `json:"status,omitempty"`
	ErrorClass string `json:"error_class,omitempty"`
	// Ts is when the call settled (RFC3339). Optional: the manager stamps
	// its arrival time when the reporter does not say.
	Ts *time.Time `json:"ts,omitempty"`
	// CostReportedUSD is the provider's own cost figure, when it sent one.
	CostReportedUSD *float64 `json:"cost_reported_usd,omitempty"`
}

// Validate reports why a report is unusable, or nil when it is fine.
//
// The rules are the ledger's own: a row must say who spent (consumer), it
// must say something about spend (tokens), and it must not claim a source
// it is not (the source is fixed by this endpoint, not by the reporter).
func (r Report) Validate() error {
	if strings.TrimSpace(r.ConsumerKey) == "" {
		return fmt.Errorf("%w: consumer_key is required", ErrInvalidReport)
	}
	// A refused call (rate_limited) consumed nothing — that report is
	// still meaningful, it is the 5.3 limit-hit record. So the token rule
	// applies only to settled (ok) rows: a row that claims success but
	// reports no tokens says nothing about spend.
	if !(r.Status == model.UsageStatusError) && r.InputTokens <= 0 && r.OutputTokens <= 0 {
		return fmt.Errorf("%w: a report with no tokens says nothing about spend", ErrInvalidReport)
	}
	if r.Status != "" && r.Status != model.UsageStatusOK && r.Status != model.UsageStatusError {
		return fmt.Errorf("%w: status %q is neither ok nor error", ErrInvalidReport, r.Status)
	}
	if r.Attempt < 0 {
		return fmt.Errorf("%w: attempt must not be negative", ErrInvalidReport)
	}
	// An error row must carry its class: the class is what the gateway
	// surfaces as a rate-limit hit (rate_limited) vs an upstream fault,
	// and the observability surface aggregates on it (5.3). An error row
	// without a class would be invisible to that aggregation.
	if r.Status == model.UsageStatusError && strings.TrimSpace(r.ErrorClass) == "" {
		return fmt.Errorf("%w: an error report must carry error_class", ErrInvalidReport)
	}
	// A limited (rejected) call consumed no tokens: the ledger's own rule
	// for a refused request is "no tokens, no cost" (D4), so a rate-limit
	// report claiming spend is contradictory.
	if r.ErrorClass == pigmodel.ErrorClassRateLimited && (r.InputTokens > 0 || r.OutputTokens > 0) {
		return fmt.Errorf("%w: a rate-limited report must not claim tokens (the call was refused)", ErrInvalidReport)
	}
	return nil
}

// Row maps a valid report onto the persisted ledger row.
//
// The source is fixed here (higress) rather than taken from the report:
// an endpoint that lets its caller choose the source column would let a
// caller file gateway traffic as chat traffic, which is exactly the
// confusion the source dimension exists to prevent.
func (r Report) Row(now time.Time) *model.UsageRecord {
	ts := now.UTC()
	if r.Ts != nil && !r.Ts.IsZero() {
		ts = r.Ts.UTC()
	}
	status := r.Status
	if status == "" {
		status = model.UsageStatusOK
	}
	session := r.SessionID
	if session == "" {
		session = model.UsageSessionUnattributed
	}
	row := &model.UsageRecord{
		TS:              ts,
		RouteID:         r.RouteID,
		Attempt:         r.Attempt,
		Source:          model.UsageSourceHigress,
		SessionID:       session,
		TaskID:          r.TaskID,
		IncidentID:      r.IncidentID,
		UserID:          r.UserID,
		AgentRole:       r.AgentRole,
		ConsumerKey:     r.ConsumerKey,
		ProviderID:      r.ProviderID,
		ModelRequested:  r.ModelRequested,
		ModelServed:     r.ModelServed,
		InputTokens:     r.InputTokens,
		OutputTokens:    r.OutputTokens,
		CostReportedUSD: r.CostReportedUSD,
		Status:          status,
		ErrorClass:      r.ErrorClass,
	}
	if r.TotalMs != nil {
		v := *r.TotalMs
		row.TotalMs = &v
	}
	return row
}

// Writer is the ledger write port (usagewriter.Writer satisfies it).
type Writer interface {
	Capture(ctx context.Context, r *model.UsageRecord)
}

// Usecase is the report facade: validate, map, hand to the writer.
type Usecase struct {
	writer Writer
	now    func() time.Time
}

// NewUsecase wires the ledger writer. A nil writer makes every report a
// no-op — the gateway keeps serving, the ledger just does not grow.
func NewUsecase(w Writer) *Usecase {
	return &Usecase{writer: w, now: time.Now}
}

// SetClock replaces the arrival-time source (tests).
func (u *Usecase) SetClock(fn func() time.Time) {
	if u != nil && fn != nil {
		u.now = fn
	}
}

// Report accepts one gateway usage report and writes it to the ledger.
//
// It returns the number of rows written (0 or 1) and an error: a
// malformed report is the caller's fault and says so; a nil writer is not
// an error (the ledger is off or unwired, and the gateway's call still
// succeeded).
func (u *Usecase) Report(ctx context.Context, r Report) (int, error) {
	if u == nil {
		return 0, nil
	}
	if err := r.Validate(); err != nil {
		return 0, err
	}
	if u.writer == nil {
		return 0, nil
	}
	u.writer.Capture(ctx, r.Row(u.now()))
	return 1, nil
}
