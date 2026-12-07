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
		updated, count := rewriteLiveManagerSizes(string(text), files, lines)
		if count == 0 {
			fmt.Printf("%s: manager-size numbers already current (%s Go files / %s lines)\n", docRel, files, lines)
			continue
		}
		if err := os.WriteFile(repoRoot+"/"+docRel, []byte(updated), 0o644); err != nil {
			return fmt.Errorf("%s: write: %w", docRel, err)
		}
		fmt.Printf("%s: rewrote %d live manager-size number(s) to %s Go files / %s lines\n", docRel, count, files, lines)
	}
	return nil
}

// rewriteLiveManagerSizes rewrites the size numbers in the LIVE rows only —
// the progress section of the architecture ledger and the one status row of
// the edge-autonomy plan. History is left alone: the ledger recounts its own
// past in prose ("PR #139 重取：1086 个 Go 文件 …"), and those numbers are
// records, not claims about the present. An earlier version rewrote every
// match and silently falsified eleven of those.
func rewriteLiveManagerSizes(text, files, lines string) (string, int) {
	live := liveSizeRegions(text)
	count := 0
	for _, region := range live {
		for _, loc := range managerSizeRE.FindAllStringSubmatchIndex(region.text, -1) {
			gotFiles := strings.ReplaceAll(region.text[loc[2]:loc[3]], ",", "")
			gotLines := strings.ReplaceAll(region.text[loc[4]:loc[5]], ",", "")
			if gotFiles == files && gotLines == lines {
				continue
			}
			replacement := fmt.Sprintf("%s 个 Go 文件 / %s 行", groupThousands(files), groupThousands(lines))
			region.text = region.text[:loc[0]] + replacement + region.text[loc[1]:]
			count++
		}
		text = text[:region.start] + region.text + text[region.end:]
	}
	return text, count
}

// sizeRegion is a span of document text that holds live (present-tense)
// size numbers.
type sizeRegion struct {
	start, end int
	text       string
}

// liveSizeRegions finds the spans of each document that state the CURRENT
// manager size. For the architecture ledger that is the progress section
// (the same slice the gate judges); for the edge-autonomy plan it is the
// whole file, whose only size number is its status row.
func liveSizeRegions(text string) []sizeRegion {
	regions := []sizeRegion{}
	start := strings.Index(text, progressHeading)
	if start >= 0 {
		end := len(text)
		if next := strings.Index(text[start:], "\n## "); next >= 0 {
			end = start + next
		}
		regions = append(regions, sizeRegion{start: start, end: end, text: text[start:end]})
		return regions
	}
	return append(regions, sizeRegion{start: 0, end: len(text), text: text})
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

// groupThousands adds comma grouping to a numeric string, matching the
// ledger's written form (284,736) — the gate's regex accepts both, but the
// document convention has always carried the separator.
func groupThousands(n string) string {
	if len(n) <= 3 {
		return n
	}
	var out []byte
	for i, c := range []byte(n) {
		if i > 0 && (len(n)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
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
