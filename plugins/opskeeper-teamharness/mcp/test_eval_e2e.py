#!/usr/bin/env python3
"""eval 工具端到端测试（openspec change `mcp-eval-tools` task 5.2）。

把 ``mcp/server.py`` 作为**真实子进程**拉起，经 stdin/stdout 逐条 JSON-RPC 往返，锁定
只有跨进程才能验证的契约——``test_eval_tools.py`` 是进程内直接调 ``eval_tools.handle_*``，
看不到这些：

  a) 正常链路：initialize → tools/list（含 4 个 eval.* 工具）→ eval.list_scenarios（3 个剧本）
     → eval.run(alert_storm) 立即返回 run_id → 轮询 eval.get_status 到终态 pass
     → eval.get_report 的 payload（results/summary/markdown/report_dir/still_running/source=disk）
     与磁盘 ``eval/reports/<run_id>/`` 下的 ``<scenario>.json`` / ``summary.json`` / ``summary.md``
     逐字段一致；4 个 eval 工具都计入 metrics
  b) 未知剧本名 → -32602 且信息列出全部可用名；**不**新建报告目录（没有后台任务被启动）
  c) 未知 run_id → eval.get_status / eval.get_report 均 -32602；
     进程重启后：旧 run_id 的 get_status → -32602，get_report 仍能从磁盘读到（source=disk）
  d) 超时路径：eval.run(alert_storm, timeout=0.001) → 终态 timeout（error 含 exceeded timeout），
     报告 status 同为 timeout（不会被 summary 推导成 pass），且最终落盘
  e) 无 OPSKEEPER_GATEWAY_KEY：initialize / tools/list 正常且含 4 个 eval 工具，eval.list_scenarios
     可用，backend 透传（loop.investigate）→ -32000，进程存活；
     real 模式缺 key → eval.run -32000 且不启动（前置校验，不发网络请求）
  f) CLI 兼容：``python3 eval/runner.py --all``（cwd=插件目录）退出码 0，默认时间戳目录产出 3 类报告，
     summary 结构与 MCP 报告同构

外部服务：一律 fake 模式（``OPSKEEPER_EVAL_BACKEND=fake``，进程内 HTTP 假后端），显式写死、
不继承 shell 里的 real；(e) 的 real 模式用例只走到缺 key 的前置校验，不发起任何网络请求。

报告目录：server 子进程把 ``eval/reports`` 解析到插件目录下（``eval_tools.REPORTS_DIR``），
无法重定向——本测试在 tearDown 里删除自己创建的 ``eval/reports/<run_id>/`` 目录，并在
「不该产生目录」的用例里比对目录清单前后一致。

stdout 纯净性：每次往返都对响应行 ``json.loads``；进程退出后再把 stdout 剩余字节读干，必须为空
——日志 / 后台线程输出一旦漏到 JSON-RPC 通道，外部 AI 客户端就会解析失败。

复用 ``test_no_credentials.py`` 的 ``StdioServer`` / ``_rpc`` / ``_env`` / ``_final_metrics``
（select + deadline 的逐条往返，杜绝挂起）。同一文件兼容两种运行方式：
    python3 -m pytest plugins/opskeeper-teamharness/mcp/test_eval_e2e.py -q
    python3 -m unittest discover -s plugins/opskeeper-teamharness/mcp
"""
from __future__ import annotations

import itertools
import json
import os
import re
import shutil
import subprocess
import sys
import time
import unittest
from pathlib import Path

HERE = os.path.dirname(os.path.abspath(__file__))
PLUGIN_ROOT = Path(HERE).resolve().parent
REPORTS_DIR = PLUGIN_ROOT / "eval" / "reports"

# mcp/ 不是 package，与 test_no_credentials.py / test_eval_tools.py 做法一致
sys.path.insert(0, HERE)

from test_no_credentials import (  # noqa: E402
    PER_REQUEST_TIMEOUT,
    StdioServer,
    _env,
    _final_metrics,
    _rpc,
    _tool_names,
)

EVAL_TOOLS = ("eval.list_scenarios", "eval.run", "eval.get_status", "eval.get_report")
EXPECTED_SCENARIOS = ("alert_storm", "rca_loop", "recovery_verify")

# spec 契约（独立于 eval_tools 内部常量的 oracle）：状态取值限定于这 7 个
TERMINAL_STATES = frozenset({"pass", "fail", "timeout", "error", "interrupted"})
ACTIVE_STATES = frozenset({"pending", "running"})

