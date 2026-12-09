# OpsKeeper — Discovery 产出索引

> **Last updated:** 2026-12-04
> **Purpose:** 本目录是 codebase-discovery（full 模式）产出的 onboarding 文档集入口。仓库根 `README.md` 是既有维护者文档，按 write contract 未改动——本文件作为 discovery 视角的入口与其并存。

## 系统一句话

OpsKeeper 是一个可审计的多智能体事件响应运维平台：把告警接入、证据采集、根因分析、人工审批、最小授权恢复、独立验证与复盘收进一个闭环；控制面管"谁可以做什么"，节点面管"高权限现场能不能做"，插件面管"具体怎么做"，PiG 运行时被压缩进唯一一个模块以隔离上游 0.x 漂移。

## Coverage

**full**（用户作为干系人逐题验证）。已覆盖：模块图/边界规则（H，清单实测）、manager 控制面与 AI 三条诊断链路（H，路由/表/phase 直读）、审批审计机制、openspec 变更管理与真实进度（H）。map only：edge 节点面内部、harness 评测细节、web 前端组件、plugins 内部。excluded：deploy/、site/。**未深读区域的具体机制标注 [unchecked]**。

## 文档

| Doc | What's inside |
|---|---|
| [tech/current-architecture.md](./tech/current-architecture.md) | As-is 架构：12 模块依赖图（实测）、边界双闸门、AI 三条诊断链路、审批审计、feature flags |
| [domain/domain-glossary.md](./domain/domain-glossary.md) | 全系统业务词汇（24 条，含代码名对照） |

## 进度真相（interview 确认，2026-12-04）

- 基建五阶段（A–E）加权 **97.75% 认可**；但 `docs/opskeeper2-architecture.md` §六 停在 2026-10-16，**需回核 11 月的 release-v2026.11.0/.1/.2**（文档债，见下）
- **openspec 是产品级 backlog**：9 个在途 change 全部需要、无一废弃（interview 确认）；archive 已恢复（mcp-eval-tools、per-role-model-routing 于 2026-12-04 归档）
- **待归档**：无。**刚立项**：ai-observability（0/33）、runtime-management-gap（0/41）
- **已合并 main**：ai-session-audit + mcp-eval-tools + per-role-model-routing 三线经 **PR #159** squash 合并（`213dd9a6`，2026-12-04）。合并前 CI 迭代出 5 类闸门问题并全部修复（协议白名单、哨兵豁免、deadcode ratchet、台账尺寸、PiG import 泄漏、web locale 环境分叉——详见 PR 评审记录）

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

1. **回核 `docs/opskeeper2-architecture.md` §六**：把 11 月 3 个 release（v2026.11.0/.1/.2、walker-gate-A #157、#146-#158 各项）的完成项回写进度表，并把 §六 的进度刷新到当前日期——用户 2026-12-04 指示
2. `docs/module-architecture.md` 模块表缺 base/domains/faults/extension 四模块、pig→edge 与 floor→edge 两条边
3. AGENTS.md 的 OPC/Pient 拓扑与 opskeeper 主线关系（interview Q4 未答，A-3 open）

## Open risks / 假设

完整清单见 [`_discovery/assumptions-register.md`](../_discovery/assumptions-register.md)。当前 open：A-2（缺口清单时效）、A-3（AGENTS.md 拓扑关系）、A-6（文档分工）、A-8（18 vs 12 模块口径）。
