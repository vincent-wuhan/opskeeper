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
| C-20 | 模块声明依赖边：root→9 模块；manager→core/base/domains/edge/extension/floor/pig/sdk（edge 仅测试）；domains→core/base/floor/pig；pig→core/edge；floor→core/edge/sdk；faults→core/harness；modulecheck 七组检查（BC/PiG 边界/pin/test-only/floor 隔离/sentinel/build artifacts）+ checkArchLint | 各 go.mod require 块；scripts/modulecheck/{main,archlint}.go；Makefile:612-629,1018-1052；.go-arch-lint.yml | H | tech/current-architecture.md |
| C-21 | Chat 内核默认 `pig-sdk`（service.go:135-148）；HistoryLimit 默认 50 且保留；compaction opt-in 默认关（runtime.go:243-245,352-360；compaction.go:41-54） | 代码实测 2026-12-24 | H | tech/current-architecture.md |
| C-22 | kernel 落地 persist.go:167-171 只写 prompt/completion/request_id，其余审计列仅 legacy 写（agent.go:468-472） | core/manager/biz/aiops/agentkernel/persist.go；agent/agent.go | H | tech/current-architecture.md |
| C-23 | Loop 七阶段 + recovered↔approved 回滚 + failed/aborted 终态 + 事件日志恢复 | core/manager/biz/loop/orchestrator.go:51-73,379-388,498,525 | H | tech/current-architecture.md |
| C-24 | 账本表 ai_usage_records 字段/CHECK、写入两路生产者（otelgenai 装饰器 + kernel UsageObserver）、异步 best-effort writer | model/aiops/usage_record.go；observability/otelgenai/ledger_capture.go；cmd/opskeeper/usage_observer_adapter.go；usagewriter/usagewriter.go | H | tech/current-architecture.md |
| C-25 | 成本 dual value reported 优先/computed 回退 + flush 时价目快照；预算 EvaluateAll + Allow（读库失败拒） | usage_ledger.go:146-150；usagewriter.go:337-374；usagepricing/pricing.go:141-167；usagebudget/evaluate.go:315-330 | H | tech/current-architecture.md |
| C-26 | 预算门挂载点 runstate.go:399（工具前）与 :566（续轮）——首轮模型调用前不拦 | core/pig/pigagent/runstate.go；agentkernel/deps.go:104-200；cmd/opskeeper/main.go:5751 | H | tech/current-architecture.md |
| C-27 | pigruntime 契约/驱动/两通道治理/事件流 append-only/终态脱敏；已知 4 项不一致（run=RuntimeID、注释反实现、脱敏前写流、生产只装配不驱动） | biz/pigruntime/{contracts,process_driver,rpc_events,gate_service,broker_service,gateway,lifecycle_sink}.go；data/pigruntime/event_log.go；cmd/opskeeper/pigruntime_wiring.go:212；main.go:691 | H | tech/current-architecture.md；assumptions A-9 |
| C-28 | edge 装配/ gate Admit 流程/三道围栏/receipt/toolbroker 复检/沙箱 | cmd/opskeeper-edge/{agent,policy}.go；core/edge/{policygate/gate,fence,policy,gatesocket/server,toolbroker/server,cmdpolicy/sandbox}.go | H | tech/current-architecture.md |
| C-29 | runtime-management-gap 已落部分：workspace 五分区/有界扫描 20000/集中脱敏（唯一生产调用方 lifecycle_sink.go:410）；Reclaim/Aggregate 无生产调用方 | biz/runtimemgmt/workspace/{workspace,scan}.go；core/base/pkg/sanitize/sanitize.go；cmd/opskeeper/runtimemgmt_worker_wiring.go | H | tech/current-architecture.md |
| C-30 | team-memory 第一层仅前端 localStorage recentAgents.ts（上限 8） | web/src/store/recentAgents.ts | H | tech/current-architecture.md |
| C-31 | notifier kernel 已迁移（installedView 唯一渠道来源、六内置渠道走 kernel 准入、webhook errcode 判失败） | core/base/pkg/notify/{registry,resolver,webhook}.go；core/manager/biz/notify/{notify,policy}.go | H | tech/current-architecture.md |
| C-32 | Paperclip 只读聚合（键集翻页、三重 fail-closed、双 token）+ HITL 门 A 五项强绑定 fail-closed | server/alert/paperclip/http.go；base/pkg/auth/middleware.go；biz/hitl/external.go | H | tech/current-architecture.md |
| C-33 | 审批指纹重审（payload_changed→rejected 不执行）、OnPayloadChanged 审计汇、RecoverGate、resume 快照无生产消费方 | biz/approval/fingerprint.go；cmd/opskeeper/approval_payload_changed_audit.go；agentkernel/recovergate.go；decorators/resume_snapshot.go | H | tech/current-architecture.md |
| C-34 | 文档/代码不一致 9 项（A-9） | 各条 path:line 见 6 路 scout 报告与 current-architecture「文档/代码不一致」节 | H | assumptions-register A-9 |

| C-35 | v2026.12.24 已发布并上生产（tag@514c9ef1，backend c2545a99）；tag→阿里云推送式 CD 全自动首跑（run 51717516521）四 job 全绿 | git tag/show；GitHub Actions run 51717516521；生产 compose bak-20261225-115323 | M | 2026-12-26 刷新；替代 C-14 的"最近 tag v2026.11.2"表述
| C-36 | 账本开关生产已打开（ai_usage_ledger_enabled=true）；ai_usage_records 0 行（无真实 chat 用量），D.2 待真实使用后核对 | 生产 psql + 容器启动日志 "usage ledger capture armed" | M | 2026-12-26 实测
| C-37 | Paperclip 生产集成：官方镜像 + business.yueming.xin + opskeeper-sync 插件同步中（plugin_job_runs 全 succeeded）；OPSKEEPER_PUBLIC_URL 缺失时 paperclip 端点 fail-closed 不注册 | /opt/paperclip/docker-compose.yml；生产 API 实测 | M | 2026-12-26 实测；3.2 服务账号模型仍 open
| C-38 | openspec validate 40/40（3 个 proposal 级 change 加 skip_specs）；paperclip-feasibility 3.12 按生产证据补勾（18/27） | openspec validate --all；tasks.md 12-26 注记 | L | 2026-12-26

<!-- Phase 1 recon 后追加 C-8+；interview 确认的声明以 "用户（维护者）, <date>" 为证据源。 -->
