// Package usagewriter is the async write port for the ai_usage_records
// ledger (ai-observability D1 "写入放大控制" / D2 / tasks 1.2).
//
// Every producer — the otelgenai dual-write decorator (path A), the
// Higress gateway feed (path B) — hands its row to Capture and gets
// control back immediately. The concurrency model is the one
// biz/aiops/dumpsink established for the ai-session-audit dump sink,
// copied deliberately rather than reinvented:
//
//   - Capture enqueues onto a buffered channel and returns; queue full →
//     drop with a counted warning, never block the LLM call path.
//   - one flusher goroutine drains the queue; it is the only writer, so
//     the repo needs no upsert / conflict handling.
//   - Close does NOT close the channel. It closes the stopped signal;
//     the flusher sees it, drains everything already accepted, exits.
//     Enqueues racing with shutdown therefore cannot panic on a closed
//     send, and nothing that was accepted is lost.
//   - every insert failure logs a warning and moves on.
//
// The one difference from dumpsink is batching: a ledger row is ~200
// bytes and arrives on every LLM call, so the flusher coalesces up to
// BatchSize rows (or FlushInterval, whichever first) into one
// BatchInsert. dumpsink writes one 1MB payload per INSERT and gains
// nothing from coalescing; the ledger's write amplification is row
// count, which is exactly what batching amortises. Drain-on-Close
// flushes the partial batch too.
package usagewriter

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// Tunables. Zero values in Config pick these defaults.
const (
	// DefaultQueueDepth is the buffered channel depth. A record is a few
	// hundred bytes, so 1024 costs ~a few hundred KB while riding out a
	// slow-DB stall of several seconds at hundreds of calls/s.
	DefaultQueueDepth = 1024

	// DefaultBatchSize is the max rows per INSERT. Larger batches cut
	// per-row overhead on MySQL; past a few hundred the packet size and
	// statement latency start to cost more than they save.
	DefaultBatchSize = 200

	// DefaultFlushInterval is how long a partial batch may wait before
	// it is written anyway. Bounds how stale the freshest ledger row can
	// be on a quiet system without spinning on empty flushes.
	DefaultFlushInterval = 2 * time.Second

	// flushTimeout bounds one BatchInsert. A wedged database must not pin
	// the single flusher forever — the queue then fills and drops, the
	// designed degradation (dumpsink: same rule, same number).
	flushTimeout = 30 * time.Second
)

// Repo is the persistence surface the writer writes through.
// Implemented by the store package on top of the shared *gorm.DB.
type Repo interface {
	// BatchInsert persists rows in order. On error the whole call is
	// treated as failed and the writer counts len(rows) dropped.
	BatchInsert(ctx context.Context, rows []*model.UsageRecord, batchSize int) error
}

// Config tunes the writer. Zero values pick the package defaults.
type Config struct {
	// QueueDepth is the buffered channel depth. Default 1024.
	QueueDepth int
	// BatchSize is the max rows per INSERT. Default 200.
	BatchSize int
	// FlushInterval is the max wait before a partial batch is written.
	// Default 2s.
	FlushInterval time.Duration
	// Enabled is the feature flag (design Migration Plan: default off).
	// When false, New returns a writer whose Capture drops every record
	// without touching the channel or the database, so the producer side
	// needs no flag check of its own.
	Enabled bool
}

// Writer is the async ledger port. Construct with New, hand it to the
// producers at the composition root, stop it with Close (drains).
type Writer struct {
	repo     Repo
	batch    int
	interval time.Duration
	enabled  bool
	log      *slog.Logger

	records  chan *model.UsageRecord
	wg       sync.WaitGroup
	// mu makes "is the writer closed" and "this record is queued" one
	// indivisible decision. Capture holds it across the stopped check and
	// the enqueue; Close holds it across the close. A WaitGroup cannot
	// express this: Add may run after Wait returned (a legal WaitGroup
	// order) and the record then counts accepted with no flusher left to
	// read it — the "accepted rows lost" the race test guards against.
	mu       sync.Mutex
	stopOnce sync.Once
	stopped  chan struct{}

	// dropped counts discards: queue-full enqueues and failed inserts
	// alike (by row). Exposed via Dropped for a metrics hookup so ledger
	// coverage is reported honestly.
	dropped atomic.Uint64
	// accepted counts rows that made it into the queue; written counts
	// rows the repo confirmed. Written+dropped == accepted+flushed-
	// failures bookkeeping is what the reconciliation job reads.
	accepted atomic.Uint64
	written  atomic.Uint64
}

