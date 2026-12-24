# Current Architecture

> **Last updated:** 2026-12-24（增量刷新：合并状态、AI 用量账本与可观测段、账本开关；其余段落仍为 2026-12-04 full 侦查结论）
> **Scope:** OpsKeeper as-is 架构：模块图、边界规则、AI 链路、审批审计、AI 用量账本；本次侦查覆盖的部分
> **Mode:** full
> **Status:** accepted knowledge unless flagged — see ../_discovery/assumptions-register.md

## Overview

OpsKeeper 是一个 **Go 多模块 monorepo**（12 个 Go module，~2211 个 .go 文件）+ React/Vite 控制台（web/）+ 独立 Next.js 营销站（site/，与主系统解耦）。架构主线：把 AI Agent 运行时（PiG，pre-0.x 上游）压缩进唯一一个模块（core/pig），用编译期双闸门（modulecheck AST 扫描 + go-arch-lint 70+ 组件白名单）强制边界，让插件生态可以在上游 API 漂移下存活。

系统分三个平面：**控制面**（manager，"谁可以做什么"）、**节点面**（edge，"高权限现场能不能做"）、**插件面**（PiG Package，"具体怎么做"），由一份 wire 契约（tunnel）连接。

## 模块依赖图（go.mod 实测，H 置信）

```
                     core (contracts, stdlib only)
        ┌──────┬─────┼──────┬──────┬──────┐
        ▼      ▼     ▼      ▼      ▼      ▼
      base  domains  edge  extension  faults  floor ── ▼ sdk (third-party plugin surface)
        │      │      │                │
        │      ▼      │             harness
        │     pig ◄───┼────────────────┘
        │      │      │
        └──────┴──────┴──► manager（require 全部）
```

实测边（docs/module-architecture.md 未完整记录的标 ⚠️）：
- manager → core, base, domains, edge, extension, floor, pig, sdk
- domains → core, base, floor, **pig**；edge → core, floor；floor → core, edge, sdk
- pig → core, **edge**（⚠️ 文档缺）；floor → **edge**（⚠️ 文档缺）；harness → core, pig
- faults → harness（唯一间接接触 PiG 的模块）；base → core, floor
- ⚠️ **base/domains/faults/extension 四个模块在 module-architecture.md 的图和表中缺席**

## 边界强制（编译期+CI）

| 闸门 | 载体 | 检查内容 |
|---|---|---|
| modulecheck | `make module-check` → scripts/modulecheck（CI: .github/workflows/ci.yml「make module-check」步） | 每模块 Allowed import 白名单（超集即违规）；**PiG 泄漏边界**：全仓逐文件 AST 扫描，仅 core/pig/ 允许 PiG import；floorIsolation：manager/base/floor 禁 import pig |
| go-arch-lint | `make arch-lint`（未装则退化+WARNING） | 70+ 组件 mayDependOn 白名单；无 exclusions 豁免块 |
| module-standalone-check | `make module-standalone-check`（GOWORK=off） | 逐模块独立构建测试 |
| node-arch-check | `make node-arch-check` | 跨架构二进制校验 |

## 入口点

`cmd/`：opskeeper（主服务）、opskeeper-edge（节点）、opskeeper-migrate(-runtime)、opskeeper-eval、opskeeper-mcp-tools、agentteams-matrix/state、higress-console + 6 个 fixture/工具。构建产物：`opskeeper:<ver>` 与 `opskeeper-edge:<ver>` Docker 镜像（Makefile `docker` target）。

## AI 会话与诊断链路（三条路径）

| 路径 | 入口 | 持久化 | 状态机 |
|---|---|---|---|
| Chat ReAct | POST /v1/chat/sessions/{id}/messages[/stream] | chat_sessions/messages/tool_calls/mutating_proposals | 无 phase；kernel 由 OPSKEEPER_AGENT_KERNEL 选（默认 legacy） |
| Loop 闭环 | POST /v1/loops/{incident}/trigger + chat 晋升（PromoteToLoop） | loop_event_log（append-only 真相）+ loop_state（派生快照）+ loop_contract（每 phase 载荷） | 七 phase：detected→correlated→investigated→critiqued→approved→recovered→postmortem；crash 恢复从事件重放 |
| Investigator 后台初查 | 告警事件驱动（worker 池+有界队列）[unchecked]（池大小数字未逐行核实） | investigation_reports（RootCauseJSON v1/v1-legacy） | 队列+并发上限，无 phase |

主链路组件序列：HTTP handler（server/aiops/http.go）→ service（runWithKernel 分派）→ chatruntime.Runtime（工具袋过滤/prompt 组装/mention）→ pigagent Agent（kernel 循环）→ pigmodel Registry（provider 解析+prompt-cache key+DumpHook）。每轮 ReAct 持久化 usage 六列（prompt/completion/cache_read/cache_write/reported_total/cost_usd/duration_ms/request_id）到 assistant 行。

## 审批与审计

