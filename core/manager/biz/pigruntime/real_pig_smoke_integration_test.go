//go:build integration

package pigruntime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// upstreamHTTPReject 匹配 PiG errorMessage 里上游拒绝的形状：
// `anthropic: HTTP 401: …` / `anthropic: HTTP 403: …`。
var upstreamHTTPReject = regexp.MustCompile(`HTTP 4[0-9]{2}:`)

// pigModulePath 是本仓库依赖的 PiG 模块。源码目录不写死：问 go 工具链
// （go list -m），它给的是**当前环境**里这个依赖的缓存目录，版本自动跟随
// go.mod。写死一个绝对路径的测试只在那台机器上跑得起来，在别处 Skip——
// 一个永远跳过的测试和一个不存在的测试没有区别。
const pigModulePath = "github.com/MichaelKinsy/PiG"

// pigModuleDir 问 go 工具链 PiG 源码在本机的位置。在本包的目录下问：
// core/manager 的 go.mod 里有这个依赖，所以不需要假定哪个模块「拥有」它。
func pigModuleDir(t *testing.T, goBin string) string {
	t.Helper()
	cmd := exec.Command(goBin, "list", "-m", "-f", "{{.Dir}}", pigModulePath)
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("go list -m %s: %v\n%s", pigModulePath, err, out)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" || dir == "N/A" {
		t.Skipf("PiG source is not in the module cache on this machine (go list said %q); run go mod download first", dir)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("PiG source not readable: %v", err)
	}
	return dir
}

// buildRealPiG 从模块缓存里的 PiG v0.4.0 源码 go build 出真二进制。
//
// 这是切片 A.6 的核心前提：驱动此前只对 fake 验证过，fake 复刻的是驱动
// 的期望而不是 PiG 的协议；只有真二进制跑出来的事件流才算「驱动能驱动
// PiG」的证据。构建要拉 Go 工具链和依赖，需要网络（HTTPS_PROXY），并且
// 产物是几十 MB——所以整个测试在 integration 标签后面，产物放 t.TempDir。
func buildRealPiG(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain not found: %v", err)
	}
	pigSourceDir := pigModuleDir(t, goBin)
	work := t.TempDir()
	src := filepath.Join(work, "src")
	// cp -R 保留符号链接与权限位，比手写 filepath.WalkCopy 更接近原树。
	if out, err := exec.Command("cp", "-R", pigSourceDir+"/.", src).CombinedOutput(); err != nil {
		t.Fatalf("copy PiG source: %v\n%s", err, out)
	}
	if out, err := exec.Command("chmod", "-R", "u+w", src).CombinedOutput(); err != nil {
		t.Fatalf("chmod PiG source: %v\n%s", err, out)
	}
	binary := filepath.Join(work, "pig")
	cmd := exec.Command(goBin, "build", "-o", binary, "./cmd/pig")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	// 代理走 HTTPS_PROXY（构建要下载工具链与依赖）；测试进程继承了就够。
	buildOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build PiG: %v\n%s", err, buildOut)
	}
	return binary
}

