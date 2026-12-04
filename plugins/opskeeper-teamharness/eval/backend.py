#!/usr/bin/env python3
"""eval backend 抽象：剧本通过同一接口访问「进程内 fake」或「真实 opskeeper」。

两种实现（由 ``OPSKEEPER_EVAL_BACKEND`` 选择，默认 fake）：

  - ``FakeEvalBackend``：进程内起一个 HTTP fake（``FakeOpskeeperBackend``），
    状态挂在**每个实例**上（不是类属性）——两次运行 / 两个并发 run 互不串台。
    用完必须 ``close()``（或 ``with``），否则 serve_forever 线程会泄漏。
  - ``RealEvalBackend``：对 ``OPSKEEPER_BACKEND_URL`` + ``MCP_RPC_PATH``（``/api/v1/mcp``）
    发已签名的 JSON-RPC ``tools/call``，签名 / Bearer / 租户头全部复用 ``mcp/auth.py``。
    缺 ``OPSKEEPER_GATEWAY_KEY`` 时在**构造期**就抛 ``MissingCredentialsError``，
    即「运行开始前」失败，不会发出任何 HTTP。

用法::

      from backend import make_backend
      with make_backend() as backend:            # 默认 fake
          result = backend.call_tool("recovery.verify", {"incident_id": "inc-1"})
      with make_backend("real") as backend:      # 缺 key 直接抛 MissingCredentialsError
          ...

本模块刻意只做一件「客户端」事：发已签名的 JSON-RPC ``tools/call``（含与
``mcp/server.py`` 同语义的重试策略）。不提供 tools/list、notifications、订阅等
任何 eval 用不到的能力；接口只覆盖 eval 真正用到的面。
"""
from __future__ import annotations

import http.client
import importlib.util
import json
import logging
import os
import sys
import threading
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any, Protocol
from urllib.parse import urlparse

HERE = Path(__file__).resolve().parent
PLUGIN_ROOT = HERE.parent
MCP_DIR = PLUGIN_ROOT / "mcp"
# 参考客户端（与 eval 共用 mcp/auth.py 的签名逻辑）；仅供测试做「路径不漂移」的一致性检查。
MCP_SERVER_PY = MCP_DIR / "server.py"

log = logging.getLogger("opskeeper-eval")

# ── 模式选择 ──────────────────────────────────────────────────────────────
BACKEND_MODE_ENV = "OPSKEEPER_EVAL_BACKEND"
BACKEND_MODES = ("fake", "real")
DEFAULT_BACKEND_MODE = "fake"


# ── 复用 mcp/auth.py（签名 / GatewayKey / 租户）────────────────────────────
# eval/ 与 mcp/ 是平级目录且都没有 __init__.py；`import auth` 只有在 mcp/ 位于
# sys.path 时才成立。这里按文件路径加载，并登记为规范名 "auth"：
#   - 若 mcp/server.py 已先 `import auth`，直接复用 sys.modules 里那个对象；
#   - 若本模块先加载，之后 server.py 的 `import auth` 也会拿到同一个对象。
# 两种顺序都收敛到**同一个** MissingCredentialsError 类，server.py 的
# `except MissingCredentialsError` 才能接住本模块抛出的异常。
AUTH_MODULE_NAME = "auth"


def _load_auth_module():
    existing = sys.modules.get(AUTH_MODULE_NAME)
    if existing is not None and hasattr(existing, "sign_request"):
        return existing
    spec = importlib.util.spec_from_file_location(AUTH_MODULE_NAME, str(MCP_DIR / "auth.py"))
    if spec is None or spec.loader is None:  # pragma: no cover - 文件缺失属于安装损坏
        raise ImportError(f"cannot load {MCP_DIR / 'auth.py'}")
    module = importlib.util.module_from_spec(spec)
    sys.modules[AUTH_MODULE_NAME] = module
    try:
        spec.loader.exec_module(module)
    except Exception:
        sys.modules.pop(AUTH_MODULE_NAME, None)
        raise
    return module


