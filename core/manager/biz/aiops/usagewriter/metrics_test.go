package usagewriter

import (
	"context"
	"sync"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// TestWriterMetricsObservesFlushedRows — the in-memory projection (D8 /
// task 8.1) is called once per row after the batch was persisted, so the
// metric series count what the ledger holds.
func TestWriterMetricsObservesFlushedRows(t *testing.T) {
	repo := &fakeRepo{}
	var mu sync.Mutex
	var observed []*model.UsageRecord
	cfg := on()
	cfg.Metrics = func(r *model.UsageRecord) {
		mu.Lock()
		observed = append(observed, r)
		mu.Unlock()
	}
	w := New(repo, cfg, nil)
	w.Capture(context.Background(), rec("s1", 10))
	w.Capture(context.Background(), rec("s2", 20))

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(observed)
		mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("metrics observed %d rows, want 2", n)
		}
		time.Sleep(time.Millisecond)
	}
	w.Close()
	mu.Lock()
	defer mu.Unlock()
	if observed[0].SessionID != "s1" || observed[1].SessionID != "s2" {
		t.Errorf("observed sessions = %q, %q; want s1, s2", observed[0].SessionID, observed[1].SessionID)
	}
	if observed[0].ProviderID != "openai" || observed[0].InputTokens != 10 {
		t.Errorf("observed row = %+v", observed[0])
	}
}

// TestWriterMetricsNotCalledOnFailedInsert — a batch the repo refused is
// dropped, not written; the projection must not count rows the ledger
// does not hold.
func TestWriterMetricsNotCalledOnFailedInsert(t *testing.T) {
	repo := &fakeRepo{}
	repo.failOn.Store(1)
	var mu sync.Mutex
	called := 0
	cfg := on()
	cfg.Metrics = func(*model.UsageRecord) {
		mu.Lock()
		called++
		mu.Unlock()
	}
	w := New(repo, cfg, nil)
	w.Capture(context.Background(), rec("s1", 10))

	deadline := time.Now().Add(2 * time.Second)
	for w.Dropped() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("dropped count never reached 1")
		}
		time.Sleep(time.Millisecond)
	}
	w.Close()
	mu.Lock()
	defer mu.Unlock()
	if called != 0 {
		t.Errorf("metrics called %d times for a failed insert, want 0", called)
	}
}
