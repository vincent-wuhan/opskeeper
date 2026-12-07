package approval

import (
	"context"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// The fingerprint's one job is to name the payload a decision was made on
// so the executor can later ask "is what I am about to run that payload?".
// Key order and whitespace are not payload; bytes changed are.
func TestPayloadFingerprintIgnoresOrderButNotValues(t *testing.T) {
	a := PayloadFingerprint(`{"runner":"ssh","target":"web-1","cmd":"restart nginx"}`)
	b := PayloadFingerprint(`{"cmd":"restart nginx","target":"web-1","runner":"ssh"}`)
	if a != b {
		t.Fatalf("key order changed the fingerprint: %q vs %q", a, b)
	}
	c := PayloadFingerprint(`{"cmd":"reboot","target":"web-1","runner":"ssh"}`)
	if a == c {
		t.Fatal("a changed value did not change the fingerprint")
	}
}

func TestPayloadFingerprintIsStable(t *testing.T) {
	const p = `{"kind":"shell_command","command":"systemctl restart opskeeper"}`
	if PayloadFingerprint(p) != PayloadFingerprint(p) {
		t.Fatal("the same payload fingerprints differently across calls")
	}
	if len(PayloadFingerprint(p)) != 64 {
		t.Fatalf("fingerprint length = %d, want a sha-256 hex string", len(PayloadFingerprint(p)))
	}
}

// An unparseable payload hashes over its raw bytes, where any change at all
// is drift — the safe direction for a comparison that cannot canonicalise.
func TestPayloadFingerprintOfUnparseablePayloadIsByteStable(t *testing.T) {
	p := `not json at all`
	if PayloadFingerprint(p) != PayloadFingerprint(p) {
		t.Fatal("unparseable payload fingerprint is not stable")
	}
	if PayloadFingerprint(p) == PayloadFingerprint(p+"x") {
		t.Fatal("a byte change to an unparseable payload did not change the fingerprint")
	}
}

// driftRepo records the Decide fields and applies them to the row, so the
// test can see both the fingerprint stamp and the void land. It applies
// every field generically — unlike countingRepo, it accepts a decision on
// an approved row, because voiding a drifted approval writes rejected onto
// exactly such a row (that write is the integration seam the real store
// must allow for the void to be visible at all).
type driftRepo struct {
	countingRepo
	decides []map[string]any
}

func (r *driftRepo) Decide(_ context.Context, id string, fields map[string]any) error {
	r.decides = append(r.decides, fields)
	a, ok := r.rows[id]
	if !ok {
		return errs.ErrNotFound
	}
	if s, ok := fields["status"].(string); ok {
		a.Status = s
	}
	if u, ok := fields["approved_by"].(uint64); ok {
		a.ApprovedBy = &u
	}
	if blob, ok := fields["signers_json"].(string); ok {
		a.SignersJSON = &blob
	}
	if fp, ok := fields["approved_payload_fingerprint"].(string); ok {
		a.ApprovedPayloadFingerprint = fp
	}
	if reason, ok := fields["reason"].(string); ok {
		a.Reason = &reason
	}
	return nil
}

// TestAFingerprintedApprovalThatDriftsIsVoidedBeforeExecution is the change
// itself: between the approving signature and the executor, the stored
// payload changed. The approval does not run. The row reads rejected with
// reason=payload_changed, and the executor's log stays empty.
func TestAFingerprintedApprovalThatDriftsIsVoidedBeforeExecution(t *testing.T) {
	var ran []string
	repo := &driftRepo{countingRepo: countingRepo{rows: map[string]*model.Approval{}}}
	uc := NewUsecase(repo, nil)
	uc.RegisterExecutor("restart_service", func(_ context.Context, p string) (string, error) {
		ran = append(ran, p)
		return `{"ok":true}`, nil
	})

	row, err := uc.Propose(context.Background(), ProposeInput{
		Kind: "restart_service", Title: "t", Payload: map[string]string{"target": "web-1"},
	})
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}

	// Simulate the drift: what the operator is about to authorise is no
	// longer what the row stored when they were reading it. The approving
	// signature stamps the fingerprint over the payload as read at decide
	// time; mutate the stored payload afterwards, before the decide path
	// runs, to stand in for whatever changed it.
	decided, _, err := uc.Sign(context.Background(), Signer{UserID: 7, Role: "admin"}, row.ID)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	_ = decided

	// The executor ran the first time (Sign both decides and executes).
	// The fingerprint stamped at decide time matched the payload as read,
	// so this first execution is legitimate.
	if len(ran) != 1 {
		t.Fatalf("executor ran %d times on a clean approval, want 1", len(ran))
	}

	// Now the second decision on a row whose payload drifted between its
	// stored fingerprint and its stored payload — the case the whole
	// mechanism exists for. Forge a row whose fingerprint says one payload
	// and whose payload says another.
	forged := &model.Approval{
		ID: "drifted-row", Kind: "restart_service", Title: "t",
		PayloadJSON:               `{"target":"web-999"}`,
		Status:                    model.StatusApproved,
		ApprovedPayloadFingerprint: PayloadFingerprint(`{"target":"web-1"}`),
	}
	repo.rows[forged.ID] = forged

	_, _, execErr := uc.runExecutorForTest(context.Background(), forged, forged.ID)
	if execErr == nil {
		t.Fatal("a drifted payload executed under its stale approval")
	}
	if len(ran) != 1 {
		t.Fatalf("executor ran %d times after the drift, want the drifted approval to never run", len(ran))
	}
	last := repo.decides[len(repo.decides)-1]
	if last["status"] != model.StatusRejected {
		t.Fatalf("void status = %v, want rejected", last["status"])
	}
	if last["reason"] != ReasonPayloadChanged {
		t.Fatalf("void reason = %v, want %q", last["reason"], ReasonPayloadChanged)
	}
}

