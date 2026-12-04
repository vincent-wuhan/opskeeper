#!/usr/bin/env python3
"""MCP server 无凭据启动加固（tasks 4.1 / 4.2，design D6）的进程级测试。

外部 AI 客户端（Codex / Claude Code）直连 stdio MCP server 时通常没有
OPSKEEPER_GATEWAY_KEY（它是 AgentTeams Worker 启动时由 controller 注入的）。
本测试把 server.py 作为真实子进程拉起、经 stdin/stdout 逐条往返，锁定：

  1. 无 key：initialize 与 tools/list 正常返回 result，stdout 保持纯 JSON-RPC
  2. 无 key：backend 透传 / plugin-native 调用返回 -32000 且点名
     OPSKEEPER_GATEWAY_KEY，进程仍存活并应答后续 tools/list
  3. 有 key（backend 指向不可达端口）：透传路径真的去连后端并以连接错误失败
     ——证明正常路径未被 (2) 的前置检查误伤；且 key 值不出现在 stderr

运行（两种方式等价）：
  python3 -m pytest plugins/opskeeper-teamharness/mcp/test_no_credentials.py
  python3 plugins/opskeeper-teamharness/mcp/test_no_credentials.py
"""
from __future__ import annotations

import io
import json
import logging
import os
import select
import subprocess
import sys
import threading
import time
import unittest
import unittest.mock

HERE = os.path.dirname(os.path.abspath(__file__))
SERVER = os.path.join(HERE, "server.py")

# 进程内测试需要导入同目录的 server / auth（mcp/ 不是 package，与 test_alignment.py 做法一致）
sys.path.insert(0, HERE)

import server  # noqa: E402
from auth import GATEWAY_KEY_MISSING_MESSAGE, MissingCredentialsError, get_gateway_key  # noqa: E402

# 不可达 backend：端口 9（discard）在本机几乎必然 connection refused，不会碰到真实服务
DEAD_BACKEND = "http://127.0.0.1:9"
# 可识别的 key 值：用于断言「key 绝不进日志」；"test" 这种普通词会误报
SECRET = "sk-secret-DO-NOT-LOG-7f3a9c"
PER_REQUEST_TIMEOUT = 15.0  # 单次往返上限：server 卡死时测试失败而不是挂起


def _rpc(req_id, method, params=None):
    msg = {"jsonrpc": "2.0", "id": req_id, "method": method}
    if params is not None:
        msg["params"] = params
    return msg


class StdioServer:
    """把 server.py 作为子进程拉起，按请求逐条往返（不是一次性灌完 stdin）。

    逐条往返才能证明「出错之后进程仍然活着并应答」——一次性灌入只能证明
    循环把缓冲区读完了。每次读都带 deadline，并在析构时 kill，杜绝挂起。
    """

    def __init__(self, env: dict[str, str]):
        self.proc = subprocess.Popen(
            [sys.executable, SERVER],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env=env,
        )
        self._stdout_tail: list[str] = []

    def call(self, req: dict, timeout: float = PER_REQUEST_TIMEOUT):
        """发一条请求，读一行响应。返回解析后的 dict；超时 / 进程退出则返回 None。"""
        assert self.proc.stdin is not None and self.proc.stdout is not None
        try:
            self.proc.stdin.write((json.dumps(req) + "\n").encode())
            self.proc.stdin.flush()
        except (BrokenPipeError, ValueError):  # 进程已死
            return None
        ready, _, _ = select.select([self.proc.stdout], [], [], timeout)
        if not ready:
            return None
        line = self.proc.stdout.readline()
        if not line:
            return None  # EOF：进程关掉了 stdout（即已退出）
        text = line.decode().rstrip("\n")
        self._stdout_tail.append(text)
        return json.loads(text)  # 非法 JSON = 日志漏到了 stdout，直接让测试失败

    def close(self, timeout: float = 5.0):
        """关 stdin 让主循环自然退出；超时则 kill。返回 (returncode, stderr)。"""
        if self.proc.poll() is None:
            try:
                if self.proc.stdin:
                    self.proc.stdin.close()
                self.proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()
        stderr = self.proc.stderr.read().decode(errors="replace") if self.proc.stderr else ""
        # 关闭全部管道，避免 ResourceWarning: unclosed file
        for stream in (self.proc.stdin, self.proc.stdout, self.proc.stderr):
            if stream is not None:
                try:
                    stream.close()
                except OSError:
                    pass
        return self.proc.returncode, stderr