- **变更拦截**：mutating tool_call → chat_mutating_proposals（CanonicalJSON SHA-256 指纹）→ severity 分级（proposal/severity.go）→ agentkernel.InboxGate 排队 → approvals 表（PayloadJSON opaque + SignersJSON 双签，ADR-019）→ executor 按 Kind 注册执行
- **审计**：append-only audit_logs + audit_chain_head，HMAC-SHA256 链式（PrevHash/Hash），`OPSKEEPER_AUDIT_HMAC_KEY` 空 = 链关闭；词表封闭（action/resource 常量），新面新增词表项有护栏测试强制 re-export
- **普遍模式**：nil-safe 降级——缺件不猜测（nil gate 报 ErrGateNotWired，nil key 降级链关闭，kernel 失败回落 legacy）

## 会话审计面（ai-session-audit，PR #159 已于 2026-12-04 合并 `213dd9a6`，12-17 归档）

- chat_messages assistant 行六列 usage 细分（旧行 NULL=未观察，非 0）
- pigai DumpHook 挂 transport RoundTrip（进 socket 字节零漂移；Gemini 不覆盖[unchecked]——初判为上游拒绝 caller Fetch，待核）
- ai_call_dumps：默认关、admin flag（ai_call_dump_enabled）、1MB 内联、TTL 7 天、读取需 admin+flag+审计留痕（含被拒尝试）
- trace API（/v1/chat/sessions/{id}/trace + dumps/{message_id}）与控制台审计视图（SessionTrace.tsx）
- 与 ai-observability（计划中的 usage ledger）互补：数字同源（同一 ObserveUsage），账本管成本、审计面管转写

## AI 用量账本与可观测（ai-observability + ai-usage-identity，2026-12 合并）

- **账本**（`ai_usage_records`，提案称"每次 AI 调用落一行"）：身份链（session / task / incident / user / gateway consumer / 非聊天路径落账来源）、三级模型身份（requested → served → upstream）、token 细分、耗时分解、成本。写入路径：`core/manager/observability/otelgenai` 装饰器扩展为 span+账本写入；chat 主路径由 kernel 用量观测端口接入（#189）；非聊天路径身份盖章（#174）
- **代码落点**：`core/manager/biz/aiops/{usagewriter,usagepricing,usagebudget,usagepricingadmin,usagerecon}`（账本写入 `usagewriter/usagewriter.go`、预算判定 `usagebudget/evaluate.go:315` `Usecase.Allow`、价目 `usagepricing/pricing.go`）；查询面 `core/manager/service/aiops/usage_ledger.go`、`usage_sessions.go`
- **成本治理**：`ai_price_tables`（写入时价目快照 cost_computed_usd，显示 reported 优先/computed 回退）、`ai_budgets`（scope × 周期 × token/成本上限）；超限 alert 接入告警闭环，block 生成 proposal 走 HITL；`agentkernel.Budget.Gate` 每轮模型调用前查 `usagebudget.Allow`（#203）
- **查询面**：会话聚合投影、供应商健康（滑动窗口错误率/P95 延迟/failover 率 → healthy/degraded/unreachable）、成本与使用记录查询（#168、#171）
- **开关**：`system_settings` 的 `agent/ai_usage_ledger_enabled`（与 `write_enabled` 独立）；**启动时读取一次，开/关都需重启**；生产尚未开启（#210；生产镜像早于账本代码，开之前须先发版）
- **未完成**（ai-observability 16/17 待办）：route_id/failover 尝试链（3.2）、成本异常检测与看板（4.6–4.7）、Higress 网关流量入账（5.x）、GPU 算力观测（6.x）、AI 观测事件接入 incident（7.x）、指标族/Grafana/保留策略（8.x）

## Feature flags（主要的）

| 键 | 门控 |
|---|---|
| OPSKEEPER_AGENT_KERNEL=legacy\|pig\|pig-sdk | 会话内核 |
| OPSKEEPER_INVESTIGATOR_ENABLED | 后台初查 worker |
| OPSKEEPER_CHAT_DIAGNOSE_ENABLED / KB_FIRST / PROMOTE | chatdiagnose 三开关 |
| OPSKEEPER_DUAL_SIGN | 双签强制 |
| OPSKEEPER_AUDIT_HMAC_KEY | 审计链（空=关闭） |
| OPSKEEPER_ANTHROPIC/OPENAI/ZHIPU/GEMINI_* + system_settings llm.* | 模型路由（DB 行优先，60s 内生效） |
| agent/ai_call_dump_enabled（system_settings） | dump 捕获（默认关；关→开需重启，开→关即时） |
| agent/ai_usage_ledger_enabled（system_settings） | AI 用量账本写入（默认关；启动时读取一次，开/关都需重启） |

## 覆盖声明

本次侦查 full 覆盖：模块图/边界、manager 控制面、AI 会话链路、openspec 变更管理。map-only：edge 节点面细节、harness 评测、web 前端、plugins。excluded：deploy/、site/（独立营销站）。edge 的 policygate/gatesocket 内部机制、harness 的 judge 评分细节标注 [unchecked]——架构位置确认，内部未深读。
