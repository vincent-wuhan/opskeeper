// Package dumpsink persists captured LLM wire payloads into the
// ai_call_dumps table (ai-session-audit D3, tasks 2.3).
//
// The sink sits between pigmodel's DumpHook — which fires on the
// provider request's goroutine while the LLM call is in flight — and the
// database. Its one hard constraint is latency: the hook contract says a
// slow hook delays the provider request by exactly the hook's own
// duration, and this sink must contribute ~zero. A synchronous INSERT
// (of up to 1MB, onto SQLite or a remote MySQL) inside RoundTrip would
// put write latency on every LLM call; a queue-full drop instead costs a
// gap in the audit log, which the same design already accepts for the
// off case ("默认不捕获" drops everything).
//
// So: Capture enqueues a copy of the payload onto a buffered channel and
// returns; one flusher goroutine drains it and writes rows at its own
// pace. Queue full → the dump is dropped with a counted warning, never
// blocking the call path. This mirrors the investigator's shape
// (biz/aiops/investigator: buffered jobs channel + pool, drop with warn
// when saturated) — the one async-write precedent in this tree whose
// producer also sits on a latency-critical path (alert firing).
package dumpsink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// Tunables. Zero values in Config pick these defaults.
const (
	// DefaultQueueDepth is the buffered channel depth. Sized for a burst
	// of concurrent LLM calls (every in-flight call can enqueue one dump
	// per attempt) times headroom for the flusher falling behind on a
	// slow database. Real captures are a few KB of prompt JSON — the
	// 1MB entries only materialize on oversized sends, which are the
	// rare case the truncation policy exists for. 512 keeps a capture
	// storm from dropping dumps while staying far under memory concern.
	DefaultQueueDepth = 512

	// DefaultTTL is how long a dump row survives. Spec: 7 days.
	DefaultTTL = 7 * 24 * time.Hour

	// MaxInlineBytes is the largest payload stored whole. Spec D3
	// (2026-12-02 correction): 1 MiB inline cap, no object-storage
	// offload in phase 1. Over-limit calls leave metadata + sha256 +
	// truncated=true only.
	MaxInlineBytes = 1 << 20

	// flushTimeout bounds one INSERT. A wedged database must not pin the
	// (single) flusher forever — the queue then fills and drops, which
	// is the designed degradation, rather than the process accumulating
	// blocked goroutines.
	flushTimeout = 30 * time.Second
)

// Repo is the persistence surface the sink writes through. Implemented
// by the store package on top of the same *gorm.DB the aiops session
// repo uses.
type Repo interface {
	// Insert persists one dump row.
	Insert(ctx context.Context, d *model.CallDump) error
	// DeleteExpired removes rows whose ExpiresAt is before cutoff and
	// returns how many were removed. Driven by the hourly sweeper.
	DeleteExpired(ctx context.Context, cutoff time.Time) (int64, error)
}

// Writer is the async dump sink. Construct with New, wire its Capture
// into the pigmodel DumpHook at the composition root, stop it with
// Close (drains the queue).
type Writer struct {
	repo Repo
	ttl  time.Duration
	log  *slog.Logger

	captures chan capture
	wg       sync.WaitGroup
	stopOnce sync.Once
	stopped  chan struct{}

	// dropped counts discards: queue-full enqueues and failed inserts
	// alike. Exposed via Dropped so a metrics hookup can report audit
	// coverage honestly; each warn log carries the running total too.
	dropped atomic.Uint64
}

// capture is one enqueued dump. payload is an owned copy — the hook
// contract is "read it now", so Capture copies before enqueueing and
// the flusher is free to hold it as long as the queue backs up.
type capture struct {
	meta     pigmodel.DumpMeta
	payload  []byte
	status   string
	duration int64
	measured bool
}

// Config tunes the sink. Zero values pick the package defaults.
type Config struct {
	// QueueDepth is the buffered channel depth. Default 512.
	QueueDepth int
	// TTL is how long a dump row lives. Default 7 days.
	TTL time.Duration
}

// New constructs a Writer and starts its single flusher goroutine.
// repo may be nil — every flush then drops silently, which lets main.go
// arm the hook before storage is wired without a nil-check at the call
// site. Stop the writer via Close (safe on nil).
func New(repo Repo, cfg Config, log *slog.Logger) *Writer {
	if cfg.QueueDepth <= 0 {
		cfg.QueueDepth = DefaultQueueDepth
	}
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultTTL
	}
	if log == nil {
		log = slog.Default()
	}
	w := &Writer{
		repo:     repo,
		ttl:      cfg.TTL,
		log:      log.With(slog.String("comp", "ai-dumpsink")),
		captures: make(chan capture, cfg.QueueDepth),
		stopped:  make(chan struct{}),
	}
	w.wg.Add(1)
	go w.flushLoop()
	return w
}

// Capture implements the hook-side seam: one captured payload in,
// nothing out, never blocks. The payload is copied here, on the hook's
// goroutine, because pigmodel's hook contract is "the slice is fresh
// per call but read it now" — the transport hands out its buffer and
// moves on. The copy costs one allocation per captured call; oversized
// payloads pay it too and are released after hashing, in the flusher.
func (w *Writer) Capture(ctx context.Context, meta pigmodel.DumpMeta, payload []byte, status string, durationMs int64, measured bool) {
	if w == nil {
		return
	}
	select {
	case <-w.stopped:
		return // closed; drop silently
	default:
	}
	// Own the bytes before leaving the caller's stack.
	buf := make([]byte, len(payload))
	copy(buf, payload)
	c := capture{
		meta:     meta,
		payload:  buf,
		status:   status,
		duration: durationMs,
		measured: measured,
	}
	select {
	case w.captures <- c:
	default:
		// Queue full: the flusher cannot keep up (slow DB, capture
		// storm). Drop and count — the audit log gets a gap, the LLM
		// call path gets nothing. The warn carries the running total so
		// an operator can size the queue against the drop rate.
		n := w.dropped.Add(1)
		w.log.Warn("ai dump sink queue full; dropping capture",
			slog.Uint64("dropped_total", n),
			slog.Int("queue_depth", cap(w.captures)),
			slog.String("provider", meta.Provider),
			slog.String("model", meta.Model),
		)
	}
}