def _env(**overrides) -> dict[str, str]:
    """基于当前环境，去掉 GatewayKey 与 health-check 开关后按需覆盖。"""
    env = {k: v for k, v in os.environ.items() if k != "OPSKEEPER_GATEWAY_KEY"}
    env.pop("OPSKEEPER_SKIP_HEALTH_CHECK", None)  # 不跳过启动期检查：要验证它对无 key 是容忍的
    env["OPSKEEPER_BACKEND_URL"] = DEAD_BACKEND
    env["OPSKEEPER_TIMEOUT"] = "2"
    env["OPSKEEPER_MAX_RETRIES"] = "0"  # 连接失败不重试，缩短用例
    env["PYTHONUNBUFFERED"] = "1"
    env.update(overrides)
    return env


def _tool_names(tools_list_resp: dict) -> list[str]:
    return [t["name"] for t in tools_list_resp["result"]["tools"]]


def _final_metrics(stderr: str) -> dict:
    """从子进程 stderr 里取最后一条 metrics JSON Line（Metrics 每次 incr 都 emit 一行）。"""
    lines = [ln for ln in stderr.splitlines() if '"event": "opskeeper_mcp_metrics"' in ln]
    assert lines, f"stderr 里没有 metrics JSON Line；stderr:\n{stderr}"
    return json.loads(lines[-1])


class _Recorder(logging.Handler):
    """把日志记录按 level 收进内存，断言不依赖 stderr 是否被重定向 / 缓冲。"""

    def __init__(self) -> None:
        super().__init__()
        self.records: list[logging.LogRecord] = []

    def emit(self, record: logging.LogRecord) -> None:
        self.records.append(record)

    def lines(self, level: int) -> list[str]:
        return [self.format(r) for r in self.records if r.levelno == level]


class NoCredentialsStartupTests(unittest.TestCase):
    """4.2：无 OPSKEEPER_GATEWAY_KEY 也能正常启动并提供 initialize / tools/list。"""

    def test_initialize_and_tools_list_work_without_key(self):
        srv = StdioServer(_env())
        try:
            started = time.monotonic()
            init = srv.call(_rpc(1, "initialize", {"protocolVersion": "2024-11-05"}))
            listing = srv.call(_rpc(2, "tools/list"))
            elapsed = time.monotonic() - started
        finally:
            rc, stderr = srv.close()

        self.assertEqual(rc, 0, f"server 退出码非 0；stderr:\n{stderr}")
        # initialize 返回协议能力声明
        self.assertIsNotNone(init, "initialize 无响应（超时或进程退出）")
        self.assertNotIn("error", init, f"initialize 返回了 error: {init}")
        self.assertEqual(init["id"], 1)
        self.assertEqual(init["result"]["serverInfo"]["name"], "opskeeper-teamharness")
        self.assertIn("protocolVersion", init["result"])
        # tools/list 返回非空工具目录
        self.assertIsNotNone(listing, "tools/list 无响应（超时或进程退出）")
        self.assertNotIn("error", listing, f"tools/list 返回了 error: {listing}")
        self.assertEqual(listing["id"], 2)
        names = _tool_names(listing)
        self.assertTrue(names, "tools/list 为空")
        self.assertIn("loop.investigate", names)
        self.assertIn("state.get", names)
        # 启动期不得去探测 backend：无 key 时 initialize 应当立刻应答，
        # 而不是等 health_check 对不可达地址的超时（health_check 自带硬编码 5s 超时，
        # 不读 OPSKEEPER_TIMEOUT；后者只作用于 tools/call）
        self.assertLess(elapsed, 1.5, f"无 key 启动耗时 {elapsed:.2f}s，疑似启动期仍去连 backend")
        # 无 key 时 stdout 两行都是合法 JSON-RPC（call() 已逐行 json.loads），
        # 日志只进 stderr；缺 key 跳过 health check 必须是 WARNING（而不是 INFO）：
        # 外部 AI 客户端的使用者需要被明确告知 backend 工具不可用、以及怎么修复
        self.assertEqual(len(srv._stdout_tail), 2)
        self.assertIn("health check skipped", stderr)
        self.assertIn("OPSKEEPER_GATEWAY_KEY", stderr)
        self.assertIn("backend tools will return -32000", stderr)
        self.assertRegex(
            stderr, r"\[WARNING\][^\n]*health check skipped[^\n]*OPSKEEPER_GATEWAY_KEY",
            f"缺 key 跳过 health check 应记 WARNING 并点名 OPSKEEPER_GATEWAY_KEY；stderr:\n{stderr}",
        )


