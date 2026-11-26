# Spec 覆盖对照：mcp-eval-tools

> 对应 tasks.md 6.1。逐条核对 `specs/mcp-eval-tools/spec.md` 的 7 条 requirement 与其下全部 scenario，
> 标注由哪个测试或行为覆盖。测试名均来自实际文件（`grep -n "def test_"`），路径相对 `plugins/opskeeper-teamharness/`。
>
> **数量说明**：spec.md 实际包含 **7 条 requirement / 18 个 scenario**
> （2 + 3 + 3 + 3 + 3 + 2 + 2）。tasks.md 写的「21」与实际不符，本文按 spec.md 原文逐条对照，不作凑数。
>
> **套件规模**（实测 `def test_` 计数）：`mcp/test_eval_tools.py` 39、`mcp/test_eval_e2e.py` 8、
> `mcp/test_no_credentials.py` 6、`mcp/test_alignment.py` 44、`eval/test_runner_lib.py` 10 + `eval/test_backend.py` 20（合计 30）。
> tasks.md 记录的 `test_no_credentials.py`「9」为过时数字。

## 结论

**18 / 18 scenario 有测试或可验证行为覆盖**，其中 16 条由自动化测试直接断言；
2 条为部分覆盖（行为存在，但其中一个子句没有自动化断言），见下方「缺口」。

图例：✅ 自动化测试直接断言　🟡 部分：主路径有测试，个别子句仅由代码路径保证／人工验证

## R1 外部 AI 客户端可发现可用测试剧本

| Scenario | 覆盖 | 证据 |
|---|---|---|
| 列出演本清单 | ✅ | e2e `mcp/test_eval_e2e.py::EvalHappyPathTests::test_initialize_list_run_poll_report_matches_disk`（经 stdio 调 `eval.list_scenarios`，断言 `name` 列表与 `count`，每项含非空 `description`）；单元 `mcp/test_eval_tools.py::ListScenariosTests::test_list_scenarios_returns_three`；**「name 与 eval.run 可接受的一致」**由 `mcp/test_eval_tools.py::ListScenariosTests::test_list_scenarios_names_match_run_accepted_names` 断言（对每个列出的 name 调 `eval.run` 不报错）；底层 `eval/test_runner_lib.py::ListScenariosTest::test_returns_three_scenarios_matching_registry_keys`、`::test_every_scenario_has_non_empty_description`、`::test_scenarios_and_descriptions_registries_do_not_drift` |
| 剧本清单为空时 | 🟡 | 行为保证：`mcp/eval_tools.py::handle_list_scenarios` 对 `runner.list_scenarios()` 做 list-comprehension 后返回 `{"scenarios": [...], "count": len(...)}`，注册表为空时自然返回 `[]` / `count: 0`，无任何非空断言或分支会报错。**没有**以空注册表为前提的自动化测试（现有测试全部针对 3 个内置剧本）。见缺口 G1 |

## R2 剧本可通过 MCP 异步启动

| Scenario | 覆盖 | 证据 |
|---|---|---|
| 启动单个剧本 | ✅ | `mcp/test_eval_tools.py::RunValidationTests::test_run_returns_run_id_immediately`（立即返回 `run_id` 与初始状态，不等剧本结束）；`::test_run_id_format`（`YYYYMMDD-HHMMSS-xxxxxxxx`）；后台继续执行由 `mcp/test_eval_tools.py::StatusAndReportTests::test_get_status_after_completion` 与 e2e happy path（轮询到 `pass`）共同证明 |
| 剧本名未知 | ✅ | e2e `mcp/test_eval_e2e.py::EvalValidationTests::test_unknown_scenario_returns_32602_and_starts_nothing`（stdio 往返，`-32602`，消息指明未知名，无后台任务）；单元 `mcp/test_eval_tools.py::RunValidationTests::test_unknown_scenario_returns_32602_and_starts_nothing`（断言 `REGISTRY._runs` 为空且无报告目录）；`::test_missing_scenario_param_returns_32602` |
| 剧本执行超时 | ✅ | e2e `mcp/test_eval_e2e.py::EvalTimeoutTests::test_tiny_timeout_ends_in_timeout_and_report_agrees`；单元 `mcp/test_eval_tools.py::TimeoutTests::test_slow_scenario_ends_in_timeout`，以及边界：`::test_fast_scenario_within_budget_is_not_marked_timeout`、`::test_late_finishing_thread_does_not_overwrite_timeout`、`::test_late_scheduled_supervisor_marks_over_budget_run_as_timeout`、`::test_late_scheduled_supervisor_when_worker_finished_over_budget`、`::test_worker_finishing_within_budget_is_never_marked_timeout`、`::test_worker_dies_without_result_within_budget_is_error_not_timeout`、`::test_default_timeout_from_env`（`OPSKEEPER_EVAL_TIMEOUT` 默认 600） |

