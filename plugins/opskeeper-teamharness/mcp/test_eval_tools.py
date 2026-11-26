#!/usr/bin/env python3
"""opskeeper-teamharness MCP eval 工具测试（plugin-local 路由）。

覆盖 openspec change `mcp-eval-tools` 的核心契约（3.5 / 3.6 / 4.3）：

  - 3.5  eval.run：剧本名未知 → -32602 且不启动任务；合法名 → 立即返回 run_id；
        timeout 参数 → 终态 timeout
  - 3.6  eval.get_status：未知 run_id → -32602；已知 → status/elapsed/completed
        eval.get_report：运行中 → still_running；结束后 → 报告 + markdown；
        仅存在于磁盘的历史 run_id → 仍可读到
  - 4.3  OPSKEEPER_EVAL_BACKEND=real 且缺 GatewayKey → -32000，且不启动任务

同一文件兼容两种运行方式：
    python3 -m pytest plugins/opskeeper-teamharness/mcp/test_eval_tools.py -q
    python3 -m unittest discover -s plugins/opskeeper-teamharness/mcp
"""

from __future__ import annotations

import json
import os
import shutil
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = os.path.dirname(os.path.abspath(__file__))
PLUGIN_ROOT = Path(HERE).parent
sys.path.insert(0, HERE)

import eval_tools  # noqa: E402

# eval 剧本用的假后端是进程内 HTTP server，跑一个剧本大约在百毫秒量级。
TERMINAL_WAIT_SECONDS = 30.0


class EvalToolsTestCase(unittest.TestCase):
    """公共基类：隔离 reports 目录与后端模式环境变量。"""

    def setUp(self):
        self._saved_env = {
            k: os.environ.get(k)
            for k in ("OPSKEEPER_EVAL_BACKEND", "OPSKEEPER_EVAL_TIMEOUT", "OPSKEEPER_GATEWAY_KEY")
        }
        os.environ.pop("OPSKEEPER_GATEWAY_KEY", None)
        os.environ.pop("OPSKEEPER_EVAL_BACKEND", None)
        os.environ.pop("OPSKEEPER_EVAL_TIMEOUT", None)
        # 报告写到临时目录，避免污染 eval/reports/
        self._tmp = tempfile.mkdtemp(prefix="opskeeper-eval-tools-")
        self._orig_reports_dir = eval_tools.REPORTS_DIR
        eval_tools.REPORTS_DIR = Path(self._tmp)
        # 每个用例用独立的注册表
        self._orig_registry = eval_tools.REGISTRY
        eval_tools.REGISTRY = eval_tools.RunRegistry()
        self.addCleanup(self._restore)

    def _restore(self):
        eval_tools.REPORTS_DIR = self._orig_reports_dir
        eval_tools.REGISTRY = self._orig_registry
        for key, value in self._saved_env.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
        shutil.rmtree(self._tmp, ignore_errors=True)

    def _wait_terminal(self, run_id: str, timeout: float = TERMINAL_WAIT_SECONDS) -> dict:
        """轮询到终态。"""
        deadline = time.time() + timeout
        last = None
        while time.time() < deadline:
            resp = eval_tools.handle_get_status({"run_id": run_id}, 1)
            last = resp.get("result") or {}
            if last.get("status") in eval_tools.TERMINAL_STATES:
                return last
            time.sleep(0.05)
        self.fail(f"eval run {run_id} 未在 {timeout}s 内到达终态；最后状态={last}")


class ListScenariosTests(EvalToolsTestCase):
    def test_list_scenarios_returns_three(self):
        resp = eval_tools.handle_list_scenarios({}, 1)
        self.assertNotIn("error", resp, resp)
        scenarios = resp["result"]["scenarios"]
        self.assertEqual(len(scenarios), 3)
        names = [s["name"] for s in scenarios]
        self.assertIn("alert_storm", names)
        for item in scenarios:
            self.assertIn("name", item)
            self.assertIn("description", item)

    def test_list_scenarios_names_match_run_accepted_names(self):
        """list_scenarios 的 name 必须能被 eval.run 接受（spec 场景）。"""
        names = [
            s["name"] for s in eval_tools.handle_list_scenarios({}, 1)["result"]["scenarios"]
        ]
        for name in names:
            resp = eval_tools.handle_run({"scenario": name}, 1)
            self.assertNotIn("error", resp, resp)
            self._wait_terminal(resp["result"]["run_id"])


