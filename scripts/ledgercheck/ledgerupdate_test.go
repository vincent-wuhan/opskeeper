//go:build ledgerupdate

package ledgercheck

import "testing"

// TestLedgerUpdate is the entry `make ledger-update` runs. Not a real test:
// it executes the report and fails loudly if anything went wrong. Living in
// a _test.go file is load-bearing — a Test function in a non-test file
// compiles into the package but is never registered, which is exactly the
// "no tests to run" this file exists to prevent. Guarded by the
// ledgerupdate tag so a plain `go test ./...` never runs the report.
func TestLedgerUpdate(t *testing.T) {
	if err := UpdateManagerSizes(); err != nil {
		t.Fatalf("ledger update: %v", err)
	}
}
