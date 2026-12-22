# testdata/pig-rpc — PiG `--mode rpc` 输出基准

切片 A（pig-runtime-adapter）的 fake 固件与翻译层测试都以这个目录的
JSONL 为准。每行一个 JSON 对象，字段小驼峰，与 PiG v0.4.0 的
`cmd/pig/rpc_events.go`（`rpcAgentEvent`）和 `cmd/pig/rpc_types.go` 的
输出同形。

JSONL 里不能有注释，所以每个文件的来源写在这里。**只有一份是录制的，
其余都是按翻译规则构造的**——没有真 API key 跑不出成功的一轮。

| 文件 | 来源 | 场景 |
|---|---|---|
| `turn-auth-error.jsonl` | **录制** | PiG v0.4.0，2026-12-22，`pig --mode rpc`，假 key，一条 `prompt`，完整一轮，`stopReason=error`（HTTP 401）。系统提示词等内容已截短，结构完整（12 行）。 |
| `turn-stop.jsonl` | **构造** | 正常完成一轮，`stopReason=stop`。 |
| `turn-tool-use.jsonl` | **构造** | 工具调用一轮：`turn_end(toolUse)` → `tool_execution_start/end` → 第二轮 `stop`。 |
| `turn-aborted.jsonl` | **构造**（形状经实测核对） | `abort` 命令取消当前轮，`stopReason=aborted`。 |

## 文件约定

每个文件是「PiG 收到 `prompt` **之后**吐出的全部行」。就绪探针
`get_state` 的响应**不在**文件里：它由 fake 脚本在读到 stdin 的
`get_state` 命令时自己回（固定形状 `{"id":"probe-1","type":"response",
"command":"get_state","success":true,"data":{…}}`），驱动据此合成
`registered`。fake 脚本读完一条 `get_state` 和一条 `prompt` 后才开始回放。

## 录制命令

```
export HOME=<临时目录> ANTHROPIC_API_KEY=sk-ant-fake
printf '%s\n' '{"type":"prompt","id":"p1","message":"say hi"}' \
  | pig --mode rpc --no-session > turn-auth-error.jsonl
```

## 构造规则（`turn-stop` / `turn-tool-use` / `turn-aborted`）

这三个文件不是录制的。它们按 `rpc_mode_runtime.go` / `rpc_events.go`
里各事件的翻译代码构造：

- `response`：`rpc_types.go` `RPCResponse`，`{"id","type":"response","command","success","data"?}`；
  `get_state` 的 `data` 形状取 `RPCSessionState`。
- `agent_start` / `turn_start` / `agent_settled`：`rpcAgentEvent` 的裸对象。
- `message_end` / `turn_end` 的 assistant 消息：`rpcAgentMessage` 的
  assistant 分支——`role/content/api/provider/model/usage`，`stopReason`
  非空时才写键，然后 `timestamp`。
- `tool_execution_start`：`{"type","toolCallId","toolName","args"}`；
  `tool_execution_end`：`{"type","toolCallId","toolName","result","isError"}`，
  `result` 由 `rpcToolResult` 按成员名逐键写出。
- `turn_end.toolResults`：`rpcToolResultMessage` 的形状。
- `agent_end.willRetry`：`agent_loop` 不重试 error/aborted 时为 `false`。

`turn-aborted.jsonl` 的时序（`turn_end(aborted)` → `agent_end` →
`agent_settled` → `abort` 的响应最后才回来）与 2026-12-22 对真二进制的
一次实测一致（发 prompt 后 1.5 秒发 abort）；文件本体去掉了实测里的
system/user 回放消息，保留 abort 路径的关键行。