class RunValidationTests(EvalToolsTestCase):
    """3.5：剧本名校验必须在启动之前。"""

    def test_unknown_scenario_returns_32602_and_starts_nothing(self):
        resp = eval_tools.handle_run({"scenario": "nope"}, 7)
        self.assertIn("error", resp, resp)
        self.assertEqual(resp["error"]["code"], -32602)
        self.assertIn("nope", resp["error"]["message"])
        # 错误信息列出可用剧本名
        self.assertIn("alert_storm", resp["error"]["message"])
        # 未启动任何后台任务：注册表为空
        self.assertEqual(len(eval_tools.REGISTRY._runs), 0)
        # 也没有落盘报告
        self.assertEqual(list(Path(self._tmp).iterdir()), [])

    def test_missing_scenario_param_returns_32602(self):
        resp = eval_tools.handle_run({}, 8)
        self.assertEqual(resp["error"]["code"], -32602)

    def test_run_returns_run_id_immediately(self):
        resp = eval_tools.handle_run({"scenario": "alert_storm"}, 9)
        self.assertNotIn("error", resp, resp)
        result = resp["result"]
        self.assertIn("run_id", result)
        self.assertIn(result["status"], eval_tools.ACTIVE_STATES | eval_tools.TERMINAL_STATES)

    def test_run_id_format(self):
        """run_id = {timestamp}-{short_uuid}（timestamp 本身含一个连字符）。"""
        run_id = eval_tools.handle_run({"scenario": "alert_storm"}, 10)["result"]["run_id"]
        self.assertRegex(run_id, r"^(\d{8}-\d{6})-([0-9a-f]{8})$")
        timestamp, _, suffix = run_id.rpartition("-")
        self.assertEqual(len(suffix), 8)
        self.assertTrue(timestamp.replace("-", "").isdigit())

    def test_same_scenario_cannot_run_twice_concurrently(self):
        """3.8：同一剧本同时只允许一个运行实例。"""
        first = eval_tools.handle_run({"scenario": "alert_storm"}, 11)
        self.assertNotIn("error", first, first)
        second = eval_tools.handle_run({"scenario": "alert_storm"}, 12)
        self.assertIn("error", second, second)
        self.assertEqual(second["error"]["code"], -32602)
        # data 里带既有 run_id
        self.assertEqual(second["error"]["data"]["run_id"], first["result"]["run_id"])
        self._wait_terminal(first["result"]["run_id"])

    def test_different_scenarios_can_run_concurrently(self):
        a = eval_tools.handle_run({"scenario": "alert_storm"}, 13)
        b = eval_tools.handle_run({"scenario": "rca_loop"}, 14)
        self.assertNotIn("error", a, a)
        self.assertNotIn("error", b, b)
        self._wait_terminal(a["result"]["run_id"])
        self._wait_terminal(b["result"]["run_id"])


