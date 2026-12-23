package paperclip

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/alert"
)

// 路由。放在 /v1/paperclip/ 下：仓库现有 API 多在 /v1/... 下，插件的
// opskeeperBaseUrl 可配（实际配成 <origin>/api/v1/paperclip），前缀只需文档写清。
const (
	routeList   = "/v1/paperclip/incidents"
	routeDetail = "/v1/paperclip/incidents/{id}"
)

// defaultPageSize 与插件侧 MAX_INCIDENTS=100 对齐：一页给满即可一次同步全量镜像。
const defaultPageSize = 100

// maxPageSize 是单页上限。与 service 层 pageBounds 的硬上限 200 对齐，再大也拿不到。
const maxPageSize = 200

// PaperclipIncident 是插件契约里 OpsKeeperIncident 的逐字段对应。
// 字段名与类型以 client.ts 的 isIncident() 为准：id / title / severity / state /
// openedAt / opskeeperUrl / payloadHash 七个是**必填字符串**，缺一个整行被插件丢弃。
type PaperclipIncident struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Severity  string `json:"severity"`
	State     string `json:"state"`
	OpenedAt  string `json:"openedAt"`
	UpdatedAt string `json:"updatedAt,omitempty"`
	// ResolvedAt / Owner 明确输出 null 而不是省略：插件类型是 `resolvedAt?: string | null`，
	// null 是合法值；输出它让"没有值"在镜像里是显式的。
	ResolvedAt   *string `json:"resolvedAt"`
	Owner        *string `json:"owner"`
	OpskeeperURL string  `json:"opskeeperUrl"`
	PayloadHash  string  `json:"payloadHash"`
}

// PaperclipTimelineEntry 对应插件 OpsKeeperTimelineEntry。
type PaperclipTimelineEntry struct {
	ID         string `json:"id,omitempty"`
	OccurredAt string `json:"occurredAt"`
	Actor      string `json:"actor,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Message    string `json:"message"`
}

// PaperclipEvidence 对应插件 OpsKeeperEvidence。URL 是 OpsKeeper 控制台的深链。
type PaperclipEvidence struct {
	ID    string `json:"id,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Label string `json:"label"`
	URL   string `json:"url"`
}

// PaperclipRca 对应插件 OpsKeeperRca。
type PaperclipRca struct {
	Cause     string  `json:"cause,omitempty"`
	Narrative string  `json:"narrative,omitempty"`
	Author    *string `json:"author"`
	UpdatedAt string  `json:"updatedAt,omitempty"`
}

// PaperclipIncidentDetail 对应插件 OpsKeeperIncidentDetail：
// = PaperclipIncident + summary? + timeline（**必填数组**）+ rca? + evidence（**必填数组**）。
// client.ts 的 isIncidentDetail() 要求 timeline 与 evidence 是数组，所以永远不输出 null。
type PaperclipIncidentDetail struct {
	PaperclipIncident
	Summary  string                   `json:"summary,omitempty"`
	Timeline []PaperclipTimelineEntry `json:"timeline"`
	Rca      *PaperclipRca            `json:"rca"`
	Evidence []PaperclipEvidence      `json:"evidence"`
}

type listResponse struct {
	Incidents  []PaperclipIncident `json:"incidents"`
	NextCursor *string             `json:"nextCursor"`
}

