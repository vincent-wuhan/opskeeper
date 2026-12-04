# Tasks: ai-session-audit

按切片排序：先落数据（列 + 写入），再捕获（hook + 表 + 清理），再查询 API，最后前端。每个切片独立可验证、可停。

## 1. 逐轮 usage 细分落库

- [x] 1.1 `chat_messages` 加列迁移（cache_read_tokens / cache_write_tokens / reported_total_tokens / cost_usd / duration_ms / request_id，全可空），AutoMigrate 覆盖 + 幂等重放检查
- [x] 1.2 agent.go assistant 行写入补 usage 细分（turnUsage 六字段映射）与调用前后 duration 打点（含错误分支）
- [x] 1.3 pigai 透出 provider request_id（响应头/响应体 id，按 provider 适配层逐个确认字段名），agent.go 落库
- [x] 1.4 一致性测试：同一轮次的落库值 == SSE done 帧 UsageFrame 值（同源断言）
- [x] 1.5 旧行 NULL 语义测试：查询路径与新列不为 0 的断言

## 2. 原始请求捕获（默认关）

- [x] 2.1 pigai DumpHook 接缝：序列化点（发送前）调用可选 hook，nil 时零开销，不传 hook 字节级不变的锁定测试
- [x] 2.2 `ai_call_dumps` 表 model + AutoMigrate（source/session_id/message_id/ts/provider/model/transport_meta/payload_bytes/payload_sha256/truncated/storage_backend 预留/expires_at）
- [x] 2.3 dump 写入器：1MB 上限内联 / 超限仅元数据+sha256+truncated 标记、session/message 关联、失败降级写日志不阻塞调用
- [x] 2.4 feature flag `ai_call_dump_enabled`（默认关，admin 设置面接线）+ 装配点接线
- [x] 2.5 TTL 清理任务：默认 7 天，复用现有定时任务框架
- [x] 2.6 端到端测试：flag 开 → 一次真实 ReAct → dump 行可取回且与 chat_messages 轮次一一对应；flag 关 → 零行
  （注：以写入器/store 集成测试覆盖 hook→capture→落行链路与 flag 关零行断言；真实 ReAct 进程级演示归 5.2）

## 3. Trace 查询 API

- [x] 3.1 `GET /v1/aiops/chat/sessions/:id/trace`：逐轮 + 工具调用 + 聚合（含 cache_hit_ratio 缺省语义）+ 一层子代理 children；session 所有权检查沿用
- [x] 3.2 `GET .../trace/dumps/:message_id`：admin + flag 开 + 读取写审计日志；关闭时 404（不暴露存在性）
- [x] 3.3 API 测试：owner/admin/ stranger 权限矩阵、聚合数值正确性、NULL 行不产生 0% 命中率
- [x] 3.4 与 ai-observability 的切换点注释：aggregates 实现处标注"账本落地后可切换为 ai_usage_records 投影"

## 4. 控制台审计视图

- [x] 4.1 `SessionTrace.tsx`：头部聚合条 + 瀑布时间线（逐轮 token 四段堆叠条 + 工具调用行 + 状态/耗时）+ 失败轮次标记
- [x] 4.2 原始请求抽屉（admin + flag 开才渲染入口；含传输元数据 + payload 查看器）+ ChatThread 入口按钮
- [x] 4.3 子代理下钻：children 列表点击 → 同组件以新 session_id 重入；面包屑返回
- [x] 4.4 "无数据"态：旧会话 NULL 列显示缺省而非 0；缓存命中率缺省态
- [x] 4.5 前端测试：渲染快照、权限入口隐藏断言、下钻导航

## 5. 收尾

- [x] 5.1 文档：ai-session-audit 与 ai-observability 的分工说明（账本 vs 审计面）写入两 change 的 design 互引（ai-observability 的 Non-Goal 已补互引；本 design D6 已扩为完整分工段落）
- [x] 5.2 端到端演示：SQLite 单机进程 + Magpie 代理 + glm-5.4 真实链路（详见 design「已验证发现→已修复」）。trace API/聚合/SSE 双通道/审计视图数据链路验证通过；**发现 dump 覆盖面缺口并已修复（2026-12-04）**：三层接缝（pigmodel decorator / pigcoding Start 字段 / SessionKernel 只转发 Fetch）+ 集成回归测试（真实 provider 计数 transport）。子代理下钻未演示（演示代理无 AgentTool 权限，前端该路径有组件测试覆盖）。
- [x] 5.3 灰度清单：dump 开启的量评估（payload 大小分布 × 调用频率 × TTL）与关闭回滚步骤（见 design 已验证发现 + 既有 Migration Plan 第 3/4 条：开启=admin flag+重启，回滚=关 flag+停前端路由，TTL 7 天自然过期）
