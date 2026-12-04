"""eval/backend.py 测试：EvalBackend 协议 + fake/real 双模式。

不依赖真实 opskeeper：real 路径打到一个进程内的「记录型」http.server，断言发出的
请求带 Bearer / HMAC 签名 / 租户头与 JSON-RPC 体；fake 路径断言状态按实例隔离、
线程不泄漏。覆盖 spec「支持 fake 与 real 两种后端模式」的 3 个场景。
"""
from __future__ import annotations

import hashlib
import hmac
import http.server
import json
import os
import socket
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
from pathlib import Path

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import backend  # noqa: E402
import runner  # noqa: E402

GATEWAY_KEY_ENV = backend.GATEWAY_KEY_ENV
TEST_KEY = "test-key-1234567890"


class _Env:
    """临时设置环境变量，退出时恢复（精确还原「未设置」状态）。"""

    def __init__(self, **kv: str):
        self.kv = kv
        self.saved: dict[str, str | None] = {}

    def __enter__(self):
        for k, v in self.kv.items():
            self.saved[k] = os.environ.get(k)
            os.environ[k] = v
        return self

    def __exit__(self, *exc):
        for k, v in self.saved.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v


def _no_gateway_key() -> _Env:
    """确保 OPSKEEPER_GATEWAY_KEY 未设置（机器上可能恰好配了）。"""
    os.environ.pop(GATEWAY_KEY_ENV, None)
    return _Env(**{})


class RecordingServer:
    """进程内记录型 backend：把收到的请求存进 list，按预设返回 JSON-RPC 响应。

    只在 ``backend.MCP_RPC_PATH`` 上提供 JSON-RPC；其它路径**先记录再回 404**——
    与真实 opskeeper 的 mux 一致（挂载点之外的路径就是 404），这样客户端打错路径时
    测试会在 HTTP 层就失败，而不是被一个「来者不拒」的假服务放过去。
    """

    def __init__(self, result=None, status=200, error=None, raw_body=None, path=None):
        self.requests: list[dict] = []
        self.result = result if result is not None else {"ok": True}
        self.status = status
        self.error = error
        self.raw_body = raw_body
        self.path = path  # None → 只在 backend.MCP_RPC_PATH 上服务；其它路径 404
        handler = self._make_handler()
        self.httpd = http.server.HTTPServer(("127.0.0.1", 0), handler)
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    def _make_handler(self):
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a, **k):
                pass

            def do_POST(self):
                length = int(self.headers.get("Content-Length", "0"))
                body = self.rfile.read(length) if length else b""
                outer.requests.append({
                    "method": self.command,
                    "path": self.path,
                    "headers": {k: v for k, v in self.headers.items()},
                    "body": body,
                })
                # 有效挂载路径：未显式指定时就是 backend.MCP_RPC_PATH；其它路径一律 404
                expected = backend.MCP_RPC_PATH if outer.path is None else outer.path
                if self.path != expected:
                    payload = json.dumps({"error": "not found", "path": self.path}).encode("utf-8")
                    self._respond(404, payload)
                    return
                if outer.raw_body is not None:
                    payload = outer.raw_body
                else:
                    resp = {"jsonrpc": "2.0", "id": 1}
                    if outer.error is not None:
                        resp["error"] = outer.error
                    else:
                        resp["result"] = outer.result
                    payload = json.dumps(resp).encode("utf-8")
                self._respond(outer.status, payload)

            def _respond(self, status, payload):
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        return Handler

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self.httpd.server_address[1]}"

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        self.thread.join(timeout=5)