## R3 可查询运行状态

| Scenario | 覆盖 | 证据 |
|---|---|---|
| 查询进行中的运行 | ✅ | e2e happy path `test_initialize_list_run_poll_report_matches_disk` 的 `_wait_terminal` 轮询过程，断言终态快照含 `status` / `elapsed_seconds` / `completed` / `error`；`mcp/test_eval_tools.py::StatusAndReportTests::test_get_status_after_completion`。状态取值限定于 7 个值由 `mcp/eval_tools.py::TERMINAL_STATES` ∪ `ACTIVE_STATES` 定义，终态不可被改写由 `mcp/test_eval_tools.py::RegistryUnitTests::test_finish_does_not_overwrite_terminal_state` 保证 |
| 查询不存在的 run_id | ✅ | e2e `mcp/test_eval_e2e.py::EvalValidationTests::test_unknown_run_id_returns_32602_for_status_and_report`；单元 `mcp/test_eval_tools.py::StatusAndReportTests::test_get_status_unknown_run_id_returns_32602` |
| 进程重启后查询状态 | ✅ | e2e `mcp/test_eval_e2e.py::EvalValidationTests::test_after_server_restart_status_is_32602_but_report_reads_from_disk`（真实拉起两个 server 进程：第二个进程对旧 `run_id` 调 `eval.get_status` 得 `-32602`，且其后 `initialize` / `tools/list` / `eval.get_report` 仍正常——即「不影响其他功能」）；单元 `mcp/test_eval_tools.py::StatusAndReportTests::test_get_status_after_restart_returns_32602` |

## R4 可获取测试报告

| Scenario | 覆盖 | 证据 |
|---|---|---|
| 获取已完成运行的报告 | ✅ | e2e happy path `test_initialize_list_run_poll_report_matches_disk`（断言每剧本 `status` / `duration_seconds` / `assertions` / `metrics`，汇总 `pass_count` / `fail_count`，且 payload 与磁盘 `summary.json` / `summary.md` / `<scenario>.json` 逐字段一致）；单元 `mcp/test_eval_tools.py::StatusAndReportTests::test_get_report_after_completion_has_summary_and_markdown`、`::test_get_report_historical_run_id_from_disk_only` |
| 获取运行中的报告 | ✅ | `mcp/test_eval_tools.py::StatusAndReportTests::test_get_report_while_running_marks_still_running`（返回已完成部分 + `still_running`）；退出时的增量报告由 `mcp/test_eval_tools.py::InterruptedFlushTests::test_exit_flush_includes_partial_results` 覆盖 |
| 报告落盘 | ✅ | e2e happy path 断言 `report_dir == eval/reports/<run_id>/` 且三个文件内容与返回一致；`mcp/test_eval_tools.py::StatusAndReportTests::test_get_report_after_completion_has_summary_and_markdown`；文件集由 `eval/test_runner_lib.py::WriteReportsTest::test_produces_per_scenario_and_summary_files`、`::test_write_reports_creates_missing_out_dir`；中断运行额外写 `run.json`：`mcp/test_eval_tools.py::InterruptedFlushTests::test_exit_flush_writes_reports_and_run_json_for_mid_run`、`::test_exit_flush_writes_run_json_even_if_runner_fails_to_load`，子进程级 `mcp/test_eval_tools.py::SigtermSubprocessTests::test_sigterm_during_running_eval_writes_interrupted_run_json`，重启后读取 `::test_get_report_after_restart_shows_interrupted_from_run_json` |

## R5 支持 fake 与 real 两种后端模式

