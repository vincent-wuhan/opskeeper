# Current Architecture

> **Last updated:** 2026-12-24（Phase 1 deep recon @ `a80f8837`，工作区干净；范围见「覆盖声明」）
> **Scope:** OpsKeeper as-is 架构：模块图、边界规则、AI 三条链路、用量账本与可观测、PiG 运行时适配、节点面与运行时管理、审批与治理
> **Mode:** full
> **Status:** accepted knowledge unless flagged — see ../_discovery/assumptions-register.md

## Overview

OpsKeeper 是一个 **Go 多模块 monorepo**（核心 12 个 Go module，全仓共 30 个 go.mod——另含 PiG extensions 7、plugins 11；2444 个 .go 文件、约 34 万行非测试 Go）+ React/Vite 控制台（web/，249 个 .ts/.tsx）+ 独立 Next.js 营销站（site/，与主系统解耦）。架构主线：把 AI Agent 运行时（PiG，pre-0.x 上游）压缩进唯一一个模块（core/pig），用编译期双闸门强制边界，让插件生态可以在上游 API 漂移下存活。

系统分三个平面：**控制面**（manager，"谁可以做什么"）、**节点面**（edge，"高权限现场能不能做"）、**插件面**（PiG Package，"具体怎么做"），由一份 wire 契约（tunnel）连接。

## 模块依赖图（go.mod 实测，H 置信）

声明边（require 内部模块）：
- root → core, base, domains, edge, floor, harness, manager, pig, faults（extension/sdk 为 indirect）
- manager → core, base, domains, edge, extension, floor, pig, sdk（manager→edge 仅测试，由 modulecheck `testOnlyImports` 强制）
- domains → core, base, floor, pig；edge → core, floor；floor → core, edge, sdk
- pig → core, edge；harness → core/pig；faults → core/harness；base → core, floor；extension → core；sdk → core
- core 模块 stdlib only（无 require）

`docs/module-architecture.md:81-89` 的模块表仍只列 7 个模块（core/pig/manager/edge/floor/harness/sdk），缺 base/domains/extension/faults，依赖图与 enforcement 段也有过时描述（shared 底板写成 core/manager/pkg，实际 core/base/pkg；llm.Client 实际在 core/domains/llmpig）——文档债 #2，2026-12-24 复核仍 open

## 边界强制（编译期+CI）

| 闸门 | 载体 | 检查内容 |
|---|---|---|
| modulecheck | `make module-check` → `go run ./scripts/modulecheck .` | rules() 逐模块 import 前缀白名单 + 跳过嵌套模块；checkAllBC（iam/manager/domains 三上下文、共享底板 core/base/pkg 与 core/floor 不得认识业务、service/biz→data 层向、exceptions 记名）；checkPiGBoundary（除 core/pig 外全仓禁 `MichaelKinsy/PiG`，仅豁免 PiG/extensions/sdk）；checkPiGSDKPinAgreement；checkTestOnlyImports；checkFloorIsolation；checkRootSentinel；checkNoRootBuildArtifacts |
| go-arch-lint | `make arch-lint`（未装二进制则退化为 WARNING）；另有 `arch-lint-run` | checkArchLint 读 .go-arch-lint.yml 四条规则：逆向层边须 layerInversion 逐文件记名；mayDependOn 必须有真实 import 支撑；实际跨组件 import 须有授权或台账；每个 .go 文件须归属组件 |
| module-standalone-check | `make module-standalone-check` | PIG_MODULES 逐个 GOWORK=off build + test，再 vet integration/e2e 带 tag 包 |
| node-arch-check | `make node-arch-check` | scripts/nodearch + 单测 |
| 12 月新增 | `make usage-ledger-check`（scripts/usageledgercheck，12-07 #162）；`ledger-check`、`domain-check`、`deadcode`、`cigate`、`audit_open_source.py` 为既有闸门（#186 修 audit 只看每文件首个命中的 bug） |

## 入口点与运行时拓扑

