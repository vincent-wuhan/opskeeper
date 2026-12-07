// Package usagerecon is the usage ledger's reconciliation
// (ai-observability task 1.6).
//
// # SCOPE RULING — what "对账" means in wave 1
//
// The task and design D1 describe reconciliation as bidirectional span
// detection: "span 有账无 / 账有 span 无". Both directions need the span
// side's manifest, and in wave 1 the only span store is Tempo: otelgenai
// exports `gen_ai.chat` spans to the collector with sampling and retention
// we do not control, and there is no local span table to diff against.
//
// The ruling: wave-1 reconciliation is LEDGER SELF-CHECK. It verifies the
// invariants the ledger can assert alone, which are exactly the properties
// the span diff would have caught on the ledger side of the pair:
//
//  1. attempt-chain continuity per route_id — every route's attempts are
//     1..n with no gap and no duplicate (a missing attempt = a write the
//     ledger dropped; this is the "span 有账无" direction as far as the
//     ledger can see it, since each attempt produced a span);
//  2. token split vs reported_total coherence — the five-way split and the
//     provider's own total cannot contradict each other by more than the
//     tolerance a reasoning-token fold explains (a corrupted row);
//  3. identity-coverage drift — the unattributed share must not jump
//     between consecutive windows (D3's measure; a sudden rise means a
//     caller stopped propagating identity, or a new unlabelled source
//     appeared).
//
// True span-vs-ledger reconciliation (both directions against Tempo) is
// deferred to wave 2, when a Tempo query lands. The ledger already carries
// span_id (D1) so that diff is a join, not a migration. Nothing here
// prevents or pre-shapes it: a wave-2 SpanLister can be added beside
// RecordLister without touching these checks.
//
// # Shape
//
// Pure functions over a slice, no I/O: the caller (a cron-side job, a
// scripts/ gate, or a test) supplies rows and decides what to do with the
// findings. Tests assert INVARIANTS (every constructed break is found, a
// clean ledger yields none), never specific production numbers.
package usagerecon