// Dropped reports how many captures have been discarded (queue-full or
// failed insert) since construction. The honest denominator for audit
// coverage alongside the row count.
func (w *Writer) Dropped() uint64 {
	if w == nil {
		return 0
	}
	return w.dropped.Load()
}

// Sweeper is the TTL cleanup job for expired dump rows (task 2.5). It is
// stateless — a plain repo wrapper main.go drives from its errgroup
// ticker, the same shape as the device presence reconciler. It runs
// whether or not the capture flag is currently on: rows written before a
// flip to off must still age out, and the sweep on an empty table is a
// no-op.
type Sweeper struct {
	repo Repo
	log  *slog.Logger
}

// NewSweeper constructs the TTL cleanup job. repo nil makes Sweep a
// no-op so wiring order never turns the sweeper into a nil deref.
func NewSweeper(repo Repo, log *slog.Logger) *Sweeper {
	if log == nil {
		log = slog.Default()
	}
	return &Sweeper{repo: repo, log: log.With(slog.String("comp", "ai-dumpsink"))}
}

// Sweep deletes rows whose ExpiresAt is before now. Failures log a
// warning and return — a missed sweep costs one more hour of retention,
// never call-path health.
func (s *Sweeper) Sweep(ctx context.Context) {
	if s == nil || s.repo == nil || ctx == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, flushTimeout)
	defer cancel()
	n, err := s.repo.DeleteExpired(ctx, time.Now().UTC())
	if err != nil {
		s.log.Warn("ai dump TTL sweep failed", slog.Any("err", err))
		return
	}
	if n > 0 {
		s.log.Info("ai dump TTL sweep removed expired rows", slog.Int64("rows", n))
	}
}

// Close stops the writer: the flusher drains whatever is already in the
// queue and exits; Capture calls after Close drop silently. Safe to
// call multiple times and on a nil receiver.
func (w *Writer) Close() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() {
		close(w.stopped)
	})
	w.wg.Wait()
}

func (w *Writer) flushLoop() {
	defer w.wg.Done()
	for {
		select {
		case <-w.stopped:
			// Close() never closes the captures channel, so enqueues
			// racing with shutdown cannot panic on a closed send. What
			// stop means here is "drain what made it into the queue,
			// then exit": a bounded sweep that flushes stragglers and
			// drops nothing that was accepted.
			for {
				select {
				case c := <-w.captures:
					w.flush(c)
				default:
					return
				}
			}
		case c := <-w.captures:
			w.flush(c)
		}
	}
}

// flush writes one row. Every failure logs a warning and moves on:
// capture is best-effort by design, and one bad row must not stall the
// queue behind it.
func (w *Writer) flush(c capture) {
	if w.repo == nil {
		return
	}
	sum := sha256.Sum256(c.payload)
	sha := hex.EncodeToString(sum[:])

	d := &model.CallDump{
		Source:         model.DumpSourceChat,
		TS:             time.Now().UTC(),
		Provider:       c.meta.Provider,
		Model:          c.meta.Model,
		URL:            c.meta.URL,
		Status:         c.status,
		Attempt:        c.meta.Attempt,
		PayloadBytes:   int64(len(c.payload)),
		PayloadSha256:  sha,
		StorageBackend: model.DumpStorageBackendDB,
		ExpiresAt:      time.Now().UTC().Add(w.ttl),
	}
	// SessionID / MessageID are deliberately left empty/NULL (task 2.3):
	// pigmodel.DumpMeta carries no session identity, and the capture seam
	// — a transport wrapper on the provider request's goroutine — cannot
	// recover it. The ctx the hook receives originates at the registry's
	// Complete call, but threading the chat session through it would mean
	// a context key owned by chatruntime read from inside pigmodel's
	// call stack, or widening the DumpHook signature — the second breaks
	// wave-1's lock tests that pin the hook contract, the first couples
	// the transport to a caller detail it must not know (the same hook
	// serves investigator and loop paths in phase 2). So phase-1 rows
	// correlate to a turn by session listing + TS proximity; producers
	// that own both ids (a caller-side dump sink) can fill the columns,
	// which is why they exist at all.
	if c.measured {
		d.DurationMs = &c.duration
	}
	if len(c.payload) <= MaxInlineBytes {
		p := string(c.payload)
		d.Payload = &p
	} else {
		// Over the inline cap: metadata + sha256 only, Truncated=true.
		// PayloadBytes already records the true size, so the row says
		// "a payload of this size existed, here is its digest" without
		// carrying the bytes (spec: 超限标记不落全文).
		d.Truncated = true
	}
	// The write context is detached from any LLM call: flushes outlive
	// the turn that produced them, and cancelling the turn must not
	// half-write its audit row.
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()
	if err := w.repo.Insert(ctx, d); err != nil {
		n := w.dropped.Add(1)
		w.log.Warn("ai dump insert failed; capture dropped",
			slog.Uint64("dropped_total", n),
			slog.Any("err", err),
			slog.String("provider", c.meta.Provider),
			slog.String("model", c.meta.Model),
		)
	}
}
