# OpsKeeper 边缘自治与 LLM 网关：与实现对齐的方案（v2）

> **这份文档取代旧版方案里"阶段 0/1 待做"的判断。**
> 旧版方案写于改造之前，它描述的 P0 断点在今天的树里已经不是断点。
> **风险方向因此变了**：不再是"做不做得出来"，而是"方案与台账口径不同步，
> 照旧方案判断会得出完全错误的结论"。这份文档的每一条判定后面都跟着
> 能在本仓复跑的证据；没有证据的条目一律标成"未核实"，不写成已完成。

---

## 一、旧版方案已经过期的四处（照它施工会做错）

| 旧版方案的前提 | 树里的事实 | 证据 |
|---|---|---|
| 「PiG 保持 0.3.0 固定 tag」 | 已升 **v0.4.0**，且新增「插件 SDK 与宿主必须同版」的闸门 | `scripts/modulecheck` 的 `checkPiGSDKPinAgreement` |
| 网关在 `core/manager/llmgateway` | 实际在 **`core/domains/server/llmgw`**（域化之后的位置） | 目录实测 |
| 「阶段 2/3 不在本轮承诺交付时间内」 | **阶段 2/3 已全部落地** | 见第三节 |
| 「无遥测本地 spool，断连即数据丢失」 | **`core/edge/telemetrywal` 已存在**，有丢弃策略与回放 | 包存在且测试通过 |

第五处不是过期而是**已和解**：旧版方案设计的 `llm.token`（30 分钟 TTL 的短时节点令牌）
**没有实现，而且是刻意的**。网关复用节点已有的 `accessKey:secretKey` 隧道凭据
（`core/domains/server/llmgw/llmgw.go` 的 `authenticate` 注释写明了理由：
没有第二个需要单独吊销的东西，也就没有第二个会被忘记吊销的东西）。
代价是长期密钥被呈现在一条 HTTP 路由上，因此该路由必须在 TLS 之后且禁止记录该 header。

**这处差异必须写出来，因为它的安全性质与旧方案不同**：
吊销的粒度从"30 分钟自动失效"变成"轮换节点密钥"，成本归集仍然按节点（`edgebudget_test.go`）。

---

## 二、阶段 0：每机一个 Agent 的交付闭环 —— 已完成

| 条目 | 判定 | 证据 |
|---|---|---|
| LLM 网关（OpenAI 兼容、流式、按节点预算、成本归集、降级） | 完成 | `core/domains/server/llmgw`：`llmgw.go` / `callbounds.go` / `spend.go` / `edgebudget_test.go` / `nodeidentity_test.go` / `degrade_test.go`，测试通过 |
| edge 侧注入端点与凭据 | 完成 | `cmd/opskeeper-edge/agent.go` 的 `agentEnv` 经 `modelCfg.AgentEnvVars()` 注入，并在 **spawn 时刻叠加 `adopter.envOverlay()`**（捕获副本会让重启回到旧配置，循环不收敛） |
| `pig` 二进制进入交付物 | 完成 | `deploy/install/edge/build-edge-bundle.sh` 与 `deploy/Dockerfile.opskeeper-edge`（`OPSKEEPER_EDGE_AGENT_BIN`）、`install-edge.sh` 的 `pig --version` 自检 |
| 密钥不出中心 | 完成 | `tests/e2e/node_agent_delivery_test.go` 用 **decoy key** 断言云厂商密钥到不了节点 |
| 通告地址与真实路由不漂移 | 完成 | `cmd/opskeeper/llmgateway_advertise_test.go` 起真实 router、发真实请求，断言打到模型调用 |

---

## 三、阶段 1：离线与有限自治 —— 已完成

| 条目 | 判定 | 证据 |
|---|---|---|
| 遥测本地 WAL | 完成 | `core/edge/telemetrywal` |
| 自治白名单（trigger / argv / blast_radius / ttl / idempotency_key） | 完成 | `core/edge/autonomy`：`autonomy.go`（含上述五项字段）、`execute.go`、`spool.go`、`pump.go`、`escape_test.go` |
| 幂等与栅栏三用例 | 完成且**超出方案** | `core/edge/policygate/fence_test.go` 共 9 条，含「同一调用提交八次只是一次执行」「授权只在租约内可领取」「同会话第二个写调用必须等待而非排队」 |
| 本地审计留证与回传 | 完成 | `core/edge/auditlog`（`spool.go` / `pump.go`） |

