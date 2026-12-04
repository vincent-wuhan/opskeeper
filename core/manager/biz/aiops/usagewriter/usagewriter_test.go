package usagewriter

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// fakeRepo records batches and can be made slow or failing. Safe for the
// single flusher goroutine plus test-thread reads after Close.
type fakeRepo struct {
	mu      sync.Mutex
	batches [][]*model.UsageRecord
	failOn  atomic.Int64 // >0: next N batches fail
	delay   atomic.Int64 // per-batch sleep, ms
}

func (f *fakeRepo) BatchInsert(_ context.Context, rows []*model.UsageRecord, _ int) error {
	if ms := f.delay.Load(); ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	if n := f.failOn.Load(); n > 0 {
		f.failOn.Add(-1)
		return errors.New("boom")
	}
	cp := make([]*model.UsageRecord, len(rows))
	copy(cp, rows)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batches = append(f.batches, cp)
	return nil
}

func (f *fakeRepo) rows() []*model.UsageRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*model.UsageRecord
	for _, b := range f.batches {
		out = append(out, b...)
	}
	return out
}

func (f *fakeRepo) batchSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int, len(f.batches))
	for i, b := range f.batches {
		out[i] = len(b)
	}
	return out
}

func rec(session string, tokens int64) *model.UsageRecord {
	total := int64(1234)
	return &model.UsageRecord{
		Source:       model.UsageSourceChat,
		SessionID:    session,
		ProviderID:   "openai",
		ModelServed:  "gpt-test",
		InputTokens:  tokens,
		OutputTokens: 10,
		TotalMs:      &total,
		Status:       model.UsageStatusOK,
	}
}

func on() Config {
	return Config{Enabled: true, QueueDepth: 8, BatchSize: 4, FlushInterval: 10 * time.Millisecond}
}

