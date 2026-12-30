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

## 进度真相（interview 确认，2026-12-04；状态刷新 2026-12-26）

- 基建五阶段（A–E）加权 **97.75% 认可**（四阶段交付尺 99.5%）；`docs/opskeeper2-architecture.md` §六 已于 **2026-12-21 按 11 月三个 release 回核（PR #178，`c8558167`）**，文档债 #1 已完成
- **openspec 是产品级 backlog**：在途 change 全部需要、无一废弃（interview 确认）；archive 已恢复
- **已合并 main**：ai-session-audit + mcp-eval-tools + per-role-model-routing 三线经 **PR #159** squash 合并（`213dd9a6`，2026-12-04）。合并前 CI 迭代出 5 类闸门问题并全部修复（详见 PR 评审记录）
- **最新发布 tag**：`v2026.12.24`（2026-12-25 发布，tag 打在 `514c9ef1`，backend `c2545a99`，TeamHarness 1.0.76）。**已部署生产**（8.130.126.29）且 **tag→阿里云 CD 全自动已跑通**（#212/#214：Release job 之后 deploy job 经 SSH 推送生产，sha256 校验 → docker load → compose 切换 → 健康门，失败自动回滚 compose 备份；`scripts/deploy_prod_release.sh`）

### main 状态（2026-12-26，HEAD `cfb6f7ca`）

- 12-24 以来 main 新增 6 个提交（PR #211–#215）；v2026.12.24 tag 之后仅 #215 一个提交（发布包镜像层 gzip 414MB→~200MB + 移除镜像内 pool-fixture，纯发布脚本无业务代码）——下次发版只需重钉发布元数据
- **已归档**（12 月新增）：ai-session-audit（12-17，#176）、notifier-builtin-kernel-migration、marketplace-imbridge-fail-closed（12-21，#180）
- **open-webui 三提案（12-26 更正）**：open-webui-adopt-quick / -governance / context-compaction 只有 proposal（无 tasks/specs delta），实现已随 PR #164/#165/#166 合并；`.openspec.yaml` 已加 `skip_specs: true`（validate 归零）。按 12-04 interview「在途 change 全部需要」，三者保留在 changes/ 作为 proposal 级 backlog（二期 LLM 摘要、治理缺口落地仍在提案里）
- **进行中 change**（tasks.md 勾选统计）：

| change | 完成/待办 | 近期进展 |
|---|---|---|
| ai-usage-identity | 16 / 1 | 12-16 A 组（#174）；12-24 B 组 chat 进账本（#189）、C 组预算拦截挂载（#203）、A.7/D.1 落账来源（#204）；账本开关 UI（#210）；仅剩 D.2 |
| pig-runtime-adapter | 31 / 13 | 12-22 重新规划（#182）；切片 A 对齐 PiG v0.4.0 RPC（#183）、切片 B 工具调用经 Manager 网关治理（#187）；事件流 6.2（#206）、终态净化（#208）；Phase 2「待真 key 验收」（7.5） |
| ai-observability | 28 / 5 | 12-07–12-11 账本核心/观测面/成本/预算已合并（#162/#168/#171/#172）；12-26–12-30 3.2 route_id + attempt 尝试链、8.1 账本指标族、8.2 Grafana 看板、4.6 成本环比异常告警、7.1 AI 告警源、4.7 成本看板、5.1–5.2 网关上报入账、5.3 限流命中校验、7.2 事件详情 AI 影响视图、7.3 双维度统一时间线、8.3 账本 90 天保留 + ai_usage_daily 降采样归档；余 6.1–6.4 + 8.4 **显式延后**（全部依赖 NVIDIA GPU 硬件/DCGM，开发机与生产均无；12-30 注记） |
| runtime-management-gap | 15 / 26 | #185：任务工作区、有界磁盘扫描、集中式凭据脱敏；4.5 sanitizer 已有首个生产调用方（#208） |
| team-memory-and-collaboration | 9 / 5 | #181：最近使用 Agent 本地记录 |
| opskeeper-paperclip-feasibility | 19 / 8 | #188：alert 域翻页读口 + 只读聚合端点；#179 按合并证据重新勾选；**12-25 插件已在生产 Paperclip 装通**（3.12 勾，见 tasks 12-26 注记） |
| adapter-host-slice-s0 | 35 / 3 | 剩余为随首个真实候选包落地的延后项 |
| ops-daily-brief | 14 / 1 | 仅余 6.2 双主题双语走查 |
| notifier-kernel-first-slice | 28 / 1 | 唯一剩余为 Non-Goal 占位 |
| plugin-architecture-security-review | 12 / 1 | S-1/S-2/S-3 三个 S 级已在 v2026.11.1（#148）处置并补测试（4.1–4.3 12-26 补勾）；仅余 4.4 F 级排期 |
| plugin-architecture-recovery-plan | 28 / 49 | 总装镜像型：未勾项大量镜像上述 change 的剩余任务 |

- **账本开关生产已打开（12-26 更正）**：生产运行 `v2026.12.24`（含账本代码），`agent/ai_usage_ledger_enabled=true` 已生效（启动日志 "usage ledger capture armed"），`ai_usage_records`/`ai_budgets`/`runtimemgmt_pig_events` 表已建。尚无真实 chat 用量（计数 0），D.2 占比核对待有真实使用后进行
- **Paperclip 生产集成（12-25/26）**：官方镜像 `ghcr.io/paperclipai/paperclip:latest` 部署于同机 `/opt/paperclip`，**business.yueming.xin** 公网入口（LE 证书自动续期）；opskeeper-sync 插件（fork 0.1.0）已安装并每分钟同步 incident 镜像（`plugin_job_runs` 全 succeeded）。OpsKeeper 侧配套：`OPSKEEPER_PUBLIC_URL` 已设（缺失时 paperclip 只读端点 fail-closed 不注册）。runbook 已入库（`deploy/paperclip-integration-runbook.md`，3.13 12-26 勾）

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
