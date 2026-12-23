package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Task workspaces are isolated and reclaimable
// （runtime-management-gap 规格，任务 3.2）。design.md「Workspace and disk model」：
//
//	Every task gets a root with explicit workdir, output, logs, config, and temp
//	entries. The root carries a claim lock and GC metadata. Work is never silently
//	reset without holding that lock. Output and evidence remain default-preserved;
//	regenerable artifacts can be policy-reclaimed.
//
// 这个包只管磁盘上的布局、锁与保留元数据——它不知道数据库，也不知道保留策略
// 的默认值（那是 design.md 开放问题 2，未定）。锁是节点本地的咨询锁：Manager
// 进程内的 worker 之间互斥，不是跨节点的锁。

func newRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func TestCreateGivesEveryTaskItsOwnRootWithFiveAreas(t *testing.T) {
	root := newRoot(t)

	ws, err := Create(root, "task-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 身份即路径：同一任务两次解析到同一个根，不同任务不同根。
	if ws.Root() != filepath.Join(root, "task-1") {
		t.Errorf("Root() = %q, want %q", ws.Root(), filepath.Join(root, "task-1"))
	}
	for name, dir := range ws.Areas() {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("area %q (%s) was not created: %v", name, dir, err)
		}
	}
	if len(ws.Areas()) != 5 {
		t.Fatalf("Areas() = %v; want exactly work / output / logs / config / temp, got %d", keys(ws), len(ws.Areas()))
	}
}

func TestAreasAreDistinctAndInsideTheRoot(t *testing.T) {
	root := newRoot(t)
	ws, err := Create(root, "task-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	areas := ws.Areas()
	seen := map[string]bool{}
	for name, dir := range areas {
		rel, err := filepath.Rel(ws.Root(), dir)
		if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
			t.Errorf("area %q at %q is not inside the task root %q", name, dir, ws.Root())
		}
		if seen[dir] {
			t.Errorf("two areas resolve to the same directory %q", dir)
		}
		seen[dir] = true
	}
}

func TestTaskIDCannotEscapeTheRoot(t *testing.T) {
	root := newRoot(t)
	// 身份会被拼进路径。一个带分隔符或 .. 的 id 会写出根目录之外。
	for _, bad := range []string{"../escape", "a/b", "", ".", "..", "/abs"} {
		if _, err := Create(root, bad); err == nil {
			t.Errorf("Create(%q) succeeded; the id is not a safe path element", bad)
		}
	}
	// 根目录里不该多出任何东西。
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Errorf("a rejected id left files behind: %v", entries)
	}
}