RUN_ID_RE = re.compile(r"^\d{8}-\d{6}-[0-9a-f]{8}$")  # MCP run_id：时间戳 + 8 位 hex
CLI_DIR_RE = re.compile(r"^\d{8}-\d{6}$")  # CLI 默认时间戳目录：无 hex 后缀

POLL_INTERVAL = 0.02
TERMINAL_WAIT = 30.0  # 真实剧本在百毫秒量级；给足余量，但绝不无限等
CLI_TIMEOUT = 120.0
EXIT_WAIT = 10.0


def _eval_env(**overrides) -> dict[str, str]:
    """无 GatewayKey + 不可达 backend 的基础环境（``_env``），再固定 eval 侧。

    fake 模式显式写死（不继承 shell 里可能残留的 real），默认超时不被
    ``OPSKEEPER_EVAL_TIMEOUT`` 污染；调用方的 overrides 最后生效。
    """
    env = _env()
    env["OPSKEEPER_EVAL_BACKEND"] = "fake"
    env.pop("OPSKEEPER_EVAL_TIMEOUT", None)
    env.update(overrides)
    return env


class _Session(StdioServer):
    """``StdioServer`` + e2e 需要的两点扩展。

    1. ``close()`` 幂等：辅助方法遇到「无响应」会先 close() 取 stderr 再 fail，测试的
       finally 里还会再 close 一次；
    2. 进程退出后把 stdout 剩余字节读干（基类直接关掉管道）：正常必须为空——任何多余的行
       都意味着日志或后台线程输出漏进了 JSON-RPC 通道。
    """

    def __init__(self, env: dict[str, str]):
        super().__init__(env)
        self.env = env
        self._closed: tuple[int, str] | None = None
        self.stdout_leftover: list[str] = []

    def close(self, timeout: float = EXIT_WAIT) -> tuple[int, str]:
        if self._closed is None:
            self._closed = self._close(timeout)
        return self._closed

    def _close(self, timeout: float) -> tuple[int, str]:
        proc = self.proc
        if proc.poll() is None:
            try:
                proc.stdin.close()
                proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
        # 进程已退出：stdout 写端已关闭，read() 立刻到 EOF，不会阻塞
        raw = proc.stdout.read() if proc.stdout is not None else b""
        self.stdout_leftover = [ln for ln in raw.decode(errors="replace").splitlines() if ln.strip()]
        stderr = proc.stderr.read().decode(errors="replace") if proc.stderr is not None else ""
        for stream in (proc.stdin, proc.stdout, proc.stderr):
            if stream is not None:
                try:
                    stream.close()
                except OSError:
                    pass
        return proc.returncode, stderr


