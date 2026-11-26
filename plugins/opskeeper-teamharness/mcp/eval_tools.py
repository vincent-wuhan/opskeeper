#!/usr/bin/env python3
"""opskeeper-teamharness MCP eval 工具（plugin-local，进程内执行）。

D1：eval 工具是第三类路由（既不是 plugin-native REST，也不是 backend 透传）——
剧本在 MCP server 进程内执行，backend 无从得知本地剧本清单。
D2：run_id + 进程内 RunRegistry（dict + lock）+ 磁盘报告双写。
D3：工具名为 eval.list_scenarios / eval.run / eval.get_status / eval.get_report。

设计要点
--------
* **惰性导入**：`eval/runner.py` 与 `eval/backend.py` 只在真正调用 eval 工具时才
  加载（`spec_from_file_location`）。`initialize` / `tools/list` 因此保持快，
  且 eval 侧导入损坏不会连累整个 MCP server 启动。
* **eval/ 是 mcp/ 的兄弟目录**，两者都没有 `__init__.py`，裸模块名 `backend`
  极易撞名（mcp/ 下也有 `server.py` 等）。因此这里按文件路径加载并登记为
  **规范名**：`backend` → `sys.modules["backend"]`（`eval/runner.py` 内部
  `from backend import ...` 依赖这个名字）、`runner` → `sys.modules["runner"]`。
  `eval/backend.py` 自己按路径加载 `mcp/auth.py` 并登记为 `sys.modules["auth"]`，
  而 `mcp/server.py` 早已 `import auth`——两者收敛到同一个模块对象，所以
  `MissingCredentialsError` 是同一个类，server 能按类型捕获。
* **超时**用 `thread.join(timeout)` 实现：守护线程跑剧本，主控线程 join；
  join 超时即把终态置为 `timeout`。剧本线程即使稍后自行结束，也**不得**覆盖
  已经落定的终态（`_finish` 只在非终态时改写）。
* **同一剧本同时只允许一个运行实例**：`RunRegistry` 维护 per-scenario 锁，
  重入时返回带既有 `run_id` 的 JSON-RPC 错误。
"""

from __future__ import annotations

import atexit
import importlib.util
import json
import logging
import os
import threading
import time
import uuid
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Optional

log = logging.getLogger("opskeeper-mcp-eval")

# eval/ 与 mcp/ 的公共祖先：plugins/opskeeper-teamharness
PLUGIN_ROOT = Path(__file__).resolve().parent.parent
EVAL_DIR = PLUGIN_ROOT / "eval"
REPORTS_DIR = EVAL_DIR / "reports"

# 后端模式环境变量与默认超时
BACKEND_MODE_ENV = "OPSKEEPER_EVAL_BACKEND"
TIMEOUT_ENV = "OPSKEEPER_EVAL_TIMEOUT"
DEFAULT_TIMEOUT_SECONDS = 600

# 终态集合：进入终态后不再被后台线程改写
TERMINAL_STATES = frozenset({"pass", "fail", "timeout", "error", "interrupted"})

# 运行中（未终态）的状态
ACTIVE_STATES = frozenset({"pending", "running"})

# JSON-RPC 错误码
INVALID_PARAMS = -32602
SERVER_ERROR = -32000

# eval 工具 → 处理函数（与 names.PLUGIN_LOCAL_EVAL 的 handler 名一致）
EVAL_TOOL_HANDLERS = {
    "eval.list_scenarios": "handle_list_scenarios",
    "eval.run": "handle_run",
    "eval.get_status": "handle_get_status",
    "eval.get_report": "handle_get_report",
}


# ── eval/ 模块惰性加载 ────────────────────────────────────────────────────
_EVAL_MODULES: dict[str, Any] = {}
# RLock：load_runner() 持锁时内部会调 load_eval_backend()，同线程二次拿锁必须可重入，
# 否则死锁（曾导致 eval.* 工具首次调用永久挂起）。
_EVAL_LOAD_LOCK = threading.RLock()