class StatusAndReportTests(EvalToolsTestCase):
    """3.6：状态查询与报告获取。"""

    def test_get_status_unknown_run_id_returns_32602(self):
        resp = eval_tools.handle_get_status({"run_id": "zzz"}, 20)
        self.assertIn("error", resp, resp)
        self.assertEqual(resp["error"]["code"], -32602)

    def test_get_report_unknown_run_id_returns_32602(self):
        resp = eval_tools.handle_get_report({"run_id": "zzz"}, 21)
        self.assertIn("error", resp, resp)
        self.assertEqual(resp["error"]["code"], -32602)

    def test_get_status_after_completion(self):
        run_id = eval_tools.handle_run({"scenario": "alert_storm"}, 22)["result"]["run_id"]
        status = self._wait_terminal(run_id)
        self.assertEqual(status["status"], "pass")
        self.assertIn("elapsed_seconds", status)
        self.assertIn("completed", status)
        self.assertEqual(status["completed"], ["alert_storm"])

    def test_get_report_after_completion_has_summary_and_markdown(self):
        run_id = eval_tools.handle_run({"scenario": "alert_storm"}, 23)["result"]["run_id"]
        self._wait_terminal(run_id)
        resp = eval_tools.handle_get_report({"run_id": run_id}, 24)
        self.assertNotIn("error", resp, resp)
        payload = resp["result"]
        self.assertFalse(payload["still_running"])
        self.assertIn("summary", payload)
        self.assertEqual(payload["summary"]["pass_count"], 1)
        self.assertEqual(payload["summary"]["fail_count"], 0)
        self.assertTrue(payload["markdown"])
        self.assertIn("alert_storm", payload["markdown"])
        # 报告落盘：<scenario>.json / summary.json / summary.md
        out_dir = Path(payload["report_dir"])
        self.assertTrue((out_dir / "alert_storm.json").is_file())
        self.assertTrue((out_dir / "summary.json").is_file())
        self.assertTrue((out_dir / "summary.md").is_file())

    def test_get_report_historical_run_id_from_disk_only(self):
        """进程重启场景：内存无记录但磁盘有报告 → 仍能读到。"""
        run_id = eval_tools.handle_run({"scenario": "alert_storm"}, 25)["result"]["run_id"]
        self._wait_terminal(run_id)
        # 模拟重启：换一个新注册表（内存状态丢失），磁盘报告仍在
        eval_tools.REGISTRY = eval_tools.RunRegistry()
        resp = eval_tools.handle_get_report({"run_id": run_id}, 26)
        self.assertNotIn("error", resp, resp)
        self.assertFalse(resp["result"]["still_running"])
        self.assertIn("summary", resp["result"])

    def test_get_status_after_restart_returns_32602(self):
        """spec：进程重启后查状态 → run_id 不存在。"""
        run_id = eval_tools.handle_run({"scenario": "alert_storm"}, 27)["result"]["run_id"]
        self._wait_terminal(run_id)
        eval_tools.REGISTRY = eval_tools.RunRegistry()
        resp = eval_tools.handle_get_status({"run_id": run_id}, 28)
        self.assertIn("error", resp, resp)
        self.assertEqual(resp["error"]["code"], -32602)

    def test_get_report_while_running_marks_still_running(self):
        """运行中取报告：返回已完成部分 + still_running 标记。"""
        run_id = eval_tools.handle_run({"scenario": "alert_storm"}, 29)["result"]["run_id"]
        resp = eval_tools.handle_get_report({"run_id": run_id}, 30)
        self.assertNotIn("error", resp, resp)
        payload = resp["result"]
        self.assertTrue(payload["still_running"])
        self.assertIn("results", payload)
        self._wait_terminal(run_id)


class TimeoutTests(EvalToolsTestCase):
    """3.5：超时终态为 timeout。"""

    def test_timeout_parameter_produces_timeout_state(self):
        resp = eval_tools.handle_run({"scenario": "alert_storm", "timeout": 0.001}, 40)
        self.assertNotIn("error", resp, resp)
        run_id = resp["result"]["run_id"]
        status = self._wait_terminal(run_id)
        self.assertEqual(status["status"], "timeout")

    def test_late_finishing_thread_does_not_overwrite_timeout(self):
        """剧本线程晚结束也不能把 timeout 改写掉。"""
        resp = eval_tools.handle_run({"scenario": "alert_storm", "timeout": 0.001}, 41)
        run_id = resp["result"]["run_id"]
        self._wait_terminal(run_id)
        # 等剧本线程真正结束（fake 后端 + 落盘需要一点时间）
        time.sleep(1.5)
        status = eval_tools.handle_get_status({"run_id": run_id}, 42)["result"]
        self.assertEqual(status["status"], "timeout")

    def test_default_timeout_from_env(self):
        os.environ["OPSKEEPER_EVAL_TIMEOUT"] = "0.001"
        self.assertEqual(eval_tools.default_timeout_seconds(), 0.001)
        resp = eval_tools.handle_run({"scenario": "alert_storm"}, 43)
        run_id = resp["result"]["run_id"]
        self.assertEqual(resp["result"]["timeout_seconds"], 0.001)
        status = self._wait_terminal(run_id)
        self.assertEqual(status["status"], "timeout")


