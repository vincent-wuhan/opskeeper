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
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace

HERE = os.path.dirname(os.path.abspath(__file__))
PLUGIN_ROOT = Path(HERE).parent
sys.path.insert(0, HERE)

import eval_tools  # noqa: E402

# eval 剧本用的假后端是进程内 HTTP server，跑一个剧本大约在百毫秒量级。
TERMINAL_WAIT_SECONDS = 30.0

# 确定性超时测试用的预算：远大于线程调度抖动（毫秒级），远小于慢 stub 的睡眠。
SLOW_STUB_SLEEP_SECONDS = 0.5
TIMEOUT_TEST_BUDGET_SECONDS = 0.05


class _StubRunner:
    """替换 eval/runner.py 的 stub：``run_scenario`` 睡 ``sleep_seconds`` 再返回。

    ``list_scenarios`` 必须返回剧本名，否则 handle_run 的未知名校验会先拒绝。
    ``ScenarioResult`` 供 ``_as_scenario_result`` / ``write_reports`` 使用。
    """

    def __init__(self, sleep_seconds=0.0, status="pass"):
        self.sleep_seconds = sleep_seconds
        self.status = status
        self.calls = 0
        from dataclasses import dataclass, field

        @dataclass
        class ScenarioResult:
            name: str
            status: str
            started_at: str = ""
            duration_seconds: float = 0.0
            metrics: dict = field(default_factory=dict)
            assertions: list = field(default_factory=list)
            notes: str = ""

        self.ScenarioResult = ScenarioResult

    def list_scenarios(self):
        return [SimpleNamespace(name="stub_scenario", description="stub")]

    def run_scenario(self, name, backend, out_dir):
        self.calls += 1
        if self.sleep_seconds:
            time.sleep(self.sleep_seconds)
        return self.ScenarioResult(name=name, status=self.status, duration_seconds=self.sleep_seconds)

    def write_reports(self, results, out_dir):
        # 与真实 runner 同构的落盘（summary.json / summary.md / <scenario>.json）
        import dataclasses

        out_dir.mkdir(parents=True, exist_ok=True)
        for r in results:
            (out_dir / f"{r.name}.json").write_text(json.dumps(dataclasses.asdict(r)), encoding="utf-8")
        summary = {
            "scenario_count": len(results),
            "pass_count": sum(1 for r in results if r.status == "pass"),
            "fail_count": sum(1 for r in results if r.status == "fail"),
            "results": [dataclasses.asdict(r) for r in results],
        }
        (out_dir / "summary.json").write_text(json.dumps(summary), encoding="utf-8")
        (out_dir / "summary.md").write_text("# stub report\n", encoding="utf-8")
        return summary


