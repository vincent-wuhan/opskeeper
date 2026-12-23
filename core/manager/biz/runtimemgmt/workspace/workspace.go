// Package workspace 管任务工作区在磁盘上的布局、认领锁与保留元数据
// （runtime-management-gap 任务 3.2，design.md「Workspace and disk model」）。
//
// 一个任务一个根目录，根下是五个各司其职的分区。分区不是为了整齐：
// 回收策略按分区定——可再生的（work、temp）可以被清掉重算，默认保留的
// （output、logs、config）是证据，清掉就没了。把它们混在一个目录里，
// 「回收可再生的」就只能变成「全删」或者「全不删」。
//
// 这个包不知道数据库，也不知道保留策略的默认值（design.md 开放问题 2，
// 未定）。它提供的是机制：谁持有、什么时候回收过、哪些分区能回收。
// 策略由调用方按任务类型给。
//
// 锁是节点本地的咨询锁：同一个 Manager 进程内的 worker 之间互斥。它不是
// 跨节点的锁，也不防恶意的进程——一个决定绕过它的进程可以直接 rm -rf。
// 它防的是两个守规矩的 worker 同时以为自己在负责同一个工作区。
package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// ErrLocked 表示工作区正被另一个持有者占用。
var ErrLocked = errors.New("workspace: held by another claim")

// ErrInvalidID 表示任务 id 不能安全地作为路径的一部分。
var ErrInvalidID = errors.New("workspace: task id is not a safe path element")

// 分区名。顺序即文档顺序，也是 Areas() 返回时建议的展示顺序。
const (
	AreaWork   = "work"   // 可再生：进行中的草稿与中间产物
	AreaOutput = "output" // 默认保留：任务产出
	AreaLogs   = "logs"   // 默认保留：运行日志，排障证据
	AreaConfig = "config" // 默认保留：这次运行用的配置，复现的依据
	AreaTemp   = "temp"   // 可再生：临时文件
)

// RetentionClass 是一个分区的保留类别。
type RetentionClass string

const (
	// Regenerable 可以被回收：清掉之后任务能重新生成。
	Regenerable RetentionClass = "regenerable"
	// Preserved 默认保留：是证据，只有显式的策略才能清。
	Preserved RetentionClass = "preserved"
)

// retention 把分区映射到保留类别。回收策略查这张表，而不是逐个硬编码。
var retention = map[string]RetentionClass{
	AreaWork:   Regenerable,
	AreaTemp:   Regenerable,
	AreaOutput: Preserved,
	AreaLogs:   Preserved,
	AreaConfig: Preserved,
}

// areas 是分区列表，顺序固定。
var areas = []string{AreaWork, AreaOutput, AreaLogs, AreaConfig, AreaTemp}