class NoCredentialsBackendCallTests(unittest.TestCase):
    """4.1：无 key 时调用 backend 工具返回 -32000，进程存活并继续服务。"""

    def test_backend_calls_rejected_with_32000_and_server_survives(self):
        """透传与 plugin-native 两条路径都返回 -32000，且进程继续应答。"""
        srv = StdioServer(_env())
        try:
            self.assertIsNotNone(srv.call(_rpc(1, "initialize", {})))
            before = srv.call(_rpc(2, "tools/list"))
            self.assertIsNotNone(before)
            names_before = _tool_names(before)

            # backend 透传路径（→ opskeeper /api/v1/mcp）
            passthrough = srv.call(_rpc(3, "tools/call", {"name": "loop.investigate", "arguments": {}}))
            # plugin-native 路径（→ backend REST /api/v1/state/{task_id}），参数合法以便走到鉴权
            native = srv.call(_rpc(4, "tools/call", {"name": "state.get", "arguments": {"task_id": "t1"}}))
            # 出错之后进程必须仍然应答
            after = srv.call(_rpc(5, "tools/list"))
        finally:
            rc, stderr = srv.close()

        self.assertEqual(rc, 0, f"server 退出码非 0；stderr:\n{stderr}")
        for resp, req_id, label in ((passthrough, 3, "backend 透传"), (native, 4, "plugin-native")):
            self.assertIsNotNone(resp, f"{label} 调用无响应（超时或进程退出）")
            self.assertEqual(resp["id"], req_id)
            self.assertNotIn("result", resp, f"{label} 不该有 result: {resp}")
            err = resp["error"]
            self.assertEqual(err["code"], -32000, f"{label} 错误码应为 -32000，实际 {err}")
            self.assertIn("OPSKEEPER_GATEWAY_KEY", err["message"], f"{label} 错误信息未点名缺失的变量: {err}")
        # 如何注入：信息里要给出变量名=<值> 这种可操作的做法
        self.assertIn("OPSKEEPER_GATEWAY_KEY=<gateway-key>", passthrough["error"]["message"])
        self.assertEqual(passthrough["error"]["data"]["tool"], "loop.investigate")
        self.assertEqual(native["error"]["data"]["tool"], "state.get")

        self.assertIsNotNone(after, "-32000 之后 tools/list 无响应：进程没有保持存活")
        self.assertNotIn("error", after, f"出错后 tools/list 返回 error: {after}")
        self.assertEqual(_tool_names(after), names_before)
        # 预期错误按 WARNING 记录，而不是当成 internal error 打 traceback
        self.assertIn("rejected tools/call", stderr)
        self.assertNotIn("Traceback", stderr, "缺 key 不应被当成 internal error 打 traceback")
        self.assertNotIn("internal error", stderr)
        # metrics：缺 key 的拒绝与其它失败路径同样计数——透传只记 tools_call_failure，
        # plugin-native 两条都记（与 HTTPError / 不可达 / 非 JSON 分支一致）
        metrics = _final_metrics(stderr)
        by_tool = metrics["by_tool"]
        self.assertEqual(by_tool["loop.investigate"]["tools_call_failure"], 1)
        self.assertNotIn("plugin_native_call_failure", by_tool["loop.investigate"])
        self.assertEqual(by_tool["state.get"]["tools_call_failure"], 1)
        self.assertEqual(by_tool["state.get"]["plugin_native_call_failure"], 1,
                         "缺 key 拒绝 plugin-native 工具时也必须累加 plugin_native_call_failure")
        self.assertEqual(metrics["global"]["plugin_native_call_failure"], 1)
        # 拒绝的调用绝不能被记成 success
        self.assertEqual(metrics["global"].get("tools_call_success", 0), 0)
        self.assertEqual(metrics["global"].get("plugin_native_call_success", 0), 0)