| Scenario | 覆盖 | 证据 |
|---|---|---|
| 默认使用 fake 后端 | ✅ | `eval/test_backend.py::ModeSelectionTest::test_default_env_is_fake`（未设置 / 空串 / `fake` 均得到 `FakeEvalBackend`）；**不发起对外部 opskeeper 的调用**：`FakeEvalBackend` 在进程内起 HTTP 假后端，`eval/test_backend.py::FakeBackendStateTest::test_fake_call_tool_round_trips_known_tools`；e2e 全部 eval 用例在无 `OPSKEEPER_BACKEND_URL` 指向真实后端的环境下跑通到 `pass`。**结果可重复**：`eval/test_backend.py::TwoRunsDoNotShareStateTest::test_two_consecutive_recovery_verify_runs_do_not_share_state`（两次运行断言明细逐字段一致）+ `::FakeBackendStateTest::test_fake_state_is_per_instance_over_http`、`::test_fake_handler_has_no_class_level_mutable_state`（消除类级共享状态） |
| real 模式下缺少凭据 | ✅ | `mcp/test_eval_tools.py::RealBackendCredentialTests::test_real_mode_without_key_returns_32000`（`-32000`，消息含 `OPSKEEPER_GATEWAY_KEY`，`REGISTRY._runs` 为空、无报告目录）；e2e `mcp/test_eval_e2e.py::EvalNoCredentialsTests::test_real_mode_without_key_rejects_run_before_starting`；CLI 侧同义 `eval/test_backend.py::RealBackendCredentialTest::test_real_without_key_fails_before_any_http`、`::CliRoutingTest::test_main_real_without_key_returns_nonzero_without_report_dir` |
| real 模式调用后端 | ✅ | **单元级**：`eval/test_backend.py::RealBackendCallTest::test_real_call_tool_sends_signed_jsonrpc`——用记录服务器断言请求 `POST /api/v1/mcp`、`Authorization: Bearer <key>`、`x-opskeeper-tenant`、`x-opskeeper-version`，且 `x-opskeeper-signature` 可用 `HMAC-SHA256(key, ts + "." + sha256(body))` 独立复算一致；路径正确性另由 `::McpRpcPathTest::test_module_constant_is_the_server_mount_path`（`= /api/v1/mcp`）、`::test_fake_and_real_backends_share_the_same_rpc_path`、`::test_matches_production_stdio_client_mcp_server_py`，以及 `::RealBackendCallTest::test_real_call_to_wrong_path_is_404_not_silently_accepted` 保证。错误路径 `::test_real_unreachable_port_fails_fast`、`::test_real_http_4xx_and_jsonrpc_error_surface_as_backend_call_error`。**说明**：此处覆盖到「已签名请求到达 opskeeper HTTP 端点」这一层，由单元测试以本地 recording server 完成；没有针对真实部署 opskeeper 的 e2e（属集成环境范畴，见缺口说明 G3） |

> 路径勘误：spec 原文写 `/v1/mcp`，服务端实际挂载点是 `/api/v1/mcp`（`core/manager/server/mcp/http.go` `r.Post("/v1/mcp")` 挂在 `mux.Route("/api")` 之下）。`mcp/server.py` 与 `eval/backend.py::MCP_RPC_PATH` 均使用 `/api/v1/mcp`，并有测试 `test_matches_production_stdio_client_mcp_server_py` 防回归。

## R6 MCP server 可在无 AgentTeams 运行时下独立启动

| Scenario | 覆盖 | 证据 |
|---|---|---|
| 无 GatewayKey 启动 | ✅ | `mcp/test_no_credentials.py::NoCredentialsStartupTests::test_initialize_and_tools_list_work_without_key`（无 key 环境 `initialize` / `tools/list` 正常，且含全部 4 个 eval 工具）；e2e `mcp/test_eval_e2e.py::EvalNoCredentialsTests::test_no_key_lists_eval_tools_and_rejects_backend_passthrough`。eval 工具在目录中另由 `mcp/test_alignment.py::ToolCatalogConsistencyTests::test_eval_tools_in_catalog`、`::test_eval_tool_schemas`、`mcp/test_alignment.py::EvalRoutingTests::test_eval_tools_registered` 断言 |
| 无凭据调用 backend 工具 | ✅ | `mcp/test_no_credentials.py::NoCredentialsBackendCallTests::test_backend_calls_rejected_with_32000_and_server_survives`（多个 backend 工具均 `-32000` 且指明缺失凭据，进程存活继续响应）；兜底 `::MissingCredentialsBackstopTests::test_unguarded_backend_call_maps_to_32000_not_internal_error`、`::test_backstop_never_logs_a_key_value`、`::test_missing_credentials_error_is_a_runtime_error_subclass`；e2e `EvalNoCredentialsTests::test_no_key_lists_eval_tools_and_rejects_backend_passthrough`（同一进程内 backend 透传被拒后 eval 工具仍可用）；有 key 时主路径不受影响 `::WithKeyNormalPathIntactTests::test_passthrough_attempts_backend_and_fails_with_connection_error` |

## R7 既有 CLI 用法与产物保持兼容

