package pigruntime

import (
	"errors"
	"fmt"
	"time"
)

// Mode 表示固定工件形态：PiG 可执行文件或 Piglet 包。
type Mode string

const (
	ModeExecutable Mode = "executable"
	ModePiglet     Mode = "piglet"
)

// Config 是 PiG 运行时的显式启用配置。默认关闭；启用时必须固定工件，
// 且环境发现、Provider 覆盖、宿主写入与直连凭据全部禁用。
type Config struct {
	Enabled          bool
	Mode             Mode
	PinnedArtifact   string
	ArtifactDigest   string
	HeartbeatWindow  int
	LaunchTimeoutMS  int
	AmbientDiscovery bool
	ProviderOverride bool
	HostWrite        bool
	DirectCredential bool
	LaunchArguments  []string
	// HeartbeatIntervalMS 是驱动合成心跳的间隔。真 PiG 不发
	// heartbeat，下游的健康判定（lifecycle_sink 的 LastHeartbeatAt、
	// Health 的超期判断）需要一条按时间推进的心跳，所以驱动在进程
	// 存活时按此间隔合成。默认 5000：远小于 HeartbeatWindow 的生产值
	// 30s，一次丢帧不会被判超期；又远大于一行 JSONL 的处理耗时，
	// 不会在事件密集时刷屏——事件到达本身也会刷新心跳，定时器只
	// 负责「进程活着但沉默」的那段（模型思考、工具执行中）。0 表示
	// 取默认值；负数拒绝。
	HeartbeatIntervalMS int

	// GateProvider 是任务裁决服务的开缝（切片 B）。非 nil 时，Launch 为
	// 这次执行开一个只属于它的 unix socket，并把路径写进子进程环境的
	// wire.GateSocketEnv；进程结束时 socket 被清理。
	//
	// nil 时子进程拿不到门路径。这不是「放行」：opskeeper-gate 在没有
	// socket 时拒绝一切调用（失败闭合），所以缺网关表现为拒绝，不是
	// 静默放行。生产装配总是提供它。
	GateProvider TaskGateProvider
}

// DefaultHeartbeatIntervalMS 是 HeartbeatIntervalMS 为 0 时的取值。
// 理由见字段注释。
const DefaultHeartbeatIntervalMS = 5000

// ErrDisabled 表示 PiG 未显式启用。
var ErrDisabled = errors.New("pigruntime: runtime is not enabled")

// Validate 校验配置必须 opt-in、固定版本并满足首切片沙箱约束。
// Validate 校验配置必须 opt-in、固定版本并满足首切片沙箱约束。
//
// 逐项报错（6.3 诊断面）：ErrInvalidContract 之前对全部违规无差别，
// 操作员只能逐项猜是哪一条。现在每一违规单独一条错误文本，指名失败
// 的字段与期望——启动失败的诊断价值在于「下一个动作是什么」。
// 多项违规全部报出（errors.Join），不是只报第一条：修一项重启又撞
// 下一项，是配置排障里最浪费的一轮。
func (c Config) Validate() error {
	if !c.Enabled {
		return ErrDisabled
	}
	var bad []error
	if !c.Mode.Valid() {
		bad = append(bad, fmt.Errorf("pig runtime: mode %q not in the closed set (executable/piglet)", string(c.Mode)))
	}
	if c.PinnedArtifact == "" {
		bad = append(bad, fmt.Errorf("pig runtime: pinned artifact is empty — set OPSKEEPER_PIG_RUNTIME_ARTIFACT"))
	}
	if !IsDigest(c.ArtifactDigest) {
		bad = append(bad, fmt.Errorf("pig runtime: artifact digest %q is not a 64-hex sha256", c.ArtifactDigest))
	}
	if c.HeartbeatWindow <= 0 {
		bad = append(bad, fmt.Errorf("pig runtime: heartbeat window %d is not positive", c.HeartbeatWindow))
	}
	if c.LaunchTimeoutMS <= 0 {
		bad = append(bad, fmt.Errorf("pig runtime: launch timeout %d ms is not positive", c.LaunchTimeoutMS))
	}
	if c.HeartbeatIntervalMS < 0 {
		bad = append(bad, fmt.Errorf("pig runtime: heartbeat interval %d ms is negative (0 = default)", c.HeartbeatIntervalMS))
	}
	// 沙箱四禁（2.4）逐项报：操作员需要知道是哪一项被打开了。
	for _, ban := range []struct {
		on   bool
		name string
		desc string
	}{
		{c.AmbientDiscovery, "ambient discovery", "the subprocess must not discover ambient resources"},
		{c.ProviderOverride, "provider override", "the subprocess must not override the provider config"},
		{c.HostWrite, "host write", "the subprocess must not write the host"},
		{c.DirectCredential, "direct credential", "the subprocess must not hold direct credentials"},
	} {
		if ban.on {
			bad = append(bad, fmt.Errorf("pig runtime: %s is enabled — %s", ban.name, ban.desc))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %d configuration violation(s): %w", ErrInvalidContract, len(bad), errors.Join(bad...))
}

// heartbeatInterval 返回合成心跳的间隔，0 取默认值。
func (c Config) heartbeatInterval() time.Duration {
	if c.HeartbeatIntervalMS == 0 {
		return DefaultHeartbeatIntervalMS * time.Millisecond
	}
	return time.Duration(c.HeartbeatIntervalMS) * time.Millisecond
}

// Valid 判断工件形态是否在闭集内。
func (m Mode) Valid() bool {
	return m == ModeExecutable || m == ModePiglet
}
