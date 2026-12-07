package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
)

// TestMutatingProposalRepo_ResumePayloadRoundTrip pins the schema
// level shape of the resume snapshot columns (open-webui-adopt-
// governance): the JSON text persists and reads back unchanged, and
// the truncated flag survives.
func TestMutatingProposalRepo_ResumePayloadRoundTrip(t *testing.T) {
	repo := newProposalRepo(t)
	ctx := context.Background()

	payload, truncated := model.BuildResumeSnapshot(model.ResumeSnapshot{
		SessionID:     "sess-1",
		Provider:      "openai",
		Model:         "gpt-4o-mini",
		AgentRole:     "default",
		UserMessage:   "重启 nginx",
	})
	if truncated {
		t.Fatalf("small snapshot must not be truncated")
	}

	p := &model.MutatingProposal{
		SessionID:       "sess-1",
		ToolName:        "host_restart_service",
		ArgsJSON:        `{}`,
		ToolClass:       "write",
		ReviewerAgent:   "reviewer",
		ReviewerTaskID:  "t1",
		ResumePayload:   &payload,
		ResumeTruncated: truncated,
	}
	if err := repo.Insert(ctx, p); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	got, err := repo.Get(ctx, p.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ResumePayload == nil || *got.ResumePayload != payload {
		t.Fatalf("ResumePayload did not round trip: got %v", got.ResumePayload)
	}
	if got.ResumeTruncated {
		t.Fatalf("ResumeTruncated should persist as false")
	}
	if m, ok := got.ResumeContext(); !ok || m["session_id"] != "sess-1" {
		t.Fatalf("ResumeContext read back failed: %v ok=%v", m, ok)
	}

	// A proposal without a snapshot reads back nil (nullable column).
	bare := &model.MutatingProposal{
		SessionID: "sess-2", ToolName: "t", ArgsJSON: "{}",
		ToolClass: "write", ReviewerAgent: "reviewer", ReviewerTaskID: "t2",
	}
	if err := repo.Insert(ctx, bare); err != nil {
		t.Fatalf("Insert bare: %v", err)
	}
	got2, _ := repo.Get(ctx, bare.ID)
	if got2.ResumePayload != nil {
		t.Fatalf("no-snapshot proposal should read back nil, got %v", *got2.ResumePayload)
	}
	if _, ok := got2.ResumeContext(); ok {
		t.Fatalf("ResumeContext on nil payload must be not-ok")
	}
}

// TestMutatingProposalRepo_ResumePayloadOverCapRefused pins the size
// guard: the builder already caps at MaxResumePayloadBytes, so an
// oversized payload reaching Insert is a caller bug and is refused
// rather than silently written.
func TestMutatingProposalRepo_ResumePayloadOverCapRefused(t *testing.T) {
	repo := newProposalRepo(t)
	ctx := context.Background()

	big := strings.Repeat("x", model.MaxResumePayloadBytes+1)
	p := &model.MutatingProposal{
		SessionID: "sess-1", ToolName: "t", ArgsJSON: "{}",
		ToolClass: "write", ReviewerAgent: "reviewer", ReviewerTaskID: "t1",
		ResumePayload: &big,
	}
	if err := repo.Insert(ctx, p); !errors.Is(err, errs.ErrInvalid) {
		t.Fatalf("oversize resume payload should be refused with ErrInvalid, got %v", err)
	}
}