方案只要求三条栅栏用例，树里是九条。**这是实现超出方案，不是方案超纲。**

---

## 四、阶段 2：生态与治理 —— 全部落地

| 条目 | 判定 | 证据 |
|---|---|---|
| 工具注册表 | 完成 | `core/manager/biz/aiops/toolregistry` + `tools/tool_search_tool.go` |
| 工具检索 | 完成，**做法与旧方案文字不同** | `tool_search_tool.go` 是 `select:` 精确名 + 子串匹配（name + description + when_to_use）。**这不是缺口**：该工具的自我定位是"你在系统提示里看到工具名但 schema 未加载"，即**按已知名字取 schema**，不是"从模糊需求里猜工具"；能力清单枚举全部工具名、只折叠 specialty 的 schema，所以名字始终可见。旧方案写的"RRF 融合"是为另一种用途写的 |
| per-tool 资源配额 | 完成 | `sdk` 的 `domain.ToolLimits{OutputBytes, TimeoutSeconds}`，**edge 侧在 `policygate/policy.go` 强制**（未声明则回落到默认值） |
| MCP 兼容层 | 完成 | `core/pig/pigmcp` |
| 渐进式结晶降本 | 完成 | `cmd/opskeeper/loop_crystallize.go` |
| eval 三维化 | 完成 | `cmd/opskeeper-eval/axes.go`：Localization × Identification × Reason |
| 只读边界不得放开 | **保持不变，且有守卫** | `make eval-coverage` 实测输出三行：**诊断轴 20/20**、**修复轴 0/20**、**联合 0/20**。**联合那个 0 是刻意的**：写操作一律经审批通道执行，打包成节点插件等于开出第二扇没有队列的门，所以 upcall 通道对任何包一律拒绝非只读工具。诊断轴已补满——**`pluginmanifest.DiagnosisGaps` 现在必须为空**，而 `audit` 的 A1 就是数那个字面量的条目数，所以这一格不再是一个会被文档说旧了的数 |

---

## 五、阶段 3：控制面瘦身与联邦

| 条目 | 判定 | 证据 |
|---|---|---|
| 审计端口抽出、解开反向依赖 | 完成 | 声明边已切 34 / 34 |
| 多集群联邦 | 完成 | `core/floor/federation`（4 MiB 上限、摘要先验后解包、签名 gate）、`core/floor/tunnel/federation.go` 的 `cluster.hello` / `cluster.policy` / `cluster.state` |
| **manager 本体拆分** | **未开始** | 未搬 **1,168 个 Go 文件 / 294,765 行（PR #159+#162+adopt-quick 三线重取）**（**PR #159 三特性线重取**：+13 文件 / +4,047 行，全部是 ai-session-audit（chat_messages 六列/dumpsink/trace API/SessionTrace 前端）、mcp-eval-tools（eval.* 四工具与 MCP 测试）与 per-role-model-routing（provider 绑定/model_binding/Agents 页）的新文件与守卫；随后 **PR #158 合并重取**：+0 文件 / -小量，retry 域；上一档为 **PR #139 合并 f8d98b49 后重取**：+1 文件 / +758 行，全部是 `biz/runtimemgmt/failover_matrix_test.go`——worker 重启/故障转移不重复执行的守卫测试，随上游 main 合入；**notifier 旧注册表删除重取**：+0 文件 / +150 行，全部是 `core/base/pkg/notify` 删旧 map 与回落后的测试收口——`registry.go` / `resolver.go` 净删、`biz/alert` 与 `service/alert` 的持久化渠道用例改为显式装视图（`testutil_test.go` 的 `installBuiltinChannelView` 与 `service_test.go` 同名助手）——净变化为正是测试解释变长所致，生产行数方向向下；**可观测包 0.3.0 切片重取**：+0 文件 / +211 行，全部是既有文件的守卫补行——`biz/aiops/tools/registry_basetool.go` 的 `KnownToolNames` 与 `registry_basetool_test.go` / `observability_toolset_test.go` / `marketplace/registry_roundtrip_test.go` 各自的断言更新；运行时任务 worker 首切片重取**：+2 文件 / +578 行，全部是 `biz/runtimemgmt` 的 worker 执行循环与守卫——`worker.go`（318 行，TaskHandler 端口 + WorkerRuntime 轮询循环）与 `worker_test.go`（246 行，六条循环语义测试）为新增文件，`usecase.go` 净 +14 行（LatestAttemptNumber / ListCheckpoints 两个供循环读取恢复指针的方法）——分母第二十二次因为补守卫而变大，方向不变；**运行时清单只读视图重取**：+0 文件 / +34 行，全部是 `server/runtimemgmt` 的 response-only capabilities 补丁与其契约断言——分母第二十一次因为补守卫而变大，方向不变；**运行时治理首切片重取**：+6 文件 / +1,350 行，全部是 `model/data/server runtimemgmt` 三层的首切片与守卫——`RuntimeRecord` 模型、迁移、注册/心跳/ack/inventory 四条 API 与其契约测试，以及装配根的五份只读观察者；分母第二十次因为补守卫而变大，方向不变；**L4 语义降噪删除重取**：-1 文件 / -1,026 行，删掉的是 `biz/alert/semantic_dedup.go`（614 行）与其测试（688 行）——零生产调用者的完整实现，按告警插件化方案 §9.3 的裁决删除；留在树里的 L0 静态规则与 source linker 用例拆进 `biz/alert/static_rules_v1_test.go`（119 行）与 `biz/alert/source_linker_test.go`（+162 行），另删掉 `biz/chatdiagnose/kb_lookup.go` 里零调用者的 `WithThreshold`（-5 行，它此前只因被删测试里的同名方法而被记成 test-only）；分母第十九次因为删死码而变小，方向不变；**插件闸门固化重取**：+1 文件 / +243 行，全部是 `middleware/toolset/adapter_plan_manifests_test.go`——把 adapter 方案三份草案的准入验证从一次性跑过固化成仓内测试；分母第十八次因为补守卫而变大，方向不变）（口径就是台账第 15 条闸门跑的那两条命令；`scripts/ledgercheck` 现在**同时**核对本文档这一句，见 8.2） |