def _load_module(module_name: str, file_path: Path) -> Any:
    """按文件路径加载模块并登记到 sys.modules[module_name]。

    登记规范名是必需的：`eval/runner.py` 内部 `from backend import ...` 只认
    裸名 `backend`，而 `eval/backend.py` 需要 `sys.modules["auth"]` 命中
    `mcp/server.py` 已导入的同一个 auth 模块。
    """
    import sys

    existing = sys.modules.get(module_name)
    if existing is not None and getattr(existing, "__file__", None) == str(file_path):
        return existing
    spec = importlib.util.spec_from_file_location(module_name, str(file_path))
    if spec is None or spec.loader is None:  # pragma: no cover - 文件缺失属于安装损坏
        raise ImportError(f"cannot load {file_path}")
    module = importlib.util.module_from_spec(spec)
    sys.modules[module_name] = module
    try:
        spec.loader.exec_module(module)
    except Exception:
        sys.modules.pop(module_name, None)
        raise
    return module


def _load_auth_module() -> Any:
    """加载 mcp/auth.py（复用 sys.modules["auth"]，与 eval/backend.py 同一策略）。

    不依赖 sys.path 上是否恰好有 mcp/ 目录：按文件路径加载，且优先复用已存在的
    `sys.modules["auth"]`（mcp/server.py 已 `import auth` 时就是同一个对象，
    所以 MissingCredentialsError 是同一个类）。
    """
    import sys

    existing = sys.modules.get("auth")
    if existing is not None and hasattr(existing, "has_gateway_key"):
        return existing
    auth_path = Path(__file__).resolve().parent / "auth.py"
    return _load_module("auth", auth_path)


def load_runner() -> Any:
    """加载 `eval/runner.py`（惰性）。

    先加载 `eval/backend.py`：`runner.py` 顶层 `from backend import ...` 依赖
    `sys.modules["backend"]` 已就位。
    """
    with _EVAL_LOAD_LOCK:
        if "runner" in _EVAL_MODULES:
            return _EVAL_MODULES["runner"]
        load_eval_backend()
        runner = _load_module("runner", EVAL_DIR / "runner.py")
        _EVAL_MODULES["runner"] = runner
        return runner


def load_eval_backend() -> Any:
    """加载 `eval/backend.py`（惰性）。"""
    with _EVAL_LOAD_LOCK:
        if "backend" in _EVAL_MODULES:
            return _EVAL_MODULES["backend"]
        backend = _load_module("backend", EVAL_DIR / "backend.py")
        _EVAL_MODULES["backend"] = backend
        return backend


def _scenario_names() -> list[str]:
    """当前已注册剧本名（加载失败时返回空列表，不抛给调用方）。"""
    try:
        runner = load_runner()
    except Exception as exc:  # pragma: no cover - eval 侧导入损坏
        log.error("failed to load eval runner: %s: %s", type(exc).__name__, exc)
        return []
    return [meta.name for meta in runner.list_scenarios()]


# ── RunRegistry ───────────────────────────────────────────────────────────
class RunRecord:
    """一次 eval 运行的内存状态。"""

    __slots__ = (
        "run_id", "scenario", "status", "started_at", "finished_at",
        "results", "error", "out_dir", "thread", "timeout_seconds",
    )

    def __init__(self, run_id: str, scenario: str, out_dir: Path, timeout_seconds: float) -> None:
        self.run_id = run_id
        self.scenario = scenario
        self.status = "pending"
        self.started_at = time.time()
        self.finished_at: Optional[float] = None
        self.results: list[dict[str, Any]] = []
        self.error: Optional[str] = None
        self.out_dir = out_dir
        self.thread: Optional[threading.Thread] = None
        self.timeout_seconds = timeout_seconds

    def snapshot(self) -> dict[str, Any]:
        """状态快照：status / 已耗时 / 已完成的剧本列表。"""
        end = self.finished_at if self.finished_at is not None else time.time()
        return {
            "run_id": self.run_id,
            "scenario": self.scenario,
            "status": self.status,
            "elapsed_seconds": round(end - self.started_at, 3),
            "completed": [r.get("name") for r in self.results if r.get("name")],
            "timeout_seconds": self.timeout_seconds,
            "started_at": datetime.fromtimestamp(self.started_at, timezone.utc).isoformat(),
            "error": self.error,
        }


