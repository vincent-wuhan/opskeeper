#!/usr/bin/env python3
"""opskeeper-teamharness MCP name routing.

plugin 端工具名（Worker LLM 看到）⇄ backend opskeeper /v1/mcp 实际工具名 的映射。
backend 实际工具名（按 `core/manager/biz/aiops/tools/*_basetool.go` 的 ToolNameXxx 常量）：

  - loop.investigate      (core/manager/biz/loop/mcp_adapter.go: ToolNameInvestigate)
  - loop.correlate        (core/manager/biz/loop/mcp_adapter.go: ToolNameCorrelate)
  - recovery.verify       (core/manager/biz/loop/mcp_adapter.go: ToolNameVerify)
  - query_promql          (core/manager/biz/aiops/tools/query_promql.go)
  - query_incidents       (core/manager/biz/aiops/tools/query_incidents.go)
  - get_incident_detail   (core/manager/biz/aiops/tools/get_incident_detail.go)
  - analyze_database_status (core/manager/biz/aiops/tools/analyze_database_status.go)
  - get_host_load         (core/manager/biz/aiops/tools/host_load.go)
  - get_host_processes    (core/manager/biz/aiops/tools/host_processes.go)
  - host_restart_service  (core/manager/biz/aiops/tools/restart_service_basetool.go)
  - host_find_large_files (core/manager/biz/aiops/tools/host_files_basetool.go)
  - host_du_summary       (core/manager/biz/aiops/tools/host_files_basetool.go)
  - host_stat_file        (core/manager/biz/aiops/tools/host_files_basetool.go)
  - query_knowledge       (core/manager/biz/aiops/tools/query_knowledge_basetool.go)
  - list_repo_sources     (core/manager/biz/aiops/tools/code_source_basetool.go)
  - read_source           (core/manager/biz/aiops/tools/code_source_basetool.go)
  - grep_source           (core/manager/biz/aiops/tools/code_source_basetool.go)
  - query_logql           (core/manager/biz/aiops/tools/query_logql.go)
  - query_traceql         (core/manager/biz/aiops/tools/query_traceql.go)
  - list_metric_catalog   (core/manager/biz/aiops/tools/metric_catalog_tool.go)

plugin 自实现的工具（不走 /v1/mcp，走 plugin HTTP handler 在
core/manager/server/agentteams/http.go，路由通过 cmd/opskeeper/main.go
的 api.Group(...) 注册，所以 path 全部带 /api 前缀；server.py:263 把
get_backend_url() 与 path 直接拼接，因此 path_template 必须自带 /api）。
注意：/healthz 公开端点在 backend mux 根，不在 api.Group 内，不要加 /api。

  - hitl.decide      ->  POST  /api/v1/hitl/decide
  - state.put        ->  PUT   /api/v1/state/{task_id}
  - state.get        ->  GET   /api/v1/state/{task_id}
  - knowledge.write  ->  POST  /api/v1/knowledge/docs   (v1.0.2: postmortem 落盘知识库)
  - incident.record  ->  POST  /api/v1/incidents/events (OPSKEEPER-113: 角色阶段事件审计)
  - incident.timeline -> GET  /api/v1/incidents/{incident_id}/events
  - skills.get       ->  GET   /api/v1/skills/{name}    (用于 Manager 把 Worker 需要的 SKILL.md 拉给 runtime)

plugin-local eval 工具（第三类路由，`kind: "eval"`，在 names.PLUGIN_LOCAL_EVAL 登记）：
  在 MCP server 进程内执行 `eval/runner.py` 的剧本，既不走 /v1/mcp 也不走 backend REST。
  不进入 NAME_REMAP（否则会被透传到 backend，而 backend 没有 eval.* 工具）。

  - eval.list_scenarios  列出可用剧本
  - eval.run             异步启动剧本，立即返回 run_id（后台 daemon 线程执行）
  - eval.get_status      按 run_id 查内存状态快照
  - eval.get_report      按 run_id 取报告（内存运行中 → 已完成部分；结束后 / 重启后 → 读磁盘）

不做 name remap 的工具直接透传（plugin name == backend name）。

P1 TODO（plugin 不暴露，Worker 走不到）：
  - incident.update_status   (backend 没有该 tool；走 incident webhook 替代)
  - postgres.query           (backend 没有 pg SQL 直查工具；走 analyze_database_status)
  - postgres.long_running_tx (harness case 内部用 Go injector 直查 pg_stat_activity；
                              不通过 plugin MCP 暴露，避免越权)
  - k8s.get_pod_status       (backend 无 K8s 工具；harness case 内部 Go 注入)
  - k8s.list_events          (同上)
  - knowledge.upsert         (KB 写走 opskeeper 既有 /v1/knowledge/docs，已以 plugin-native `knowledge.write` 暴露，v1.0.2)
  - audit.list / audit.search (backend 暴露在 /v1/audit/* REST，不通过 MCP 暴露)
  - metric.query_range       (backend query_promql 只支持 instant；range 走 plugin 端
                              Prometheus HTTP range_query 端点或 worker-side 缓存)
"""