// New constructs a Writer and starts its single flusher goroutine.
//
// Assembly (cmd/opskeeper, one line once the flag provider exists):
//
//	lw := usagewriter.New(store.NewUsageRepo(db), usagewriter.Config{Enabled: on}, log)
//	defer lw.Close()
//
// repo may be nil — every flush then drops silently, which lets main.go
// build the writer before storage is wired. Safe to Close a nil Writer.
func New(repo Repo, cfg Config, log *slog.Logger) *Writer {
	if cfg.QueueDepth <= 0 {
		cfg.QueueDepth = DefaultQueueDepth
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = DefaultFlushInterval
	}
	if log == nil {
		log = slog.Default()
	}
	w := &Writer{
		repo:     repo,
		batch:    cfg.BatchSize,
		interval: cfg.FlushInterval,
		enabled:  cfg.Enabled,
		log:      log.With(slog.String("comp", "ai-usagewriter")),
		records:  make(chan *model.UsageRecord, cfg.QueueDepth),
		stopped:  make(chan struct{}),
	}
	if w.enabled {
		w.wg.Add(1)
		go w.flushLoop()
	}
	return w
}

// Enabled reports whether the writer was constructed with the flag on.
func (w *Writer) Enabled() bool { return w != nil && w.enabled }

// Capture enqueues one record and returns; it never blocks. The caller
// must not mutate r after handing it over. Nil-safe on both receiver and
// record. Flag-off, post-Close, or queue-full records are dropped; only
// queue-full and insert failures count as dropped.
func (w *Writer) Capture(ctx context.Context, r *model.UsageRecord) {
	if w == nil || r == nil || !w.enabled {
		return
	}
	// The stopped check and the enqueue are one indivisible critical
	// section: a Capture holding mu sees the pre-close channel state, and
	// the record it queues is guaranteed a reader, because Close cannot
	// close(w.stopped) — and so cannot start the flusher's final drain —
	// until this Capture releases mu. An earlier attempt used a WaitGroup
	// for the same promise; it failed because Add-after-Wait is a legal
	// WaitGroup interleaving, leaving an accepted record with no reader.
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.stopped:
		return // closed; drop silently (never accepted, not counted)
	default:
	}
	select {
	case w.records <- r:
		w.accepted.Add(1)
	default:
		n := w.dropped.Add(1)
		w.log.Warn("ai usage ledger queue full; dropping record",
			slog.Uint64("dropped_total", n),
			slog.Int("queue_depth", cap(w.records)),
			slog.String("provider", r.ProviderID),
			slog.String("model", r.ModelServed),
		)
	}
}

// Dropped reports how many records were discarded (queue-full or failed
// insert) since construction.
func (w *Writer) Dropped() uint64 {
	if w == nil {
		return 0
	}
	return w.dropped.Load()
}

// Written reports how many rows the repo confirmed since construction.
func (w *Writer) Written() uint64 {
	if w == nil {
		return 0
	}
	return w.written.Load()
}

// Close stops the writer: the flusher drains whatever is already queued
// (including a partial batch) and exits; Capture calls after Close drop
// silently. Safe to call multiple times and on a nil receiver.
func (w *Writer) Close() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() {
		// Holding mu while closing means no Capture can be between the
		// stopped check and its enqueue: every record that checked open
		// also queued before we signal the flusher to drain. The mutex
		// pairs the check with the close the WaitGroup could not.
		w.mu.Lock()
		defer w.mu.Unlock()
		close(w.stopped)
	})
	w.wg.Wait()
}

func (w *Writer) flushLoop() {
	defer w.wg.Done()
	buf := make([]*model.UsageRecord, 0, w.batch)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	flush := func() {
		if len(buf) == 0 {
			return
		}
		w.flush(buf)
		buf = buf[:0]
	}

	for {
		select {
		case <-w.stopped:
			// Close() never closes the records channel, so enqueues
			// racing with shutdown cannot panic on a closed send. Stop
			// means "drain what made it into the queue, then exit".
			for {
				select {
				case r := <-w.records:
					buf = append(buf, r)
					if len(buf) >= w.batch {
						flush()
					}
				default:
					flush()
					return
				}
			}
		case r := <-w.records:
			buf = append(buf, r)
			if len(buf) >= w.batch {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

// flush writes one batch. Every failure logs a warning and counts the
// batch as dropped: the ledger is best-effort by design, and one bad
// batch must not stall the queue behind it.
func (w *Writer) flush(rows []*model.UsageRecord) {
	if w.repo == nil {
		return
	}
	// The write context is detached from any LLM call: flushes outlive
	// the turn that produced them.
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()
	if err := w.repo.BatchInsert(ctx, rows, w.batch); err != nil {
		n := w.dropped.Add(uint64(len(rows)))
		w.log.Warn("ai usage ledger batch insert failed; rows dropped",
			slog.Uint64("dropped_total", n),
			slog.Int("rows", len(rows)),
			slog.Any("err", err),
		)
		return
	}
	w.written.Add(uint64(len(rows)))
}