// waitWritten polls until the writer has confirmed n rows.
func waitWritten(t *testing.T, w *Writer, n uint64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for w.Written() < n {
		if time.Now().After(deadline) {
			t.Fatalf("Written() = %d, want >= %d", w.Written(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestWriterFlagOffDropsSilently pins the default-off contract: no
// flusher, no repo call, no drop count.
func TestWriterFlagOffDropsSilently(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{}, nil)
	defer w.Close()
	w.Capture(context.Background(), rec("s", 1))
	time.Sleep(20 * time.Millisecond)
	if got := len(repo.rows()); got != 0 {
		t.Fatalf("flag-off wrote %d rows, want 0", got)
	}
	if w.Dropped() != 0 || w.Written() != 0 || w.Enabled() {
		t.Fatalf("flag-off: dropped=%d written=%d enabled=%v", w.Dropped(), w.Written(), w.Enabled())
	}
}

// TestWriterNilSafe covers nil receiver, nil record, nil repo.
func TestWriterNilSafe(t *testing.T) {
	var w *Writer
	w.Capture(context.Background(), rec("s", 1))
	w.Close()
	if w.Dropped() != 0 || w.Written() != 0 || w.Enabled() {
		t.Fatal("nil writer must be inert")
	}

	nr := New(nil, on(), nil)
	defer nr.Close()
	nr.Capture(context.Background(), rec("s", 1))
	nr.Capture(context.Background(), nil)
	if nr.Dropped() != 0 {
		t.Fatalf("nil repo must drop silently, got dropped=%d", nr.Dropped())
	}
}

// TestWriterNormalFlushByBatchAndInterval: records land via both the
// size trigger and the interval trigger, content preserved.
func TestWriterNormalFlushByBatchAndInterval(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, on(), nil)
	defer w.Close()

	for i := 0; i < 4; i++ {
		w.Capture(context.Background(), rec("batch", int64(i)))
	}
	waitWritten(t, w, 4)
	// One straggler: only the interval trigger can land it.
	w.Capture(context.Background(), rec("interval", 9))
	waitWritten(t, w, 5)
	w.Close()

	rows := repo.rows()
	if len(rows) != 5 {
		t.Fatalf("rows = %d, want 5", len(rows))
	}
	sizes := repo.batchSizes()
	if len(sizes) != 2 || sizes[0] != 4 || sizes[1] != 1 {
		t.Fatalf("batch sizes = %v, want [4 1]", sizes)
	}
	if rows[4].SessionID != "interval" || rows[4].InputTokens != 9 || *rows[4].TotalMs != 1234 {
		t.Fatalf("straggler row not preserved: %+v", rows[4])
	}
	if w.Dropped() != 0 {
		t.Fatalf("Dropped = %d, want 0", w.Dropped())
	}
}

// TestWriterQueueFullCountsDrop: slow repo, tiny queue → overflow is
// counted, not blocked on, and accepted rows all land.
func TestWriterQueueFullCountsDrop(t *testing.T) {
	repo := &fakeRepo{}
	repo.delay.Store(50)
	w := New(repo, Config{Enabled: true, QueueDepth: 1, BatchSize: 1, FlushInterval: time.Hour}, nil)
	defer w.Close()

	// Let the flusher pick up the first row and go to sleep on it.
	w.Capture(context.Background(), rec("s", 0))
	time.Sleep(10 * time.Millisecond)
	for i := 0; i < 50; i++ {
		start := time.Now()
		w.Capture(context.Background(), rec("s", int64(i)))
		if time.Since(start) > 20*time.Millisecond {
			t.Fatal("Capture blocked on a full queue")
		}
	}
	if d := w.Dropped(); d == 0 {
		t.Fatal("expected queue-full drops, got 0")
	}
	repo.delay.Store(0)
	w.Close() // must drain everything that was accepted
	if a := w.accepted.Load(); a != w.Written() {
		t.Fatalf("accepted=%d written=%d after Close; drain lost rows", a, w.Written())
	}
}

// TestWriterInsertFailureCountsRowsDropped: a failing batch counts by
// row and does not stall later batches.
func TestWriterInsertFailureCountsRowsDropped(t *testing.T) {
	repo := &fakeRepo{}
	repo.failOn.Store(1)
	w := New(repo, on(), nil)
	defer w.Close()
	for i := 0; i < 4; i++ {
		w.Capture(context.Background(), rec("s", int64(i)))
	}
	for i := 0; i < 4; i++ {
		w.Capture(context.Background(), rec("s", int64(i)))
	}
	waitWritten(t, w, 4)
	w.Close()
	if d := w.Dropped(); d != 4 {
		t.Fatalf("Dropped = %d, want 4 (one failed batch)", d)
	}
	if n := len(repo.rows()); n != 4 {
		t.Fatalf("rows landed = %d, want 4", n)
	}
}

// TestWriterCloseDrainsPartialBatch: a sub-batch sitting in the buffer
// is written by Close, and post-Close captures are silent no-ops.
func TestWriterCloseDrainsPartialBatch(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{Enabled: true, QueueDepth: 8, BatchSize: 100, FlushInterval: time.Hour}, nil)
	w.Capture(context.Background(), rec("s", 1))
	w.Capture(context.Background(), rec("s", 2))
	w.Close()
	w.Close() // idempotent
	if got := len(repo.rows()); got != 2 {
		t.Fatalf("rows after Close = %d, want 2", got)
	}
	w.Capture(context.Background(), rec("s", 3))
	if w.Dropped() != 0 || len(repo.rows()) != 2 {
		t.Fatal("post-Close capture must be a silent drop")
	}
}

// TestWriterCaptureRacesClose: many goroutines capturing while Close
// runs must not panic (the channel is never closed) and must not lose
// accepted rows. Run with -race.
func TestWriterCaptureRacesClose(t *testing.T) {
	repo := &fakeRepo{}
	w := New(repo, Config{Enabled: true, QueueDepth: 256, BatchSize: 16, FlushInterval: time.Millisecond}, nil)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				w.Capture(context.Background(), rec("s", int64(i)))
			}
		}()
	}
	time.Sleep(2 * time.Millisecond)
	w.Close()
	wg.Wait()
	if a := w.accepted.Load(); a != w.Written() {
		t.Fatalf("accepted=%d written=%d; accepted rows lost", a, w.Written())
	}
	if w.Dropped() == 0 {
		t.Logf("no overflow this run (accepted=%d)", w.accepted.Load())
	}
}