// TestRealPiGSmokeTurnAuthError 是切片 A.6 的完成标准：用 go build 出的
// 真 PiG v0.4.0 跑通「启动 → get_state 探针 → prompt → 一轮 → 终态」，
// 断言驱动从真 PiG 的输出里合成了 registered、至少一个 heartbeat 或
// progress、以及 failed 终态——因为没有真 key，stopReason 是 error，
// 且 errorMessage 带上游拒绝的 HTTP 状态码。
//
// 状态码不钉死 401：2026-12-22 两次实测，同一把假 key 经不同网络出口，
// Anthropic 一次回 `HTTP 401: authentication_error: invalid x-api-key`，
// 一次回 `HTTP 403: forbidden: Request not allowed`。两者对驱动是同一条
// 路径（turn_end(stopReason=error) → failed，errorMessage 原样进
// FailureReason）；钉死一个数字只会让测试在换代理时假失败。断言的是
// 「PiG 的 errorMessage 进了 FailureReason 且带一个 HTTP 4xx/5xx」。
//
// 前置：HTTPS_PROXY 指向能拉 Go 模块的代理（如 socks5://127.0.0.1:7890）。
// 运行：
//
//	cd core/manager && HTTPS_PROXY=socks5://127.0.0.1:7890 \
//	  go test -tags=integration -count=1 -run TestRealPiGSmokeTurnAuthError ./biz/pigruntime/ -v
func TestRealPiGSmokeTurnAuthError(t *testing.T) {
	if os.Getenv("HTTPS_PROXY") == "" && os.Getenv("https_proxy") == "" {
		t.Skip("HTTPS_PROXY not set: building PiG needs to download a toolchain and modules")
	}
	binary := buildRealPiG(t)
	// 真 PiG 要 HOME（建配置与会话）和 ANTHROPIC_API_KEY（否则 prompt 准入
	// 直接拒绝、拿不到 401 的 turn_end）才能跑；驱动的沙箱立场是「子进程
	// 只拿 PIG_*」，不继承宿主 env。两者不矛盾：把真 PiG 包进一层 /bin/sh
	// 启动器，由启动器设这两个环境变量再 exec 真 PiG。「固定工件」钉的是
	// 启动器（摘要钉它），与生产里「工件 = PiG 二进制」只差一层壳；壳只加
	// 测试需要的环境，不改驱动传给它的任何参数与 PIG_* 事实。
	home := t.TempDir()
	launcher := filepath.Join(t.TempDir(), "pig-launcher")
	script := "#!/bin/sh\n" +
		"export HOME=" + home + "\n" +
		"export ANTHROPIC_API_KEY=sk-ant-fake-key-for-opskeeper-smoke\n" +
		"exec " + binary + " \"$@\"\n"
	if err := os.WriteFile(launcher, []byte(script), 0o755); err != nil {
		t.Fatalf("write launcher: %v", err)
	}
	digest, err := HashArtifact(launcher)
	if err != nil {
		t.Fatalf("HashArtifact(launcher) error = %v", err)
	}

	config := Config{
		Enabled:             true,
		Mode:                ModeExecutable,
		PinnedArtifact:      launcher,
		ArtifactDigest:      digest,
		HeartbeatWindow:     30,
		LaunchTimeoutMS:     30_000,
		HeartbeatIntervalMS: 500,
		// --no-session：不往 HOME 写会话文件；测试只要事件流。
		LaunchArguments: []string{"--no-session"},
	}
	release := validRelease()
	release.ArtifactDigest = digest
	release.Sandbox = SandboxProfile{
		NoAmbientDiscovery:  true,
		NoProviderOverride:  true,
		NoHostWrite:         true,
		NoDirectCredential:  true,
		ReadOnly:            true,
		AllowedNetworkHosts: []string{"api.anthropic.com"},
	}
	descriptor := RuntimeDescriptor{
		RuntimeID:        "pig-real-smoke",
		Kind:             RuntimeKindPiG,
		Version:          "v0.4.0",
		ReleaseDigest:    digest,
		CapabilityDigest: ComputeCapabilityDigest(release.Manifest),
		MaxConcurrency:   1,
		SandboxProfile:   release.Sandbox,
	}
	driver, err := NewProcessDriver(config, descriptor)
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })

	request := LaunchRequest{
		Semantics: FromChatRuntimeSemantics(
			"tenant-smoke", "incident-smoke", "investigator", "conversation-smoke", "task-smoke", true,
		),
		Execution: ExecutionSnapshot{
			RuntimeID:        descriptor.RuntimeID,
			Release:          release,
			CapabilityDigest: descriptor.CapabilityDigest,
			PinnedArtifact:   launcher,
		},
		Prompt:          "say hi",
		Deadline:        time.Now().Add(60 * time.Second),
		MaxEvents:       256,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: 30 * time.Second,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	events, err := driver.Launch(ctx, request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}

	var received []LifecycleEvent
	deadline := time.After(90 * time.Second)
loop:
	for {
		select {
		case event, ok := <-events:
			if !ok {
				break loop
			}
			received = append(received, event)
			if event.Type.Terminal() {
				break loop
			}
		case <-deadline:
			t.Fatalf("no terminal within 90s; received %d events: %s", len(received), summarize(received))
		}
	}
	if len(received) == 0 {
		t.Fatal("driver produced no events from real PiG")
	}

	// 终态：failed，FailureReason 带 PiG 的 errorMessage，且 errorMessage 里
	// 有上游拒绝的 HTTP 状态码（401 / 403 都见过，见函数注释）。
	last := received[len(received)-1]
	if last.Type != LifecycleEventFailed || last.Terminal == nil || last.Terminal.State != TerminalFailed {
		t.Fatalf("terminal = %+v, want failed; stream: %s", last, summarize(received))
	}
	if !upstreamHTTPReject.MatchString(last.Terminal.FailureReason) {
		t.Fatalf("FailureReason = %q, want PiG's HTTP-reject errorMessage; stream: %s",
			last.Terminal.FailureReason, summarize(received))
	}
	// 注册由 get_state 探针响应合成。真 PiG 从启动到能应答要一两秒
	// （加载模型目录、系统提示词），这期间驱动按间隔合成心跳——所以
	// registered 是**第一个非心跳事件**，而不是第一个事件：进程活着
	// 但还没就绪的那段，心跳是唯一诚实的观察。
	var firstNonHeartbeat *LifecycleEvent
	for i := range received {
		if received[i].Type != LifecycleEventHeartbeat {
			firstNonHeartbeat = &received[i]
			break
		}
	}
	if firstNonHeartbeat == nil || firstNonHeartbeat.Type != LifecycleEventRegistered {
		t.Fatalf("first non-heartbeat event = %+v, want registered; stream: %s", firstNonHeartbeat, summarize(received))
	}
	// 至少一个 heartbeat 或 progress。
	var heartbeats, progress int
	for _, event := range received {
		switch event.Type {
		case LifecycleEventHeartbeat:
			heartbeats++
		case LifecycleEventProgress:
			progress++
		}
	}
	if heartbeats+progress == 0 {
		t.Fatalf("no heartbeat or progress from real PiG; stream: %s", summarize(received))
	}
	t.Logf("real PiG v0.4.0: %d events (%d heartbeat, %d progress), terminal=%s reason=%q",
		len(received), heartbeats, progress, last.Terminal.State, last.Terminal.FailureReason)
}

// summarize 把事件流压成一行，失败信息里用。
func summarize(events []LifecycleEvent) string {
	parts := make([]string, 0, len(events))
	for _, event := range events {
		part := fmt.Sprintf("%s", event.Type)
		if event.Detail != "" {
			part += "(" + truncate(event.Detail, 60) + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " → ")
}

func truncate(text string, max int) string {
	if len(text) <= max {
		return text
	}
	return text[:max] + "…"
}