`cmd/` 14 个 main：opskeeper（控制面）、opskeeper-edge（节点面）、opskeeper-eval、opskeeper-mcp-tools、opskeeper-migrate、opskeeper-migrate-runtime、higress-console、agentteams-matrix、agentteams-state、host-fixture、pool-fixture、incident-metrics、incident-seed、repair-preview-runner。镜像：deploy/Dockerfile.{opskeeper,opskeeper-edge,opskeeper-worker,web,frontier}。

docker-compose.yml 服务：opskeeper、frontier、postgres(pgvector/pg16)、redis、qdrant、tempo、element-web、hitl-monitor、host-fixture、pool-fixture、agentteams-controller（profile）。

## AI 会话与诊断链路

| 路径 | 入口 | 持久化 | 状态机 |
|---|---|---|---|
| Chat ReAct | POST /v1/chat/sessions/{id}/messages[/stream] → `service.RunWithKernel` | chat_sessions/messages/tool_calls/mutating_proposals | 无 phase；内核由 OPSKEEPER_AGENT_KERNEL 选，**未设置时默认 `pig-sdk`**（`service.go:135-148`）；仅无法识别的值回落 legacy。graph 已并入 PiG，eino graph 已删，但 legacy for-loop 代码仍在 |
| Loop 闭环 | POST /v1/loops/{incident}/trigger + chat 晋升 | loop_event_log（append-only 真相）+ loop_state + loop_contract | 七 phase：detected→correlated→investigated→critiqued→approved→recovered→postmortem；非纯线性：recovered 校验失败回滚 approved（orchestrator.go:379-388），终态含 failed/aborted，crash 从事件日志重建 |
| Investigator 后台初查 | 告警触发 `InvestigateAsync`（单轮 LLM，非多轮 agent 循环） | Event 行（event_type=ai_initial_diagnosis） | 异步，无 phase；盖章 incident+role 身份 |
| ChatDiagnose | `biz/chatdiagnose`，`/api/v1/chat/diagnose` 等 | diagnostic_conversation / diagnostic_turn / incident_pattern | 受 feature.chat_diagnose / chat_promote 开关（ErrFeatureDisabled） |

- ChatRuntime.Handle 七步：归属检查→@mention→user 行落库→ListMessages(HistoryLimit)→压缩(4b)→prompt 组装→runKernelTurn
- **历史截断与压缩**：`HistoryLimit` 保留，默认 50，先按条数截断；context compaction 是 opt-in（`EnableCompaction`，默认关），默认阈值 80000、保留 40%、摘要 500/4000 字，checkpoint 写 `chat_messages.ContextSummary`（user 行）——**不是**取代 HistoryLimit（旧说法已更正）
- **会话审计列**：`chat_messages` 有 prompt/completion/cache_read/cache_write/reported_total/cost_usd/duration_ms/request_id 列（model/aiops/model.go:113-137）；但 kernel 落地路径 `agentkernel/persist.go:167-171` 只写 prompt/completion/request_id，其余五列目前只有 legacy `agent.go:468-472` 写——默认 pig-sdk 下这些列为 NULL
- 用量观测端口：`core/ports/agent.go:246-300` ModelCallUsage/UsageObserver；`pigagent/runstate.go` 结算点上报（失败不失败 turn；Unobserved=-1），装配 `cmd/opskeeper/usage_observer_adapter.go`

## AI 用量账本与可观测（ai-observability + ai-usage-identity）

