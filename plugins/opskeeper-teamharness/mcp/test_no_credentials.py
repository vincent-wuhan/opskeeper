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

import json
import os
import select
import subprocess
import sys
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SERVER = os.path.join(HERE, "server.py")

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
        # 而不是等 health_check 对不可达地址的超时（OPSKEEPER_TIMEOUT=2）
        self.assertLess(elapsed, 1.5, f"无 key 启动耗时 {elapsed:.2f}s，疑似启动期仍去连 backend")
        # 无 key 时 stdout 两行都是合法 JSON-RPC（call() 已逐行 json.loads），
        # 日志只进 stderr；启动日志应说明跳过了 health check
        self.assertEqual(len(srv._stdout_tail), 2)
        self.assertIn("health check skipped", stderr)
        self.assertIn("OPSKEEPER_GATEWAY_KEY", stderr)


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