class RunRegistry:
    """进程内 eval 运行注册表：dict + lock。

    状态机：pending → running → (pass | fail | timeout | error | interrupted)。
    进入终态后不再被后台线程改写（timeout / interrupted 由主控线程落定）。
    """

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._runs: dict[str, RunRecord] = {}
        # per-scenario 运行锁：同一剧本同时只允许一个实例
        self._scenario_locks: dict[str, str] = {}

    # ── 读 ──────────────────────────────────────────────────────────────
    def get(self, run_id: str) -> Optional[RunRecord]:
        with self._lock:
            return self._runs.get(run_id)

    def running_run_for(self, scenario: str) -> Optional[str]:
        """返回该剧本当前正在运行（未终态）的 run_id；无则 None。"""
        with self._lock:
            run_id = self._scenario_locks.get(scenario)
            if run_id is None:
                return None
            record = self._runs.get(run_id)
            if record is None or record.status in TERMINAL_STATES:
                return None
            return run_id

    def snapshot(self, run_id: str) -> Optional[dict[str, Any]]:
        record = self.get(run_id)
        return record.snapshot() if record is not None else None

    # ── 写 ──────────────────────────────────────────────────────────────
    def create(self, scenario: str, timeout_seconds: float) -> tuple[RunRecord, Optional[str]]:
        """登记一次新运行。

        返回 (record, conflict_run_id)：conflict_run_id 非 None 表示同一剧本
        已有运行实例，调用方须拒绝本次启动。
        """
        run_id = new_run_id()
        out_dir = REPORTS_DIR / run_id
        record = RunRecord(run_id, scenario, out_dir, timeout_seconds)
        with self._lock:
            existing = self._scenario_locks.get(scenario)
            if existing is not None:
                other = self._runs.get(existing)
                if other is not None and other.status not in TERMINAL_STATES:
                    return record, existing
            self._runs[run_id] = record
            self._scenario_locks[scenario] = run_id
        return record, None

    def mark_running(self, run_id: str) -> None:
        with self._lock:
            record = self._runs.get(run_id)
            if record is not None and record.status not in TERMINAL_STATES:
                record.status = "running"

    def append_result(self, run_id: str, result: dict[str, Any]) -> None:
        with self._lock:
            record = self._runs.get(run_id)
            if record is not None:
                record.results.append(result)

    def finish(self, run_id: str, status: str, error: Optional[str] = None) -> bool:
        """落定终态。已是终态则不覆盖（返回 False）。

        这一条是超时语义的正确性保证：剧本线程晚到结束时调用 `_finish(...,"pass")`
        不会覆盖主控线程已经写入的 `timeout`。
        """
        with self._lock:
            record = self._runs.get(run_id)
            if record is None:
                return False
            if record.status in TERMINAL_STATES:
                return False
            record.status = status
            record.error = error
            record.finished_at = time.time()
            if self._scenario_locks.get(record.scenario) == run_id:
                self._scenario_locks.pop(record.scenario, None)
            return True

    def mark_interrupted(self) -> list[str]:
        """把仍在运行的记录标记为 interrupted（server 退出钩子用）。"""
        with self._lock:
            pending = [
                r.run_id for r in self._runs.values()
                if r.status in ACTIVE_STATES
            ]
        for run_id in pending:
            self.finish(run_id, "interrupted", error="server exited while the run was active")
        return pending


REGISTRY = RunRegistry()


def new_run_id() -> str:
    """run_id = {timestamp}-{short_uuid}（D2）。"""
    stamp = datetime.now().strftime("%Y%m%d-%H%M%S")
    return f"{stamp}-{uuid.uuid4().hex[:8]}"


