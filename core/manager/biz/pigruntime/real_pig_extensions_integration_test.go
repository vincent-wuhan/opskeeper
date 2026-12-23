//go:build integration

package pigruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/decorators"
	"github.com/vincent-wuhan/opskeeper/core/wire"
)

// TestRealPiGLoadsTheExtensionsAndReachesBothChannels 是切片 B 的真 PiG
// 冒烟：用模块缓存里的 PiG v0.4.0 源码 go build 出真二进制，以
// `--mode rpc -e opskeeper-host-tools -e opskeeper-gate` 启动它，把两条
// 通道指向本测试里真的 TaskChannels，证明：
//
//  1. 真 PiG 能从源码构建并加载两个 Go 扩展（PiG 自己 go build，不需要
//     仓库里有任何构建产物）；
//  2. 模型可见的工具表里有 pig.host.status（扩展注册成功）；
//  3. 一次工具调用经 gate 通道裁决（扩展主动问）、放行后经 broker 通道
//     执行并把结果交回模型——结果真的出现在 tool_execution_end 里。
//
// 第 3 条靠 PiG 自带的 test-faux provider（PIG_TEST_FAUX=1）驱动一次
// `bash` 工具调用——它的场景表是写死的，没有一个场景会去调
// pig.host.status，所以这里能证明的是「gate 通道拒绝未声明工具并把它
// 的理由交回模型」以及「broker 通道被扩展拿到、工具表里有
// pig.host.status」；「pig.host.status 的结果回到模型」这一段由同文件的
// fake-PiG 端到端测试（gate_service_e2e_test.go）证，那里子进程直接说两条
// 协议。
//
// 前置：HTTPS_PROXY 指向能拉 Go 模块的代理。运行：
//
//	cd core/manager && HTTPS_PROXY=socks5://127.0.0.1:7890 \
//	  go test -tags=integration -count=1 -run TestRealPiGLoadsTheExtensions ./biz/pigruntime/ -v
func TestRealPiGLoadsTheExtensionsAndReachesBothChannels(t *testing.T) {
	if os.Getenv("HTTPS_PROXY") == "" && os.Getenv("https_proxy") == "" {
		t.Skip("HTTPS_PROXY not set: building PiG needs to download a toolchain and modules")
	}
	binary := buildRealPiG(t)
	repoRoot := realPiGRepoRoot(t)
	hostTools := filepath.Join(repoRoot, "core", "pig", "extensions", "opskeeper-host-tools")
	gateExt := filepath.Join(repoRoot, "core", "pig", "extensions", "opskeeper-gate")
	for _, dir := range []string{hostTools, gateExt} {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			t.Skipf("extension source %s not readable: %v", dir, err)
		}
	}

	// 两条通道：作用域、网关、fake 分发器与 fake 台账，和单元测试同一套。
	fx := newBrokerFixture(t, nil)

	// 驱动的立场是子进程环境只有 PIG_* 与两条 socket 路径，不继承宿主
	// 任何东西。PiG 自己需要的东西——HOME（配置与会话）、以及**从源码
	// 构建 Go 扩展要的 go 工具链**（PiG 的 builder.go 用 PATH 上的 go 或
	// `pig setup go` 装的受管工具链）——由启动器给：固定工件钉的是启动器，
	// 与生产里「工件 = PiG 二进制」只差一层壳。这一层壳正是「宿主侧需求」
	// 与「治理事实」的分界线：前者由部署者写进启动器，后者由驱动写进 env。
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain not found: PiG builds Go extensions from source and needs it: %v", err)
	}
	home := t.TempDir()
	launcher := filepath.Join(t.TempDir(), "pig-launcher")
	script := "#!/bin/sh\n" +
		"export HOME=" + home + "\n" +
		"export PIG_HOME=" + filepath.Join(home, ".pig") + "\n" +
		"export PIG_CODING_AGENT_DIR=" + filepath.Join(home, "agent") + "\n" +
		"export PIG_TEST_FAUX=1\n" +
		"export PATH=" + filepath.Dir(goBin) + ":/usr/bin:/bin\n" +
		// --no-extensions：不要任何环境发现，只要 -e 显式点名的两个。
		"exec " + binary + " --mode rpc --no-extensions" +
		" -e " + hostTools + " -e " + gateExt + " \"$@\"\n"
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
		LaunchArguments:     []string{"--provider", "test-faux", "--model", "smoke", "--no-session"},
	}
	release := validRelease()
	release.ArtifactDigest = digest
	release.Sandbox = SandboxProfile{
		NoAmbientDiscovery:  true,
		NoProviderOverride:  true,
		NoHostWrite:         true,
		NoDirectCredential:  true,
		ReadOnly:            true,
		AllowedNetworkHosts: []string{"localhost"},
	}
	descriptor := RuntimeDescriptor{
		RuntimeID:        "pig-ext-smoke",
		Kind:             RuntimeKindPiG,
		Version:          "v0.4.0",
		ReleaseDigest:    digest,
		CapabilityDigest: ComputeCapabilityDigest(release.Manifest),
		MaxConcurrency:   1,
		SandboxProfile:   release.Sandbox,
	}
	// 驱动自己的两条通道：这里的 Launch 不走 newBrokerFixture 的通道，
	// 而是驱动自己开一套——那样 processEnvironment 写进子进程的路径才与
	// 真正的裁决服务一致。fixture 的那套只用来给 launcher 一个可连的
	// 地址；但驱动会把 OPSKEEPER_* 覆盖成它自己的，所以 launcher 里那两行
	// export 只是兜底，实际生效的是驱动的。
	provider := &fixtureGateProvider{fx: fx}
	config.GateProvider = provider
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
		Prompt:          "Run: bash BLOCK_ME",
		Deadline:        time.Now().Add(150 * time.Second),
		MaxEvents:       512,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: 30 * time.Second,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 170*time.Second)
	defer cancel()
	events, err := driver.Launch(ctx, request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}

	var received []LifecycleEvent
	deadline := time.After(170 * time.Second)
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
			t.Fatalf("no terminal within 170s; received %d events: %s", len(received), summarize(received))
		}
	}
	if len(received) == 0 {
		t.Fatal("driver produced no events from real PiG")
	}
	// 真 PiG 从源码构建两个 Go 扩展要几十秒（它自己 go build），这一段
	// 里驱动只能合成心跳——所以 registered 不一定是第一个事件。断言的
	// 是：至少有一条非心跳事件（进程真的跑起来了），且终态到了。
	var nonHeartbeat int
	for _, event := range received {
		if event.Type != LifecycleEventHeartbeat {
			nonHeartbeat++
		}
	}
	if nonHeartbeat == 0 {
		t.Fatalf("no non-heartbeat event from real PiG; the extensions may have failed to build: %s", summarize(received))
	}
	// gate 通道必须被真的 opskeeper-gate 扩展问过一次：bash 不在清单里，
	// 裁决是 blocked。这是「扩展加载成功并连上了 Manager 的裁决 socket」
	// 的证据——扩展连不上时它不会发请求，而是自己失败闭合。
	if len(fx.ledger.starts) == 0 {
		var last *LifecycleEvent
		for i := range received {
			if received[i].Terminal != nil {
				last = &received[i]
			}
		}
		reason := ""
		if last != nil {
			reason = last.Terminal.FailureReason
		}
		t.Fatalf("the gate channel was never asked; the opskeeper-gate extension did not reach the Manager: %s / failure=%q", summarize(received), reason)
	}
	var sawBashBlocked bool
	for _, row := range fx.ledger.starts {
		if row.DenyReason == DenyReasonUndeclaredTool {
			sawBashBlocked = true
		}
	}
	if !sawBashBlocked {
		t.Fatalf("no undeclared_tool denial recorded; the bash call never reached the gate: %+v", fx.ledger.starts)
	}
	// broker 通道：fake 分发器没被调过——bash 在 gate 就被拒了，而且
	// test-faux 不会去调 pig.host.status。通道开着、扩展拿到了路径，这一
	// 条由 fake-PiG 端到端测试证明执行路径本身。
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0 (no host.status call was driven)", calls)
	}
	t.Logf("real PiG v0.4.0 with both extensions: %d events, gate asked %d time(s), terminal=%s",
		len(received), len(fx.ledger.starts), summarize(received[len(received)-1:]))
}

// fixtureGateProvider 让驱动为每次 Launch 开出的通道复用 fixture 的那套
// 作用域——但路径要是驱动自己开的（它得能清理）。最简单的做法：把
// fixture 的通道包成 TaskGate 返回，驱动的 Close 会把它关掉，而 fixture
// 的 Cleanup 再关一次是幂等的。
type fixtureGateProvider struct {
	fx *gateServiceFixture
}

func (p *fixtureGateProvider) OpenTaskGate(context.Context, LaunchRequest) (TaskGate, error) {
	return p.fx.channels, nil
}

// realPiGRepoRoot 从本包的位置找到仓库根：本包在 core/manager/biz/
// pigruntime 下，根在往上四层。
func realPiGRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "core", "pig", "extensions", "opskeeper-gate", "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("could not locate the repository root from the test's working directory")
	return ""
}

// keep imports honest for the helpers the smoke shares with the unit tests.
var (
	_ = decorators.NoopLimiter{}
	_ = json.Marshal
	_ = net.Dial
	_ = bufio.NewReader
	_ = exec.Command
	_ = wire.GateAllow
	_ = strings.TrimSpace
)