---

## 六、真实缺口（四条，按"能不能在本仓推进"排序）

1. **manager 本体未拆** —— 但它**不是本仓能测出来的阻塞**：需要先回答部署形态的现实问题，
   而其中两问依赖本仓之外的信息。**这是待人拍板项，不是缺陷。**
2. ~~工具检索是子串匹配，不是语义检索~~ —— **本条经实测后撤销**（决策 436）。
   子串匹配服务的用途是"已知名字取 schema"，不是"从模糊意图里找工具"，
   所以它不是欠账。**它只会在一种情况下变成欠账**：若将来要求模型在
   **不给出工具名**的前提下按自然语言意图选工具，那时才需要语义检索。
3. **真实 provider 未跑通** —— 四阶段交付尺剩下的 2% 全在这里，属外部条件。
4. **发布基线** —— `make version-check` 的红按构造成立（基线之后叠了数百次提交与边界外文件），
   要绿得重定基线或压历史，**这是发布口径决定**。

## 七、两把尺

- **架构尺 A–E：97.75%**（A 100 / B 100 / C 95 / D 95 / E 100）
- **四阶段交付尺：99.5%**

### 阶段完成度：**以台账的四阶段表为准，不要用本文档的判断**

台账 §六 的四阶段表是权威读数：**阶段 0 = 98%、阶段 1 = 100%、阶段 2 = 100%、阶段 3 = 100.0%**
（四阶段等比，加权 ≈ 99.5%）。

**本节此前写着「阶段 0 = 100%」，是错的**，已更正。错因值得留着：

> 本文第二节逐条核对了阶段 0 的**实现项**（网关、凭据注入、`pig` 交付、密钥不出中心），
> 全部在位——**但从未核对阶段 0 的验收门槛**。门槛 0.4 有一条是
> **「一台 edge 通过控制台完成一次真实对话并返回流式输出」**，
> 而 `make e2e-delivery-check` 实测是「真 manager + 真 edge + 真 pig 子进程 +
> 真网关 + 真 SSE 帧，**只替掉模型**」。替掉模型的那一条**没有证据**。

**实现项齐全 ≠ 阶段达成。** 这与上一轮那条错误互为镜像：
一条是把**没做的**判成**做了**（工具检索），一条是把**做全了的**判成**验收过了**。
两者都是**没有去看被问的那个问题**。

**剩余 2% 的准确内容**：一次**真 provider** 的推理。
**只有这一条**——其余门槛已有已执行的证据。