class EvalE2ETestCase(unittest.TestCase):
    """公共基类：请求 id 计数、报告目录清理、逐条往返辅助。"""

    def setUp(self):
        self._ids = itertools.count(1)
        self._created_dirs: list[str] = []  # 本用例创建的 eval/reports/<dir>，tearDown 删除
        self._reports_before = self._report_entries()

    def tearDown(self):
        for name in self._created_dirs:
            path = REPORTS_DIR / name
            # 只删 REPORTS_DIR 直属、名字安全的目录——绝不递归删到别处
            if path.parent == REPORTS_DIR and re.fullmatch(r"[A-Za-z0-9-]+", name) and path.is_dir():
                shutil.rmtree(path, ignore_errors=True)

    # ── 环境 / 子进程 ────────────────────────────────────────────────────
    @staticmethod
    def _report_entries() -> frozenset[str]:
        return frozenset(os.listdir(REPORTS_DIR)) if os.path.isdir(REPORTS_DIR) else frozenset()

    def _start(self, **env_overrides) -> _Session:
        return _Session(_eval_env(**env_overrides))

    # ── JSON-RPC 往返 ────────────────────────────────────────────────────
    def _call(self, srv: _Session, method: str, params: dict | None = None, label: str | None = None) -> dict:
        req_id = next(self._ids)
        resp = srv.call(_rpc(req_id, method, params))
        if resp is None:
            rc, stderr = srv.close()
            self.fail(f"{label or method}: 无响应（超过 {PER_REQUEST_TIMEOUT}s 或进程退出，rc={rc}）；stderr:\n{stderr}")
        self.assertEqual(resp.get("id"), req_id, f"响应 id 与请求不匹配: {resp}")
        return resp

    def _tool(self, srv: _Session, name: str, arguments: dict, label: str | None = None) -> dict:
        return self._call(srv, "tools/call", {"name": name, "arguments": arguments}, label or name)

    def _tool_result(self, srv: _Session, name: str, arguments: dict, label: str | None = None) -> dict:
        resp = self._tool(srv, name, arguments, label)
        self.assertNotIn("error", resp, f"{label or name} 返回 error: {resp}")
        return resp["result"]

    def _tool_error(self, srv: _Session, name: str, arguments: dict, code: int, label: str | None = None) -> dict:
        resp = self._tool(srv, name, arguments, label)
        self.assertNotIn("result", resp, f"{label or name} 不该有 result: {resp}")
        self.assertEqual(resp["error"]["code"], code, f"{label or name} 错误码应为 {code}: {resp}")
        return resp["error"]

    def _initialize_and_list(self, srv: _Session) -> list[str]:
        """initialize + tools/list，并断言 4 个 eval 工具在目录里。返回工具名列表。"""
        init = self._call(srv, "initialize", {"protocolVersion": "2024-11-05"})
        self.assertNotIn("error", init, f"initialize 返回 error: {init}")
        listing = self._call(srv, "tools/list")
        self.assertNotIn("error", listing, f"tools/list 返回 error: {listing}")
        names = _tool_names(listing)
        for tool in EVAL_TOOLS:
            self.assertIn(tool, names, f"tools/list 缺少 {tool}: {names}")
        return names

    def _run(self, srv: _Session, scenario: str, timeout: float | None = None) -> dict:
        """eval.run → 立即返回 run_id（pending/running），并登记目录以便清理。"""
        arguments: dict = {"scenario": scenario}
        if timeout is not None:
            arguments["timeout"] = timeout
        result = self._tool_result(srv, "eval.run", arguments, f"eval.run({scenario!r}, timeout={timeout})")
        run_id = result["run_id"]
        self.assertRegex(run_id, RUN_ID_RE, f"run_id 格式应为 YYYYMMDD-HHMMSS-8hex: {run_id!r}")
        self.assertEqual(result["scenario"], scenario)
        self.assertIn(result["status"], ACTIVE_STATES, f"eval.run 应立即返回初始状态: {result}")
        self.assertEqual(result["report_dir"], str(REPORTS_DIR / run_id))
        self._created_dirs.append(run_id)
        return result

    def _status(self, srv: _Session, run_id: str) -> dict:
        return self._tool_result(srv, "eval.get_status", {"run_id": run_id}, f"eval.get_status({run_id})")

    def _report(self, srv: _Session, run_id: str) -> dict:
        return self._tool_result(srv, "eval.get_report", {"run_id": run_id}, f"eval.get_report({run_id})")

    def _wait_terminal(self, srv: _Session, run_id: str) -> dict:
        """轮询 eval.get_status 直到终态（spec 的 7 个状态之外的值直接判失败）。"""
        deadline = time.monotonic() + TERMINAL_WAIT
        snapshot: dict = {}
        while time.monotonic() < deadline:
            snapshot = self._status(srv, run_id)
            status = snapshot["status"]
            self.assertIn(status, TERMINAL_STATES | ACTIVE_STATES, f"spec 之外的状态值: {snapshot}")
            if status in TERMINAL_STATES:
                return snapshot
            time.sleep(POLL_INTERVAL)
        self.fail(f"eval run {run_id} 未在 {TERMINAL_WAIT}s 内到达终态；最后状态={snapshot}")

    # ── 退出检查 ──────────────────────────────────────────────────────────
    def _assert_clean_exit(self, srv: _Session, rc: int, stderr: str) -> None:
        self.assertEqual(rc, 0, f"server 退出码非 0；stderr:\n{stderr}")
        self.assertEqual(
            srv.stdout_leftover, [],
            f"stdout 出现多余输出（JSON-RPC 通道被日志 / 后台线程污染）: {srv.stdout_leftover}",
        )
        self.assertNotIn("Traceback", stderr, f"stderr 出现 traceback：\n{stderr}")
        self.assertNotIn("internal error", stderr, f"stderr 出现 internal error：\n{stderr}")

    def _assert_no_new_report_dir(self) -> None:
        new = self._report_entries() - self._reports_before
        self.assertEqual(new, frozenset(), f"不该新建报告目录（说明启动了后台任务），新增: {sorted(new)}")


