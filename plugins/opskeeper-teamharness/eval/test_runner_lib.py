"""eval/runner.py 库化后的导入契约测试。

只验证「库」这一面：导入无副作用（不起 fake HTTP server）、`list_scenarios()`
暴露 3 个剧本、`write_reports()` 从最小假结果产出 3 类报告文件。
剧本本身的断言由 `python3 eval/runner.py --all` 覆盖，这里不重复。
"""
from __future__ import annotations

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


def _serve_forever_threads() -> list[threading.Thread]:
    """进程内由 `HTTPServer.serve_forever` 驱动的线程（即 fake backend）。"""
    return [
        t for t in threading.enumerate()
        if getattr(getattr(t, "_target", None), "__name__", "") == "serve_forever"
    ]


class RunnerImportTest(unittest.TestCase):
    def test_import_has_no_side_effects(self):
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