- **账本表 `ai_usage_records`**（`core/manager/model/aiops/usage_record.go`）：一行 = 一次 provider 尝试。身份列 session_id（空写 `unattributed`）/task_id/incident_id/user_id/agent_role/consumer_key/key_fingerprint（SHA-256 前缀，非密钥本身）；`source` CHECK ∈ {chat, investigator, loop, higress, flow}；`route_id`+`attempt`；三级模型 model_requested/model_served/model_upstream；token 五段 input/output 非空、cache_read/cache_write/reasoning 可空（NULL=未报≠0）；耗时 total_ms/ttft_ms/own_ms/queued_ms/retried；`cost_reported_usd`/`cost_computed_usd`/currency；status/error_class/retry_after_ms/incomplete/span_id
- **写入**：异步批量 `usagewriter.Writer`（队列 1024、批 200、flush 2s、超时 30s；队列满/入库失败按行 dropped，永不阻塞模型调用；best-effort）。两路生产者：otelgenai 装饰器（Completer，route_id=trace id，attempt 恒 0，TTFT 恒 nil，model_upstream 空回填 model_served）与 chat kernel 的 UsageObserver（无 route_id/span_id/key_fingerprint）
- **成本**：`ai_price_tables`（provider/model/window_key/effective_from 唯一；四段单价/1M tokens；时段折扣窗口）；flush 时按行 TS 快照算 `cost_computed_usd`（`CostResolver` TTL 30s；reasoning 不计价；全段无价留 NULL；非 USD 不算）；查询取 reported 优先、computed 回退并标 `cost_source`
- **预算**：`ai_budgets`（scope_type/scope_id/period/action ∈ alert|block；token_limit/cost_limit_usd；block_state pending/approved/rejected）。评估器 `EvaluateAll` 后台 tick：超限（严格大于、UTC 窗口）→ alert 走告警闭环 / block 生成 HITL proposal，批准后才写 approved。`usagebudget.Allow` 读库失败即拒（不 fail open）。拦截点：`agentkernel.Budget.Gate` → `pigagent/runstate.go:399`（每个 tool 调用前）与 `:566`（每轮模型回复决定是否继续）——**首轮模型调用之前不拦**（与 tasks 4.5「每轮模型调用前」措辞有差异，M）
- **开关**：`system_settings` 的 `agent/ai_usage_ledger_enabled`（默认关、仅字面 "true" 开、**启动时读一次，开/关都需重启**）；关时不建 writer 不写行，已存数据不隐藏。前端 Settings → Agent；生产尚未开启（#210）
- **端点**（admin-only，401/403 失败闭合）：`GET /v1/aiops/usage`、`/usage/sessions`、`/providers/health`、`/providers/{id}/stats`；`/v1/aiops/prices[/{id}]`、`/v1/aiops/budgets[/{id}]` 读写（写带审计行）
- **未实现**（ai-observability 勾选 16 / 未勾 17）：3.2 failover attempt 链（attempt 列存在但生产者恒写 0）、4.6 成本异常、4.7 成本看板、5.x Higress 网关入账、6.x GPU 算力、7.x 统一事件时间线、8.x 指标/Grafana/保留降采样/端到端。已勾 1.6 对账 `usagerecon` 无生产调用方（仅测试）；own_ms/queued_ms/retried 无生产者写值

## PiG 运行时适配与治理（pig-runtime-adapter）

- **契约**：`core/manager/biz/pigruntime/contracts.go` AgentRuntimeAdapter/LaunchRequest/LifecycleEvent（六类）/TerminalResult；`core/wire/{gate,toolbroker}.go` GateRequest/GateVerdict 与 ToolRequest/ToolReply
- **进程驱动**：只发 `pig --mode rpc`；治理事实只走 `PIG_*` 环境变量、不继承宿主 env；translateRPCLine 把 response/message_end/tool_execution_*/turn_end/agent_end/agent_settled 映射六类事件，未知类型记 progress 不判失败，agent_settled 发终态，get_state 合成 registered；漂移隔离靠子进程 JSONL + core/wire（Manager 不 import PiG，也不 import core/pig）
- **两条工具治理通道**：gate 只裁决（gate_service）、broker 再裁决并执行（broker_service）；身份只取 Launch 钉死的 TaskScope，SessionID 仅查找键；0700 目录 + 0600 socket；七道闸 gateway.go:383-428（翻译/租户/角色/事件/资源/只读硬闸/限流），拒绝先落 denied 行+审计
- **事件流**：`runtimemgmt_pig_events` append-only（IdempotencyKey=run:Sequence 唯一，同键同容 no-op、同键异容 ErrEventConflict，无 Update/Delete）；`runtimemgmt_pig_tool_calls` 工具调用账（Decision/Status 闭集，含 admitted）
- **终态脱敏**：`lifecycle_sink.go:410` 对 FailureReason 跑 `sanitize.Text`；驱动 `Sanitized: true` 恒声明，双闸 `sanitizerDecision`
- **已知不一致（2026-12-24 recon，待确认）**：① `run` 语义冲突——WithEventStream 要求 run 是「一次 Launch 的标识」，装配传的是 `descriptor.RuntimeID`（pigruntime_wiring.go:212），驱动每次 Launch sequence 从 1 重计，第二次执行同序号会 ErrEventConflict 且 ApplyEvent 在 append 失败时直接 return，挡住宿主归一；② lifecycle_sink.go:183-186 注释写「追加失败不挡归一」，:189 代码实际 `return`（挡归一）；③ 事件流落的是脱敏前文本（ApplyEvent 先 append 后 sanitize）；④ 生产只装配不驱动——`assemblePigRuntime` 已接 main.go:691，但非测试代码无 Launch/ConsumePigEvents 调用方