**这一条现在有一条命令，而不是一段描述**（决策 467）：

```
OPSKEEPER_ACCEPTANCE_PROVIDER_KEY=<key> \
OPSKEEPER_ACCEPTANCE_PROVIDER_BASE_URL=<b64 url> \
OPSKEEPER_ACCEPTANCE_PROVIDER_MODEL=<model> \
bash scripts/acceptance/run.sh
```

`A8` 此前只检查那个环境变量**非空**——填一个 `sk-xxx` 也会 pass。
它现在**真的发一次流式请求**（`max_tokens: 1`）并要求收到 `data:` 帧，
所以「凭据在」与「凭据能用」不再是同一句话。
**退出码 1 表示推理失败**（而不是缺输入），退出码 3 才是「没给 key」。

把 base URL 指到自己的网关（`OPSKEEPER_ACCEPTANCE_BASE_URL` + `OPSKEEPER_ACCEPTANCE_MODEL`）
是更强的证据：那条路正是节点走的那条。两种写法在本仓里被刻意分成两组变量名，
因为同一个变量名会让「这条证据说的是网关还是厂商」变得无法分辨。

## 八、验收门槛（可复跑）

```
make module-check              # 模块边界
make eval-gates                # 黄金集 20 例
make module-standalone-check   # 每模块独立构建 + 测试
make eval-coverage             # 只读边界不得被凑绿
make ledger-check              # 台账里的数必须是树自己的
```

以上五条在写这份文档时**逐条复跑并记录退出码，五条全为 0**。

### 8.1 方案 §六 的安全专项已经有闸门在守（这是最强的一条证据）

旧方案 §六 列了「栅栏三例 / 节点令牌越权 / 自治逃逸三例 / 覆盖率轴是预期值」
与「回归：确认 plugin-coverage 仍为 0/20」。**这些在今天的树里不是待办，是已接进 CI 的闸门**：

```
make plan-security-check       栅栏三例 / 令牌越权 / 自治逃逸 / 覆盖率轴是预期值
make edge-credential-check     节点进程读不到任何云厂商凭据
make agent-llm-path-check      广告给节点的模型 URL 真的能到达网关注册的路由
make compliance-claims-check   承诺 vs 代码实况：强制 / 惰性 / 仅声明逐条对着树核
make promptguard-check         外来文本进模型前带 nonce 围栏
make mcp-surface-check         MCP 对外协议面
make audit-port-check          审计端口：iam 不再反向依赖 manager
make roadmap-delivery-check    声称已交付的每一项都能指出证据
make crystallize-check         结晶的晋升 / 退役 / 拒绝不可用输入
make broker-pin-check          版本引用只有一个真相源
```

**十条同样逐条复跑，退出码全为 0。**

### 8.2 这份文档的数也被闸门看着

本文档写着 manager 的文件数与行数，而**台账第 15 条闸门原来只看台账**。于是同一句话有两份，
只有一份被核对：本文档停在 `984 / 252,529`，树已经是 `993 / 255,078`，而台账是对的——
**所以没有任何东西变红**。

这不是本文档特有的病。它是「只钉名字的检查钉不住名字后面的性质」的又一次：闸门钉的是
"台账里那个形状的句子"，不是"这个形状的句子必须等于树"。现在 `scripts/ledgercheck` 的
`TestTheManagerSizeInTheEdgeAutonomyPlanIsTheTreesOwn` 用**同两条命令**核对本文档，
而**不复述那两条命令**——第二套数法就是第二个会跟树分歧的东西。

**这条闸门在下一个提交里就红了**，而那正是它唯一的用处：决策 468 让 manager 多了一个测试文件
（`registry_install_test.go`），本文档立刻停在 `993 / 255,078`。
**上一刀把它接进闸门，这一刀证明接对了。**

诊断轴那一格则选了另一条路：**不再存数**。20/20 之所以可信，不是因为本文档写着它，
而是因为 `audit` 的 A1 要求 `DiagnosisGaps` 为空；一个根因被关掉却没销账，A1 会红。
把数存进文档的那一刻起，它就开始腐烂——这一格已经腐烂过一次。

最后这一段比本文档里任何文字都更能说明**旧方案的 §六「测试计划」是在描述一个还没建闸门的时代**。

仍红的两处是 `make version-check`（发布口径）与开源审计的 13 项（待人拍板），
两者都不在上述门槛内。