auth = _load_auth_module()

MissingCredentialsError = auth.MissingCredentialsError  # noqa: N816 - 供调用方按类型捕获
GATEWAY_KEY_ENV = auth.GATEWAY_KEY_ENV
get_backend_url = auth.get_backend_url
get_tenant_id = auth.get_tenant_id
sign_request = auth.sign_request


# ── JSON-RPC 挂载路径 ────────────────────────────────────────────────────────
# opskeeper 服务端真实挂载点：cmd/opskeeper/main.go `mux.Route("/api", …)` →
# `api.Group(agentteamsRouter)` → `mcpHandler.RegisterJSONRPC(agentteamsRouter)` →
# core/manager/server/mcp/http.go `r.Post("/v1/mcp", …)`，合成即 /api/v1/mcp。
# 生产 stdio 客户端 mcp/server.py（`get_backend_url() + "/api/v1/mcp"`）是本路径的
# 参照：两处必须一致，否则 real 模式对真实后端 404。测试
# test_backend.py::McpRpcPathTest 会同时锁定本常量与 server.py 的字面量。
MCP_RPC_PATH = "/api/v1/mcp"


class BackendCallError(RuntimeError):
    """backend 调用失败：网络不可达 / 超时 / HTTP 非 2xx / JSON-RPC error 体 / 非 JSON。

    不含凭据：消息里只有 URL、状态码与响应体片段，从不带请求头。
    原始异常挂在 ``__cause__`` 上。
    """


# ── 协议 ──────────────────────────────────────────────────────────────────
class EvalBackend(Protocol):
    """剧本能用的最小 backend 面。

    ``url``        backend 根地址（fake 是进程内随机端口；real 是 OPSKEEPER_BACKEND_URL）
    ``call_tool``  发一次 JSON-RPC ``tools/call``，返回响应里的 ``result`` 成员；
                   缺凭据抛 ``MissingCredentialsError``，调用失败抛 ``BackendCallError``
    ``close``      释放资源（fake：停 HTTP 线程；real：无操作）。也支持 ``with``。
    """

    @property
    def url(self) -> str: ...

    def call_tool(self, name: str, arguments: dict[str, Any] | None = None) -> Any: ...

    def close(self) -> None: ...

    def __enter__(self) -> "EvalBackend": ...

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None: ...


def resolve_backend_mode(mode: str | None = None) -> str:
    """把 `mode`（None → 读 OPSKEEPER_EVAL_BACKEND）归一化为 'fake' | 'real'。

    大小写 / 首尾空白不敏感；未设置或空串 = 默认 fake。非法值抛 ValueError 并列出合法项。
    """
    raw = mode if mode is not None else os.environ.get(BACKEND_MODE_ENV, "")
    value = (raw or "").strip().lower()
    if not value:
        return DEFAULT_BACKEND_MODE
    if value not in BACKEND_MODES:
        raise ValueError(
            f"invalid eval backend mode {raw!r}"
            + (f" (from {BACKEND_MODE_ENV})" if mode is None else "")
            + f"; valid options: {', '.join(BACKEND_MODES)}"
        )
    return value


def make_backend(mode: str | None = None) -> EvalBackend:
    """按模式创建 backend：fake（默认）或 real。

    real 模式缺 GatewayKey 时在这里就抛 ``MissingCredentialsError``——调用方应先
    调本函数再启动任何运行 / 线程，从而做到「缺凭据不启动」。fake 实例用完需 ``close()``。
    """
    resolved = resolve_backend_mode(mode)
    if resolved == "real":
        return RealEvalBackend()
    return FakeEvalBackend()


