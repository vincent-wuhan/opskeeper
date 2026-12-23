package main

import (
	"os"
	"path/filepath"
	"testing"
)

// unreachableBudget is the number this tree is allowed to have and no more.
//
// It is a ratchet rather than a threshold, and the difference is the whole
// point. A threshold says "823 is too many" and is therefore always false —
// the number has been near 800 for thirty decisions and the right answer about
// any given one of them was "leave it, it is accounted for". A ratchet says
// "823 today, and tomorrow you either go down or you say out loud why you
// went up". The second one is the only one that changes what happens, because
// the cost lands on the person adding the symbol rather than on whoever reads
// the report last.
//
// The two class counts are pinned too, and not because the gate needs them —
// the gate trips on the total, so that a symbol moving from dead to test-only
// (which happens the moment someone writes a test for it) does not read as
// growth. They are pinned because the finding that produced this file was in
// one of the two classes, and a total cannot tell a reader which one grew. A
// ratchet on a number nobody can decompose is a number nobody acts on.
// 887 → 874 / 606 / 268 as of decision 346: the webssh tunnel surface — six
// methods and sixteen types — and the thirteen the ratchet could not see.
//
// This is the first line in this file that records a deletion of something
// the report had already counted as **alive**. `ShellOutputRequest` and its
// two siblings were reachable: manager/frontierbound registers handlers for
// `shell_output` and `shell_exit`, so the walk arrives and stops. It was
// right about reachability and wrong about the thing that matters, because
// no edge has ever sent either message. **A ratchet counts what is
// unreachable; it cannot count what is reachable and inert.** That gap is
// now covered by scripts/rpcmatch, which asks the other question — who
// speaks this on the far side — and which is the only reason the other
// three of the sixteen were removable with evidence rather than by faith.
// 889 → 887 / 619 / 268 as of decision 345: two symbols, and the second one
// is the interesting half. `EnsureRepoSeed` and `WithRepoDeleteHook` existed
// only to serve the OPSKEEPER_BUILTIN_VAULT_URL seeding path, and ADR-029
// removed that path — cmd/opskeeper/main.go says so in as many words. Nothing
// had registered the hook and nothing had called the seeder, so what was left
// was an extension point with a doc comment describing wiring that the tree
// had already deleted. Decision 344's argument, one step along: **not every
// stale comment is the one guarding a live thing**. A shim left after its
// feature is removed does not merely lie about its own state; it advertises a
// seam that nobody has to close, and the next reader wires it up.
// 889 / 621 / 268 as of decision 344: **the first time this ratchet moved down.**
// Sixteen re-exports were deleted from core/manager/biz/aiops/chatruntime/
// aliases.go, and every line above this one is a record of the number going
// up with a sentence attached. Going down needs the sentence too, but a
// different one: the number fell because someone read a file, not because a
// gate fired. A ratchet that only ever goes up measures accretion; one that
// has gone down at least once is a measurement.
//
// The sixteen were the fossils of decision 270, which moved the plugin
// package shapes into core/extension/biz/container and left this file
// re-exporting them "because this package has hundreds of references". Every
// one of those hundreds had by then moved to the new package, which is what
// the file's own comment predicted and did not notice. **A compatibility
// shim's own comment is the claim that has to expire** — it is written once,
// at the moment the move is true, and never checked again.
//
// What is new here is not the deletion but the guard: a re-export with no
// caller was, until this decision, invisible to every gate in the tree. It
// is now caught by a scoped AST check rather than by name, and that check
// found three dead aliases (Pack, Provenance, Requires) that this report
// never listed. The seventeenth candidate, `LoadPluginContainer`, went the
// other way: this report *did* list it, and calling it dead would have been
// wrong — it is test-only, and this report keeps the two classes apart for
// exactly that reason. See §4.277.2. **A report and a gate answer different
// questions, and the gap between them is where the fossils live** — so does
// reading a list of names faster than the sentence under it.
// 902 / 634 / 268 as of decision 343: five knowledge_doc_* actions and one
// knowledge_doc resource type. +6 against +5 routes, and this is the first
// line in this file where the resource type is doing something rather than
// papering over a naming gap: the five routes write five *different* things
// (paste, upload, edit, move, delete) and a chain reader asking "which one
// was it" needs a resource type that means "a document in the knowledge
// base" rather than the action alone carrying it. The extra symbol over the
// route count is the same +1 the last four lines spent, for the same reason.
// The five actions themselves are pure additions to a closed vocabulary that
// had no entry for the knowledge base at all — 342's argument, first time it
// applies to a family with zero pre-existing names: **the knowledge plane was
// the largest thing in this tree that the chain had no word for**, and a
// chain that cannot name a thing cannot be audited about it.
// 896 / 628 / 268 as of decision 342: **+1 against +3 routes**, and that
// ratio is the whole point of the line. `device_update`, `device_delete` and
// the `device` resource type have been in the closed vocabulary since it was
// written down, described in a comment as "Device CRUD … enable / disable /
// bulk-delete fold into update / delete + a payload" — a surface that did not
// exist yet. Only `device_roles_set` had to be added, and it is the one that
// did not exist in any form. This is decision 336's `ResourceGitKey` argument
// showing up a second time and now being worth a number: **a closed vocabulary
// accumulates the names of things nobody has built yet**, and reusing them is
// the difference between a knife adding four symbols and adding one.
//
// 895 / 627 / 268 as of decision 341: four federation actions and one
// federation_cluster resource type, same re-export category as every line
// below. +5 against +4 routes, and the extra one is the resource type that
// lets all four rows name the same thing — "which cluster is running that
// version" is the first question about a publish, an ack and a redelivery
// alike, and without one shared resource name each of the four answers it in
// its own spelling.
//
// 890 / 622 / 268 as of decision 339: ten topology_* actions and four topology
// resource types, same re-export category as every line below and as 337/338
// immediately above. The growth is dead-code rather than test-only, which is
// the signature of a vocabulary written ahead of its readers — except this one
// is not speculative, because the ten rows went onto the chain in this same
// commit. Worth noting the +14 against +10 routes: the four resource types are
// what let a reader separate "what was published" from "what will publish",
// and folding them would have made every one of those ten rows a payload scan.
//
// 876 / 608 / 268 as of decision 338: the three report_task_* actions plus the
// report_task resource type, same re-export category as every line below and
// as decision 337 immediately above. Raised in the same commit as the rows that
// read them — the constants are dead *from inside core/base* because their only
// readers are the report handlers in core/manager.
//
// 872 / 604 / 268 as of decision 337: the eight report/schedule actions plus
// two resource types, all re-exported from core/base into core/domains the way
// every line below is. They read as dead **from inside the core/base tree**
// because their only readers are in another module — the same category as
// decisions 311, 312, 335 and 336, and raised in the same commit as the change
// that caused the growth. The 604 is dead-code growth rather than test-only
// growth, which is the signature of a vocabulary written ahead of its readers;
// this one is not speculative, because the eight rows went onto the chain in
// this same commit.
//
// 862 / 594 / 268 as of decision 336: the four ssh_key_* actions.
//
// Worth noting what did *not* happen here: this decision needed a resource type
// and did not add one, because `ResourceGitKey` had been declared since the
// vocabulary was first written down and never used by anybody. **A closed
// vocabulary accumulates the names of things nobody has built yet** — the
// resource type was written down in anticipation of exactly this surface, and
// four decisions later it was still dead. Reusing it is the whole reason this
// line is +4 rather than +5.

