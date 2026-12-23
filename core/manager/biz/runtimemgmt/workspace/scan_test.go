package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Workspace disk scans stay bounded and owner-correlated
// （runtime-management-gap 规格，任务 3.3）。design.md：
//
//	Disk scans are bounded, avoid symlink traversal, separate repository/cache/
//	artifact accounting, and report by task, incident, workspace, runtime, and node.
//
// 「有界」在这个包里的含义是两层：不走出工作区根（符号链接），以及每次扫描
// 访问的条目数有上限——一个被塞了几百万个文件的工作区，不能把 Manager 的
// 一次用量上报拖成一次全盘遍历。

func write(t *testing.T, path string, size int) {
	t.Helper()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	b := make([]byte, size)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func makeSymlink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symlink on this platform: %v", err)
	}
}

func TestScanSumsBytesPerAreaAndInTotal(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	a := ws.Areas()
	write(t, filepath.Join(a["work"], "a.bin"), 300)
	write(t, filepath.Join(a["work"], "sub", "b.bin"), 200) // 嵌套目录也要算
	write(t, filepath.Join(a["output"], "r.json"), 100)
	write(t, filepath.Join(a["logs"], "run.log"), 50)

	report, err := Scan(ws, DefaultScanLimits())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if report.TotalBytes != 650 {
		t.Errorf("TotalBytes = %d, want 650", report.TotalBytes)
	}
	if got := report.ByArea["work"]; got != 500 {
		t.Errorf("ByArea[work] = %d, want 500 (nested included)", got)
	}
	if got := report.ByArea["output"]; got != 100 {
		t.Errorf("ByArea[output] = %d, want 100", got)
	}
	if report.Files != 4 {
		t.Errorf("Files = %d, want 4", report.Files)
	}
}

// 规格场景「Workspace contains an external symlink」。
func TestScanDoesNotFollowASymlinkOutOfTheRoot(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")

	// 工作区之外的一个大文件。若扫描跟着链接走出去，它会被算进用量。
	outside := filepath.Join(t.TempDir(), "outside.bin")
	write(t, outside, 1<<20) // 1 MiB

	// 工作区内两个指向它的链接：一个在 work 里，一个在更深的子目录里。
	deep := filepath.Join(ws.Areas()["work"], "nested", "deeper")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	makeSymlink(t, filepath.Join(ws.Areas()["work"], "escape"), outside)
	makeSymlink(t, filepath.Join(deep, "escape"), outside)
	// 一个真实的小文件，证明扫描确实进了这些目录。
	write(t, filepath.Join(ws.Areas()["work"], "real.bin"), 10)

	report, err := Scan(ws, DefaultScanLimits())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if report.TotalBytes != 10 {
		t.Errorf("TotalBytes = %d, want 10: the scan followed a symlink out of the workspace and counted %d external bytes", report.TotalBytes, report.TotalBytes-10)
	}
	// 链接本身是「记录元数据、不遍历」：它被看见了，但没被当成文件算进去。
	if report.ExternalLinks != 2 {
		t.Errorf("ExternalLinks = %d, want 2 (seen and recorded, not traversed)", report.ExternalLinks)
	}
	if report.Files != 1 {
		t.Errorf("Files = %d, want 1 (only the real file)", report.Files)
	}
}

func TestScanFollowsASymlinkThatStaysInsideTheRoot(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	a := ws.Areas()
	write(t, filepath.Join(a["output"], "data.bin"), 400)
	// work 里的链接指向同一工作区 output 里的文件。这是工作区内部的别名，
	// 不越界——但目标已经被算过一次了，跟着它再算一次就是重复计数。
	makeSymlink(t, filepath.Join(a["work"], "alias"), filepath.Join(a["output"], "data.bin"))

	report, err := Scan(ws, DefaultScanLimits())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if report.TotalBytes != 400 {
		t.Errorf("TotalBytes = %d, want 400: an in-root link must not double-count its target", report.TotalBytes)
	}
	if report.ExternalLinks != 0 {
		t.Errorf("ExternalLinks = %d, want 0: the link target is inside the root", report.ExternalLinks)
	}
}

