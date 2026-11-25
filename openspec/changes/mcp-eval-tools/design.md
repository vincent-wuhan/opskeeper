# Design: mcp-eval-tools

## Context

opskeeper-teamharness 插件自带一个自实现的 stdio MCP server（`mcp/server.py`，501 行，JSON-RPC 2.0 over stdio），当前把 Worker（qwenpaw）的工具调用代理到 opskeeper backend 的 `/api/v1/mcp`（Bearer GatewayKey + HMAC-SHA256 签名，见 `mcp/auth.py:81`），另有一组 plugin-native 工具（hitl.decide / state.put / state.get / knowledge.write / incident.record / incident.timeline）路由到 backend 的 REST 端点（`mcp/names.py:82`）。

测试评估能力在 `eval/runner.py`（437 行）：3 个剧本（alert_storm / rca_loop / recovery_verify），内含一个 fake opskeeper backend（`eval/runner.py:67`）和内嵌的 unittest 断言，产出 `summary.json` / `summary.md` / `<scenario>.json` 报告到 `eval/reports/<timestamp>/`。它是纯脚本（`main()` + argparse），无法被 MCP server import 调用。

诉求：让外部 AI（Codex CLI / Claude Code 等 MCP 客户端）通过 MCP 接入 opskeeper 执行 AI 驱动的测试。

约束：
- MCP server 当前假定运行在 AgentTeams Worker 容器里，依赖 `OPSKEEPER_GATEWAY_KEY` 等环境变量，`get_gateway_key()` 缺 key 直接抛异常。
- MCP 是请求-响应模型，而 eval 剧本是长时任务。
- `mcp/test_alignment.py`（786 行）已有工具目录一致性测试，新增工具需保持通过。

## Goals / Non-Goals

**Goals:**
- 在现有 stdio MCP server 上新增 4 个 eval 类工具，使外部 MCP 客户端可发现剧本、启动执行、查状态、取报告。
- `eval.run` 异步返回 `run_id`，长任务不阻塞 MCP 响应。
- runner 从「脚本」重构为「可被 import 的库 + 保留原 CLI 行为」。
- 支持两种后端模式：fake（默认，离线可重复、CI 可跑）与 real（连真实 opskeeper）。
- MCP server 在无 GatewayKey 的场景下仍可启动并提供 eval 工具（本地/CI/外部客户端直连）。

**Non-Goals:**
- 不改 backend Go 侧 `/v1/mcp` 的工具集与鉴权协议。
- 不做 SSE / 长连接流式推送（stdio MCP 下用轮询替代）。
- 不替换现有 `cmd/opskeeper-eval` Go 评估入口。
- 不实现通用的「任意脚本执行」工具（仅白名单剧本）。

## Decisions

### D1: eval 工具作为第三类路由（plugin-local），而非 backend 透传
在 `mcp/names.py` 现有二分法（plugin-native → backend 透传）之外，新增 `kind: "eval"` 分支，在 `mcp/server.py:311 handle_tools_call` 的 plugin-native 分支中优先判定。

*理由*：eval 剧本在插件进程内执行，不需要 backend 提供 eval 工具；backend 也无从得知本地剧本清单。沿用现有 `PLUGIN_NATIVE` 字典 + `is_plugin_native()` 的路由风格，保持一致性。

*备选*：(a) 在 Go backend 侧实现 eval 工具 → 需要跨语言双份剧本逻辑，且 plugin 端 CI 独立性丧失；(b) 独立起一个 eval 专用 MCP server → 客户端需配置两个 server，违背「一个入口」目标。

### D2: run_id + 进程内注册表 + 磁盘报告双写
`eval.run` 生成 `run_id`（`{timestamp}-{short_uuid}`），在进程内 `RunRegistry`（dict + lock）记录状态（pending/running/pass/fail/timeout/error），剧本在后台 daemon 线程执行；执行结果同时写盘到 `eval/reports/<run_id>/`（`<scenario>.json` + `summary.json` + `summary.md`，与现有 CLI 输出格式一致）。

*理由*：MCP 请求-响应模型不适合长任务；磁盘报告与现有 CLI 产物同构，便于 CI 归档和人工复查。内存注册表只用于状态查询，进程重启后状态丢失但历史报告仍可从 `run_id` 路径读到。

*备选*：纯磁盘状态文件 → 每次状态查询都要读盘且需处理并发写；放弃状态只保留报告 → 客户端无法区分「还在跑」和「已失败」。

