package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const releaseFixture = `{
  "version":"2026.11.2",
  "release_tag":"v2026.11.2",
  "backend_commit":"c1978e01b2df9d778d5b5ece3a836433354ae8d2",
  "release_branch_head_at_signing":"c1978e01b2df9d778d5b5ece3a836433354ae8d2",
  "release_date":"2026-11-30",
  "web_hash":"1ef14c2f351ed44315a8e929df60228e42367a8c",
  "web_hash_kind":"git-tree",
  "teamharness_version":"1.0.75",
  "teamharness_source_tree":"4ce3e682ccc27af7a3cd2ff05dbe7246a449b12b"
}`

func TestParseReleaseMetadataNeedsBoundSource(t *testing.T) {
	for _, raw := range []string{"", "{}", `{"version":"2026.11.2"}`, "not-json"} {
		if _, ok := parseReleaseMetadata([]byte(raw)); ok {
			t.Errorf("parseReleaseMetadata(%q) = ok, want no release identity", raw)
		}
	}
	if _, ok := parseReleaseMetadata([]byte(releaseFixture)); !ok {
		t.Fatal("valid release manifest was not recognized")
	}
}

func TestAboutPayloadUsesEmbeddedReleaseNotBuildCheckout(t *testing.T) {
	// 运行 checkout（版本变量）和随二进制嵌入的发布来源是两件事。
	// 尤其 Docker builder 可从临时快照构建：显示 -ldflags 的 HEAD
	// 会把构建位置冒充成二进制版本。aboutPayload 只暴露 manifest 的
	// backend_commit / release_tag；不提供 git_branch / build_time。
	oldVersion, oldMeta := version, releaseVersionJSON
	t.Cleanup(func() { version, releaseVersionJSON = oldVersion, oldMeta })
	version = "dev-checkout-newer"
	releaseVersionJSON = []byte(releaseFixture)

	got := aboutPayload()
	if !got.HasRelease || got.Release == nil {
		t.Fatal("embedded release metadata was not exposed")
	}
	if got.ManagerVersion != "dev-checkout-newer" {
		t.Errorf("manager version = %q", got.ManagerVersion)
	}
	if got.Release.BackendCommit != "c1978e01b2df9d778d5b5ece3a836433354ae8d2" {
		t.Errorf("backend commit = %q, want the commit recorded in RELEASE_VERSION.json", got.Release.BackendCommit)
	}
	if got.Release.ReleaseTag != "v2026.11.2" || got.Release.ReleaseBranchHead != got.Release.BackendCommit {
		t.Errorf("release identity = tag %q branch head %q", got.Release.ReleaseTag, got.Release.ReleaseBranchHead)
	}
	if got.Release.CommitURL != githubCommitURL(got.Release.BackendCommit) || got.Release.TagURL != githubTagURL(got.Release.ReleaseTag) {
		t.Errorf("release links do not target the embedded release identity: %+v", got.Release)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"git_branch", "build_time", "same_commit", "current_commit"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Errorf("payload exposes build-checkout field %q: %s", forbidden, encoded)
		}
	}
}

func TestAboutPayloadTreatsThePlaceholderAsDevBuild(t *testing.T) {
	oldVersion, oldMeta := version, releaseVersionJSON
	t.Cleanup(func() { version, releaseVersionJSON = oldVersion, oldMeta })
	version = "vdev"
	releaseVersionJSON = []byte(`{}`) // repository placeholder, not a release

	got := aboutPayload()
	if got.ManagerVersion != "vdev" {
		t.Errorf("manager_version = %q", got.ManagerVersion)
	}
	if got.HasRelease || got.Release != nil {
		t.Errorf("placeholder was presented as a release: %+v", got)
	}
}

func TestGithubURLs(t *testing.T) {
	if githubCommitURL("") != "" {
		t.Error("empty commit must not produce a URL")
	}
	if got := githubCommitURL("ba3e5b551234"); got != "https://github.com/vincent-wuhan/opskeeper/commit/ba3e5b551234" {
		t.Errorf("commit URL = %q", got)
	}
	if got := githubTagURL("v2026.11.2"); got != "https://github.com/vincent-wuhan/opskeeper/releases/tag/v2026.11.2" {
		t.Errorf("tag URL = %q", got)
	}
	if githubTagURL("") != "" {
		t.Error("empty tag must not produce a URL")
	}
}