class EvalHappyPathTests(EvalE2ETestCase):
    """a) 正常链路：发现 → 启动 → 轮询 → 报告，payload 与磁盘一致。"""

    def test_initialize_list_run_poll_report_matches_disk(self):
        srv = self._start()
        try:
            names = self._initialize_and_list(srv)
            self.assertEqual(len([n for n in names if n.startswith("eval.")]), 4, names)

            listing = self._tool_result(srv, "eval.list_scenarios", {})
            self.assertEqual([s["name"] for s in listing["scenarios"]], list(EXPECTED_SCENARIOS))
            self.assertEqual(listing["count"], 3)
            for item in listing["scenarios"]:
                self.assertTrue(item["description"], item)

            started = self._run(srv, "alert_storm")
            run_id = started["run_id"]
            self.assertGreater(started["timeout_seconds"], 0, started)

            final = self._wait_terminal(srv, run_id)
            self.assertEqual(final["status"], "pass")
            self.assertEqual(final["run_id"], run_id)
            self.assertEqual(final["completed"], ["alert_storm"])
            self.assertIsNone(final["error"])
            self.assertIn("elapsed_seconds", final)

            payload = self._report(srv, run_id)
        finally:
            rc, stderr = srv.close()
        self._assert_clean_exit(srv, rc, stderr)

        # payload 结构（spec 3.6 / 报告落盘）
        for key in ("run_id", "status", "still_running", "results", "summary", "markdown", "report_dir", "source"):
            self.assertIn(key, payload, payload)
        self.assertEqual(payload["run_id"], run_id)
        self.assertEqual(payload["status"], "pass")
        self.assertFalse(payload["still_running"])
        self.assertEqual(payload["source"], "disk", "结束后应读磁盘报告（与 CLI 产物同构）")
        self.assertEqual(payload["report_dir"], str(REPORTS_DIR / run_id))
        self.assertEqual(payload["summary"]["scenario_count"], 1)
        self.assertEqual(payload["summary"]["pass_count"], 1)
        self.assertEqual(payload["summary"]["fail_count"], 0)
        self.assertEqual(len(payload["results"]), 1)
        result = payload["results"][0]
        self.assertEqual((result["name"], result["status"]), ("alert_storm", "pass"))
        # 每个剧本：status / 耗时 / 断言明细 / 关键指标
        for key in ("duration_seconds", "started_at", "assertions", "metrics", "notes"):
            self.assertIn(key, result, result)
        self.assertTrue(result["assertions"], "断言明细不应为空")
        self.assertTrue(all("pass" in a for a in result["assertions"]), result["assertions"])
        self.assertTrue(result["metrics"], "关键指标不应为空")
        self.assertIn("alert_storm", payload["markdown"])
        self.assertIn("pass", payload["markdown"])

        # 磁盘 eval/reports/<run_id>/ 的三个文件与返回的 payload 逐字段一致
        out_dir = REPORTS_DIR / run_id
        self.assertEqual(
            json.loads((out_dir / "summary.json").read_text(encoding="utf-8")), payload["summary"],
        )
        self.assertEqual((out_dir / "summary.md").read_text(encoding="utf-8"), payload["markdown"])
        self.assertEqual(json.loads((out_dir / "alert_storm.json").read_text(encoding="utf-8")), result)

        # 4 个 eval 工具都走 server 的 metrics（与其它工具同一套计数），且无失败
        metrics = _final_metrics(stderr)
        by_tool = metrics["by_tool"]
        for tool in ("eval.list_scenarios", "eval.run", "eval.get_report"):
            self.assertEqual(by_tool[tool]["tools_call_success"], 1, tool)
        self.assertGreaterEqual(by_tool["eval.get_status"]["tools_call_success"], 1)
        self.assertEqual(metrics["global"]["tools_call_failure"], 0)


