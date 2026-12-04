package chatruntime

import (
	"context"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/basetool"
	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// stampUsageIdentity is the chat path's one stamp point: session from the
// session, user from the request, role from the persona. The ledger reads
// it through domain.UsageIdentityFromContext, which is what this asserts
// against — the reader the decorator actually uses, not the writer's own
// accessor.
func TestStampUsageIdentityChatShape(t *testing.T) {
	sess := &aiopsmodel.Session{ID: "sess-abc"}
	req := &Request{UserID: 42}

	ctx := stampUsageIdentity(context.Background(), req, sess, "sre")

	want := domain.UsageIdentity{SessionID: "sess-abc", UserID: "42", AgentRole: "sre"}
	if got := domain.UsageIdentityFromContext(ctx); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
	// basetool's accessor is the same key, so a tool-side reader agrees.
	if got := basetool.UsageIdentityFromContext(ctx); got != want {
		t.Fatalf("basetool reader disagrees: %+v", got)
	}
}

func TestStampUsageIdentityNilSafe(t *testing.T) {
	base := context.Background()
	if got := stampUsageIdentity(base, nil, nil, "x"); got != base {
		t.Fatal("nil req/sess should return ctx unchanged")
	}
	if !domain.UsageIdentityFromContext(stampUsageIdentity(base, nil, nil, "")).IsZero() {
		t.Fatal("nil stamp should leave no identity")
	}
}
