// Package sanitize 在任务结果、日志、证据、遥测与 UI 之前抹掉凭据
// （runtime-management-gap 任务 4.5）。
//
// 它是 worker 与持久化之间那道「脱敏流水线」。在此之前，任务结果模型里的
// SanitizerStatus 闸门是实的——持久化层拒绝没有脱敏裁决的终态——但门后
// 没有东西：生产代码里每一处填的都是 Skipped，Applied 这个值没有任何代码
// 用过，因为没有流水线可以「已执行」。这个包就是那条流水线。
//
// 它按**形状**抹，不按字段名。这是它与 dataguard.Redact 的分工：worker 的
// 输出、错误信息、日志是自由文本，一个密钥可能出现在任何位置，没有字段名
// 可依据；dataguard 管的是「知道这是 password 字段所以抹掉」。两者不重叠，
// 也不互相替代。
//
// 认什么形状，以 scripts/audit_open_source.py 为准。那是仓库对「什么算
// 凭据」的权威定义——开源审计用它守仓库不被密钥污染。这里照抄同一组正则，
// 而不是另立一套：两处各写一份，迟早有一处认得密钥而另一处不认，而「审计
// 放过了、脱敏却漏了」是更糟的那一边。TestPatternsAgreeWithTheOpenSourceGate
// 把两份钉在一起。
//
// 它放在共享底座上而不是某个域里，理由与 promptguard 相同：好几个上下文
// 都要在写证据之前经过它，而一个多个上下文都要共享的安全原语，属于上下文
// 之下，不属于其中碰巧先用到它的那一个。本包只 import 标准库。
//
// 它只保证「已知的凭据形状不会原样穿过」。它不是也不能是一个判定「这段
// 文本是否安全」的东西——一个新形状的密钥、或被拆成两行的密钥，它认不出。
// 它的保证是下界，调用方不该把它当成「输出里一定没有密钥」的证明。
package sanitize

import "regexp"

// replacement 是凭据被抹掉后留下的痕迹。它刻意说明被抹掉的是什么而不是留
// 一个空串：排障的人需要知道「这里曾有一个密钥」，否则一个认证失败的报错
// 会被读成「没带密钥」。
const replacement = "[REDACTED]"

// 脱敏状态。与 model/runtimemgmt 的 SanitizerStatus 是同一组值；这里重新
// 声明是因为共享底座不能 import manager 的模型层。
type Status string

const (
	// StatusApplied：流水线跑了。发现零个凭据也是 applied——「跑了、没发现」
	// 与「没跑」是两件事，只有前者能说输出是干净的。
	StatusApplied Status = "applied"
	// StatusFailed：流水线自己出错了。输出不可信，不能当 skipped 持久化。
	StatusFailed Status = "failed"
)

// StatusOf 由一次脱敏的结果得出裁决。err 非空时是 failed；否则是 applied。
//
// 这里不产生 skipped——skipped 是调用方显式决定「这一类结果不过流水线」
// 并写下理由，不是流水线能替它做的判断。scrubbed 目前不参与裁决：抹掉了
// 十个凭据和抹掉了零个，都是「流水线跑了」。它留在签名里，是因为调用方
// 要把这个数写进证据，而让流水线把它一并返回比让调用方再数一遍可靠。
func StatusOf(scrubbed int, err error) Status {
	if err != nil {
		return StatusFailed
	}
	return StatusApplied
}

// Text 抹掉 s 里的凭据，返回脱敏后的文本与抹掉的个数。
//
// 顺序是先私钥块、后其它形状。私钥是唯一多行的形状：BEGIN 行与 END 行
// 之间是密钥材料本身，只抹首尾两个标记行会把材料留在原地。所以整块
// （从 BEGIN 行到 END 行；没有 END 行就到文本末尾——一个被截断的私钥块
// 仍然是私钥块的一部分）作为一个命中抹掉。
func Text(s string) (string, int) {
	// ReplaceAllString 不报命中数，所以先数再换。数的是 s 里的块，
	// 与接下来替换的是同一个输入。
	n := len(pemBlock.FindAllStringIndex(s, -1))
	out := pemBlock.ReplaceAllString(s, replacement)
	for _, re := range shapes {
		var k int
		out = re.ReplaceAllStringFunc(out, func(string) string {
			k++
			return replacement
		})
		n += k
	}
	return out, n
}

// pemBlock 匹配一个完整的私钥块：BEGIN 行、任意内容、END 行。(?s) 让 .
// 跨行。非贪婪 .*? 让它在第一个 END 行停下——两块相邻的私钥是两个命中。
var pemBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`)

// shapes 是单行的凭据形状。Go 的 RE2 不支持前瞻，所以审计脚本里带凭据
// URL 的 (?!\$\{)（排除 ${VAR} 占位符）在这里用捕获组等价实现：
// ([^\s:@"'$]…) 吃掉一个「不是 $ 的密码首字符」，([$][^{]…) 吃掉
// 「$ 但后面不是 {」。
var shapes = []*regexp.Regexp{
	regexp.MustCompile(`\bghp_[A-Za-z0-9_]{20,}\b`),
	regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{30,}\b`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\b(https?|postgres|postgresql|mysql|redis|mongodb|amqp)://([^/\s:@"']+):([^\s:@"'$][A-Za-z0-9_.~+=-]{15,}|[$][^{][A-Za-z0-9_.~+=-]{0,})@`),
}

// patternSources 是每个形状对应的审计脚本正则**原文**，顺序与
// scripts/audit_open_source.py 的 FORBIDDEN_PATTERNS 一致。它不是用来匹配
// 的——是用来被守卫测试比对的：Go 这份与 Python 那份必须是同一个定义。
// 前瞻 (?!\$\{) 在 Go 里无法执行，所以匹配用的是上面等价改写过的版本，
// 而这里保留原文供比对。
var patternSources = []string{
	`\bghp_[A-Za-z0-9_]{20,}\b`,
	`\bsk-ant-[A-Za-z0-9_-]{20,}\b`,
	`\bsk-[A-Za-z0-9_-]{30,}\b`,
	`\bAKIA[0-9A-Z]{16}\b`,
	`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`,
	`\b(?:https?|postgres|postgresql|mysql|redis|mongodb|amqp)://[^/\s:@"']+:(?!\$\{)[A-Za-z0-9_.~+=-]{16,}@`,
}

// PatternSources 返回 Go 这份认的凭据形状对应的审计脚本正则原文。
func PatternSources() []string {
	out := make([]string, len(patternSources))
	copy(out, patternSources)
	return out
}

// ScrubMap 脱敏一个 map 的所有字符串值与键，递归进嵌套的 map 与切片，
// 返回新的 map。非字符串的值原样保留。不改输入。
func ScrubMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		nk, _ := Text(k)
		out[nk] = ScrubValue(v)
	}
	return out
}

// ScrubValue 脱敏一个任意值：字符串脱敏，map 与切片递归，其余原样。
func ScrubValue(v any) any {
	switch x := v.(type) {
	case string:
		s, _ := Text(x)
		return s
	case map[string]any:
		return ScrubMap(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = ScrubValue(e)
		}
		return out
	default:
		return v
	}
}