class EvalValidationTests(EvalE2ETestCase):
    """b) / c) 参数校验：未知剧本名、未知 run_id。"""

    def test_unknown_scenario_returns_32602_and_starts_nothing(self):
        srv = self._start()
        try:
            self._initialize_and_list(srv)
            available = [s["name"] for s in self._tool_result(srv, "eval.list_scenarios", {})["scenarios"]]
            err = self._tool_error(srv, "eval.run", {"scenario": "no_such_scenario"}, -32602)
            after = self._call(srv, "tools/list")  # 出错之后进程仍应答
        finally:
            rc, stderr = srv.close()
        self._assert_clean_exit(srv, rc, stderr)

        self.assertIn("no_such_scenario", err["message"])
        for name in available:  # 错误信息列出全部可用剧本名
            self.assertIn(name, err["message"], err)
        self.assertEqual(err["data"]["available"], available)
        self.assertNotIn("error", after)
        # 没有后台任务被启动：磁盘上没有新目录
        self._assert_no_new_report_dir()
        self.assertEqual(_final_metrics(stderr)["by_tool"]["eval.run"]["tools_call_failure"], 1)

    def test_unknown_run_id_returns_32602_for_status_and_report(self):
        srv = self._start()
        try:
            self._initialize_and_list(srv)
            ghost = "20000101-000000-00000000"  # 格式合法但从未存在
            status_err = self._tool_error(srv, "eval.get_status", {"run_id": ghost}, -32602)
            report_err = self._tool_error(srv, "eval.get_report", {"run_id": ghost}, -32602)
            after = self._call(srv, "tools/list")
        finally:
            rc, stderr = srv.close()
        self._assert_clean_exit(srv, rc, stderr)

        self.assertIn(ghost, status_err["message"])
        self.assertIn(ghost, report_err["message"])
        self.assertNotIn("error", after)
        self._assert_no_new_report_dir()

    def test_after_server_restart_status_is_32602_but_report_reads_from_disk(self):
        """spec「进程重启后查询状态」：内存丢失 → get_status -32602；磁盘报告仍可读。"""
        first = self._start()
        try:
            self._initialize_and_list(first)
            run_id = self._run(first, "alert_storm")["run_id"]
            self.assertEqual(self._wait_terminal(first, run_id)["status"], "pass")
        finally:
            rc, stderr = first.close()
        self._assert_clean_exit(first, rc, stderr)
        self.assertTrue((REPORTS_DIR / run_id / "summary.json").is_file(), "进程退出后磁盘报告应仍在")

        second = self._start()
        try:
            self._initialize_and_list(second)
            err = self._tool_error(second, "eval.get_status", {"run_id": run_id}, -32602)
            payload = self._report(second, run_id)
        finally:
            rc, stderr = second.close()
        self._assert_clean_exit(second, rc, stderr)

        self.assertIn(run_id, err["message"])
        self.assertEqual(payload["run_id"], run_id)
        self.assertEqual(payload["source"], "disk")
        self.assertEqual(payload["status"], "pass", "已完成且正常退出的 run 不该被退出钩子改写成 interrupted")
        self.assertFalse(payload["still_running"])
        self.assertEqual(payload["summary"]["pass_count"], 1)
        self.assertEqual(payload["report_dir"], str(REPORTS_DIR / run_id))


class EvalTimeoutTests(EvalE2ETestCase):
    """d) 超时路径：终态 timeout，报告状态与之一致。"""

    def test_tiny_timeout_ends_in_timeout_and_report_agrees(self):
        srv = self._start()
        try:
            self._initialize_and_list(srv)
            started = self._run(srv, "alert_storm", timeout=0.001)
            run_id = started["run_id"]
            self.assertEqual(started["timeout_seconds"], 0.001)

            final = self._wait_terminal(srv, run_id)
            self.assertEqual(final["status"], "timeout")
            self.assertIn("exceeded timeout", final["error"])

            # 报告：不管此刻来自内存还是磁盘，status 都必须是 timeout
            #（summary.json 里剧本本身是 pass，不能被推导成整次运行 pass）
            immediate = self._report(srv, run_id)
            self.assertEqual(immediate["status"], "timeout")
            self.assertFalse(immediate["still_running"])
            # 守护 worker 线程不阻塞终态，会继续跑完并落盘：等报告切到磁盘源
            deadline = time.monotonic() + TERMINAL_WAIT
            on_disk = immediate
            while on_disk["source"] != "disk" and time.monotonic() < deadline:
                time.sleep(POLL_INTERVAL)
                on_disk = self._report(srv, run_id)
        finally:
            rc, stderr = srv.close()
        self._assert_clean_exit(srv, rc, stderr)

        self.assertEqual(on_disk["source"], "disk", f"超时的 run 最终仍应落盘报告: {on_disk}")
        self.assertEqual(on_disk["status"], "timeout")
        self.assertFalse(on_disk["still_running"])
        self.assertEqual(on_disk["summary"]["pass_count"], 1, "剧本自身的断言结果原样保留")
        self.assertTrue((REPORTS_DIR / run_id / "summary.json").is_file())
        # 超时是预期结果：只记 WARNING，不是 traceback
        self.assertIn("eval run timeout", stderr)


