#!/usr/bin/env python3
"""Bearer GatewayKey 注入 + 请求签名 + LoongSuite trace context 透传。

opskeeper-teamharness stdio MCP server 调用 opskeeper HTTP /v1/mcp 时：
1. 必须注入 Authorization 头（Worker qwenpaw 容器启动时由
   agentteams-controller credentials.go 注入 OPSKEEPER_GATEWAY_KEY）
2. 签名策略（v1 启用）：HMAC-SHA256(secret, ts + body) → X-Opskeeper-Signature
3. trace context 透传：把 Worker qwenpaw 启动时注入的 LOONG_TRACE_ID /
   LOONG_SPAN_ID（或 W3C traceparent）透传到 backend，backend 把它写入
   state.json.TraceID + audit log；这样 Worker → backend → audit 全链路
   可在 LoongSuite / Tempo 关联。
"""
from __future__ import annotations

import hashlib
import hmac
import json
import os
import time
from typing import Any

# GatewayKey 环境变量名：get_gateway_key / has_gateway_key 共用，避免两处字面量漂移
GATEWAY_KEY_ENV = "OPSKEEPER_GATEWAY_KEY"

# 缺 key 的统一提示。调用期（MCP tools/call）以 JSON-RPC -32000 原样返回给客户端，
# 所以面向的是配置 MCP server 的外部 AI 客户端（Codex / Claude Code）使用者。
GATEWAY_KEY_MISSING_MESSAGE = (
    f"{GATEWAY_KEY_ENV} is not set: this tool needs the opskeeper backend and a GatewayKey. "
    "Without it only tools that do not need the backend (e.g. initialize, tools/list) are available. "
    "To call backend tools, inject the key via the MCP server environment "
    f"(the env block of this server's mcpServers entry, e.g. {GATEWAY_KEY_ENV}=<gateway-key>); "
    "inside AgentTeams the controller injects it on Worker provisioning."
)


# 与 GATEWAY_KEY_MISSING_MESSAGE 的措辞保持一致：后端调用会被 -32000 拒绝，直到配置了 key。
# 单独成常量，供 server.health_check 的 WARNING 与测试断言共用，避免字面量漂移。
GATEWAY_KEY_BACKEND_UNAVAILABLE_MESSAGE = (
    "backend tools will return -32000 until " + GATEWAY_KEY_ENV + " is set"
)


class MissingCredentialsError(RuntimeError):
    """OPSKEEPER_GATEWAY_KEY 未配置，无法调用 opskeeper backend。

    继承 RuntimeError：既有的 `except RuntimeError` / `raise RuntimeError(...)` 语义不变，
    同时让 server 主循环能按类型把它和真正的 internal error 区分开——
    前者是预期的配置错误（-32000，WARNING，无 traceback），后者才打 traceback。
    """

    def __init__(self, message: str = GATEWAY_KEY_MISSING_MESSAGE) -> None:
        super().__init__(message)



def has_gateway_key() -> bool:
    """OPSKEEPER_GATEWAY_KEY 是否已配置（非空）。

    与 `get_gateway_key()` 共用同一判定：未配置时返回 False 而不抛异常，
    供 server 在调用 backend 前做前置检查（返回明确错误而不是让 RuntimeError 逃逸）。
    """
    return bool(os.environ.get(GATEWAY_KEY_ENV, ""))


def get_gateway_key() -> str:
    """获取 Worker qwenpaw 注入的 GatewayKey；未配置时抛 MissingCredentialsError（RuntimeError 子类）。"""
    key = os.environ.get(GATEWAY_KEY_ENV, "")
    if not key:
        raise MissingCredentialsError(GATEWAY_KEY_MISSING_MESSAGE)
    return key


def get_backend_url() -> str:
    """opskeeper backend base URL."""
    return os.environ.get("OPSKEEPER_BACKEND_URL", "http://opskeeper.opskeeper-system.svc.cluster.local:8443")


def get_tenant_id() -> str:
    """tenant_id from env (multi-tenant isolation)."""
    return os.environ.get("OPSKEEPER_TENANT_ID", "default")