from __future__ import annotations

from typing import Any, Optional

# plugin 端友好名 -> backend 端实际工具名（透传到 /v1/mcp）
NAME_REMAP: dict[str, str] = {
    # metric
    "metric.query": "query_promql",
    # incident
    "incident.list": "query_incidents",
    "incident.get": "get_incident_detail",
    # postgres
    "postgres.analyze_status": "analyze_database_status",
    # host
    "host.get_load": "get_host_load",
    "host.get_processes": "get_host_processes",
    # knowledge
    "knowledge.query": "query_knowledge",
    # 其余名字（loop.* / recovery.verify / host.restart_service）已在 backend 直接对齐
}

# plugin 自实现工具：name -> HTTP 路由信息
#   kind: "hitl" | "state_get" | "state_put" | "skill"
#   method: HTTP method
#   path_template: 用 {param} 占位符；resolved path 由 server.py 用 arguments 替换
PLUGIN_NATIVE: dict[str, dict[str, Any]] = {
    "hitl.decide": {
        "kind": "hitl",
        "method": "POST",
        "path_template": "/api/v1/hitl/decide",
        # body 来源: 整个 arguments（已是 JSON）
        "body_from_args": True,
    },
    "state.get": {
        "kind": "state_get",
        "method": "GET",
        "path_template": "/api/v1/state/{task_id}",
        # path 参数从 arguments.task_id 取
        "path_param": "task_id",
    },
    "state.put": {
        "kind": "state_put",
        "method": "PUT",
        "path_template": "/api/v1/state/{task_id}",
        "path_param": "task_id",
        # body: arguments.state (去掉 task_id)
        "body_field": "state",
    },
    "knowledge.write": {
        "kind": "knowledge_upsert",
        "method": "POST",
        "path_template": "/api/v1/knowledge/docs",
        # body: 整个 arguments（已是 JSON；含 doc_id/title/content/tags/source/fingerprint）
        "body_from_args": True,
    },
    "incident.record": {
        "kind": "incident_record",
        "method": "POST",
        "path_template": "/api/v1/incidents/events",
        "body_from_args": True,
    },
    "incident.timeline": {
        "kind": "incident_timeline",
        "method": "GET",
        "path_template": "/api/v1/incidents/{incident_id}/events",
        "path_param": "incident_id",
    },
}


# plugin-local（进程内）工具：既不走 /v1/mcp，也不走 backend REST。
#   kind: 目前只有 "eval"——由 mcp/eval_tools.py 在 server 进程内处理
#   handler: mcp/eval_tools.py 中的处理函数名
# 顺序即 eval.list_scenarios 返回之外的文档顺序，与 tools.py 的 eval 段落一致。
PLUGIN_LOCAL_EVAL: dict[str, dict[str, Any]] = {
    "eval.list_scenarios": {"kind": "eval", "handler": "handle_list_scenarios"},
    "eval.run": {"kind": "eval", "handler": "handle_run"},
    "eval.get_status": {"kind": "eval", "handler": "handle_get_status"},
    "eval.get_report": {"kind": "eval", "handler": "handle_get_report"},
}


def resolve_backend_name(plugin_name: str) -> Optional[str]:
    """返回 backend 实际工具名。

    透传场景：plugin_name 已在 NAME_REMAP 中 -> 返回 backend 名；
    否则返回 plugin_name（plugin 与 backend 同名）。
    返回 None 表示该工具不是 backend MCP tool，应走 plugin native 路由。
    """
    if plugin_name in PLUGIN_NATIVE or plugin_name in PLUGIN_LOCAL_EVAL:
        return None
    return NAME_REMAP.get(plugin_name, plugin_name)


def is_plugin_native(plugin_name: str) -> bool:
    return plugin_name in PLUGIN_NATIVE


def native_route(plugin_name: str) -> Optional[dict[str, Any]]:
    return PLUGIN_NATIVE.get(plugin_name)


def is_plugin_local_eval(plugin_name: str) -> bool:
    """eval.* 工具：plugin 进程内处理，不访问 backend（不透传、不 remap）。"""
    return plugin_name in PLUGIN_LOCAL_EVAL


def eval_route(plugin_name: str) -> Optional[dict[str, Any]]:
    """返回 eval 工具的路由登记（含 kind 与 handler 名）；非 eval 工具返回 None。"""
    return PLUGIN_LOCAL_EVAL.get(plugin_name)