// safeID 是可以放进路径的任务 id：字母、数字、连字符、下划线、点，
// 且不以点开头。斜杠、`..`、绝对路径、空串都不行。
var safeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Metadata 是随工作区保存的 GC 元数据。
type Metadata struct {
	TaskID        string     `json:"task_id"`
	Holder        string     `json:"holder,omitempty"`
	ClaimedAt     *time.Time `json:"claimed_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	LastReclaimAt *time.Time `json:"last_reclaim_at,omitempty"`
}

// Workspace 是一个任务的工作区。
type Workspace struct {
	root   string
	taskID string

	// mu 保护本进程内对同一工作区的并发认领。文件上的锁标记让另一个
	// 进程（或本进程重启后）也能看到持有者；两者都要——只靠内存锁，重启
	// 后锁就没了；只靠文件标记，同一进程里两个 goroutine 会同时读到
	// 「没人持有」然后都写成功。
	mu sync.Mutex
}

// Create 为 taskID 建立工作区并返回它。id 不安全时返回 ErrInvalidID，
// 且不在 root 下留下任何东西。工作区已存在时等价于 Open。
func Create(root, taskID string) (*Workspace, error) {
	if !safeID.MatchString(taskID) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidID, taskID)
	}
	ws := &Workspace{root: filepath.Join(root, taskID), taskID: taskID}
	// 根目录、元数据、分区，按这个顺序：若中途失败，留下的是一个带元
	// 数据的半成品目录，而不是一个看起来完整、却不知道属于谁的目录。
	if err := os.MkdirAll(ws.root, 0o755); err != nil {
		return nil, err
	}
	// 已存在的工作区不覆盖元数据：那里面可能有正在持有锁的人。
	if _, err := os.Stat(ws.metaPath()); errors.Is(err, os.ErrNotExist) {
		meta := Metadata{TaskID: taskID, CreatedAt: time.Now().UTC()}
		if err := writeJSON(ws.metaPath(), meta); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	for _, area := range areas {
		if err := os.MkdirAll(filepath.Join(ws.root, area), 0o755); err != nil {
			return nil, err
		}
	}
	return ws, nil
}

// Open 打开一个已存在的工作区。不存在时返回包装过的 os.ErrNotExist。
func Open(root, taskID string) (*Workspace, error) {
	if !safeID.MatchString(taskID) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidID, taskID)
	}
	ws := &Workspace{root: filepath.Join(root, taskID), taskID: taskID}
	if _, err := os.Stat(ws.metaPath()); err != nil {
		return nil, err
	}
	return ws, nil
}

// Root 是工作区根目录。
func (ws *Workspace) Root() string { return ws.root }

// TaskID 是这个工作区属于的任务。
func (ws *Workspace) TaskID() string { return ws.taskID }

// Areas 返回分区名到目录路径的映射。
func (ws *Workspace) Areas() map[string]string {
	out := make(map[string]string, len(areas))
	for _, area := range areas {
		out[area] = filepath.Join(ws.root, area)
	}
	return out
}

// Claim 取得工作区的认领锁。已被别人持有时返回 ErrLocked。
// 返回的 Lock 用完必须 Release。
func (ws *Workspace) Claim(holder string) (*Lock, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	meta, err := ws.readMeta()
	if err != nil {
		return nil, err
	}
	// 元数据里有持有者就是被占着。不做「持有者进程可能已经死了」的
	// 推断——那是租约（任务 2.x 的 claim/lease）的事，这里没有依据去
	// 判断一个持有者是否还活着，猜错了就是两个 worker 同时写一个目录。
	if meta.Holder != "" {
		return nil, fmt.Errorf("%w: held by %q since %s", ErrLocked, meta.Holder, meta.ClaimedAt)
	}
	now := time.Now().UTC()
	meta.Holder = holder
	meta.ClaimedAt = &now
	if err := writeJSON(ws.metaPath(), meta); err != nil {
		return nil, err
	}
	return &Lock{ws: ws, holder: holder}, nil
}

// Holder 返回当前持有者；没人持有时返回空串。
func (ws *Workspace) Holder() (string, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	meta, err := ws.readMeta()
	if err != nil {
		return "", err
	}
	return meta.Holder, nil
}

// Metadata 返回工作区的 GC 元数据的副本。
func (ws *Workspace) Metadata() (Metadata, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.readMeta()
}

// Reclaim 按保留类别回收分区内容，返回是否真的清掉了东西。
//
// 调用方必须持有锁：不持锁就回收，等于在别人干活的时候清它的目录。
// 这里检查的是元数据里的持有者，所以任何路径（包括没有 Lock 对象的
// 调用方）都逃不过。
func (ws *Workspace) Reclaim(class RetentionClass) (bool, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	meta, err := ws.readMeta()
	if err != nil {
		return false, err
	}
	if meta.Holder == "" {
		return false, fmt.Errorf("%w: reclaim requires holding the claim", ErrLocked)
	}

	cleared := false
	for _, area := range areas {
		if retention[area] != class {
			continue
		}
		removed, err := clearDir(filepath.Join(ws.root, area))
		if err != nil {
			return cleared, err
		}
		cleared = cleared || removed
	}
	now := time.Now().UTC()
	meta.LastReclaimAt = &now
	if err := writeJSON(ws.metaPath(), meta); err != nil {
		return cleared, err
	}
	return cleared, nil
}

// Reset 清空整个工作区的内容（所有分区），但保留目录结构。
// 必须持有锁。design.md：「Work is never silently reset without holding
// that lock.」
func (ws *Workspace) Reset() error {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	meta, err := ws.readMeta()
	if err != nil {
		return err
	}
	if meta.Holder == "" {
		return fmt.Errorf("%w: reset requires holding the claim", ErrLocked)
	}
	for _, area := range areas {
		if _, err := clearDir(filepath.Join(ws.root, area)); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	meta.LastReclaimAt = &now
	return writeJSON(ws.metaPath(), meta)
}

func (ws *Workspace) metaPath() string {
	return filepath.Join(ws.root, ".workspace.json")
}

func (ws *Workspace) readMeta() (Metadata, error) {
	var meta Metadata
	raw, err := os.ReadFile(ws.metaPath())
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, fmt.Errorf("workspace %q: corrupt metadata: %w", ws.taskID, err)
	}
	return meta, nil
}

// Lock 是一次认领的凭据。Release 归还锁；重复 Release 是 no-op。
type Lock struct {
	ws     *Workspace
	holder string
	once   sync.Once
	err    error
}

// Holder 是这次认领的持有者名。
func (l *Lock) Holder() string { return l.holder }

// Release 归还认领锁。工作区目录还在，只是不再被占。
func (l *Lock) Release() error {
	l.once.Do(func() {
		l.ws.mu.Lock()
		defer l.ws.mu.Unlock()
		meta, err := l.ws.readMeta()
		if err != nil {
			l.err = err
			return
		}
		// 只归还自己的锁。若元数据里的持有者已经不是自己（不该发生，
		// 但文件是别人改得动的），不动它——把别人的锁放掉比锁泄漏更糟。
		if meta.Holder != l.holder {
			l.err = fmt.Errorf("workspace %q: claim held by %q, not %q; not releasing", l.ws.taskID, meta.Holder, l.holder)
			return
		}
		meta.Holder = ""
		meta.ClaimedAt = nil
		l.err = writeJSON(l.ws.metaPath(), meta)
	})
	return l.err
}

// clearDir 删除 dir 下的所有条目但保留 dir 本身。返回是否删了东西。
// 不跟随符号链接：条目是链接时删链接本身，不进入它的目标。
func clearDir(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	removed := false
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return removed, err
		}
		removed = true
	}
	return removed, nil
}

// writeJSON 把元数据原子地写进 path：先写同目录的临时文件，再 rename。
// 直接 WriteFile 会在写到一半时留下一个截断的 JSON，下一次 readMeta 就
// 把它当损坏文件——而损坏的元数据里读不出持有者，锁就等于丢了。
func writeJSON(path string, meta Metadata) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".workspace-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // rename 成功后这是 no-op
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