// 858 / 590 / 268 as of decision 335: the seven flow actions plus the flow
// resource type. A flow is an ordered set of tool calls that one click sets
// off, so flow_run and flow_test_node are the two rows the platform most needs
// and were the two most conspicuously missing. Eight re-exports, same shape as
// every line below: vocabulary whose writers live elsewhere.

// 850 / 582 / 268 as of decision 334: edge_register and edge_delete, the two
// ends of a node's lifecycle (the middle — bytes, plugins, credential — was
// written by 332 and 333). Same shape as the lines below: vocabulary
// re-exports whose writers live in core/manager, outside this module.

// 848 / 580 / 268 as of decision 333: two supply-chain actions
// (edge_agent_upgrade, edge_package_upgrade), one webshell action
// (webshell_session_kill), their resource type (webshell_session), and the
// AddAuditEvent re-export in server/middleware. All five are re-exports and
// vocabulary constants whose writers live in core/manager, which is outside
// this module by design — same shape as every line below.
//
// 843 / 575 / 268 as of decision 332: the two edge actions (edge_rotate_secret,
// edge_plugin_set). Same shape as every line below it — a new action is a new
// constant in core/base/pkg/audit, and core/domains/model/audit must re-export
// every one of them or a caller in this module cannot see it (TestThePort-
// VocabularyIsFullyReExported is the gate, and it is the reason these two exist
// even though no core/domains code names them yet: their writers are manager
// HTTP handlers, which sit outside this module).
//
// This decision also showed what the ratchet is for. The first version added
// the aliases and nothing else, and the growth gate failed by itself. The
// tempting move was to drop the aliases and let the re-export gate fail
// instead — two gates, one decision, and the cheaper one to satisfy is the one
// that was wrong. **A ceiling you can satisfy by deleting the requirement is
// not a ceiling.** The number moved up by two, in the same commit as the two
// constants, with a sentence attached, which is the whole contract.
//
// 841 / 573 / 268 as of decision 324: the three Higress gateway actions
// (gateway_login, consumer_create, consumer_delete) and the
// gateway_consumer resource type.
//
// This is the first decision whose new constants are called from a package
// that is not reachable from the tree the walk measures AND live in a
// process that has its own chain: cmd/higress-console writes them into its
// own SQLite file (decision 324). The dead class is the same shape as every
// other audit constant here — declared in core/base/pkg/audit, called from a
// module this walk does not follow — but it is the first time the *reason*
// is a deployment boundary rather than a module boundary, which is worth
// writing down before somebody reads the number and assumes otherwise.
//
// 837 / 569 / 268 as of decision 323: the two hosted-page actions
// (page_delete, page_share) and the hosted_page resource type.
//
// Dead for a reason that is now stated in one place rather than three: these
// are declared in core/base/pkg/audit and called from cmd/opskeeper, and
// nothing inside the measured tree reaches across that line.
//
// 834 / 566 / 268 as of decision 322: the three panel actions (panel_create,
// panel_update, panel_delete) and the panel resource type. Four in, four
// dead — and the mechanism behind that is the one written below it, which
// this decision confirmed rather than discovered: the re-export in
// core/domains/model/audit keeps the copies reachable.
//
// 830 / 562 / 268 as of decision 320: the three chat-diagnose actions
// (chat_diagnose, chat_promote, chat_report) plus the chat_conversation
// resource type. Four symbols, four dead — exactly the count, and the
// test-only class did not move, which is what the measured triple now says
// rather than what a prediction says.
//
// Four constants produced exactly four, and the mechanism took a measurement
// to find rather than a reading to confirm. The four re-exports in
// core/domains/model/audit name the same four symbols, yet they are not
// counted again — not because the tool de-duplicates by name, but because
// `ActionChatDiagnose = auditport.ActionChatDiagnose` mentions the symbol
// inside its own package's non-test file, and a symbol mentioned that way is
// reachable by definition. The copies in log.go are precisely the reason the
// originals in port.go are still listed as dead: nothing inside the
// measured tree reaches core/base/pkg/audit from core/manager, but
// log.go does.
//
// This is the whole reason the number is measured every time instead of
// derived: a symbol count here depends on whether a re-export line happens
// to sit in a package's production files, and no amount of arithmetic on
// "constants added" gets there. Decisions 311 and 317 moved the total by
// more than their constant count for the same reason, in the opposite
// direction.
//
// 826 / 558 / 268 as of decision 319: the two self-healing-loop retry
// actions (recovery_retry_increment, recovery_retry_reset). Both are dead
// for the same reason decisions 311, 312, 314, 317 and 318 give — the
// declaration is in core/base/pkg/audit, the caller is in core/manager, and
// nothing inside the measured tree reaches across that line.
//
// The third number moved for a different reason, and it is the reason this
// decision measured instead of predicted. The budget said 270 and the tool
// said 268 *before this decision changed anything*, so the test-only class
// did not shrink; the ratchet had been carrying two of slack since it was
// set. Two things follow. A budget is not a measurement, and a class that
// drifts below its budget is invisible to a gate whose job is to trip on
// growth — which is why this comment states the measured triple rather than
// the movement.
//
// (The expected reading — two constants added, both dead, test-only
// unchanged — is what the tool then confirmed, so the prediction was right
// this time. That is luck, not method, and §4.251 already records the two
// times it was not.)
//
// 824 / 556 as of decision 318: the five node-agent conversation actions
// (agent_session_open, agent_message_send, agent_session_stop,
// agent_session_close, agent_decide) plus the agent_session resource type.
//
// All six are called from nodeagent/http.go, which this walk can see — and
// they still land in the *dead* class, not the reachable one. That is the
// same shape as decisions 311, 312, 314 and 317: the declarations live in
// core/base/pkg/audit, and the callers live in core/domains, so within the
// tree this walk measures there is nothing that reaches them. The first
// draft of this comment claimed the class split would hold because the
// constants are called; the count says otherwise, and the count is the
// thing the gate trips on.
//
// 818 / 550 as of decision 317, second pass: the same seven org /
// membership constants again, this time as the re-exports
// core/domains/model/audit is required to carry. The rule that caught it
// is TestTheReExportCoversTheWholeVocabulary, and it is worth noting what
// it means: a new action is not done when pkg/audit declares it, it is done
// when every module that re-exports the vocabulary has picked it up. The
// first bump in this decision was taken before that test had run.
//
// 811 as of decision 317: the seven new org / membership constants
// (org_create, org_update, org_delete, org_member_add, org_member_update,
// org_member_remove, and the org resource type) are all called from
// orgs.go, which this walk can see, so only the one helper the walk cannot
// reach — auditRefused, reached solely through a test — enters the count.
// The class split barely moves because the growth is reachable; the total is
// what moved, and it is the total the gate trips on.
//
// 810 / 543 as of decision 316: the four new ones are the credential vault's
// action constants (secret_create / secret_update / secret_delete) plus the
// secret resource type — the same re-export category decisions 311, 312 and
// 314 had to account for, read from core/domains through core/base/pkg/audit.
//
// 806 / 539 as of decision 314: the five new ones are the AgentTeams HITL
// proposal action/resource constants (hitl_proposal_{create,approve,reject,
// expire} + the hitl_proposal resource type). They are read only from the
// other module — core/manager/server/hitl reaches them through
// core/base/pkg/audit's re-exports — so this walk sees the originals as
// unreferenced from inside the core/base tree. Same category as the
// re-exported constants decisions 311 and 312 had to account for, raised in
// the same commit as the change that caused the growth.
// 862 / 600 / 262 as of decision 368. This pin had stopped meaning anything
// before this decision touched it: the tree was already ten unreachable
// symbols under the previous 874 / 606 / 268, and nothing had moved the
// number, which is exactly the failure the file above argues a ratchet
// prevents -- **a ceiling nobody re-pins measures nothing.**  Decision 368
// deletes three (ComplianceOverride, ModeForSensitivity and
// NewRedactorForSensitivity) and pins the rest, so the gap between "the tree
// today" and "what the gate permits" is zero again.  Two of the three land in
// the dead class here and none in the test-only class, which is worth
// recording because it is counter-intuitive: NewRedactorForSensitivity had two
// callers in another package's tests, and the walk still counted it dead.
// **A test in another package makes a symbol reachable from tests; it does not
// make it reachable from the running binary.**
// 863 / 600 / 263 as of decision 371: +1 test-only, and it is the new claim
// rule's own entry point. `assemblyRootClaimViolations` lives in main.go next to
// `productionClaimViolations`, which the ratchet already counted, and is driven
// from assemblyroot_test.go — so it lands in the test-only class for the same
// reason its predecessor did. This is a gate's logic being exercised only by
// the gate's own test, which is what a gate is.
// 864 / 600 / 264 as of decision 400: +1 test-only, and it is the same shape
// as the entry above. `FakeLLM.Refusals` lives in fakes.go — a non-test file,
// because the fake has to be constructible from an external test package —
// and is called only from fakellm_strict_test.go. So the walk reaches it from
// the tests and from nowhere else, which is precisely the definition of this
// class. It earns its place there: without it the strict-mode test can only
// assert that the run passed, not that nothing the run sent was something a
// real provider would have rejected, which is the property the fixture exists
// to check.
// 866 / 598 / 268 as of decision 445: after the tool-call boundary moved back
// into the test that it describes, the remaining growth is two test fixture
// accessors. `UsingRealLLM` lets external e2e tests choose the real-engine
// path, while `FakeLLM.ToolResults` is the only observable that distinguishes
// "one more message" from "the tool result returned to the model". Both live
// in non-test files because external e2e packages must import them, and both
// are therefore test-only by this walk's definition.
// 907 → 910 / 600 / 310：PiG Runtime Adapter 首切片新增通用端口、语义映射
// 与发布快照契约。驱动实现、runtime API 与治理网关接线尚未落地，
// 因此端口方法、语义构造器与配置校验入口
// 当前只由契约测试调用；这是首切片的暂时读数，不是长期豁免。
//
// 910 → 912 / 601 / 311：§2.1/§2.5 交付首个隔离进程驱动与 deterministic
// fake-PiG 夹具。`ProcessDriver` 构造和工件摘要入口仍只有测试调用；
// runtime API 与治理网关接线完成前，这仍是暂时读数。生命周期行为
// 已由 fake-PiG 集成测试约束，后续接线必须删除这批豁免。
// 912 → 914 / 601 / 313：notifier 内核首切片（S-1 + S-4）的三个新符号，全部
// 落在 test-only 这一类，dead 一格不动。`Policy.WithKindCeiling` 与
// `Policy.WithWiderKindCeiling` 是 S-1 新增的两个方向相反的写入入口，唯一
// 能成为它们调用方的 `NotifierPolicy()` 明确不在本 change 内（design.md §6.3），
// 所以当前生产调用图到达不了它们；它们的语义由 `policy_test.go` 的三条不变式
// （条目生效 / 无条目回落全局 / 写入方向可测）钉住。`FakeSlack.SetReply` 是
// e2e 夹具的增量响应开关，住在非测试文件里是因为外部 e2e 包必须能导入它——与
// 决策 445 记录的 `UsingRealLLM` 同类。接线落地后应优先删除这批豁免。
//
// 914 → 915 / 601 / 314：VictoriaMetrics 首切片的 `+1` 全部落在 test-only
// 这一类，dead 一格不动。`vmplugin.QueryPromqlCallTimeout` 是 internal
// `vmquery` 常量的再导出包装，唯一调用方是 `cmd/opskeeper/prom_backend_interfaces_test.go`
// 的超时漂移检查（插件副本与 toolcore 上限相等才放行）——该检查本身是测试文件，
// 所以包装在生产调用图上不可达；这正是该检查存在的目的，不是遗漏。
//
// 883 → 907 / 600 / 307：本增量来自运行时管理 §2.1 首切片。该切片刻意先交付
// 持久化领域模型与 API 契约；仓储、runtime API 与 worker 接线将在后续切片落地，
// 因此当前生产调用图无法到达这批符号。相关行为均由领域测试覆盖，形成
// test-only 增量；`+1` dead 是新域暴露给后续调用方的哨兵错误。后续接线完成后，
// 删除通道应优先把这些符号转入真实生产调用边。
//
// 915 → 909 / 601 / 308：L4 语义降噪整块删除，三格同向下降，无一格上调。
// `core/manager/biz/alert/semantic_dedup.go` 是一份零生产调用者的完整实现——
// 模型、中文 prompt、熔断器、配置注入齐全，但仓内除自身与它的测试文件外无任何
// 引用（openspec/changes/plugin-architecture-recovery-plan/alert-plugin-plan.md
// §3 A1）。评审裁决 D-4 判其删除（§9.3），故随本次一并移除；`CircuitBreaker`、
// `LLMClient` 与 prompt 模板只服务这一个服务，一并随文件走——留下任何一件都会
// 变成新的零调用者死码。**零调用者的完整实现是最贵的一种死码**：它读起来像
// "这个能力已经有了"，而生产调用图里根本没有它。
//
// dead 一格不动，是因为删除前报告把这六个符号记在 test-only 一类而不是 dead：
// `WithThreshold`、`WithCooldown`、`WithClock`、`FailureCount`、
// `NewSemanticDedupService` 在自己的文件里没有第二处引用，只被被删的测试文件
// 提到；文件连同测试一起删掉之后，它们不是换了类，是直接离开了计数。剩下的
// 二十来个符号在自己的文件里被引用过（`renderPrompt` 调 `parseDedupResponse`、
// `Enqueue` 调 `Process`），本报告按同文件内引用即算可达，所以它们从来就没进过
// 这三格，删文件等于它们离开了这棵树。
//
// 同一处删除还揭开了另一处计数假象，这也是本行把 dead 留在 601 而不是上调到
// 602 的原因。`chatdiagnose.WithThreshold`
// （`core/manager/biz/chatdiagnose/kb_lookup.go`）此前记在 test-only 一类，
// 唯一原因是**被删的测试文件调用了另一个包的同名方法** `cb.WithThreshold(...)`，
// 而本报告按裸名匹配、不区分包。删除之后它再无任何调用者，真正是死码，于是
// 随之删除。**一个符号在报告里"活着"，可能只是另一个包里一个同名标识符顺带
// 提到过它**——名字相同不等于调用关系相同，而这正是本报告按名匹配的那一处
// 模糊性。留着一个只为保住计数而存在的符号，就是让棘轮去度量噪声。
//
// 909 → 910 / 601 → 604 / 308 → 306：运行时治理首切片（决策 449），实测读数
// 与交付时的预估不符，本条按闸门第三条如实上调并记录原因。`+3` dead 的构成：
// `model/runtimemgmt.ErrClaimLost`（哨兵错误，等 2.4 任务生命周期接线时才有
// 生产调用方）与其余两个首切片先行符号——注册/心跳/inventory API 与五份只读
// 观察者先于其第一个生产消费者落地，消费者在 923（inventory 视图接线）与
// `runtime-management-gap` 2.4（claim/lease 接线）中到达。预估段（"三格同向
// 下降"）保留在 git 历史里作为教训：按名匹配的"点亮"效应在沙箱预估时被
// 双重计入，合并后的真实树才是唯一裁判。test-only 反而 -2，是观察者装配
// 根代码让两个此前仅测试可达的符号进入了生产调用图。接线落地后应优先
// 把这批符号转入真实生产调用边并回调预算。
//
// 909 → 906 / 603 → 610 / 306 → 296：runtime-management-gap §2.2+§2.3 任务
// 生命周期切片，决策 446 的欠条到期与审计词表扩张同刀发生；基线是
// pig-runtime-adapter 2.2 合入后的 909/603/306（生命周期归一 + 首个生产
// 装配，ProcessDriver 三符号转入生产调用图、`WithClock` 与
// `MarshalCapabilities` 按「删除优于豁免」处理）。
// dead +7 的全部构成是八个新词表符号（`ActionRuntimeTaskCreate/Claim/
// Start/Result/Failure/Cancel/Recover` 七动词 + `ResourceRuntimeTask`）加入
// `core/domains/model/audit/log.go` 的 re-export 层——该层一百五十余个
// 常量在本报告里全部记 dead（按名匹配只看本文件引用，re-export 的定义行
// 不算引用，上游 `auditport.X` 的限定引用触达不到别名），与决策 337/449
// 每次**添加审计动作**时的 +N dead 是同一类已知账目，不是新欠债。同时
// `ErrClaimLost` 在本刀转入生产调用边（biz.Checkpoint/ReportResult/
// RenewLease 均以其为返回错误，-1 dead），决策 446 注记的「接线后回调」
// 兑现。test-only -10 是 §2.1 模型方法（`NewTask`/`AdvanceTo`/
// `ExtendLiveness`/`HasRetryBudget`/`IsRetryable`/`NewIdempotencyContract`
// 等）随 biz/data 层落地全部进入生产调用图——这些符号从 test-only 桶
// 消失而非换桶。
//
// 906 → 910 / 610 → 614 / 296 → 296：pig-runtime-adapter 3.1–3.5 治理工具（合并树复测：S2 worker 与 failover 矩阵切片先行落地，+1 unreachable 与 +1 test-only 已被其净变化吸收）
// 网关切片。dead +4 的全部构成：`ActionPigToolCall` + `ResourcePigTool`
// 两个审计词表符号进 `log.go` re-export 层（与上一段 +N dead 同一类已知
// 账目）；`ToolCallRecord.BeforeCreate`（gorm 钩子，经 reflection 调用，
// 六条不可见路径之一——与同包 `RuntimeRecord.BeforeCreate` 等既有钩子
// 同型）；`pigruntimedata.NewBizToolCallLedger`（装配根窄化构造，与
// `NewLifecycleSink`/`NewBizCapacitySource` 同型——消费点在后续切片点亮
// 时转入生产调用图；适配器原落 data/runtimemgmt/store，CI 阶段为免
// pigruntime → runtimemgmt 声明边折环挪至 data/pigruntime，表与模型
// 仍归 runtimemgmt）。test-only +1 是 `ToolGateway.SetProposalSink`
// （3.5 proposal 台账接缝，本切片只有测试注入 fake sink；生产写入方在
// ReadOnly=false 的后续切片点亮）。网关本体（`NewToolGateway`/`Admit`/
// `Execute`）落 test-only 而非 dead：矩阵测试是它们的调用方，与 S2
// `NewLifecycleSink` 落点一致——装配根不接 fake 消费点，诚实欠账。
//
// 910 → 917 / 614 → 614 / 296 → 303：mcp-ai-test-entry S1 探索通道地基
// （纯测试侧的新包 `tests/e2e/explore`）。dead 一格不动，unreachable 与
// test-only 各 +7，全部是新包的对外入口被本包测试调用：审计读口三项
// （`MaxID`/`CrossCheckWithAdminAPI`/`AdminAPIResponse`）与 harness 四项
// （`MintToken`/`RunFixedSequence`/`HasToken`/`TokenLength`）。它们记
// test-only 是正确归类——S2 的真探索者与 S3 的回放生成器是它们的消费方，
// 在那之前只有测试点亮，与 S2 `NewLifecycleSink` 落点同一形态。
//
// 917 → 926 / 614 → 618 / 303 → 308：walker-gate-A 集成线合入（告警风暴
// 聚合、多假设并行验证 + verifier、HITL 外部决策端点、证书巡逻执行器）。
// +5/+2/+3 全部是本线新包/新文件的对外入口（多假设 spawner、外部决策
// handler、聚合投影）——消费方在本线自身的测试里，test-only 是诚实归类，
// 后续接线落地时回调。decision 118 的 alert <-> aiops 环保持切断：
// 多假设验证经 alert 域内的 InvestigationSpawner 窄端口调用 kernel，
// 装配根注入，域图不增边。
//
// 926 → 931 / 618 → 622 / 308 → 309：ai-session-audit + mcp-eval-tools +
// per-role-model-routing 三线（PR #159）。+5/+4/+1 的构成：DumpHook/
// dumpsink 写入器与 Sweeper（TTL 清理任务无其他生产调用方，属调度根
// 先行）、trace API handler 族（HTTP 入口天然不可达——消费方是浏览器）、
// eval.* 四工具的 MCP 注册面、per-role 的 model_binding 接缝（消费者是
// ai-observability ledger，在途）。test-only +1 是 wire 层 omitempty 锁定
// 测试（TestTraceJSON_NullTurnOmitsFields）的辅助 fixture。全部按闸门
// 第三条如实上调；接线/消费方落地后回调。
//
// 931 → 951 / 622 → 630 / 309 → 321：ai-observability 账本核心切片
// （PR #162）。+20/+8/+12 的构成：usagewriter 写入端口（队列/flusher/
// 批量语义的导出面，消费者是 main.go 装配根——先行落地）、otelgenai
// 双写的 ledger 三文件（LedgerSink 接口 + capture/classify，消费方是
// flag 开启时的装配根）、query API handler 与 service 聚合族（HTTP 入口
// + admin gate，消费方是控制台——在途）、UsageIdentity ctx 传播族
// （basetool 再导出 + domain 值类型，chat 之外的两条路径接线在途）、
// usagerecon 三类自检纯函数（闸门测试自身即消费方，test-only +12 的
// 大头）。全部按闸门第三条如实上调；ledger 消费端页（成本看板）与
// investigator/loop 身份接线落地时回调。
//
// 951 → 954 / 630 → 631 / 321 → 323：ledger-update 工具（open-webui
// 借鉴的第五项——台账 live 行重取自动化）。+3/+1/+2 的构成：ledgercheck
// 的 update.go（重写器，tagged 故不进默认构建的可达集）、ledgerupdate_test.go
// 与 managersize_shared.go（regex/progressHeading 共享给 tagged 与 plain
// 两种构建）。test-only +2 是 tagged 测试文件本身（gated 故不可达，
// ratchet 按"仅测试可达"归类）。
//
// 954 → 957 / 631 → 633 / 323 → 324：open-webui-adopt-governance 三项
// （PR #165）。+3/+2/+1 的构成：RecoverGate（panic 兜底包装的导出面）、
// PayloadFingerprint 纯函数与 OnPayloadChanged hook、resume_payload 的
// BuildResumeSnapshot/ResumeContext 访问器与 WithSystemPrompt ctx 标记
// （消费者是 ReviewGate 创建点与 executor 快照消费——在途）。全部按闸门
// 第三条如实上调。
//
// 957 → 958 / 633 → 632 / 324 → 326：观测查询面切片（PR #167）。+1/-1/+2
// 的构成：provider health 的锚点表 upsert/读取与 session 折叠纯函数是
// 新增对外入口（test-only 大头是观测 API 的权限矩阵与聚合断言）；dead
// -1 是 provider_query.go 收编了 usage.go 的一个此前仅测试可达的
// handler helper。构成已登记，回调点同前（观测消费端页落地时）。
//
// 958 → 960 / 632 → 634 / 326 → 326：health transition 词表 re-export
// 补齐（b2c2f294）的伴随增量——domains 词表的两个常量让 audit 相关的
// 两个符号进入可达集。构成与上一条同源，一并回调。
//
// 960 → 959 / 634 → 635 / 326 → 324：成本切片（ai_price_tables + 写入时
// 计价）。预算下调而非上调：usage_record 的注释修复让两个仅文档引用的
// 符号回到可达集，test-only 的降是 admin usecase 的测试聚合 helper 转
// 为生产调用图一部分。预算的职责是贴住读数，不放过上涨也不虚构下降。
//
// 959 → 970 / 635 → 638 / 324 → 332：预算切片（ai-observability 4.3/4.4/4.5）。
// +11/+3/+8 的构成：usagebudget 评估器的导出面（PeriodStart / EvaluateAll /
// Measure / Allow / AllowFunc / BlockExecutor / AlertDedupeKey）、预算管理
// handler 族、以及 Measure 与列表用量拼接的只读路径。dead 的 +3 里有两
// 个是 AllowFunc 与 AlertDedupeKey——调用点在装配根，随本切片的接线落地；
// test-only +8 是评估器与列表用量两套测试的替身。回调点：装配根接线与
// 身份链补全（Allow 的挂载依赖它）落地时重取。
//
// 970 → 971 / 638 → 638 / 332 → 333：预算切片的域边界修复。aiops 不再引用
// approval（决策 284）后，预算域自己声明四个审批结局常量，+1 是这组
// 常量的 test-only 引用。dead 不变：搬走的 approvalmodel 引用由装配根
// 的适配器承接，生产调用边没有净增。
//
// 971 → 971 / 638 → 636 / 333 → 335：ai-usage-identity A 组（非聊天路径的身份盖章）。
// 总数不变，构成移动：dead −2 是 core/domain 的两个窄盖章函数
// （WithUsageIncident / WithUsageAgentRole）此前只有测试调用，现在 loop、
// investigator、flow 的生产代码都调它们；test-only +2 是这一组新增的
// 测试辅助（捕获身份的替身与判据函数的表驱动用例）。没有新的 dead 符号。
//
// 971 → 973 / 636 → 636 / 335 → 337：runtime-management-gap 3.2 / 3.3 / 4.5
// （#185）。机制已写完并有测试，生产调用方待接，各 +1 test-only：
//
//	Reclaim         按保留类别回收工作区分区。回收策略的默认值是 design.md
//	                开放问题 2，未定，所以还没有人调用它
//	Aggregate       按六个所有者维度聚合磁盘用量。上报节奏是同一开放问题
//	StatusOf        脱敏流水线的裁决。sanitizer 接进 worker 是后续条目
//	PatternSources  脱敏模式来源，供与开源审计比对的守卫测试读
//
// dead 不动（原样写的 RetentionOf 没有调用方，已删，抵消了新增的 dead）。
// 这条预算在接线落地时重取。
//
// 973 → 971 / 635 / 336（pig-runtime-adapter 切片 B）：.Manager 的治理
// 工关第一次有了生产调用方——NewTaskChannels / NewToolGateway / Admit /
// Execute / NewHostStatusDispatcher / NewBizToolCallLedger 从 test-only/dead
// 进入生产调用图（裁决服务在每次 Launch 时由 pigGateProvider 开出）。
// dead -4 是同一件事的另一面：NewTaskChannels、NewHostStatusDispatcher、
// NewBizToolCallLedger（原 dead）与 ToolGateProvider（原 dead 的接口名）
// 各退一格；NewToolGateway 从 test-only 挪进生产，所以 testOnly -1。
// ConsumePigEvents 仍是 test-only——消费循环属于装配根，生产侧的
// Launch 调用方还没点亮，这是切片 C 的活，不是欠债。
const (
	unreachableBudget    = 971
	deadSymbolBudget     = 635
	testOnlySymbolBudget = 336
)