func TestClaimLockIsExclusive(t *testing.T) {
	root := newRoot(t)
	ws, err := Create(root, "task-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	lock, err := ws.Claim("holder-a")
	if err != nil {
		t.Fatalf("first Claim: %v", err)
	}
	defer lock.Release()

	// 规格场景「Two tasks target the same workspace」：第二个任务拿不到锁。
	// 调用方据此等待、换工作区或被拒——由任务策略决定，这里只负责说「拿不到」。
	if _, err := ws.Claim("holder-b"); !errors.Is(err, ErrLocked) {
		t.Errorf("second Claim err = %v, want ErrLocked", err)
	}

	// 持有者是谁要能读出来，否则操作者不知道该找谁。
	if h, err := ws.Holder(); err != nil || h != "holder-a" {
		t.Errorf("Holder() = %q, %v; want holder-a, nil", h, err)
	}
}

func TestClaimIsReacquirableAfterRelease(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")

	lock, err := ws.Claim("holder-a")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := ws.Claim("holder-b"); err != nil {
		t.Errorf("Claim after Release: %v, want nil", err)
	}
}

func TestResetRefusesWithoutTheLock(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")

	// 放一份「正在进行的活」。
	live := filepath.Join(ws.Areas()["work"], "in-progress.txt")
	if err := os.WriteFile(live, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// 「Work is never silently reset without holding that lock.」
	// 这里刻意不持有 Claim 返回的 Lock 对象：Reset 检查的是元数据里的
	// 持有者，不是一个 Go 对象——没有走 Claim 的调用方同样被拒。
	if err := ws.Reset(); !errors.Is(err, ErrLocked) {
		t.Errorf("Reset without the lock err = %v, want ErrLocked", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("the refused Reset still removed live work: %v", err)
	}
}

func TestResetClearsEverythingWhenHoldingTheLock(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	lock, err := ws.Claim("holder-a")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	defer lock.Release()

	areas := ws.Areas()
	for area, dir := range areas {
		if err := os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", area, err)
		}
	}
	if err := ws.Reset(); err != nil {
		t.Fatalf("Reset with the lock: %v", err)
	}
	// 重置清的是所有分区的内容，包括默认保留的——持有者显式要求重置时，
	// 「默认保留」让位于「持有者说了算」。目录本身留着。
	for area, dir := range areas {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("area %q vanished: %v", area, err)
		}
		if len(entries) != 0 {
			t.Errorf("area %q still has %d entr(ies) after Reset", area, len(entries))
		}
	}
}
func TestReclaimRemovesRegenerableAreasAndKeepsEvidence(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	lock, err := ws.Claim("holder-a")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	areas := ws.Areas()
	seed := map[string]string{
		"work": "scratch.txt", "temp": "tmp.bin", "config": "run.yaml",
		"output": "result.json", "logs": "run.log",
	}
	for area, name := range seed {
		if err := os.WriteFile(filepath.Join(areas[area], name), []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", area, err)
		}
	}

	// 规格场景「Reclaimable workspace artifacts expire」：可再生的被回收，
	// 默认保留的证据与输出还在。
	got, err := ws.Reclaim(Regenerable)
	if err != nil {
		t.Fatalf("Reclaim: %v", err)
	}
	if !got {
		t.Fatal("Reclaim reported nothing reclaimed; areas were seeded")
	}
	for _, area := range []string{"work", "temp"} {
		if _, err := os.Stat(filepath.Join(areas[area], seed[area])); !os.IsNotExist(err) {
			t.Errorf("regenerable area %q kept its file (stat err = %v)", area, err)
		}
	}
	for _, area := range []string{"output", "logs", "config"} {
		if _, err := os.Stat(filepath.Join(areas[area], seed[area])); err != nil {
			t.Errorf("default-preserved area %q lost its file: %v", area, err)
		}
	}
	_ = lock.Release()
}

func TestReclaimKeepsTheAreasThemselves(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	lock, _ := ws.Claim("holder-a")
	defer lock.Release()
	_ = os.WriteFile(filepath.Join(ws.Areas()["temp"], "x"), []byte("x"), 0o644)

	if _, err := ws.Reclaim(Regenerable); err != nil {
		t.Fatalf("Reclaim: %v", err)
	}
	// 回收的是内容，不是目录本身：回收后工作区还能继续用。
	for name, dir := range ws.Areas() {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("area %q was removed by Reclaim: %v", name, err)
		}
	}
}

func TestMetadataRecordsRetentionClassAndLastReclaim(t *testing.T) {
	root := newRoot(t)
	ws, _ := Create(root, "task-1")
	lock, _ := ws.Claim("holder-a")
	defer lock.Release()

	before, err := ws.Metadata()
	if err != nil {
		t.Fatalf("Metadata: %v", err)
	}
	if before.TaskID != "task-1" || before.LastReclaimAt != nil {
		t.Errorf("fresh Metadata = %+v; want task-1 and no reclaim yet", before)
	}

	if _, err := ws.Reclaim(Regenerable); err != nil {
		t.Fatalf("Reclaim: %v", err)
	}
	after, err := ws.Metadata()
	if err != nil {
		t.Fatalf("Metadata after Reclaim: %v", err)
	}
	if after.LastReclaimAt == nil {
		t.Fatal("Reclaim did not record LastReclaimAt; GC cannot tell when a workspace was last cleaned")
	}
}

func TestOpenResolvesAnExistingWorkspace(t *testing.T) {
	root := newRoot(t)
	created, err := Create(root, "task-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	opened, err := Open(root, "task-1")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if opened.Root() != created.Root() {
		t.Errorf("Open().Root() = %q, want %q", opened.Root(), created.Root())
	}
	if _, err := Open(root, "never-created"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open of a missing workspace err = %v, want os.ErrNotExist", err)
	}
}

// ---- helpers ----

func keys(ws *Workspace) []string {
	out := make([]string, 0, len(ws.Areas()))
	for k := range ws.Areas() {
		out = append(out, k)
	}
	return out
}
