# OpsKeeper — Discovery 产出索引

> **Last updated:** 2026-12-24（状态增量刷新；架构与业务机制仍为 2026-12-04 full 侦查结论）
> **Purpose:** 本目录是 codebase-discovery（full 模式）产出的 onboarding 文档集入口。仓库根 `README.md` 是既有维护者文档，按 write contract 未改动——本文件作为 discovery 视角的入口与其并存。

## 系统一句话

OpsKeeper 是一个可审计的多智能体事件响应运维平台：把告警接入、证据采集、根因分析、人工审批、最小授权恢复、独立验证与复盘收进一个闭环；控制面管"谁可以做什么"，节点面管"高权限现场能不能做"，插件面管"具体怎么做"，PiG 运行时被压缩进唯一一个模块以隔离上游 0.x 漂移。

## Coverage

**full**（用户作为干系人逐题验证；2026-12-24 做了 Phase 1 深读增量，6 路 scout @ `a80f8837`）。已覆盖：模块图/边界规则（H，go.mod + scripts/modulecheck 实测）、manager 控制面与 AI 三条诊断链路（H）、AI 用量账本与可观测（H，表/生产者/预算门/端点）、PiG 运行时适配（H）、节点面 policygate/gatesocket/toolbroker 与 runtime-management-gap 已落部分（H）、notifier/Paperclip/HITL 治理与审批指纹（H）、openspec 变更管理与真实进度（H）。map only：harness 评测细节、web 前端组件（除观测/设置页）、plugins 内部、edge collector mapper、PiG 上游源码（不在本仓）。excluded：deploy/、site/。

## 文档

| Doc | What's inside |
|---|---|
| [tech/current-architecture.md](./tech/current-architecture.md) | As-is 架构：12 模块依赖图（实测）、边界双闸门、AI 三条诊断链路、审批审计、AI 用量账本与可观测、feature flags |
| [domain/domain-glossary.md](./domain/domain-glossary.md) | 全系统业务词汇（24 条，含代码名对照） |

## 进度真相（interview 确认，2026-12-04；状态刷新 2026-12-24）

- 基建五阶段（A–E）加权 **97.75% 认可**（四阶段交付尺 99.5%）；`docs/opskeeper2-architecture.md` §六 已于 **2026-12-21 按 11 月三个 release 回核（PR #178，`c8558167`）**，文档债 #1 已完成
- **openspec 是产品级 backlog**：在途 change 全部需要、无一废弃（interview 确认）；archive 已恢复
- **已合并 main**：ai-session-audit + mcp-eval-tools + per-role-model-routing 三线经 **PR #159** squash 合并（`213dd9a6`，2026-12-04）。合并前 CI 迭代出 5 类闸门问题并全部修复（详见 PR 评审记录）
- **最新发布 tag**：`v2026.11.2`（2026-11-30，`c1978e01`）。12 月合并的 PR 尚未打 release

### main 状态（2026-12-24，HEAD `a80f8837`）

- 12-05 以来 main 新增 37 个提交（PR #173–#210）；工作区干净，仅未跟踪 `wayfinder/`
- **已归档**（12 月新增）：ai-session-audit（12-17，#176）、notifier-builtin-kernel-migration、marketplace-imbridge-fail-closed（12-21，#180）
- **已合并待归档**（任务全勾、change 目录仍在）：open-webui-adopt-quick、open-webui-adopt-governance、context-compaction
- **进行中 change**（tasks.md 勾选统计）：

| change | 完成/待办 | 近期进展 |
|---|---|---|
| ai-usage-identity | 16 / 1 | 12-16 A 组（#174）；12-24 B 组 chat 进账本（#189）、C 组预算拦截挂载（#203）、A.7/D.1 落账来源（#204）；账本开关 UI（#210） |
| pig-runtime-adapter | 31 / 13 | 12-22 重新规划（#182）；切片 A 对齐 PiG v0.4.0 RPC（#183）、切片 B 工具调用经 Manager 网关治理（#187）；事件流 6.2（#206）、终态净化（#208） |
| ai-observability | 16 / 17 | 12-07–12-11 账本核心/观测面/成本/预算已合并（#162/#168/#171/#172）；余 3.2、4.6–4.7、5.x、6.x、7.x、8.x |
| runtime-management-gap | 15 / 26 | #185：任务工作区、有界磁盘扫描、集中式凭据脱敏 |
| team-memory-and-collaboration | 9 / 14 | #181：最近使用 Agent 本地记录 |
| opskeeper-paperclip-feasibility | 17 / 10 | #188：alert 域翻页读口 + 只读聚合端点；#179 按合并证据重新勾选 |
| adapter-host-slice-s0 | 35 / 3 | — |
| ops-daily-brief | 14 / 1 | — |
| notifier-kernel-first-slice | 28 / 1 | — |
| plugin-architecture-security-review | 9 / 4 | — |
| plugin-architecture-recovery-plan | 28 / 49 | — |