// IncidentLister 是列表端点需要的、**按 id 键集翻页**的读口。
//
// 为什么不是直接用 svc.IncidentService.ListIncidents：那个是按页码（Limit/Offset）
// 的，而 repo 的排序是 last_fired_at DESC——新事件插入会排到最前面，把所有行往后
// 挤一位，从旧 offset 续翻就会**漏掉**刚好被挤过去的那一行。这正是本切片禁止用
// 页码做游标的原因。id 是自增主键、单调、不变、不复用，按 id 做键集翻页
// （"id < cursor 的前 N 行"）才能保证插入不漏不重。
//
// 现状：svc.IncidentService / bizalert.Repo / data/alert/store 都**没有**这个入口
// （grep AfterID/since_id/cursor 均无）。薄适配不许改 alert 域、也不许绕过 service
// 直接查表，所以这里只声明缝、不伪造实现，也**不**在 cmd/opskeeper/main.go 里挂载
// 半残路由。要让它上线，需要补一个按 id 的键集读口（repo 层 WHERE id < ? ORDER BY
// id DESC LIMIT ?，经 biz/alert 与 service/alert 透出），再在 main.go 的受保护组
// 里 paperclip.NewHandler(alertSvc, alertSvc, investigationRepo, Config{
// ConsoleOrigin: cfg.PublicURL, Token: os.Getenv("OPSKEEPER_PAPERCLIP_TOKEN")}).
// Register(protected)。
type IncidentLister interface {
	// ListIncidentsAfter 返回 id 严格小于 afterID 的事件，按 id DESC，最多 limit 条。
	// afterID == 0 表示从头（最大的 id）开始。
	ListIncidentsAfter(ctx context.Context, caller svc.Caller, afterID uint64, limit int) ([]*svc.Incident, error)
}

// Reader 是详情聚合共用的只读 service 面。全部是既有 service 方法。
type Reader interface {
	GetIncident(ctx context.Context, caller svc.Caller, id uint64) (*svc.Incident, error)
	ListIncidentEvents(ctx context.Context, caller svc.Caller, id uint64, limit int) ([]*svc.Event, error)
}

// InvestigationReader 与 server/alert.InvestigationReader 同形：nil = investigator 未启用。
type InvestigationReader interface {
	GetByIncident(ctx context.Context, incidentID uint64) (*alertmodel.InvestigationReport, error)
}

// Config 是 handler 的构造参数。
type Config struct {
	// ConsoleOrigin 是 OpsKeeper 控制台的对外 origin（scheme + host[:port]，无尾斜杠），
	// 用于拼 opskeeperUrl 与 evidence[].url：<origin>/alerts/incidents/<id>
	// （依据 web/src/App.tsx 的 path="/alerts/incidents/:id"）。
	//
	// **不用请求的 Host 头去拼**：Host 头是客户端可控的，拼出来的深链会被投毒。
	// 来源是 OPSKEEPER_PUBLIC_URL（core/floor/config cfg.PublicURL），
	// 仓库里"对外可达 base URL"的既有配置。为空时 deep link 无法生成——而
	// opskeeperUrl 是插件必填字符串且必须是合法 http(s) URL，缺了整行被丢弃，
	// 所以 handler 不注册（见 NewHandler）。
	ConsoleOrigin string
	// Token 是 OPSKEEPER_PAPERCLIP_TOKEN 的值。空 = 通路关闭。
	Token string
}

type Handler struct {
	lister         IncidentLister
	reader         Reader
	investigations InvestigationReader
	cfg            Config
}

// NewHandler 构造只读聚合 handler。
//
// 返回 nil 的三种情况（都是 fail-closed，而不是"注册了但半残"）：
//   - lister 或 reader 为 nil：没有数据源，端点无意义。
//   - cfg.ConsoleOrigin 为空或不是 http(s) 绝对 URL：没有它 opskeeperUrl 造不出来，
//     插件会把每一行都丢掉（client.ts 的 isIncident 还要求它是合法 URL），端点等于坏掉。
//   - cfg.Token 为空：通路关闭。middleware 与 handler 两处都会拒绝，这里再加一层。
//
// investigations 允许为 nil：那表示 investigator 未启用，详情里 rca 透传为 null。
func NewHandler(lister IncidentLister, reader Reader, investigations InvestigationReader, cfg Config) *Handler {
	if lister == nil || reader == nil {
		return nil
	}
	origin := strings.TrimRight(strings.TrimSpace(cfg.ConsoleOrigin), "/")
	if !isHTTPOrigin(origin) {
		return nil
	}
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil
	}
	return &Handler{
		lister:         lister,
		reader:         reader,
		investigations: investigations,
		cfg:            Config{ConsoleOrigin: origin, Token: token},
	}
}

// Register 只挂 GET。本包没有任何写路由——这是契约，TestReadOnlyRoutes 守着。
func (h *Handler) Register(r chi.Router) {
	r.Get(routeList, h.listIncidents)
	r.Get(routeDetail, h.getIncident)
}