def _free_port() -> int:
    """先绑定再释放，得到一个此刻没人监听的端口（连接会被拒绝）。"""
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class ModeSelectionTest(unittest.TestCase):
    def test_default_env_is_fake(self):
        with _Env(**{backend.BACKEND_MODE_ENV: ""}), _no_gateway_key():
            os.environ.pop(backend.BACKEND_MODE_ENV, None)
            b = backend.make_backend()
            try:
                self.assertIsInstance(b, backend.FakeEvalBackend)
            finally:
                b.close()
        with _Env(**{backend.BACKEND_MODE_ENV: "fake"}):
            b = backend.make_backend(None)
            try:
                self.assertIsInstance(b, backend.FakeEvalBackend)
            finally:
                b.close()
        b = backend.make_backend(" FAKE ")  # 大小写 / 空白不敏感
        try:
            self.assertIsInstance(b, backend.FakeEvalBackend)
        finally:
            b.close()

    def test_invalid_mode_lists_valid_options(self):
        # 显式参数非法
        with self.assertRaises(ValueError) as ctx:
            backend.make_backend("prod")
        msg = str(ctx.exception)
        for opt in ("fake", "real"):
            self.assertIn(opt, msg)
        self.assertIn("prod", msg)
        self.assertNotIn(backend.BACKEND_MODE_ENV, msg)  # 显式传参时不归咎环境变量
        # 环境变量非法
        with _Env(**{backend.BACKEND_MODE_ENV: "bogus"}):
            with self.assertRaises(ValueError) as ctx:
                backend.make_backend()
            msg = str(ctx.exception)
            self.assertIn("bogus", msg)
            self.assertIn(backend.BACKEND_MODE_ENV, msg)
            for opt in ("fake", "real"):
                self.assertIn(opt, msg)
        # 合法值不抛
        self.assertEqual(backend.resolve_backend_mode("real"), "real")
        self.assertEqual(backend.resolve_backend_mode(" Real "), "real")


class RealBackendCredentialTest(unittest.TestCase):
    def test_real_without_key_fails_before_any_http(self):
        # spec「real 模式下缺少凭据」：明确错误 + 不启动运行（这里 = 不发任何 HTTP）
        server = RecordingServer()
        try:
            with _no_gateway_key(), _Env(**{"OPSKEEPER_BACKEND_URL": server.url, backend.BACKEND_MODE_ENV: "real"}):
                with self.assertRaises(backend.MissingCredentialsError) as ctx:
                    backend.make_backend()  # 默认路径：环境变量选 real
                with self.assertRaises(backend.MissingCredentialsError):
                    backend.RealEvalBackend()
            self.assertIsInstance(ctx.exception, RuntimeError)
            self.assertIn(GATEWAY_KEY_ENV, str(ctx.exception))
            self.assertEqual(server.requests, [], "缺 key 时不应发出任何 HTTP 请求")
        finally:
            server.close()

    def test_missing_credentials_error_is_the_one_mcp_server_catches(self):
        # backend.py 按文件路径加载 mcp/auth.py 并登记为 "auth"：
        # 与 mcp/server.py 的 `import auth` 必须是同一个模块对象，否则 server.py 的
        # `except MissingCredentialsError` 接不住这里抛的异常。
        auth_mod = sys.modules[backend.AUTH_MODULE_NAME]
        self.assertIs(auth_mod, backend.auth)
        self.assertIs(backend.MissingCredentialsError, auth_mod.MissingCredentialsError)
        self.assertEqual(auth_mod.__spec__.origin, str(backend.MCP_DIR / "auth.py"))
        mcp_dir = str(backend.MCP_DIR)
        sys.path.insert(0, mcp_dir)
        try:
            import importlib
            imported = importlib.import_module("auth")
            self.assertIs(imported, auth_mod)
        finally:
            sys.path.remove(mcp_dir)


class McpRpcPathTest(unittest.TestCase):
    """锁定 JSON-RPC 挂载路径：常量本身 + 与生产 stdio 客户端 mcp/server.py 的一致性。

    背景：服务端真实挂载点是 /api/v1/mcp（cmd/opskeeper/main.go mux.Route("/api") →
    api.Group → mcpHandler.RegisterJSONRPC → core/manager/server/mcp/http.go
    r.Post("/v1/mcp")），而 mcp/server.py 用 `get_backend_url() + "/api/v1/mcp"`。
    backend.py 曾误写成 /v1/mcp，real 模式对真实后端会 404。
    """

    def test_module_constant_is_the_server_mount_path(self):
        self.assertEqual(backend.MCP_RPC_PATH, "/api/v1/mcp")
        self.assertIn("MCP_RPC_PATH", backend.__all__)

    def test_fake_and_real_backends_share_the_same_rpc_path(self):
        # 两个实现共用 mixin 的 _rpc_path；fake handler 也必须挂在同一路径，否则 fake 模式会 404
        self.assertEqual(backend.FakeEvalBackend._rpc_path, backend.MCP_RPC_PATH)
        self.assertEqual(backend.RealEvalBackend._rpc_path, backend.MCP_RPC_PATH)
        # 端到端：fake 实例经 HTTP 打 MCP_RPC_PATH 必须成功（不是 404）
        with backend.make_backend("fake") as b:
            self.assertEqual(b.call_tool("knowledge.query", {"q": "x"})["hits"][0]["score"], 0.95)

    def test_matches_production_stdio_client_mcp_server_py(self):
        # 只读源码做一致性检查（不 import mcp/server.py：它有模块级副作用）。
        # 锁定的是 server.py 里实际的 URL 拼接表达式，而不只是字符串出现过。
        src = backend.MCP_SERVER_PY.read_text(encoding="utf-8")
        needle = '+ "%s"' % backend.MCP_RPC_PATH
        self.assertTrue(needle in src,
                        f"mcp/server.py 未按 {needle!r} 拼接 URL（backend.MCP_RPC_PATH={backend.MCP_RPC_PATH!r}）；"
                        "两者必须指向同一个挂载路径")
        self.assertTrue('+ "/v1/mcp"' not in src, "mcp/server.py 不应再拼裸 /v1/mcp")