# ── Fake：进程内 HTTP backend，状态按实例 ───────────────────────────────────
@dataclass
class FakeBackendState:
    """一次运行内 fake backend 的全部可变状态；每个 FakeEvalBackend 一份。"""

    alerts_db: list[dict[str, Any]] = field(default_factory=list)
    incidents_db: dict[str, dict[str, Any]] = field(default_factory=dict)
    recovery_results: dict[str, dict[str, Any]] = field(default_factory=dict)
    state_db: dict[str, dict[str, Any]] = field(default_factory=dict)
    audit_log: list[dict[str, Any]] = field(default_factory=list)
    skill_meta: dict[str, str] = field(default_factory=dict)
    fail_count: dict[str, int] = field(default_factory=dict)


class _FakeStateHTTPServer(HTTPServer):
    """把 per-run 状态挂在 server 实例上；handler 通过 ``self.server.state`` 读写。"""

    state: FakeBackendState


class FakeOpskeeperBackend(BaseHTTPRequestHandler):
    """极简 fake backend，覆盖 eval 3 剧本需要的 endpoints。

    状态不是类属性：每次请求从 ``self.server.state``（即所属 ``FakeEvalBackend``）读取，
    所以两个 fake 实例之间、两次运行之间互不共享。
    """

    def log_message(self, *args, **kwargs):
        pass

    @property
    def state(self) -> FakeBackendState:
        return self.server.state  # type: ignore[attr-defined]

    def do_GET(self):
        p = urlparse(self.path)
        if p.path == "/healthz":
            self._json(200, {"status": "ok"})
            return
        if p.path.startswith("/v1/state/"):
            task_id = p.path[len("/v1/state/"):]
            self._json(200, {"state": self.state.state_db.get(task_id, {})})
            return
        self._json(404, {"error": "not found", "path": p.path})

    def do_POST(self):
        p = urlparse(self.path)
        body = self._read_body()
        if p.path == MCP_RPC_PATH:
            self._handle_mcp(body)
            return
        if p.path == "/v1/hitl/decide":
            self.state.audit_log.append({"type": "hitl", "body": body})
            self._json(200, {"ok": True, "decision": body.get("decision")})
            return
        if p.path == "/v1/audit/append":
            self.state.audit_log.append({"type": "audit", "body": body})
            self._json(200, {"ok": True})
            return
        self._json(404, {"error": "not found"})

    def do_PUT(self):
        p = urlparse(self.path)
        body = self._read_body()
        if p.path.startswith("/v1/state/"):
            task_id = p.path[len("/v1/state/"):]
            self.state.state_db[task_id] = body
            self._json(200, {"ok": True})
            return
        self._json(404, {"error": "not found"})

    def _handle_mcp(self, body: dict[str, Any]) -> None:
        req = body.get("params") or {}
        tool = req.get("name", "")
        args = req.get("arguments") or {}
        # 模拟 instrument：跟踪调用次数
        key = f"mcp:{tool}"
        self.state.fail_count[key] = self.state.fail_count.get(key, 0)
        # 按 tool 分发
        if tool == "loop.investigate":
            self._json(200, {"jsonrpc": "2.0", "id": body.get("id"), "result": {
                "root_cause": "pg-conn-pool-saturation",
                "causal_chain": [{"from": "pool-exhaust", "to": "query-timeout"}],
                "symptom": "503 from API",
                "confidence": args.get("_confidence", 0.92),
            }})
            return
        if tool == "recovery.verify":
            task_id = args.get("incident_id", "")
            res = self.state.recovery_results.get(task_id, {
                "pass": True, "delta": {"rps": {"baseline": 1000, "current": 980, "tolerance": 0.05}},
            })
            self._json(200, {"jsonrpc": "2.0", "id": body.get("id"), "result": res})
            return
        if tool == "knowledge.query":
            self._json(200, {"jsonrpc": "2.0", "id": body.get("id"), "result": {"hits": [
                {"title": "Runbook: pg conn pool", "score": 0.95},
            ]}})
            return
        # 透传 echo
        self._json(200, {"jsonrpc": "2.0", "id": body.get("id"), "result": {"echo": tool, "args": args}})

    def _read_body(self) -> dict[str, Any]:
        length = int(self.headers.get("Content-Length", "0"))
        if not length:
            return {}
        raw = self.rfile.read(length)
        try:
            return json.loads(raw)
        except json.JSONDecodeError:
            return {}

    def _json(self, code: int, payload: Any) -> None:
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


