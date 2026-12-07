package ledgercheck

import "regexp"

// progressHeading is the ledger's progress section — the slice that states
// the CURRENT manager size (the gate judges it, and the update rewrites it).
// History elsewhere in the document is left alone.
const progressHeading = "## 六、当前实现进度"

// managerSizeRE matches the ledger's manager-size shape (files and lines,
// comma-grouped). Shared by the gate's test (plain build) and the update
// mode (ledgerupdate tag) so both judge and rewrite with the exact same
// pattern — one notion of "this number is about the manager", not two.
var managerSizeRE = regexp.MustCompile(`(\d[\d,]*) 个 Go 文件 / ([\d,]+) 行`)

// managerContextRE is the window the number has to fall in for the gate to
// claim it. The row is about the manager; a different directory's file and
// line count is not this gate's business even though it is the same shape.
var managerContextRE = regexp.MustCompile(`(?i)manager`)