func isHTTPOrigin(origin string) bool {
	return strings.HasPrefix(origin, "https://") || strings.HasPrefix(origin, "http://")
}

// ---------------------------------------------------------------------------
// 列表 + 游标
// ---------------------------------------------------------------------------

// cursor 是不透明游标的解码形态。编码：base64url("v1:<afterID>:<pageSize>")。
// 编码进版本号是为了以后换键时不至于把旧游标解成新语义。
// 把 pageSize 一起编进去，是为了"同一游标重复请求结果一致"——否则调用方换了
// limit 参数后同一游标会翻出不同页。
type cursor struct {
	afterID  uint64
	pageSize int
}

const cursorVersion = "v1"

func encodeCursor(c cursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%d:%d", cursorVersion, c.afterID, c.pageSize)))
}

// decodeCursor 解不出来的任何东西都返回错误——调用方回 400，**绝不**当成"从头开始"。
// 一个被当成"从头"的坏游标会让插件每轮重拉全量，而且是静默的。
func decodeCursor(raw string) (cursor, error) {
	if raw == "" {
		return cursor{}, nil
	}
	body, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return cursor{}, fmt.Errorf("%w: cursor: not base64url", errs.ErrInvalid)
	}
	parts := strings.Split(string(body), ":")
	if len(parts) != 3 || parts[0] != cursorVersion {
		return cursor{}, fmt.Errorf("%w: cursor: unsupported version or shape", errs.ErrInvalid)
	}
	afterID, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return cursor{}, fmt.Errorf("%w: cursor: after id", errs.ErrInvalid)
	}
	size, err := strconv.Atoi(parts[2])
	if err != nil || size <= 0 || size > maxPageSize {
		return cursor{}, fmt.Errorf("%w: cursor: page size", errs.ErrInvalid)
	}
	return cursor{afterID: afterID, pageSize: size}, nil
}

func (h *Handler) listIncidents(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.authorize(w, r)
	if !ok {
		return
	}
	cur, err := decodeCursor(strings.TrimSpace(r.URL.Query().Get("cursor")))
	if err != nil {
		writeErr(w, err)
		return
	}
	if cur.pageSize == 0 {
		cur.pageSize = defaultPageSize
	}
	// 多取一条用来判断"还有没有下一页"，避免多发一次 Count。
	rows, err := h.lister.ListIncidentsAfter(r.Context(), caller, cur.afterID, cur.pageSize+1)
	if err != nil {
		writeErr(w, err)
		return
	}
	var next *string
	if len(rows) > cur.pageSize {
		rows = rows[:cur.pageSize]
		enc := encodeCursor(cursor{afterID: rows[len(rows)-1].ID, pageSize: cur.pageSize})
		next = &enc
	}
	out := make([]PaperclipIncident, 0, len(rows))
	for _, row := range rows {
		out = append(out, h.toPaperclipIncident(row))
	}
	writeJSON(w, http.StatusOK, listResponse{Incidents: out, NextCursor: next})
}

// ---------------------------------------------------------------------------
// 详情：三个来源拼成一个响应
// ---------------------------------------------------------------------------

