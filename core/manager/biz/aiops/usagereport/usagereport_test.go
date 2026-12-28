package usagereport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

type fakeWriter struct {
	rows []*model.UsageRecord
}

func (f *fakeWriter) Capture(_ context.Context, r *model.UsageRecord) { f.rows = append(f.rows, r) }

func okReport() Report {
	ms := int64(1200)
	return Report{
		ConsumerKey:    "acme-corp",
		ProviderID:     "openai",
		ModelRequested: "gpt-4o",
		ModelServed:    "gpt-4o-2024",
		InputTokens:    100,
		OutputTokens:   40,
		TotalMs:        &ms,
		SessionID:      "sess-1",
	}
}

// TestReportWritesTheHigressRow — the row lands under source=higress with
// the consumer key, and the reporter cannot choose another source.
func TestReportWritesTheHigressRow(t *testing.T) {
	w := &fakeWriter{}
	u := NewUsecase(w)
	n, err := u.Report(context.Background(), okReport())
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if n != 1 || len(w.rows) != 1 {
		t.Fatalf("written = %d rows = %d, want 1/1", n, len(w.rows))
	}
	row := w.rows[0]
	if row.Source != model.UsageSourceHigress {
		t.Errorf("source = %q, want higress", row.Source)
	}
	if row.ConsumerKey != "acme-corp" {
		t.Errorf("consumer_key = %q", row.ConsumerKey)
	}
	if row.InputTokens != 100 || row.OutputTokens != 40 {
		t.Errorf("tokens = %d/%d", row.InputTokens, row.OutputTokens)
	}
	if row.TotalMs == nil || *row.TotalMs != 1200 {
		t.Errorf("total_ms = %v", row.TotalMs)
	}
	if row.SessionID != "sess-1" {
		t.Errorf("session_id = %q", row.SessionID)
	}
	if row.Status != model.UsageStatusOK {
		t.Errorf("status = %q, want ok", row.Status)
	}
}

// TestReportWithoutSessionIsUnattributed — the gateway may not know the
// session; the row says so rather than pretending.
func TestReportWithoutSessionIsUnattributed(t *testing.T) {
	w := &fakeWriter{}
	u := NewUsecase(w)
	in := okReport()
	in.SessionID = ""
	if _, err := u.Report(context.Background(), in); err != nil {
		t.Fatalf("Report: %v", err)
	}
	if w.rows[0].SessionID != model.UsageSessionUnattributed {
		t.Errorf("session_id = %q, want unattributed", w.rows[0].SessionID)
	}
}

// TestReportRejectsUnusableReports — a report with no consumer or no
// tokens says nothing about spend and is refused.
func TestReportRejectsUnusableReports(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Report)
	}{
		{"no consumer", func(r *Report) { r.ConsumerKey = "" }},
		{"no tokens", func(r *Report) { r.InputTokens, r.OutputTokens = 0, 0 }},
		{"bad status", func(r *Report) { r.Status = "weird" }},
		{"negative attempt", func(r *Report) { r.Attempt = -1 }},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			w := &fakeWriter{}
			u := NewUsecase(w)
			in := okReport()
			tc.mut(&in)
			n, err := u.Report(context.Background(), in)
			if !errors.Is(err, errs.ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
			if n != 0 || len(w.rows) != 0 {
				t.Errorf("a refused report wrote %d rows", len(w.rows))
			}
		})
	}
}

// TestReportUsesTheReportedTimestampWhenGiven — a delayed report lands in
// the window it belongs to, not the arrival window.
func TestReportUsesTheReportedTimestampWhenGiven(t *testing.T) {
	w := &fakeWriter{}
	u := NewUsecase(w)
	arrival := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	u.SetClock(func() time.Time { return arrival })
	settled := arrival.Add(-2 * time.Hour)
	in := okReport()
	in.Ts = &settled
	if _, err := u.Report(context.Background(), in); err != nil {
		t.Fatalf("Report: %v", err)
	}
	if !w.rows[0].TS.Equal(settled) {
		t.Errorf("ts = %v, want the reported %v", w.rows[0].TS, settled)
	}
}

// TestReportWithoutWriterIsNotAnError — the ledger being off must not
// fail the gateway's call.
func TestReportWithoutWriterIsNotAnError(t *testing.T) {
	u := NewUsecase(nil)
	n, err := u.Report(context.Background(), okReport())
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if n != 0 {
		t.Errorf("written = %d, want 0", n)
	}
}
