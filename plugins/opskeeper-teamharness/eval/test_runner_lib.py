"""eval/runner.py 库化后的导入契约测试。

只验证「库」这一面：导入无副作用（不起 fake HTTP server）、`list_scenarios()`
暴露 3 个剧本且注册表不漂移、`run_scenario()` 对未知剧本名抛 ValueError、
`write_reports()` 从最小假结果产出 3 类报告文件。
剧本本身的断言由 `python3 eval/runner.py --all` 覆盖，这里不重复。
"""
from __future__ import annotations

import importlib
import json
import os
import sys
import tempfile
import threading
import unittest
from pathlib import Path

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import runner  # noqa: E402
import backend  # noqa: E402


def _serve_forever_threads() -> list[threading.Thread]:
    """进程内由 `HTTPServer.serve_forever` 驱动的线程（即 fake backend）。"""
    return [
        t for t in threading.enumerate()
        if getattr(getattr(t, "_target", None), "__name__", "") == "serve_forever"
    ]


class RunnerImportTest(unittest.TestCase):
    def test_import_has_no_side_effects(self):
        # 重新执行模块顶层代码（等价于「导入」），对比前后存活线程数：
        # 若回归成在 import 时调用 make_backend()/FakeEvalBackend()，会多出一个 daemon 线程。
        # 这是主断言，不依赖线程的私有属性；下面的 serve_forever 检查仅作补充。
        importlib.reload(runner)
        before = threading.active_count()
        importlib.reload(runner)
        after = threading.active_count()
        self.assertEqual(
            after, before,
            f"import runner 不应启动线程（before={before}, after={after}）",
        )
        # 能执行到这里说明 `import runner` 成功；它不应顺带起 fake HTTP server
        self.assertEqual(_serve_forever_threads(), [], "import runner 不应启动 fake backend 线程")

    def test_module_exposes_library_api_and_cli(self):
        for fn in ("list_scenarios", "run_scenario", "write_reports", "main"):
            self.assertTrue(callable(getattr(runner, fn)), f"缺少 API: {fn}")


class ListScenariosTest(unittest.TestCase):
    def test_returns_three_scenarios_matching_registry_keys(self):
        metas = runner.list_scenarios()
        self.assertEqual([m.name for m in metas], list(runner.SCENARIOS.keys()))
        self.assertEqual([m.name for m in metas], ["alert_storm", "rca_loop", "recovery_verify"])

    def test_every_scenario_has_non_empty_description(self):
        for m in runner.list_scenarios():
            self.assertTrue(m.description.strip(), f"{m.name} 缺少 description")

    def test_scenarios_and_descriptions_registries_do_not_drift(self):
        """防注册表漂移：SCENARIOS 与 SCENARIO_DESCRIPTIONS 是两个平行字典。

        `list_scenarios()` 已对缺描述降级为空串（不再抛 KeyError），因此漂移不会
        在运行时报错——必须在这里显式断言两侧 key 集合一致，否则新增剧本漏登记
        描述时只会静默丢失 description。
        """
        self.assertEqual(set(runner.SCENARIOS), set(runner.SCENARIO_DESCRIPTIONS))

    def test_list_scenarios_degrades_to_empty_description_when_missing(self):
        # 注册表漂移时 list_scenarios() 不应抛异常（它会被 MCP eval.list_scenarios 直接调用）
        original = runner.SCENARIO_DESCRIPTIONS
        try:
            runner.SCENARIO_DESCRIPTIONS = {}  # 模拟所有描述都漏登记
            metas = runner.list_scenarios()
        finally:
            runner.SCENARIO_DESCRIPTIONS = original
        self.assertEqual([m.name for m in metas], list(runner.SCENARIOS.keys()))
        self.assertTrue(all(m.description == "" for m in metas))


class RunScenarioTest(unittest.TestCase):
    def test_unknown_scenario_raises_value_error_listing_available_names(self):
        # 必须是 ValueError（参数非法 → MCP 映射 -32602），而不是 KeyError：
        # 若上层捕获 KeyError，会把剧本体内的字典缺键 bug 误报成参数错误。
        with self.assertRaises(ValueError) as ctx:
            # backend 用不到：未知剧本名在触碰 backend 之前就抛 ValueError（所以传个占位对象）
            runner.run_scenario("nope", object(), None)  # type: ignore[arg-type]
        msg = str(ctx.exception)
        self.assertIn("nope", msg)
        for name in runner.SCENARIOS:
            self.assertIn(name, msg, f"错误信息应列出可用剧本 {name}")

    def test_scenario_backend_slot_is_eval_backend_not_a_placeholder(self):
        # 评审要求：EvalBackend 落地后 ScenarioBackend 直接删除、不做别名——参数位只有一种类型
        self.assertFalse(hasattr(runner, "ScenarioBackend"))
        self.assertIs(runner.EvalBackend, backend.EvalBackend)
        for fn in runner.SCENARIOS.values():
            self.assertEqual(fn.__annotations__["backend"], "EvalBackend")


class WriteReportsTest(unittest.TestCase):
    def _fake_results(self) -> list[runner.ScenarioResult]:
        return [
            runner.ScenarioResult(
                name=name, status="pass", started_at="2026-01-01T00:00:00+00:00",
                duration_seconds=0.0, metrics={"k": 1},
                assertions=[{"name": "a", "expected": 1, "actual": 1, "pass": True}],
                notes="n",
            )
            for name in ("alert_storm", "rca_loop", "recovery_verify")
        ]

    def test_produces_per_scenario_and_summary_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp)
            summary = runner.write_reports(self._fake_results(), out)
            for fname in ("alert_storm.json", "rca_loop.json", "recovery_verify.json",
                          "summary.json", "summary.md"):
                self.assertTrue((out / fname).is_file(), f"缺少报告文件 {fname}")
            self.assertEqual((summary["scenario_count"], summary["pass_count"], summary["fail_count"]),
                             (3, 3, 0))
            self.assertEqual(json.loads((out / "summary.json").read_text(encoding="utf-8")), summary)
            self.assertIn("| alert_storm | pass |", (out / "summary.md").read_text(encoding="utf-8"))

    def test_write_reports_creates_missing_out_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "nested" / "dir"
            runner.write_reports(self._fake_results(), out)
            self.assertTrue((out / "summary.json").is_file())


if __name__ == "__main__":
    unittest.main()