| Scenario | 覆盖 | 证据 |
|---|---|---|
| CLI 跑全部剧本 | 🟡 | e2e `mcp/test_eval_e2e.py::CliCompatTests::test_runner_all_exits_zero_and_writes_reports_to_default_dir`（`python3 eval/runner.py --all`，cwd=插件目录：退出码 0、恰好新建一个默认时间戳目录、3 个剧本各一个 JSON + `summary.json` + `summary.md`，且与 MCP `eval.get_report` 的 summary 同构）。**「否则非 0」**：`eval/runner.py::main` 末尾 `return 0 if summary["fail_count"] == 0 else 1`——失败→1 的分支没有自动化测试（fake 模式下 3 个剧本恒通过，无法自然触发）；real 模式缺凭据→退出码非 0 已由 `eval/test_backend.py::CliRoutingTest::test_main_real_without_key_returns_nonzero_without_report_dir` 覆盖。见缺口 G2 |
| 重构不改变断言结果 | 🟡 | tasks 1.5 已执行：重构前后各跑一次 `--all`，基准产物存 `/tmp/eval-baseline/20261126-125929/`（含 3 个剧本 JSON + summary），逐字段比对一致（一次性人工比对，**非**常驻自动化测试）。常驻的可重复性由 `eval/test_backend.py::TwoRunsDoNotShareStateTest::test_two_consecutive_recovery_verify_runs_do_not_share_state`（两次运行断言逐字段相同）与 `eval/test_runner_lib.py::RunScenarioTest::test_scenario_backend_slot_is_eval_backend_not_a_placeholder` 间接保证。见缺口 G2 说明 |

## 缺口

以下 scenario 主路径均有测试，但有一个子句**没有自动化断言**。均不阻塞本次变更；如需补齐，建议如下。

| # | Scenario | 缺什么 | 建议补法 |
|---|---|---|---|
| G1 | R1 剧本清单为空时 | 没有「注册表为空 → 返回 `[]`」的测试。行为由 `handle_list_scenarios` 的无分支 list-comprehension 保证 | 在 `mcp/test_eval_tools.py::ListScenariosTests` 加一例：用 `unittest.mock.patch` 把 `_StubRunner.list_scenarios` 改为返回 `[]`，断言 `{"scenarios": [], "count": 0}` 且无 `error` |
| G2 | R7 CLI 跑全部剧本（「否则非 0」子句） | 没有测试断言「有剧本失败时 `--all` 退出码非 0」。代码路径 `return 0 if fail_count == 0 else 1` 存在但未被执行到 | 在 `mcp/test_eval_e2e.py::CliCompatTests` 或 `eval/test_backend.py::CliRoutingTest` 加一例：用 stub backend 让某剧本断言失败，断言 `returncode == 1` 且报告仍落盘 |
| G2' | R7 重构不改变断言结果 | 等价性是重构时的一次性人工比对（产物在 `/tmp`，非持久证据）；没有常驻测试对照「重构前」的固定基线 | 把 `/tmp/eval-baseline/20261126-125929/` 的 3 个剧本 JSON（剔除 `started_at` / `duration_seconds`）固化为 golden fixture，在 `eval/test_runner_lib.py` 加一例比对 `run_scenario` 输出 |
| G3 | R5 real 模式调用后端（环境层面） | 单元级已充分覆盖（recording server 验路径 / 签名 / 头）。**没有**对真实部署 opskeeper 的 e2e——这需要集成环境与凭据，按 spec「fixture-based tests that do not call live providers」的仓库约定也不应进入 CI | 不补 CI 测试。可选项：在 README 的 real 模式段落补一条手工验证步骤（`OPSKEEPER_EVAL_BACKEND=real python3 eval/runner.py --scenario recovery_verify`），本次未加以保持 scope |

### 非缺口但值得知道的边界

- **R3「不影响其他功能」**：e2e restart 测试在 `-32602` 之后于同一进程继续调用了 `initialize` / `tools/list` / `eval.get_report`，均已断言成功，覆盖完整。
- **同一剧本并发冲突 → `-32602` 带 `data.run_id`** 不在 spec 中，属 tasks 3.8 的实现要求，由 `mcp/test_eval_tools.py::RunValidationTests::test_same_scenario_cannot_run_twice_concurrently` 与 `::RegistryUnitTests::test_conflict_when_scenario_already_running` 覆盖，一并列出以便追溯。
- **`interrupted` 状态 / SIGTERM 落盘**（tasks 3.7）不在 spec 中，由 `InterruptedFlushTests`（8 例）+ `SigtermSubprocessTests`（1 例）+ `::test_sigterm_handler_installed_lazily_on_first_run` 覆盖。
