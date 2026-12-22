// scan.go 是工作区的磁盘用量扫描与按所有者聚合（任务 3.3）。
//
// 它回答两个问题：这个工作区占了多少、分别占在哪个分区；以及把一批工作区
// 的用量放在一起，按任务 / 事件 / 工作区 / 运行时 / 节点 / 集群看各是多少。
//
// 两条安全性质，缺一条这个扫描就不能跑在任务工作区上：
//
//   - **不越界。** 工作区里的内容是任务写出来的，任务可能（无意或被诱导
//     地）留下一个指向 `/` 或 `/var/lib` 的符号链接。跟着它走，一次「看看
//     这个工作区多大」就变成遍历整块盘——既拖垮 Manager，又把别人的磁盘
//     占用算到这个任务头上。
//   - **有界。** 被塞了几百万个文件的工作区不能把一次用量上报拖成一次
//     全盘遍历。访问的条目数触顶就停，并在报告上标明「这是下界」。

package workspace

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrScanLimitExceeded 表示扫描在到达条目上限前没有走完工作区。
// 与它一起返回的 Report 是可用的，但 Truncated 为 true：数字是下界。
var ErrScanLimitExceeded = errors.New("workspace: scan stopped at the entry limit")

// ScanLimits 是一次扫描的上限。
type ScanLimits struct {
	// MaxEntries 是最多访问的目录条目数（文件 + 目录 + 链接）。
	MaxEntries int
}

// DefaultScanLimits 是默认上限。
//
// 20000 个条目：一个正常任务的工作区（几份输出、一份日志、一点临时文件）
// 离这个数差几个数量级；而 20000 次 Lstat 在本地盘上是毫秒级的。design.md
// 开放问题 2（各节点档位的磁盘上报间隔）未定，这个值是扫描单次的自我保护，
// 不是上报节奏——上报节奏定了之后它可能要跟着调。
func DefaultScanLimits() ScanLimits { return ScanLimits{MaxEntries: 20000} }

// Report 是一次扫描的结果。
type Report struct {
	// TotalBytes 是工作区内常规文件的 apparent size 之和。
	TotalBytes int64
	// ByArea 是每个分区的字节数。五个分区总都在表里，哪怕为零。
	ByArea map[string]int64
	// Files 是计入的常规文件数。
	Files int
	// ExternalLinks 是目标在工作区根之外的符号链接数。
	ExternalLinks int
	// EntriesVisited 是访问过的目录条目数，含触顶那一次。
	EntriesVisited int
	// Truncated 为 true 表示扫描触顶、没有走完：以上数字都是下界。
	Truncated bool
}

// Owner 是一份用量属于谁——规格要求的六个维度。
//
// 这些字段由调用方填，不从磁盘上读：工作区目录自己不知道它属于哪个事件、
// 哪个节点。TaskID 与 WorkspaceID 在本包的布局里相同，但仍然是两个字段：
// 「工作区身份」与「任务身份」是两个概念，现在恰好一一对应。
type Owner struct {
	TaskID      string
	IncidentID  string
	WorkspaceID string
	RuntimeID   string
	NodeID      string
	FleetID     string
}

// Usage 是一个工作区的用量连同它的所有者。
type Usage struct {
	Owner  Owner
	Report Report
}

// Bucket 是某个维度下的一个分组：键与字节数。
type Bucket struct {
	Key   string
	Bytes int64
	// Truncated 为 true 表示这个桶里至少有一个成员的扫描触顶：
	// Bytes 是下界，不是用量。
	Truncated bool
}

// FleetView 是「某个集群的用量」这个查询的回答（规格场景「An operator
// requests fleet usage」）：集群总数，外加节点 / 运行时 / 工作区 / 任务 /
// 事件五个关联维度。
type FleetView struct {
	FleetID    string
	TotalBytes int64
	Truncated  bool
	By         map[string][]Bucket
}

// Aggregation 是按六个维度分组后的用量。
type Aggregation struct {
	By map[string][]Bucket
}

// ownerDimensions 是聚合的维度名到取键函数。顺序即返回的顺序。
var ownerDimensions = []struct {
	name string
	key  func(Owner) string
}{
	{"task", func(o Owner) string { return o.TaskID }},
	{"incident", func(o Owner) string { return o.IncidentID }},
	{"workspace", func(o Owner) string { return o.WorkspaceID }},
	{"runtime", func(o Owner) string { return o.RuntimeID }},
	{"node", func(o Owner) string { return o.NodeID }},
	{"fleet", func(o Owner) string { return o.FleetID }},
}

