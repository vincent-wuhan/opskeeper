package sanitize

import (
	"errors"
	"strings"
	"testing"
)

// sanitize 是任务结果、日志、证据、遥测与 UI 之前的集中式凭据脱敏
// （runtime-management-gap 任务 4.5）。design.md「Credential model」：
//
//	Errors and output pass a sanitizer before entering evidence, telemetry,
//	logs, or UI.
//
// 它按**形状**抹，不按字段名——这是它与 dataguard.Redact 的分工。worker 的
// 输出、错误信息、日志是自由文本，一个密钥可能出现在任何位置，没有字段名
// 可依据；dataguard 管的是「知道这是 password 字段所以抹掉」。
//
// 认什么形状，以 scripts/audit_open_source.py 为准：那是仓库对「什么算
// 凭据」的权威定义，开源审计用它守仓库。两处各写一套迟早漂移——
// TestPatternsAgreeWithTheOpenSourceGate 把它们钉在一起。

// decoy 是测试用的凭据样本。它们是 var 而不是 const：有的要拼接。
// 用到的每个样本要么已在 scripts/audit_open_source.py 的 DECOY_CREDENTIALS
// 里按精确匹配登记（GitHub token 那个），要么在本次一并登记——脱敏测试
// 必须含有它要脱掉的东西。
var (
	decoyOpenAI  = "sk-decoy-sanitizer-must-not-reach-evidence"
	decoyGitHub  = "ghp_AAAABBBBCCCCDDDDEEEEFFFF"   // 仓库已登记的诱饵，原样复用
	decoyAWS     = "AKIA" + strings.Repeat("Q", 16) // 占位字母，不是密钥
	decoyURLCred = "postgres://opskeeper:" + strings.Repeat("x", 24) + "@db.example.test/app"
	// 私钥块：这里只有首尾标记行，中间没有密钥材料——脱敏测的是「整块
	// 被抹掉」，不需要也绝不放一段真的私钥。
	decoyPEMFirst = "-----BEGIN RSA PRIVATE KEY-----"
	decoyPEMLast  = "-----END RSA PRIVATE KEY-----"
)

func TestScrubsEachCredentialShapeTheOpenSourceGateKnows(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"OpenAI-style key in an error message", "call failed: 401 for key " + decoyOpenAI + ", retry"},
		{"GitHub token", "git push: " + decoyGitHub + " was rejected"},
		{"AWS access key", "aws: " + decoyAWS + " is not authorized"},
		{"credential-bearing URL", "connecting to " + decoyURLCred + " failed"},
		{"private key block", "loaded key:\n" + decoyPEMFirst + "\nMIIEow...\n" + decoyPEMLast + "\ndone"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, n := Text(c.in)
			if n == 0 {
				t.Fatalf("nothing was scrubbed; output = %q", out)
			}
			for _, secret := range []string{decoyOpenAI, decoyAWS, decoyURLCred, decoyPEMFirst} {
				if strings.Contains(out, secret) {
					t.Errorf("output still contains a credential: %q", secret)
				}
			}
			if strings.Contains(out, strings.Repeat("Q", 16)) || strings.Contains(out, strings.Repeat("x", 24)) {
				t.Errorf("output still contains the secret body of a credential: %q", out)
			}
			if strings.Contains(out, "MIIEow") {
				t.Errorf("the body of a private key block survived: %q", out)
			}
		})
	}
}

func TestKeepsTheWordsAroundTheSecret(t *testing.T) {
	in := "call failed: 401 for key " + decoyOpenAI + ", retry with a valid one"
	out, _ := Text(in)
	// 脱敏不是删除：错误信息里「401」「retry」这些是排障要用的。
	for _, keep := range []string{"call failed: 401 for key", "retry with a valid one"} {
		if !strings.Contains(out, keep) {
			t.Errorf("output lost %q: %q", keep, out)
		}
	}
}

func TestIsIdempotent(t *testing.T) {
	// 一段文本可能经过不止一层（worker 脱敏、再进遥测前脱敏）。第二遍
	// 不能把第一遍的替换标记再改得面目全非。
	once, n1 := Text("key " + decoyOpenAI + " here")
	twice, n2 := Text(once)
	if n1 != 1 || n2 != 0 {
		t.Errorf("first pass scrubbed %d, second pass scrubbed %d; want 1 then 0", n1, n2)
	}
	if once != twice {
		t.Errorf("second pass changed the text:\n first  = %q\n second = %q", once, twice)
	}
}