## 节点面 edge 与运行时管理

- **装配**（cmd/opskeeper-edge/agent.go:482-560）：policygate + gatesocket（审批套接字）+ toolbroker（执行工具）
- **policygate.Admit**：策略拒绝→Blocked 记 ActionToolBlocked；不需要审批→Allowed 记一行审计但不签发凭据；三道围栏（denials 记拒绝、byKey 合并并发同调用、fences 按会话串行化需审批调用、会话关闭拒绝）→ 推审批帧等人工决定 → settle 落账签发 receipt，ClaimReceipt 一次性消费
- **toolbroker 复检**：`cmd/opskeeper-edge/policy.go` toolAuthorizer 重算角色上限与审批类别，需审批必须 ClaimReceipt 成功；唯一例外是控制面不在时的本地签名 autonomy 工具；输出按 Budget 截断；两套接字默认拒绝（ClassUnknown/出错即拒），单行 1MiB，闸口默认超时 30min、broker 默认 5min
- **沙箱**：`core/edge/cmdpolicy/sandbox.go` 默认只读策略+路径校验+网络主机白名单；ExecArgv 不走 shell、env 只留 PATH/LANG/LC_ALL、输出上限；`restart_service`/`host_files` 各自白名单
- **运行时管理**（core/manager/biz/runtimemgmt + model/runtimemgmt）：任务工作区五分区 work/output/logs/config/temp（taskID 过 safeID 正则；Claim 用进程内 mutex + .workspace.json holder；Reclaim/Reset 须持锁）；有界扫描不跟符号链接、MaxEntries=20000、Truncated 向六维度传播、读用 ErrScanLimitExceeded；生产只有诊断 worker 用 Create+Claim，Reclaim/Aggregate 无生产调用方；集中脱敏 `core/base/pkg/sanitize`（PEM/ghp_/sk-ant-/sk_/AKIA/带口令 URL，排除 ${} 占位符），唯一生产调用方是 lifecycle_sink.go:410
- **team-memory**：只有第一层——前端 `web/src/store/recentAgents.ts`（zustand persist + localStorage `opskeeper.recent-agents`，上限 8，无后端）；第二、三层未实现

## 通知 / Paperclip / HITL 治理

- **Notifier kernel**：`core/base/pkg/notify` Message/Sender/Router、installedView 是进程内唯一渠道工厂来源（未安装即无渠道，fail-closed）；`core/manager/biz/notify` 六个内置渠道作为预装插件走 kernel 准入（合成 L3+destructive+alert.read/alert.write manifest，重复让位）；webhook channelAPIError 接飞书/钉钉/企业微信（HTTP 200 非零 errcode 也判失败）
- **Paperclip 只读聚合**（#188）：`/v1/paperclip/incidents` 与 `/{id}` 两个 GET，游标 base64url(`v1:afterID:pageSize`) 按 id 键集翻页；NewHandler 三重 fail-closed（lister/reader 为 nil、ConsoleOrigin 非 http(s)、Token 空）；只读 token `OPSKEEPER_PAPERCLIP_TOKEN`（仅 GET 精确路径、恒定时间比较、viewer）；决议 token `OPSKEEPER_WALKER_TOKEN`（/decision 结尾、admin，handler 再校验）
- **HITL 门 A**：`biz/hitl/external.go` 五项强绑定 fail-closed（提案存在、proposal_ref、target_ref、approval_hash==CanonicalPayloadHash、未过期否则 410）；上行 fire-and-forget 失败退回本地 admin JWT（上行 fail-open、决议 fail-closed）
- **告警风暴聚合**：同设备 10 分钟内归组，新建 incident 时调用（失败只记日志）；BuildAggregationGroup 无生产调用方 / web 无 agg 字段引用
- **审批指纹与重审**：`biz/approval/fingerprint.go`（递归键排序 SHA-256）；批准写指纹，执行前重算，不匹配置 rejected（payload_changed）不执行 executor 并触发 OnPayloadChanged；审计汇 `cmd/opskeeper/approval_payload_changed_audit.go` 只记新旧指纹和 reason，不写 actor；空指纹旧行不追溯作废
- **RecoverGate**：panic/error/无 inner/无 Digest 均拒（agentkernel/recovergate.go）；InboxGate 强制 digest+expiry；resume 快照上限 64 KiB，但 `ResumeContext()` 无生产消费方（仅测试）
- **审计**：append-only audit_logs + audit_chain_head，HMAC-SHA256 链式，`OPSKEEPER_AUDIT_HMAC_KEY` 空=链关闭；词表封闭、新面新增词表有护栏测试