// Scan 测量一个工作区的磁盘用量。符号链接不遍历：目标在根外的只记录为
// ExternalLinks，目标在根内的也不计入（它的目标已经被当作真实文件算过一次，
// 跟着算就重复）。触顶时返回 ErrScanLimitExceeded 与一个 Truncated 的报告。
func Scan(ws *Workspace, limits ScanLimits) (Report, error) {
	report := Report{ByArea: make(map[string]int64, len(areas))}
	for _, area := range areas {
		report.ByArea[area] = 0
	}
	if limits.MaxEntries <= 0 {
		limits = DefaultScanLimits()
	}

	root := ws.Root()
	// 根的真实路径：符号链接的目标要和它比，而根自身可能经由链接到达。
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return report, err
	}
	realRoot = filepath.Clean(realRoot)

	// budget 是还没访问的条目数。它是显式的计数器而不是闭包里的布尔：
	// walk 是递归的，内层触顶后必须让外层也停——返回哨兵错误 errLimit
	// 就是让每一层递归都立刻返回的信号。
	budget := limits.MaxEntries
	// errLimit 只在本函数内部传播，到最外层被换成 ErrScanLimitExceeded。
	errLimit := errors.New("workspace: entry limit reached")

	// batchSize 是一次 ReadDir 读多少条。os.ReadDir 会把整个目录读进内存
	// 再排序——一个塞了几百万条目的目录，在「上限」生效之前就已经把内存
	// 吃掉了。所以分批读，每批不超过剩余预算：上限管的是磁盘上的访问，
	// 不只是 Go 里的循环次数。
	const batchSize = 512

	var walk func(dir, area string) error
	walk = func(dir, area string) error {
		f, err := os.Open(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		defer f.Close()
		for {
			if budget <= 0 {
				return errLimit
			}
			n := batchSize
			if budget < n {
				n = budget
			}
			entries, err := f.ReadDir(n)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			for _, e := range entries {
				budget--
				report.EntriesVisited++
				path := filepath.Join(dir, e.Name())
				info, err := os.Lstat(path) // Lstat：链接本身就是条目，不看穿它
				if err != nil {
					if errors.Is(err, fs.ErrNotExist) {
						continue // 扫描期间被删了：它不再占用，跳过
					}
					return err
				}
				switch {
				case info.Mode()&fs.ModeSymlink != 0:
					if outside, err := linkEscapes(path, realRoot); err != nil {
						// 目标解析不了（悬空链接）。不遍历、不计入：一个指不到
						// 任何东西的链接不占用量。也不算「越界」——它没有到达
						// 任何地方。
						continue
					} else if outside {
						report.ExternalLinks++
					}
				case info.IsDir():
					if err := walk(path, area); err != nil {
						return err
					}
				case info.Mode().IsRegular():
					n := info.Size()
					report.TotalBytes += n
					report.ByArea[area] += n
					report.Files++
				}
			}
			if errors.Is(err, io.EOF) || len(entries) == 0 {
				return nil
			}
		}
	}

	for _, area := range areas {
		if err := walk(filepath.Join(root, area), area); err != nil {
			if errors.Is(err, errLimit) {
				// 触顶：报告是下界，标明后连同 ErrScanLimitExceeded 一起返回。
				report.Truncated = true
				return report, ErrScanLimitExceeded
			}
			return report, err
		}
	}
	return report, nil
}

// linkEscapes 报告 link 的最终目标是否在 root 之外。目标解析不了时返回错误。
//
// 比较的是解析后的真实路径，不是字符串前缀：`/ws/task-1` 与 `/ws/task-10`
// 有共同前缀，字符串比较会把后者误判成前者的内部。
func linkEscapes(link, realRoot string) (bool, error) {
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return false, err
	}
	target = filepath.Clean(target)
	if target == realRoot {
		return false, nil
	}
	rel, err := filepath.Rel(realRoot, target)
	if err != nil {
		return true, nil // 不在同一棵子树上（如不同的盘）：视为外部
	}
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

// Aggregate 把一批用量按六个所有者维度分组。键为空的用量归到 "" 桶——
// 调用方没填所有者，不该悄悄消失，但也别冒充成某个真实的所有者。
func Aggregate(usages []Usage) Aggregation {
	buckets := map[string]map[string]*Bucket{}
	for _, d := range ownerDimensions {
		buckets[d.name] = map[string]*Bucket{}
	}
	for _, u := range usages {
		for _, d := range ownerDimensions {
			k := d.key(u.Owner)
			b, ok := buckets[d.name][k]
			if !ok {
				b = &Bucket{Key: k}
				buckets[d.name][k] = b
			}
			b.Bytes += u.Report.TotalBytes
			// 一个成员触顶，整个桶就是下界。
			b.Truncated = b.Truncated || u.Report.Truncated
		}
	}
	agg := Aggregation{By: make(map[string][]Bucket, len(ownerDimensions))}
	for _, d := range ownerDimensions {
		out := make([]Bucket, 0, len(buckets[d.name]))
		for _, b := range buckets[d.name] {
			out = append(out, *b)
		}
		sortBuckets(out)
		agg.By[d.name] = out
	}
	return agg
}

// Fleet 回答「某个集群的用量」：总数 + 五个关联维度。有任何一个成员的扫描
// 触顶，整体就标 Truncated——一个不完整的总数仍然是不完整的，哪怕别的成员
// 都完整。
func (a Aggregation) Fleet(fleetID string) (FleetView, bool) {
	var found *Bucket
	for i := range a.By["fleet"] {
		if a.By["fleet"][i].Key == fleetID {
			found = &a.By["fleet"][i]
			break
		}
	}
	if found == nil {
		return FleetView{}, false
	}
	view := FleetView{FleetID: fleetID, TotalBytes: found.Bytes, Truncated: found.Truncated, By: map[string][]Bucket{}}
	for _, d := range ownerDimensions {
		if d.name == "fleet" {
			continue
		}
		view.By[d.name] = a.By[d.name]
	}
	return view, true
}

// String 让触顶的报告在日志里一眼能看出来。
func (r Report) String() string {
	return fmt.Sprintf("workspace usage: %d bytes in %d files (%d external link(s))%s",
		r.TotalBytes, r.Files, r.ExternalLinks, map[bool]string{true: " [TRUNCATED: lower bound]", false: ""}[r.Truncated])
}

func sortBuckets(b []Bucket) {
	// 字节数降序，同量按 key 升序：最大的排最前，读的人先看到要紧的。
	sort.Slice(b, func(i, j int) bool {
		if b[i].Bytes != b[j].Bytes {
			return b[i].Bytes > b[j].Bytes
		}
		return b[i].Key < b[j].Key
	})
}
