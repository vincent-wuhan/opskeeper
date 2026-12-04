# Capability: mcp-eval-tools

## ADDED Requirements

### Requirement: 外部 AI 客户端可发现可用测试剧本
opskeeper-teamharness 的 stdio MCP server SHALL 通过 `eval.list_scenarios` 工具暴露当前可执行的 eval 剧本清单，每个剧本至少包含名称、描述与所需参数说明。

#### Scenario: 列出演本清单
- **WHEN** MCP 客户端调用 `eval.list_scenarios`
- **THEN** 系统返回所有已注册剧本的列表，每项包含 `name` 与 `description`
- **AND** 返回的 `name` 与 `eval.run` 可接受的剧本名一致

#### Scenario: 剧本清单为空时
- **WHEN** 当前没有注册任何 eval 剧本
- **THEN** 系统返回空数组而非报错

### Requirement: 剧本可通过 MCP 异步启动
系统 SHALL 提供 `eval.run` 工具启动指定剧本执行，并 SHALL 在剧本执行完成前立即返回，不得阻塞 MCP 响应。返回体 SHALL 包含唯一 `run_id`。

#### Scenario: 启动单个剧本
- **WHEN** MCP 客户端调用 `eval.run`，参数 `scenario` 为已注册剧本名
- **THEN** 系统返回 `run_id` 与初始状态（如 `pending` 或 `running`）
- **AND** 剧本在后台继续执行

#### Scenario: 剧本名未知
- **WHEN** MCP 客户端调用 `eval.run` 且 `scenario` 不在注册清单中
- **THEN** 系统返回 JSON-RPC 错误（code `-32602`），错误信息指明未知剧本名
- **AND** 不启动任何后台任务

#### Scenario: 剧本执行超时
- **WHEN** `eval.run` 指定了超时时长且剧本超过该时长仍未结束
- **THEN** 该次运行的最终状态为 `timeout`

### Requirement: 可查询运行状态
系统 SHALL 提供 `eval.get_status` 工具，按 `run_id` 返回运行状态快照，状态取值 SHALL 限定于 `pending`、`running`、`pass`、`fail`、`timeout`、`error`、`interrupted` 之一。

#### Scenario: 查询进行中的运行
- **WHEN** MCP 客户端用有效 `run_id` 调用 `eval.get_status`
- **THEN** 系统返回当前状态、已运行时长与已完成的剧本列表

#### Scenario: 查询不存在的 run_id
- **WHEN** MCP 客户端用未知 `run_id` 调用 `eval.get_status`
- **THEN** 系统返回 JSON-RPC 错误（code `-32602`），说明该 run_id 不存在

#### Scenario: 进程重启后查询状态
- **WHEN** MCP server 进程重启后客户端用重启前的 `run_id` 调用 `eval.get_status`
- **THEN** 系统返回该 run_id 不存在的错误，而不影响其他功能

### Requirement: 可获取测试报告
系统 SHALL 提供 `eval.get_report` 工具，按 `run_id` 返回该次运行的报告内容，至少包含各剧本的 `status`、耗时、断言明细与关键指标。报告 SHALL 与既有 CLI 产物同构（每剧本一个 JSON 文件，另有汇总 JSON 与 Markdown）。

#### Scenario: 获取已完成运行的报告
- **WHEN** 某次运行已结束且客户端调用 `eval.get_report`
- **THEN** 系统返回该运行的完整报告，包含每个剧本的断言通过情况与汇总的通过/失败计数

#### Scenario: 获取运行中的报告
- **WHEN** 某次运行尚未结束且客户端调用 `eval.get_report`
- **THEN** 系统返回当前已完成部分的结果，并标明运行仍未结束

#### Scenario: 报告落盘
- **WHEN** 一次运行结束
- **THEN** 报告文件已写入 `eval/reports/<run_id>/`，包含 `<scenario>.json`、`summary.json` 与 `summary.md`

### Requirement: 支持 fake 与 real 两种后端模式
eval 执行 SHALL 支持两种后端模式：由 `OPSKEEPER_EVAL_BACKEND` 环境变量选择 `fake`（默认）或 `real`。fake 模式使用进程内假后端，不依赖外部服务；real 模式 SHALL 调用真实 opskeeper `/v1/mcp` 并使用现有 GatewayKey 与 HMAC 签名。

#### Scenario: 默认使用 fake 后端
- **WHEN** 未设置 `OPSKEEPER_EVAL_BACKEND` 或其值为 `fake`
- **THEN** 剧本执行不发起对外部 opskeeper 的调用，且结果可重复

#### Scenario: real 模式下缺少凭据
- **WHEN** `OPSKEEPER_EVAL_BACKEND=real` 且缺少 `OPSKEEPER_GATEWAY_KEY`
- **THEN** `eval.run` 返回明确错误，说明缺少凭据，且不启动后台任务

#### Scenario: real 模式调用后端
- **WHEN** `OPSKEEPER_EVAL_BACKEND=real` 且凭据齐备
- **THEN** 剧本中需要后端数据的调用经由已签名的 `/v1/mcp` 请求到达 opskeeper

### Requirement: MCP server 可在无 AgentTeams 运行时下独立启动
stdio MCP server SHALL 在缺少 `OPSKEEPER_GATEWAY_KEY` 的环境下仍能启动并提供 eval 类工具；需要 backend 凭据的工具 SHALL 在被调用时返回明确错误，而非使进程崩溃。

#### Scenario: 无 GatewayKey 启动
- **WHEN** 在没有 `OPSKEEPER_GATEWAY_KEY` 的环境启动 MCP server
- **THEN** 进程正常启动并响应 `initialize` 与 `tools/list`
- **AND** `tools/list` 中包含全部 eval 类工具

#### Scenario: 无凭据调用 backend 工具
- **WHEN** 客户端在无凭据环境调用需要 backend 的工具
- **THEN** 系统返回 JSON-RPC 错误指明缺少凭据，进程保持存活

### Requirement: 既有 CLI 用法与产物保持兼容
`eval/runner.py` 的命令行用法（`--scenario` / `--all` / `--out`）与报告目录结构 SHALL 保持不变，重构后 CLI 执行结果与重构前一致。

#### Scenario: CLI 跑全部剧本
- **WHEN** 执行 `python3 eval/runner.py --all`
- **THEN** 系统执行全部已注册剧本并在指定（或默认时间戳）目录产出 `<scenario>.json`、`summary.json` 与 `summary.md`
- **AND** 进程退出码在全部剧本通过时为 0，否则非 0

#### Scenario: 重构不改变断言结果
- **WHEN** 重构前后分别执行同一组剧本
- **THEN** 每个剧本的断言明细与最终状态一致
