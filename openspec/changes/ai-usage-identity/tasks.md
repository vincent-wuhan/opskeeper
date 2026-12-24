# Tasks: ai-usage-identity

顺序即依赖顺序。A 组不依赖设计决策，可先行；B 组需要 design 先定范围；C 组依赖 A、B。
每组独立成 PR，合并后才进入下一组。

## 0. 前置确认（不是代码）

- [x] 0.1 确认生产环境 `ai_usage_ledger_enabled` 的实际状态。
  **2026-12-24 实测（生产 8.130.126.29）**：`system_settings` 中 `category='agent'` 零行 → 开关**关闭**（默认 fail-safe）。**另发现生产镜像 `opskeeper:v2026.11.30-patrol-certonly-amd64`（构建于 11-30）早于账本代码**（账本核心 12-07、B 组 12-24 合入）：二进制里 grep 不到任何 `ai_usage_*` 符号，库里也没有 `ai_usage_records` 表——**开开关前必须先发一个含账本代码的新版本到生产**。控制台 Agent 设置页已补上该开关（与 `write_enabled` 并列；开启/关闭均需重启生效）。
  **打开时机已定（维护者，2026-12-16）：暂时不要打开**，等 B 组（chat 主路径进账本）合并后再开。理由：chat 的模型调用不经过账本装饰器，开关管不到它——现在打开只能记到 investigator / loop / flow 的用量，用户在对话里的调用一条都不会有；打开到 B 合并之间写入的行事后无法补全归属；且开关在启动时读取，每改一次都要重启服务。
  打开方式（控制台 Agent 设置页目前没有这个开关的入口，只有 `write_enabled`）：管理员调 `PUT /v1/system-settings/agent/ai_usage_ledger_enabled`，请求体 `{"value":"true"}`，然后重启服务。
  查看当前状态：`SELECT * FROM system_settings WHERE category='agent' AND key='ai_usage_ledger_enabled'`——没有行或值不是 `"true"` 即为关闭。

## A. 非聊天路径盖章

- [x] A.1 写覆盖测试（先红后绿）：对 investigator / loop / RCA / flow 各一条，断言"模型调用时 ctx 上带有正确的身份"——先确认全部失败，再改生产代码
- [x] A.2 investigator：`runOne` 调模型前盖章（`incident.ID` + `AgentRole="investigator"`）
- [x] A.3 loop：**实现与原计划不同**。没有给 `CallInput` 加字段——编排器在 `walkPhases` 派发任何 phase 前盖一次事件 id（`Executor` 的签名只有 `Plan`，派发点是唯一能覆盖它的位置），`LLMCaller.Call` 盖 phase 名。**事件 id 只在确为告警事件时盖**：`RunOptions.IncidentID` 是闭环运行标识，chat 升级的运行在这一栏装的是会话 id；判据为 `TriggeredBy == "alert"` 且 id 为正整数
- [x] A.4 RCA / flow：RCA（`biz/alert/investigator`）两处模型调用各盖事件 id 与自己的角色；**flow 只盖角色、不盖事件**——`GenerateGraph` 是设计时工作，llm 节点的 `RunContext.Trigger` 是自由 map，从里面认事件 id 属于从内容猜测
- [x] A.5 `source` 改为每次调用按 context 上的 agent role 推导（装饰器内）。**flow 的调用仍记为 chat**：`source` 列有 CHECK 约束且按批写入，越界值会让整批 INSERT 失败；正确标注需要给约束加值（迁移），并入 A.7
- [x] A.6 修正 `basetool/usage_identity.go` 文件头注释：逐条对应实际接线，写明 chat 那条"已盖章但尚未进账本，由 B 承接"，并新增 flow 一条与"盖章必须是窄盖章"的约束
- [x] A.7 加一条守卫：账本里 `source` 的取值词表集中声明，新增调用方必须登记（防止再次出现错标）。**进度**：守卫已加（装饰器产出的每个值都在 `model/aiops` 词表内；词表与列的 CHECK 约束对着真实表互核；loop 的 phase 名单由 loop 包遍历真实 phase、经真实装饰器核对）。**flow 值已落地（2026-12-24）**：词表与 CHECK 约束加 `flow`；既有表经 drop+recreate 迁移幂等加宽（AutoMigrate 不改已有表的 CHECK，照 iam 的 chk_users_role 先例）；`sourceFor` 认 `flow_` 前缀（flow_generate / flow_llm_node），`workflow_ordinator` 这类只是包含 flow 的角色不误判；守卫测试三处同步（`TestLedgerSourceFollowsTheCallersAgentRole` / `TestLedgerUnmappedAgentRoleKeepsTheDecoratorsDefault` / 新增 `TestLedgerFlowRolesAreFiledUnderFlow`）

## B. chat 主路径接入账本

design 先回答 proposal 里的三个问题，再拆任务。下列是已确定的：

- [x] B.1 design：定 chat 记账的范围（哪些调用算用户用量、哪些算平台开销）
       **定案（#189 / 2026-12-24）**：chat 的**每一次 kernel 模型调用**记一行——主对话与工具循环内的各轮，经 `pigagent` 的结算点（`foldUsage`）统一观测。非 kernel 的 chat 侧调用（investigator / loop / RCA / flow）本来就经账本装饰器，不在 B 的范围；经装饰器的 title 生成等辅助调用如果存在，走装饰器而非本端口。平台开销与用户用量的区分在本层**不做**（账本行的 `source=chat` + 身份链已经能按 `agent_role` / `user_id` 过滤）。