class RealBackendCallTest(unittest.TestCase):
    def test_real_call_tool_sends_signed_jsonrpc(self):
        # spec「real 模式调用后端」：已签名的 /api/v1/mcp 请求到达 opskeeper
        server = RecordingServer(result={"pass": True, "delta": {"rps": 1}})
        try:
            with _Env(**{
                GATEWAY_KEY_ENV: TEST_KEY,
                "OPSKEEPER_TENANT_ID": "tenant-xyz",
                "OPSKEEPER_BACKEND_URL": server.url + "/",  # 尾斜杠应被归一化
                "OPSKEEPER_TIMEOUT": "5",
            }):
                b = backend.RealEvalBackend()
                self.assertEqual(b.url, server.url)
                result = b.call_tool("recovery.verify", {"incident_id": "inc-1"})
                b.close()  # 无资源，幂等
                b.close()
            self.assertEqual(result, {"pass": True, "delta": {"rps": 1}})
            self.assertEqual(len(server.requests), 1)
            req = server.requests[0]
            # RecordingServer 对其它路径回 404，所以这里既验路径、也验「没打错路径」
            self.assertEqual((req["method"], req["path"]), ("POST", "/api/v1/mcp"))
            self.assertEqual(req["path"], backend.MCP_RPC_PATH)
            h = {k.lower(): v for k, v in req["headers"].items()}
            self.assertEqual(h["authorization"], f"Bearer {TEST_KEY}")
            self.assertEqual(h["x-opskeeper-tenant"], "tenant-xyz")
            self.assertEqual(h["content-type"], "application/json")
            self.assertEqual(h["x-opskeeper-version"], "v1")
            body = json.loads(req["body"])
            self.assertEqual(body["jsonrpc"], "2.0")
            self.assertEqual(body["method"], "tools/call")
            self.assertEqual(body["params"], {"name": "recovery.verify", "arguments": {"incident_id": "inc-1"}})
            self.assertIsInstance(body["id"], int)
            # 签名可独立复算：HMAC-SHA256(key, ts + "." + sha256(body))，与 auth.sign_request v2 一致
            expected = hmac.new(
                TEST_KEY.encode(),
                h["x-opskeeper-timestamp"].encode() + b"." + hashlib.sha256(req["body"]).hexdigest().encode(),
                hashlib.sha256,
            ).hexdigest()
            self.assertEqual(h["x-opskeeper-signature"], expected)
            self.assertEqual(h["x-opskeeper-body-sha256"], hashlib.sha256(req["body"]).hexdigest())
        finally:
            server.close()

    def test_real_call_to_wrong_path_is_404_not_silently_accepted(self):
        # 回归：RecordingServer 不再对任意路径放行；把 _rpc_path 改错必须立刻在 HTTP 层暴露
        server = RecordingServer(result={"ok": True})
        try:
            with _Env(**{GATEWAY_KEY_ENV: TEST_KEY, "OPSKEEPER_BACKEND_URL": server.url,
                         "OPSKEEPER_MAX_RETRIES": "0"}):
                b = backend.RealEvalBackend()
                original = b._rpc_path
                b._rpc_path = "/v1/mcp"  # 历史错误值
                try:
                    with self.assertRaises(backend.BackendCallError) as ctx:
                        b.call_tool("state.get", {"task_id": "t"})
                finally:
                    b._rpc_path = original
                self.assertIn("HTTP 404", str(ctx.exception))
                self.assertEqual(server.requests[0]["path"], "/v1/mcp")
        finally:
            server.close()

    def test_real_never_keeps_key_on_instance_or_in_repr(self):
        with _Env(**{GATEWAY_KEY_ENV: TEST_KEY, "OPSKEEPER_BACKEND_URL": "http://127.0.0.1:1"}):
            b = backend.RealEvalBackend()
        self.assertNotIn(TEST_KEY, repr(b))
        self.assertNotIn(TEST_KEY, json.dumps(vars(b), default=str))
        self.assertEqual(repr(b), "RealEvalBackend(url='http://127.0.0.1:1')")

    def test_real_unreachable_port_fails_fast(self):
        # 网络失败要快且清楚：OPSKEEPER_TIMEOUT=1、不重试
        port = _free_port()
        url = f"http://127.0.0.1:{port}"
        with _Env(**{
            GATEWAY_KEY_ENV: TEST_KEY,
            "OPSKEEPER_BACKEND_URL": url,
            "OPSKEEPER_TIMEOUT": "1",
            "OPSKEEPER_MAX_RETRIES": "0",
        }):
            b = backend.RealEvalBackend()
            t0 = time.monotonic()
            with self.assertRaises(backend.BackendCallError) as ctx:
                b.call_tool("knowledge.query", {"q": "x"})
            elapsed = time.monotonic() - t0
        self.assertLess(elapsed, 5.0, f"失败太慢: {elapsed:.2f}s")
        msg = str(ctx.exception)
        self.assertIn("unreachable", msg)
        self.assertIn(f"127.0.0.1:{port}", msg)
        self.assertNotIn(TEST_KEY, msg)
        self.assertIsInstance(ctx.exception.__cause__, (urllib.error.URLError, OSError))
        self.assertIsInstance(ctx.exception, RuntimeError)

    def test_real_http_4xx_and_jsonrpc_error_surface_as_backend_call_error(self):
        server = RecordingServer(status=403, error={"code": -32000, "message": "denied"})
        try:
            with _Env(**{
                GATEWAY_KEY_ENV: TEST_KEY,
                "OPSKEEPER_BACKEND_URL": server.url,
                "OPSKEEPER_MAX_RETRIES": "3",  # 4xx 不应重试
            }):
                b = backend.RealEvalBackend()
                with self.assertRaises(backend.BackendCallError) as ctx:
                    b.call_tool("state.get", {"task_id": "t"})
                self.assertEqual(len(server.requests), 1, "4xx 不应重试")
                self.assertIn("HTTP 403", str(ctx.exception))
                self.assertIn("denied", str(ctx.exception))
                self.assertNotIn(TEST_KEY, str(ctx.exception))
        finally:
            server.close()
        # HTTP 200 但 JSON-RPC error 体（opskeeper 的工具级失败）
        server = RecordingServer(status=200, error={"code": -32602, "message": "invalid params"})
        try:
            with _Env(**{GATEWAY_KEY_ENV: TEST_KEY, "OPSKEEPER_BACKEND_URL": server.url}):
                b = backend.RealEvalBackend()
                with self.assertRaises(backend.BackendCallError) as ctx:
                    b.call_tool("nope")
                self.assertIn("-32602", str(ctx.exception))
                self.assertIn("invalid params", str(ctx.exception))
        finally:
            server.close()