def get_trace_context() -> dict[str, str]:
    """从 Worker 容器 env 提取 LoongSuite trace context。

    支持两种注入方式（按优先级）：
      1. W3C `traceparent` header 内容（agentteams-controller 标准做法）
      2. 直接 env `LOONG_TRACE_ID` / `LOONG_SPAN_ID`（agentteams v2.0+ 旧协议）

    返回非空 dict：{'traceparent': '00-...-...-01'} 或
                   {'X-Trace-Id': '...', 'X-Span-Id': '...'}。
    backend mcp middleware 优先识别 W3C traceparent，回退 X-Trace-Id/X-Span-Id。

    Worker qwenpaw 启动时由 agentteams-controller podspec env 注入：
      - name: TRACEPARENT
        valueFrom:
          fieldRef: { fieldPath: metadata.annotations['trace.agentteams.io/traceparent'] }
    """
    headers: dict[str, str] = {}
    tp = os.environ.get("TRACEPARENT", "").strip()
    if tp:
        # W3C trace context: 00-<trace_id 32 hex>-<span_id 16 hex>-<flags 2 hex>
        parts = tp.split("-")
        if len(parts) == 4 and len(parts[1]) == 32 and len(parts[2]) == 16:
            headers["traceparent"] = tp
        ts = os.environ.get("TRACESTATE", "").strip()
        if ts:
            headers["tracestate"] = ts
    trace_id = os.environ.get("LOONG_TRACE_ID", "").strip()
    span_id = os.environ.get("LOONG_SPAN_ID", "").strip()
    if trace_id and "traceparent" not in headers:
        # 退回直接 ID 注入：backend 仍可关联
        headers["X-Trace-Id"] = trace_id
        if span_id:
            headers["X-Span-Id"] = span_id
    return headers


def sign_request(body: bytes, key: str | None = None) -> dict[str, str]:
    """构造带签名 + trace context 的请求头。

    Returns:
        headers dict，包含：
          - Authorization / X-Opskeeper-Version / X-Opskeeper-Signature /
            X-Opskeeper-Timestamp / X-Opskeeper-Tenant / X-Opskeeper-Body-SHA256
          - traceparent / tracestate 或 X-Trace-Id / X-Span-Id（如 Worker 注入）

    v2 签名（2026-08-27 起强制）：backend 用 HMAC-SHA256(secret=key, msg=ts + "." + body_sha256)
    校验 X-Opskeeper-Signature，避免把完整 body 留在中间件 ctx 里拖慢请求。
    """
    if key is None:
        key = get_gateway_key()
    ts = str(int(time.time()))
    body_sha256 = hashlib.sha256(body).hexdigest()
    msg = ts.encode() + b"." + body_sha256.encode()
    sig = hmac.new(key.encode(), msg, hashlib.sha256).hexdigest()
    headers: dict[str, Any] = {
        "Authorization": f"Bearer {key}",
        "Content-Type": "application/json",
        "X-Opskeeper-Version": "v1",
        "X-Opskeeper-Timestamp": ts,
        "X-Opskeeper-Signature": sig,
        "X-Opskeeper-Body-SHA256": body_sha256,
        "X-Opskeeper-Tenant": get_tenant_id(),
    }
    headers.update(get_trace_context())
    return headers


def verify_response(body: bytes, signature: str, timestamp: str, key: str) -> bool:
    """校验 opskeeper 响应签名（防止中间人篡改）。"""
    msg = timestamp.encode() + b"." + body
    expected = hmac.new(key.encode(), msg, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, signature)


if __name__ == "__main__":
    import sys
    sample = json.dumps({"jsonrpc": "2.0", "method": "tools/list", "id": 1}).encode()
    headers = sign_request(sample, key="test-key-1234567890")
    print(json.dumps(headers, indent=2))
    # 自检：trace context
    sys.exit(0 if all(k in headers for k in ("Authorization", "X-Opskeeper-Version")) else 1)
