package main

import (
	"context"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagewriter"
	"github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/ports"
)

// The adapter is where a chat model call becomes a ledger row (ai-observability
// group B). The kernel half is tested in pigagent; what is tested here is the
// translation and the two things a wrong translation makes invisible:
//
//   - identity read off the ctx (an unattributed chat row hides the coverage
//     ratio the design defines as the metric for "which caller forgot");
//   - the fields the kernel cannot know left empty rather than guessed.

// capturingRepo is a usagewriter.Repo that keeps what it was asked to store.
type capturingRepo struct {
	rows []*aiops.UsageRecord
}

func (c *capturingRepo) BatchInsert(_ context.Context, rows []*aiops.UsageRecord, _ int) error {
	c.rows = append(c.rows, rows...)
	return nil
}

func newCapturingObserver(t *testing.T) (ports.UsageObserver, *capturingRepo) {
	t.Helper()
	repo := &capturingRepo{}
	w := usagewriter.New(repo, usagewriter.Config{Enabled: true}, nil)
	o := newUsageObserver(w)
	if o == nil {
		t.Fatal("newUsageObserver returned nil for a writer")
	}
	return o, repo
}

// flush closes the writer so its queued rows reach the repo.
func flush(t *testing.T, o ports.UsageObserver) {
	t.Helper()
	o.(*usageObserver).writer.Close()
}

func TestObserveWritesOneChatRow(t *testing.T) {
	o, repo := newCapturingObserver(t)
	err := o.Observe(context.Background(), "sess-7", ports.ModelCallUsage{
		TranscriptUsage: ports.TranscriptUsage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 30, CostUSD: 0.5},
		ProviderID:      "anthropic",
		ModelRequested:  "claude-x",
		ModelServed:     "claude-x-2026",
		TotalMs:         1500,
		TTFTMs:          250,
	})
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	flush(t, o)
	if len(repo.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(repo.rows))
	}
	r := repo.rows[0]
	if r.Source != aiops.UsageSourceChat {
		t.Errorf("source = %q, want chat", r.Source)
	}
	if r.SessionID != "sess-7" {
		t.Errorf("session = %q, want sess-7", r.SessionID)
	}
	if r.ProviderID != "anthropic" || r.ModelRequested != "claude-x" || r.ModelServed != "claude-x-2026" {
		t.Errorf("model identity = %q/%q/%q", r.ProviderID, r.ModelRequested, r.ModelServed)
	}
	if r.InputTokens != 100 || r.OutputTokens != 20 {
		t.Errorf("tokens = %d/%d, want 100/20", r.InputTokens, r.OutputTokens)
	}
	if r.CacheReadTokens == nil || *r.CacheReadTokens != 30 {
		t.Errorf("cache read = %v, want 30", r.CacheReadTokens)
	}
	if r.TotalMs == nil || *r.TotalMs != 1500 || r.TTFTMs == nil || *r.TTFTMs != 250 {
		t.Errorf("durations = %v/%v, want 1500/250", r.TotalMs, r.TTFTMs)
	}
	if r.Status != aiops.UsageStatusOK {
		t.Errorf("status = %q, want ok", r.Status)
	}
	// 身份字段 kernel 不知道，必须留空而不是编一个。
	if r.RouteID != "" || r.KeyFingerprint != "" || r.SpanID != "" {
		t.Errorf("a field the kernel cannot know was filled: route=%q key=%q span=%q", r.RouteID, r.KeyFingerprint, r.SpanID)
	}
}

func TestObserveReadsIdentityOffTheCtx(t *testing.T) {
	o, repo := newCapturingObserver(t)
	ctx := domain.WithUsageIdentity(context.Background(), domain.UsageIdentity{
		SessionID: "sess-9", UserID: "42", AgentRole: "rca", IncidentID: "77", TaskID: "task-3",
	})
	if err := o.Observe(ctx, "sess-7", ports.ModelCallUsage{TranscriptUsage: ports.TranscriptUsage{InputTokens: 1}}); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	flush(t, o)
	r := repo.rows[0]
	if r.SessionID != "sess-9" || r.UserID != "42" || r.AgentRole != "rca" || r.IncidentID != "77" || r.TaskID != "task-3" {
		t.Errorf("identity not taken from ctx: session=%q user=%q role=%q incident=%q task=%q",
			r.SessionID, r.UserID, r.AgentRole, r.IncidentID, r.TaskID)
	}
}

func TestObserveMarksAnUnstampedSessionUnattributed(t *testing.T) {
	o, repo := newCapturingObserver(t)
	if err := o.Observe(context.Background(), "", ports.ModelCallUsage{}); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	flush(t, o)
	if got := repo.rows[0].SessionID; got != "unattributed" {
		t.Errorf("session = %q, want the unattributed bucket", got)
	}
}

func TestObserveReportsAFailedCallWithItsClass(t *testing.T) {
	cases := map[string]string{
		"anthropic: HTTP 401: authentication_error: invalid x-api-key": "authentication_failed",
		"openai: HTTP 429: rate limit exceeded":                        "rate_limited",
		"anthropic: HTTP 500: internal server error":                   "server_failed",
		"anthropic: HTTP 403: forbidden: Request not allowed":          "authentication_failed",
		"connection reset by peer":                                     "upstream_error",
	}
	for message, want := range cases {
		o, repo := newCapturingObserver(t)
		if err := o.Observe(context.Background(), "s", ports.ModelCallUsage{Failed: true, ErrorMessage: message}); err != nil {
			t.Fatalf("Observe: %v", err)
		}
		flush(t, o)
		r := repo.rows[0]
		if r.Status != aiops.UsageStatusError {
			t.Errorf("%q: status = %q, want error", message, r.Status)
		}
		if r.ErrorClass != want {
			t.Errorf("%q: class = %q, want %q", message, r.ErrorClass, want)
		}
	}
}

func TestObserveReportsUnobservedDurationsAsNull(t *testing.T) {
	o, repo := newCapturingObserver(t)
	if err := o.Observe(context.Background(), "s", ports.ModelCallUsage{
		TotalMs: ports.Unobserved, TTFTMs: ports.Unobserved,
	}); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	flush(t, o)
	r := repo.rows[0]
	// NULL 是「没测到」；0 是「测到 0」。两者不能混。
	if r.TotalMs != nil || r.TTFTMs != nil {
		t.Errorf("durations = %v/%v, want NULL for unobserved", r.TotalMs, r.TTFTMs)
	}
}

func TestNewUsageObserverIsNilWithoutAWriter(t *testing.T) {
	if newUsageObserver(nil) != nil {
		t.Fatal("newUsageObserver(nil) is non-nil: the kernel's nil-safe path depends on it")
	}
}