# ── JSON-RPC 公共部分 ──────────────────────────────────────────────────────
def _tools_call_body(request_id: int, name: str, arguments: dict[str, Any] | None) -> bytes:
    payload = {
        "jsonrpc": "2.0",
        "id": request_id,
        "method": "tools/call",
        "params": {"name": name, "arguments": arguments or {}},
    }
    return json.dumps(payload, ensure_ascii=False).encode("utf-8")


def _unwrap_result(resp_body: bytes, url: str) -> Any:
    """解析 JSON-RPC 响应：有 ``error`` → BackendCallError；否则返回 ``result``。"""
    try:
        resp = json.loads(resp_body)
    except json.JSONDecodeError as e:
        raise BackendCallError(f"opskeeper returned non-JSON from {url}: {resp_body[:200]!r}") from e
    if not isinstance(resp, dict):
        raise BackendCallError(f"opskeeper returned non-object JSON-RPC response from {url}: {resp!r}"[:300])
    if "error" in resp:
        err = resp["error"]
        if isinstance(err, dict):
            detail = f"code={err.get('code')} message={err.get('message')}"
        else:
            detail = repr(err)
        raise BackendCallError(f"opskeeper tools/call failed at {url}: {detail}")
    return resp.get("result")


class _HttpClientMixin:
    """两个实现共用的「发 JSON-RPC tools/call」：只差 URL / 请求头 / 超时 / 重试策略。"""

    _request_counter: int
    _rpc_path: str = MCP_RPC_PATH  # fake 与 real 共用：fake 也必须挂在同一个路径上
    _rpc_timeout_seconds: float = 30.0
    _rpc_max_retries: int = 0

    def _headers_for(self, body: bytes) -> dict[str, str]:
        """子类决定请求头：fake 不签名（无凭据也可跑）；real 用 mcp/auth.sign_request。"""
        return {"Content-Type": "application/json"}

    def call_tool(self, name: str, arguments: dict[str, Any] | None = None) -> Any:
        self._request_counter += 1
        body = _tools_call_body(self._request_counter, name, arguments)
        url = self.url.rstrip("/") + self._rpc_path
        # real：sign_request 内部 get_gateway_key() 缺 key 抛 MissingCredentialsError，这里不捕获——
        # 它是「预期的配置错误」，必须原样到达调用方。
        headers = self._headers_for(body)
        resp_body = self._post_with_retry(url, body, headers)
        return _unwrap_result(resp_body, url)

    def _post_with_retry(self, url: str, body: bytes, headers: dict[str, str]) -> bytes:
        """与 mcp/server.py 的 http_request_with_retry 同语义：4xx 不重试；5xx / 网络错误 / 超时
        最多重试 ``_rpc_max_retries`` 次，指数退避。所有失败都包成 BackendCallError。"""
        last_exc: Exception | None = None
        for attempt in range(self._rpc_max_retries + 1):
            req = urllib.request.Request(url, data=body, headers=headers, method="POST")
            try:
                with urllib.request.urlopen(req, timeout=self._rpc_timeout_seconds) as resp:
                    return resp.read()
            except urllib.error.HTTPError as e:
                detail = e.read()[:200].decode("utf-8", errors="replace")
                last_exc = BackendCallError(f"opskeeper HTTP {e.code} from {url}: {detail}")
                if 400 <= e.code < 500:
                    raise last_exc from e
                log.warning("HTTP %d from %s (attempt %d/%d)", e.code, url, attempt + 1, self._rpc_max_retries + 1)
            except (urllib.error.URLError, http.client.HTTPException, TimeoutError, OSError) as e:
                last_exc = BackendCallError(f"opskeeper unreachable at {url}: {type(e).__name__}: {e}")
                last_exc.__cause__ = e
                log.warning("transport error from %s (attempt %d/%d): %s", url, attempt + 1,
                            self._rpc_max_retries + 1, last_exc)
            if attempt < self._rpc_max_retries:
                time.sleep(0.5 * (2 ** attempt))
        assert last_exc is not None
        raise last_exc

    def __enter__(self) -> Any:
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        self.close()


