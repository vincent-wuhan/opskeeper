//go:build ledgerupdate

package ledgercheck

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// UpdateManagerSizes reports where the ledger documents' manager-size
// numbers disagree with the tree. It is the `make ledger-update` mode —
// deliberately a **report, not a rewrite**: an earlier auto-rewrite
// silently falsified 11 historical narrative numbers (the ledger recounts
// its own past in prose; those numbers are history, not current state), so
// a human decides which match is the live row versus historical record.
func UpdateManagerSizes() error {
	files, lines, err := managerTreeSize()
	if err != nil {
		return err
	}

	for _, docRel := range []string{"docs/opskeeper2-architecture.md", "docs/opskeeper2-edge-autonomy-plan.md"} {
		text, err := os.ReadFile(repoRoot + "/" + docRel)
		if err != nil {
			return fmt.Errorf("%s: %w", docRel, err)
		}
		stale := staleManagerSizeLines(string(text), files, lines)
		if len(stale) == 0 {
			fmt.Printf("%s: manager-size numbers already current (%s Go files / %s lines)\n", docRel, files, lines)
			continue
		}
		fmt.Printf("%s: %d stale manager-size number(s); the tree says %s Go files / %s lines. Update the LIVE row by hand — narrative/history numbers are not stale by definition:\n", docRel, len(stale), files, lines)
		for _, lineNo := range stale {
			fmt.Printf("  line %d\n", lineNo)
		}
	}
	return nil
}

// managerTreeSize runs the two commands the ledger row itself names
// (find core/manager -name '*.go' | wc -l; -exec cat {} + | wc -l) — the
// same recipe the gate's test runs, so the report names numbers the gate
// would accept.
func managerTreeSize() (files, lines string, err error) {
	for _, recipe := range []struct{ name, cmd string }{
		{"files", `find core/manager -name '*.go' | wc -l`},
		{"lines", `find core/manager -name '*.go' -exec cat {} + | wc -l`},
	} {
		cmd := exec.Command("sh", "-c", recipe.cmd)
		cmd.Dir = repoRoot // the recipes use repo-root-relative paths
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", "", fmt.Errorf("counting %s: %v: %s", recipe.name, err, strings.TrimSpace(string(out)))
		}
		trimmed := strings.TrimSpace(string(out))
		if _, convErr := strconv.Atoi(trimmed); convErr != nil {
			return "", "", fmt.Errorf("counting %s: not a number: %q", recipe.name, trimmed)
		}
		if recipe.name == "files" {
			files = trimmed
		} else {
			lines = trimmed
		}
	}
	return files, lines, nil
}

// staleManagerSizeLines reports the 1-based line numbers whose size match
// disagrees with the tree. The caller decides which of them is the live row
// versus historical narrative — that distinction is a human judgement the
// tool refuses to make (see UpdateManagerSizes).
func staleManagerSizeLines(text, files, lines string) []int {
	var out []int
	for _, loc := range managerSizeRE.FindAllStringSubmatchIndex(text, -1) {
		gotFiles := strings.ReplaceAll(text[loc[2]:loc[3]], ",", "")
		gotLines := strings.ReplaceAll(text[loc[4]:loc[5]], ",", "")
		if gotFiles == files && gotLines == lines {
			continue
		}
		out = append(out, 1+strings.Count(text[:loc[0]], "\n"))
	}
	return out
}
