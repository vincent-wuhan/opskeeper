# Proposal: mcp-eval-tools

## Why

opskeeper 的测试评估能力（teamharness eval runner，3 个剧本：alert_storm / rca_loop / recovery_verify）目前只能由人通过命令行触发，外部 AI（Codex CLI、Claude Code 等 MCP 客户端）无法接入驱动 AI 测试。团队已有 stdio MCP server（`plugins/opskeeper-teamharness/mcp/server.py`）暴露 loop/incident/host 等运维工具，但缺少 eval 类工具，测试框架升级到"AI 可驱动"还差最后一公里。

## What Changes

- **runner 参数化**：把 `plugins/opskeeper-teamharness/eval/runner.py` 的剧本执行抽出为可被 import 的 `run_scenario()` 函数（当前是 `__main__` 脚本风格，内嵌 HTTP 假后端）。
- **新增 eval 类 MCP tools**（挂在现有 teamharness stdio MCP server 上，供 Codex/Claude Code 等 MCP 客户端调用）：
  - `eval.list_scenarios`：列出可用剧本及元信息
  - `eval.run`：启动剧本执行，异步立即返回 `run_id`（适配 MCP 请求-响应模型）
  - `eval.get_report`：按 `run_id` 查询结果报告
  - `eval.get_status`：查询运行进度状态（stdio MCP 不支持服务端推送流，故为状态快照语义）
- **真后端模式**：runner 支持选择连接真实 opskeeper 后端（复用 `/v1/mcp` JSON-RPC 端点与现有 GWKey/签名鉴权），而非仅 FakeBackend。
- 无 **BREAKING** 变更：现有 CLI 用法与 FakeBackend 行为保持不变。

## Capabilities

### New Capabilities
- `mcp-eval-tools`: 通过 stdio MCP server 暴露 eval 剧本执行能力（list/run/report/status），供外部 AI 客户端异步驱动测试并获取报告。

### Modified Capabilities
<!-- 现有 specs 均为 UI/治理类，无需求级变更，留空 -->

## Impact

- **代码**：`plugins/opskeeper-teamharness/eval/runner.py`（参数化重构）、`plugins/opskeeper-teamharness/mcp/server.py`（`handle_tools_call` 扩展）、`mcp/tools.py`（新增 4 个工具定义）、`plugin.yaml`（工具清单同步）。
- **接口**：新增 MCP tools 对外契约；`cmd/opskeeper-mcp-tools` 导出的 manifest 可能需同步更新（AgentTeams 接入兼容）。
- **依赖**：无新增第三方依赖（stdio JSON-RPC 为自实现）。
- **风险**：长时 eval 与 MCP 请求-响应模型不匹配 → 以 run_id + 轮询/状态工具化解；真后端模式需处理鉴权与网络失败路径。
- **工作量粗估**：2–4 人日（runner 参数化 1 天、tools/server 扩展 0.5–1 天、报告查询 0.5 天、联调 1 天）。
