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
//   - an optional Pricer fills cost_computed_usd on the flush goroutine
//     before the batch is written (ai-observability D4 / task 4.2). No
//     Pricer = the pre-pricing behaviour, exactly.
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

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagepricing"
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

// Pricer resolves the price in effect for (provider, model) at `at`;
// *usagepricing.CachedResolver satisfies it structurally. It is called
// on the flush goroutine only — never on the caller's, never under the
// writer's mutex — so an implementation must not do a per-call database
// round trip (see usagepricing.CachedResolver for the caching trade-off).
type Pricer interface {
	Resolve(providerID, model string, at time.Time) (*model.PriceTable, error)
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
	// Pricer computes cost_computed_usd per row at flush time. nil = not
	// computed; the column stays NULL exactly as before this field existed.
	Pricer Pricer
	// Metrics, when non-nil, is called once per row after its batch was
	// persisted — the in-memory projection of the ledger (ai-observability
	// D8 / task 8.1). It runs on the flush goroutine, so an implementation
	// must be cheap and must not block. nil = no metrics, the pre-8.1
	// behaviour exactly.
	Metrics func(r *model.UsageRecord)
}

// Writer is the async ledger port. Construct with New, hand it to the
// producers at the composition root, stop it with Close (drains).
type Writer struct {
	repo     Repo
	batch    int
	interval time.Duration
	enabled  bool
	log      *slog.Logger

	// pricer is read-only after New: set once, then only the flush
	// goroutine calls it, so it needs no lock. Nil = pricing off.
	pricer Pricer
	// metrics is read-only after New, same rule as pricer; nil = off.
	metrics func(r *model.UsageRecord)

	records chan *model.UsageRecord
	wg      sync.WaitGroup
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
		pricer:   cfg.Pricer,
		metrics:  cfg.Metrics,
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
	// Price before the write, never inside it: cost_computed_usd is a
	// column of the row being inserted, and "which price was in effect"
	// is answered by the row's own TS (D4: 按当时价目快照算定), not by
	// wall-clock now — a batch flushed late still prices its rows by the
	// table that was live when the attempt happened.
	w.price(rows)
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
	// Metrics is the ledger's in-memory projection (D8): observed after the
	// batch was persisted, so the series count what the ledger holds.
	if w.metrics != nil {
		for _, r := range rows {
			if r != nil {
				w.metrics(r)
			}
		}
	}
}

// price fills CostComputedUSD on every row of a batch. It runs on the
// flush goroutine, before BatchInsert, and is the only place the Pricer
// is called — so it never races Capture and never holds the writer's
// mutex.
//
// "Pricing failure must not lose the ledger row." Every failure mode —
// no pricer, no price, resolver error, a price the ledger column cannot
// express — leaves CostComputedUSD NULL and the row is still inserted.
// Only a resolver error is worth a log line: "no price" is the normal
// state of an unpriced model and would be noise on every row.
//
// The model is matched on ModelServed (what the provider billed), with
// ModelRequested as the fallback when the provider reported none.
func (w *Writer) price(rows []*model.UsageRecord) {
	if w.pricer == nil {
		return
	}
	for _, r := range rows {
		if r == nil || r.ProviderID == "" {
			continue
		}
		m := r.ModelServed
		if m == "" {
			m = r.ModelRequested
		}
		if m == "" {
			continue
		}
		p, err := w.pricer.Resolve(r.ProviderID, m, r.TS)
		if err != nil {
			w.log.Warn("ai usage ledger pricing failed; row written with cost_computed_usd NULL",
				slog.String("provider", r.ProviderID),
				slog.String("model", m),
				slog.Any("err", err),
			)
			continue
		}
		if p == nil {
			continue // no price for this provider/model: NULL, not 0
		}
		// The ledger column is cost_computed_USD. A price row in another
		// currency is valid data but not convertible here (no FX rate in
		// phase 1); writing its number would be a silent unit error.
		if p.Currency != "" && p.Currency != model.UsageCurrencyDefault {
			continue
		}
		if c := usagepricing.ComputeCost(p, usagepricing.TokenCountsOf(r), r.TS); c != nil {
			r.CostComputedUSD = c
		}
	}
}