## 文档/代码不一致（recon 发现，待确认）

- `core/manager/biz/notify/notify.go:89-100` 注释称旧 map/fallback 仍存活，实际 `core/base/pkg/notify/registry.go` 已无该 map
- `openspec/changes/plugin-architecture-security-review/tasks.md:25-27` 的 4.1–4.3 仍未勾，但代码已随 v2026.11.1 合入
- `opskeeper-paperclip-feasibility/tasks.md:28-43` 的 3.2–3.14 未勾，但只读镜像与门 A 已实现
- `open-webui-adopt-governance` 只有 proposal.md，`specs/` 空且无 tasks.md，但三个能力代码已落地
- `notifier-kernel-first-slice` 未归档但 1.x–5.x 全勾（仅 6.2 明确 out-of-scope）；已归档的 notifier-builtin-kernel-migration 余 6.2/6.3

## Feature flags（主要的）

| 键 | 门控 |
|---|---|
| OPSKEEPER_AGENT_KERNEL=legacy\|pig\|pig-sdk | 会话内核（**空 = pig-sdk**；graph 并入 pig；未识别值回落 legacy） |
| OPSKEEPER_INVESTIGATOR_ENABLED | 后台初查 worker |
| feature.chat_diagnose / feature.chat_promote（以及 OPSKEEPER_CHAT_DIAGNOSE_ENABLED / KB_FIRST / PROMOTE） | chatdiagnose 三开关 |
| OPSKEEPER_DUAL_SIGN | 双签强制 |
| OPSKEEPER_AUDIT_HMAC_KEY | 审计链（空=关闭） |
| OPSKEEPER_ANTHROPIC/OPENAI/ZHIPU/GEMINI_* + system_settings llm.* | 模型路由（DB 行优先，60s 内生效） |
| agent/ai_call_dump_enabled（system_settings） | dump 捕获（默认关；关→开需重启，开→关即时） |
| agent/ai_usage_ledger_enabled（system_settings） | AI 用量账本写入（默认关；启动时读取一次，开/关都需重启；生产未开启） |
| OPSKEEPER_PAPERCLIP_TOKEN / OPSKEEPER_WALKER_TOKEN | Paperclip 只读通道 / 决议通道（未配置即关闭） |
| EnableCompaction / CompactionThreshold（chatruntime Config） | 会话历史压缩（opt-in，默认关） |

## 覆盖声明

本次 2026-12-24 deep recon（6 路 scout，commit `a80f8837`，干净树）full 覆盖：模块边与闸门（go.mod + scripts/modulecheck 实测）、AI 三条链路与 chatruntime/agentkernel、AI 用量账本与可观测、PiG 运行时适配（biz/pigruntime 全部核心文件）、节点面 policygate/gatesocket/toolbroker/沙箱、runtime-management-gap 已落部分、team-memory 第一层、notifier/paperclip/HITL 治理、审批指纹与 RecoverGate。map-only：web 前端组件（除观测/设置页）、harness 评测细节、plugins 内部、collector mapper、piG 上游源码（本仓没有）。excluded：deploy/、site/。未跑测试，置信度来自静态阅读与本地 openspec。
