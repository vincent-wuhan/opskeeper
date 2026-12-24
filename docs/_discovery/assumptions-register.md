# Assumptions Register

> **Last updated:** 2026-12-24
> **Purpose:** Single list of everything still needing attention. NOT an onboarding doc, and never
> linked from CLAUDE.md / AGENTS.md, though the root README may link it from open risks.
> Committed: it's the audit trail for docs that are themselves committed.

| ID | Item | Flag | Confidence | Impact if wrong | Source | Who can confirm | Why parked | Resolution / next step |
|---|---|---|---|---|---|---|---|---|
| A-1 | opskeeper2-architecture.md 的五阶段进度（A/B 100%、C/D 95%、E 100%、加权 97.75%）反映当前真实状态 | [outdated]（文档侧）—— 干系人已确认：97.75% 认可，但文档需更新到当前日期、回核 11 月 3 个 release | 用户（维护者），2026-12-04 | | 文档债（project-readme「文档债」#1）；回核是独立编辑工作 | interview Q1 |
| A-1b | 架构文档 §六 回核 11 月 release-v2026.11.0/.1/.2 的新增大项 | [assumption] | M | 进度表继续漂移 | 用户 2026-12-04 指示 | 用户 | | 记入 project-readme「文档债」#1 |
| A-2 | "当前真实缺口"仍只有两项：floor 包级 setter、arch-lint 台账闸门 | [unchecked]（2026-12-24 未复核） | M | 缺口清单过时 → 后续开发踩坑 | docs/module-architecture.md:7（recon：文档自认缺口更长——交付补落点、compose-up 未验收、edge 11 方法无消费者、模块仍 v0.0.0+replace） | 用户 | | interview Q1 |
| A-3 | AGENTS.md 的 OPC/Pient/Pi 插件拓扑护栏约束本仓 plugins/ 开发 | [unchecked] | M | 把姊妹项目规则误当本仓约束（或反之） | AGENTS.md | 用户 | | interview Q4 |
| A-4 | feature/mcp-eval-tools 的 20 个未提交文件是 per-role-model-routing 的实现 | 已解决 → 确认为 per-role 实现，已提交（ecf92443）并归档（8119efba）；routing source 埋点确认是 ai-observability ledger 的消费者接缝 | 用户，2026-12-04 | | 已解决 | interview Q3 |
| A-5 | 9 个 openspec 在途 change 活跃度：2 完成（未归档未合并）、1 近完成、2 进行中、4 早期/刚立项 | 已解决（部分执行）→ **9 个全部需要，无一废弃**；"能归档的即归档"。已执行：mcp-eval-tools 归档为 `archive/2026-12-04-mcp-eval-tools`（ea6e74bf）。per-role-model-routing 虽 20/20 勾满但**不归档**——实现代码未提交，勾选先于落库。其余 7 个任务未满，留 changes/ | 用户，2026-12-04 | | 已确认 + 部分执行；per-role 提交后应归档 | interview Q2/Q3 |
| A-6 | 文档分工：opskeeper2-architecture.md（全景+决策，430+ 节，最后改于 2026-10-16）与 module-architecture.md（模块规范）均被维护 | [outdated]（部分） | L | 文档漂移无人发现 | recon：module-architecture.md 的模块表缺 base/domains/faults/extension 四模块，pig→edge、floor→edge 两条边未提 | 用户 | | interview Q5 |
| A-7 | ai-session-audit 特性落地状态 | 已解决 → **PR #159 已 squash 合并 main**（`213dd9a6`，2026-12-04）；本地遗留的 merge-commit 历史已 `reset --hard origin/main` 对齐（squash 使本地旧链被远端单提交取代，内容无损） | gh pr view 159 merged_at=2026-12-04T11:17 | 已解决 | interview Q3 |
| A-8 | 文档说"18 个模块落地"与实测 12 个 go.mod 的出入是统计口径差异（18 含 11 个 worktree/插件子模块？） | [unchecked]（2026-12-24 复核：go.mod 共 30 = 核心 12 + PiG extensions 7 + plugins 11，仍未与用户确认"18"口径） | M | 模块数说法失真 | docs/opskeeper2-architecture.md §六 vs find 实测（排除 .claude/worktrees） | 用户 | | interview Q1 附带 |
| A-9 | 文档/注释 vs 代码的过时与不一致（2026-12-24 recon 新增）：① pigruntime 事件流 run 语义——注释要求 run=Launch 标识，装配传 RuntimeID，多次 Launch 会 ErrEventConflict 且挡归一；② lifecycle_sink.go:183-186 注释说追加失败不挡归一但代码 return；③ 事件流写脱敏前文本；④ 生产只装配不驱动 Launch；⑤ notify.go 注释称旧 map 仍存活；⑥ plugin-arch-security-review tasks 4.1–4.3 未勾但已实现；⑦ paperclip-feasibility 3.2–3.14 未勾但只读镜像+门A已实现；⑧ open-webui-adopt-governance 无 tasks.md/specs 空但代码已落；⑨ notifier-kernel-first-slice 未归档全勾 | [contradicted]（代码与文档/注释互相矛盾，已按代码为准记录） | H | 后续开发按注释误判行为 | 2026-12-24 6 路 scout（见 traceability C-20..C-34） | 用户（确认是代码 bug 还是注释/文档过期） | 需人工决定修哪一侧 | 下次会话提问 |
| A-10 | 预算门拦截点：`agentkernel.Budget.Gate` 实际在 pigagent/runstate.go:399（每个工具调用前）与 :566（每轮回复后决定继续）调用，首轮模型调用前不拦；与 openspec ai-observability 4.5 文案「每轮模型调用前」有差异 | [unverified] | M | 预算约束语义与文案不一致 | core/pig/pigagent/runstate.go:399,566；core/manager/biz/aiops/agentkernel/deps.go | 用户 | | 下次会话提问 |
| A-11 | 账本字段未完全生产：attempt 恒 0（3.2 未做）、own_ms/queued_ms/retried 无生产者、usagerecon 无生产调用方、TTFT 装饰器路径恒 nil、kernel 路径 assistant 行 5 列审计字段不写 | [outdated]（与旧文档「审计列/耗时分解已完备」矛盾） | H | 观测/看板数据不完整 | 2026-12-24 recon | 用户 | | 已记入 current-architecture |

## Resolved

| ID | Item | Resolved to | By whom | Date |
|---|---|---|---|---|
| A-1 / A-1b | opskeeper2-architecture.md §六 回核 11 月 release | PR #178（`c8558167`，2026-12-21）按三个 release 回核，更正四处过时事实，新增「五阶段之外的交付」；进度尺 97.75% / 99.5% 不动 | 代码/文档核实 2026-12-24 | 2026-12-24 |
| 旧说法 | Chat 内核默认 legacy / HistoryLimit=50 被压缩取代 / Loop 纯线性 / assistant 行六列全写 | 代码更正：默认 pig-sdk（service.go:135-148）；HistoryLimit=50 保留且压缩 opt-in 默认关（runtime.go:243-245,352-360）；Loop 有 recovered↔approved 回滚与 failed/aborted；kernel 落地只写 prompt/completion/request_id（persist.go:167-171） | 2026-12-24 recon | 2026-12-24 |