// getIncident 聚合：事件本体 + 时间线 + RCA（含 evidence）。
//
// **任一来源失败则整体 5xx，不降级**：一个缺了时间线的详情，对做决策的 Agent
// 比一个明确的错误更危险——它会基于不完整的事实做判断，而且不知道自己缺了什么。
// 唯一的例外是 investigator 未启用（h.investigations == nil）→ rca: null，这是
// 既有 GET /investigation 的 feature_disabled 语义，按它透传。
func (h *Handler) getIncident(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.authorize(w, r)
	if !ok {
		return
	}
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	incident, err := h.reader.GetIncident(r.Context(), caller, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	// limit=0 → service 层默认 200（与控制台一致）；插件自己也截 200。
	events, err := h.reader.ListIncidentEvents(r.Context(), caller, id, 0)
	if err != nil {
		writeErr(w, err)
		return
	}
	detail := PaperclipIncidentDetail{
		PaperclipIncident: h.toPaperclipIncident(incident),
		Summary:           incident.Summary,
		Timeline:          timelineFromEvents(events),
		Rca:               nil,
		Evidence:          []PaperclipEvidence{},
	}
	if h.investigations != nil {
		rep, err := h.investigations.GetByIncident(r.Context(), id)
		switch {
		case errors.Is(err, errs.ErrNotFound):
			// 尚未生成报告（既有语义 not_started）→ 没有 RCA，不算失败。
		case err != nil:
			writeErr(w, err)
			return
		default:
			detail.Rca, detail.Evidence = h.rcaFromReport(rep, id)
		}
	}
	writeJSON(w, http.StatusOK, detail)
}

// ---------------------------------------------------------------------------
// 字段映射
// ---------------------------------------------------------------------------

// toPaperclipIncident 把 service DTO 映射成插件契约。
//
//   - openedAt ← FiredAt（事件首次触发时间）
//   - state    ← Status（open/acknowledged/silenced/resolved；插件只要求非空字符串）
//   - severity ← Severity
//   - owner    ← nil：service 层 DTO 没有暴露 AcknowledgedBy/ResolvedBy（model 有，
//     但 svc.Incident 没投影出来，而薄适配不许改 alert 域）。契约允许 owner 为 null。
//   - opskeeperUrl ← <ConsoleOrigin>/alerts/incidents/<id>
//   - payloadHash  ← 见 payloadHash
func (h *Handler) toPaperclipIncident(in *svc.Incident) PaperclipIncident {
	return PaperclipIncident{
		ID:           strconv.FormatUint(in.ID, 10),
		Title:        incidentTitle(in),
		Severity:     in.Severity,
		State:        in.Status,
		OpenedAt:     formatTime(in.FiredAt),
		UpdatedAt:    formatTime(in.UpdatedAt),
		ResolvedAt:   formatTimePtr(in.ResolvedAt),
		Owner:        nil,
		OpskeeperURL: h.consoleURL(in.ID),
		PayloadHash:  payloadHash(in),
	}
}

// incidentTitle 与控制台 IncidentDetail.tsx 的 <h1> 同一约定：
// summary → rule_name → rule_key → "incident #<id>"。svc.Incident 没有 Title 字段
// （model.Incident 有，但 service 层没投影出来，薄适配不改 alert 域），
// 所以用控制台自己用的那一套，保证镜像里的标题与 OpsKeeper 页面一致。
// 插件要求 title 是非空字符串，所以最后一定兜到一个值。
func incidentTitle(in *svc.Incident) string {
	if s := strings.TrimSpace(in.Summary); s != "" {
		return s
	}
	if s := strings.TrimSpace(in.RuleName); s != "" {
		return s
	}
	if s := strings.TrimSpace(in.RuleKey); s != "" {
		return s
	}
	return "incident #" + strconv.FormatUint(in.ID, 10)
}

//	payloadHash 覆盖的字段（插件按它做 upsert：hash 相同就认为没变）：
//
//	ID, RuleKey, RuleName, Summary, Severity, Status, FiredAt, LastFiredAt,
//	UpdatedAt, AcknowledgedAt, ResolvedAt, EventCount, Value, Threshold
//
// 为什么是这些：它们是**业务内容**——任何一项变了，镜像里的这一行就应该刷新
// （状态迁移、严重级调整、摘要改写、再次触发、被 ack/resolve、事件计数增长）。
// title 是从 Summary / RuleName / RuleKey 派生的（见 incidentTitle），所以哈希
// 这三个源字段就覆盖了 title 的变化，不再单独哈希 title。
//
// 为什么**不含** opskeeperUrl：它依赖配置的 base URL，换一次配置所有行的 hash
// 都会变，镜像会把全部事件当"变了"重刷一遍——内容其实没变。
// 为什么**不含**每次读都可能变的东西（没有读时间戳、没有随机 id）：
// 那样 hash 永远不同，upsert 退化成全量重写，幂等失效。
//
// 算法与 hitl.CanonicalPayloadHash 等价（json.Marshal → 经 map 规范化 → SHA-256），
// 不直接复用它是因为它接收的是 HITL 域的 AgentTeamsPayload，从 alert 适配层
// import biz/hitl 会跨域。这里对固定 struct 直接 Marshal：Go 的 encoding/json 对
// struct 字段按声明顺序输出、对时间已格式化成字符串，所以序列化本身是规范的。
func payloadHash(in *svc.Incident) string {
	type hashBody struct {
		ID             uint64
		RuleKey        string
		RuleName       string
		Summary        string
		Severity       string
		Status         string
		FiredAt        string
		LastFiredAt    string
		UpdatedAt      string
		AcknowledgedAt *string
		ResolvedAt     *string
		EventCount     uint64
		Value          *float64
		Threshold      *float64
	}
	body := hashBody{
		ID:             in.ID,
		RuleKey:        in.RuleKey,
		RuleName:       in.RuleName,
		Summary:        in.Summary,
		Severity:       in.Severity,
		Status:         in.Status,
		FiredAt:        formatTime(in.FiredAt),
		LastFiredAt:    formatTime(in.LastFiredAt),
		UpdatedAt:      formatTime(in.UpdatedAt),
		AcknowledgedAt: formatTimePtr(in.AcknowledgedAt),
		ResolvedAt:     formatTimePtr(in.ResolvedAt),
		EventCount:     in.EventCount,
		Value:          in.Value,
		Threshold:      in.Threshold,
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		// hashBody 是纯值类型，Marshal 不会失败；真失败了返回空串会让插件把
		// 这行当"变了"（hash 与上次不同），是安全的失败方向。
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// timelineFromEvents 把 service 时间线（repo 是 created_at DESC，最新在前）
// 映射成插件条目。保留 repo 的顺序：插件按数组渲染，最新在前是既有控制台语义。
//   - occurredAt ← OccurredAt
//   - actor      ← ActorType（system/user）；OperatorUserID 有值时拼成 "<type>:<id>"
//   - kind       ← EventType
//   - message    ← Message；为空时退到 Title，再退到 StatusAfter——插件的 message
//     是必填字符串，不能输出空串让 UI 出一行空白。
func timelineFromEvents(events []*svc.Event) []PaperclipTimelineEntry {
	out := make([]PaperclipTimelineEntry, 0, len(events))
	for _, ev := range events {
		if ev == nil {
			continue
		}
		actor := ev.ActorType
		if ev.OperatorUserID != nil && *ev.OperatorUserID > 0 {
			actor = fmt.Sprintf("%s:%d", ev.ActorType, *ev.OperatorUserID)
		}
		msg := strings.TrimSpace(ev.Message)
		if msg == "" {
			msg = ev.Title
		}
		if msg == "" {
			msg = ev.StatusAfter
		}
		out = append(out, PaperclipTimelineEntry{
			ID:         strconv.FormatUint(ev.ID, 10),
			OccurredAt: formatTime(ev.OccurredAt),
			Actor:      actor,
			Kind:       ev.EventType,
			Message:    msg,
		})
	}
	return out
}

// rcaFromReport 把 RCA 报告拆成插件的 rca + evidence。
//   - cause      ← RootCause（一句话结论）
//   - narrative  ← FindingsMD（长文）
//   - author     ← nil：报告没有"作者"字段（是模型生成的）；契约允许 null
//   - updatedAt  ← 报告 UpdatedAt
//   - evidence[] ← EvidenceJSON（写入方 biz/alert/investigator/report_extractor.go，
//     条目形如 {step, domain, tool, summary, commit, repo, file_path, ...}）
//     kind  ← tool（没有则 "tool_call"）
//     label ← summary（没有则 tool，再退到 "evidence"）
//     url   ← <ConsoleOrigin>/alerts/incidents/<id>（控制台里能下钻的位置）
//   - evidence 为空 → []，不是 null（插件 isIncidentDetail 要求是数组）
func (h *Handler) rcaFromReport(rep *alertmodel.InvestigationReport, incidentID uint64) (*PaperclipRca, []PaperclipEvidence) {
	rca := &PaperclipRca{
		Cause:     rep.RootCause,
		Narrative: rep.FindingsMD,
		Author:    nil,
		UpdatedAt: formatTime(rep.UpdatedAt),
	}
	var raw []map[string]any
	if s := strings.TrimSpace(rep.EvidenceJSON); s != "" {
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			raw = nil
		}
	}
	link := h.consoleURL(incidentID)
	evidence := make([]PaperclipEvidence, 0, len(raw))
	for i, item := range raw {
		tool, _ := item["tool"].(string)
		summary, _ := item["summary"].(string)
		kind := tool
		if kind == "" {
			kind = "tool_call"
		}
		label := summary
		if label == "" {
			label = tool
		}
		if label == "" {
			label = "evidence"
		}
		ev := PaperclipEvidence{Kind: kind, Label: label, URL: link}
		if id, ok := item["id"].(string); ok && id != "" {
			ev.ID = id
		} else if step, ok := item["step"]; ok {
			ev.ID = fmt.Sprintf("step:%v", step)
		} else {
			ev.ID = strconv.Itoa(i + 1)
		}
		evidence = append(evidence, ev)
	}
	return rca, evidence
}

// consoleURL 生成控制台深链：<ConsoleOrigin>/alerts/incidents/<id>。
func (h *Handler) consoleURL(id uint64) string {
	return h.cfg.ConsoleOrigin + "/alerts/incidents/" + strconv.FormatUint(id, 10)
}

// ---------------------------------------------------------------------------
// 鉴权
// ---------------------------------------------------------------------------

// authorize 是 handler 内的二次校验，不单靠 middleware。
//
// 照 server/hitl 的 requireAdminOrWalkerToken 形状：接受 (a) 本通路的静态 token
// （恒定时间比较），或 (b) JWT admin（既有控制台身份，本来就能读事件）。
// 两者都不满足 → 401/403。middleware 已经把 token 请求的身份注入成只读 viewer，
// 但 middleware 只按路径放行；这里再核一次 bearer 本身，是为了让"拿着 viewer JWT
// 的普通用户"进不来——镜像端点是给集成用的，不是又一个事件列表页。
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) (svc.Caller, bool) {
	if h.tokenMatches(r) {
		// 与 middleware 注入的身份一致：只读 viewer。
		return svc.Caller{UserID: 0, Role: tenantctx.RoleViewer}, true
	}
	if _, ok := tenantctx.From(r.Context()); !ok {
		writeErr(w, errs.ErrUnauthorized)
		return svc.Caller{}, false
	}
	if !requireAdmin(w, r) {
		return svc.Caller{}, false
	}
	t, _ := tenantctx.From(r.Context())
	return svc.Caller{UserID: t.UserID, Role: t.Role}, true
}

// tokenMatches 做 bearer 与 token 的恒定时间比较；token 为空恒 false。
// 与 core/base/pkg/auth 的 walkerServiceTokenPass 同一做法（subtle.ConstantTimeCompare）。
func (h *Handler) tokenMatches(r *http.Request) bool {
	token := strings.TrimSpace(h.cfg.Token)
	if token == "" {
		return false
	}
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, prefix) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(auth, prefix)), []byte(token)) == 1
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func formatTimePtr(t *time.Time) *string {
	if t == nil || t.IsZero() {
		return nil
	}
	s := formatTime(*t)
	return &s
}

func parseID(r *http.Request) (uint64, error) {
	raw := chi.URLParam(r, "id")
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("%w: id must be a positive integer", errs.ErrInvalid)
	}
	return id, nil
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, errs.ErrUnauthorized):
		code = http.StatusUnauthorized
	case errors.Is(err, errs.ErrForbidden):
		code = http.StatusForbidden
	case errors.Is(err, errs.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, errs.ErrNotWiredYet):
		code = http.StatusNotImplemented
	case errors.Is(err, errs.ErrInvalid):
		code = http.StatusBadRequest
	}
	writeJSON(w, code, map[string]string{"error": err.Error(), "code": slugFor(code)})
}

func slugFor(code int) string {
	switch code {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not-found"
	case http.StatusNotImplemented:
		return "not-wired-yet"
	case http.StatusBadRequest:
		return "invalid-argument"
	default:
		return "internal"
	}
}

// requireAdmin 与 server/alert 的同名函数同语义：caller 存在且 Role == admin。
func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	t, ok := tenantctx.From(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return false
	}
	if t.Role != tenantctx.RoleAdmin {
		writeErr(w, errs.ErrForbidden)
		return false
	}
	return true
}