class _StubBackendModule:
    """替换 eval/backend.py 的 stub：``make_backend()`` 返回 null context manager。"""

    class MissingCredentialsError(Exception):
        pass

    def make_backend(self, mode=None):
        import contextlib

        return contextlib.nullcontext()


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
        # 退出落盘的幂等标记是模块级的：每个用例从「未 flush」开始
        eval_tools.reset_exit_flush_for_tests()
        self._orig_eval_modules = dict(eval_tools._EVAL_MODULES)
        self.addCleanup(self._restore)

    def _use_stub_runner(self, sleep_seconds=0.0, status="pass"):
        """把 eval/runner.py + eval/backend.py 换成 stub（跳过惰性加载真实模块）。"""
        stub = _StubRunner(sleep_seconds=sleep_seconds, status=status)
        eval_tools._EVAL_MODULES["runner"] = stub
        eval_tools._EVAL_MODULES["backend"] = _StubBackendModule()
        return stub

    def _restore(self):
        eval_tools.REPORTS_DIR = self._orig_reports_dir
        eval_tools.REGISTRY = self._orig_registry
        eval_tools._EVAL_MODULES.clear()
        eval_tools._EVAL_MODULES.update(self._orig_eval_modules)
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
    """3.5：超时终态为 timeout——确定性，不依赖线程调度。

    旧版用真实 ``alert_storm``（<1ms）配 ``timeout=0.001``：主控线程若在 worker 跑完
    后才被调度，``worker.join(0.001)`` 立即返回，运行被判成 pass（~30% 复现）。
    现在用 stub runner 的 ``time.sleep`` 把「慢」和「快」都固定下来，并单独回归
    「主控晚调度」路径。
    """

    def test_slow_scenario_ends_in_timeout(self):
        """慢 stub（0.5s）+ timeout=0.05 → 终态 timeout（join 真的等满）。"""
        self._use_stub_runner(sleep_seconds=SLOW_STUB_SLEEP_SECONDS)
        resp = eval_tools.handle_run({"scenario": "stub_scenario", "timeout": TIMEOUT_TEST_BUDGET_SECONDS}, 40)
        self.assertNotIn("error", resp, resp)
        run_id = resp["result"]["run_id"]
        self.assertEqual(resp["result"]["timeout_seconds"], TIMEOUT_TEST_BUDGET_SECONDS)
        status = self._wait_terminal(run_id)
        self.assertEqual(status["status"], "timeout")
        self.assertIn("exceeded timeout", status["error"])

    def test_fast_scenario_within_budget_is_not_marked_timeout(self):
        """快 stub（0s）+ timeout=0.05 → 终态 pass：主控不得误标 timeout。"""
        self._use_stub_runner(sleep_seconds=0.0)
        resp = eval_tools.handle_run({"scenario": "stub_scenario", "timeout": TIMEOUT_TEST_BUDGET_SECONDS}, 44)
        self.assertNotIn("error", resp, resp)
        run_id = resp["result"]["run_id"]
        status = self._wait_terminal(run_id)
        self.assertEqual(status["status"], "pass")
        self.assertIsNone(status["error"])
        self.assertEqual(status["completed"], ["stub_scenario"])

    def test_late_finishing_thread_does_not_overwrite_timeout(self):
        """剧本线程晚结束也不能把 timeout 改写掉（终态不可变）。"""
        self._use_stub_runner(sleep_seconds=SLOW_STUB_SLEEP_SECONDS)
        run_id = eval_tools.handle_run(
            {"scenario": "stub_scenario", "timeout": TIMEOUT_TEST_BUDGET_SECONDS}, 41,
        )["result"]["run_id"]
        self.assertEqual(self._wait_terminal(run_id)["status"], "timeout")
        # 等 worker 真正跑完（它会调 finish(pass, enforce_deadline=True)）
        time.sleep(SLOW_STUB_SLEEP_SECONDS + 0.3)
        status = eval_tools.handle_get_status({"run_id": run_id}, 42)["result"]
        self.assertEqual(status["status"], "timeout")

    def test_late_scheduled_supervisor_marks_over_budget_run_as_timeout(self):
        """回归：主控晚调度（worker 已死且已超预算）→ 仍判 timeout（规则 2）。

        直接调用 ``_supervise`` 模拟「worker 跑了 0.3s、timeout=0.05、主控 0.5s 后才
        上场」——旧实现这里会判 pass，因为 join 在已结束的线程上立即返回。
        worker 没有自己落定终态（模拟剧本函数在返回前被卡住）。
        """
        record, _ = eval_tools.REGISTRY.create("stub_scenario", TIMEOUT_TEST_BUDGET_SECONDS)
        worker = threading.Thread(target=lambda: time.sleep(0.3), daemon=True)
        worker.start()
        time.sleep(0.5)  # 主控「迟到」
        eval_tools._supervise(record, worker)
        snapshot = eval_tools.REGISTRY.snapshot(record.run_id)
        self.assertEqual(snapshot["status"], "timeout")
        self.assertIn("exceeded timeout", snapshot["error"])

    def test_late_scheduled_supervisor_when_worker_finished_over_budget(self):
        """回归：主控晚调度、worker 抢先落定 pass 但已超预算 → timeout。

        worker 走 ``finish(pass, enforce_deadline=True)``：它在锁内看同一个 deadline，
        超预算就自己写成 timeout，主控随后什么都不用做。
        """
        record, _ = eval_tools.REGISTRY.create("stub_scenario", TIMEOUT_TEST_BUDGET_SECONDS)
        registry = eval_tools.REGISTRY

        def _late_worker():
            time.sleep(0.3)
            registry.finish(record.run_id, "pass", enforce_deadline=True)

        worker = threading.Thread(target=_late_worker, daemon=True)
        worker.start()
        time.sleep(0.5)  # 主控「迟到」
        eval_tools._supervise(record, worker)
        snapshot = registry.snapshot(record.run_id)
        self.assertEqual(snapshot["status"], "timeout")

    def test_worker_finishing_within_budget_is_never_marked_timeout(self):
        """主控在场、worker 预算内完成：finish(pass) 原样生效（无误报 timeout）。"""
        record, _ = eval_tools.REGISTRY.create("stub_scenario", 5.0)
        registry = eval_tools.REGISTRY

        def _fast_worker():
            time.sleep(0.02)
            registry.finish(record.run_id, "pass", enforce_deadline=True)

        worker = threading.Thread(target=_fast_worker, daemon=True)
        worker.start()
        eval_tools._supervise(record, worker)
        self.assertEqual(registry.snapshot(record.run_id)["status"], "pass")

    def test_worker_dies_without_result_within_budget_is_error_not_timeout(self):
        """worker 预算内退出却没落定结果 → 兜底 error（规则 3），不是 timeout。"""
        record, _ = eval_tools.REGISTRY.create("stub_scenario", 5.0)
        worker = threading.Thread(target=lambda: time.sleep(0.02), daemon=True)
        worker.start()
        eval_tools._supervise(record, worker)
        snapshot = eval_tools.REGISTRY.snapshot(record.run_id)
        self.assertEqual(snapshot["status"], "error")

    def test_default_timeout_from_env(self):
        """OPSKEEPER_EVAL_TIMEOUT 生效：解析值 + 慢 stub 用它判 timeout（确定性）。"""
        os.environ["OPSKEEPER_EVAL_TIMEOUT"] = str(TIMEOUT_TEST_BUDGET_SECONDS)
        self.assertEqual(eval_tools.default_timeout_seconds(), TIMEOUT_TEST_BUDGET_SECONDS)
        self._use_stub_runner(sleep_seconds=SLOW_STUB_SLEEP_SECONDS)
        resp = eval_tools.handle_run({"scenario": "stub_scenario"}, 43)
        run_id = resp["result"]["run_id"]
        self.assertEqual(resp["result"]["timeout_seconds"], TIMEOUT_TEST_BUDGET_SECONDS)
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


