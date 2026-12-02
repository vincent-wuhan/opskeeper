package dumpsink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// fakeRepo records inserts and can be made slow or failing. Safe for the
// single flusher goroutine plus test-thread reads after Close.
type fakeRepo struct {
	mu       sync.Mutex
	inserted []*model.CallDump
	failOn   atomic.Int64 // >0: next N inserts fail
	delay    atomic.Int64 // per-insert sleep, ms
}

func (f *fakeRepo) Insert(ctx context.Context, d *model.CallDump) error {
	if ms := f.delay.Load(); ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	if n := f.failOn.Load(); n > 0 {
		f.failOn.Add(-1)
		return errors.New("boom")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inserted = append(f.inserted, d)
	return nil
}

func (f *fakeRepo) DeleteExpired(ctx context.Context, cutoff time.Time) (int64, error) {
	return 0, errors.New("not implemented")
}

func (f *fakeRepo) rows() []*model.CallDump {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*model.CallDump, len(f.inserted))
	copy(out, f.inserted)
	return out
}

func testMeta() pigmodel.DumpMeta {
	return pigmodel.DumpMeta{Provider: "openai", Model: "gpt-test", URL: "https://api.test/v1/chat", Attempt: 0}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}

// TestCapturePersistsRow covers the happy path: a normal payload lands as
// one inline row with sha256, TTL horizon and reserved storage backend.
func TestCapturePersistsRow(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{QueueDepth: 8}, nil)
	defer w.Close()

	payload := []byte(`{"model":"gpt-test","messages":[],"stream":true}`)
	meta := testMeta()
	w.Capture(context.Background(), meta, payload, model.DumpStatusOK, 0, false)

	waitFor(t, 2*time.Second, func() bool { return len(repo.rows()) == 1 })
	rows := repo.rows()
	d := rows[0]
	if d.Source != model.DumpSourceChat {
		t.Errorf("source = %q, want %q", d.Source, model.DumpSourceChat)
	}
	if d.Provider != meta.Provider || d.Model != meta.Model || d.URL != meta.URL {
		t.Errorf("meta mismatch: provider=%q model=%q url=%q", d.Provider, d.Model, d.URL)
	}
	if d.Attempt != 0 {
		t.Errorf("attempt = %d, want 0", d.Attempt)
	}
	if d.Truncated {
		t.Errorf("normal payload marked truncated")
	}
	if d.Payload == nil || *d.Payload != string(payload) {
		t.Errorf("payload not stored verbatim: got %v", d.Payload)
	}
	if d.PayloadBytes != int64(len(payload)) {
		t.Errorf("payload_bytes = %d, want %d", d.PayloadBytes, len(payload))
	}
	// sha256 of the exact bytes — the verbatim-capture contract.
	want := sha256Hex(payload)
	if d.PayloadSha256 != want {
		t.Errorf("sha = %q, want %q", d.PayloadSha256, want)
	}
	if d.StorageBackend != model.DumpStorageBackendDB {
		t.Errorf("storage_backend = %q, want %q", d.StorageBackend, model.DumpStorageBackendDB)
	}
	// Status ok, duration NULL (measured=false — 0ms would be a lie).
	if d.Status != model.DumpStatusOK {
		t.Errorf("status = %q, want %q", d.Status, model.DumpStatusOK)
	}
	if d.DurationMs != nil {
		t.Errorf("duration_ms = %v, want NULL (unmeasured)", *d.DurationMs)
	}
	// TTL horizon: ~7 days out, not before now.
	horizon := time.Until(d.ExpiresAt)
	if horizon <= 0 || horizon > 8*24*time.Hour {
		t.Errorf("expires_at horizon = %v, want ~7 days", horizon)
	}
	if w.Dropped() != 0 {
		t.Errorf("dropped = %d, want 0", w.Dropped())
	}
}

// TestCaptureMeasuredDuration pins the measured=true path: a producer that
// knows the duration stores it rather than NULL.
func TestCaptureMeasuredDuration(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{}, nil)
	defer w.Close()

	w.Capture(context.Background(), testMeta(), []byte("x"), model.DumpStatusOK, 812, true)
	waitFor(t, 2*time.Second, func() bool { return len(repo.rows()) == 1 })
	d := repo.rows()[0]
	if d.DurationMs == nil || *d.DurationMs != 812 {
		t.Errorf("duration_ms = %v, want 812", d.DurationMs)
	}
}

// TestCaptureOversizedTruncatesMetadataOnly is the spec scenario
// 超限标记不落全文: a payload past MaxInlineBytes leaves metadata, sha256
// and truncated=true — and no payload text, not even a partial one.
func TestCaptureOversizedTruncatesMetadataOnly(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{}, nil)
	defer w.Close()

	payload := make([]byte, MaxInlineBytes+1024)
	for i := range payload {
		payload[i] = byte('a' + i%26)
	}
	w.Capture(context.Background(), testMeta(), payload, model.DumpStatusOK, 0, false)

	waitFor(t, 2*time.Second, func() bool { return len(repo.rows()) == 1 })
	d := repo.rows()[0]
	if !d.Truncated {
		t.Errorf("oversized payload not marked truncated")
	}
	if d.Payload != nil {
		t.Errorf("oversized payload stored %d bytes of text, want NULL", len(*d.Payload))
	}
	if d.PayloadBytes != int64(len(payload)) {
		t.Errorf("payload_bytes = %d, want %d (true size, auditable)", d.PayloadBytes, len(payload))
	}
	if d.PayloadSha256 != sha256Hex(payload) {
		t.Errorf("sha mismatch for truncated row")
	}
}