func TestLeavesOrdinaryTextAlone(t *testing.T) {
	for _, in := range []string{
		"",
		"task completed in 1.2s",
		"disk usage 4500 bytes; 3 files",
		"sk- is just a prefix here",
		"AWS region is cn-north-1 (AKIA is a prefix, nothing follows)",
		"https://example.test/path?q=1",
		"postgres://opskeeper@db.example.test/app", // 无密码的 URL 不是凭据
	} {
		out, n := Text(in)
		if n != 0 || out != in {
			t.Errorf("Text(%q) = (%q, %d); want unchanged with 0 scrubs", in, out, n)
		}
	}
}

func TestScrubsSeveralSecretsAndCountsThem(t *testing.T) {
	in := "keys: " + decoyOpenAI + " and " + decoyAWS
	out, n := Text(in)
	if n != 2 {
		t.Errorf("scrubbed %d, want 2", n)
	}
	if strings.Contains(out, decoyOpenAI) || strings.Contains(out, decoyAWS) {
		t.Errorf("a credential survived: %q", out)
	}
}

func TestStatusReportsWhatHappened(t *testing.T) {
	// SanitizerStatus 的三个值在模型里已经定义，但此前没有流水线能产生
	// Applied。这里钉住状态是怎么从一次脱敏的结果来的。
	if got := StatusOf(0, nil); got != StatusApplied {
		t.Errorf("StatusOf(0, nil) = %q; a pass that ran and found nothing is still applied", got)
	}
	if got := StatusOf(3, nil); got != StatusApplied {
		t.Errorf("StatusOf(3, nil) = %q, want applied", got)
	}
	if got := StatusOf(0, errors.New("boom")); got != StatusFailed {
		t.Errorf("StatusOf(0, err) = %q; a sanitizer that errored is failed, not skipped", got)
	}
}

func TestMapScrubsValuesAndKeysButKeepsStructure(t *testing.T) {
	in := map[string]any{
		"error":  "auth failed for " + decoyOpenAI,
		"count":  3,
		"nested": map[string]any{"url": decoyURLCred},
		decoyAWS: "a key that leaked into a map key",
		"list":   []any{"ok", decoyOpenAI},
	}
	out := ScrubMap(in)
	if s, _ := out["error"].(string); strings.Contains(s, decoyOpenAI) {
		t.Errorf("value survived: %q", s)
	}
	if out["count"] != 3 {
		t.Errorf("a non-string value was altered: count = %v", out["count"])
	}
	nested, _ := out["nested"].(map[string]any)
	if s, _ := nested["url"].(string); strings.Contains(s, strings.Repeat("x", 24)) {
		t.Errorf("nested value survived: %q", s)
	}
	if list, _ := out["list"].([]any); strings.Contains(list[1].(string), decoyOpenAI) || list[0] != "ok" {
		t.Errorf("list = %v; want first kept and second scrubbed", list)
	}
	if _, still := out[decoyAWS]; still {
		t.Errorf("a credential used as a map key survived as a key: %v", out)
	}
	// 不改输入。
	if s, _ := in["error"].(string); !strings.Contains(s, decoyOpenAI) {
		t.Error("ScrubMap modified its input")
	}
}

// 守卫：Go 这份模式与开源审计那份是同一个定义。
func TestPatternsAgreeWithTheOpenSourceGate(t *testing.T) {
	// 每条 Python 模式的正则原文，逐字。改了其中一处而没改另一处，这里会红。
	want := []string{
		`\bghp_[A-Za-z0-9_]{20,}\b`,
		`\bsk-ant-[A-Za-z0-9_-]{20,}\b`,
		`\bsk-[A-Za-z0-9_-]{30,}\b`,
		`\bAKIA[0-9A-Z]{16}\b`,
		`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`,
		`\b(?:https?|postgres|postgresql|mysql|redis|mongodb|amqp)://[^/\s:@"']+:(?!\$\{)[A-Za-z0-9_.~+=-]{16,}@`,
	}
	got := PatternSources()
	if len(got) != len(want) {
		t.Fatalf("PatternSources() has %d pattern(s); the open-source gate has %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("pattern %d = %q\n     gate has  %q", i, got[i], want[i])
		}
	}
}
