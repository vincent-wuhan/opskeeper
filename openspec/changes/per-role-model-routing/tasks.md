# Tasks: per-role-model-routing

## 1. persona 绑定扩展（provider 维度 + 加载校验）

- [x] 1.1 `core/extension/biz/container/types.go`：`Agent` 结构新增 `Provider string`（yaml `provider`，json `provider,omitempty`），注释说明「空 = 跟随继承/默认」；`user_agent.go` model 注释同步
- [x] 1.2 `core/extension/biz/container/agent_parser.go`：frontmatter 解析覆盖 provider 字段；`retainUnknownAgentFields` 的 known 集合加入 `provider`
- [x] 1.3 `core/manager/service/aiops/user_agent.go`：`UserAgent` 行模型增加 `Provider` 列（可空，gorm 迁移）、`CreateUserAgentInput`/`UpdateUserAgentInput`/`userAgentRowToChatruntimeAgent` 全链路透传
- [x] 1.4 `core/manager/server/aiops/http.go`：`userAgentReq` DTO 与 `/v1/agents` 列表 DTO 增加 `provider` 字段（向后兼容）
- [x] 1.5 加载校验降级：persona Load / Replace 路径经 ModelCatalog 校验绑定；未知 provider 或不提供的 model → 降级为无绑定 + LoadWarning（code `model_binding_unresolved`）；补单测（有效绑定、未知 provider 降级、model 不被提供降级）
- [x] 1.6 `chatruntime/worker.go` 覆盖逻辑扩展：persona `Provider`/`Model` 各自非空各自覆盖（642 行处），更新/补 spawn 覆盖语义单测（D1 三级回落四个组合）

## 2. investigator 装配接缝

- [x] 2.1 `cmd/opskeeper/main.go` investigator 构造处：读 `AgentRegistry.ByName("incident-investigator")` 的（降级后）Provider/Model 注入 `investigator.Config`；persona 不存在/无绑定时保持空值
- [x] 2.2 `investigator.Config` 注释更新（`Provider` 新增、`Model` 语义扩展）；`TestInvestigateAsyncEmptyModelUsesRouterDefault` 保持通过（空 = 全局默认语义不变），新增「Config 带 Provider/Model 时透传 LLM 调用」的单测
- [x] 2.3 routing source 日志：main.go 装配点与 `chatruntime/worker.go` 覆盖决策处输出结构化字段（`routing_source` ∈ persona-bound|inherited|default、provider、model、persona）

## 3. TeamHarness per-worker override

- [x] 3.1 调研宿主 runtime 是否已有 per-agent 模型配置项可直接映射（结论记入本 change design 附录或 PR 描述）
- [x] 3.2 `plugins/opskeeper-teamharness` 配置 schema 增加 `model_overrides` 映射（角色名 → provider/model），解析与校验实现
- [x] 3.3 Worker 派发组装点接入 override 透传；宿主拒绝/解析失败 → 回落宿主默认 + 回落事件（role、override、reason），不中断派发
- [x] 3.4 插件单测：配置生效、未配置行为不变、宿主失败回落事件

## 4. 档案墙呈现

- [x] 4.1 `web/src/api`：persona 类型补 `provider`/`model` 可选字段
- [x] 4.2 `web/src/pages/Agents.tsx`：绑定 persona 卡片展示 provider/model；未绑定/降级展示「跟随会话」；核对编辑表单 model/provider 输入，缺失则补
- [x] 4.3 前端组件测试：绑定/未绑定/降级三态渲染

## 5. 端到端验证与收尾

- [x] 5.1 集成验证：绑定 `incident-investigator → deepseek/deepseek-chat`（或测试 provider）后，spawn worker 与后台诊断各走一次，结构化日志 routing_source=persona-bound 且模型正确
- [x] 5.2 回归验证：全部绑定清空后 spawn/直聊/后台诊断行为与 main 分支一致（直聊 Scenario 锁定）
- [x] 5.3 角色推荐档位文档：agents/README 或 docs 增补「哪些角色建议绑轻档/强档」一段
- [x] 5.4 `openspec status` 全绿并走 verify 流程
