# Domain Glossary

> **Last updated:** 2026-12-24（新增 12 月引入的术语）
> **Scope:** OpsKeeper 全系统的业务语言与代码词汇
> **Mode:** full
> **Status:** accepted knowledge unless flagged — see ../_discovery/assumptions-register.md

| Term | Area | Meaning | Also known as / code name | Related |
|---|---|---|---|---|
| OpsKeeper | cross-cutting | 多智能体事件响应运维平台：告警接入→证据采集→根因分析→人工审批→最小授权恢复→独立验证→复盘的闭环 | — | Manager, Edge |
| Manager / 控制面 | manager | 「谁可以做什么」：身份、审批、审计、拓扑、知识库、告警、闭环编排、AI 会话 | core/manager | Edge, tunnel |
| Edge / 节点面 | edge | 「高权限现场能不能做」：每台被管主机一个进程（supervisor、policygate、gatesocket、toolbroker） | core/edge | Manager, tunnel |
| PiG | pig | 上游 Go AI Agent 运行时（github.com/MichaelKinsy/PiG，pre-0.x）。全仓只允许 core/pig 一个模块 import 它 | pigmodel/pigagent/pigcoding | Kernel |
| Kernel（会话内核） | aiops | 一次 chat turn 的驱动循环。四种实现由 OPSKEEPER_AGENT_KERNEL 选择：legacy / graph（已废=pig）/ pig（裸循环）/ pig-sdk（coding.Session） | pigagent.Kernel, SessionKernel | ChatRuntime |
| ChatRuntime | aiops | 会话宿主：所有权检查、@-mention、工具袋过滤、prompt 组装、transcript 写入；kernel 只管循环 | biz/aiops/chatruntime | Kernel, Worker |
| Worker / 子代理 | aiops | AgentTool 派生的独立会话 worker：独立 session、独立 persona 工具袋、不可嵌套；只有最终结论回传父上下文 | SpawnWorker | ChatRuntime |
| ReAct（chat 诊断） | chatdiagnose | 交互式诊断对话路径：多轮工具循环，持久化 chat_sessions/messages/tool_calls | — | Loop, Investigator |
| Loop（闭环） | loop | 事件驱动的七阶段闭环编排：detected→correlated→investigated→critiqued→approved→recovered→postmortem | orchestrator | Contract |
| Phase Contract | loop | 每个阶段完成即落一行契约载荷（≤64KB 内联 JSONB，超限 OSS 预留），append-only loop_event_log 为真相源 | loop_contract | RootCauseJSON |
| Investigator（后台初查） | alert | 告警触发即异步初查：correlate_incident 拉证据 bundle → 单轮 LLM → 3 段报告落 Event 行 | ai_initial_diagnosis | Loop |
| RootCauseJSON | loop/investigator | 结构化根因契约（root_cause_object/confidence/evidence_chain/time_window/remediation_options），schema v1 | — | EvidenceChain |
| EvidenceChain | loop/investigator | 证据链：{tool, query, value, count, timestamp}，≤50 条，单条 16KB 截断 | evidence_chain | RootCauseJSON |
| HITL / 提案 | approval | 变更类操作强制人工审批：mutating 调用→chat_mutating_proposals（CanonicalJSON SHA-256 指纹）→severity 分级→InboxGate→approvals 表 | mutating_proposal, InboxGate | DualSign |
| 双签（DualSign） | approval | Gate/Escalator 两个独立端口签核（ADR-019），OPSKEEPER_DUAL_SIGN 门控 | dualsign | HITL |
| 审计链 | audit | append-only audit_logs + audit_chain_head，HMAC-SHA256 链式哈希；空 key = 链关闭（降级不阻塞） | audit_logs | HITL |
| tunnel | edge/cross | 控制面↔节点面的 RPC 词汇（agent.prompt / agent.decide / agent.event 等），wire 契约不变式 | — | Edge |
| policygate | edge | 节点侧策略闸门：白名单+审批+HITL；toolbroker 复检同一份白名单（双复检） | — | tunnel |
| openspec | cross-cutting | 变更管理机制：changes/<name>/{proposal,design,tasks,specs} 四件套，完成勾 [x]，归档进 archive/<date>-<name> | — | — |
| usage ledger（用量账本） | observability | 已落地的 AI 用量真相源：每次 provider 尝试一行，含身份链、三级模型、token 五段、耗时分解、成本双值、source 五枚举；异步 best-effort 写入 | ai_usage_records | SessionAudit, ai_budgets |
| 预算门（budget gate） | observability | `ai_budgets` 的 alert/block 双动作；超限 block 经 HITL 批准后 `usagebudget.Allow` 在工具调用前/续轮处拒绝调用；读库失败即拒 | usagebudget.Allow, agentkernel.Budget.Gate | usage ledger |
| PiG 运行时适配（pig-runtime-adapter） | pigruntime | Manager 以子进程 RPC 驱动 PiG v0.4.0，工具调用经 gate+broker 两条通道受治理；事件流 append-only | AgentRuntimeAdapter | PiG, policygate |
| 任务工作区（task workspace） | runtimemgmt | runtime-management-gap 的任务目录：五分区、有界扫描、凭据脱敏 | workspace, scan, sanitize | Edge |
| Paperclip 只读镜像 | alert/paperclip | `/v1/paperclip/incidents[/{id}]` 只读聚合端点 + 决议门 A（强绑定审批哈希，fail-closed） | OPSKEEPER_PAPERCLIP_TOKEN, OPSKEEPER_WALKER_TOKEN | HITL |
| SessionAudit（审计面） | aiops | 会话级逐轮转写+原始请求保真（chat_messages 六列、ai_call_dumps、trace API）——与计费账本数字同源、语义不同 | ai_call_dumps, trace | usage ledger |
| DumpHook | pig | LLM wire payload 捕获钩子：挂在 provider HTTP transport RoundTrip（进 socket 字节），flag 门控、TTL 清理 | ai_call_dumps | SessionAudit |
| agentteams / TeamHarness | plugins | Worker/Manager 与 OpsKeeper MCP 工具的集成插件族（opskeeper-teamharness、agentteams-plugin-installer） | — | — |
| OPC / Pient | plugins | AGENTS.md 声明的姊妹系统拓扑（控制面 / Android 运行时基座）——与 opskeeper 主线的关系待确认（A-3） | — | TeamHarness |