// TestAHistoricalApprovalWithoutFingerprintStillRuns is the compatibility
// rule: rows that predate the column carry no fingerprint, and a decision
// made without one is not retroactively voided.
func TestAHistoricalApprovalWithoutFingerprintStillRuns(t *testing.T) {
	var ran []string
	uc := newCountingUC(t, &ran)
	row, err := uc.Propose(context.Background(), ProposeInput{
		Kind: "restart_service", Title: "t", Payload: map[string]string{"target": "web-1"},
	})
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	// Stand in for the historical row: approved before the column existed,
	// so no fingerprint was ever stamped on it.
	repo := uc.repo.(*countingRepo)
	historical := &model.Approval{
		ID: "old-row", Kind: "restart_service", Title: "t",
		PayloadJSON: `{"target":"web-1"}`,
		Status:      model.StatusApproved,
	}
	repo.rows[historical.ID] = historical
	_ = row

	fresh, decided, execErr := uc.runExecutorForTest(context.Background(), historical, historical.ID)
	if execErr != nil {
		t.Fatalf("a historical approval without a fingerprint was voided: %v", execErr)
	}
	if !decided || fresh.Status != model.StatusExecuted {
		t.Fatalf("historical approval did not execute: status=%q decided=%v", fresh.Status, decided)
	}
}

// TestAMatchedFingerprintExecutes is the happy path: a fingerprinted
// approval whose payload still matches what was approved runs.
func TestAMatchedFingerprintExecutes(t *testing.T) {
	var ran []string
	uc := newCountingUC(t, &ran)
	payload := `{"target":"web-1"}`
	matched := &model.Approval{
		ID: "matched-row", Kind: "restart_service", Title: "t",
		PayloadJSON:               payload,
		Status:                    model.StatusApproved,
		ApprovedPayloadFingerprint: PayloadFingerprint(payload),
	}
	uc.repo.(*countingRepo).rows[matched.ID] = matched

	_, _, err := uc.runExecutorForTest(context.Background(), matched, matched.ID)
	if err != nil {
		t.Fatalf("a matching fingerprint refused to execute: %v", err)
	}
	if len(ran) != 1 {
		t.Fatalf("executor ran %d times, want 1", len(ran))
	}
}

// TestTheApprovingSignatureStampsTheFingerprintOnTheRow proves the stamp
// happens on the decide path, from the payload as read at decide time — so
// the comparison later is against what the human actually answered about.
func TestTheApprovingSignatureStampsTheFingerprintOnTheRow(t *testing.T) {
	var ran []string
	repo := &driftRepo{countingRepo: countingRepo{rows: map[string]*model.Approval{}}}
	uc := NewUsecase(repo, nil).WithDualSignGate(countingGate{})
	uc.RegisterExecutor("restart_service", func(_ context.Context, p string) (string, error) {
		ran = append(ran, p)
		return `{"ok":true}`, nil
	})

	row, err := uc.Propose(context.Background(), ProposeInput{
		Kind: "restart_service", Title: "t", Payload: map[string]string{"target": "web-1"},
	})
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	if _, _, err := uc.Sign(context.Background(), Signer{UserID: 7, Role: "admin"}, row.ID); err != nil {
		t.Fatalf("Sign: %v", err)
	}
	stored := repo.rows[row.ID]
	if stored.ApprovedPayloadFingerprint == "" {
		t.Fatal("the approving signature left no fingerprint on the row")
	}
	if stored.ApprovedPayloadFingerprint != PayloadFingerprint(stored.PayloadJSON) {
		t.Fatalf("row fingerprint %q does not match its payload's %q",
			stored.ApprovedPayloadFingerprint, PayloadFingerprint(stored.PayloadJSON))
	}
}

// runExecutorForTest reaches the guarded executor path directly so the
// tests can stage rows in exactly the states the drift logic must judge —
// a real Sign always stamps a fresh fingerprint, which is precisely the
// state these tests have to simulate being broken.
func (u *Usecase) runExecutorForTest(ctx context.Context, a *model.Approval, id string) (*model.Approval, bool, error) {
	return u.runExecutor(ctx, a, id)
}

// silence the unused import when only some tests run