class FakeBackendStateTest(unittest.TestCase):
    def test_fake_handler_has_no_class_level_mutable_state(self):
        for name, value in vars(backend.FakeOpskeeperBackend).items():
            self.assertFalse(
                isinstance(value, (list, dict, set)),
                f"FakeOpskeeperBackend.{name} 是类级可变共享状态",
            )

    def test_fake_state_is_per_instance_over_http(self):
        a = backend.FakeEvalBackend()
        b = backend.FakeEvalBackend()
        try:
            self.assertIsNot(a.state, b.state)
            a.state.recovery_results["inc-1"] = {"pass": False, "why": "only in a"}
            # 经 HTTP 读：a 看到 a 的预设，b 看到默认值
            self.assertEqual(a.call_tool("recovery.verify", {"incident_id": "inc-1"}), {"pass": False, "why": "only in a"})
            self.assertEqual(b.call_tool("recovery.verify", {"incident_id": "inc-1"})["pass"], True)
            # REST state 也按实例隔离
            self._put_state(a.url, "t-9", {"phase": "postmortem"})
            self.assertEqual(self._get_state(a.url, "t-9"), {"phase": "postmortem"})
            self.assertEqual(self._get_state(b.url, "t-9"), {})
            self.assertEqual(b.state.state_db, {})
            # fail_count 记在各自实例上
            self.assertEqual(a.state.fail_count["mcp:recovery.verify"], 0)
            self.assertEqual(b.state.fail_count["mcp:recovery.verify"], 0)
        finally:
            a.close()
            b.close()

    def test_fake_call_tool_round_trips_known_tools(self):
        b = backend.FakeEvalBackend()
        try:
            self.assertEqual(b.call_tool("knowledge.query", {"q": "pg pool"})["hits"][0]["title"], "Runbook: pg conn pool")
            r = b.call_tool("loop.investigate", {"incident_id": "x", "_confidence": 0.5})
            self.assertEqual((r["root_cause"], r["confidence"]), ("pg-conn-pool-saturation", 0.5))
            self.assertEqual(b.call_tool("anything.else", {"a": 1}), {"echo": "anything.else", "args": {"a": 1}})
            self.assertEqual(b.call_tool("no.args"), {"echo": "no.args", "args": {}})
            self.assertTrue(b.url.startswith("http://127.0.0.1:"))
        finally:
            b.close()

    def _put_state(self, url, task_id, payload):
        req = urllib.request.Request(
            f"{url}/v1/state/{task_id}", data=json.dumps(payload).encode(), method="PUT",
        )
        with urllib.request.urlopen(req, timeout=5) as resp:
            self.assertEqual(resp.status, 200)

    def _get_state(self, url, task_id):
        with urllib.request.urlopen(f"{url}/v1/state/{task_id}", timeout=5) as resp:
            return json.loads(resp.read())["state"]

    def test_context_manager_shuts_thread_down_and_closes_socket(self):
        before = threading.active_count()
        with backend.make_backend("fake") as b:
            inside = threading.active_count()
            url = b.url
            self.assertEqual(inside, before + 1)
        self.assertEqual(threading.active_count(), before, "with 结束后 serve_forever 线程必须退出")
        with self.assertRaises((urllib.error.URLError, OSError)):
            urllib.request.urlopen(url + "/healthz", timeout=2)
        # 显式 close() 同样不泄漏
        b2 = backend.FakeEvalBackend()
        b2.close()
        self.assertEqual(threading.active_count(), before)

    def test_exception_inside_with_still_shuts_down(self):
        before = threading.active_count()
        with self.assertRaises(RuntimeError):
            with backend.FakeEvalBackend():
                raise RuntimeError("scenario blew up")
        self.assertEqual(threading.active_count(), before)