class EvalNoCredentialsTests(EvalE2ETestCase):
    """e) 无 OPSKEEPER_GATEWAY_KEY：server 独立启动，eval 工具可用，backend 工具 -32000。"""

    def test_no_key_lists_eval_tools_and_rejects_backend_passthrough(self):
        srv = self._start()
        self.assertNotIn("OPSKEEPER_GATEWAY_KEY", srv.env, "测试环境残留了 GatewayKey，无法复现缺 key 场景")
        try:
            names = self._initialize_and_list(srv)  # 已断言 4 个 eval 工具在列
            listing = self._tool_result(srv, "eval.list_scenarios", {})  # eval 工具不需要 key
            err = self._tool_error(srv, "loop.investigate", {}, -32000)
            after = self._call(srv, "tools/list")
        finally:
            rc, stderr = srv.close()
        self._assert_clean_exit(srv, rc, stderr)

        self.assertEqual([s["name"] for s in listing["scenarios"]], list(EXPECTED_SCENARIOS))
        self.assertIn("OPSKEEPER_GATEWAY_KEY", err["message"])
        self.assertEqual(err["data"]["tool"], "loop.investigate")
        self.assertNotIn("error", after)
        self.assertEqual(_tool_names(after), names, "-32000 之后工具目录不变（进程存活）")
        self._assert_no_new_report_dir()
        metrics = _final_metrics(stderr)
        self.assertEqual(metrics["by_tool"]["loop.investigate"]["tools_call_failure"], 1)
        self.assertEqual(metrics["by_tool"]["eval.list_scenarios"]["tools_call_success"], 1)

    def test_real_mode_without_key_rejects_run_before_starting(self):
        """spec「real 模式下缺少凭据」：前置校验返回 -32000，不启动任务，也不碰网络。"""
        srv = self._start(OPSKEEPER_EVAL_BACKEND="real")
        try:
            self._initialize_and_list(srv)
            self._tool_result(srv, "eval.list_scenarios", {})  # 列剧本不需要凭据
            err = self._tool_error(srv, "eval.run", {"scenario": "alert_storm"}, -32000)
            after = self._call(srv, "tools/list")
        finally:
            rc, stderr = srv.close()
        self._assert_clean_exit(srv, rc, stderr)

        self.assertIn("OPSKEEPER_GATEWAY_KEY", err["message"])
        self.assertEqual(err["data"], {"missing_env": "OPSKEEPER_GATEWAY_KEY", "backend_mode": "real"})
        self.assertNotIn("error", after)
        self._assert_no_new_report_dir()
        self.assertNotIn("calling opskeeper", stderr, "缺 key 的前置校验不应发起任何后端请求")


class CliCompatTests(EvalE2ETestCase):
    """f) 既有 CLI 用法与产物保持兼容（spec「CLI 跑全部剧本」）。"""

    def test_runner_all_exits_zero_and_writes_reports_to_default_dir(self):
        before = self._report_entries()
        try:
            proc = subprocess.run(
                [sys.executable, "eval/runner.py", "--all"],
                cwd=str(PLUGIN_ROOT), env=_eval_env(),
                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                text=True, timeout=CLI_TIMEOUT,
            )
        finally:
            new = sorted(self._report_entries() - before)
            self._created_dirs.extend(new)  # 无论断言结果如何都清理默认目录
        self.assertEqual(proc.returncode, 0, f"CLI --all 退出码应为 0；stderr:\n{proc.stderr}")
        self.assertNotIn("Traceback", proc.stderr)

        # 默认时间戳目录（YYYYMMDD-HHMMSS，没有 MCP run_id 的 hex 后缀）
        self.assertEqual(len(new), 1, f"CLI --all 应新建恰好一个默认时间戳目录，实际新增: {new}")
        self.assertRegex(new[0], CLI_DIR_RE)
        out_dir = REPORTS_DIR / new[0]

        summary = json.loads((out_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual((summary["scenario_count"], summary["pass_count"], summary["fail_count"]), (3, 3, 0))
        # 与 MCP eval.get_report 的 summary 同构
        self.assertEqual(
            sorted(summary), sorted(("started_at", "scenario_count", "pass_count", "fail_count", "results")),
        )
        names = [r["name"] for r in summary["results"]]
        self.assertEqual(sorted(names), sorted(EXPECTED_SCENARIOS))
        markdown = (out_dir / "summary.md").read_text(encoding="utf-8")
        for index, name in enumerate(names):
            self.assertEqual(summary["results"][index]["status"], "pass")
            self.assertEqual(
                json.loads((out_dir / f"{name}.json").read_text(encoding="utf-8")),
                summary["results"][index],
            )
            self.assertIn(name, markdown)


if __name__ == "__main__":
    unittest.main()
