package pigruntime

import (
	"errors"
	"strings"
	"testing"
)

func validConfig() Config {
	return Config{
		Enabled:         true,
		Mode:            ModeExecutable,
		PinnedArtifact:  "/opt/opskeeper/pig-1.2.3",
		ArtifactDigest:  testDigest,
		HeartbeatWindow: 5,
		LaunchTimeoutMS: 1000,
	}
}

// TestConfigDisabledByDefault 固定 PiG 必须 opt-in。
func TestConfigDisabledByDefault(t *testing.T) {
	var config Config
	if !errors.Is(config.Validate(), ErrDisabled) {
		t.Fatalf("Validate() = %v, want ErrDisabled", config.Validate())
	}
}

// TestConfigRequiresPinnedClosedSandbox 逐项证明首切片禁用项会让配置失败。
func TestConfigRequiresPinnedClosedSandbox(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid Validate() = %v", err)
	}
	for name, mutate := range map[string]func(*Config){
		"ambient discovery": func(c *Config) { c.AmbientDiscovery = true },
		"provider override": func(c *Config) { c.ProviderOverride = true },
		"host write":        func(c *Config) { c.HostWrite = true },
		"direct credential": func(c *Config) { c.DirectCredential = true },
		"unpinned artifact": func(c *Config) { c.PinnedArtifact = "" },
		"mutable digest":    func(c *Config) { c.ArtifactDigest = "latest" },
		"invalid heartbeat": func(c *Config) { c.HeartbeatWindow = 0 },
		"invalid timeout":   func(c *Config) { c.LaunchTimeoutMS = 0 },
		"invalid mode":      func(c *Config) { c.Mode = Mode("ambient") },
	} {
		t.Run(name, func(t *testing.T) {
			config := validConfig()
			mutate(&config)
			if !errors.Is(config.Validate(), ErrInvalidContract) {
				t.Fatalf("Validate() = %v, want ErrInvalidContract", config.Validate())
			}
		})
	}
}

// ---- 6.3 诊断面：校验错误要指名哪一项错了 ----
//
// ErrInvalidContract 此前对全部违规无差别：Mode 错、digest 畸形、
// 心跳窗口非正、沙箱四禁任一被开——操作员看到的都是同一句话，只能
// 逐项猜。启动失败的诊断价值在于「下一个动作是什么」，一句无差别的
// 「invalid」给不出任何动作。

func TestValidateNamesTheFieldThatFailed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		wantIn string
	}{
		{"disabled", func(c *Config) { c.Enabled = false }, "enabled"},
		{"mode not in the closed set", func(c *Config) { c.Mode = Mode("container") }, "mode"},
		{"artifact path empty", func(c *Config) { c.PinnedArtifact = "" }, "pinned artifact"},
		{"digest not hex sha256", func(c *Config) { c.ArtifactDigest = "sha256:xyz" }, "artifact digest"},
		{"heartbeat window non-positive", func(c *Config) { c.HeartbeatWindow = 0 }, "heartbeat window"},
		{"launch timeout non-positive", func(c *Config) { c.LaunchTimeoutMS = -1 }, "launch timeout"},
		{"ambient discovery on", func(c *Config) { c.AmbientDiscovery = true }, "ambient discovery"},
		{"provider override on", func(c *Config) { c.ProviderOverride = true }, "provider override"},
		{"host write on", func(c *Config) { c.HostWrite = true }, "host write"},
		{"direct credential on", func(c *Config) { c.DirectCredential = true }, "direct credential"},
		{"heartbeat interval negative", func(c *Config) { c.HeartbeatIntervalMS = -1 }, "heartbeat interval"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig()
			tc.mutate(&c)
			err := c.Validate()
			if err == nil {
				t.Fatalf("%s: 配置违规却通过了校验", tc.name)
			}
			if !errors.Is(err, ErrInvalidContract) && !errors.Is(err, ErrDisabled) {
				t.Fatalf("%s: err = %v, want ErrInvalidContract/ErrDisabled 包裹", tc.name, err)
			}
			if !strings.Contains(err.Error(), tc.wantIn) {
				t.Errorf("%s: 错误 %q 没有指名 %q——操作员只能逐项猜", tc.name, err.Error(), tc.wantIn)
			}
		})
	}
}

// 合法配置的多种形态都过（避免诊断改严把合法形态误拒）。
func TestValidateAcceptsTheLegalShapes(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("canonical legal config rejected: %v", err)
	}
	c := validConfig()
	c.HeartbeatIntervalMS = 0 // 0 = 默认值，合法
	if err := c.Validate(); err != nil {
		t.Fatalf("default heartbeat interval rejected: %v", err)
	}
	c = validConfig()
	c.Mode = ModePiglet
	c.HeartbeatIntervalMS = 250
	if err := c.Validate(); err != nil {
		t.Fatalf("piglet mode rejected: %v", err)
	}
}