func TestScanIsBoundedByEntryLimit(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	dir := ws.Areas()["temp"]
	for i := 0; i < 40; i++ {
		write(t, filepath.Join(dir, string(rune('a'+i%26)), "f"), 1)
	}
	// 只允许访问 10 个条目。
	limits := DefaultScanLimits()
	limits.MaxEntries = 10

	report, err := Scan(ws, limits)
	if !errors.Is(err, ErrScanLimitExceeded) {
		t.Fatalf("Scan err = %v, want ErrScanLimitExceeded", err)
	}
	// 触顶时的报告要带标记：调用方必须知道这个数是不完整的，不能把它当成用量。
	if !report.Truncated {
		t.Error("report.Truncated = false; a scan that hit its limit must say so")
	}
	if report.EntriesVisited > limits.MaxEntries {
		t.Errorf("EntriesVisited = %d, over the limit %d", report.EntriesVisited, limits.MaxEntries)
	}
}

func TestScanReportsZeroForAnEmptyWorkspace(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	report, err := Scan(ws, DefaultScanLimits())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if report.TotalBytes != 0 || report.Files != 0 || report.Truncated {
		t.Errorf("empty workspace report = %+v; want zeros and not truncated", report)
	}
	for _, area := range areas {
		if _, ok := report.ByArea[area]; !ok {
			t.Errorf("ByArea has no entry for %q; every area should be reported even at zero", area)
		}
	}
}

// ---- 按所有者聚合（规格：report by task, incident, workspace, runtime, and node）----

func TestAggregateGroupsByEveryOwnerDimension(t *testing.T) {
	owner := Owner{
		TaskID: "task-1", IncidentID: "inc-7", WorkspaceID: "task-1",
		RuntimeID: "rt-a", NodeID: "node-1", FleetID: "fleet-eu",
	}
	r1 := Usage{Owner: owner, Report: Report{TotalBytes: 100}}
	r2 := Usage{Owner: Owner{TaskID: "task-2", IncidentID: "inc-7", WorkspaceID: "task-2", RuntimeID: "rt-a", NodeID: "node-1", FleetID: "fleet-eu"}, Report: Report{TotalBytes: 250}}
	r3 := Usage{Owner: Owner{TaskID: "task-3", IncidentID: "inc-9", WorkspaceID: "task-3", RuntimeID: "rt-b", NodeID: "node-2", FleetID: "fleet-us"}, Report: Report{TotalBytes: 40}}

	agg := Aggregate([]Usage{r1, r2, r3})

	want := map[string]map[string]int64{
		"task":      {"task-1": 100, "task-2": 250, "task-3": 40},
		"incident":  {"inc-7": 350, "inc-9": 40},
		"workspace": {"task-1": 100, "task-2": 250, "task-3": 40},
		"runtime":   {"rt-a": 350, "rt-b": 40},
		"node":      {"node-1": 350, "node-2": 40},
		"fleet":     {"fleet-eu": 350, "fleet-us": 40},
	}
	dims := map[string]func(Owner) string{
		"task": func(o Owner) string { return o.TaskID }, "incident": func(o Owner) string { return o.IncidentID },
		"workspace": func(o Owner) string { return o.WorkspaceID }, "runtime": func(o Owner) string { return o.RuntimeID },
		"node": func(o Owner) string { return o.NodeID }, "fleet": func(o Owner) string { return o.FleetID },
	}
	for dim := range dims {
		got := map[string]int64{}
		for _, b := range agg.By[dim] {
			got[b.Key] = b.Bytes
		}
		for k, want := range want[dim] {
			if got[k] != want {
				t.Errorf("By[%s][%q] = %d, want %d", dim, k, got[k], want)
			}
		}
	}
}