class FakeEvalBackend(_HttpClientMixin):
    """进程内 fake opskeeper：每实例独立 HTTPServer + 独立状态 + 独立 serve_forever 线程。"""

    THREAD_NAME = "eval-fake-backend"
    SHUTDOWN_JOIN_SECONDS = 5.0

    def __init__(self) -> None:
        self.state = FakeBackendState()
        self._request_counter = 0
        self._rpc_timeout_seconds = float(os.environ.get("OPSKEEPER_TIMEOUT", "30"))
        server = _FakeStateHTTPServer(("127.0.0.1", 0), FakeOpskeeperBackend)
        server.state = self.state
        self._server = server
        self._thread = threading.Thread(
            target=server.serve_forever, name=self.THREAD_NAME, daemon=True,
        )
        self._thread.start()
        self._closed = False

    @property
    def url(self) -> str:
        host, port = self._server.server_address[:2]
        return f"http://{host}:{port}"

    def close(self) -> None:
        """停 serve_forever 线程并关闭监听 socket；幂等，保证不泄漏线程。"""
        if self._closed:
            return
        self._closed = True
        try:
            self._server.shutdown()  # 阻塞到 serve_forever 退出
        finally:
            self._server.server_close()
            if self._thread is not threading.current_thread():
                self._thread.join(timeout=self.SHUTDOWN_JOIN_SECONDS)


# ── Real：真实 opskeeper /api/v1/mcp ──────────────────────────────────────
class RealEvalBackend(_HttpClientMixin):
    """对真实 opskeeper 发已签名的 ``tools/call``。URL / 租户 / key 全部取自环境，不落盘。

    构造即校验 GatewayKey：缺失时抛 ``MissingCredentialsError``，调用方据此在启动运行前失败。
    key 不保存在实例上——每次调用由 ``sign_request`` 从环境读取，不会出现在 repr / 日志里。
    """

    def __init__(self, base_url: str | None = None) -> None:
        auth.get_gateway_key()  # fail fast：缺 key 不启动
        self._base_url = (base_url if base_url is not None else get_backend_url()).rstrip("/")
        self._request_counter = 0
        self._rpc_timeout_seconds = float(os.environ.get("OPSKEEPER_TIMEOUT", "30"))
        self._rpc_max_retries = int(os.environ.get("OPSKEEPER_MAX_RETRIES", "1"))

    @property
    def url(self) -> str:
        return self._base_url

    def _headers_for(self, body: bytes) -> dict[str, str]:
        # 每次调用从环境读 key 并签名（不把 key 存在实例上）
        return sign_request(body)

    def close(self) -> None:
        """无资源需要释放。"""

    def __repr__(self) -> str:  # 不含任何凭据
        return f"{type(self).__name__}(url={self._base_url!r})"


__all__ = [
    "BACKEND_MODES",
    "BACKEND_MODE_ENV",
    "DEFAULT_BACKEND_MODE",
    "MCP_RPC_PATH",
    "BackendCallError",
    "EvalBackend",
    "FakeBackendState",
    "FakeEvalBackend",
    "FakeOpskeeperBackend",
    "MissingCredentialsError",
    "RealEvalBackend",
    "make_backend",
    "resolve_backend_mode",
]
