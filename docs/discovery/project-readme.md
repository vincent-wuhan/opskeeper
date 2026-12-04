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

## 文档债（discovery 期间确认的维护待办，非本 run 范围）

1. **回核 `docs/opskeeper2-architecture.md` §六**：把 11 月 3 个 release（v2026.11.0/.1/.2、walker-gate-A #157、#146-#158 各项）的完成项回写进度表，并把 §六 的进度刷新到当前日期——用户 2026-12-04 指示
2. `docs/module-architecture.md` 模块表缺 base/domains/faults/extension 四模块、pig→edge 与 floor→edge 两条边
3. AGENTS.md 的 OPC/Pient 拓扑与 opskeeper 主线关系（interview Q4 未答，A-3 open）

## Open risks / 假设

完整清单见 [`_discovery/assumptions-register.md`](../_discovery/assumptions-register.md)。当前 open：A-2（缺口清单时效）、A-3（AGENTS.md 拓扑关系）、A-6（文档分工）、A-8（18 vs 12 模块口径）。
