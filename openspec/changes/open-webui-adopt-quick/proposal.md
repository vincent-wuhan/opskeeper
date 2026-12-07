# Proposal: open-webui-adopt-quick

## Why

对 open-webui（业界最大自托管 AI 对话产品）的深度对标分析（2026-12-07，docs/discovery 相关联证）发现三处可直接采纳的设计，各自对应 opskeeper 已踩过或正在踩的坑：

1. **locale 检测含时区猜测**。`getLocale()` 的 `autoDetectLocale()` 按 runner 时区猜 locale——CI 的 UTC 机器渲染 en-US 而断言按中文写死，正是 PR #162 第四轮 CI 失败的根因之一。open-webui 的检测顺序是 `querystring → localStorage → defaultLocale → navigator`，**没有时区信号**（时区不是语言信号：heritage speakers / corp 默认浏览器语言与时区常不一致）。
2. **provider 上游错误无统一分类**。usagewriter/otelgenai 的 `error_class` 是自由字符串；账本聚合按 error_class 分组时无法稳定归类。open-webui 有 status 优先的五枚举（404 需词表确认防网关误报）+ `retry-after`/`retry-after-ms` 头白名单透传——是 LLM 网关的标配语义。
3. **流中断的残缺 usage 无标记**。账本六列 NULL=未观察，但"流中断产生的部分数据"与"完整数据"无区分——成本聚合会把残缺数据当完整计费。open-webui 用 `incomplete` 布尔随 usage 持久化（`usage or {'incomplete': True}`），聚合可排除或单列。

三项均为小时级、文件域不相交，合一个 PR 落地。

## What Changes

1. **i18n**：`web/src/i18n/locale.ts` 的 `getLocale()` 删除 `autoDetectLocale()` 的时区分支，检测顺序改为 `localStorage 显式值 → 默认 zh-CN`（与 open-webui 同语义：显式选择恒胜，非浏览器环境不猜）；保留 `setLocale` 事件派发。`setup.ts` 的 locale 钉定与 ChatThread.test 的重钉逻辑不变（它们防御的是 clear 撕键，非时区）。
2. **error_class 枚举**：新增 `classify_upstream_error(status int, codeOrMessage string) string` 纯函数（五枚举：model_not_found / authentication_failed / rate_limited / server_failed / upstream_error；404 需 error_code/message 含 model_not_found 词表才归类，否则 upstream_error；401/403→authentication_failed；429→rate_limited；≥500→server_failed；兜底 upstream_error）落 core/pig/pigmodel（pigmodel 是唯一 PiG 触点，装饰器经它调用）。otelgenai 的 ledger_classify.go 的 error_class 改由该函数产出；ai_usage_records 增 `retry_after_ms` 可空列（上游 429/限流时透传），ledger_classify 观测响应头。
3. **usage incomplete 标记**：`ai_usage_records` 增 `incomplete` 布尔列（默认 false）；pigmodel ObserveUsage/装饰器在 reply 无终止帧/finish_reason 异常时置 true；usage 查询 API（GET /v1/aiops/usage）的 totals 聚合支持 `exclude_incomplete=true` 参数并在响应 `coverage` 中回显 incomplete 计数。

## Capabilities

### New Capabilities

- 无——三项均为既有 capability（chat-conversation 的 locale 行为、ai-usage-ledger 的账本字段）的修正与增列。

### Modified Capabilities

- `ai-usage-ledger`（ai-observability change 引入的 specs，尚在 changes/ 未归档）：error_class 收敛为封闭枚举、retry_after_ms/incomplete 两列、聚合过滤参数——直接改 ai-observability change 的 specs/ai-usage-ledger/spec.md（它未归档，specs 还在 changes 下可改）。

## Impact

- web/src/i18n/locale.ts（删时区分支 + autoDetectLocale 简化）
- core/pig/pigmodel（新纯函数 classify_upstream_error + Usage 增 incomplete 可选字段）
- core/manager/observability/otelgenai/ledger_classify.go（改用 classify 函数 + 观测 retry-after 头）
- core/manager/model/aiops/usage_record.go + data/aiops/store/migrate.go（两列）
- core/manager/service/aiops/usage_ledger.go + server/aiops/usage.go（过滤参数 + coverage.incomplete）
- 测试：上述各处沿既有模式补/改

不依赖其他 change；与在途的 #162 无冲突（usage.go/ledger_classify.go 在 #162 分支上，本 change 建议在 #162 合并后 rebase 上去，或直接在 #162 后新分支）。

## 排期

**优先级 1（第一落地）**。规模：合计一天内。前置：PR #162 合并。

## 实现记录（2026-12-07）

三项全部落地，验证全绿：

1. **i18n**：`autoDetectLocale` 删时区猜测（CN_TIMEZONES 与 Intl guard 移除），检测顺序 = 显式选择 → navigator 语言 zh 前缀 → 默认 zh-CN（非浏览器环境同样 zh-CN）。删掉一个 `expect(true).toBe(true)` 假测试，新增 en-US navigator → zh-CN 的回归钉（PR #162 事故用例）。测试 330/330、tsc ✓、TZ=UTC 模拟 ✓。
2. **error_class 五枚举**：`pigmodel.ClassifyUpstreamError(status, codeOrMessage)` 纯函数（404 词表确认防网关误报；401/403→auth；429→rate_limited；≥500→server_failed；兜底 upstream_error；旧 timeout/canceled 开放标签取消）。ledger_classify 改调之；`retry_after_ms` 可空列 + Tune/OnResponse seam 观测（非 2xx，Ms 优先于秒×1000）。
3. **incomplete 标记**：`ai_usage_records.incomplete` 布尔列（err/nil reply 置 true）；`retry_after_ms` 可空列；查询 API `exclude_incomplete=true` + coverage.incomplete_count（永含全窗）。

验证：三模块 build ✓、manager 全相关包测试 -count=1 ✓、pigmodel 含 404 边界三例 ✓、modulecheck ✓、web 330 用例 ✓、tsc ✓、TZ=UTC 模拟 ✓。
