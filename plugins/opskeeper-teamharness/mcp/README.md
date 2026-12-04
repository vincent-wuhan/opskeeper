# opskeeper-teamharness stdio MCP Server

## 启动

```bash
python3 server.py
```

按 JSON-RPC 2.0 over stdio 通信。Worker qwenpaw 通过 `plugin.yaml` mcp.servers 配置自动 spawn；
外部 AI 客户端（Claude Code / Codex CLI）也可以直接以 stdio 方式拉起，见 [外部 AI 客户端接入](#外部-ai-客户端接入)。

## 环境变量

启动**不**强依赖任何凭据：缺少 `OPSKEEPER_GATEWAY_KEY` 时进程照常启动并响应
`initialize` / `tools/list`；只有真正调用需要 backend 的工具时才报 `-32000`。

| Env | 必需性 | 说明 |
|---|---|---|
| `OPSKEEPER_BACKEND_URL` | 可选 | opskeeper backend URL（默认 `http://opskeeper.opskeeper-system.svc.cluster.local:8443`）；MCP 路径为 `<URL>/api/v1/mcp` |
| `OPSKEEPER_GATEWAY_KEY` | **调用 backend 工具时必需** | GatewayKey（Higress consumer 标识）。Worker 上由 qwenpaw 注入；外部客户端需自行注入。缺失时 `initialize` / `tools/list` 与全部 `eval.*`（fake 模式）仍可用，backend 类工具调用返回 `-32000` 并指明缺失的变量名 |
| `OPSKEEPER_TENANT_ID` | 可选 | tenant_id（默认 `default`） |
| `OPSKEEPER_TIMEOUT` | 可选 | HTTP timeout 秒（默认 `30`） |
| `OPSKEEPER_EVAL_BACKEND` | 可选 | eval 后端模式：`fake`（默认，进程内假后端，不访问外部服务，结果可重复）或 `real`（调用真实 opskeeper `/api/v1/mcp`，需要 `OPSKEEPER_GATEWAY_KEY`）。非法值报错并列出合法选项 |
| `OPSKEEPER_EVAL_TIMEOUT` | 可选 | `eval.run` 默认超时秒数（默认 `600`）；单次调用可用 `timeout` 参数覆盖，超时后该次运行终态为 `timeout` |
| `OPSKEEPER_LOG_LEVEL` | 可选 | 日志级别（默认 `INFO`，写 stderr；stdout 仅用于 JSON-RPC） |

## 支持的 JSON-RPC 方法

- `initialize` — MCP 协议握手
- `tools/list` — 返回工具目录
- `tools/call` — 调用工具（三路分发：backend 透传 `/api/v1/mcp`、plugin-native REST、plugin-local eval）

## 工具目录

### eval（plugin-local，进程内执行，不访问 backend）

| 工具 | 用途 | 关键参数 |
|---|---|---|
| `eval.list_scenarios` | 列出可执行的 eval 剧本（`name` + `description`） | 无 |
| `eval.run` | 异步启动一个剧本，立即返回 `run_id` 与初始状态，剧本在后台线程执行 | `scenario`（必填，取自 `eval.list_scenarios`）；`timeout`（可选，秒，默认取 `OPSKEEPER_EVAL_TIMEOUT`） |
| `eval.get_status` | 按 `run_id` 查询状态快照：`status`、`elapsed_seconds`、`completed`（已完成剧本列表） | `run_id`（必填） |
| `eval.get_report` | 按 `run_id` 取报告：JSON 主体（`summary` + 每剧本 `results`）与 markdown（`summary.md`） | `run_id`（必填） |

- `run_id` 格式 `YYYYMMDD-HHMMSS-xxxxxxxx`；状态取值 `pending` / `running` / `pass` / `fail` / `timeout` / `error` / `interrupted`。
- 同一剧本同时只允许一个运行实例：重复启动返回 `-32602`，`data` 中带既有 `run_id`。
- 未知 `scenario` 或未知 `run_id` → `-32602`。进程重启后内存状态丢失，`eval.get_status` 对旧 `run_id` 返回 `-32602`；`eval.get_report` 仍可从磁盘读取。
- 运行中调用 `eval.get_report` 返回已完成部分并标记 `still_running: true`；结束后读 `eval/reports/<run_id>/` 落盘报告（`<scenario>.json`、`summary.json`、`summary.md`；被中断的运行另有 `run.json`，其 `status` 以 `interrupted` 为准）。报告目录相对插件根目录解析。
- `real` 模式缺少 `OPSKEEPER_GATEWAY_KEY` → `eval.run` 返回 `-32000`，且不启动后台任务。

### 其它工具

backend 透传工具（`loop.investigate`、`metric.query`、`recovery.verify` 等）与 plugin-native 工具
（`hitl.decide`、`state.put`、`state.get`、`knowledge.write`）的完整清单以 `tools/list` 返回为准，
定义见 `tools.py`；这些工具需要 `OPSKEEPER_GATEWAY_KEY`。

## 外部 AI 客户端接入

`server.py` 是不依赖 AgentTeams 运行时的纯 stdio MCP server。外部客户端只需能执行
`python3`（标准库即可，无第三方依赖），并能把 `mcp/` 目录下的 `server.py` 以绝对路径拉起。
**不需要** AgentTeam 账号；只跑 eval 时甚至不需要 `OPSKEEPER_GATEWAY_KEY`（fake 模式）。

下文 `<PLUGIN>` 指 `plugins/opskeeper-teamharness` 的绝对路径，例如
`/abs/path/to/plugins/opskeeper-teamharness`。

### Claude Code

命令行一次性注册（推荐，`-s user` 写入 `~/.claude.json`，`-s project` 写入 `.mcp.json`）：

```bash
claude mcp add opskeeper-eval \
  -e OPSKEEPER_EVAL_BACKEND=fake \
  -e OPSKEEPER_EVAL_TIMEOUT=600 \
  -- python3 /abs/path/to/plugins/opskeeper-teamharness/mcp/server.py
```

或手工写入 `.mcp.json` / `~/.claude.json` 的 `mcpServers`：

```json
{
  "mcpServers": {
    "opskeeper-eval": {
      "command": "python3",
      "args": ["/abs/path/to/plugins/opskeeper-teamharness/mcp/server.py"],
      "env": {
        "OPSKEEPER_EVAL_BACKEND": "fake",
        "OPSKEEPER_EVAL_TIMEOUT": "600"
      }
    }
  }
}
```

### Codex CLI

`~/.codex/config.toml`：

```toml
[mcp_servers.opskeeper-eval]
command = "python3"
args = ["/abs/path/to/plugins/opskeeper-teamharness/mcp/server.py"]

[mcp_servers.opskeeper-eval.env]
OPSKEEPER_EVAL_BACKEND = "fake"
OPSKEEPER_EVAL_TIMEOUT = "600"
```

### 使用 real 模式

需要剧本访问真实 opskeeper 时，改 `OPSKEEPER_EVAL_BACKEND=real` 并补齐 backend 连接信息：

```json
{
  "mcpServers": {
    "opskeeper-eval": {
      "command": "python3",
      "args": ["/abs/path/to/plugins/opskeeper-teamharness/mcp/server.py"],
      "env": {
        "OPSKEEPER_EVAL_BACKEND": "real",
        "OPSKEEPER_BACKEND_URL": "https://opskeeper.example.com",
        "OPSKEEPER_GATEWAY_KEY": "<gateway-key>",
        "OPSKEEPER_TENANT_ID": "default"
      }
    }
  }
}
```

MCP 请求发往 `<OPSKEEPER_BACKEND_URL>/api/v1/mcp`，使用 Bearer GatewayKey + HMAC-SHA256 签名，
与 Worker 内的 stdio 客户端完全同一条路径。密钥只经环境变量注入，不会写入报告、日志或工具返回。

### 使用流程

```
eval.list_scenarios {}
   → {"scenarios": [{"name": "alert_storm", "description": "..."}, ...], "count": 3}

eval.run {"scenario": "alert_storm", "timeout": 600}
   → {"run_id": "20261126-153012-a1b2c3d4", "scenario": "alert_storm", "status": "pending",
      "timeout_seconds": 600, "report_dir": "<PLUGIN>/eval/reports/20261126-153012-a1b2c3d4"}

eval.get_status {"run_id": "20261126-153012-a1b2c3d4"}      # 轮询直到 status 进入终态
   → {"run_id": "20261126-153012-a1b2c3d4", "status": "running", "elapsed_seconds": 1.2,
      "completed": [], "timeout_seconds": 600, "started_at": "...", "error": null}

eval.get_report {"run_id": "20261126-153012-a1b2c3d4"}
   → {"run_id": "...", "status": "pass", "still_running": false, "results": [...],
      "summary": {"scenario_count": 1, "pass_count": 1, "fail_count": 0, ...},
      "markdown": "...", "report_dir": ".../eval/reports/20261126-153012-a1b2c3d4", "source": "disk"}
```

### fake 与 real 模式

| 模式 | `OPSKEEPER_EVAL_BACKEND` | 依赖 | 适用场景 |
|---|---|---|---|
| fake（默认） | 未设置或 `fake` | 无。剧本调用进程内假 opskeeper，不发起对外请求，结果可重复 | 本地开发、CI、对外部客户端做演示 |
| real | `real` | `OPSKEEPER_BACKEND_URL` + `OPSKEEPER_GATEWAY_KEY`（缺失时 `eval.run` 直接返回 `-32000`，不启动任务） | 对真实环境做端到端验证 |

两种模式下 `run_id`、状态机、报告目录结构与 `eval.get_report` 的返回形状完全一致，切换模式不需要改客户端。

## 安全

- 所有 backend 请求 HMAC-SHA256 签名（v1）
- Bearer GatewayKey 不在 log 中明文，也不出现在 eval 报告与工具返回中
- backend 调用的审计由 opskeeper 服务端负责（本 stdio server 不直接写审计）