class MissingCredentialsBackstopTests(unittest.TestCase):
    """缺 key 的集中兜底（backstop）：任何绕过 _missing_credentials_error() 前置检查、
    直接走到 sign_request() 的调用路径，都由主循环映射成 -32000 而不是 -32603。

    为什么要测这个：-32000 行为目前依赖每个 backend 调用点都记得先调
    _missing_credentials_error()。将来新增的分支（如 eval.* 工具 + RealEvalBackend）
    只要漏掉这一步，就会退化成 -32603 internal error + traceback。
    本测试用一个「忘了前置检查」的 handler 复现该退化场景，锁定兜底行为。

    测试方式：进程内直接驱动真实的 server.main()（stdin/stdout 换成内存管道），
    所以被测的就是生产环境那条 dispatch + except 链路，不是重新实现的替身。
    """

    def _run_main_with_forgetful_handler(self, requests: list[dict]) -> tuple[list[dict], list[logging.LogRecord], str]:
        """用「直接调 sign_request、不做前置检查」的 handler 跑一次真实的 main()。

        返回 (stdout 上的 JSON-RPC 响应, 捕获的日志记录, 捕获的 stderr 文本)。
        所有全局状态（sys.std* / HANDLERS / 环境变量 / logger handler）在 finally 里还原，
        避免污染同进程内的其它用例。
        """
        saved_streams = {name: getattr(server.sys, name) for name in ("stdin", "stdout", "stderr")}
        saved_handlers = dict(server.HANDLERS)
        saved_key = os.environ.pop(server.GATEWAY_KEY_ENV, None)
        recorder = _Recorder()
        logger = logging.getLogger("opskeeper-mcp")
        logger.addHandler(recorder)
        # 进程内跑 main() 时，server 的日志会同时流向 import 时绑定的真实 stderr
        # （root StreamHandler）——测试期间临时抬掉 root handler，避免污染测试输出；
        # 断言依据的是上面 recorder 捕获的 LogRecord，不依赖 stderr 文本。
        root = logging.getLogger()
        saved_root_handlers = list(root.handlers)
        for h in saved_root_handlers:
            root.removeHandler(h)
        # stdin 用真实 os.pipe + 后台线程喂：main() 的 `for line in sys.stdin` 会阻塞读，
        # 写端关闭（EOF）后循环自然退出——与子进程模式的退出方式一致。
        read_fd, write_fd = os.pipe()
        stdout_io, stderr_io = io.StringIO(), io.StringIO()
        feeder: threading.Thread | None = None
        try:
            def _forgetful_handler(req: dict) -> dict:
                # 「将来新增的 backend 工具」：没有 _missing_credentials_error() 前置检查，
                # 直接走到 sign_request() → get_gateway_key()
                return {"jsonrpc": "2.0", "id": req.get("id"), "result": server.sign_request(b"{}")}

            server.HANDLERS["tools/call"] = _forgetful_handler
            self.assertFalse(server.has_gateway_key(), "测试环境残留了 GatewayKey，无法复现缺 key 场景")

            def _feed() -> None:
                with os.fdopen(write_fd, "w", encoding="utf-8") as w:
                    for r in requests:
                        w.write(json.dumps(r) + "\n")

            server.sys.stdin = os.fdopen(read_fd, "r", encoding="utf-8")
            server.sys.stdout = stdout_io
            server.sys.stderr = stderr_io
            feeder = threading.Thread(target=_feed, daemon=True)
            feeder.start()
            rc = server.main()
            self.assertEqual(rc, 0)
        finally:
            if feeder is not None:
                feeder.join(timeout=5)
            for name, value in saved_streams.items():
                setattr(server.sys, name, value)
            server.HANDLERS.clear()
            server.HANDLERS.update(saved_handlers)
            logger.removeHandler(recorder)
            for h in saved_root_handlers:
                root.addHandler(h)
            if saved_key is not None:
                os.environ[server.GATEWAY_KEY_ENV] = saved_key
        responses = [json.loads(ln) for ln in stdout_io.getvalue().splitlines() if ln.strip()]
        return responses, list(recorder.records), stderr_io.getvalue()

    def test_unguarded_backend_call_maps_to_32000_not_internal_error(self):
        """漏掉前置检查的路径：主循环兜底为 -32000、单条 WARNING、无 traceback。"""
        requests = [
            _rpc(1, "initialize", {}),
            _rpc(2, "tools/call", {"name": "eval.run", "arguments": {}}),  # 假想的未来工具
            _rpc(3, "tools/list"),
        ]
        responses, records, stderr_text = self._run_main_with_forgetful_handler(requests)

        # 主循环对三个请求都完整应答，stdout 每一行都是合法 JSON-RPC（上面逐行 json.loads）
        self.assertEqual([r["id"] for r in responses], [1, 2, 3], f"主循环未完整应答：{responses}")
        self.assertNotIn("error", responses[0])
        err = responses[1]["error"]
        self.assertEqual(err["code"], -32000, f"兜底应映射到 -32000（而不是 -32603 internal error）：{err}")
        self.assertEqual(err["message"], GATEWAY_KEY_MISSING_MESSAGE)
        self.assertEqual(err["data"], {"missing_env": server.GATEWAY_KEY_ENV})
        # 兜底之后进程（主循环）照常服务后续请求
        self.assertNotIn("error", responses[2])
        self.assertTrue(responses[2]["result"]["tools"])

        # 预期的配置错误：恰好一条 WARNING，没有 ERROR、没有 traceback
        backstop_logs = [r for r in records if "rejected method=" in r.getMessage()]
        self.assertEqual(len(backstop_logs), 1, f"兜底应恰好记一条 WARNING：{[r.getMessage() for r in records]}")
        self.assertEqual(backstop_logs[0].levelno, logging.WARNING, "兜底必须记 WARNING，不是 ERROR/exception")
        self.assertIn(server.GATEWAY_KEY_ENV, backstop_logs[0].getMessage())
        self.assertFalse(
            [r for r in records if r.levelno >= logging.ERROR or r.exc_info],
            f"兜底不应打 traceback / ERROR：{[r.getMessage() for r in records]}",
        )
        self.assertNotIn("Traceback", stderr_text, "兜底路径不应出现 traceback")

    def test_backstop_never_logs_a_key_value(self):
        """兜底路径不可能带出 key 值：异常只在 key 为空时抛出，消息是模块级常量。

        用一个哨兵 key 证明：只要 key 存在，sign_request 就不会走兜底；而一旦兜底触发，
        被记录的消息里不可能含有任何 key 值（此时 env 里的 key 必为空）。
        """
        sentinel = "sk-sentinel-BACKSTOP-MUST-NOT-LOG"
        saved_key = os.environ.pop(server.GATEWAY_KEY_ENV, None)
        try:
            # (a) 有 key：get_gateway_key 正常返回，sign_request 不抛 MissingCredentialsError
            with unittest.mock.patch.dict(os.environ, {server.GATEWAY_KEY_ENV: sentinel}):
                self.assertEqual(get_gateway_key(), sentinel)
                self.assertIn("Authorization", server.sign_request(b"{}"))  # 不抛异常
                # (b) 把 env 里的 key 清空后才抛——异常对象在创建时 key 已为空
                os.environ[server.GATEWAY_KEY_ENV] = ""
                with self.assertRaises(MissingCredentialsError) as cm:
                    get_gateway_key()
        finally:
            if saved_key is not None:
                os.environ[server.GATEWAY_KEY_ENV] = saved_key
        # 异常消息是 GATEWAY_KEY_MISSING_MESSAGE 常量：只含变量名与占位符，不含任何 key 值
        self.assertNotIn(sentinel, str(cm.exception))
        self.assertEqual(str(cm.exception), GATEWAY_KEY_MISSING_MESSAGE)
        self.assertEqual(server.GATEWAY_KEY_MISSING_MESSAGE.count("OPSKEEPER_GATEWAY_KEY=<gateway-key>"), 1)

    def test_missing_credentials_error_is_a_runtime_error_subclass(self):
        """既有 `except RuntimeError` 语义不变：仍是 RuntimeError 子类、消息不变。"""
        self.assertTrue(issubclass(MissingCredentialsError, RuntimeError))
        with unittest.mock.patch.dict(os.environ, {server.GATEWAY_KEY_ENV: ""}):
            with self.assertRaises(RuntimeError) as cm:  # 按 RuntimeError 也能接住
                server.sign_request(b"{}")
        self.assertIsInstance(cm.exception, MissingCredentialsError)
        self.assertEqual(str(cm.exception), GATEWAY_KEY_MISSING_MESSAGE)
        # 默认构造也带统一消息（不传参也不丢提示）
        self.assertEqual(str(MissingCredentialsError()), GATEWAY_KEY_MISSING_MESSAGE)


