# Traceability Index

> **Last updated:** 2026-12-24
> **Purpose:** Maps each substantive claim in the docs to its evidence. Keeps citations out of
> the onboarding prose while preserving the audit trail. NOT an onboarding doc, but committed, so
> anyone with a clone can check where a claim came from.

| Claim ID | Claim (short) | Evidence (path:line / symbol / stakeholder) | Confidence | Used in doc |
|---|---|---|---|---|
| C-1 | OpsKeeper 是多智能体事件响应运维平台，七角色闭环 | README.md:3 | H | project-readme.md |
| C-2 | PiG 只允许从 core/pig import | README.md:26; docs/module-architecture.md「The problem this shape solves」 | H | tech/current-architecture.md |
| C-3 | 12 个 Go 模块；2211 个 .go 文件 | find 实测 2026-12-04（不含 worktrees/node_modules） | H | tech/current-architecture.md |
| C-4 | 五阶段进度自称 A/B 100%、D 95%、E 全落、整体 ~95% | docs/opskeeper2-architecture.md §六 | M（待验） | project-readme.md |
| C-5 | openspec 在途 9 change：mcp-eval-tools 25/25、per-role-model-routing 20/20、ai-observability 0/33、runtime-management-gap 0/41、其余状态不明 | openspec/changes/*/tasks.md 勾选统计 2026-12-04 | H | project-readme.md（已被 C-13/C-14/C-15 取代） |
| C-6 | 主工作区 feature/mcp-eval-tools 20 个未提交文件 | git status 2026-12-04 | H | project-readme.md |
| C-7 | feature/ai-session-audit 5 提交已完成未合并（独立 worktree） | git log main..HEAD 实测 2026-12-04（后续已 rebase+经 PR #159 合并，见 C-9） | H | project-readme.md |
| C-8 | 模块依赖实测邻接表：manager→8 模块；pig→edge 与 floor→edge 为文档未记录边；base/domains/faults/extension 在 module-architecture.md 缺席 | 12 × go.mod require 块实测（recon-scout 报告 §1/§3）；docs/module-architecture.md:84-89 | H | tech/current-architecture.md |
| C-9 | 三条特性线（ai-session-audit 6 / mcp-eval-tools 14 / per-role 1+归档）24 提交经 **PR #159（OPEN 待合并，gh pr view 核实 2026-12-04）** 走 PR 流程；push 曾被 GH001（108MB 二进制）与仓库规则（禁 merge commit/需 PR/6 checks）拒绝后修复（二进制 filter-branch 清除，改线性 PR 分支） | pr/session-audit-eval 分支；gh pr view 159 {"state":"OPEN"}；pre-receive 拒绝报文 2026-12-04 | H | project-readme.md（合并状态已被 C-13 取代） |
| C-10 | openspec archive 停滞自 2026-10-10（11 个全在 10-07~10-10），2026-12-04 恢复：mcp-eval-tools、per-role-model-routing 归档为 archive/2026-12-04-*（ea6e74bf 前身→9d6cae72/36b02ad4 线性版） | ls openspec/changes/archive/；interview Q2/Q3（用户："9 个全部需要""能归档的就归档"） | H | project-readme.md |
| C-11 | 五阶段 97.75% 为用户认可的"真实完成图"，但 opskeeper2-architecture.md §六 停在 2026-10-16 需回核 11 月 release | interview Q1（用户 2026-12-04 原话："真实完成图认可，但是架构文档需要更新到当前日期，把11月的3个release回核"） | H | project-readme.md 文档债 #1 |
| C-12 | chat_messages assistant 行六列 + ai_call_dumps 表 + trace API 两个端点 + SessionTrace.tsx 审计视图 | PR #159 文件清单（web/src/api/chatTrace.ts、core/manager/biz/aiops/dumpsink/、server/aiops/trace.go 等） | H | tech/current-architecture.md |
| C-13 | PR #159 已于 2026-12-04 合并（`213dd9a6`），ai-session-audit 12-17 归档（#176） | git log；openspec/changes/archive/2026-12-17-ai-session-audit | H | tech/current-architecture.md |
| C-14 | main HEAD `a80f8837`（2026-12-24）；12-05 起 37 提交（PR #173–#210）；最近 tag v2026.11.2 | git log/rev-parse/tag 实测 2026-12-24 | H | project-readme.md |
| C-15 | openspec 在途 14 change 的勾选统计；3 个已合并待归档（context-compaction、open-webui-adopt-quick、open-webui-adopt-governance）；12 月归档 3 个 | openspec/changes/*/tasks.md grep 统计；ls openspec/changes/archive | H | project-readme.md |
| C-16 | opskeeper2-architecture.md §六 已于 2026-12-21 回核（#178，`c8558167`）；进度尺 97.75% / 99.5% | git show c8558167；docs/opskeeper2-architecture.md:3061 等 | H | project-readme.md |
| C-17 | AI 用量账本：ai_usage_records / ai_price_tables / ai_budgets；代码在 core/manager/biz/aiops/usage*；chat 进账本 #189；预算拦截挂载 #203 | openspec/changes/ai-observability/{proposal.md,tasks.md}；ls core/manager/biz/aiops；git log #171/#172/#189/#203 | H | tech/current-architecture.md |
| C-18 | 账本开关 agent/ai_usage_ledger_enabled 启动时读一次、开/关需重启；生产未开启且生产镜像早于账本代码 | git show a80f8837（#210） | H | tech/current-architecture.md |
| C-19 | go.mod 共 30：核心 12 + PiG extensions 7 + plugins 11 | find 实测 2026-12-24 | H | project-readme.md |

<!-- Phase 1 recon 后追加 C-8+；interview 确认的声明以 "用户（维护者）, <date>" 为证据源。 -->