class RealBackendCredentialTests(EvalToolsTestCase):
    """4.3：real 模式缺 GatewayKey → -32000，且不启动后台任务。"""

    def test_real_mode_without_key_returns_32000(self):
        os.environ["OPSKEEPER_EVAL_BACKEND"] = "real"
        os.environ.pop("OPSKEEPER_GATEWAY_KEY", None)
        resp = eval_tools.handle_run({"scenario": "alert_storm"}, 50)
        self.assertIn("error", resp, resp)
        self.assertEqual(resp["error"]["code"], -32000)
        self.assertIn("OPSKEEPER_GATEWAY_KEY", resp["error"]["message"])
        # 不启动后台任务
        self.assertEqual(len(eval_tools.REGISTRY._runs), 0)
        self.assertEqual(list(Path(self._tmp).iterdir()), [])

    def test_unknown_scenario_checked_before_credentials(self):
        """剧本名校验优先于凭据校验（未知名仍报 -32602）。"""
        os.environ["OPSKEEPER_EVAL_BACKEND"] = "real"
        resp = eval_tools.handle_run({"scenario": "nope"}, 51)
        self.assertEqual(resp["error"]["code"], -32602)

    def test_fake_mode_without_key_is_allowed(self):
        """fake 模式不需要 GatewayKey。"""
        os.environ.pop("OPSKEEPER_GATEWAY_KEY", None)
        resp = eval_tools.handle_run({"scenario": "alert_storm"}, 52)
        self.assertNotIn("error", resp, resp)
        self._wait_terminal(resp["result"]["run_id"])


class RegistryUnitTests(unittest.TestCase):
    """RunRegistry 的状态机语义（不依赖真实剧本）。"""

    def test_new_run_id_format(self):
        run_id = eval_tools.new_run_id()
        self.assertRegex(run_id, r"^\d{8}-\d{6}-[0-9a-f]{8}$")

    def test_finish_does_not_overwrite_terminal_state(self):
        registry = eval_tools.RunRegistry()
        record, conflict = registry.create("alert_storm", 10.0)
        self.assertIsNone(conflict)
        self.assertTrue(registry.finish(record.run_id, "timeout", error="boom"))
        # 第二次 finish 不生效（timeout 不被覆盖）
        self.assertFalse(registry.finish(record.run_id, "pass"))
        self.assertEqual(registry.snapshot(record.run_id)["status"], "timeout")

    def test_conflict_when_scenario_already_running(self):
        registry = eval_tools.RunRegistry()
        first, _ = registry.create("alert_storm", 10.0)
        _, conflict = registry.create("alert_storm", 10.0)
        self.assertEqual(conflict, first.run_id)
        registry.finish(first.run_id, "pass")
        # 终态后可再次启动
        _, conflict2 = registry.create("alert_storm", 10.0)
        self.assertIsNone(conflict2)

    def test_mark_interrupted(self):
        registry = eval_tools.RunRegistry()
        record, _ = registry.create("rca_loop", 10.0)
        interrupted = registry.mark_interrupted()
        self.assertEqual(interrupted, [record.run_id])
        self.assertEqual(registry.snapshot(record.run_id)["status"], "interrupted")


if __name__ == "__main__":
    unittest.main()