class WithKeyNormalPathIntactTests(unittest.TestCase):
    """有 key 时透传路径必须仍然真的去连 backend（以连接错误失败，而非缺 key 错误）。"""

    def test_passthrough_attempts_backend_and_fails_with_connection_error(self):
        srv = StdioServer(_env(OPSKEEPER_GATEWAY_KEY=SECRET))
        try:
            init = srv.call(_rpc(1, "initialize", {}))
            listing = srv.call(_rpc(2, "tools/list"))
            passthrough = srv.call(_rpc(3, "tools/call", {"name": "loop.investigate", "arguments": {}}), timeout=20)
            after = srv.call(_rpc(4, "tools/list"))
        finally:
            rc, stderr = srv.close()

        self.assertEqual(rc, 0, f"server 退出码非 0；stderr:\n{stderr}")
        self.assertIsNotNone(init)
        self.assertNotIn("error", init)
        self.assertIsNotNone(listing)
        self.assertNotIn("error", listing)

        self.assertIsNotNone(passthrough, "有 key 的透传调用无响应")
        self.assertEqual(passthrough["id"], 3)
        err = passthrough["error"]
        self.assertNotEqual(err["code"], -32000, f"有 key 仍报缺 key 错误：{err}")
        self.assertNotIn("OPSKEEPER_GATEWAY_KEY", err["message"])
        # 真的发起了连接：以传输层错误失败
        self.assertEqual(err["code"], -32603)
        self.assertIn("opskeeper unreachable", err["message"])
        self.assertRegex(err["message"], r"URLError|Connection refused|ConnectionRefused", f"非连接错误: {err}")
        # stderr 证明确实尝试了后端（而不是被前置检查拦下）
        self.assertIn("calling opskeeper: tool=loop.investigate", stderr)
        self.assertNotIn("rejected tools/call", stderr)
        # 有 key 时不跳过 health check（跳过逻辑只在无 key 时生效）
        self.assertIn("health check", stderr)
        self.assertNotIn("health check skipped (OPSKEEPER_GATEWAY_KEY", stderr)
        # key 值绝不进日志
        self.assertNotIn(SECRET, stderr, "GatewayKey 明文泄漏到了 stderr")

        # 进程照常存活
        self.assertIsNotNone(after)
        self.assertNotIn("error", after)
        # stdout 全程只有 4 条合法 JSON-RPC（call() 已逐行 json.loads）
        self.assertEqual(len(srv._stdout_tail), 4)


if __name__ == "__main__":
    unittest.main()