class InterruptedFlushTests(EvalToolsTestCase):
    """3.7：server 退出 → 运行中的 eval 标记 interrupted 且落盘可读。

    旧版 ``_flush_interrupted`` 只在 ``results`` 非空时调 ``write_reports``：单剧本
    run 中途被打断时 results 为空，什么都没写（reviewer 复现 30/30 空目录）。
    """

    def test_exit_flush_writes_reports_and_run_json_for_mid_run(self):
        """(i) 慢 stub 跑到一半触发退出落盘 → summary.json / summary.md / run.json。"""
        self._use_stub_runner(sleep_seconds=SLOW_STUB_SLEEP_SECONDS)
        resp = eval_tools.handle_run({"scenario": "stub_scenario", "timeout": 30}, 60)
        run_id = resp["result"]["run_id"]
        # 确认确实在跑
        self.assertTrue(eval_tools.handle_get_report({"run_id": run_id}, 61)["result"]["still_running"])

        interrupted = eval_tools.interrupt_all_for_exit()
        self.assertEqual(interrupted, [run_id])

        out_dir = Path(resp["result"]["report_dir"])
        self.assertTrue((out_dir / "summary.json").is_file(), list(out_dir.iterdir()))
        self.assertTrue((out_dir / "summary.md").is_file())
        run_json_path = out_dir / "run.json"
        self.assertTrue(run_json_path.is_file())
        run_json = json.loads(run_json_path.read_text(encoding="utf-8"))
        self.assertEqual(run_json["run_id"], run_id)
        self.assertEqual(run_json["scenario"], "stub_scenario")
        self.assertEqual(run_json["status"], "interrupted")
        self.assertTrue(run_json["started_at"])
        self.assertTrue(run_json["finished_at"])
        # 零计数 summary 也要在
        summary = json.loads((out_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(summary["scenario_count"], 0)
        # 内存状态同步为 interrupted
        self.assertEqual(eval_tools.handle_get_status({"run_id": run_id}, 62)["result"]["status"], "interrupted")
        # 幂等：第二次不再标记
        self.assertEqual(eval_tools.interrupt_all_for_exit(), [])

    def test_exit_flush_includes_partial_results(self):
        """已有部分结果时，增量报告里带上它们。"""
        self._use_stub_runner(sleep_seconds=SLOW_STUB_SLEEP_SECONDS)
        run_id = eval_tools.handle_run({"scenario": "stub_scenario", "timeout": 30}, 63)["result"]["run_id"]
        record = eval_tools.REGISTRY.get(run_id)
        eval_tools.REGISTRY.append_result(run_id, {"name": "done_earlier", "status": "pass"})
        eval_tools.interrupt_all_for_exit()
        out_dir = Path(record.out_dir)
        self.assertTrue((out_dir / "done_earlier.json").is_file())
        summary = json.loads((out_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(summary["scenario_count"], 1)
        self.assertEqual(json.loads((out_dir / "run.json").read_text(encoding="utf-8"))["status"], "interrupted")

    def test_exit_flush_is_noop_without_active_runs(self):
        self.assertEqual(eval_tools.interrupt_all_for_exit(), [])
        self.assertEqual(list(Path(self._tmp).iterdir()), [])

    def test_exit_flush_writes_run_json_even_if_runner_fails_to_load(self):
        """run.json 的写入不依赖 eval/ 模块能否加载（它是重启后判断 interrupted 的唯一依据）。"""
        record, _ = eval_tools.REGISTRY.create("stub_scenario", 30.0)
        eval_tools.REGISTRY.mark_running(record.run_id)

        def _boom():
            raise ImportError("eval/ is broken")

        self._orig_load_runner = eval_tools.load_runner
        eval_tools.load_runner = _boom
        self.addCleanup(setattr, eval_tools, "load_runner", self._orig_load_runner)
        interrupted = eval_tools.interrupt_all_for_exit()
        self.assertEqual(interrupted, [record.run_id])
        run_json = json.loads((record.out_dir / "run.json").read_text(encoding="utf-8"))
        self.assertEqual(run_json["status"], "interrupted")

    def test_get_report_after_restart_shows_interrupted_from_run_json(self):
        """(ii) 重启后读盘：run.json 的 interrupted 覆盖 summary 推导出的 pass。"""
        # 模拟退出钩子写出的目录：零计数 summary + run.json(interrupted)
        run_id = "20260101-000000-deadbeef"
        out_dir = Path(self._tmp) / run_id
        out_dir.mkdir(parents=True)
        (out_dir / "summary.json").write_text(json.dumps({
            "scenario_count": 0, "pass_count": 0, "fail_count": 0, "results": [],
        }), encoding="utf-8")
        (out_dir / "summary.md").write_text("# report\n", encoding="utf-8")
        (out_dir / "run.json").write_text(json.dumps({
            "run_id": run_id, "scenario": "alert_storm", "status": "interrupted",
            "started_at": "2026-01-01T00:00:00+00:00", "finished_at": "2026-01-01T00:00:07+00:00",
        }), encoding="utf-8")

        payload = eval_tools._read_report_from_disk(run_id)
        self.assertIsNotNone(payload)
        self.assertEqual(payload["status"], "interrupted")
        self.assertFalse(payload["still_running"])
        self.assertEqual(payload["source"], "disk")
        self.assertEqual(payload["run"]["status"], "interrupted")

        # 经 handle_get_report（内存无记录）也一致
        resp = eval_tools.handle_get_report({"run_id": run_id}, 64)
        self.assertNotIn("error", resp, resp)
        self.assertEqual(resp["result"]["status"], "interrupted")
        self.assertFalse(resp["result"]["still_running"])

        # eval.get_status 重启后仍是 -32602（spec 不变）
        self.assertEqual(eval_tools.handle_get_status({"run_id": run_id}, 65)["error"]["code"], -32602)

    def test_get_report_without_run_json_falls_back_to_summary_status(self):
        """没有 run.json（CLI 直跑的目录）→ 仍按 summary 推导 pass/fail。"""
        run_id = "20260101-000000-cafebabe"
        out_dir = Path(self._tmp) / run_id
        out_dir.mkdir(parents=True)
        (out_dir / "summary.json").write_text(json.dumps({
            "scenario_count": 1, "pass_count": 0, "fail_count": 1,
            "results": [{"name": "x", "status": "fail"}],
        }), encoding="utf-8")
        payload = eval_tools._read_report_from_disk(run_id)
        self.assertEqual(payload["status"], "fail")
        self.assertNotIn("run", payload)

    def test_corrupt_run_json_is_ignored(self):
        run_id = "20260101-000000-badbad00"
        out_dir = Path(self._tmp) / run_id
        out_dir.mkdir(parents=True)
        (out_dir / "summary.json").write_text(json.dumps({
            "scenario_count": 0, "pass_count": 0, "fail_count": 0, "results": [],
        }), encoding="utf-8")
        (out_dir / "run.json").write_text("{not json", encoding="utf-8")
        payload = eval_tools._read_report_from_disk(run_id)
        self.assertEqual(payload["status"], "pass")

    def test_sigterm_handler_installed_lazily_on_first_run(self):
        """(c) SIGTERM 处理器在第一次 eval.run 时安装（import 时不装）。"""
        saved = eval_tools._SIGTERM_INSTALLED
        eval_tools._SIGTERM_INSTALLED = False
        self.addCleanup(setattr, eval_tools, "_SIGTERM_INSTALLED", saved)
        self._use_stub_runner(sleep_seconds=0.0)
        self.assertTrue(eval_tools.install_sigterm_handler())
        if hasattr(signal, "SIGTERM") and threading.current_thread() is threading.main_thread():
            self.assertIs(signal.getsignal(signal.SIGTERM), eval_tools._handle_sigterm)
        # 再装一次是空操作
        self.assertTrue(eval_tools.install_sigterm_handler())


@unittest.skipUnless(hasattr(signal, "SIGTERM"), "SIGTERM not available on this platform")
class SigtermSubprocessTests(unittest.TestCase):
    """(iii) 端到端：stdio server 跑慢 eval 时收到 SIGTERM → run.json(interrupted)。

    子进程用 ``python -c`` 先把慢 stub 塞进 ``eval_tools._EVAL_MODULES``，再调
    ``server.main()``——不改 server.py / eval/，也不往仓库写临时文件。
    ``sys.exit(0)`` 让 atexit 也跑一遍（幂等，第二次是空操作）。
    """

    # 子进程引导脚本：定义 stub → 注入 → 进 server 主循环
    # r"""：子进程脚本里的 \n 必须原样传给 python -c，不能在这里被展开成真换行
    _BOOT = r"""
import contextlib, sys, time, types
from dataclasses import dataclass, field
import eval_tools
from pathlib import Path
eval_tools.REPORTS_DIR = Path(sys.argv[1])

@dataclass
class ScenarioResult:
    name: str
    status: str
    started_at: str = ""
    duration_seconds: float = 0.0
    metrics: dict = field(default_factory=dict)
    assertions: list = field(default_factory=list)
    notes: str = ""

class SlowRunner:
    ScenarioResult = ScenarioResult
    def list_scenarios(self):
        return [types.SimpleNamespace(name="slow_scenario", description="slow")]
    def run_scenario(self, name, backend, out_dir):
        time.sleep(60)
    def write_reports(self, results, out_dir):
        import json
        out_dir.mkdir(parents=True, exist_ok=True)
        (out_dir / "summary.json").write_text(json.dumps({"scenario_count": len(results)}))
        (out_dir / "summary.md").write_text("# stub\n")

class StubBackend:
    MissingCredentialsError = type("MissingCredentialsError", (Exception,), {})
    def make_backend(self, mode=None):
        return contextlib.nullcontext()

eval_tools._EVAL_MODULES["runner"] = SlowRunner()
eval_tools._EVAL_MODULES["backend"] = StubBackend()
import server
sys.exit(server.main())
"""

    def test_sigterm_during_running_eval_writes_interrupted_run_json(self):
        tmp = tempfile.mkdtemp(prefix="opskeeper-eval-sigterm-")
        self.addCleanup(shutil.rmtree, tmp, ignore_errors=True)
        env = {
            **os.environ,
            "OPSKEEPER_EVAL_BACKEND": "fake",
            "OPSKEEPER_SKIP_HEALTH_CHECK": "1",
            "PYTHONPATH": os.pathsep.join([HERE, str(PLUGIN_ROOT / "eval"), str(PLUGIN_ROOT)]),
        }
        env.pop("OPSKEEPER_GATEWAY_KEY", None)
        proc = subprocess.Popen(
            [sys.executable, "-c", self._BOOT, tmp],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            env=env, cwd=str(PLUGIN_ROOT), text=True,
        )
        try:
            self._rpc(proc, 1, "initialize", {})
            reply = self._rpc(proc, 2, "tools/call", {
                "name": "eval.run", "arguments": {"scenario": "slow_scenario", "timeout": 600},
            })
            self.assertNotIn("error", reply, reply)
            run_id = reply["result"]["run_id"]
            time.sleep(0.5)  # 让 worker 进入 sleep(60)
            self.assertIsNone(proc.poll(), "server should still be running")

            proc.send_signal(signal.SIGTERM)
            try:
                proc.wait(timeout=20)
            except subprocess.TimeoutExpired:
                proc.kill()
                self.fail(f"server did not exit on SIGTERM; stderr={proc.stderr.read()}")
            stderr = proc.stderr.read()
            self.assertEqual(proc.returncode, 0, stderr)
        finally:
            if proc.poll() is None:
                proc.kill()

        out_dir = Path(tmp) / run_id
        run_json_path = out_dir / "run.json"
        self.assertTrue(run_json_path.is_file(), f"missing {run_json_path}; dir={list(out_dir.iterdir())}")
        run_json = json.loads(run_json_path.read_text(encoding="utf-8"))
        self.assertEqual(run_json["run_id"], run_id)
        self.assertEqual(run_json["status"], "interrupted")
        self.assertEqual(run_json["scenario"], "slow_scenario")
        self.assertTrue((out_dir / "summary.json").is_file())
        self.assertTrue((out_dir / "summary.md").is_file())

    @staticmethod
    def _rpc(proc, req_id, method, params):
        """发一条 JSON-RPC 并读回同 id 的响应（跳过 notify / 其它 id）。"""
        proc.stdin.write(json.dumps({
            "jsonrpc": "2.0", "id": req_id, "method": method, "params": params,
        }) + "\n")
        proc.stdin.flush()
        deadline = time.time() + 30
        while time.time() < deadline:
            line = proc.stdout.readline()
            if not line:
                raise AssertionError(f"server exited early; stderr={proc.stderr.read()}")
            try:
                msg = json.loads(line)
            except json.JSONDecodeError:
                continue
            if msg.get("id") == req_id:
                return msg
        raise AssertionError(f"no response for id={req_id} within 30s")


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