// TestCaptureBoundaryExactlyOneMB: the cap is inclusive — exactly 1MB is
// stored whole.
func TestCaptureBoundaryExactlyOneMB(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{}, nil)
	defer w.Close()

	payload := make([]byte, MaxInlineBytes)
	w.Capture(context.Background(), testMeta(), payload, model.DumpStatusOK, 0, false)
	waitFor(t, 2*time.Second, func() bool { return len(repo.rows()) == 1 })
	d := repo.rows()[0]
	if d.Truncated || d.Payload == nil {
		t.Errorf("exactly-1MB payload truncated=%v payload_nil=%v, want stored whole", d.Truncated, d.Payload == nil)
	}
}

// TestPayloadCopiedNotRetained pins the ownership contract: Capture must
// copy, because the hook's slice is transient.
func TestPayloadCopiedNotRetained(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{QueueDepth: 8}, nil)
	defer w.Close()

	payload := []byte("transient bytes")
	w.Capture(context.Background(), testMeta(), payload, model.DumpStatusOK, 0, false)
	// Mutate immediately — the flusher may or may not have run, but
	// either way the stored row must show the original bytes.
	for i := range payload {
		payload[i] = 'X'
	}
	waitFor(t, 2*time.Second, func() bool { return len(repo.rows()) == 1 })
	if got := repo.rows()[0].Payload; got == nil || *got != "transient bytes" {
		t.Errorf("stored payload = %v, want original bytes (capture must copy)", got)
	}
}

// TestQueueFullDropsWithoutBlocking: a slow repo must never stall the
// caller — extra captures are dropped and counted.
func TestQueueFullDropsWithoutBlocking(t *testing.T) {
	repo := &fakeRepo{}
	repo.delay.Store(50) // every insert takes 50ms; flusher falls behind
	w := New(repo, Config{QueueDepth: 2}, nil)
	defer w.Close()

	start := time.Now()
	const calls = 12
	for i := 0; i < calls; i++ {
		w.Capture(context.Background(), testMeta(), []byte("p"), model.DumpStatusOK, 0, false)
	}
	elapsed := time.Since(start)
	// 12 non-blocking enqueues: even one blocking send would wait 50ms.
	// The whole loop must return in a fraction of that.
	if elapsed > 10*time.Millisecond {
		t.Errorf("capture blocked %v on a full queue; drops must not block the call path", elapsed)
	}
	if w.Dropped() == 0 {
		t.Errorf("dropped = 0, want >0 (slow repo must overflow a depth-2 queue)")
	}
	if w.Dropped() != uint64(calls)-uint64(cap(w.captures))-1 {
		// Flusher may have consumed some during the loop, so exact
		// counts vary; the invariant is dropped ≤ calls - accepted and
		// dropped ≥ calls - (depth+1 in-flight).
		t.Logf("dropped=%d (informational, race-dependent)", w.Dropped())
	}
}

// TestCloseDrainsQueue: captures accepted before Close must land even if
// the flusher hadn't reached them yet.
func TestCloseDrainsQueue(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{QueueDepth: 16}, nil)

	for i := 0; i < 5; i++ {
		w.Capture(context.Background(), testMeta(), []byte{byte(i)}, model.DumpStatusOK, 0, false)
	}
	w.Close()
	if got := len(repo.rows()); got != 5 {
		t.Errorf("after Close %d rows flushed, want 5 (queue must drain)", got)
	}
	if w.Dropped() != 0 {
		t.Errorf("dropped = %d, want 0", w.Dropped())
	}
	// Capture after Close drops silently, never panics.
	w.Capture(context.Background(), testMeta(), []byte("late"), model.DumpStatusOK, 0, false)
}

// TestInsertFailureDegrades: a repo error is a warn-and-drop, not a
// panic or a stalled flusher — subsequent captures still flush.
func TestInsertFailureDegrades(t *testing.T) {
	repo := &fakeRepo{}
	repo.failOn.Store(1)
	w := New(repo, Config{}, nil)
	defer w.Close()

	w.Capture(context.Background(), testMeta(), []byte("fails"), model.DumpStatusOK, 0, false)
	w.Capture(context.Background(), testMeta(), []byte("succeeds"), model.DumpStatusOK, 0, false)
	waitFor(t, 2*time.Second, func() bool { return w.Dropped() >= 1 && len(repo.rows()) == 1 })
	if got := repo.rows()[0].Payload; got == nil || *got != "succeeds" {
		t.Errorf("post-failure capture lost: %v", got)
	}
}

// TestNilWriterAndNilRepoAreSafe: construction with a nil repo (and the
// nil-receiver paths) must be no-ops, per the main.go wiring contract.
func TestNilWriterAndNilRepoAreSafe(t *testing.T) {
	var w *Writer
	w.Capture(context.Background(), pigmodel.DumpMeta{}, []byte("x"), model.DumpStatusOK, 0, false) // nil receiver
	w.Close()                                                                                       // nil receiver
	if w.Dropped() != 0 {
		t.Errorf("nil writer dropped = %d, want 0", w.Dropped())
	}

	nilRepo := New(nil, Config{}, nil)
	defer nilRepo.Close()
	nilRepo.Capture(context.Background(), testMeta(), []byte("x"), model.DumpStatusOK, 0, false)
	// Nothing to assert beyond "did not panic"; the flusher discards.
}

// TestNilRepoDropsSilently pins that a nil-repo writer never calls into
// storage and never counts the discard as a queue drop.
func TestNilRepoDropsSilently(t *testing.T) {
	w := New(nil, Config{}, nil)
	defer w.Close()
	w.Capture(context.Background(), testMeta(), []byte("x"), model.DumpStatusOK, 0, false)
	waitFor(t, 1*time.Second, func() bool { return len(w.captures) == 0 })
	if w.Dropped() != 0 {
		t.Errorf("nil-repo drop counted as dropped=%d, want silent", w.Dropped())
	}
}