# ── 超时默认值 ────────────────────────────────────────────────────────────
def default_timeout_seconds() -> float:
    raw = os.environ.get(TIMEOUT_ENV, "")
    try:
        value = float(raw)
    except (TypeError, ValueError):
        return float(DEFAULT_TIMEOUT_SECONDS)
    if value <= 0:
        return float(DEFAULT_TIMEOUT_SECONDS)
    return value


def resolve_timeout(raw: Any) -> float:
    """解析 eval.run 的 timeout 参数（秒）。非法值退回默认超时。"""
    if raw is None:
        return default_timeout_seconds()
    try:
        value = float(raw)
    except (TypeError, ValueError):
        return default_timeout_seconds()
    if value <= 0:
        return default_timeout_seconds()
    return value


# ── 执行 ──────────────────────────────────────────────────────────────────
def _execute_scenario(record: RunRecord) -> None:
    """在后台线程里跑一个剧本并把结果落盘（worker 线程）。"""
    runner = load_runner()
    backend_mod = load_eval_backend()
    try:
        with backend_mod.make_backend() as backend:
            result = runner.run_scenario(record.scenario, backend, record.out_dir)
            result_dict = {
                "name": result.name,
                "status": result.status,
                "started_at": result.started_at,
                "duration_seconds": result.duration_seconds,
                "metrics": result.metrics,
                "assertions": result.assertions,
                "notes": result.notes,
            }
            REGISTRY.append_result(record.run_id, result_dict)
            # 落盘：<scenario>.json / summary.json / summary.md
            runner.write_reports([result], record.out_dir)
            # 终态：pass / fail 由剧本自身的 status 决定
            REGISTRY.finish(record.run_id, "pass" if result.status == "pass" else "fail")
    except backend_mod.MissingCredentialsError as exc:
        # 缺凭据（real 模式无 GatewayKey）：记 error，不让线程崩掉
        REGISTRY.finish(record.run_id, "error", error=str(exc))
    except Exception as exc:
        log.exception("eval run failed: run_id=%s scenario=%s", record.run_id, record.scenario)
        REGISTRY.finish(record.run_id, "error", error=f"{type(exc).__name__}: {exc}")


def start_run(record: RunRecord) -> None:
    """启动后台执行：worker 线程跑剧本，主控线程 join(timeout) 落定终态。

    主控线程是 daemon 的，主控 join 超时后即置 `timeout` 并返回；worker 线程
    继续跑（daemon，不阻塞进程退出），但它结束时调用的 `finish` 不会覆盖
    已经落定的 `timeout`。
    """
    worker = threading.Thread(
        target=_execute_scenario,
        args=(record,),
        name=f"eval-run-{record.run_id}",
        daemon=True,
    )
    record.thread = worker
    worker.start()

    supervisor = threading.Thread(
        target=_supervise,
        args=(record, worker),
        name=f"eval-supervisor-{record.run_id}",
        daemon=True,
    )
    supervisor.start()


def _supervise(record: RunRecord, worker: threading.Thread) -> None:
    """主控：join(timeout)。超时 → 终态 timeout（worker 后续完成不覆盖）。"""
    REGISTRY.mark_running(record.run_id)
    worker.join(record.timeout_seconds)
    if worker.is_alive():
        REGISTRY.finish(
            record.run_id, "timeout",
            error=f"scenario {record.scenario!r} exceeded timeout of {record.timeout_seconds}s",
        )
        log.warning("eval run timeout: run_id=%s scenario=%s", record.run_id, record.scenario)
        return
    # worker 已结束：若 worker 已落定终态（pass/fail/error），这里不再改写；
    # 只有 worker 还没来得及落定（例如极端时序）才兜底为 error。
    snapshot = REGISTRY.get(record.run_id)
    if snapshot is not None and snapshot.status not in TERMINAL_STATES:
        REGISTRY.finish(record.run_id, "error", error="scenario finished without a result")