// 规格场景「An operator requests fleet usage」：fleet 的回答要带总数，
// 外加 node / runtime / workspace / task / incident 的关联。
func TestAggregateAnswersAFleetQueryWithEveryCorrelation(t *testing.T) {
	u := []Usage{{
		Owner:  Owner{TaskID: "task-1", IncidentID: "inc-7", WorkspaceID: "task-1", RuntimeID: "rt-a", NodeID: "node-1", FleetID: "fleet-eu"},
		Report: Report{TotalBytes: 100},
	}, {
		Owner:  Owner{TaskID: "task-2", IncidentID: "inc-8", WorkspaceID: "task-2", RuntimeID: "rt-b", NodeID: "node-1", FleetID: "fleet-eu"},
		Report: Report{TotalBytes: 50},
	}}
	fleet, ok := Aggregate(u).Fleet("fleet-eu")
	if !ok {
		t.Fatal("Fleet(fleet-eu) not found")
	}
	if fleet.TotalBytes != 150 {
		t.Errorf("fleet total = %d, want 150", fleet.TotalBytes)
	}
	for _, dim := range []string{"node", "runtime", "workspace", "task", "incident"} {
		if len(fleet.By[dim]) == 0 {
			t.Errorf("fleet view has no %q correlation", dim)
		}
	}
	if fleet.By["node"][0].Key != "node-1" || fleet.By["node"][0].Bytes != 150 {
		t.Errorf("node correlation = %+v; want node-1 → 150", fleet.By["node"])
	}
}

func TestAggregatePropagatesTruncated(t *testing.T) {
	// 一次触顶的扫描让整个聚合都变成下界，而不是恰好那一个工作区。
	agg := Aggregate([]Usage{
		{Owner: Owner{TaskID: "a", FleetID: "f"}, Report: Report{TotalBytes: 100}},
		{Owner: Owner{TaskID: "b", FleetID: "f"}, Report: Report{TotalBytes: 50, Truncated: true}},
	})
	fleet, _ := agg.Fleet("f")
	if !fleet.Truncated {
		t.Error("fleet view Truncated = false; one truncated member makes the whole total a lower bound")
	}
}

// ---- 有界性的两个边界（修 bug 时补的：原实现在这两处都会越界）----

func TestScanLimitHoldsWhenTheLimitIsHitDeepInsideANestedTree(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	// temp/a/b/c/d/e/… 一直嵌套下去，每一层一个文件。
	dir := ws.Areas()["temp"]
	for i := 0; i < 30; i++ {
		dir = filepath.Join(dir, "d")
		write(t, filepath.Join(dir, "f"), 1)
	}
	limits := DefaultScanLimits()
	limits.MaxEntries = 5

	report, err := Scan(ws, limits)
	if !errors.Is(err, ErrScanLimitExceeded) {
		t.Fatalf("Scan err = %v, want ErrScanLimitExceeded", err)
	}
	// 内层触顶后，外层的循环必须停下——否则访问数会随外层剩余条目继续涨。
	if report.EntriesVisited != 5 {
		t.Errorf("EntriesVisited = %d, want exactly the limit 5", report.EntriesVisited)
	}
	if !report.Truncated {
		t.Error("Truncated = false")
	}
}

func TestScanLimitHoldsAgainstOneHugeDirectory(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	dir := ws.Areas()["temp"]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// 一个目录里 3000 个文件，全部直接放在同一层。
	for i := 0; i < 3000; i++ {
		if err := os.WriteFile(filepath.Join(dir, "f"+string(rune(0x4e00+i))), nil, 0o644); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	limits := DefaultScanLimits()
	limits.MaxEntries = 1000

	report, err := Scan(ws, limits)
	if !errors.Is(err, ErrScanLimitExceeded) {
		t.Fatalf("Scan err = %v, want ErrScanLimitExceeded", err)
	}
	if report.EntriesVisited != 1000 {
		t.Errorf("EntriesVisited = %d, want exactly the limit 1000", report.EntriesVisited)
	}
	// 分批读：上限之内读了多少就数多少，不多不少。
	if report.Files != 1000 {
		t.Errorf("Files = %d, want 1000", report.Files)
	}
}
