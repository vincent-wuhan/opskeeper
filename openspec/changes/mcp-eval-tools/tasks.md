# Tasks: mcp-eval-tools

> 实施顺序遵循 design.md 的 Migration Plan：先 runner 库化（纯提取，行为不变）→ EvalBackend 抽象 → MCP eval 路由与 4 工具 → 错误路径与无凭据启动 → 文档与验证。
> 所有改动集中在 `plugins/opskeeper-teamharness/`。每阶段可独立回滚。

## 1. Runner 库化重构（纯提取，行为不变）

- [x] 1.1 在 `eval/runner.py` 中为 `SCENARIOS` 注册表补充元信息（name/description/所需参数），实现可导入的 `list_scenarios() -> list[ScenarioMeta]`
- [x] 1.2 抽出 `run_scenario(name, backend, out_dir) -> ScenarioResult`：剧本函数签名从 `(backend_url, out_dir)` 改为接收 backend 客户端对象，内部断言逻辑不变
- [x] 1.3 抽出 `write_reports(results, out_dir) -> dict`：产出 `<scenario>.json` / `summary.json` / `summary.md`，与现有 CLI 产物结构一致
- [x] 1.4 `main()` 改为调用上述库 API，保留 `--scenario` / `--all` / `--out` 参数、默认时间戳目录与退出码语义（全部通过为 0，否则非 0）
- [x] 1.5 验证 CLI 兼容性：重构前后各执行一次 `python3 eval/runner.py --all`，比对各剧本断言明细与最终状态一致（spec「重构不改变断言结果」场景）——基准产物存 `/tmp/eval-baseline/`，逐字段比对一致；新增 `eval/test_runner_lib.py` 覆盖导入无副作用 / list_scenarios / write_reports

## 2. EvalBackend 抽象（fake / real 双模式）

- [ ] 2.1 定义 `EvalBackend` 协议：覆盖剧本实际用到的最小接口（MCP 工具调用 + 必要 REST 调用），位于 `eval/` 下独立模块
- [ ] 2.2 实现 `FakeEvalBackend`：包装现有 `FakeOpskeeperBackend` HTTP 假后端，改为每次运行创建独立实例（消除类级共享状态），行为与原 runner 内嵌用法一致
- [ ] 2.3 实现 `RealEvalBackend`：经 `OPSKEEPER_BACKEND_URL` + `/v1/mcp` JSON-RPC 调用真实后端，复用 `mcp/auth.py` 的 `sign_request`/`get_gateway_key`；凭据缺失时在启动运行前返回明确错误
- [ ] 2.4 接入 `OPSKEEPER_EVAL_BACKEND` 环境变量选择 `fake`（默认）/ `real`，并让 `run_scenario` 按 backend 类型路由

## 3. MCP server 集成（eval 路由 + 4 个工具）

- [ ] 3.1 `mcp/tools.py` 的 `TOOLS` 增加 4 个工具定义：`eval.list_scenarios` / `eval.run` / `eval.get_status` / `eval.get_report`（含 inputSchema：scenario、run_id、timeout、backend 可选参数）
- [ ] 3.2 `mcp/names.py` 新增 eval 工具的 plugin-local 路由登记（`kind: "eval"` 分支），与 `PLUGIN_NATIVE` 风格一致；`eval.*` 不进入 `NAME_REMAP` 透传
- [ ] 3.3 `mcp/server.py` `handle_tools_call` 增加 eval 分支：`eval.*` 工具在插件进程内处理，不访问 backend
- [ ] 3.4 实现进程内 `RunRegistry`（dict + lock）：`run_id`（`{timestamp}-{short_uuid}`）、状态机 `pending/running/pass/fail/timeout/error/interrupted`、后台 daemon 线程执行剧本
- [ ] 3.5 `eval.run` 校验剧本名（未知名返回 JSON-RPC `-32602` 且不启动任务），启动后台执行并立即返回 `run_id`；支持 timeout 参数，超时最终状态为 `timeout`
- [ ] 3.6 实现 `eval.get_status`（内存查运行中，未知 run_id 返回 `-32602`）与 `eval.get_report`（运行中返回已完成部分并标注未结束；结束后读 `eval/reports/<run_id>/` 磁盘报告，JSON 主体 + markdown 字段）
- [ ] 3.7 server 退出钩子：仍有 running 任务时标记 `interrupted` 并落盘增量报告
- [ ] 3.8 fake 模式下并发保护：同一剧本同时只允许一个运行实例（串行锁或队列），报告目录按 run_id 隔离

## 4. 无凭据独立启动与错误路径（D6）

- [x] 4.1 `mcp/server.py` backend 透传路径缺 `OPSKEEPER_GATEWAY_KEY` 时返回 JSON-RPC `-32000` 明确错误（调用期报错，进程保持存活）
- [x] 4.2 移除/放宽启动期对 GatewayKey 的强依赖：无 key 环境下 `initialize` 与 `tools/list` 正常响应，且 `tools/list` 包含全部 eval 工具（spec「无 GatewayKey 启动」场景）
- [ ] 4.3 real 模式缺凭据时的 `eval.run` 前置校验：返回明确错误且不启动后台任务（spec「real 模式下缺少凭据」场景）

## 5. 测试对齐与文档

- [ ] 5.1 更新 `mcp/test_alignment.py`：工具目录一致性期望纳入 4 个 eval 工具，路由断言保持 eval 与 native/透传三类划分一致
- [ ] 5.2 新增 eval 工具端到端测试：经 stdio JSON-RPC 往返（initialize → tools/list → eval.list_scenarios → eval.run → 轮询 eval.get_status → eval.get_report），覆盖未知剧本名、未知 run_id、超时路径
- [ ] 5.3 同步 `plugin.yaml` 版本号与描述、`mcp/README.md` 工具表、`eval/` 使用文档（外部 AI 客户端接入示例：Claude Code / Codex stdio MCP 配置片段）
- [ ] 5.4 全量验证：`python3 -m pytest plugins/opskeeper-teamharness`、`python3 eval/runner.py --all`、`openspec validate mcp-eval-tools` 全部通过

## 6. 验收对照（spec scenario 覆盖检查）

- [ ] 6.1 逐条核对 `specs/mcp-eval-tools/spec.md` 的 7 条 requirement / 21 个 scenario，在变更说明中标注每条由哪个测试或行为覆盖