# ── 退出钩子（3.7）────────────────────────────────────────────────────────
def _flush_interrupted() -> None:
    """server 退出时把仍在运行的 eval 标记为 interrupted，并落盘增量报告。

    剧本线程此时可能还在跑（daemon 线程随进程一起被终止），所以这里写一份
    「已完成部分」的增量报告到 eval/reports/<run_id>/。
    """
    try:
        interrupted = REGISTRY.mark_interrupted()
        for run_id in interrupted:
            record = REGISTRY.get(run_id)
            if record is None:
                continue
            try:
                runner = load_runner()
                results = [_as_scenario_result(runner, r) for r in record.results]
                if results:
                    runner.write_reports(results, record.out_dir)
            except Exception:  # pragma: no cover - 落盘失败不应影响退出
                log.exception("failed to flush interrupted eval report: run_id=%s", run_id)
        if interrupted:
            log.warning("marked %d eval run(s) as interrupted on exit: %s", len(interrupted), interrupted)
    except Exception:  # pragma: no cover
        pass


def _as_scenario_result(runner: Any, raw: dict[str, Any]) -> Any:
    """把内存里的结果字典还原成 runner.ScenarioResult（供 write_reports 落盘）。"""
    return runner.ScenarioResult(
        name=raw.get("name", ""),
        status=raw.get("status", "fail"),
        started_at=raw.get("started_at", ""),
        duration_seconds=raw.get("duration_seconds", 0.0),
        metrics=raw.get("metrics", {}),
        assertions=raw.get("assertions", []),
        notes=raw.get("notes", ""),
    )


atexit.register(_flush_interrupted)


# ── 报告读取 ──────────────────────────────────────────────────────────────
def report_dir_for(run_id: str) -> Path:
    return REPORTS_DIR / run_id


