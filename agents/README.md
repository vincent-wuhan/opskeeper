# OpsKeeper 内置 persona（agents/）

本目录是 chatruntime AgentRegistry 的磁盘加载源。每个 `*.md` 的 frontmatter 声明 persona 元数据，正文是该 worker 的 system prompt。

## 模型绑定（per-role model routing）

frontmatter 支持两个可选字段，绑定该 persona 被 spawn 时的 LLM：

```yaml
---
name: incident-investigator
description: ...
when_to_use: ...
provider: deepseek   # 可选：绑定 provider，空 = 跟随继承/默认
model: deepseek-chat # 可选：绑定 model，空 = 跟随继承/默认
---
```

三级回落：**persona 绑定 > 继承 coordinator 选择 > 全局默认**。两个字段各自独立覆盖；只填 `model` 时 provider 由路由按 KnownProviders 扫描解析（多 provider 同名 slug 时建议同时填 `provider`）。

绑定在加载时校验：provider 未知或 model 不被该 provider 提供 → 降级为「无绑定」并记 LoadWarning（`model_binding_unresolved`），spawn 不会因此失败。自定义 persona（`/v1/agents/custom`）同样支持这两个字段。

### 角色推荐档位

绑定是成本/质量路由工具，按角色的工作形态选档：

| 角色 | 建议档位 | 理由 |
|---|---|---|
| investigator / specialist-* / reporter | 轻量档（如 deepseek-chat、glm-4-air 级） | 高频、结构化任务；因果链格式固定，弱模型输出契约稳定；成本大头在这里 |
| critic / reviewer | 中强档 | 质疑与复核质量直接决定误诊率；与 investigator 用异构 provider 可获得交叉视角 |
| repairer / verifier | 强档 | 变更前推理与恢复判定的错误代价最高 |
| alerter | 不绑 | 归一化告警成本低，跟随默认即可 |

注意：绑错「存在但弱」的模型不会被加载校验拦截——质量责任在配置者；绑定后的调用在结构化日志里带 `routing_source=persona-bound`，成本异常时可归因。

## 字段速查

| 字段 | 必填 | 说明 |
|---|---|---|
| `name` | 是 | spawn key，`[a-z][a-z0-9_-]{0,63}` |
| `description` | 是 | 档案墙一句话说明 |
| `when_to_use` | 是 | coordinator 的派发判断依据 |
| `tools` / `disallowed_tools` | 否 | 工具白/黑名单（黑胜白） |
| `provider` / `model` | 否 | 模型绑定（见上） |
| `permission_mode` | 否 | `read-only` / `mutating-with-confirm` / `dual-sign-required` |
| `max_turns` | 否 | worker 内部 ReAct 轮数上限 |
| `avatar` | 否 | emoji 文本或图片 URL |