class TwoRunsDoNotShareStateTest(unittest.TestCase):
    def test_two_consecutive_recovery_verify_runs_do_not_share_state(self):
        before = threading.active_count()
        results = []
        for _ in range(2):
            with backend.make_backend("fake") as b:  # 每次运行一个独立实例
                self.assertEqual(b.state.state_db, {}, "新实例不应看到上一次运行写入的状态")
                r = runner.run_scenario("recovery_verify", b, Path(tempfile.gettempdir()))
                results.append(r)
                self.assertEqual(r.status, "pass")
                # 模拟运行期间往 fake 写状态；下一次运行（新实例）必须看不到
                req = urllib.request.Request(
                    f"{b.url}/v1/state/inc-recovery-001",
                    data=json.dumps({"phase": "postmortem"}).encode(), method="PUT",
                )
                urllib.request.urlopen(req, timeout=5).read()
                self.assertEqual(b.state.state_db["inc-recovery-001"], {"phase": "postmortem"})
        self.assertEqual(threading.active_count(), before)
        # 两次运行结果一致（忽略时间戳 / 耗时）
        def stable(r):
            return {k: v for k, v in runner.asdict(r).items() if k not in ("started_at", "duration_seconds")}
        self.assertEqual(stable(results[0]), stable(results[1]))
        self.assertEqual(results[0].assertions, results[1].assertions)


class CliRoutingTest(unittest.TestCase):
    def test_main_real_without_key_returns_nonzero_without_report_dir(self):
        # CLI：real 缺 key → 明确错误、不跑剧本、不建报告目录
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "must-not-exist"
            argv = sys.argv
            try:
                with _no_gateway_key(), _Env(**{backend.BACKEND_MODE_ENV: "real"}):
                    sys.argv = ["runner.py", "--all", "--out", str(out)]
                    rc = runner.main()
            finally:
                sys.argv = argv
            self.assertEqual(rc, 2)
            self.assertFalse(out.exists())

    def test_main_invalid_mode_is_an_argparse_error(self):
        argv = sys.argv
        try:
            with _Env(**{backend.BACKEND_MODE_ENV: "staging"}):
                sys.argv = ["runner.py", "--all"]
                with self.assertRaises(SystemExit) as ctx:
                    runner.main()
            self.assertEqual(ctx.exception.code, 2)
        finally:
            sys.argv = argv


if __name__ == "__main__":
    unittest.main()