def _read_report_from_disk(run_id: str) -> Optional[dict[str, Any]]:
    """从 eval/reports/<run_id>/ 读报告：JSON 主体 + markdown。

    进程重启后内存里没有该 run_id，但磁盘报告仍在——这是「历史 run_id」路径。
    """
    out_dir = report_dir_for(run_id)
    summary_path = out_dir / "summary.json"
    if not summary_path.is_file():
        return None
    try:
        summary = json.loads(summary_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None
    markdown = ""
    md_path = out_dir / "summary.md"
    if md_path.is_file():
        try:
            markdown = md_path.read_text(encoding="utf-8")
        except OSError:
            markdown = ""
    results = summary.get("results", [])
    return {
        "run_id": run_id,
        "status": _summary_status(summary),
        "summary": summary,
        "results": results,
        "markdown": markdown,
        "report_dir": str(out_dir),
        "still_running": False,
        "source": "disk",
    }


def _summary_status(summary: dict[str, Any]) -> str:
    fail_count = int(summary.get("fail_count", 0) or 0)
    return "fail" if fail_count > 0 else "pass"


# ── 工具处理函数（server 通过 names.PLUGIN_LOCAL_EVAL 路由到这里）────────
def handle_list_scenarios(arguments: dict[str, Any], req_id: Any) -> dict[str, Any]:
    """eval.list_scenarios → {scenarios: [{name, description}]}"""
    try:
        runner = load_runner()
        scenarios = [
            {"name": meta.name, "description": meta.description}
            for meta in runner.list_scenarios()
        ]
    except Exception as exc:
        log.exception("eval.list_scenarios failed")
        return _error(req_id, SERVER_ERROR, f"failed to load eval scenarios: {type(exc).__name__}: {exc}")
    return _result(req_id, {"scenarios": scenarios, "count": len(scenarios)})


def handle_run(arguments: dict[str, Any], req_id: Any) -> dict[str, Any]:
    """eval.run → 异步启动剧本，立即返回 {run_id, status}。

    校验顺序（重要）：
      1. 剧本名未知 → -32602，且**不启动任何后台任务**；
      2. real 模式缺 GatewayKey → -32000，同样不启动；
      3. 同一剧本已有运行实例 → JSON-RPC 错误，data 里带既有 run_id。
    """
    scenario = arguments.get("scenario")
    if not isinstance(scenario, str) or not scenario.strip():
        return _error(req_id, INVALID_PARAMS, "eval.run requires a non-empty 'scenario' argument",
                      data={"available": _scenario_names()})
    scenario = scenario.strip()

    try:
        runner = load_runner()
        available = [meta.name for meta in runner.list_scenarios()]
    except Exception as exc:
        log.exception("eval.run failed to load runner")
        return _error(req_id, SERVER_ERROR, f"failed to load eval runner: {type(exc).__name__}: {exc}")

    if scenario not in available:
        # 未知名：不启动任何任务
        return _error(
            req_id, INVALID_PARAMS,
            f"unknown scenario: {scenario!r}; available: {', '.join(available)}",
            data={"scenario": scenario, "available": available},
        )

    # 4.3：real 模式缺凭据 → 前置失败，不启动后台任务
    missing = _missing_credentials_error(req_id)
    if missing is not None:
        return missing

    timeout = resolve_timeout(arguments.get("timeout"))

    record, conflict = REGISTRY.create(scenario, timeout)
    if conflict is not None:
        # 同一剧本同时只允许一个运行实例
        return _error(
            req_id, INVALID_PARAMS,
            f"scenario {scenario!r} is already running (run_id={conflict})",
            data={"scenario": scenario, "run_id": conflict, "status": "running"},
        )

    start_run(record)
    snapshot = REGISTRY.snapshot(record.run_id) or {}
    return _result(req_id, {
        "run_id": record.run_id,
        "scenario": scenario,
        "status": snapshot.get("status", "pending"),
        "timeout_seconds": timeout,
        "report_dir": str(record.out_dir),
    })


def handle_get_status(arguments: dict[str, Any], req_id: Any) -> dict[str, Any]:
    """eval.get_status → 内存状态快照；未知 run_id → -32602。"""
    run_id = arguments.get("run_id")
    if not isinstance(run_id, str) or not run_id.strip():
        return _error(req_id, INVALID_PARAMS, "eval.get_status requires a non-empty 'run_id' argument")
    run_id = run_id.strip()

    snapshot = REGISTRY.snapshot(run_id)
    if snapshot is None:
        # 进程重启后内存状态丢失：按 spec「查询不存在的 run_id」返回 -32602
        return _error(req_id, INVALID_PARAMS, f"unknown run_id: {run_id!r}",
                      data={"run_id": run_id})
    return _result(req_id, snapshot)


def handle_get_report(arguments: dict[str, Any], req_id: Any) -> dict[str, Any]:
    """eval.get_report → 报告（JSON 主体 + markdown）。

    * 运行中：返回已完成部分 + still_running=true；
    * 结束：读 eval/reports/<run_id>/ 落盘报告；
    * 进程重启后的历史 run_id：内存没有但磁盘有 → 仍能读到；
    * 两者都没有 → -32602。
    """
    run_id = arguments.get("run_id")
    if not isinstance(run_id, str) or not run_id.strip():
        return _error(req_id, INVALID_PARAMS, "eval.get_report requires a non-empty 'run_id' argument")
    run_id = run_id.strip()

    record = REGISTRY.get(run_id)
    if record is not None:
        snapshot = record.snapshot()
        if record.status in ACTIVE_STATES:
            # 运行中：返回已完成部分并标明未结束
            partial = {
                "run_id": run_id,
                "scenario": record.scenario,
                "status": record.status,
                "still_running": True,
                "elapsed_seconds": snapshot["elapsed_seconds"],
                "completed": snapshot["completed"],
                "results": list(record.results),
                "summary": {
                    "scenario_count": len(record.results),
                    "pass_count": sum(1 for r in record.results if r.get("status") == "pass"),
                    "fail_count": sum(1 for r in record.results if r.get("status") != "pass"),
                    "results": list(record.results),
                },
                "markdown": "",
                "report_dir": str(record.out_dir),
            }
            return _result(req_id, partial)
        # 已结束：优先读磁盘报告（与 CLI 产物同构）
        payload = _read_report_from_disk(run_id)
        if payload is None:
            # 内存有记录但磁盘没有（落盘失败）：退回内存结果
            payload = {
                "run_id": run_id,
                "status": record.status,
                "summary": {
                    "scenario_count": len(record.results),
                    "pass_count": sum(1 for r in record.results if r.get("status") == "pass"),
                    "fail_count": sum(1 for r in record.results if r.get("status") != "pass"),
                    "results": list(record.results),
                },
                "results": list(record.results),
                "markdown": "",
                "report_dir": str(record.out_dir),
                "still_running": False,
                "source": "memory",
            }
        else:
            payload["status"] = record.status
        return _result(req_id, payload)

    # 内存没有：查磁盘上的历史报告（进程重启场景）
    payload = _read_report_from_disk(run_id)
    if payload is not None:
        return _result(req_id, payload)
    return _error(req_id, INVALID_PARAMS, f"unknown run_id: {run_id!r}", data={"run_id": run_id})


# ── 工具分发 ──────────────────────────────────────────────────────────────
def dispatch_eval_tool(tool_name: str, arguments: dict[str, Any], req_id: Any) -> Optional[dict[str, Any]]:
    """eval.* 工具的进程内分发入口。

    返回 None 表示该工具不是 eval 工具（调用方应继续走其它路由）。
    非 eval 工具名 → -32601。
    """
    handler_name = EVAL_TOOL_HANDLERS.get(tool_name)
    if handler_name is None:
        return None
    handler = globals().get(handler_name)
    if handler is None:  # pragma: no cover - 路由表与函数不同步
        return _error(req_id, SERVER_ERROR, f"eval handler not found: {handler_name}")
    try:
        return handler(arguments, req_id)
    except Exception as exc:  # pragma: no cover - handler 内部兜底
        log.exception("eval tool failed: %s", tool_name)
        return _error(req_id, SERVER_ERROR, f"eval tool failed: {type(exc).__name__}: {exc}")


# ── 错误响应辅助 ──────────────────────────────────────────────────────────
def _result(req_id: Any, payload: dict[str, Any]) -> dict[str, Any]:
    return {"jsonrpc": "2.0", "id": req_id, "result": payload}


def _error(req_id: Any, code: int, message: str, data: Any = None) -> dict[str, Any]:
    err: dict[str, Any] = {"code": code, "message": message}
    if data is not None:
        err["data"] = data
    return {"jsonrpc": "2.0", "id": req_id, "error": err}


def _missing_credentials_error(req_id: Any) -> Optional[dict[str, Any]]:
    """real 模式缺 GatewayKey → -32000（与 server.py 的 backend 路径同一措辞）。

    复用 mcp/auth.py 的 `has_gateway_key()` / `GATEWAY_KEY_MISSING_MESSAGE`，
    保证与 backend 透传路径的提示一致（也保证不含凭据本身）。
    """
    mode = (os.environ.get(BACKEND_MODE_ENV, "") or "").strip().lower()
    if mode != "real":
        return None
    auth_module = _load_auth_module()

    if auth_module.has_gateway_key():
        return None
    return _error(
        req_id, SERVER_ERROR, auth_module.GATEWAY_KEY_MISSING_MESSAGE,
        data={"missing_env": auth_module.GATEWAY_KEY_ENV, "backend_mode": "real"},
    )


__all__ = [
    "EVAL_TOOL_HANDLERS",
    "REGISTRY",
    "RunRecord",
    "RunRegistry",
    "default_timeout_seconds",
    "dispatch_eval_tool",
    "handle_get_report",
    "handle_get_status",
    "handle_list_scenarios",
    "handle_run",
    "load_eval_backend",
    "load_runner",
    "new_run_id",
    "resolve_timeout",
]
