// Package paperclip 是 Paperclip 的 OpsKeeper 集成插件（plugin-opskeeper-sync）
// 所期望的**只读**聚合接口的适配层。
//
// 定位原则（维护者明确给过）：Paperclip 管理对话与业务决策，OpsKeeper 执行业务；
// Paperclip 侧零代码侵入，只能以插件接入，所有为这个集成新增的代码都在 OpsKeeper
// 这边作为适配层。所以这里的契约以插件源码为准、一字不改：
// /tmp/paperclip-fork/packages/plugins/plugin-opskeeper-sync/src/client.ts。
//
// 为什么挂在 server/alert/paperclip 而不是 server/paperclip：
// scripts/domaincheck 把 server/<x>/... 整个折叠成域名 <x>。放在 server/paperclip
// 会凭空造出一个新域 "paperclip"，它 import service/alert 就是一条未登记的域边，
// 要么改 domaincheck 的 edges 表、要么绕闸——两者都是本切片禁止的。放在
// server/alert/paperclip 下它仍是 alert 域（与 server/mcp/middleware 同一先例），
// 对 service/alert 的 import 是域内调用，不改任何闸门，也仍然是一个只服务这个
// 集成的、独立的包与路由命名空间（/v1/paperclip/...）。
//
// 薄适配：全部调用既有 alert service（svc.IncidentService / InvestigationReader），
// 不改 biz/alert、service/alert 一行业务逻辑。
//
// 只读：本包只注册 GET。不提供任何会改 OpsKeeper 状态的操作。
//
// 两个端点（对外 URL = <origin>/api + 下列路径；插件的 opskeeperBaseUrl 配成
// <origin>/api/v1/paperclip 即可）：
//
//	GET /v1/paperclip/incidents?cursor=<可选>
//	    → {"incidents":[PaperclipIncident...],"nextCursor":"<string|null>"}
//	GET /v1/paperclip/incidents/{id}
//	    → PaperclipIncidentDetail（= PaperclipIncident + timeline + rca + evidence）
//
// 鉴权：Authorization: Bearer <OPSKEEPER_PAPERCLIP_TOKEN>，由 core/base/pkg/auth
// 的 paperclipServiceTokenPass 按精确路径放行并注入只读 viewer 身份；handler 内
// authorize 再核一次。token 未配置时通路整体关闭。
package paperclip