- [x] B.2 design：定流式调用的用量结算点（与 kernel 现有的 `Spender` / `chargeBudget` 的关系）
       **定案（#189 / 2026-12-24）**：结算点是 `runState.foldUsage`——PiG 的 `MessageEndEvent`（成功与失败消息都走它，流消费结束）之后立刻触发。与 `Spender` / `chargeBudget` **并列**，不替代：`chargeBudget` 仍按 `Billed()` 记预算计数器，`observeUsage` 额外组装一整行 `ModelCallUsage` 交给 `ports.UsageObserver`。耗时从 stream 函数进入时算起（`callStarted`），TTFT 取 `MessageStart`（只认助手消息）；`TotalMs`/`TTFTMs` 未测到记为 `ports.Unobserved = -1` 而不是 0。**必须等 `agent_settled` 之前**（PiG 在 error 后自动重试，提前终态会把成功执行记成失败——切片 A 已定）；本端口在 `MessageEnd` 就不发终态，只记一行用量。
- [x] B.3 design：定记账失败时 chat 的行为（账本写失败不得让对话失败）
       **定案（#189 / 2026-12-24）**：`observeUsage` **丢弃** `Observe` 的错误（`_ =`，与 `chargeBudget` 同一立场）——provider 已经付过钱，为一个缺失的行牺牲一条真实回答不划算。观测器可选（`Deps.Observe == nil` 时不观测，行为与之前一致）；观测不改变 turn 的用量、不发错误帧（`TestAnObserverErrorDoesNotFailTheTurn` 钉住）。`usagewriter.Writer` 自己数 dropped 行（`Dropped()`），不靠 kernel 记日志。
- [x] B.4 实现并覆盖测试（任务在 design 定稿后补充）
       **实现（#189）**：`ports.ModelCallUsage` / `ports.UsageObserver`（`core/ports`）；kernel 侧 `runState.foldUsage` 上报、`streamFnWith` 记调用开始时刻、`turnCtx` 承载身份链；装配根 `usage_observer_adapter.go` 接到与装饰器同一个 `usagewriter.Writer`（开关关闭时两者都不接线）。测试：`pigagent` 13 条（每次调用一条观测且是本次自己的用量、provider 与两个模型身份、缓存分项、耗时/首字节、未测到报 `Unobserved`、失败调用也上报、观测失败不影响 turn、观测到达 turn 的 ctx 等）；`cmd/opskeeper` 6 条适配器测试（row 字段、身份来自 ctx、untributed、错误分类、未测到写 NULL、无 writer 返回 nil）+ 变异验证。

## C. 挂载预算拦截

- [x] C.1 design：定 `usagebudget.Allow` 的挂载点，以及各 scope 类型能否拦截（incident 可；team 因账本无 team 列暂不可）
       **定案（2026-12-24）**：挂载点是 **agentkernel.Budget.Allow**（kernel 每轮模型调用前已查的那道 budget，`beforeToolCall` 与 `finishTurn`）。
  组合而非替代：legacy 日上限仍在，`Budget.Gate`（= usagebudget.AllowFunc）并联其上。
  scope 从**调用 ctx 的身份链**取（`domain.UsageIdentityFromContext`）：incident / task / user 三个字段名什么查什么，从窄到宽；
  零身份也查一次（空 scope）——usagebudget.Allow 对未知 scope 答"放行"，但 store 错误必须拒绝，跳过查询会让预算表坏了也无人知道。
  team 不可拦截（账本无 team 列，见 model/budget.go 的注释）；session 不是 scope（账本把它当聚合桶而非身份）。
- [x] C.2 实现挂载，覆盖"未接线时放行""存储出错时拒绝"两种边界
       实现：agentkernel.Budget 加 `Gate` 字段（6 条测试：ctx 身份上的 scope 被拒、三 scope 逐一查、store 错拒绝、
  未接线放行、无 legacy cap 时门仍生效、legacy cap 拒绝不被门遮蔽）；`BudgetLoop`（评估器 tick，每分钟默认，
  `OPSKEEPER_AI_BUDGET_EVAL_INTERVAL` 可调）加在 data/aiops/store；装配根 `assembleBudgetLoop` 把整个环接起来
  （SetProposer + RegisterExecutor(KindBlock) + SetAlertRecorder + 路由挂载 + go loop.Run），
  budget_wiring_test.go 用真库驱动整条链（超限 → 提案 → Sign 批准 → executor 落 approved → kernel Budget 拒绝）。
- [x] C.3 端到端：超限 → 告警 / 提案 → 批准 → 拦截生效 → 窗口滚动后恢复
       **C.3 的机器可跑部分**由 budget_wiring_test.go 的 `TestTheEvaluatorLoopDrivesTheGateDatabase` 覆盖
  （真 sqlite + 真 evaluator + 真 approval + 真 executor + kernel 门拒绝）。
  **完整端到端含两个本仓之外的前提**：alertUC 的通知渠道（alert 动作那半，联调需要通知渠道配置）与
  "窗口滚动后恢复"（daily 窗口 = 24h，等真实窗口滚动属于生产观察而非测试）。窗口滚动的**机制**已有守卫：
  evaluate.go 的窗口重置（BlockWindowStart 变化即 ResetState）与 BlockExecutor 的窗口守卫
  （"晚到的 yes 不得切掉下一个窗口"），二者在 usagebudget 与 store 的既有测试里分别钉住。
  剩余的人工半程 = 生产开关打开后观察一个完整 daily 窗口——并入 D.2 的生产核对。

## 收尾

- [x] D.1 ai-observability 的任务清单里标注 4.3–4.5 已合并（#172），并注明 `Allow` 的挂载由本 change 承接（4.5 行已更新：挂载由 C 组落地，#203）
- [ ] D.2 在生产开关打开、运行一个完整周期后，核对账本里 `unattributed` 行的占比（这是"哪个调用方忘了盖章"的度量，现有注释已把它定为指标）
