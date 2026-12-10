package usagepricingadmin

// rationale.go — why the "no overlapping effective intervals per
// (provider_id, model, window_key)" invariant is enforced here and not by
// a database constraint.
//
// The rule is "for any instant T, at most one row per key is in effect",
// i.e. a predicate over PAIRS of rows. SQL exclusion constraints can
// express that — PostgreSQL's EXCLUDE with a range type — but MySQL has
// none. This repository runs on SQLite in development/tests and MySQL or
// PostgreSQL in production (cmd/opskeeper branches on db.Dialector), so a
// DB-only rule would either be absent on MySQL or diverge per dialect.
//
// It is therefore an application-layer check: list the key's siblings,
// test each pair with intervalsOverlap, refuse with ErrConflict (409).
//
// What the DB DOES carry is the cheaper half. The unique index
// idx_ai_price_key (provider_id, model, window_key, effective_from) makes
// an exact duplicate start a hard error on every dialect. It cannot see
// [Jan, Mar) vs [Feb, May), which is what the check here catches. So the
// answer is "both", split by what each layer can express.
//
// The honest limit: the check and the insert are not one transaction, so
// two concurrent creates with overlapping intervals can both pass it. The
// table is edited by a handful of admins, and the resolver degrades
// safely if it ever happens (it picks the row with the latest
// effective_from rather than failing). A SELECT ... FOR UPDATE would
// close the race on MySQL and silently not on SQLite — the same dialect
// split this file exists to avoid — so it is left as a known gap rather
// than a false guarantee.