// TestTheUnreachableSymbolCountNeverGrows is the gate decision 199 declined to
// build, and it is built here for one narrow reason.
//
// Decision 199 measured that this walk cannot see six things: reflection,
// go:linkname, cgo //export, struct-tag codecs, embedded-method promotion and
// build tags. A symbol reachable only through one of those looks dead, so a
// gate on "is this symbol dead" would be a gate that cries wolf on a real but
// invisible path — and a gate that cries wolf teaches its reader to skip it.
// That reasoning is still correct and nothing here contradicts it.
//
// What the same reasoning does not cover is a gate on **growth**, because
// growth has to be justified by somebody either way. A symbol added with no
// production caller is a decision, and the decision was being made silently:
// the report grew, nobody read it, and three decisions later a documented
// control was still test-only while a boot log said it was loaded. That is
// the specific harm, it cost one ADR's worth of false confidence, and the
// cheapest thing standing between it and a repeat is making the growth
// require a sentence.
//
// The gate is deliberately one-sided. Lowering the numbers is not a failure —
// the budget is the ceiling, and a tree that deletes its way under it needs
// the pin moved down to keep meaning anything. So the constants above are
// edited in the same commit that brings the number down, and the failure
// message says so.
func TestTheUnreachableSymbolCountNeverGrows(t *testing.T) {
	// The root is located by a sibling this repository is known to have, not
	// by probing for go.work: the first version of this test used go.work as
	// its marker and scripts/modulecheck's TestTheRepositoryHasNoGoWorkProbes
	// rejected it, correctly — a file that asks whether a workspace is wired
	// up is a file that will not build in one. The marker here is
	// ../domaincheck, the same one the tree-smoke test above uses, so the two
	// tests in this package agree on where the repository is without either of
	// them caring how it is built.
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "domaincheck")); err != nil {
		t.Skipf("not at the repository root: %v", err)
	}
	records, err := parseAll([]string{root})
	if err != nil {
		t.Fatalf("walking the shipped tree: %v", err)
	}
	res := analyse(records)

	if res.deadSymbols <= unreachableBudget &&
		res.deadOnlySymbols <= deadSymbolBudget &&
		res.testOnlySymbols <= testOnlySymbolBudget {
		return
	}
	t.Errorf("the tree now has %d unreachable symbols (%d dead, %d test-only), over the "+
		"ratchet of %d / %d / %d.\n"+
		"  Three ways out, and the first two are the point:\n"+
		"  1. the symbol is reachable and this walk cannot see it — say which of the six "+
		"invisible paths (reflection, go:linkname, cgo //export, struct-tag codecs, "+
		"embedded-method promotion, build tags) it uses, and add the fixture that proves it;\n"+
		"  2. the symbol is genuinely unreferenced — delete it, or say in "+
		"docs/opskeeper2-architecture.md why it is kept, with the same specificity the "+
		"decision log uses elsewhere;\n"+
		"  3. only then, if the growth is deliberate and recorded, raise the constants in "+
		"scripts/deadcode/ratchet_test.go in the same commit.\n"+
		"  Raising them silently is the one option that undoes this gate: the number only "+
		"means something while moving it costs a sentence.",
		res.deadSymbols, res.deadOnlySymbols, res.testOnlySymbols,
		unreachableBudget, deadSymbolBudget, testOnlySymbolBudget)
}
