// about_version.go —「关于」页的版本信息源（feat/about-version）。
//
// 唯一权威来源是二进制内嵌的 RELEASE_VERSION.json：它描述构建时实际
// 绑定的发布源码，而不是二进制构建时 checkout 的 Git HEAD。Docker
// builder 可以在临时源码快照上构建，构建分支/当前 HEAD 与最终运行二进制
// 的来源不一定相同；把它们 -ldflags 注入再显示，会把「构建机器在哪个
// checkout」误报成「运行的软件版本」。manifest 的 backend_commit / tag
// 才是发布流水线签过、可复核的来源事实。
//
// 文件缺失/损坏或是 dev 直跑（占位 `{}`）时，HasRelease=false，页面如实
// 显示「开发构建 / 未绑定发布元数据」，不猜版本、不与当前 main 比漂移。
package main

import (
	_ "embed"
	"encoding/json"
)

// version 在 main.go 定义，由既有 /v1/version 契约与 VERSION ldflags 共用。
// 「关于」页的发布来源另只读 RELEASE_VERSION.json，不拿这个构建标签推断 commit。

//go:embed release_version.json
var releaseVersionJSON []byte

// releaseMeta 是 RELEASE_VERSION.json 中「关于」页要展示的子集。
type releaseMeta struct {
	ReleaseDate           string `json:"release_date"`
	Version               string `json:"version"`
	ReleaseTag            string `json:"release_tag"`
	BackendCommit         string `json:"backend_commit"`
	ReleaseBranchHead     string `json:"release_branch_head_at_signing"`
	WebHash               string `json:"web_hash"`
	WebHashKind           string `json:"web_hash_kind"`
	TeamharnessVersion    string `json:"teamharness_version"`
	TeamharnessSourceTree string `json:"teamharness_source_tree"`
}

// aboutVersion 是 /v1/about 的响应形状（前端 api/about.ts 逐字段对应）。
type aboutVersion struct {
	ManagerVersion string       `json:"manager_version"`
	HasRelease     bool         `json:"has_release"`
	Release        *releaseView `json:"release,omitempty"`
}

// releaseView 是随运行二进制绑定的发布记录（不是构建主机的 Git 状态）。
type releaseView struct {
	Version               string `json:"version"`
	ReleaseTag            string `json:"release_tag"`
	BackendCommit         string `json:"backend_commit"`
	ReleaseBranchHead     string `json:"release_branch_head_at_signing"`
	ReleaseDate           string `json:"release_date"`
	WebHash               string `json:"web_hash"`
	WebHashKind           string `json:"web_hash_kind"`
	TeamharnessVersion    string `json:"teamharness_version"`
	TeamharnessSourceTree string `json:"teamharness_source_tree"`
	CommitURL             string `json:"commit_url"`
	TagURL                string `json:"tag_url,omitempty"`
}

func parseReleaseMetadata(raw []byte) (releaseMeta, bool) {
	var m releaseMeta
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return releaseMeta{}, false
	}
	// `{}` 是仓库占位（dev build 必须能 go:embed），不是发布元数据。
	if m.Version == "" || m.BackendCommit == "" {
		return releaseMeta{}, false
	}
	return m, true
}

func githubCommitURL(hash string) string {
	if hash == "" {
		return ""
	}
	return "https://github.com/vincent-wuhan/opskeeper/commit/" + hash
}

func githubTagURL(tag string) string {
	if tag == "" {
		return ""
	}
	return "https://github.com/vincent-wuhan/opskeeper/releases/tag/" + tag
}

// aboutPayload 组装 /v1/about。纯函数，测试直接调；release 身份只从
// embed 读，不从运行进程的当前目录、环境或 main branch 猜。
func aboutPayload() aboutVersion {
	out := aboutVersion{ManagerVersion: version}
	m, ok := parseReleaseMetadata(releaseVersionJSON)
	if !ok {
		return out
	}
	out.HasRelease = true
	out.Release = &releaseView{
		Version:               m.Version,
		ReleaseTag:            m.ReleaseTag,
		BackendCommit:         m.BackendCommit,
		ReleaseBranchHead:     m.ReleaseBranchHead,
		ReleaseDate:           m.ReleaseDate,
		WebHash:               m.WebHash,
		WebHashKind:           m.WebHashKind,
		TeamharnessVersion:    m.TeamharnessVersion,
		TeamharnessSourceTree: m.TeamharnessSourceTree,
		CommitURL:             githubCommitURL(m.BackendCommit),
		TagURL:                githubTagURL(m.ReleaseTag),
	}
	return out
}