- **账本开关未在生产打开**：`agent/ai_usage_ledger_enabled` 启动时读取一次（开/关都需重启）；生产镜像（`v2026.11.30-patrol-certonly-amd64`，11-30 构建）早于账本代码，开开关前必须先发含账本代码的版本（#210 实测）

## 数据口径备注

- 仓库共 30 个 go.mod：核心 12 个（根、core、sdk + core 下 9 个：base/domains/edge/extension/faults/floor/harness/manager/pig）+ PiG extensions 7 + plugins 11（含 pig-ops 副本）。A-8「18 vs 12」的出入仍未与用户确认

## open-webui 借鉴排期（2026-12-07 立项，2026-12-08 更新：P1/P2/观测切片均已合并）

对标 open-webui（业界最大自托管 AI 对话产品）的 9 项可采纳设计已按优先级立项为 3 个 change + 1 项暂缓：

| 排期 | change | 内容 | 规模 |
|---|---|---|---|
| ~~优先级 1~~ | `open-webui-adopt-quick` ✅ 已合并（PR #164） | i18n 检测顺序修正（删时区猜测，CI 分叉根因）、error_class 五枚举 + retry-after 透传、usage incomplete 标记 | ~1 天 |
| ~~优先级 2~~ | `open-webui-adopt-governance` ✅ 已合并（PR #165） | 指纹联动已批准状态（漂移即重审）、recover-to-human 兜底、审批恢复上下文快照（InboxGate 缺口） | 2-3 天 |
| ~~优先级 3~~ | `context-compaction` ✅ 已合并（PR #166） | 会话历史压缩（token 阈值 + 轮次边界 + checkpoint 摘要，替代 HistoryLimit=50 硬截断；一期确定性拼接、二期 LLM 摘要） | 3-5 天 + 前端 |
| 暂缓（独立大 change，1-2 周） | 未立项 | ACL 平铺 grant 表 + SQL EXISTS 下推（细粒度共享/委托，含 expires_at 临时授权扩展——incident 值班场景需要） | — |

分析全文与 path:line 证据：见本文件同代的深读报告（audit/tool_approval、access_grants/response、context_compaction/db 五文件逐段分析，2026-12-07）。反向借鉴（确认 opskeeper 现状正确的项）：pigmodel 单点隔离、六扩展点进程隔离、key_fingerprint 哈希、HMAC 审计链——open-webui 在这些维度均是反面（URL 嗅探分发、主进程 exec、key 明文、审计只写日志）。

## 文档债（discovery 期间确认的维护待办，非本 run 范围）

1. ~~**回核 `docs/opskeeper2-architecture.md` §六**~~ ✅ 已完成：PR #178（`c8558167`，2026-12-21）按 11 月三个 release 回核，更正四处过时事实并新增「五阶段之外的交付」
2. `docs/module-architecture.md` 模块表缺 base/domains/faults/extension 四模块、pig→edge 与 floor→edge 两条边（2026-12-24 复核：模块表 docs/module-architecture.md:83-89 仍只有 core/pig/manager/edge/floor/harness/sdk，仍 open）
3. AGENTS.md 的 OPC/Pient 拓扑与 opskeeper 主线关系（interview Q4 未答，A-3 open）

## Open risks / 假设

完整清单见 [`_discovery/assumptions-register.md`](../_discovery/assumptions-register.md)。当前 open：A-2（缺口清单时效）、A-3（AGENTS.md 拓扑关系）、A-6（文档分工）、A-8（18 vs 12 模块口径）。

2026-12-24 Phase 1 深读新增 open 项（详见 current-architecture「文档/代码不一致」节）：
- **A-9**：9 项文档/注释与代码矛盾——最有影响的是 pigruntime 事件流 `run` 传 RuntimeID 导致多次 Launch 会 ErrEventConflict 并挡住宿主归一（pigruntime_wiring.go:212 vs lifecycle_sink.go:96-107）、lifecycle_sink.go:183-186 注释与实现相反、事件流写脱敏前文本、生产只装配不驱动 Launch；另有 notify 过期注释、openspec 勾选过期等
- **A-10**：预算门实际在工具调用前/续轮处拦（runstate.go:399,566），首轮模型调用前不拦，与 tasks 4.5 措辞有差异
- **A-11**：账本字段未完全生产（attempt 恒 0、own/queued/retried 无生产者、usagerecon 无生产调用方、装饰器路径 TTFT 恒 nil、kernel 路径 5 列审计字段为 NULL）