### D3: 工具名定为 `eval.list_scenarios` / `eval.run` / `eval.get_status` / `eval.get_report`
*理由*：与既有 `namespace.method` 命名一致（loop.* / incident.* / host.*）。原提案中的 `eval.stream_status` 改名为 `eval.get_status`：stdio MCP 不支持服务端主动推送流，返回的是状态快照，命名应体现「查询」语义而非「流」。

### D4: runner 重构为「库 + CLI 双入口」，且不破坏既有行为
`eval/runner.py` 保留 `main()` 与 argparse（`--scenario` / `--all` / `--out`），新增可导入 API：
- `list_scenarios() -> list[ScenarioMeta]`
- `run_scenario(name, backend, out_dir) -> ScenarioResult`
- `write_reports(results, out_dir) -> dict`（summary.json / summary.md）

剧本函数签名从 `(backend_url, out_dir)` 改为接收一个 backend 客户端对象。

*理由*：`python3 eval/runner.py --all` 的既有用法与产出目录结构必须保持不变（CI 已有依赖）。

### D5: 引入 `EvalBackend` 抽象，支持 fake / real 两种实现
- `FakeEvalBackend`：复用现有 `FakeOpskeeperBackend`（`eval/runner.py:67`），进程内 HTTP，行为不变。
- `RealEvalBackend`：调用真实 opskeeper `/api/v1/mcp`，用 `mcp/auth.py:sign_request` 签名，URL/租户取自 `OPSKEEPER_BACKEND_URL` / `OPSKEEPER_TENANT_ID`。

后端模式由环境变量 `OPSKEEPER_EVAL_BACKEND=real|fake` 决定（默认 fake）。real 模式缺少 GatewayKey 时，`eval.run` 返回明确错误而非崩溃。

*理由*：现有剧本大部分断言是纯逻辑（safety level 解析、dedup 计数），fake 模式足以覆盖；real 模式验证端到端路径。剧本内真正需要后端的调用（recovery.verify / knowledge.query）才走 backend 客户端。

### D6: MCP server 在缺 GatewayKey 时不崩溃
`handle_tools_call` 中 backend 透传路径在缺 key 时返回 `-32000` 明确错误（而不是在 import/启动期抛异常），启动期健康检查对 eval-only 场景可跳过。

*理由*：外部 MCP 客户端（Codex/Claude Code）本地直连时通常没有 GatewayKey，只想用 eval 工具；启动即崩会让「接入外部 AI」这个核心目标失败。

## Risks / Trade-offs

- [真后端模式下剧本断言不再确定（依赖真实指标与时序）] → real 模式仅启用显式 opt-in（`OPSKEEPER_EVAL_BACKEND=real`），默认仍为 fake；real 模式剧本失败标注为「环境相关」而非代码回归。
- [后台线程在 MCP server 退出时被强杀，报告不完整] → 剧本执行期间写盘增量结果；server 退出时若有 running 任务，标记为 `interrupted` 并落盘。
- [并发 eval 互相干扰（fake backend 是类级共享状态）] → fake backend 状态改为每次运行独立实例；同一时间同一剧本串行执行。
- [新增工具破坏 `mcp/test_alignment.py` 一致性断言] → 同步更新测试期望；工具目录与 names 路由必须一致。
- [报告目录无限增长] → 默认保留最近 N 次（可配），旧目录不自动删除（避免误删 CI 产物）。
- [内存注册表无持久化，跨进程查不到状态] → `eval.get_report` 允许仅凭 run_id 从磁盘读历史报告。

## Migration Plan

1. 先重构 runner（纯提取，不改行为），跑 `python3 eval/runner.py --all` 比对产物一致 → 可独立回滚。
2. 再加 `EvalBackend` 抽象与 fake/real 两种实现，默认 fake，行为不变。
3. 再加 `eval` 路由分支与 4 个工具，`mcp/test_alignment.py` 同步更新。
4. 最后补真后端模式与错误路径。

回滚：全部改动集中在 `plugins/opskeeper-teamharness/`，逐文件回退即可，无数据迁移。

## Open Questions

- real 模式是否需要为每个剧本单独的可观测性开关（如只跑 recovery_verify）？暂定用 `--scenario` 等价参数 + 环境变量组合。
- 外部客户端是否需要 `eval.get_report` 返回 Markdown（`summary.md`）而非仅 JSON？暂定两者都返回（JSON 主体 + markdown 字段）。
