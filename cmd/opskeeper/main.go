// Command opskeeper is the cloud-side manager binary. It composes the iam
// and manager bounded contexts, exposes the public HTTP API, the
// Prometheus /metrics endpoint, and the manager-side service-end SDK
// that dials the upstream github.com/singchia/frontier broker.
//
// Edge tunnel ingress is not terminated here: the upstream frontier
// container terminates geminio for us. The manager opens a long-lived
// service-end connection up to that frontier and registers (a) lifecycle
// callbacks (GetEdgeID, EdgeOnline, EdgeOffline) for edge handshake and
// (b) reverse-call handlers for register_edge / heartbeat /
// push_host_metrics. Manager-initiated calls back to specific edges
// (e.g. aiops tools) go through the same SDK via frontierbound.Client.Call.
package main

import (
	"context"
	"crypto/hmac"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	aiopstools "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/recovery"
	"io"
	"log/slog"
	"net/http"
	neturl "net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
	"golang.org/x/sync/errgroup"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/auth"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/authzmw"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/dbx"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/leader"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/llm"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/probes"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/runner"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/secretbox"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/shutdown"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/workspace"
	wsfanout "github.com/vincent-wuhan/opskeeper/core/base/pkg/wsfanout"
	"github.com/vincent-wuhan/opskeeper/core/domains/llmpig"
	"github.com/vincent-wuhan/opskeeper/core/floor/config"
	"github.com/vincent-wuhan/opskeeper/core/floor/httpserver"
	"github.com/vincent-wuhan/opskeeper/core/floor/logger"

	redis "github.com/redis/go-redis/v9"
	harnessrunner "github.com/vincent-wuhan/opskeeper/core/harness/runner"

	"encoding/json"
	"strconv"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/embedding"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/miniredisx"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/qdrantx"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tracing"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/vecstore"

	pkglogquery "github.com/vincent-wuhan/opskeeper/core/base/pkg/logquery"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/notify"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/promauth"
	pkgpromquery "github.com/vincent-wuhan/opskeeper/core/base/pkg/promquery"
	pkgpromwrite "github.com/vincent-wuhan/opskeeper/core/base/pkg/promwrite"
	pkgtracequery "github.com/vincent-wuhan/opskeeper/core/base/pkg/tracequery"
	"github.com/vincent-wuhan/opskeeper/core/floor/prom"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	iambizauthz "github.com/vincent-wuhan/opskeeper/core/manager/iam/biz/authz"
	iambizmembership "github.com/vincent-wuhan/opskeeper/core/manager/iam/biz/membership"
	iambizorg "github.com/vincent-wuhan/opskeeper/core/manager/iam/biz/org"
	iambizuser "github.com/vincent-wuhan/opskeeper/core/manager/iam/biz/user"
	iamdatamembership "github.com/vincent-wuhan/opskeeper/core/manager/iam/data/membership/store"
	iamdataorg "github.com/vincent-wuhan/opskeeper/core/manager/iam/data/org/store"
	iamdatauser "github.com/vincent-wuhan/opskeeper/core/manager/iam/data/user/sqlite"
	iammodel "github.com/vincent-wuhan/opskeeper/core/manager/iam/model"
	iamserver "github.com/vincent-wuhan/opskeeper/core/manager/iam/server"
	iamservice "github.com/vincent-wuhan/opskeeper/core/manager/iam/service"
	"github.com/vincent-wuhan/opskeeper/core/ports"

	managerbizmetric "github.com/vincent-wuhan/opskeeper/core/domains/biz/metric"
	managerbizpromwrite "github.com/vincent-wuhan/opskeeper/core/domains/biz/promwrite"
	managermetricdata "github.com/vincent-wuhan/opskeeper/core/domains/data/metric/store"
	managerbizdemo "github.com/vincent-wuhan/opskeeper/core/manager/biz/demo"
	managerbizdevice "github.com/vincent-wuhan/opskeeper/core/manager/biz/device"
	managerbizedge "github.com/vincent-wuhan/opskeeper/core/manager/biz/edge"
	changeeventbiz "github.com/vincent-wuhan/opskeeper/core/manager/biz/edge/changeevent"
	bizruntimemgmt "github.com/vincent-wuhan/opskeeper/core/manager/biz/runtimemgmt"
	managerbiztopology "github.com/vincent-wuhan/opskeeper/core/manager/biz/topology"
	manageralertdata "github.com/vincent-wuhan/opskeeper/core/manager/data/alert/store"
	managerdemodata "github.com/vincent-wuhan/opskeeper/core/manager/data/demo"
	managerdevicedata "github.com/vincent-wuhan/opskeeper/core/manager/data/device/store"
	manageredgedata "github.com/vincent-wuhan/opskeeper/core/manager/data/edge/store"
	managertopologydata "github.com/vincent-wuhan/opskeeper/core/manager/data/topology/store"
	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	managermodelalert "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigagent"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigcoding"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"

	managerbizaiops "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops"
	aiopsagent "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/agent"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/agentkernel"
	aiopschatprompt "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/chatprompt"
	aiopschatruntime "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/chatruntime"
	aiopsdatasource "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/datasource"
	notifybiz "github.com/vincent-wuhan/opskeeper/core/manager/biz/notify"
	"github.com/vincent-wuhan/opskeeper/core/manager/middleware/pluginhost"

	mcpclient "github.com/vincent-wuhan/opskeeper/core/base/pkg/mcpclient"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/promptguard"
	managerbizgrafana "github.com/vincent-wuhan/opskeeper/core/domains/biz/grafana"
	managerbizmonitor "github.com/vincent-wuhan/opskeeper/core/domains/biz/monitor"
	managerbiznodeagent "github.com/vincent-wuhan/opskeeper/core/domains/biz/nodeagent"
	managerbiznodefleet "github.com/vincent-wuhan/opskeeper/core/domains/biz/nodefleet"
	managerbizsecret "github.com/vincent-wuhan/opskeeper/core/domains/biz/secret"
	managerbizsetting "github.com/vincent-wuhan/opskeeper/core/domains/biz/setting"
	managermonitordata "github.com/vincent-wuhan/opskeeper/core/domains/data/monitor/store"
	managersecretdata "github.com/vincent-wuhan/opskeeper/core/domains/data/secret/store"
	managersettingdata "github.com/vincent-wuhan/opskeeper/core/domains/data/setting/store"
	settingmodel "github.com/vincent-wuhan/opskeeper/core/domains/model/setting"
	aiopsdumpsink "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/dumpsink"
	aiopsinvestigator "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/investigator"
	managerbizaiopsmentions "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/mentions"
	aiopstoolsbase "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/basetool"
	aiopstoolsdec "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/decorators"
	aiopshost "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/host"
	aiopstoolscore "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/toolcore"
	managerbizalert "github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	investigator "github.com/vincent-wuhan/opskeeper/core/manager/biz/alert/investigator"
	managerbizapproval "github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	managerbizchatdiagnose "github.com/vincent-wuhan/opskeeper/core/manager/biz/chatdiagnose"
	managerbizhitl "github.com/vincent-wuhan/opskeeper/core/manager/biz/hitl"
	managerbizimbridge "github.com/vincent-wuhan/opskeeper/core/manager/biz/imbridge"
	managerbizimbridgefeishu "github.com/vincent-wuhan/opskeeper/core/manager/biz/imbridge/provider/feishu"
	managerbizimbridgeslack "github.com/vincent-wuhan/opskeeper/core/manager/biz/imbridge/provider/slack"
	managerbizimbridgetelegram "github.com/vincent-wuhan/opskeeper/core/manager/biz/imbridge/provider/telegram"
	managerbizknowledge "github.com/vincent-wuhan/opskeeper/core/manager/biz/knowledge"
	managerbizloop "github.com/vincent-wuhan/opskeeper/core/manager/biz/loop"
	managerbizloopcontractloader "github.com/vincent-wuhan/opskeeper/core/manager/biz/loop/contractloader"
	managerbizloopgitsink "github.com/vincent-wuhan/opskeeper/core/manager/biz/loop/gitsink"
	managerbizloopinvestigatorreal "github.com/vincent-wuhan/opskeeper/core/manager/biz/loop/investigatorreal"
	managerbizmarketplace "github.com/vincent-wuhan/opskeeper/core/manager/biz/marketplace"
	managerbizmcp "github.com/vincent-wuhan/opskeeper/core/manager/biz/mcp"
	managerbizpluginimport "github.com/vincent-wuhan/opskeeper/core/manager/biz/pluginimport"
	managerbizskill "github.com/vincent-wuhan/opskeeper/core/manager/biz/skill"
	managerwebshellbiz "github.com/vincent-wuhan/opskeeper/core/manager/biz/webshell"
	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	managerapprovaldata "github.com/vincent-wuhan/opskeeper/core/manager/data/approval/store"
	managerdatachatdiagnosestore "github.com/vincent-wuhan/opskeeper/core/manager/data/chatdiagnose/store"
	managerdatahitlstore "github.com/vincent-wuhan/opskeeper/core/manager/data/hitl/store"
	managerimbridgedata "github.com/vincent-wuhan/opskeeper/core/manager/data/imbridge/store"
	managerknowledgedata "github.com/vincent-wuhan/opskeeper/core/manager/data/knowledge/store"
	managerdataloopstore "github.com/vincent-wuhan/opskeeper/core/manager/data/loop/store"
	managermarketplacedata "github.com/vincent-wuhan/opskeeper/core/manager/data/marketplace/store"
	managermcpdata "github.com/vincent-wuhan/opskeeper/core/manager/data/mcp/store"
	managerwebshelldata "github.com/vincent-wuhan/opskeeper/core/manager/data/webshell/store"
	middlewareregistry "github.com/vincent-wuhan/opskeeper/core/manager/middleware/registry"
	"github.com/vincent-wuhan/opskeeper/core/manager/middleware/toolset"
	hitlmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/hitl"
	wsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/webshell"
	managerserverimbridge "github.com/vincent-wuhan/opskeeper/core/manager/server/imbridge"
	managerserverknowledge "github.com/vincent-wuhan/opskeeper/core/manager/server/knowledge"
	mcpauth "github.com/vincent-wuhan/opskeeper/core/manager/server/mcp/middleware"
	managerwebshellserver "github.com/vincent-wuhan/opskeeper/core/manager/server/webshell"

	managerbizaudit "github.com/vincent-wuhan/opskeeper/core/domains/biz/audit"
	managerbizflow "github.com/vincent-wuhan/opskeeper/core/domains/biz/flow"
	managerbizscheduler "github.com/vincent-wuhan/opskeeper/core/domains/biz/scheduler"
	incidentcontrol "github.com/vincent-wuhan/opskeeper/core/domains/control/incident"
	repairpreviewcontrol "github.com/vincent-wuhan/opskeeper/core/domains/control/repairpreview"
	manageraudtdata "github.com/vincent-wuhan/opskeeper/core/domains/data/audit/store"
	managerflowdata "github.com/vincent-wuhan/opskeeper/core/domains/data/flow/store"
	managerserveraudit "github.com/vincent-wuhan/opskeeper/core/domains/server/audit"
	managerservercluster "github.com/vincent-wuhan/opskeeper/core/domains/server/cluster"
	managerserveredgeauth "github.com/vincent-wuhan/opskeeper/core/domains/server/edgeauth"
	managerserverflow "github.com/vincent-wuhan/opskeeper/core/domains/server/flow"
	managerserverincident "github.com/vincent-wuhan/opskeeper/core/domains/server/incident"
	managerserverintegration "github.com/vincent-wuhan/opskeeper/core/domains/server/integration"
	"github.com/vincent-wuhan/opskeeper/core/domains/server/llmgw"
	managerserverlogs "github.com/vincent-wuhan/opskeeper/core/domains/server/logs"
	managerservermetric "github.com/vincent-wuhan/opskeeper/core/domains/server/metric"
	managermiddleware "github.com/vincent-wuhan/opskeeper/core/domains/server/middleware"
	managerservermonitor "github.com/vincent-wuhan/opskeeper/core/domains/server/monitor"
	managerservernodeagent "github.com/vincent-wuhan/opskeeper/core/domains/server/nodeagent"
	managerserverprom "github.com/vincent-wuhan/opskeeper/core/domains/server/prometheus"
	managerserversecret "github.com/vincent-wuhan/opskeeper/core/domains/server/secret"
	managerserversetting "github.com/vincent-wuhan/opskeeper/core/domains/server/setting"
	managerserversystemupgrade "github.com/vincent-wuhan/opskeeper/core/domains/server/systemupgrade"
	managerservertraces "github.com/vincent-wuhan/opskeeper/core/domains/server/traces"
	managerserverversion "github.com/vincent-wuhan/opskeeper/core/domains/server/version"
	internalagentteams "github.com/vincent-wuhan/opskeeper/core/manager/agentteams"
	agentteamsstate "github.com/vincent-wuhan/opskeeper/core/manager/biz/agentteams/state"
	managerbizreport "github.com/vincent-wuhan/opskeeper/core/manager/biz/report"
	pigruntimedata "github.com/vincent-wuhan/opskeeper/core/manager/data/pigruntime"
	managerreportdata "github.com/vincent-wuhan/opskeeper/core/manager/data/report/store"
	runtimemgmtstore "github.com/vincent-wuhan/opskeeper/core/manager/data/runtimemgmt/store"
	internaldataguard "github.com/vincent-wuhan/opskeeper/core/manager/dataguard"
	internaldataguardheuristic "github.com/vincent-wuhan/opskeeper/core/manager/dataguard/heuristic"
	internaldataguardlabel "github.com/vincent-wuhan/opskeeper/core/manager/dataguard/label"
	internaldataguardstore "github.com/vincent-wuhan/opskeeper/core/manager/dataguard/store"
	managerserveragentteams "github.com/vincent-wuhan/opskeeper/core/manager/server/agentteams"
	managerserveraiops "github.com/vincent-wuhan/opskeeper/core/manager/server/aiops"
	managerserveralert "github.com/vincent-wuhan/opskeeper/core/manager/server/alert"
	"github.com/vincent-wuhan/opskeeper/core/manager/server/alert/paperclip"
	managerserverapproval "github.com/vincent-wuhan/opskeeper/core/manager/server/approval"
	managerserverchatdiagnose "github.com/vincent-wuhan/opskeeper/core/manager/server/chatdiagnose"
	managerserverdataguard "github.com/vincent-wuhan/opskeeper/core/manager/server/dataguard"
	managerserverdemo "github.com/vincent-wuhan/opskeeper/core/manager/server/demo"
	managerserverdevice "github.com/vincent-wuhan/opskeeper/core/manager/server/device"
	managerserveredge "github.com/vincent-wuhan/opskeeper/core/manager/server/edge"
	managerserverhitl "github.com/vincent-wuhan/opskeeper/core/manager/server/hitl"
	managerserverloop "github.com/vincent-wuhan/opskeeper/core/manager/server/loop"
	managerservermarketplace "github.com/vincent-wuhan/opskeeper/core/manager/server/marketplace"
	managerservermcp "github.com/vincent-wuhan/opskeeper/core/manager/server/mcp"
	managerserverreport "github.com/vincent-wuhan/opskeeper/core/manager/server/report"
	managerserverruntimemgmt "github.com/vincent-wuhan/opskeeper/core/manager/server/runtimemgmt"
	managerserverskill "github.com/vincent-wuhan/opskeeper/core/manager/server/skill"
	managerserversystemhealth "github.com/vincent-wuhan/opskeeper/core/manager/server/systemhealth"
	managerservertopology "github.com/vincent-wuhan/opskeeper/core/manager/server/topology"

	managerserverplugin "github.com/vincent-wuhan/opskeeper/core/domains/server/plugin"
	managersvcmetric "github.com/vincent-wuhan/opskeeper/core/domains/service/metric"
	managersvcplugin "github.com/vincent-wuhan/opskeeper/core/domains/service/plugin"
	managersvcprom "github.com/vincent-wuhan/opskeeper/core/domains/service/prometheus"
	managersvcsystemupgrade "github.com/vincent-wuhan/opskeeper/core/domains/service/systemupgrade"
	managersvcaiops "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
	managersvcalert "github.com/vincent-wuhan/opskeeper/core/manager/service/alert"
	managersvcdemo "github.com/vincent-wuhan/opskeeper/core/manager/service/demo"
	managersvcedge "github.com/vincent-wuhan/opskeeper/core/manager/service/edge"
	managersvcfb "github.com/vincent-wuhan/opskeeper/core/manager/service/frontierbound"
	managersvcsystemhealth "github.com/vincent-wuhan/opskeeper/core/manager/service/systemhealth"

	// Builtin skill init() blocks register Executors with the shared
	// core/floor/skill registry. Both manager (metadata) and edge
	// (dispatcher) need this import to populate the registry.
	skillcore "github.com/vincent-wuhan/opskeeper/core/floor/skill"
	skillbuiltin "github.com/vincent-wuhan/opskeeper/core/floor/skill/builtin"
)

// version is overwritten at build time via -ldflags.
var version = "dev"

// managerMigrators is the manager's schema, in startup order.
//
// It is a named function rather than a literal at the call site because the
// list is a thing with a property, and a literal at the call site cannot be
// tested for that property: **every boot replays every migrator**, because
// there is no version ledger in front of them, so the only guarantee a
// deployment has is that each migrator is idempotent. Two of them were not,
// and both failures shared a shape — a step that is a no-op on an empty
// database and an error on the second boot:
//
//   - metric store's dedupeRaw returns early while the table does not exist,
//     so the DELETE that MySQL rejects (1093) is only reached on boot #2.
//   - repair preview's MySQL schema list carried two bare CREATE INDEX
//     statements, so boot #2 died with 1061 Duplicate key name.
//
// Neither was visible to CI, which creates a fresh database on every run and
// therefore only ever performs boot #1. `make mysql-migration-check` replays
// this whole list twice against a real MySQL, which is the test both of them
// needed and the one that will hold the next migrator honest.
func managerMigrators() []dbx.Migrator {
	return []dbx.Migrator{
		iamdatauser.Migrate,
		iamdataorg.Migrate,
		iamdatamembership.Migrate,
		manageralertdata.Migrate,
		managerdemodata.Migrate,
		managerdevicedata.Migrate,
		manageredgedata.Migrate,
		managertopologydata.Migrate,
		managermetricdata.Migrate,
		manageraiopsdata.Migrate,
		managerbizskill.Migrate,
		managersettingdata.Migrate,
		managermarketplacedata.Migrate,
		managersecretdata.Migrate,
		managermcpdata.Migrate,
		managerapprovaldata.Migrate,
		managermonitordata.Migrate,
		managerdatahitlstore.Migrate,
		managerwebshelldata.Migrate,
		manageraudtdata.Migrate,
		managerreportdata.Migrate,
		managerflowdata.Migrate,
		incidentcontrol.Migrate,
		repairpreviewcontrol.Migrate,
		// 运行时注册表（runtime-management-gap §1.1）：全新表
		// runtimemgmt_runtimes，纯增量。
		runtimemgmtstore.Migrate,
		// 任务生命周期八表（runtime-management-gap §2.2+§2.3，ADR
		// ADR D-1）：runtimemgmt_tasks/_claims/_leases/
		// _checkpoints/_attempt_records/_task_results/
		// _admission_decisions/_idempotency_contracts，纯增量。
		runtimemgmtstore.MigrateTaskTables,
		// PiG 治理工具调用表（pig-runtime-adapter 3.3）：
		// runtimemgmt_pig_tool_calls，网关裁决证据行，纯增量。
		pigruntimedata.MigrateToolCallTable,
		// PiG 运行时事件流（pig-runtime-adapter 6.2）：
		// runtimemgmt_pig_events，append-only，一行一条归一事件，纯增量。
		pigruntimedata.MigrateRuntimeEventTable,
	}
}

func main() {
	fmt.Fprintf(os.Stderr, "opskeeper %s starting\n", version)

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config load: %v\n", err)
		os.Exit(1)
	}

	log := logger.WithService(logger.New(slog.LevelInfo), "opskeeper")
	log.Info("configuration loaded",
		slog.String("http_addr", cfg.HTTPAddr),
		slog.String("metrics_addr", cfg.MetricsAddr),
		slog.String("frontier_addr", cfg.FrontierClient.Addr),
		slog.String("frontier_service_name", cfg.FrontierClient.ServiceName),
		slog.String("db_dialect", cfg.DB.Dialect),
		slog.String("version", version),
	)

	// Parent context cancelled on SIGINT/SIGTERM.
	rootCtx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Initialise OpenTelemetry tracing. The Tempo OTLP HTTP receiver
	// lives at tempo:4318 inside the docker network; spanmetrics
	// generator on Tempo derives traces_spanmetrics_*_total which the
	// trace_latency / trace_error_rate evaluators
	// query. Without this Init() those evaluators read empty matrices.
	// Endpoint is overridable via OPSKEEPER_OTEL_ENDPOINT (empty disables).
	otelEndpoint := os.Getenv("OPSKEEPER_OTEL_ENDPOINT")
	if otelEndpoint == "" {
		otelEndpoint = "tempo:4318"
	}
	otelShutdown, err := tracing.Init(rootCtx, tracing.Config{
		ServiceName:   "opskeeper-manager",
		Endpoint:      otelEndpoint,
		Insecure:      true,
		SamplingRatio: 1.0,
	})
	if err != nil {
		log.Warn("tracing: init failed (continuing without OTel)", slog.Any("err", err))
	}
	defer func() {
		shutCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = otelShutdown(shutCtx)
	}()

	// Open the configured DB backend (SQLite by default, MySQL/PostgreSQL
	// opt-in) and
	// run AutoMigrate-based schema management. Each data package exposes a
	// Migrate(db) function and is composed in startup order below.
	db, err := dbx.Open(cfg.DB, log)
	if err != nil {
		log.Error("open db", slog.Any("err", err))
		os.Exit(1)
	}
	if err := dbx.RunMigrations(db, log, managerMigrators()...); err != nil {
		log.Error("run migrations", slog.Any("err", err))
		os.Exit(1)
	}
	// PiG 运行时装装（pig-runtime-adapter 2.2）：默认零环境变量即
	// no-op；显式启用但工件缺失/摘要漂移是启动错误（fail closed）。
	//
	// 装配点在这里而不是迁移之后：切片 B 起，PiG 的治理网关需要审计链
	// 端口（auditUC），而审计链在下面才建出来。网关没有审计面与静默
	// 放行不可区分，所以装配必须等它就位。
	sqlDB, errDB := db.DB()

	// Platform-base-ha: Redis client (used by leader.Manager and any
	// future redislock-using subsystem). When cfg.Redis.Addr is empty
	// we still construct a client that points at a localhost default —
	// the wiring site below (cfg.Leader.Enabled) decides whether
	// leader election is actually started. Operators who want the
	// historical single-replica behaviour with no Redis dependency at
	// all must set OPSKEEPER_LEADER_ENABLED=false (and the embedded
	// compose already does so).
	// Embedded mode (OPSKEEPER_EMBEDDED=true): Redis runs inside this
	// process on a free loopback port, so no container is needed. It
	// speaks real TCP, so the client below is unchanged — only Addr.
	redisAddr := cfg.Redis.Addr
	if cfg.Redis.Embedded {
		mr, err := miniredisx.Start()
		if err != nil {
			log.Error("embedded redis", slog.Any("err", err))
			os.Exit(1)
		}
		defer mr.Close()
		redisAddr = mr.Addr()
		log.Info("embedded redis enabled", slog.String("addr", redisAddr))
	}

	redisCli := redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		Password:     cfg.Redis.Password,
		DB:           cfg.Redis.DB,
		DialTimeout:  cfg.Redis.Pool.DialTimeout,
		PoolSize:     cfg.Redis.Pool.MaxActive,
		MinIdleConns: cfg.Redis.Pool.MaxIdle,
	})

	// WebSocket / 流式会话跨副本 fan-out（spec: openspec/changes/websocket-fanout）。
	// 复用 platform-base-ha 已有的 Redis 客户端；PodID 与 leader.Manager 同源。
	// 内嵌模式是单副本，没有第二个实例需要广播，因此跳过订阅。
	wsfanoutMetrics := wsfanout.NewMetrics(prometheus.NewRegistry())
	wsfanoutWiring := wsfanout.NewWiring(redisCli, wsfanout.NewPodID(os.Getenv(wsfanout.EnvInstanceIDOverride)), wsfanoutMetrics, log.With(slog.String("comp", "wsfanout")))
	if !cfg.Redis.Embedded {
		go wsfanoutWiring.Control().SubscribeLoop(rootCtx)
	}
	// Best-effort ping so misconfiguration surfaces in boot logs. We
	// don't fail boot — leader election itself will retry on every
	// electLoop tick. Done synchronously so the operator sees the
	// error before the manager starts accepting traffic.
	pingCtx, pingCancel := context.WithTimeout(rootCtx, cfg.Redis.Pool.DialTimeout)
	if err := redisCli.Ping(pingCtx).Err(); err != nil && cfg.Leader.Enabled {
		log.Warn("redis ping failed at boot; leader election will retry", slog.Any("err", err))
	}
	pingCancel()
	defer redisCli.Close()

	// Platform-base-ha: leader.Manager is the per-role leader elector.
	// Constructed unconditionally; Run() is only called when
	// cfg.Leader.Enabled is true (the escape hatch for unit tests and
	// the embedded compose where Redis isn't available). 4 of the 5
	// leader-only roles (flow / report / harness / upgrade) are
	// registered later, after their owning types are constructed;
	// migrate:runner is intentionally skipped — it runs once at
	// boot in dbx.RunMigrations and is serialised via MySQL
	// GET_LOCK rather than Redis (see core/manager/migrator/runner.go).
	var leaderMgr *leader.Manager
	if cfg.Leader.Enabled {
		opts := []leader.Option{
			leader.WithTTL(cfg.Leader.TTL),
			leader.WithRenewInterval(cfg.Leader.RenewInterval),
		}
		if cfg.Leader.StartTimeout > 0 {
			opts = append(opts, leader.WithStartTimeout(cfg.Leader.StartTimeout))
		}
		if cfg.Leader.InstanceID != "" {
			opts = append(opts, leader.WithInstanceID(cfg.Leader.InstanceID))
		}
		leaderMgr = leader.NewManager(redisCli, opts...)
		defer leaderMgr.Close()
	} else {
		log.Info("leader election disabled (OPSKEEPER_LEADER_ENABLED=false); single-replica path active")
		// Single-replica: the harness gating flag is implicitly active
		// because the dispatch HTTP handler only checks IsActive();
		// activate it so on-demand case runs work.
		harnessrunner.Activate()
	}

	// Platform-base-ha probes: /healthz stays trivial (process alive);
	// /readyz gains parallel DB + Redis + workers checks.
	startedAt := time.Now()
	probeCheckers := []probes.Checker{
		probes.DBChecker(db),
		probes.RedisChecker(redisCli),
	}
	if leaderMgr != nil {
		probeCheckers = append(probeCheckers, probes.WorkersChecker(leaderMgr))
	}
	// AgentTeams Controller is the upstream for plugin sync + MCP dispatch.
	// If it is unreachable, K8s should remove this pod from the service
	// mesh instead of routing MCP calls to a manager that will only
	// return "controller discovery failed". Single-replica deployments
	// without a Controller (env URL empty) gracefully skip this check.
	if v := os.Getenv("AGENTTEAMS_CONTROLLER_URL"); v != "" {
		probeCheckers = append(probeCheckers, probes.AgentTeamsControllerChecker(v, os.Getenv("AGENTTEAMS_CONTROLLER_BEARER")))
	}
	probesReg := probes.NewProbes(probeCheckers...)

	if errDB != nil {
		log.Warn("gorm.DB() failed; DB pool metrics and health ping will be unavailable", slog.Any("err", errDB))
	}

	var (
		reportScheduler  *managerbizreport.Scheduler
		flowScheduler    *managerbizflow.Scheduler
		systemUpgradeSup *managersvcsystemupgrade.Supervisor
	)

	// iam wiring.
	const insecureJWTSecret = "dev-insecure-secret-change-me"
	if cfg.JWT.Secret == insecureJWTSecret {
		log.Error("FATAL: OPSKEEPER_JWT_SECRET is still the built-in default — refusing to start. Set a strong random secret (e.g. openssl rand -base64 32) in your environment.")
		os.Exit(1)
	}
	userRepo := iamdatauser.NewRepo(db)
	signer := auth.NewSigner(cfg.JWT.Secret, cfg.JWT.AccessTTL, cfg.JWT.RefreshTTL)
	userUC := iambizuser.NewUsecase(userRepo, signer, log)

	if cfg.Admin.Email != "" && cfg.Admin.Password != "" {
		if err := userUC.BootstrapAdmin(rootCtx, cfg.Admin.Email, cfg.Admin.Password); err != nil {
			log.Error("bootstrap admin failed", slog.Any("err", err))
		} else {
			log.Info("admin bootstrap check complete")
		}
	} else {
		log.Warn("OPSKEEPER_ADMIN_EMAIL / OPSKEEPER_ADMIN_PASSWORD not set — no admin will be created on first run")
	}

	iamSvc := iamservice.New(userUC, log)
	iamHandler := iamserver.NewHandler(iamSvc, log)

	// iam Phase-1 enterprise scaffolding: orgs / memberships / casbin.
	// Boot order:
	//   1. Migrate existing admins to is_superuser=true (idempotent).
	//   2. Build casbin Enforcer + seed role policies.
	//   3. Build org / membership services with the casbin hook injected.
	//   4. Hydrate casbin g rules from current memberships.
	//   5. Seed "默认组织" if the table is empty + back-fill every existing
	//      user as a member (admins also get org_admin).
	if err := userUC.EnsureSuperuser(rootCtx); err != nil {
		log.Error("iam: ensure superuser migration", slog.Any("err", err))
	}
	authzEnf, err := iambizauthz.New(db, log.With(slog.String("comp", "authz")))
	if err != nil {
		log.Error("iam: authz init", slog.Any("err", err))
		os.Exit(1)
	}
	if err := authzEnf.SeedRolePolicies(rootCtx); err != nil {
		log.Error("iam: seed role policies", slog.Any("err", err))
		os.Exit(1)
	}
	// ADR-019 双签策略：启动时加载、校验语法、并**把它接到审批路径上**。
	//
	// 决策 285 改掉了这三条日志的措辞，因为它们原来会说谎。原来打的是
	// "dual sign policy loaded (N rules)"——一行绿的、像是控制已生效的日志，
	// 而 dsp 这个局部变量在这一行之后就没有任何消费者：审批走的是
	// approval 域的 Approve，第一次调用就把 status 写成 approved，
	// 提案行的存储里也没有放第二个签名人的地方。**一个会把自己记成已启用
	// 的控制，比一个不存在的控制更危险，因为它让运维不再去查。**
	//
	// 决策 362 让那两件事成真了：approvals 行能存 N 个签名，Sign 路径上累积
	// 并调用 Validate。所以下面这段日志第一次可以描述一件**正在发生**的事，
	// 而不是一件计划中的事。仍然保留"加载失败即启动失败"，是因为规则文件
	// 写错了应该在启动时炸而不是在第一次用到时炸。
	dsp, dsErr := managerbizhitl.LoadDualSignPolicies("policy/opskeeper/casbin/tenant_wide.json")
	if dsErr != nil {
		log.Error("hitl: dual sign policy file is unreadable or malformed; the gate stays "+
			"unwired, so every approval would fall back to single-signer — failing here "+
			"instead is the whole point of loading it at boot", slog.Any("err", dsErr))
		os.Exit(1)
	}
	switch {
	case len(dsp.Rules()) == 0:
		log.Warn("hitl: no dual sign rules parsed; every approval is single-signer. " +
			"The gate is wired, it has nothing to enforce (decision 362)")
	case dualSignDisabled():
		log.Warn("hitl: dual sign is DISABLED by OPSKEEPER_DUAL_SIGN; destructive " +
			"approvals pass on one signature and every such pass is logged as a warning")
	default:
		log.Info("hitl: dual sign ENFORCED — " + strconv.Itoa(len(dsp.Rules())) +
			" rules; destructive and cluster-scope approvals need two different " +
			"administrators, and a row with only one signature stays pending (decision 362)")
	}
	orgRepo := iamdataorg.NewRepo(db)
	membershipRepo := iamdatamembership.NewRepo(db)
	orgSvc := iambizorg.New(orgRepo, membershipRepo, authzEnf)
	membershipSvc := iambizmembership.New(membershipRepo, authzEnf)
	if rows, err := membershipRepo.All(rootCtx); err == nil {
		if err := authzEnf.HydrateMemberships(rootCtx, rows); err != nil {
			log.Warn("iam: hydrate casbin failed", slog.Any("err", err))
		}
	}
	// Seed default org + back-fill memberships for existing users.
	// "默认组织" is the ONLY top-level org by design — every other org
	// must hang under it (enforced in Service.Create after May 2026).
	if seedOrg, err := orgSvc.EnsureSeed(rootCtx, "默认组织", "首次部署的默认组织，所有现有用户自动加入。可以保留或重命名。"); err != nil {
		log.Warn("iam: seed default org", slog.Any("err", err))
	} else if seedOrg != nil {
		if existing, _ := userUC.List(rootCtx); existing != nil {
			for _, u := range existing {
				role := iammodel.MembershipRoleMember
				if u.Role == iammodel.RoleAdmin {
					role = iammodel.MembershipRoleAdmin
				}
				if _, err := membershipSvc.AddOrUpdate(rootCtx, u.ID, seedOrg.ID, role); err != nil {
					log.Warn("iam: backfill membership",
						slog.Uint64("user_id", u.ID),
						slog.Any("err", err))
				}
			}
		}
		// Reparent any stray top-level org under the seed. Until May
		// 2026 the platform also seeded an "opskeeper-removed" vendor org as
		// a sibling of 默认组织; that was confusing UX. Now anything
		// non-seed at top level becomes a child of the seed. Idempotent.
		if allOrgs, err := orgSvc.List(rootCtx); err == nil {
			seedID := seedOrg.ID
			for _, o := range allOrgs {
				if o == nil || o.ID == seedID {
					continue
				}
				if o.ParentID == nil {
					if _, err := orgSvc.Update(rootCtx, o.ID, iambizorg.UpdateInput{
						Name:        o.Name,
						Description: o.Description,
						SetParent:   true,
						ParentID:    &seedID,
					}); err != nil {
						log.Warn("iam: reparent stray top-level org",
							slog.Uint64("org_id", o.ID),
							slog.String("name", o.Name),
							slog.Any("err", err))
					} else {
						log.Info("iam: reparented stray top-level org under default",
							slog.Uint64("org_id", o.ID),
							slog.String("name", o.Name))
					}
				}
			}
		}
	}
	iamSvc.SetOrgs(orgSvc)
	iamSvc.SetMemberships(membershipSvc)
	iamSvc.SetAuthz(authzEnf)

	// Manager-side casbin middleware. Built once, injected into each
	// handler that wants RBAC on its mutating routes. Superuser short-
	// circuit happens inside the middleware so corrupt policies can't
	// lock the system administrator out.
	authzMW := authzmw.New(authzEnf, log.With(slog.String("comp", "authzmw")))

	// Prometheus registry shared by all BCs.
	reg := prom.NewRegistry()
	// Self-observability collectors (alert evaluator latency, prom remote_write
	// outcome). Registered once here so package-globals in core/floor/prom
	// are non-nil before any evaluator tick or promwrite Push runs.
	prom.RegisterManagerMetrics(reg, log.With(slog.String("comp", "prom-manager-metrics")))
	// AgentTeams / closed-loop orchestrator metrics (MCP call counter +
	// histogram, Higress resolve, plugin sync, 7-phase loop, DBApprovedDecision
	// loader outcomes). See core/floor/prom/agentteams_metrics.go.
	prom.RegisterAgentTeamsMetrics(reg, log.With(slog.String("comp", "prom-agentteams-metrics")))

	// system_settings BC: admin-editable runtime config (LLM creds today,
	// more later). The service is consulted by the LLM client on every
	// Chat() call via a Resolver, with an internal TTL cache so the DB
	// round-trip is cheap. Env-derived values seed the DB only if no row
	// exists yet, so previous admin edits survive restarts.
	settingRepo := managersettingdata.NewRepo(db)
	settingSvc := managerbizsetting.New(settingRepo, log.With(slog.String("comp", "setting")))

	// HLD-010 audit log — append-only "who did what" trail. Built early
	// so the auth middleware factory below can capture login attempts.
	// Retention is 180 days by default; OPSKEEPER_AUDIT_RETENTION_DAYS=0
	// disables the sweep entirely (operator manages archival externally).
	auditRepo := manageraudtdata.New(db)
	auditChainStore := manageraudtdata.NewChainStore(db)
	// HLD-010 tamper-evidence. The chain key lives only here, in the
	// control plane: nodes, plugins, and models can read the ledger and
	// none of them can extend it, because the append path is reached only
	// from host code. With no key the ledger still records every row — an
	// empty audit trail is a worse failure than an unchained one — but
	// rows carry no digest and VerifyChain says so instead of reporting
	// a clean bill of health.
	auditChainKey := os.Getenv("OPSKEEPER_AUDIT_HMAC_KEY")
	if auditChainKey == "" {
		log.Warn("audit: OPSKEEPER_AUDIT_HMAC_KEY is not set; the audit trail will be recorded but not tamper-evident",
			slog.String("hint", "generate with: openssl rand -hex 32"))
	}
	auditUC := managerbizaudit.New(auditRepo, log.With(slog.String("comp", "audit")),
		managerbizaudit.WithChain(auditChainKey, auditChainStore))
	// PiG 运行时装配（pig-runtime-adapter 2.2 / 切片 B）：默认零环境变量
	// 即 no-op；显式启用但工件缺失/摘要漂移是启动错误（fail closed）。
	//
	// 装配点在这里而不是迁移之后：切片 B 起 PiG 的治理网关需要审计链端口
	// （auditUC），而审计链在下面才建出来。网关没有审计面与静默放行不可
	// 区分，所以装配必须等它就位。
	pigAsm, err := assemblePigRuntime(db, auditUC)
	if err != nil {
		log.Error("pig runtime assembly", slog.Any("err", err))
		os.Exit(1)
	}
	if pigAsm != nil {
		defer func() {
			if cerr := pigAsm.Close(); cerr != nil {
				log.Warn("pig: closing the process driver", slog.Any("err", cerr))
			}
		}()
		log.Info("pig runtime enabled",
			slog.String("runtime_id", pigAsm.Driver.Descriptor().RuntimeID))
	}
	// HLD-017 propose-confirm inbox: the human approval queue for dangerous
	// actions (agent cloud-shell, mutating host commands, skill installs,
	// MCP calls). Built here, next to the audit log, because the chat
	// runtime's kernel gate needs it and the runtime is assembled far
	// earlier than this BC's handlers. Producers register their
	// execute-on-approve executor below, where those subsystems are built.
	// 决策 362：双签接上了。规则文件在第 509 行载入，那里的日志过去写的是
	// "UNENFORCED"——今天不再如此，而一个还在说 UNENFORCED 的启动日志比
	// 没有日志更坏，因为它让运维以为这件事已经处理过了。
	approvalUC := managerbizapproval.NewUsecase(managerapprovaldata.NewRepo(db),
		log.With(slog.String("comp", "approval"))).
		WithDualSignGate(newDualSignGate(dsp, log.With(slog.String("comp", "dualsign")))).
		OnPayloadChanged(payloadChangedAuditSink(auditUC))
	auditRetentionDays := 180
	if v := os.Getenv("OPSKEEPER_AUDIT_RETENTION_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			auditRetentionDays = n
		}
	}
	// Plugin release driver timing. Both are optional and both default to
	// the driver's own constants rather than to something restated here:
	// a second copy of "how often" is a second thing to forget to change.
	//
	// A zero interval or stall budget means "use the default", so the
	// knob cannot be set to disable the driver. That is deliberate — an
	// unset driver is the failure this whole thing exists to remove, and
	// turning it off should be a deliberate act in code, not an env var
	// someone set during an incident and forgot.
	pluginReleaseDriverInterval := time.Duration(0)
	pluginReleaseStallAfter := time.Duration(0)
	if v := os.Getenv("OPSKEEPER_PLUGIN_RELEASE_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			pluginReleaseDriverInterval = d
		} else {
			log.Warn("ignoring OPSKEEPER_PLUGIN_RELEASE_INTERVAL", slog.String("value", v), slog.Any("err", err))
		}
	}
	if v := os.Getenv("OPSKEEPER_PLUGIN_RELEASE_STALL_AFTER"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			pluginReleaseStallAfter = d
		} else {
			log.Warn("ignoring OPSKEEPER_PLUGIN_RELEASE_STALL_AFTER", slog.String("value", v), slog.Any("err", err))
		}
	}
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryLLM, settingmodel.KeyOpenAIAPIKey, cfg.OpenAI.APIKey, true); err != nil {
		log.Warn("seed llm api key", slog.Any("err", err))
	}
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryLLM, settingmodel.KeyOpenAIModel, cfg.OpenAI.Model, false); err != nil {
		log.Warn("seed llm model", slog.Any("err", err))
	}
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryLLM, settingmodel.KeyOpenAIBaseURL, cfg.OpenAI.BaseURL, false); err != nil {
		log.Warn("seed llm base url", slog.Any("err", err))
	}
	// Prom seeds. URLs are first-boot only — admin edits in UI persist;
	// auth fields are blank by default (env can override at boot).
	for _, seed := range []struct {
		key       string
		val       string
		sensitive bool
	}{
		{settingmodel.KeyPromQueryURL, cfg.Prom.QueryURL, false},
		{settingmodel.KeyPromRemoteWriteURL, cfg.Prom.RemoteWriteURL, false},
	} {
		if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryProm, seed.key, seed.val, seed.sensitive); err != nil {
			log.Warn("seed prom setting", slog.String("key", seed.key), slog.Any("err", err))
		}
	}
	// Grafana seed. Out of the box the manager points at the embedded
	// Grafana on the docker network. When bootstrap admin creds are
	// provided, startup creates an SA token automatically; otherwise the
	// admin can paste one in the UI. SetIfAbsent honors prior admin edits
	// across restarts.
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryGrafana, settingmodel.KeyGrafanaRootURL, cfg.Grafana.InternalRootURL, false); err != nil {
		log.Warn("seed grafana root_url", slog.Any("err", err))
	}
	// Loki / Tempo seeds. Mirrors the Prom seed pattern — first-boot
	// only, admin edits in UI persist across restarts. The URL is the
	// only field we seed; auth and TLS stay blank by default since the
	// embedded loki/tempo containers don't authenticate.
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryLoki, settingmodel.KeyLokiURL, cfg.Logs.URL, false); err != nil {
		log.Warn("seed loki url", slog.Any("err", err))
	}
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryTempo, settingmodel.KeyTempoURL, cfg.Traces.URL, false); err != nil {
		log.Warn("seed tempo url", slog.Any("err", err))
	}
	// WebSearch seeds. Default provider = SearXNG (zero-config baseline),
	// pointing at the docker-internal http://searxng:8080. SetIfAbsent
	// preserves any prior admin choice across restarts.
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryWebSearch, settingmodel.KeyWebSearchProvider, settingmodel.ProviderSearxng, false); err != nil {
		log.Warn("seed websearch provider", slog.Any("err", err))
	}
	if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryWebSearch, settingmodel.KeySearxngURL, settingmodel.DefaultSearxngURL, false); err != nil {
		log.Warn("seed searxng url", slog.Any("err", err))
	}
	// Resolvers used by PluginConfigUC and integration test endpoints.
	// They route through settingSvc.Get (60s cache), so admin UI saves
	// take effect on the edge's next reload (push or 60s safety-net poll).
	lokiResolver := managerbizsetting.NewLokiResolver(settingSvc, cfg.Logs.URL)
	tempoResolver := managerbizsetting.NewTempoResolver(settingSvc, cfg.Traces.URL)
	settingHandler := managerserversetting.NewHandler(settingSvc)

	// Grafana integration biz layer (PR-2). Wraps the pkg/grafana HTTP
	// client and reads creds from system_settings on every Test/Sync call.
	grafanaSvc := managerbizgrafana.New(settingSvc, cfg.Grafana.TLSInsecure, log.With(slog.String("comp", "grafana")))
	// Monitor-page mirror dashboard uid; opskeeper → Grafana one-way sync of
	// user-managed PromQL panels. Override via env when the operator wants
	// to keep our managed dashboard out of an existing uid namespace.
	if v := os.Getenv("OPSKEEPER_GRAFANA_PANEL_DASHBOARD_UID"); v != "" {
		grafanaSvc.SetPanelDashboardUID(v)
	}

	// Monitor BC: user-managed Monitor-page panels. Persists to MySQL
	// (monitor_panels) and asynchronously mirrors every change into the
	// opskeeper-monitor Grafana dashboard via grafanaSvc.SyncMonitorPanels.
	// Sync failures don't block API 200 — see biz/monitor/service.go.
	monitorRepo := managermonitordata.NewRepo(db)
	monitorSvc := managerbizmonitor.New(monitorRepo, grafanaSvc, log.With(slog.String("comp", "monitor")))
	monitorHandler := managerservermonitor.NewHandler(monitorSvc)
	// promTester is wired below if cfg.Prom.Enabled — left nil for the
	// disabled case so the integration handler can 503 cleanly.
	var integrationHandler *managerserverintegration.Handler
	var capabilityHandler *managerserversystemhealth.CapabilitiesHandler

	// Embedded-Grafana SA bootstrap. Runs in a goroutine because:
	//   1. Grafana container often isn't healthy yet when manager boots
	//      (compose only enforces ordering, not readiness)
	//   2. We don't want to block the API listener — bootstrap failure is
	//      non-fatal; admin can still configure manually via UI
	// The service short-circuits if the token is already set, so retries
	// across restarts are safe.
	if cfg.Grafana.BootstrapPassword != "" {
		go func() {
			// Give Grafana ~10s to come up before the first attempt; a
			// fresh container needs ~5s for the embedded sqlite migrations.
			t := time.NewTimer(10 * time.Second)
			defer t.Stop()
			select {
			case <-rootCtx.Done():
				return
			case <-t.C:
			}
			grafanaSvc.BootstrapEmbedded(rootCtx, cfg.Grafana.BootstrapUser, cfg.Grafana.BootstrapPassword)
			// Now that the SA token exists, push the opskeeper-monitor
			// dashboard so it has the core fleet panels even on a fresh
			// install with no user-added panels — otherwise "open in
			// Grafana" from the Monitor page hit an empty/absent dashboard.
			syncCtx, syncCancel := context.WithTimeout(rootCtx, 30*time.Second)
			defer syncCancel()
			if err := monitorSvc.SyncNow(syncCtx); err != nil {
				log.Warn("monitor: initial grafana mirror sync failed (retries on next panel edit)", slog.Any("err", err))
			} else {
				log.Info("monitor: opskeeper-monitor dashboard synced at boot")
			}
		}()
	}

	// The model stack is assembled further down, once the settings resolver
	// exists. There is deliberately nothing here: the previous shape built a
	// hand-rolled OpenAI-compatible client and a multi-provider router at
	// this point in the file, and both are gone. Every model call in the
	// process now goes through PiG's provider stack, and the only thing
	// OpsKeeper still owns is the policy around the call.

	// Seed per-provider LLM settings rows from env on first boot so the
	// 设置 → 集成 → LLM 模型 page has something to show out of the box.
	// SetIfAbsent honours prior admin edits across restarts. Models lists
	// are stored as JSON arrays (matches the on-the-wire contract used
	// by the integration handler).
	for _, seed := range []struct {
		key       string
		val       string
		sensitive bool
	}{
		// Anthropic
		{settingmodel.KeyAnthropicAPIKey, cfg.LLM.Anthropic.APIKey, true},
		{settingmodel.KeyAnthropicBaseURL, cfg.LLM.Anthropic.BaseURL, false},
		{settingmodel.KeyAnthropicDefaultModel, cfg.LLM.Anthropic.Model, false},
		// Zhipu
		{settingmodel.KeyZhipuAPIKey, cfg.LLM.Zhipu.APIKey, true},
		{settingmodel.KeyZhipuBaseURL, cfg.LLM.Zhipu.BaseURL, false},
		{settingmodel.KeyZhipuDefaultModel, cfg.LLM.Zhipu.Model, false},
		// Gemini
		{settingmodel.KeyGeminiAPIKey, cfg.LLM.Gemini.APIKey, true},
		{settingmodel.KeyGeminiBaseURL, cfg.LLM.Gemini.BaseURL, false},
		{settingmodel.KeyGeminiDefaultModel, cfg.LLM.Gemini.Model, false},
		// DeepSeek
		{settingmodel.KeyDeepSeekAPIKey, cfg.LLM.DeepSeek.APIKey, true},
		{settingmodel.KeyDeepSeekBaseURL, cfg.LLM.DeepSeek.BaseURL, false},
		{settingmodel.KeyDeepSeekDefaultModel, cfg.LLM.DeepSeek.Model, false},
		// Kimi (Moonshot)
		{settingmodel.KeyKimiAPIKey, cfg.LLM.Kimi.APIKey, true},
		{settingmodel.KeyKimiBaseURL, cfg.LLM.Kimi.BaseURL, false},
		{settingmodel.KeyKimiDefaultModel, cfg.LLM.Kimi.Model, false},
		// OpenAI's _default_model expansion (the legacy
		// openai_api_key / openai_model / openai_base_url rows are
		// already seeded above).
		{settingmodel.KeyOpenAIDefaultModel, firstNonEmpty(cfg.OpenAI.Model, "gpt-5.4"), false},
		// Cluster-wide default provider hint.
		{settingmodel.KeyLLMDefaultProvider, cfg.LLM.Default, false},
	} {
		if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryLLM, seed.key, seed.val, seed.sensitive); err != nil {
			log.Warn("seed llm setting", slog.String("key", seed.key), slog.Any("err", err))
		}
	}
	for _, seed := range []struct {
		key  string
		list []string
	}{
		{settingmodel.KeyOpenAIModels, dedupeModels(firstNonEmpty(cfg.OpenAI.Model, "gpt-5.4"), "gpt-5.5", "gpt-5.4", "gpt-5.4-mini")},
		{settingmodel.KeyAnthropicModels, cfg.LLM.Anthropic.Models},
		{settingmodel.KeyZhipuModels, cfg.LLM.Zhipu.Models},
		{settingmodel.KeyGeminiModels, cfg.LLM.Gemini.Models},
		{settingmodel.KeyDeepSeekModels, cfg.LLM.DeepSeek.Models},
		{settingmodel.KeyKimiModels, cfg.LLM.Kimi.Models},
	} {
		if len(seed.list) == 0 {
			continue
		}
		raw, err := managerbizsetting.EncodeModelsList(seed.list)
		if err != nil {
			log.Warn("encode llm models list", slog.String("key", seed.key), slog.Any("err", err))
			continue
		}
		if err := settingSvc.SetIfAbsent(rootCtx, settingmodel.CategoryLLM, seed.key, raw, false); err != nil {
			log.Warn("seed llm models list", slog.String("key", seed.key), slog.Any("err", err))
		}
	}

	// Wire the dynamic provider catalog. The resolver reads from the
	// same system_settings.llm.* rows the integration UI edits, so an
	// admin save propagates to the chat surface within ~60s without a
	// manager restart. Empty rows fall back to the env defaults below.
	llmEnvDefaults := map[string]managerbizsetting.EnvProviderDefaults{
		settingmodel.LLMProviderOpenAI: {
			Label:   "OpenAI",
			APIKey:  cfg.OpenAI.APIKey,
			Model:   firstNonEmpty(cfg.OpenAI.Model, "gpt-5.4"),
			BaseURL: cfg.OpenAI.BaseURL,
			Models:  dedupeModels(firstNonEmpty(cfg.OpenAI.Model, "gpt-5.4"), "gpt-5.5", "gpt-5.4", "gpt-5.4-mini"),
		},
		settingmodel.LLMProviderAnthropic: {
			Label:   "Anthropic",
			APIKey:  cfg.LLM.Anthropic.APIKey,
			Model:   firstNonEmpty(cfg.LLM.Anthropic.Model, "claude-sonnet-4-6"),
			BaseURL: firstNonEmpty(cfg.LLM.Anthropic.BaseURL, "https://api.anthropic.com/v1"),
			Models:  cfg.LLM.Anthropic.Models,
		},
		settingmodel.LLMProviderZhipu: {
			Label:   "智谱 GLM",
			APIKey:  cfg.LLM.Zhipu.APIKey,
			Model:   firstNonEmpty(cfg.LLM.Zhipu.Model, "glm-4.7"),
			BaseURL: firstNonEmpty(cfg.LLM.Zhipu.BaseURL, "https://open.bigmodel.cn/api/paas/v4"),
			Models:  cfg.LLM.Zhipu.Models,
		},
		settingmodel.LLMProviderGemini: {
			Label:   "Gemini",
			APIKey:  cfg.LLM.Gemini.APIKey,
			Model:   firstNonEmpty(cfg.LLM.Gemini.Model, "gemini-2.5-pro"),
			BaseURL: firstNonEmpty(cfg.LLM.Gemini.BaseURL, "https://generativelanguage.googleapis.com/v1beta/openai"),
			Models:  cfg.LLM.Gemini.Models,
		},
		settingmodel.LLMProviderDeepSeek: {
			Label:   "DeepSeek",
			APIKey:  cfg.LLM.DeepSeek.APIKey,
			Model:   firstNonEmpty(cfg.LLM.DeepSeek.Model, "deepseek-v4-flash"),
			BaseURL: firstNonEmpty(cfg.LLM.DeepSeek.BaseURL, "https://api.deepseek.com/v1"),
			Models:  cfg.LLM.DeepSeek.Models,
		},
		settingmodel.LLMProviderKimi: {
			Label:   "Kimi",
			APIKey:  cfg.LLM.Kimi.APIKey,
			Model:   firstNonEmpty(cfg.LLM.Kimi.Model, "kimi-k2.6"),
			BaseURL: firstNonEmpty(cfg.LLM.Kimi.BaseURL, "https://api.moonshot.cn/v1"),
			Models:  cfg.LLM.Kimi.Models,
		},
	}
	llmSettingsResolver := managerbizsetting.NewLLMSettingsResolver(settingSvc, llmEnvDefaults, cfg.LLM.Default)

	// ---------------------------------------------------------------------
	// The model plane. One stack, and it is PiG's.
	// ---------------------------------------------------------------------
	//
	// Two objects, because PiG exposes two entry points and they have
	// genuinely different lifetimes.
	//
	// pigRuntime is the agent side. One coding.Services + coding.Runtime for
	// the life of the process: it owns the model registry that sessions
	// resolve against, the extension runner, and the cancellation state
	// every session inherits. OpsKeeper configures it to keep all of that
	// in process — a private agent directory instead of ~/.pig, and an
	// in-memory session log instead of .pig/sessions — because a manager
	// pod that silently wrote session transcripts to an ephemeral
	// container filesystem, or read a developer's home directory, is not a
	// deployment anyone can reason about.
	//
	// modelRegistry is the one-shot side. Report extractors, the query
	// translator, the semantic deduper and the harness judge send a single
	// completion with no agent loop, so they take a pigmodel.Completer and
	// never construct a session at all.
	//
	// Both read the same system_settings.llm.* rows through the same
	// adapter, so a key rotation is visible to both on the next request and
	// the chat surface can never disagree with the report pipeline about
	// which models exist. Credentials are registered into PiG's
	// ModelRegistry rather than written to auth.json: there is no
	// interactive login on a server, and re-registering on change is what
	// makes an admin's edit take effect without a restart.
	//
	// CWD is the one field here that is a containment decision rather than
	// a path. Every turn's relative paths resolve against it, and PiG
	// discovers a session's skills, prompt templates and context files
	// under it, so "." would mean "whatever directory the operator
	// happened to start the manager from" — the repository in a developer
	// checkout, the application root in a container — with any file
	// dropped there participating in the control plane's prompt.
	//
	// SessionStartOptions.CWDOverride cannot be used to fix this per turn:
	// PiG only reads it when resuming a session whose stored cwd is gone.
	// Measured in pigcontract (decision 171). So the directory is chosen
	// once, here, and it holds nothing.
	pigRuntime, err := newPigRuntime(log, rootCtx)
	if err != nil {
		// Without a runtime there is no agent, and the console would
		// answer every chat with a bare 500. Failing the boot says why.
		log.Error("pig: cannot start the agent runtime", slog.Any("err", err))
		os.Exit(1)
	}
	// Close order matters and is the reverse of construction: sessions
	// first (the kernel's own defer), then the runtime, then the settings
	// manager it was built from. Closing the runtime also releases the
	// provider transports it opened.
	defer func() {
		if cerr := pigRuntime.Close(); cerr != nil {
			log.Warn("pig: closing the agent runtime", slog.Any("err", cerr))
		}
	}()

	llmSync := llmpig.NewSync(pigRuntime, llmSettingsResolver, log)
	// Publish at boot so a session started in the first second of the
	// process resolves a model. A failure is a warning, not a fatal: the
	// settings table may still be migrating, and a manager that refuses to
	// boot over it would turn a read error into an outage.
	publishCtx, publishCancel := context.WithTimeout(rootCtx, 30*time.Second)
	if perr := llmSync.Publish(publishCtx); perr != nil {
		log.Warn("llm: initial provider publish failed; models resolve once settings are readable",
			slog.Any("err", perr))
	} else {
		log.Info("llm: provider catalog published into the PiG model registry",
			slog.Int("models", len(pigRuntime.Catalogue())))
	}
	publishCancel()

	// The console's model picker and the settings-save invalidation hook.
	// Both read the same catalog the runtime was published from, so the
	// operator can never be offered a model the next request cannot use.
	modelView := llmpig.NewCatalogView(llmSync, llmSettingsResolver)

	// The one-shot completion path. pigmodel.Registry caches a provider's
	// transport (so a rotation does not re-dial) but re-reads the
	// credentials, base URL and model list on every request, which is what
	// makes an admin edit visible without the Invalidate hook above.
	// The observer is wired here rather than inside pigmodel because only
	// the manager has a /metrics endpoint. It is also the only layer that
	// knows the provider id and model id -- those are the output of
	// resolution -- so this is the first place the numbers exist.
	var modelRegistryOpts []pigmodel.RegistryOption
	modelRegistryOpts = append(modelRegistryOpts, pigmodel.WithCallObserver(prom.ObserveLLMCall))
	// The dump hook is installed only when the admin flag is on at boot.
	// The flag is re-read per turn through the hook itself, so flipping the
	// setting takes effect on the next LLM call without a restart — but the
	// wrapper client is only built when the hook was installed at
	// construction, so a boot with the flag off runs the byte-identical
	// no-hook path the spec pins ("默认不捕获"). A restart is therefore
	// needed to START capturing after a flag flip from off, while turning
	// capture off takes effect immediately. That asymmetry is deliberate:
	// the default path must not grow a transport layer it never uses, and
	// an audit feature that silently degrades to "no dumps" on a missed
	// flag is preferable to one that silently starts capturing.
	if dumpOn := settingSvc.AgentCallDumpEnabled(rootCtx); dumpOn {
		// The dump sink is built only when the flag is on at boot, on the
		// same asymmetry as the hook install below: a boot with the flag
		// off never constructs a writer goroutine, a queue, or a repo —
		// the default path grows nothing. Flipping to off at runtime
		// stops *capture* (the hook re-checks) but the writer and its
		// hourly sweeper stay alive so queued dumps still flush and
		// already-stored rows still age out on TTL (design D3: 关闭开关
		// 时已落数据按 TTL 自然过期). The write itself is async —
		// Capture enqueues and returns, because the hook runs inside
		// RoundTrip and any synchronous write would put its latency on
		// every LLM call. See biz/aiops/dumpsink for the queue/drop
		// policy.
		dumpSink := aiopsdumpsink.New(manageraiopsdata.NewDumpSinkRepo(db), aiopsdumpsink.Config{}, log)
		defer dumpSink.Close()
		modelRegistryOpts = append(modelRegistryOpts, pigmodel.WithDumpHook(func(ctx context.Context, meta pigmodel.DumpMeta, payload []byte) {
			// The flag is consulted inside the hook so a flip to off
			// stops capture mid-flight, and so the hook body stays the
			// one place that decides whether a payload is stored.
			if !settingSvc.AgentCallDumpEnabled(ctx) {
				return
			}
			// Status is ok and duration unmeasured by construction: the
			// hook fires inside RoundTrip, before the response exists,
			// so nothing here can know the send's outcome or its
			// latency. Claiming otherwise would be the dishonest zero
			// the usage columns refuse to write — the columns stay NULL
			// and the row attests only "these bytes were captured for
			// this send".
			dumpSink.Capture(ctx, meta, payload, aiopsmodel.DumpStatusOK, 0, false)
		}))
		log.Info("llm: ai call dump capture armed (admin flag on); payloads persist to ai_call_dumps with 7-day TTL")
	}
	modelRegistry := pigmodel.NewRegistry(
		llmpig.SettingsSource(llmSettingsResolver),
		modelRegistryOpts...,
	)
	// Close the cached transports on the way out. Without this a rolling
	// restart leaks one connection pool per provider until the process
	// exits — invisible in dev, a slow fd leak in production.
	defer func() {
		if cerr := modelRegistry.Close(); cerr != nil {
			log.Warn("llm: closing pig provider transports", slog.Any("err", cerr))
		}
	}()

	// Every downstream consumer takes a Completer, so a per-request
	// provider/model pin in domain.ModelSelection is all any of them needs
	// to know about model selection.
	//
	// ai-observability (tasks 1.2/1.3): when the usage-ledger flag is on,
	// the Completer is built with the ledger sink attached — every provider
	// round trip it serves lands one ai_usage_records row (D2 path A). The
	// flag is read once at boot; flipping it requires a restart, the same
	// asymmetry the dump hook chose (the default path must not grow a
	// queue it never uses). The identity chain itself is stamped per turn
	// by chatruntime (stampUsageIdentity) and read off ctx here.
	llmClient, chatUsageObserver, usageReporter := newLedgerCompleter(modelRegistry, db, settingSvc, rootCtx, log)

	// manager/edge biz + service + server.
	edgeRepo := manageredgedata.NewRepo(db)
	// The device repo cannot name the edge vocabulary: deleting a device has
	// to tombstone the credentials on the edge identities linked to it, in
	// the same transaction, and the one direction that would allow it is the
	// one the rest of the tree runs against (decision 112). So the edge repo
	// is handed in here, at the composition root, as the device repo's
	// EdgeIdentityRevoker. If the two signatures ever drift this stops
	// compiling, which is the point of putting the wiring here.
	deviceRepo := managerdevicedata.NewRepo(db, edgeRepo)
	edgeDeviceRepo := managerdevicedata.NewEdgeDeviceRepo(db)
	deviceUC := managerbizdevice.NewUsecase(deviceRepo, edgeDeviceRepo, log)
	edgeUC := managerbizedge.NewUsecase(edgeRepo, deviceRepo, edgeDeviceRepo, log)

	// Boot backfill: heal "stale online" edge rows. A manager crash or any
	// pre-PR-(edge-status-fix) deployment could leave edge.status="online"
	// even though last_seen_at is hours old (frontier closed the session
	// without us writing the column). Force them offline once at startup
	// based on the same threshold the alert pipeline uses.
	{
		threshold := cfg.Alert.EdgeOfflineThreshold
		if threshold <= 0 {
			threshold = 90 * time.Second
		}
		cutoff := time.Now().Add(-threshold)
		res := db.Exec(
			"UPDATE edges SET status = ?, updated_at = ? WHERE deleted_at IS NULL AND status = ? AND last_seen_at IS NOT NULL AND last_seen_at < ?",
			"offline", time.Now(), "online", cutoff,
		)
		if res.Error != nil {
			log.Warn("edge: stale-online backfill failed", slog.Any("err", res.Error))
		} else if res.RowsAffected > 0 {
			log.Info("edge: backfilled stale online edges to offline",
				slog.Int64("rows", res.RowsAffected),
				slog.Duration("threshold", threshold),
			)
		}
	}

	// Boot backfill: heal orphaned investigation reports. An RCA worker only
	// lives inside this process, so any report left in pending/running by a
	// previous process (crash or deploy mid-investigation) is orphaned —
	// nothing will ever finish it, and IncidentDetail spins on "Spawning
	// root-cause analysis worker…" forever. Fail them once at startup so the
	// SPA shows a re-analyzable error instead of a dead spinner.
	if n, err := manageralertdata.NewInvestigationRepo(db).FailOrphaned(rootCtx, "interrupted by manager restart"); err != nil {
		log.Warn("alert: orphaned-investigation backfill failed", slog.Any("err", err))
	} else if n > 0 {
		log.Info("alert: failed orphaned investigations on boot", slog.Int64("rows", n))
	}
	edgeAuthn := managerbizedge.NewAccessKeyAuthenticator(edgeRepo, log)

	// The cluster's daily token cap, built here rather than inside
	// buildAIOpsRuntime because there are now two loops that spend against
	// it: the console's agent kernel and the node-facing gateway. One
	// instance means one counter, and the comment that used to claim "the
	// cap is one number regardless of which loop is live" is a statement
	// about this object rather than about intent. Two instances would each
	// enforce the cap, so a fleet could spend twice the operator's ceiling —
	// the exact failure a cap exists to prevent.
	var dailyBudget *llm.InMemoryBudget
	if cfg.LLM.DailyTokenLimit > 0 {
		dailyBudget = llm.NewInMemoryBudget(cfg.LLM.DailyTokenLimit)
		log.Info("llm: daily token budget enabled",
			slog.Int("daily_limit", cfg.LLM.DailyTokenLimit),
		)
	}

	// The node-facing model gateway.
	//
	// It is built here, next to the tunnel's own authenticator, because it
	// authenticates with the same credential pair and the same function. A
	// node's agent speaks the OpenAI protocol; the credentials that can serve
	// those requests live here. Either the provider key travels to the node
	// or the request does, and this is the end that chose the request.
	//
	// Registering it on the public mux rather than under /api is deliberate:
	// the caller is PiG's OpenAI provider, not the console, so it carries a
	// node credential and no manager session.
	var gatewayBudget llmgw.Budget
	if dailyBudget != nil {
		// The typed-nil trap, spelled out because it is invisible at the
		// call site: a *llm.InMemoryBudget that is nil, boxed into the
		// interface field, is not equal to nil — it is an interface holding a
		// nil pointer, which passes every `== nil` check in llmgw and then
		// dereferences itself on the first request of the day.
		gatewayBudget = globalTokenBudget{inner: dailyBudget}
	}
	// The per-node cap wraps whichever budget was built above rather than
	// replacing it, so a node can be refused for its own spend while the
	// cluster ceiling stays in force — and, when no global cap is configured
	// at all, the per-node cap can still be configured on its own.
	if cfg.LLM.EdgeDailyTokenLimit > 0 {
		gatewayBudget = llmgw.NewAttributedBudget(
			gatewayBudget, cfg.LLM.EdgeDailyTokenLimit, cfg.LLM.EdgeDegradePercent)
		log.Info("llm: per-node daily token budget enabled",
			slog.Int("per_node_daily_limit", cfg.LLM.EdgeDailyTokenLimit),
			slog.Int("degrade_percent", cfg.LLM.EdgeDegradePercent),
			slog.Bool("cluster_cap_configured", gatewayBudget != nil),
		)
	}
	llmGateway, err := llmgw.NewHandler(llmgw.Options{
		Auth:           edgeAuthn,
		Completer:      modelRegistry,
		DefaultModeler: modelRegistry,
		Budget:         gatewayBudget,
		Limiter:        llmgw.NewLimiter(cfg.LLM.EdgeRequestsPerMinute),
		Bounds: llmgw.CallBounds{
			ProviderTimeout: time.Duration(cfg.LLM.CallTimeoutSeconds) * time.Second,
			MaxOutputTokens: cfg.LLM.MaxOutputTokens,
		},
		Log: log,
	})
	if err != nil {
		// The two things it refuses to be built without are both constructed
		// two lines above, so this is unreachable today. It is checked anyway
		// because the failure it guards — a gateway that serves model calls
		// to anyone who found the URL — is the one failure on this page that
		// costs money and gives nothing away in the logs.
		fmt.Fprintf(os.Stderr, "llm gateway: %v\n", err)
		os.Exit(1)
	}
	// modelEndpointResolver names the endpoint a node's agent should use.
	//
	// It reads the same default the gateway's own GET /v1/models reads, so
	// the catalogue a node can discover and the endpoint it is told to use
	// cannot disagree. That is the plan's 0.2 second sentence: the manager
	// names the destination and the model slug, and the node picks them up
	// on the heartbeat it already sends instead of every host's env being
	// written by hand.
	//
	// The URL is cfg.PublicURL + the gateway's own base path, exactly as
	// pluginEndpointResolver builds the Loki/Tempo push URLs. The suffix is
	// not decoration: the agent resolves a custom provider's baseUrl as the
	// completions root, so without /v1 the request would land one segment
	// too high and 404 on a manager that is otherwise perfectly healthy.
	modelEndpoint := modelEndpointResolver{publicURL: cfg.PublicURL, models: modelRegistry}
	edgeSvc := managersvcedge.New(edgeUC, nil, log)

	// Plugin runtime config storage. UC notifier
	// (cloud → edge reload push) is back-filled after frontierbound is
	// constructed below; until then SetEdge() etc. are no-ops on the wire
	// (edge's 60s safety-net poll covers).
	pluginConfigRepo := manageredgedata.NewPluginConfigRepo(db)
	pluginEndpointResolver := pluginEndpointResolver{
		publicURL: cfg.PublicURL,
		loki:      lokiResolver,
		tempo:     tempoResolver,
	}
	pluginConfigUC := managerbizedge.NewPluginConfigUC(pluginConfigRepo, nil, pluginEndpointResolver, log)

	edgeHandler := managerserveredge.NewHandler(edgeSvc, deviceRepo, pluginConfigUC)
	edgeHandler.SetAuthz(authzMW)
	// edge upgrade bundles: dir is baked by docker build,
	// publicURL from runtime config so edges across the internet can
	// pull. Resolver is optional in degraded boots (image w/o bundle);
	// the upgrade-package handler returns 503 when nil.
	edgeBundleDir := os.Getenv("OPSKEEPER_EDGE_BUNDLE_DIR")
	if edgeBundleDir == "" {
		edgeBundleDir = "/usr/share/opskeeper/edge-bundles"
	}
	if _, err := os.Stat(edgeBundleDir); err == nil {
		edgeHandler.SetPackageResolver(managerserveredge.NewFileBundleResolver(edgeBundleDir, version, cfg.PublicURL))
	} else {
		log.Warn("edge bundle dir missing; package upgrade endpoint will 503",
			slog.String("dir", edgeBundleDir), slog.Any("err", err))
	}
	deviceHandler := managerserverdevice.NewHandler(deviceUC)

	// topology layer: nodes / relations / relation types. PR-1
	// stands up CRUD + 6 built-in relation type seeds; later PRs hook
	// AIOps tools onto the same UC. Wired here so /v1/topology/* routes
	// can be Register-ed alongside other admin-gated handlers below.
	topologyNodeRepo := managertopologydata.NewNodeRepo(db)
	topologyRelationRepo := managertopologydata.NewRelationRepo(db)
	topologyRelationTypeRepo := managertopologydata.NewRelationTypeRepo(db)
	topologyNodeTypeRepo := managertopologydata.NewNodeTypeRepo(db)
	topologyUC := managerbiztopology.NewUsecase(
		topologyNodeRepo, topologyRelationRepo, topologyRelationTypeRepo, topologyNodeTypeRepo, log,
	)
	topologyHandler := managerservertopology.NewHandler(topologyUC)

	// device→topology mirror. Plug the topology UC into edge UC
	// so the register flow drops a `nodes` row alongside each new
	// device row + writes device.node_id. Existing devices were already
	// backfilled by topology.Migrate above; this hook covers ongoing
	// registers + any device that landed between migration and now.
	edgeUC.SetNodeMirror(topologyUC)

	// Data plane auth verify — nginx auth_request
	// calls this endpoint to validate edge basic-auth before proxy_pass'ing
	// /loki/api/v1/push to internal Loki. Reuses the same edge credentials
	// that gate tunnel handshakes (edgeAuthn).
	edgeAuthHandler := managerserveredgeauth.NewHandler(
		edgeAuthAdapter{authn: edgeAuthn},
		log,
	)

	// PR-F: MySQL fast path commented out — single source of truth is now
	// cloud Prometheus. Edges still emit push_host_metrics for backward
	// compat (NoopHostMetricIngester drops the batch); host-metric alerts
	// are evaluated by the Prom-backed PipelineEvaluator on its 30s ticker.
	// No MySQL writes happen and no /v1/edges/{id}/metrics MySQL handler
	// is registered. The Prom-backed handler below replaces it.
	//
	// metricWriter := managermetricdata.NewBizWriter(db)
	// metricReader := managermetricdata.NewBizReader(db)
	// metricIngester := managerbizmetric.NewIngester(metricWriter, reg, log)
	_ = managermetricdata.NewBizReader // keep imports alive while file is in tree
	_ = managerbizmetric.NewIngester

	// Alert subdomain — incident lifecycle, silence consumption, delivery
	// persistence. The host metric decorator below feeds the
	// firing path; the pipeline evaluator (started below) layers in
	// pipeline-health rules on the same usecase.
	alertRepo := manageralertdata.NewRepo(db)
	alertUC := managerbizalert.NewUsecase(alertRepo, log.With(slog.String("comp", "alert")))
	if err := manageralertdata.SeedChannelsFromConfig(rootCtx, alertRepo, cfg.Notification); err != nil {
		log.Warn("seed notification channels", slog.Any("err", err))
	}
	if err := manageralertdata.SeedBuiltinRules(rootCtx, alertRepo, cfg.Alert); err != nil {
		log.Warn("seed builtin alert rules", slog.Any("err", err))
	}
	alertRules := managerbizalert.NewCachedRulesProvider(
		alertRepo,
		cfg.Alert.EvaluatorInterval,
		log.With(slog.String("comp", "alert-rules")),
	)
	if err := alertRules.Refresh(rootCtx); err != nil {
		log.Warn("alert rules initial refresh", slog.Any("err", err))
	}
	alertResolver := managerbizalert.NewDBChannelResolver(alertRepo, cfg.Notification.DefaultChannels)
	// Honour rule-level notify_channel_ids overrides — resolver looks
	// the rule up by key and reads its NotifyChannelIDsJSON.
	alertResolver.SetRuleLookup(alertRepo.GetRuleByKey)
	alertInhibitor := managerbizalert.NewBuiltinInhibitor(alertRepo)
	// Lifecycle alerting path was removed in — every
	// "edge offline" alert is now a metric_raw rule on the
	// edge_last_seen_seconds_ago gauge that PipelineEvaluator refreshes
	// every tick. Detection delay = 1× evaluator interval (default 30s).

	//-final collapse: HostMetricDecorator is gone. Every
	// host-metric threshold alert is a metric_raw rule the
	// PipelineEvaluator runs against Prom on its 30s ticker. The
	// push_host_metrics tunnel handler is still wired (legacy edge
	// agents) but we no longer evaluate alerts inline; the no-op
	// ingester just accepts the batch so edges back off cleanly.
	// New edges write directly to Prom via push_prom_samples.
	metricIngestSvc := managerbizalert.NewNoopHostMetricIngester()
	// PR-F: legacy MySQL-backed metric service + handler removed from the
	// router. Replacement registered after promQueryClient is constructed.
	// metricQuery := managerbizmetric.NewQueryUsecase(metricReader, log)
	// metricSvc := managersvcmetric.New(metricIngester, metricQuery, log)
	// metricHandler := managerservermetric.NewHandler(metricSvc)
	_ = managersvcmetric.New

	// Cloud-side Prometheus. When disabled, all three handles
	// stay nil; downstream wiring is nil-safe (push_prom_samples silently
	// drops, query_promql tool is not registered).
	var (
		promwriteClient   *pkgpromwrite.Client
		promQueryClient   *pkgpromquery.Client
		promwriteIngester *managerbizpromwrite.Ingester
		// promResolver is hoisted out of the Enabled block because the
		// third-party metrics backend resolves its base URL through the same
		// object, and the datasource wiring below runs after it.
		promResolver *managerbizsetting.PromResolver
	)
	if cfg.Prom.Enabled {
		// One resolver, three roles: implements promauth.Resolver (auth),
		// promwrite.EndpointResolver (write URL), promquery.BaseURLResolver
		// (query URL). All three read from system_settings.{prom} on every
		// call, with the env-derived URLs in cfg.Prom acting as fallback
		// when the DB rows are absent. UI saves take effect within ~5s
		// without a manager restart — the prom clients re-resolve on each
		// request and the round-tripper has its own 5s cache.
		queryFallback := promQueryFallback(cfg)
		promResolver = managerbizsetting.NewPromResolver(settingSvc, queryFallback, cfg.Prom.RemoteWriteURL)

		promHTTPClient, herr := promauth.BuildClient(
			promauth.TLSConfig{
				Insecure: cfg.Prom.TLSInsecure,
				CAPath:   cfg.Prom.TLSCAPath,
			},
			promResolver,
			30*time.Second,
		)
		if herr != nil {
			log.Error("prom http client build", slog.Any("err", herr))
			os.Exit(1)
		}
		promwriteClient = pkgpromwrite.NewWithResolverAndHTTPClient(promResolver, promHTTPClient, log.With(slog.String("comp", "promwrite")))
		promQueryClient = pkgpromquery.NewWithResolverAndHTTPClient(promResolver, promHTTPClient, log.With(slog.String("comp", "promquery")))
		promwriteIngester = managerbizpromwrite.NewIngester(
			promwriteClient,
			log.With(slog.String("comp", "promwrite-ingest")),
		)
		log.Info("prom enabled",
			slog.String("query_fallback", queryFallback),
			slog.String("write_fallback", cfg.Prom.RemoteWriteURL),
			slog.Bool("tls_insecure", cfg.Prom.TLSInsecure),
			slog.String("note", "URLs hot-reload from system_settings within ~5s; TLS still requires restart"),
		)
	} else {
		log.Warn("prom disabled — push_prom_samples will be silently dropped, query_promql tool not registered, /v1/edges/{id}/metrics returns 501")
	}

	// Build the integration handler now that we know whether prom is wired.
	// promTester is nil when disabled; the handler 503s cleanly in that case.
	var promTester managerserverintegration.PromQuerier
	if promQueryClient != nil {
		promTester = managerserverintegration.AdaptPromQuerier(func(ctx context.Context, expr string, ts time.Time) error {
			_, err := promQueryClient.Query(ctx, expr, ts)
			return err
		})
	}
	// Loki / Tempo URL probes — back the Integrations "测试连接" buttons.
	// They both hit GET <url>/ready with optional basic auth + TLS-skip.
	lokiProbe := managerbizsetting.NewLokiURLProbe(lokiResolver)
	tempoProbe := managerbizsetting.NewTempoURLProbe(tempoResolver)
	// Web search probe — same WebSearchResolver the skill uses, so a
	// passing probe means the skill itself will work.
	webSearchProbe := managerbizsetting.NewWebSearchProbe(managerbizsetting.NewWebSearchResolver(settingSvc))
	integrationHandler = managerserverintegration.NewHandler(grafanaSvc, promTester, lokiProbe, tempoProbe, webSearchProbe)
	integrationHandler.SetLLMRouter(modelView)

	// Prom-backed metric read handler (PR-F replacement for the MySQL
	// fast path). When prom is disabled the handler still installs but
	// returns 501 so the UI can degrade gracefully.
	var metricPromQuerier managerservermetric.PromQuerier
	if promQueryClient != nil {
		metricPromQuerier = promQueryClient
	}
	metricHandler := managerservermetric.NewPromHandler(metricPromQuerier, hostDeviceResolverAdapter{edgeDeviceRepo})

	// Loki query proxy. Enables the in-product Logs page to
	// run LogQL without exposing /loki/* read paths through nginx. The
	// data plane /loki/api/v1/push route stays auth_request-gated for
	// ingest only — for the data-plane-vs-control-plane
	// separation.
	var logsHandler *managerserverlogs.Handler
	if cfg.Logs.URL != "" {
		logsHandler = managerserverlogs.NewHandler(
			pkglogquery.New(cfg.Logs.URL, log.With(slog.String("comp", "logquery"))),
		)
	} else {
		// Loki disabled — handler installs but every route returns 503.
		logsHandler = managerserverlogs.NewHandler(nil)
	}

	// Tempo query proxy. Mirrors the Loki block above — same role for the
	// trace signal. Enables the in-product Traces page to run TraceQL /
	// facet searches without exposing Tempo's /api/* read paths through
	// nginx. The data plane /v1/traces ingest route stays auth_request-
	// gated for OTLP push only —
	var tracesHandler *managerservertraces.Handler
	if cfg.Traces.URL != "" {
		tracesHandler = managerservertraces.NewHandler(
			pkgtracequery.New(cfg.Traces.URL, log.With(slog.String("comp", "tracequery"))),
		)
	} else {
		// Tempo disabled — handler installs but every route returns 503.
		tracesHandler = managerservertraces.NewHandler(nil)
	}

	// Frontierbound service-end SDK: opens a long-lived service connection
	// to the upstream frontier broker (a separate docker container) and
	// installs lifecycle callbacks + reverse-call handlers. aiops tools
	// reuse fbClient.Call to dispatch back to specific edges.
	//
	// OPSKEEPER_FRONTIER_DISABLED=true bypasses the dial entirely — the
	// resulting Client errors all Call/OpenStream/NotifyX with
	// frontierbound.ErrDisabled and is a no-op for Register. Used by the
	// e2e harness so manager can come up without a real broker. The HTTP
	// surface and DB stack are unaffected; edge-tunnel-only features
	// (webssh, edge reverse calls) surface ErrDisabled at the call site.
	var fbClient *managersvcfb.Client
	if cfg.FrontierClient.Disabled {
		log.Warn("frontierbound: disabled (OPSKEEPER_FRONTIER_DISABLED=true) — edge-tunnel features will error at call site")
		fbClient = managersvcfb.NewDisabled(log.With(slog.String("comp", "frontierbound")))
	} else {
		c, err := managersvcfb.New(managersvcfb.Config{
			Addr:        cfg.FrontierClient.Addr,
			ServiceName: cfg.FrontierClient.ServiceName,
		}, log.With(slog.String("comp", "frontierbound")))
		if err != nil {
			log.Error("frontierbound: new client", slog.Any("err", err))
			os.Exit(1)
		}
		fbClient = c
	}
	defer func() {
		if err := fbClient.Close(); err != nil {
			log.Warn("frontierbound: close", slog.Any("err", err))
		}
	}()
	// Back-fill the edge service's tunnel dispatcher now that fbClient
	// exists. Until this point UpgradeAgent surfaced a "not wired" error
	// — by design, because we don't accept HTTP traffic until later.
	edgeSvc.SetEdgeCaller(fbClient)

	// promIngester for the Wiring is typed as the interface; passing a
	// typed-nil *Ingester would be a non-nil interface, so explicitly hand
	// the handler a true nil when Prom is disabled.
	var promWiring managersvcfb.PromwriteIngester
	if promwriteIngester != nil {
		promWiring = promwriteIngester
	}

	// WebSSH plumbing — built before frontierbound.Install so the
	// shell_output / shell_exit edge-to-manager handlers can route
	// pushes through the live router.
	webshellRouter := managerwebshellbiz.NewRouter()
	webshellRouter.WithFanout(wsfanoutWiring, log.With(slog.String("comp", "webshell")))
	wsfanoutWiring.Control().Subscribe(wsfanout.ActionKill, func(ctx context.Context, msg wsfanout.Message) {
		webshellRouter.HandleRemoteKill(ctx, msg.SessionID, msg.Reason)
	})
	webshellAuditRepo := managerwebshelldata.NewRepo(db)

	// Node AI agents: the control plane's view of one PiG agent per node.
	//
	// Built before frontierbound.Install so the agent.event handler can
	// route a node's pushed frames into the fleet. The fleet is the
	// Dialer - its Call is the frontierbound client's Call - so nothing
	// here knows the agent is a subprocess speaking a foreign RPC dialect.
	nodeFleet, ferr := managerbiznodefleet.New(managerbiznodefleet.Options{Dial: fbClient})
	if ferr != nil {
		// Only a nil dial can do this, and fbClient is never nil. Logging
		// rather than returning keeps a wiring mistake from taking down
		// telemetry collection, which does not depend on any of this.
		log.Error("node agent fleet unavailable; the console cannot reach node agents", slog.Any("err", ferr))
	}
	// The fleet is adapted rather than passed: decision 282 turned
	// nodeagent's nine-method dependency on it into a port, and a port may not
	// name the producer's types. See nodeagent_fleet_wiring.go for the two
	// translations that costs.
	nodeAgentSvc, err := managerbiznodeagent.New(managerbiznodeagent.Options{Fleet: nodeAgentFleetAdapter{fleet: nodeFleet}})
	var nodeAgentHandler *managerservernodeagent.Handler
	if err != nil {
		// The console then simply has no node-agent routes. Nodes keep
		// running their agents and keep answering their skill RPCs; what
		// is lost is the console's ability to talk to them, which is a
		// feature rather than the platform.
		log.Error("node agent console surface unavailable", slog.Any("err", err))
	} else {
		nodeAgentHandler = managerservernodeagent.NewHandler(nodeAgentSvc)
	}

	// Edge change event usecase (A.3 follow-up). Receives batches of
	// journald / dockerd / packagemgr events over the tunnel and
	// persists into edge_change_events. The cleanup goroutine trims
	// rows older than 90d on a 1h tick.
	changeEventRepo := manageredgedata.NewChangeEventRepo(db)
	changeEventUC := changeeventbiz.New(changeEventRepo, log.With(slog.String("comp", "changeevent")))
	changeEventCleaner := changeeventbiz.NewCleaner(changeEventUC, log.With(slog.String("comp", "changeevent-cleaner")))
	go changeEventCleaner.Run(rootCtx)

	// The control-plane half of every node's toolset. Built here and
	// filled in below: the aiops registry needs the tunnel client that
	// Install brings up, so the two cannot be constructed in one step.
	agentTools := &agentToolUpcall{
		fleet: nodeFleet,
		// Every tool this channel runs on a node's behalf is recorded
		// here. It is the only place in the control plane that executes
		// something on a node's say-so, and until it wrote a row the
		// answer to "what did this host make us read" lived nowhere
		// (决策 203).
		audit: &agentToolAudit{emitter: auditUC},
	}

	// Plugin releases. Built after the fleet because a release drives the
	// same tunnel the node agents use, and wired into HTTP below. The
	// handler is constructed before the manager so the routes exist even
	// on a manager whose tunnel failed to come up: those endpoints then
	// answer 503 ("not configured") rather than 404, which is a different
	// sentence for an operator.
	pluginReleaseHandler := managerserverplugin.NewHandler(nil)
	pluginFleet := &edgeInventoryFleet{svc: edgeSvc}
	// The same adapter serves both the release lifecycle and the console's
	// "what is this node actually running" read. They share it rather than
	// each building one so a node that answers a release but not an
	// inventory — or the other way round — is impossible by construction
	// rather than by two adapters happening to be configured alike.
	pluginNodeFleet := managersvcplugin.NewNodeFleet(fbClient)
	pluginReleaseMgr := managersvcplugin.NewManager(pluginFleet, pluginNodeFleet,
		log.With(slog.String("comp", "plugin-release"))).
		// The compatibility matrix reads the same edge inventory the
		// release does, so a matrix and a release are looking at one
		// snapshot of the fleet rather than two taken at different moments.
		WithVersions(&edgeVersionInventory{svc: edgeSvc})
	pluginReleaseHandler.SetService(pluginReleaseMgr)
	pluginReleaseHandler.SetInventory(pluginNodeFleet)

	// The release driver. Without it a rolling release only moves when a
	// person presses Advance, so an operator who starts one and walks away
	// leaves a package on the canary and a fleet that will not hear about
	// it. It is built unconditionally and started further down: the
	// release manager has no releases at boot, so a driver running over an
	// empty map costs one map lookup a tick.
	pluginReleaseDriver, err := managersvcplugin.NewDriver(pluginReleaseMgr,
		managersvcplugin.Options{
			Interval:   pluginReleaseDriverInterval,
			StallAfter: pluginReleaseStallAfter,
			Log:        log.With(slog.String("comp", "plugin-release-driver")),
		})
	if err != nil {
		log.Error("plugin release: driver", slog.Any("err", err))
		os.Exit(1)
	}

	// The root side of the cluster channel. Built here rather than next to
	// the routes because it needs the tunnel client, and mounted even when
	// the tunnel is disabled: a root that has lost its way to its children
	// still has to be able to say who it has enrolled and what it last sent
	// them, or an operator's only view of a federation outage is a console
	// with the page missing.
	federation, err := newFederationWiring(fbClient, log.With(slog.String("comp", "federation")))
	if err != nil {
		log.Error("federation: wiring", slog.Any("err", err))
		os.Exit(1)
	}

	// The other side of the same channel, and it needs the plugin fleet
	// above because a child refuses, before any node is asked, to offer a
	// package its root did not publish. nil for every process that is not
	// configured as a child, which is all of them until an operator says
	// otherwise.
	federationChild, err := newFederationChildWiring(cfg, pluginNodeFleet,
		log.With(slog.String("comp", "federation-child")))
	if err != nil {
		log.Error("federation: child wiring", slog.Any("err", err))
		os.Exit(1)
	}
	if federationChild != nil {
		federationChild.Start(rootCtx)
		defer func() {
			if cerr := federationChild.Close(); cerr != nil {
				log.Warn("federation: child channel close", slog.Any("err", cerr))
			}
		}()
	}

	if err := managersvcfb.Install(rootCtx, fbClient, managersvcfb.Wiring{
		EdgeAuthn:      edgeAuthn,
		EdgeUC:         edgeUC,
		MetricIngester: metricIngestSvc,
		PromIngester:   promWiring,
		PluginConfigUC: pluginConfigUC,
		ChangeEventUC:  changeEventUC,
		// AgentEvents routes a node's pushed agent frames to the console
		// that asked for them. Nil-safe: with it unset the node agents
		// still run and still take commands, they just cannot deliver a
		// turn, which the console shows as a conversation with no output.
		AgentEvents: nodeFleet,
		// AgentTools lets a node's agent ask the control plane to run the
		// tools the node cannot: the topology graph and the alert rules.
		AgentTools: agentTools,
		// AutonomyReplay is where a node hands over the decisions it made
		// on its own while the control plane was away, so the chain here —
		// the tamper-evident one, whose key never leaves this process —
		// records what the fleet did during the outage. The node's own
		// spool is its account; this is what makes it evidence.
		AutonomyReplay: managersvcfb.NewAutonomyReplay(auditUC),
		// 决策 126：节点自己写下的账本行进链的最后一跳。与上面那条同源
		// 不同行——自治行是一次自愈决策的十三个字段，而这里的行是节点上
		// 三个不同组件（策略闸门、PiG runstate、插件安装器）各自认为值得
		// 记录的东西，所以它需要自己的转换与自己的形状规则。
		NodeLedger: managersvcfb.NewNodeLedger(auditUC),
		// ModelEndpoint is how a node learns which model endpoint to use
		// without being hand-provisioned. Non-secret: the node presents
		// its own tunnel credential pair to the gateway, so this answer
		// carries only a URL and a slug.
		ModelEndpoint: modelEndpoint,
		// DeviceResolver wires the post-split edge_id → device_id
		// resolution path (push pipeline). The biz junction repo is the
		// source of truth.
		DeviceResolver: edgeDeviceRepo,
		// ClusterLink answers a child cluster's cluster.hello. The
		// binding it makes is the only thing that lets a publish become
		// a push, and it is checked on every publish — a token the root
		// issued is not a binding until the holder has connected.
		ClusterLink: federation.link,
		Log:         log.With(slog.String("comp", "frontierbound")),
	}); err != nil {
		log.Error("frontierbound: install handlers", slog.Any("err", err))
		os.Exit(1)
	}
	// Back-fill the reload notifier now that fbClient is alive — earlier
	// PluginConfigUC was constructed with notifier=nil because frontierbound
	// hadn't been built yet. From here on, mutating plugin config kicks a
	// real-time push to the affected edge.
	pluginConfigUC.SetNotifier(fbClient)
	pluginConfigUC.SetDatabaseMetricsSecretWriter(fbClient)

	// WebSSH HTTP handler — uses fbClient.OpenStream to layer ssh +
	// pty over a raw byte stream into edge:127.0.0.1:22. SSH client
	// runs in the manager; edge is a dumb byte forwarder.
	webshellHandler := managerwebshellserver.NewHandler(
		webshellStreamerAdapter{c: fbClient},
		webshellRouter,
		webshellAuditAdapter{repo: webshellAuditRepo},
		// The device usecase, not edgeDeviceRepo. Both answer the same
		// question from the same junction table — which edge owns a device
		// as its host — and the usecase is the one that states the host
		// relation, so passing the repo made every caller of this port
		// re-choose it. It also meant this handler talked to the store
		// directly: the biz layer was in the dependency graph of main and
		// nowhere else, and a store whose wiring is missing shows up as a
		// nil dereference at the first shell rather than as a wiring error.
		deviceUC,
		// The edge usecase, for the reason the line above gives for the
		// device one. This argument used to be edgeRepo, so the handler
		// asked the GORM store for a node's presence directly and the
		// edge biz layer was bypassed at exactly the one call site that
		// decides whether an operator may open a shell. It answered the
		// same question from the same row, so nothing about the running
		// system changed — but the port it holds is now
		// domain.EdgeStatusQuery, and only the usecase can satisfy that.
		// The repository is not assignable to it, so this line failing to
		// compile is the wiring guard, not a comment (decision 251).
		edgeUC,
		log.With(slog.String("comp", "webshell")),
	)
	webshellHandler.SetAuthz(authzMW)

	// IM bridge admin repo/UC is needed by Settings -> Channels HTTP handlers.
	// The runtime-facing Bridge service still wires later, after aiopsSvc
	// exists.
	if err := managerimbridgedata.Migrate(db); err != nil {
		log.Error("imbridge: migrate failed", slog.Any("err", err))
	}
	imbridgeRepo := managerimbridgedata.New(db)
	imbridgeUC := managerbizimbridge.NewUC(imbridgeRepo)

	// manager/aiops biz + service + server.
	//
	// BudgetChecker wiring: cfg.LLM.DailyTokenLimit (OPSKEEPER_LLM_DAILY_TOKEN_LIMIT,
	// default 0=unlimited) drives an llm.InMemoryBudget that the graph-layer
	// callback chain checks before each ChatModel turn — see Phase 4 cbDeps
	// build below where the checker is set when the limit > 0.
	aiopsRepo := manageraiopsdata.NewBizRepo(db)
	// The observability query backends are microkernel plugins, not three
	// inline fields. Each configured backend is admitted and activated into a
	// control-plane datasource host, and the tool registry reads the resolved
	// Set — so query_promql / query_logql / query_traceql register for exactly
	// the signals a backend was provided for. That is the same conditional
	// registration the three nil checks gave, expressed once, and it is what
	// makes a fourth backend (VictoriaMetrics, Elasticsearch) a new plugin
	// rather than a fourth field here.
	// ONE control-plane kernel host. The observability datasources and any
	// manager-targeted package register into the SAME registry, so the
	// capability inventory answers "what can this deployment reach" in one
	// place rather than one answer per subsystem — and a package's entry
	// sits beside a datasource's entry, on the same rollback path.
	pluginLog := log.With(slog.String("comp", "pluginhost"))
	managerPluginsDir := os.Getenv("OPSKEEPER_MANAGER_PLUGINS_DIR")
	ph := pluginhost.New(managerPluginsDir, notifybiz.Policy(), pluginLog)
	capabilityHandler = managerserversystemhealth.NewCapabilitiesHandler(ph)

	// Which implementation answers the `prom` signal. planPromBackend is the
	// whole of the switch: on the default path it names no third-party package
	// and everything below behaves exactly as it did before the field existed,
	// and on the third-party path it names the package whose signal replaces
	// the first-party one. An unknown value stopped the process back at
	// config load, so reaching here means the value was one of the two.
	promPlan, planErr := planPromBackend(cfg.Prom.Backend)
	if planErr != nil {
		log.Error("prom backend selection", slog.Any("err", planErr))
		os.Exit(1)
	}

	dsBackends := aiopsdatasource.Backends{}
	// PromQuerier is the interface tools/registry takes; passing a typed-nil
	// *Client would yield a non-nil interface and bypass the conditional tool
	// registration, so a disabled backend stays nil all the way through.
	//
	// A third-party backend owns this signal instead: it is admitted and
	// activated below, registering the same `prom` name into the same host.
	// Leaving dsBackends.Prom set as well is not "both" — the registry admits
	// one contribution per signal, so the second Activate returns
	// ErrDuplicate and startup fails. That is the fail-closed behaviour the
	// configuration branch is supposed to have: a wiring mistake surfaces at
	// boot rather than as queries quietly answered by whichever package
	// happened to be registered first.
	if promPlan.ThirdParty == "" && promQueryClient != nil {
		dsBackends.Prom = promQueryClient
	}
	// LogQuerier / TraceQuerier mirror the same pattern: build a client only
	// when the URL is configured.
	if cfg.Logs.URL != "" {
		dsBackends.Logs = pkglogquery.New(cfg.Logs.URL, log.With(slog.String("comp", "aiops-logquery")))
	}
	if cfg.Traces.URL != "" {
		dsBackends.Traces = pkgtracequery.New(cfg.Traces.URL, log.With(slog.String("comp", "aiops-tracequery")))
	}
	// The third-party metrics backend goes in before the first-party three so
	// that the Resolve() inside Activate already sees it. Same kernel host,
	// same admission gate, same rollback path — the only difference is that
	// this one carries a governance manifest loaded from disk and validated
	// against a scope ceiling rather than one synthesised in Go.
	if promPlan.ThirdParty != "" && promQueryClient != nil {
		if vmErr := activateVictoriaMetricsDatasource(ph, cfg, promResolver, log); vmErr != nil {
			log.Error("victoriametrics datasource activation",
				slog.String("plugin", promPlan.ThirdParty),
				slog.Any("err", vmErr))
			os.Exit(1)
		}
		log.Info("prom backend selected",
			slog.String("backend", promPlan.Backend),
			slog.String("query_fallback", promQueryFallback(cfg)),
			// The split is real and mostly invisible: the tool registry now
			// answers from VictoriaMetrics while these surfaces still reach
			// Prometheus directly. Naming them at boot is the only place an
			// operator will see the difference.
			slog.Any("surfaces_still_on_first_party_prometheus", promResidualSurfaceLog()),
			slog.Bool("remote_write_switched", false),
			slog.String("note", "Backend selects the query signal only; remote_write / push_prom_samples still target Prometheus"),
		)
	}
	dsSet, dsErr := aiopsdatasource.Activate(ph.Kernel(), dsBackends)
	if dsErr != nil {
		log.Error("datasource activation", slog.Any("err", dsErr))
		os.Exit(1)
	}
	log.Info("control-plane plugin capabilities",
		slog.Any("plugins", ph.Kernel().Live()),
		slog.Any("kind_counts", ph.Kernel().Inventory().KindCounts),
		slog.Bool("prom", dsSet.Prom() != nil),
		slog.Bool("loki", dsSet.Logs() != nil),
		slog.Bool("tempo", dsSet.Traces() != nil),
	)

	// The manager plugin host: load any manager-targeted packages from the
	// configured directory. This is the control plane's half of the plugin
	// story — the node has always been able to host a package; this lets the
	// manager do the same, through the same manifest and the same gate.
	//
	// The directory is optional and env-gated: a deployment with no
	// third-party manager packages has none, and a missing directory is not
	// an error (it is the default state). A package whose manifest is above
	// the control-plane ceiling, or aimed at an edge, is reported and
	// skipped rather than stopping the others.
	if dir := managerPluginsDir; dir != "" {
		if _, statErr := os.Stat(dir); statErr == nil {
			rep, loadErr := ph.Load(context.Background())
			if loadErr != nil {
				log.Error("manager plugin load", slog.String("dir", dir), slog.Any("err", loadErr))
			} else {
				log.Info("manager plugins loaded",
					slog.String("dir", dir),
					slog.Any("activated", rep.Activated),
					slog.Any("skipped", rep.Skipped),
					slog.Any("no_activator", rep.NoActivator),
					slog.Int("refused", len(rep.Refused)),
				)
			}
		} else {
			log.Warn("manager plugin directory does not exist", slog.String("dir", dir))
		}
	}

	// The six built-in notification channels join the same host as the
	// third-party packages, and they join it LAST: a third-party variant of
	// a channel type is already registered by the time the first-party
	// package tries, so the first-party package stands aside and the
	// deployment gets the variant. The order is the contract, not an
	// accident of where this call sits.
	//
	// The call is unconditional: the channels are the default deployment's
	// notification path, and a deployment with no third-party packages still
	// has six channels.
	//
	// A failure here is fatal. Six channels quietly becoming five — because
	// one of them was refused by a ceiling, a scope or a manifest check —
	// while the boot log looks healthy is exactly the state this call
	// exists to prevent, so the process stops instead.
	if _, notifyErr := notifybiz.Wire(ph.Kernel(), notifybiz.Builtins(), pluginLog); notifyErr != nil {
		log.Error("notification channel activation", slog.Any("err", notifyErr))
		os.Exit(1)
	}

	// The env-config notification router builds each configured channel
	// through the channel view Wire just installed — the eager
	// NewRouterFromSpecs call resolves every spec at construction, so
	// this must sit after Wire or config-file channels resolve against
	// no view and get skipped (the B3 slice moved it here for exactly
	// that reason; under B2 the legacy-map fallback masked the gap).
	notifyRouter := notify.NewFromConfig(cfg.Notification, log.With(slog.String("comp", "notify")))

	alertSvc := managersvcalert.New(alertUC, alertRepo, notifyRouter, log.With(slog.String("comp", "alert-svc")))
	// Wire the read-only preview clients (Prom range + Loki range). Each
	// is optional — when nil, the corresponding kind returns skipped_reason
	// instead of a hard error. Built before the AIOps runtime so
	// conversational draft tools can reuse the same service path.
	{
		previewDeps := managerbizalert.PreviewDeps{}
		if promQueryClient != nil {
			previewDeps.Prom = promQueryClient
		}
		if cfg.Logs.URL != "" {
			previewDeps.Log = pkglogquery.New(cfg.Logs.URL, log.With(slog.String("comp", "alert-preview-log")))
		}
		alertSvc.SetPreviewDeps(previewDeps)
	}
	// The one tool-registry wiring for this binary, as a value rather than
	// as a constructor call: the fields that exist now are filled now, and
	// the ones that only exist after the approval queue, the alert channel
	// store and the LLM client are filled further down. See
	// cmd/opskeeper/toolwiring.go for why it is a value.
	toolWiring := toolRegistryWiring{
		Caller:  fbClient,
		Edges:   edgeUC,
		Devices: deviceUC,
		Prom:    dsSet.Prom(),
		Logs:    dsSet.Logs(),
		Trace:   dsSet.Traces(),
		Alerts:  alertUC,
		Log:     log,
	}
	toolsReg := toolWiring.buildRegistry()
	agentTools.reg = toolsReg
	repairPreviewRepository := repairpreviewcontrol.NewSQLRepository(db)
	hitlProposalRepo := managerdatahitlstore.NewRepo(db)
	hitlProposalSvc := managerbizhitl.NewService(hitlProposalRepo)
	hitlProposalHandler := managerserverhitl.NewHandler(hitlProposalSvc)
	// 托管拨测切片：托管平台例行拨测（执行层产信号，paperclip 只消费契约；
	// 定位修正：例行证书/拨测属运营层例行，执行归 opskeeper，决策面只见周期流程审批）
	if patrolTargets := managerbizhitl.ParsePatrolTargets(os.Getenv("OPSKEEPER_PATROL_TARGETS")); len(patrolTargets) > 0 {
		go managerbizhitl.PatrolUplinkLoop(context.Background(), managerserverhitl.PatrolUplinkFromEnv(log), patrolTargets, patrolIntervalFromEnv(), log)
		log.Info("hitl: managed patrol uplink started", "targets", len(patrolTargets))
	}
	toolWiring.RecoveryAudit = hitlRecoveryAuditRepo{repo: hitlProposalRepo}
	toolWiring.RepairPreview = repairpreviewcontrol.NewGate(
		repairPreviewRepository,
		strings.TrimSpace(os.Getenv("OPSKEEPER_REPAIR_PREVIEW_WORKLOAD_FINGERPRINT")),
	)
	hostFixtureURL := strings.TrimSpace(os.Getenv("OPSKEEPER_HOST_FIXTURE_URL"))
	hostFixtureToken := strings.TrimSpace(os.Getenv("OPSKEEPER_HOST_FIXTURE_TOKEN"))
	if hostFixtureURL != "" || hostFixtureToken != "" {
		if hostFixtureURL == "" || hostFixtureToken == "" {
			log.Error("host fixture client config requires both URL and token")
			os.Exit(1)
		}
		toolWiring.HostTerminator = aiopshost.NewHostFixtureClient(hostFixtureURL, hostFixtureToken)
	}
	poolFixtureURL := strings.TrimSpace(os.Getenv("OPSKEEPER_POOL_FIXTURE_URL"))
	poolFixtureToken := strings.TrimSpace(os.Getenv("OPSKEEPER_POOL_FIXTURE_TOKEN"))
	var demoScenarioHandler *managerserverdemo.Handler
	// repair-preview executor 提升到外层作用域：runtime-task worker 面
	// （§2.4）按 env 复用同一实例——只包不改造（ADR D-6），worker handler
	// 与 demo 工作流共用一个执行器与同一份幂等绑定。
	var previewExecutor *managerbizdemo.RepairPreviewExecutor
	var previewFingerprint string
	if poolFixtureURL != "" || poolFixtureToken != "" {
		if poolFixtureURL == "" || poolFixtureToken == "" {
			log.Error("pool fixture client config requires both URL and token")
			os.Exit(1)
		}
		toolWiring.PoolRecovery = recovery.NewPoolFixtureClient(poolFixtureURL, poolFixtureToken)
	}
	demoAPIToken := strings.TrimSpace(os.Getenv("OPSKEEPER_DEMO_API_TOKEN"))
	if poolFixtureURL != "" && poolFixtureToken != "" && demoAPIToken != "" {
		workflowPublisher, err := managerbizdemo.WorkflowPublisherFromEnv()
		if err != nil {
			log.Error("demo workflow authority publisher config invalid", slog.Any("err", err))
			os.Exit(1)
		}
		expectedReplayProfile := strings.TrimSpace(os.Getenv("OPSKEEPER_REPAIR_PREVIEW_WORKLOAD_FINGERPRINT"))
		previewFingerprint = expectedReplayProfile
		previewExecutor, err = managerbizdemo.NewRepairPreviewExecutor(
			strings.TrimSpace(os.Getenv("OPSKEEPER_REPAIR_PREVIEW_DSN")),
			strings.TrimSpace(os.Getenv("OPSKEEPER_REPAIR_PREVIEW_WORKLOAD_PATH")),
			expectedReplayProfile,
			repairPreviewRepository,
		)
		if err != nil {
			log.Error("demo repair preview executor config invalid", slog.Any("err", err))
			os.Exit(1)
		}
		demoRepo := managerdemodata.NewRepo(db)
		demoScenarioUsecase := managerbizdemo.NewUsecaseWithPreviewWorkflow(
			demoRepo, alertRepo, managerbizdemo.NewPoolFixtureClient(poolFixtureURL, poolFixtureToken),
			repairPreviewRepository,
			expectedReplayProfile,
			workflowPublisher,
		)
		demoScenarioUsecase.SetPreviewExecutor(previewExecutor)
		// Decision 113: the alert ingest path asks "does this firing belong
		// to a running scenario?" through a port, and the scenario owner
		// answers. The connection is made here, at the composition root,
		// and only when the demo is actually configured — which is exactly
		// when the hardcoded branch in the alert store used to find rows.
		// Both halves of the dependency are set together so a half-wired
		// scenario (a usecase with no storage) is impossible.
		demoScenarioUsecase.SetFiringCorrelationRepository(demoRepo)
		alertUC.SetFiringCorrelator(demoScenarioUsecase)
		archiveTenantID := strings.TrimSpace(os.Getenv("OPSKEEPER_DEFAULT_INCIDENT_TENANT_ID"))
		if archiveTenantID == "" {
			archiveTenantID = "1"
		}
		demoScenarioUsecase.SetArchiveWriter(incidentcontrol.NewSQLRepository(db), archiveTenantID)
		go demoScenarioUsecase.RunExpirySweeper(
			rootCtx, 30*time.Second, log.With(slog.String("comp", "demo-expiry-sweeper")),
		)
		demoScenarioHandler = managerserverdemo.NewHandler(managersvcdemo.NewService(demoScenarioUsecase), demoAPIToken)
	} else if demoAPIToken != "" {
		log.Warn("demo scenario API disabled: pool fixture URL/token is required")
	}
	// Runtime-task worker 面（runtime-management-gap §2.4+§2.5，ADR
	// D-6/D-7）：默认（OPSKEEPER_RUNTIME_TASK_WORKERS 空）零 worker、零
	// goroutine。previewExecutor 是上面 demo 段已建好的实例——只包不
	// 改造（worker handler 与 demo 工作流共用同一执行器与幂等绑定）；
	// demo 未配置时 worker 仍可启用，只是少挂 repair-preview handler。
	// ledger 只读：桥经 state.Manager 的 LookupIncident/Get 面读，一个
	// 字节不写（runtimemgmt_worker_wiring_test.go 双读断言）。
	runtimeTaskAsm := assembleRuntimeTaskWorkers(
		db, previewExecutor, previewFingerprint,
		agentteamsstate.NewManager(agentteamsLedgerPath()),
		os.Getenv,
	)
	if runtimeTaskAsm != nil {
		log.Info("runtime task workers enabled",
			slog.String("worker", bizruntimemgmt.FormatWorkerID(workerNameManager)),
			slog.Bool("agentteams_bridge", runtimeTaskAsm.Bridge != nil))
		go runtimeTaskAsm.Run(rootCtx, log.With(slog.String("comp", "runtime-task-workers")))
	}
	toolWiring.PluginConfig = pluginConfigUC
	gitArtifacts, err := newGitArtifactRuntime(os.Getenv("OPSKEEPER_GIT_ARTIFACT_STORE_PATH"), log)
	if err != nil {
		log.Error("git-artifact runtime init failed", slog.Any("err", err))
		os.Exit(1)
	}
	defer func() {
		if closeErr := gitArtifacts.Close(); closeErr != nil {
			log.Error("git-artifact runtime close failed", slog.Any("err", closeErr))
		}
	}()
	toolsReg.AppendExternalBaseTool(gitArtifacts.tool)
	toolWiring.ConfigManager = newAlertRuleManager(alertSvc)
	// query_change_events (HLD-013 Phase 2) — RCA "what changed near T".
	// *audit.Usecase satisfies aiopstools.AuditLister via ListChanges.
	toolWiring.AuditLister = auditUC
	// A.3 follow-up: feed the edge changewatcher side of query_change_events.
	toolWiring.EdgeChanges = changeEventUC
	// Populate deployment-level facts for the get_topology tool. Channel
	// counter pulls from the alert repo's enabled-channel listing so the
	// number reflects what notify_router actually fans out to.
	toolWiring.TopologyInfo = aiopstools.TopologyInfo{
		ManagerVersion:     version,
		ConfiguredPromURL:  cfg.Prom.QueryURL,
		ConfiguredLokiURL:  cfg.Logs.URL,
		ConfiguredTempoURL: cfg.Traces.URL,
		ChannelCounter: func(ctx context.Context) (int, error) {
			rows, err := alertRepo.ListEnabledChannels(ctx)
			if err != nil {
				return 0, err
			}
			return len(rows), nil
		},
	}
	// Wire the topology graph usecase so expand_topology /
	// find_topology_node show up in the BaseTool roster. nil-safe — the
	// two BaseTools are gated on this exact field.
	// The port is an interface now, so a bare `&adapter{uc: nil}` would
	// satisfy the nil check that gates the two BaseTools and then panic on
	// first use. Guard at the one place the concrete usecase is in hand.
	if topologyUC != nil {
		toolWiring.TopologyGraph = &topologyGraphAdapter{uc: topologyUC}
	}
	aiopsAgent := aiopsagent.New(
		llmClient,
		toolsReg,
		aiopsRepo,
		aiopsagent.Config{Model: cfg.OpenAI.Model, Temperature: 0.1, MaxIterations: 30},
		log,
	)
	aiopsUsage := managerbizaiops.NewUsageUsecase(aiopsRepo, log)

	// The PiG-backed agent kernel, and the default is the embedded SDK.
	//
	// Unset means "nobody chose", which is the product's decision to make
	// and it is PiG's coding.Session (decision 171). A value we cannot read
	// means "somebody chose something we do not know", which is not ours to
	// overrule — that falls back to the pre-2.0 loop and says so here, in
	// the log, at the one moment an operator can still see it.
	//
	// The old "graph" spelling is retired but still accepted, and resolves
	// to the same kernel as "pig".
	// When the env is set we build:
	//   - RoutingChatModel (PR-1) wrapping the existing llmRouter, one
	//     per provider id ("openai" | "anthropic" | "zhipu" | "gemini").
	//   - Decorated BaseTool slice via Registry.BuildBaseTools +
	//     AppendHostFilesTools, then Wrap'd with the standard chain.
	//   - SkillRegistry / AgentRegistry from ./skills + ./agents
	//     (silent on missing dirs — fresh installs boot fine).
	//   - chatruntime.Runtime, the cutover entry the service routes to.
	// Mismatch / build errors fall back to legacy with a logged warning.
	rawKernel := strings.TrimSpace(os.Getenv("OPSKEEPER_AGENT_KERNEL"))
	kernel := managersvcaiops.ParseKernel(rawKernel)
	if rawKernel != "" && !managersvcaiops.IsKnownKernel(rawKernel) {
		log.Warn("aiops: OPSKEEPER_AGENT_KERNEL is not a kernel this build knows; "+
			"staying on the pre-2.0 loop rather than guessing",
			slog.String("value", rawKernel),
			slog.String("known", "legacy|graph|pig|pig-sdk"))
	}
	log.Info("aiops agent kernel selected",
		slog.String("kernel", string(kernel)),
		slog.Bool("defaulted", rawKernel == ""))

	// Knowledge base + git-repo integration (RAG Phase-1). Wire BEFORE
	// buildAIOpsRuntime so the BaseTool bag picks up query_knowledge —
	// SetKnowledgeSearcher only affects subsequent BuildBaseTools calls.
	if err := managerknowledgedata.Migrate(db); err != nil {
		log.Error("knowledge: migrate failed", slog.Any("err", err))
	}
	knowledgeRepo := managerknowledgedata.New(db)
	// Embedding provider — defaults to OpenAI-compatible API
	// (works for OpenAI, GLM, Qwen, DeepSeek). Falls back to the
	// existing OPENAI_API_KEY when OPSKEEPER_EMBEDDING_API_KEY is empty
	// (most operators just have one provider configured).
	embAPIKey := os.Getenv("OPSKEEPER_EMBEDDING_API_KEY")
	if embAPIKey == "" {
		embAPIKey = cfg.OpenAI.APIKey
	}
	embBaseURL := os.Getenv("OPSKEEPER_EMBEDDING_BASE_URL")
	if embBaseURL == "" {
		embBaseURL = cfg.OpenAI.BaseURL
	}
	embDim := 1536
	if v := os.Getenv("OPSKEEPER_EMBEDDING_DIM"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			embDim = n
		}
	}
	embedder, embErr := embedding.New(embedding.Config{
		Provider: os.Getenv("OPSKEEPER_EMBEDDING_PROVIDER"),
		Model:    os.Getenv("OPSKEEPER_EMBEDDING_MODEL"),
		BaseURL:  embBaseURL,
		APIKey:   embAPIKey,
		Dim:      embDim,
		Log:      log.With(slog.String("comp", "embedding")),
	})
	var (
		knowledgeUC *managerbizknowledge.Usecase
		// qdrantClient 在更广作用域声明，供 chatdiagnose KB wire-up 复用
		//（core/manager/data/chatdiagnose/store.NewQdrantPatternRepo 需要同一个 client）
		qdrantClient qdrantx.Store
		// qdrantURL 只在 qdrant 后端下有值；内嵌后端没有外部服务，
		// systemhealth 靠 VectorBackend 判断是否还需要探测它。
		qdrantURL string
	)
	// 两种后端实现同一个端口（qdrantx.Store），由 vecstore 注册表按名字构建：
	// 默认（未设置 OPSKEEPER_VECTOR_BACKEND）是外部 qdrant，可被多副本共享；
	// chromem 是内嵌后端，让全新 checkout 无需任何外部服务。第三个后端是
	// 向注册表登记一个工厂，不是在这里加一个新分支。
	qdrantURL = os.Getenv("OPSKEEPER_QDRANT_URL")
	if qdrantURL == "" {
		qdrantURL = "http://qdrant:6333"
	}
	vectorBackend := cfg.Vector.Backend
	if vectorBackend == "" {
		vectorBackend = "qdrant"
	}
	vec, vecErr := vecstore.Build(vectorBackend, vecstore.Config{
		QdrantURL:  qdrantURL,
		ChromemDir: cfg.Vector.ChromemDir,
	}, log.With(slog.String("comp", "vector")))
	if vecErr != nil {
		log.Error("knowledge: open vector store",
			slog.String("backend", vectorBackend), slog.Any("err", vecErr))
		os.Exit(1)
	}
	qdrantClient = vec
	log.Info("knowledge: vector store enabled",
		slog.String("backend", vectorBackend),
		slog.String("url", qdrantURL),
		slog.String("dir", cfg.Vector.ChromemDir))
	{
		// Build with a nil embedder when one isn't configured — the
		// usecase exposes read paths (ListDocs/Repos/GetDoc/ListPaths)
		// and gates write paths (CreateManualDoc/Sync/Search) on
		// embed != nil so the SPA's 知识库 / 代码仓库 pages render on
		// fresh install instead of 404'ing. Operator configures
		// OPSKEEPER_EMBEDDING_API_KEY later → writes unblock without
		// restart-of-stack (only the manager needs the key on boot).
		var maybeEmbedder embedding.Embedder
		if embErr != nil {
			log.Warn("knowledge: embedder unavailable — reads enabled, writes disabled",
				slog.Any("err", embErr))
		} else {
			maybeEmbedder = embedder
		}
		uc, kErr := managerbizknowledge.New(rootCtx, knowledgeRepo, qdrantClient, maybeEmbedder,
			os.Getenv("OPSKEEPER_KNOWLEDGE_REPO_DIR"),
			log.With(slog.String("comp", "knowledge")))
		if kErr != nil {
			log.Warn("knowledge: usecase build failed", slog.Any("err", kErr))
		} else {
			knowledgeUC = uc
			knowledgeUC.WithRecallRepository(incidentcontrol.NewSQLRepository(db))
			toolWiring.Knowledge = knowledgeUC
			// GitHub-PAT-via-GIT_ASKPASS resolver wiring
			// removed. SSH-style repos use ssh_identities; HTTPS auth
			// returns in P3 via credential.helper.
			// Built-in vault seed (ADR-029) — default-on, source fixed to the
			// snapshot embedded in the binary (go:embed). The source is NOT
			// operator-configurable: the old OPSKEEPER_BUILTIN_VAULT_URL "point it at a
			// git mirror" path was removed because it registered the vault as
			// a knowledge_repos row and leaked it into the 代码仓库 / Repos
			// list — Repos is for user code the Agent analyzes, never platform
			// content. Set OPSKEEPER_BUILTIN_VAULT_SEED=off to skip seeding (tests).
			//
			// Why default-on: empty knowledge bases at first boot were
			// repeatedly mistaken for "RAG broke" — the operator expects at
			// least the platform playbooks to be there. The background sync
			// must not stall the HTTP listener, so it runs in a goroutine and
			// only when the vault isn't already indexed. The Knowledge page's
			// 内置知识库 sync button re-runs the same SyncBuiltinVault path on demand.
			if seed := strings.TrimSpace(os.Getenv("OPSKEEPER_BUILTIN_VAULT_SEED")); seed == "-" || strings.EqualFold(seed, "off") {
				log.Info("knowledge: built-in vault seed disabled via env")
			} else {
				// Migrate away any legacy vault repo row (pre-ADR-029 installs
				// seeded the vault AS a repo) so it stops lingering in Repos.
				if purged, pErr := knowledgeUC.PurgeBuiltinVaultRepo(rootCtx); pErr != nil {
					log.Warn("knowledge: purge legacy vault repo", slog.Any("err", pErr))
				} else if purged {
					log.Info("knowledge: migrated built-in vault off the repos table")
				}
				go func() {
					syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
					defer cancel()
					if migrated, mErr := knowledgeUC.MigrateBuiltinVaultTenantScope(syncCtx); mErr != nil {
						log.Warn("knowledge: migrate built-in vault tenant scopes", slog.Any("err", mErr))
					} else if migrated {
						log.Info("knowledge: built-in vault tenant scopes migrated to global")
					}
					if knowledgeUC.HasVaultDocs(syncCtx) {
						log.Info("knowledge: built-in vault already indexed — skipping boot sync")
						return
					}
					if n, src, sErr := knowledgeUC.SyncBuiltinVault(syncCtx); sErr != nil {
						log.Warn("knowledge: initial vault sync failed — operator can retry from UI",
							slog.Any("err", sErr))
					} else {
						log.Info("knowledge: initial vault sync ok",
							slog.Int("file_count", n), slog.String("source", src))
					}
				}()
			}
		}
	}

	// AgentRegistry + SkillRegistry are loaded UNCONDITIONALLY from
	// ./agents + ./skills + the marketplace root. They're metadata — a
	// persona description is just YAML+markdown — so the /v1/agents
	// endpoint should populate even when the chat runtime can't build
	// (no LLM provider configured yet, etc). This also lets the SPA
	// render the assistant list on a fresh install so the operator can
	// browse personas before wiring up a provider.
	//
	// buildAIOpsRuntime now consumes these registries instead of
	// building its own; the chat coordinator + worker dispatch references
	// the same in-memory instances we hand to aiopsHandler below.
	bootstrapSkillReg, bootstrapAgentReg := loadBootstrapRegistries(log, modelView)

	var (
		aiopsRuntime managersvcaiops.RuntimeHandler
		// chatRT keeps the concrete runtime handle so the ADR-026
		// self-obs sampler ticker (eg.Go in the goroutine wiring below)
		// can call CountWorkersByStatus. The interface-typed
		// aiopsRuntime is what the chat service consumes.
		chatRT *aiopschatruntime.Runtime
	)
	// Kernel gate for the PiG loop: mutating calls whose approval is already
	// owned by the tool itself run, everything else is asked through the
	// human inbox. Built before the runtime because the runtime's kernel
	// needs it, and extended at the MCP registrar below, where those tools
	// and their risk classes are created.
	kernelGate := agentkernel.NewDeferredGate(
		agentkernel.NewInboxGate(NewInboxUsecase(approvalUC)),
		selfSettledToolNames(),
	)

	// readerGate is the reader-tier gate the console tool chain passes
	// through. It is declared here and assigned below, next to the label
	// store it reads: main builds the chat runtime before Data-Guard is
	// assembled, so the two halves of the answer do not exist at the same
	// moment as the question. Nil here is "no tiers configured", and the
	// chain runs ungated in that case.
	var readerGate ports.SensitivityGate
	// ai-usage-identity C 组：装配 ai-budget 环（评估器 tick / 告警 / 提案 /
	// 审批执行器），先于 runtime——kernel 要拿它的门。管理路由在路由区挂
	// （那里才有 handler 与 protected）。
	budgetWiring := assembleBudgetLoop(db, dailyBudget, approvalUC, alertUC, rootCtx, cfg, log)
	// ai-observability 4.6：成本环比异常检测循环（24h 窗口对 7 日日均基线；
	// 超阈值走同一个 alert 闭环）。detector 自身无 goroutine，循环在此启动。
	startCostAnomalyLoop(rootCtx, db, alertUC, cfg, log)
	if kernel.UsesChatRuntime() {
		rt, rterr := buildAIOpsRuntime(rootCtx, cfg, llmClient, toolsReg, aiopsRepo, fbClient, edgeUC, deviceUC, reg, log, bootstrapSkillReg, bootstrapAgentReg, llmSettingsResolver, kernelWiring{
			Kernel:                 kernel,
			Models:                 modelRegistry,
			Gate:                   kernelGate,
			Audit:                  auditUC,
			PiGRuntime:             pigRuntime,
			Sensitivity:            readerGate,
			StreamOptionsDecorator: modelRegistry.StreamOptionsDecorator(),
		}, dailyBudget, chatUsageObserver, budgetWiring)
		if rterr != nil {
			log.Warn("aiops runtime build failed — falling back to legacy kernel", slog.Any("err", rterr))
			kernel = managersvcaiops.KernelLegacy
		} else {
			aiopsRuntime = rt
			chatRT = rt
			// — wire the coordinator-only AgentTool /
			// SendMessage / TaskStop trio. Two-step because of the
			// chicken-and-egg: those tools take the Runtime as their
			// spawner, but the Runtime was already built above with the
			// regular tool bag. We now (a) plug the spawner into the
			// Registry so BuildBaseTools yields the 3 new tools, then
			// (b) wrap them through the standard decorator chain, then
			// (c) bolt them onto the Runtime's tool bag so the
			// coordinator graph sees them. Workers don't observe these
			// — chatruntime.filterToolsForAgent strips them
			// unconditionally via coordinatorOnlyTools (see
			// chatruntime/worker.go).
			toolWiring.WorkerSpawner = chatruntimeSpawnerShim{rt: rt}
			toolWiring.Subagents = agentRegistryShim{inner: rt.AgentRegistry()}
			// SendMessage / TaskStop are control-plane micro-ops; 15s
			// is plenty. AgentTool is the odd one out: synchronous
			// dispatch blocks until the worker LLM finishes its full
			// ReAct loop, which can legitimately take 60-120s on
			// non-trivial diagnoses. Use a separate deps with a much
			// larger timeout so AgentTool isn't killed mid-worker —
			// without this, every dispatch returns "tool timed out
			// after 15s" and the coordinator loops trying to
			// re-dispatch.
			coordDepsFast := aiopstoolsdec.Deps{
				Timeout:    15 * time.Second,
				Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
				Registerer: reg,
			}
			coordDepsDispatch := aiopstoolsdec.Deps{
				Timeout:    180 * time.Second,
				Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
				Registerer: reg,
			}
			wrappedCoord := []aiopstoolsbase.BaseTool{
				aiopstoolsdec.Wrap(aiopstools.NewAgentTool(chatruntimeSpawnerShim{rt: rt}, agentRegistryShim{inner: rt.AgentRegistry()}, log), coordDepsDispatch),
				aiopstoolsdec.Wrap(aiopstools.NewSendMessageTool(chatruntimeSpawnerShim{rt: rt}, log), coordDepsFast),
				aiopstoolsdec.Wrap(aiopstools.NewTaskStopTool(chatruntimeSpawnerShim{rt: rt}, log), coordDepsFast),
			}
			rt.AppendToolBag(wrappedCoord)
			log.Info("aiops runtime wired",
				slog.Int("tool_count", rt.ToolCount()),
				slog.Any("tool_names", rt.ToolNames(rootCtx)),
			)
		}
	}

	aiopsSvc := managersvcaiops.NewWithKernel(aiopsAgent, aiopsRuntime, kernel, aiopsRepo, aiopsUsage, log)
	aiopsHandler := managerserveraiops.NewHandler(aiopsSvc)

	// 跨副本 fan-out 注入（platform-base-ha §6 拼图）
	aiopsSvc.WithFanout(wsfanoutWiring)
	wsfanoutWiring.Control().Subscribe(wsfanout.ActionStop, aiopsSvc.HandleRemoteStop)

	// IM bridge: multi-turn chat via Feishu (S1) / DingTalk
	// (S2 follow-up). Inbound webhooks land outside the bearer-auth
	// group; signature verification is enforced inside the handler.
	// Threads map to opskeeper chat_sessions owned by a dedicated
	// service account — restricted to role=user / is_superuser=false
	// (S-2 of marketplace-imbridge-fail-closed). The old wiring hardcoded
	// user_id=1, the bootstrap superuser, which made every group message
	// run with full admin authority on the tool surface. Failure to
	// resolve the service account DISABLES the IM bridge (fail closed):
	// no webhook route, no stream supervisor. The rest of the manager
	// keeps running — monitoring/alerting do not depend on IM.
	var imbridgeHandler *managerserverimbridge.Handler
	imBridgeServiceUserID, svcErr := userUC.EnsureIMBridgeServiceUser(rootCtx)
	if svcErr != nil {
		log.Error("imbridge disabled: cannot ensure service account",
			slog.Any("err", svcErr),
			slog.String("hint", "check DB connectivity and that the users table is writable; the IM bridge stays off until it is"))
	} else {
		imbridgeAgentAdapter := newImbridgeAgentAdapter(aiopsSvc, imBridgeServiceUserID.ID, llmSettingsResolver, log)
		imbridgeSvc := managerbizimbridge.NewBridge(imbridgeRepo, imbridgeAgentAdapter, imBridgeServiceUserID.ID, log)
		imbridgeHandler = managerserverimbridge.NewHandler(imbridgeSvc, imbridgeRepo, imbridgeUC, log)

		// Stream supervisor: long-connection mode. Runs one
		// goroutine per (enabled, stream-mode) ImApp; reconciles every
		// 30s against the DB. Factories are registered separately so we
		// don't drag in the Feishu / DingTalk SDKs from this file —
		// they live under core/manager/biz/imbridge/provider/{feishu,
		// dingtalk}/stream and self-register via stream_supervisor.go's
		// RegisterFactory hook. Without a factory the supervisor just
		// logs "no factory for provider — skipping" and the webhook path
		// is still available as fallback.
		imbridgeStreamSupervisor := managerbizimbridge.NewStreamSupervisor(imbridgeRepo, imbridgeSvc, log)
		// Register the Feishu long-connection factory; DingTalk lands in
		// Without registration the supervisor logs "no
		// factory for provider — skipping" and the webhook path still
		// works as fallback.
		imbridgeStreamSupervisor.RegisterFactory("feishu", managerbizimbridgefeishu.NewStreamFactory(log))
		// Telegram is stream-only (getUpdates long-poll, outbound → proxy-
		// friendly behind GFW). Sender allowlist enforced in the provider
		// (ADR-031).
		imbridgeStreamSupervisor.RegisterFactory("telegram", managerbizimbridgetelegram.NewStreamFactory(log))
		// Slack is stream-only via Socket Mode (outbound WebSocket → same
		// proxy-friendly philosophy as Telegram getUpdates). Allowlist
		// enforced in the provider so a misconfigured open workspace can't
		// turn the agent into an LLM toy for random members.
		imbridgeStreamSupervisor.RegisterFactory("slack", managerbizimbridgeslack.NewStreamFactory(log))
		go imbridgeStreamSupervisor.Run(rootCtx)
	}

	// @-mention search backend (HLD: ChatInput @-popover). Wires
	// device + alert biz + Loki client. Any nil dep just means that
	// type returns no results — graceful for deployments without Loki
	// or with the alert bounded context disabled.
	var mentionLogClient *pkglogquery.Client
	if cfg.Logs.URL != "" {
		mentionLogClient = pkglogquery.New(cfg.Logs.URL, log.With(slog.String("comp", "mention-logquery")))
	}
	mentionSearcher := managerbizaiopsmentions.New(deviceUC, alertUC, mentionLogClient)
	aiopsHandler.SetMentionSearcher(mentionSearcher)
	// Provider catalog → /v1/aiops/models. The router has the canonical
	// list; the handler reads from it via a narrow interface so wiring
	// stays one-way.
	aiopsHandler.SetModelCatalog(modelView)
	// LLM client for /v1/aiops/query-translate (NL → LogQL/TraceQL/PromQL).
	// Optional helper — endpoint 503s when nil; SPA hides the ✨ button.
	aiopsHandler.SetLLMClient(llmClient)
	// Agent persona inventory → /v1/agents. We use the bootstrap
	// registry directly so the SPA's assistant list renders even when
	// the graph runtime didn't build (no LLM provider yet on fresh
	// install). Chat dispatch still 503s in that case; reading personas
	// doesn't need a chat runtime.
	if bootstrapAgentReg != nil {
		aiopsHandler.SetAgentLister(bootstrapAgentReg)
		// Phase-3 user-defined personas — CRUD + DB persistence + live
		// registry mutation. Hydrate registry from DB on boot so
		// persisted user agents survive restarts. Wires regardless of
		// kernel.
		userAgentRepo := manageraiopsdata.NewUserAgentRepo(db)
		userAgentSvc := managersvcaiops.NewUserAgentService(userAgentRepo, bootstrapAgentReg,
			log.With(slog.String("comp", "user-agent")))
		userAgentSvc.SetBindingCatalog(modelView)
		if hErr := userAgentSvc.HydrateRegistry(rootCtx); hErr != nil {
			log.Warn("user-agent: hydrate registry failed", slog.Any("err", hErr))
		}
		aiopsHandler.SetUserAgentManager(userAgentSvc)
	}
	// Hand the agent the mention resolver so @-mentions get inlined
	// into the user message prelude on each Run. The agent uses its
	// own Mention type to keep the agent package dep-light; an adapter
	// shuttles between the two shapes here at the wiring site.
	aiopsAgent.SetMentionResolver(mentionResolverAdapter{inner: mentionSearcher})
	// ai-session-audit (tasks 3.1/3.2 integration): the trace read
	// surface auto-wired through NewHandler's TraceService check needs
	// its dump seam filled in — the reader (storage wave, SINK) and the
	// live flag provider (settings). Both nil-safe: unwired reads as
	// flag-off, the dump endpoint 404s, trace capabilities report
	// dump_enabled=false. The flag provider re-reads the setting per
	// request so an admin flip takes effect without a restart, matching
	// the hook-side re-check on the capture path.
	aiopsSvc.SetDumpReader(managersvcaiops.NewServiceDumpReader(manageraiopsdata.NewCallDumpRepo(db)))
	aiopsSvc.SetDumpFlagProvider(settingSvc.AgentCallDumpEnabled)
	// ai-observability observation surface (tasks 2.1/3.1/3.3/3.4): the
	// session/provider query endpoints read the ledger through these two
	// adapters and the live llmpig directory. Registry is the model picker's
	// own view — the ledger's provider_id and the picker's id are the same
	// vocabulary, so archived/renamed providers stay readable. All nil-safe:
	// unwired, the routes answer 501.
	aiopsSvc.SetSessionReader(usageObservationSessionReader{repo: manageraiopsdata.NewUsageRecordRepo(db)})
	aiopsSvc.SetProviderHealthReader(usageObservationHealthReader{repo: manageraiopsdata.NewUsageRecordRepo(db)})
	aiopsSvc.SetProviderRegistry(usageObservationRegistry{view: modelView})
	// ai-observability 5.2: the gateway pushes usage through the same
	// ledger writer (source=higress, consumer dimension).
	if usageReporter != nil {
		aiopsSvc.SetUsageReporter(usageReporter)
	}
	// ai-observability 7.1：AI 观测事件作为告警源进现有事件闭环——供应商
	// 不可达（持续阈值）与会话失败率，共用 alertUC；成本异常源见 4.6 的
	// cost_anomaly_wiring.go。
	startAIAlertLoops(rootCtx, db, aiopsSvc, alertUC, cfg, log)
	// Mirror the same wiring on the new graph kernel runtime when it
	// was successfully constructed. Same searcher, two adapter shapes
	// — see the type definitions at the bottom of this file.
	if rt, ok := aiopsRuntime.(*aiopschatruntime.Runtime); ok && rt != nil {
		rt.SetMentionResolver(chatruntimeMentionAdapter{inner: mentionSearcher})
	}

	// Two-tier proactive investigation wiring:
	//
	//   1. The legacy ai_initial_diagnosis emitter (~3 paragraphs on
	//      the alert timeline, lightweight, single LLM call via
	//      correlate_incident) — fast read for operators glancing at
	//      the incident timeline.
	//
	//   2. The new structured-report investigator (PR-2): spawns the
	//      incident-investigator chatruntime worker, persists the full
	//      transcript as kind='investigation' session, writes a row to
	//      investigation_reports for the IncidentDetail page. Gated by
	//      OPSKEEPER_INVESTIGATOR_ENABLED=true (default off — heavy LLM
	//      cost; only flip when operators want auto-RCA).
	//
	// Both share the alert.Investigator interface and chain via
	// investigatorChain so each new-fire fans out to both. Either side
	// can be nil — the chain skips nil.
	// Persona-binding prefill (per-role-model-routing D3): the
	// incident-investigator persona's validated binding routes the
	// background diagnosis paths. Env overrides stay the most explicit
	// statement and win; persona binding comes next; empty falls through
	// to the live router default. The registry already validated the
	// binding at load, so a miss here is "unbound", not "broken".
	invBindingProvider, invBindingModel := personaBindingFor(bootstrapAgentReg, "incident-investigator")

	var legacyInv managerbizalert.Investigator
	if llmSync.Default() != "" {
		legacy := aiopsinvestigator.New(
			llmClient,
			toolsReg,
			alertRepo,
			aiopsinvestigator.Config{
				Provider: invBindingProvider,
				Model:    invBindingModel,
			},
			log,
		)
		defer legacy.Close()
		legacyInv = legacy
		log.Info("alert: legacy AI initial-diagnosis investigator wired",
			slog.String("model_source", invModelSource(invBindingProvider, invBindingModel)),
			slog.String("provider", invBindingProvider),
			slog.String("model", invBindingModel))
	} else {
		log.Info("alert: legacy AI investigator disabled (no LLM provider)")
	}

	var (
		rcaInv managerbizalert.Investigator
		// rcaInvConcrete keeps the *investigator.Usecase handle so the
		// manual-trigger HTTP endpoint (POST /v1/alerts/incidents/{id}/investigation)
		// can call Enqueue directly. The alert.Investigator interface only
		// exposes InvestigateAsync which discards ctx; the trigger needs
		// the richer Enqueue signature.
		rcaInvConcrete *investigator.Usecase
	)
	if os.Getenv("OPSKEEPER_INVESTIGATOR_ENABLED") == "true" {
		concreteRt, _ := aiopsRuntime.(*aiopschatruntime.Runtime)
		if concreteRt == nil {
			log.Warn("structured RCA investigator skipped: chatruntime runtime not available")
		} else {
			invRepo := manageralertdata.NewInvestigationRepo(db)
			maxCC := 5
			if v := os.Getenv("OPSKEEPER_INVESTIGATOR_MAX_CONCURRENT"); v != "" {
				if n, err := strconv.Atoi(v); err == nil && n > 0 {
					maxCC = n
				}
			}
			// Empty provider/model means the extractor follows the live
			// llm.MultiClient default — the same default_provider +
			// <provider>_default_model the home-page picker writes and
			// invalidateLLMRouter refreshes. Env vars remain an explicit
			// operator override for rare cases.
			sumProvider := firstNonEmpty(os.Getenv("OPSKEEPER_INVESTIGATOR_SUMMARIZER_PROVIDER"), invBindingProvider)
			sumModel := firstNonEmpty(os.Getenv("OPSKEEPER_INVESTIGATOR_SUMMARIZER_MODEL"), invBindingModel)
			rcaInvConcrete = investigator.NewUsecase(invRepo, investigationRunner{runtime: concreteRt}, llmClient, investigator.Config{
				Enabled:            true,
				MinSeverity:        firstNonEmpty(os.Getenv("OPSKEEPER_INVESTIGATOR_MIN_SEVERITY"), "warning"),
				DedupWindow:        5 * time.Minute,
				WorkerTimeout:      5 * time.Minute,
				AgentName:          "incident-investigator",
				SummarizerModel:    sumModel,
				SummarizerProvider: sumProvider,
				SummarizerTimeout:  30 * time.Second,
				MaxConcurrent:      maxCC,
				// Fall-back language for auto-fire + backfill (no request
				// context, no Accept-Language). Manual triggers override per
				// request. Default "en" so a fresh deployment matches the
				// English SPA by default; ops sets OPSKEEPER_DEFAULT_LOCALE=zh
				// for an explicitly Chinese-default install.
				// See [[feedback_ai_output_locale]].
				// main's fix folded in: the default now uses the shared
				// aiopschatprompt.DefaultLocale resolver so the value also
				// reaches the four locale resolvers (the "en" literal only
				// ever reached the headless paths).
				DefaultLocale: firstNonEmpty(os.Getenv("OPSKEEPER_DEFAULT_LOCALE"), aiopschatprompt.DefaultLocale),
				// 对应切片 多假设并行 + Verifier（默认关闭）：
				// OPSKEEPER_INVESTIGATOR_HYPOTHESES="default" 启用四角度；
				// 逗号分隔自定义角度；空=单 worker 历史行为。
				HypothesisAngles: hypothesisAnglesFromEnv(),
				VerifierEnabled:  os.Getenv("OPSKEEPER_INVESTIGATOR_VERIFIER") == "1",
			}, log)
			// Same InvestigationRepo also implements the
			// related-alerts query (same DB handle, different method).
			rcaInvConcrete = rcaInvConcrete.
				WithRelatedQuerier(invRepo).
				// Salvage seam: when the worker hits the turn
				// cap, read its partial trail back from
				// chat_messages and synthesise a low-confidence
				// report instead of an empty failure.
				WithMessageReader(transcriptReader{repo: aiopsRepo})
			rcaInv = rcaInvConcrete
			log.Info("alert: structured RCA investigator wired",
				slog.String("summarizer_provider", firstNonEmpty(sumProvider, "llm_default")),
				slog.String("summarizer_model", firstNonEmpty(sumModel, "llm_default")))
		}
	}

	if chained := chainInvestigators(legacyInv, rcaInv); chained != nil {
		alertUC.SetInvestigator(chained)
	}

	// Report scheduler + API (HLD-014): scheduled operational reports.
	// Routes are mounted even when the LLM runtime is unavailable, so the
	// UI can list existing reports and surface a clear not-configured
	// error on generate instead of a route-level 404.
	reportRepo := managerreportdata.NewRepo(db)
	var reportGen managerbizreport.Generator
	reportSchedulerReady := false
	if reportRT, ok := aiopsRuntime.(*aiopschatruntime.Runtime); ok && reportRT != nil {
		// Pass the prom query client for fleet resource trends; a typed-nil
		// guard mirrors the tools wiring so a missing client stays a clean
		// untyped nil (collector degrades Resource.Available=false).
		var reportProm managerreportdata.PromQuerier
		if promQueryClient != nil {
			reportProm = promQueryClient
		}
		reportGen = managerbizreport.NewWorkerGenerator(
			reportRepo,
			managerreportdata.NewFactsCollector(db, reportProm),
			reportRunner{rt: reportRT},
			managerbizreport.GeneratorConfig{
				DefaultLocale: firstNonEmpty(os.Getenv("OPSKEEPER_DEFAULT_LOCALE"), aiopschatprompt.DefaultLocale),
				PublicURL:     cfg.PublicURL,
			},
			log,
		).
			WithDeliverer(reportDelivererShim{channels: alertRepo, router: notifyRouter}).
			WithReadyCheck(reportLLMReady(llmSync))
		reportSchedulerReady = true
		log.Info("report: generator wired")
	} else {
		reportGen = managerbizreport.NewUnavailableGenerator("LLM provider not configured")
		log.Info("report: API wired without generator", slog.String("reason", "LLM provider not configured"))
	}
	reportUC := managerbizreport.NewUsecase(reportRepo, reportGen, uuid.NewString).
		WithReadRepo(reportRepo).
		WithDefaultLocale(firstNonEmpty(os.Getenv("OPSKEEPER_DEFAULT_LOCALE"), aiopschatprompt.DefaultLocale))
	if reportSchedulerReady {
		reportScheduler = managerbizreport.NewScheduler(reportUC, log)
		// Worker is registered with leader.Manager further down; for
		// the single-replica escape hatch (OPSKEEPER_LEADER_ENABLED=false)
		// we start it inline here.
		if !cfg.Leader.Enabled {
			if err := reportScheduler.Start(rootCtx); err != nil {
				log.Warn("report scheduler start failed", slog.Any("err", err))
			}
		}
		log.Info("report: scheduler wired")
	}
	reportHandler := managerserverreport.NewHandler(reportUC)

	// Flow orchestration (HLD-016): user-authored workflow DAGs executed
	// over the existing agent / tool / notify subsystems. Routes mount
	// even when the LLM runtime is down — tool/notify/condition nodes
	// still work; only agent nodes degrade with a clear error.
	flowRepo := managerflowdata.NewRepo(db)
	flowRunRepo := managerflowdata.NewRunRepo(db)
	// Captured so MCP tools (discovered later, after mcpUC exists) can be
	// appended to the same dispatch map the flow engine uses.
	flowInvoker := newFlowToolInvoker(toolsReg, reg)
	flowExec := managerbizflow.Executors{
		Tools:  flowInvoker,
		Notify: flowNotifierShim{channels: alertRepo, router: notifyRouter},
		LLM:    flowLLMRunner{client: llmClient},
	}
	if flowRT, ok := aiopsRuntime.(*aiopschatruntime.Runtime); ok && flowRT != nil {
		flowExec.Agent = flowAgentRunner{rt: flowRT}
	}
	flowUC := managerbizflow.NewUsecase(flowRepo, flowRunRepo,
		managerbizflow.NewEngine(flowExec, flowRunRepo, log), log).
		WithToolCatalog(flowToolCatalog{reg: toolsReg}).
		WithLLM(flowLLMRunner{client: llmClient})
	flowUC.HealStaleRuns(rootCtx)
	// HLD-016 triggers: alert dispatcher (auto-start matching flows when an
	// alert fires) + cron scheduler (time-based flows). Both nil-safe and
	// independent of the LLM runtime — tool/notify/condition flows run
	// regardless of whether agent nodes are usable.
	alertUC.SetWorkflowDispatcher(managerbizflow.NewDispatcher(flowUC, log))
	missedRunDetector := managerbizscheduler.NewDetector(flowRepo, schedulerAlertSink{uc: alertUC}, log)
	if err := missedRunDetector.RunOnBoot(rootCtx); err != nil {
		log.Warn("flow: missed-run boot reconciliation failed", slog.Any("err", err))
	}
	flowScheduler = managerbizflow.NewScheduler(flowUC, flowRepo, log)
	if !cfg.Leader.Enabled {
		if err := flowScheduler.Start(rootCtx); err != nil {
			log.Warn("flow scheduler start failed", slog.Any("err", err))
		}
	}
	flowHandler := managerserverflow.NewHandler(flowUC)
	log.Info("flow: orchestration wired (alert + cron triggers active)")

	// Boot compensation pass for the structured RCA path: incidents that
	// fired while no LLM provider was configured had their auto-investigation
	// silently skipped (RecordFiring nil-checks the investigator), so the
	// IncidentDetail page would show status=not_started forever. Now that
	// the investigator is wired, re-enqueue any unstarted incidents in the
	// last 24h through the normal severity / inflight / concurrency-cap
	// gates. Bounded by limit=100 to cap the LLM burst (the global
	// concurrency cap further damps it). Goroutine + brief detached ctx so
	// boot doesn't block on the DB scan.
	if rcaInvConcrete != nil {
		go func() {
			bfCtx, bfCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer bfCancel()
			n, err := rcaInvConcrete.BackfillUnstartedIncidents(
				bfCtx,
				time.Now().Add(-24*time.Hour),
				100,
				alertUC.GetIncident,
			)
			if err != nil {
				log.Warn("alert: unstarted-investigation backfill failed", slog.Any("err", err))
				return
			}
			if n > 0 {
				log.Info("alert: backfilled unstarted investigations on boot", slog.Int("dispatched", n))
			}
		}()
	}

	alertHandler := managerserveralert.NewHandler(alertSvc, alertSvc, alertSvc).
		WithInvestigations(manageralertdata.NewInvestigationRepo(db)).
		WithRuntime(cfg.Alert.EvaluatorInterval, cfg.Alert.Cooldown)
	if cfg.Alert.WebhookToken != "" {
		alertHandler.WithWebhookService(alertSvc).WithWebhookToken(cfg.Alert.WebhookToken)
	}
	if rcaInvConcrete != nil {
		alertHandler.WithInvestigationTrigger(rcaInvConcrete)
	}

	// zero-manual-ops-loop Day 6+ — closed-loop orchestrator wire-up with
	// production DB-backed adapters.
	//
	// Migration (data/loop/store.Migrate) registers loop_event_log /
	// loop_contract / loop_state tables via gorm.AutoMigrate. The
	// orchestrator walks the seven-phase state machine when both
	// EventRepo + WorkerRegistry are non-nil (see biz/loop/orchestrator_walk.go).
	// When sqlDB is nil (test/dev without DB) we fall back to the
	// in-memory repos so the HTTP handler + chatdiagnose adapter are
	// still exercised end-to-end.
	if db != nil {
		if err := managerdataloopstore.Migrate(db); err != nil {
			log.Error("loop: migrate", slog.Any("err", err))
		}
		if err := managerdatachatdiagnosestore.Migrate(db); err != nil {
			log.Error("chatdiagnose: migrate", slog.Any("err", err))
		}
	}
	var loopEventRepo managerbizloop.EventRepo
	var loopContractRepo managerbizloop.ContractRepo
	var loopLocker managerbizloop.AdvisoryLocker
	var loopRecoveryStateStore *managerdataloopstore.RecoveryStateStoreDB
	if sqlDB != nil {
		loopEventRepo = managerdataloopstore.NewEventRepoDB(db)
		loopContractRepo = managerdataloopstore.NewContractRepoDB(db)
		if db.Dialector.Name() == "postgres" {
			loopLocker = managerdataloopstore.NewPostgreSQLLockerDB(sqlDB)
		} else {
			loopLocker = managerdataloopstore.NewLockerDB(sqlDB)
		}
		loopRecoveryStateStore = managerdataloopstore.NewRecoveryStateStoreDB(db)
	} else {
		// closed-loop orchestrator 的所有持久化依赖都必须用真实 DB。
		// 之前这里退回 InMemory / noopLoopLocker 看似温和，但会造成
		// 多副本部署下 lock 与 retry_count 不同步 / recovery 状态丢失，
		// 是 silent data loss。生产前 fail-fast 强制要求 sqlDB。
		log.Error("loop: sqlDB is nil; closed-loop orchestrator requires real DB",
			slog.String("hint", "set OPSKEEPER_DB_DSN (or equivalent) so the loop repos have MySQL backing"))
		os.Exit(1)
	}
	// loop-recovery-integration: RecoveryStateStoreDB satisfies both
	// loop.RecoveryStateStore and aiops/tools.RecoveryStateStore (same shape).
	var _ managerbizloop.RecoveryStateStore = loopRecoveryStateStore
	var _ recovery.RecoveryStateStore = loopRecoveryStateStore
	// loop-recovery-integration: DB-backed RecoveryStateStore when
	// sqlDB != nil (retry_count multi-instance shared); InMemory fallback
	// for DB-less dry-run / CI.
	var verifyStateStore recovery.RecoveryStateStore
	if loopRecoveryStateStore != nil {
		verifyStateStore = loopRecoveryStateStore
	} else {
		verifyStateStore = recovery.NewInMemoryRecoveryStateStore()
	}
	// VerifyRecoveryTool — default VerifyRecoveryConfig + dry-run
	// MetricQuerier (production-side querier lands with metric adapter).
	verifyRecoveryTool := recovery.NewVerifyRecoveryTool(
		recovery.NewDryRunMetricQuerier(),
		verifyStateStore,
		log.With(slog.String("comp", "verify-recovery")),
		recovery.DefaultVerifyRecoveryConfig(),
	)
	// LLMCaller 注入 5 phase worker（llm-worker-integration）。
	// llmClient 是 main.go 上面的 PiG completer（见模型平面装配块）。
	var loopLLMCaller managerbizloop.LLMCaller
	if llmClient != nil {
		loopLLMOptions := []managerbizloop.Option{
			managerbizloop.WithLogger(log.With(slog.String("comp", "loop-llm"))),
		}
		if strings.Contains(cfg.OpenAI.Model, "qwen3") {
			loopLLMOptions = append(loopLLMOptions, managerbizloop.WithQwenNoThink())
		}
		loopLLMCaller = managerbizloop.NewLLMCaller(llmClient, loopLLMOptions...)
	}
	// 修复动作派发：把 approved phase 的 RemediationOption 真正打到工具上。
	//
	// 这条链路此前不存在——approved phase 问完 pause hook 就直接返回
	// ApprovedExecAdvance，什么都没执行。派发需要三样东西：读上游修复选项的
	// loader、能按名字查/调工具的 registry、以及一个已连接的 adapter。
	//
	// 没有 DSN 时不装配任何东西：UnavailableInvoker 会让 approved phase 以
	// 明确原因失败，而不是推进一个"看起来修好了"的 run。静默跳过比报错更糟，
	// 因为 recovered 阶段会拿没变过的指标去验证，然后把结论写进复盘。
	var loopRemediationLoader managerbizloop.RemediationOptionLoader
	var loopRemediationInvoker managerbizloop.RemediationInvoker
	// Every adapter that has a DSN configured is connected into one
	// registry, so an action is dispatchable when its adapter is deployed
	// rather than when the binary was built for it. OPSKEEPER_LOOP_PG_DSN
	// keeps its old meaning; the other four are additive.
	middlewareReg := middlewareregistry.NewRegistry()
	adapterClosers := wireLoopRemediationAdapters(rootCtx, log, middlewareReg)
	// The node's agent reaches the same adapters through the upcall
	// channel. It is the same registry rather than a second one, because a
	// node that could reach an adapter the loop cannot (or the other way
	// round) would be two answers to "is this deployment connected to
	// PostgreSQL" with no way to tell which one was meant.
	agentTools.middleware = middlewareReg
	for _, closeAdapter := range adapterClosers {
		defer closeAdapter()
	}
	// The investigator is assembled after the adapter registry, because it
	// probes the domain through it: without a probe source the toolset sees
	// one metric and a log line, which cannot tell a bloated table from a
	// stuck vacuum from a slow query.
	var loopInvestigatorToolset managerbizloop.InvestigatorToolset = managerbizloop.NoopInvestigatorToolset{}
	if dsSet.Prom() != nil || dsSet.Logs() != nil {
		// The labels source is what lets a remediation dispatch name the
		// object it acts on. Without it the evidence chain holds only a
		// metric and a log line, and every write action refuses at
		// dispatch for want of a pod name, queue or unit the firing alert
		// already carried.
		loopInvestigatorToolset = managerbizloopinvestigatorreal.NewWithLabels(
			dsSet.Prom(), dsSet.Logs(), managerbizloop.NewAlertLabelsAdapter(loopAlertReader{repo: alertRepo}), log).
			// The probes are how the investigation learns which table is
			// bloating and which node is NotReady, instead of inferring
			// it from a restart rate that looks the same either way.
			WithProbes(middlewareReg)
	} else {
		loopInvestigatorToolset = managerbizloop.NewInvestigatorToolsetAdapter(log)
	}
	if pgInvestigatorDSN := os.Getenv("OPSKEEPER_LOOP_PG_DSN"); pgInvestigatorDSN != "" {
		pgInvestigator, pgErr := managerbizloop.NewPGStatInvestigatorToolset(pgInvestigatorDSN)
		if pgErr != nil {
			log.Error("loop: PostgreSQL investigator init failed", slog.Any("err", pgErr))
		} else {
			defer pgInvestigator.Close()
			routingInvestigator, routingErr := managerbizloop.NewResourceRoutingInvestigatorToolset(pgInvestigator, loopInvestigatorToolset)
			if routingErr != nil {
				log.Error("loop: resource routing investigator init failed", slog.Any("err", routingErr))
			} else {
				loopInvestigatorToolset = routingInvestigator
			}
		}
	}
	if toolCount := len(middlewareReg.ListTools("")); toolCount > 0 {
		causes := managerbizloop.ContractRootCauseLoader{Contracts: loopContractRepo}
		loopRemediationLoader = managerbizloop.RootCauseRemediationLoader{Loader: causes}
		loopRemediationInvoker = managerbizloop.RegistryInvoker{
			Tools: middlewareReg,
			// Arguments the option does not carry (a pid, a role) come
			// from the evidence the investigation recorded, never from a
			// default. Actions with no evidence-backed extractor still
			// refuse through the invoker's own missing-argument check.
			ArgResolver: managerbizloop.EvidenceArgResolver{Causes: causes},
		}
		log.Info("loop: remediation dispatch wired", slog.Int("tools", toolCount))
	} else {
		log.Warn("loop: no remediation adapter DSN is set; the approved phase cannot dispatch any remediation",
			slog.String("hint", "set OPSKEEPER_LOOP_PG_DSN / _REDIS_DSN / _K8S_DSN / _MQ_DSN / _HOST_DSN"))
	}
	// KB-first wire-up (chatruntime-kb-implementation)
	//  - PatternMeta: MySQL GORM UPSERT（metadata）
	//  - QdrantPatternRepo: Qdrant cosine search（向量 + payload）
	//  - CompositePatternRepo: 组合二者，匹配 chatdiagnose.PatternRepo
	//  - DBGitArtifactLinker: 复用 v1 gitartifact store（TenantID uint64）
	//  - EmbedderAdapter: bridge pkg/embedding → chatdiagnose.Embedder
	var (
		chatDiagKB managerbizchatdiagnose.KBLookup
		// compositeRepo 在外层声明，供 postmortem worker 的 PatternLearner 复用
		compositeRepo *managerdatachatdiagnosestore.CompositePatternRepo
	)
	chatDiagAudit := managerbizchatdiagnose.NewAuditAdapter(auditUC)
	if sqlDB != nil && db != nil && qdrantClient != nil && embedder != nil {
		patternMeta := managerdatachatdiagnosestore.NewMySQLPatternMeta(db)
		qdrantRepo, qErr := managerdatachatdiagnosestore.NewQdrantPatternRepo(rootCtx, qdrantClient, embedder.Dim())
		if qErr != nil {
			log.Warn("chatdiagnose: qdrant repo init failed; falling back to Noop",
				slog.Any("err", qErr))
		}
		compositeRepo = managerdatachatdiagnosestore.NewCompositePatternRepo(patternMeta, qdrantRepo, log)
		gitLinker := managerdatachatdiagnosestore.NewDBGitArtifactLinker(gitArtifacts.Store(), log)
		embedAdapter := managerbizchatdiagnose.NewEmbedderAdapter(embedder)
		chatDiagKB = managerbizchatdiagnose.NewKBLookup(
			compositeRepo,
			gitLinker,
			embedAdapter,
			managerbizchatdiagnose.WithAuditLogger(chatDiagAudit),
		)
	} else {
		log.Warn("chatdiagnose: KB deps missing (db/qdrant/embedder); using Noop fallback",
			slog.Bool("db_ready", sqlDB != nil && db != nil),
			slog.Bool("qdrant_ready", qdrantClient != nil),
			slog.Bool("embedder_ready", embedder != nil))
		chatDiagKB = managerbizchatdiagnose.NewKBLookup(
			&managerbizchatdiagnose.NoopPatternRepo{},
			managerbizchatdiagnose.NoopGitArtifactLinker{},
			&managerbizchatdiagnose.NoopEmbedder{},
			managerbizchatdiagnose.WithAuditLogger(chatDiagAudit),
		)
	}

	// loop-repository-integration: DB-backed adapters for the 4 narrow
	// loop deps that previously were Noop. See design.md §adapter mapping.
	var loopContractLoaderAdapter managerbizloop.UpstreamContractLoader = managerbizloop.NoopUpstreamContractLoader{}
	if sqlDB != nil {
		loopContractLoaderAdapter = managerbizloopcontractloader.NewAdapter(
			managerdataloopstore.NewContractRepoDB(db),
			"", log,
		)
	}
	loopPostmortemSink, err := managerbizreport.NewGitArtifactSink(gitArtifacts.Store())
	if err != nil {
		log.Error("loop: git-artifact sink init failed", slog.Any("err", err))
		os.Exit(1)
	}
	loopGitSinkAdapter := managerbizloopgitsink.NewAdapter(loopPostmortemSink, log)
	// loop-recovery-integration: StateStore + CorrelatedGroupLoader DB-backed
	// when sqlDB != nil; InMemory / Noop fallback for DB-less dry-run.
	var loopStateStoreForWorkers managerbizloop.RecoveryStateStore
	var loopCorrelatedGroupLoader managerbizloop.CorrelatedGroupLoader
	if loopRecoveryStateStore != nil {
		loopStateStoreForWorkers = loopRecoveryStateStore
	} else {
		loopStateStoreForWorkers = recovery.NewInMemoryRecoveryStateStore()
	}
	if sqlDB != nil {
		loopCorrelatedGroupLoader = managerbizloop.NewCorrelatedGroupLoaderAdapter(
			managerdataloopstore.NewContractRepoDB(db), log,
		)
	} else {
		loopCorrelatedGroupLoader = managerbizloop.NoopCorrelatedGroupLoader{}
	}
	// loopInvestigatorToolset 由上文 PG DSN 路径设置（agentteams-opskeeper-integration）。
	// approved → recovered transition 的 ApprovalDecision loader 用
	// DB-backed 真实实现（loop_contract 表按 ID 读 Payload JSON）。
	approvedDecisionLoader := managerbizloop.NewDBApprovedDecisionLoader(
		managerdataloopstore.NewContractRepoDB(db), log,
	)
	// The postmortem phase worker does not learn by itself: it reports the
	// committed postmortem and the knowledge base's owner derives the row.
	// Kept as a nil interface (not a nil-valued one) when the KB is not
	// available, so the worker skips write-back instead of calling through.
	var patternLearner managerbizloop.PatternLearner
	if compositeRepo != nil {
		patternLearner = managerbizchatdiagnose.NewPatternLearner(compositeRepo)
	}
	loopWorkers, err := managerbizloop.DefaultPhaseWorkerFactory(managerbizloop.PhaseWorkerDeps{
		// loop-repository-integration + loop-recovery-integration + agentteams-opskeeper-integration:
		// all narrow deps on real adapters when DB available.
		VerifyCaller:                recovery.VerifyRecoveryCallerAdapter{Tool: verifyRecoveryTool},
		StateStore:                  loopStateStoreForWorkers,
		ApprovedRefLoader:           approvedDecisionLoader,
		FlowRunner:                  managerbizloop.NoopFlowRunner{},
		PauseHook:                   managerbizloop.NoopPauseHook{},
		Logger:                      log.With(slog.String("comp", "loop")),
		LLMCaller:                   loopLLMCaller,
		AlertRepo:                   managerbizloop.NewAlertRepoAdapter(loopAlertReader{repo: alertRepo}, log),
		CurrentDetectionEventLoader: managerbizloop.NewContractDetectionEventLoader(loopContractRepo),
		InvestigatorToolset:         loopInvestigatorToolset,
		CorrelatedGroupLoader:       loopCorrelatedGroupLoader,
		GitArtifactSink:             loopGitSinkAdapter,
		UpstreamContractLoader:      loopContractLoaderAdapter,
		// chatruntime-kb-implementation: KB write-back hook for postmortem.
		// nil 默认跳过 KB 写回。
		//
		// The nil test is on the concrete pointer, not on the interface. When
		// Qdrant or the embedder is missing, compositeRepo stays a nil
		// *CompositePatternRepo; handing that to an interface field makes the
		// field non-nil, and the first postmortem of the run then calls Save
		// on a nil receiver and dereferences c.meta. The previous wiring had
		// exactly that shape (decision 114).
		PatternLearner:         patternLearner,
		ApprovedCritiqueLoader: managerbizloop.NoopApprovedCritiqueLoader{},
		RemediationLoader:      loopRemediationLoader,
		RemediationInvoker:     loopRemediationInvoker,
	})
	if err != nil {
		log.Error("loop: phase worker factory", slog.Any("err", err))
	}
	// Cost crystallisation (plan item 7). Whether it is on, and what the
	// console reads, are decided in one function so all three can be tested
	// from a process that is not a booted control plane; see
	// loop_crystallize.go for what the three decisions are.
	crystallization, cerr := newLoopCrystallization(middlewareReg, alertRepo, aiopsHandler, log)
	// The last hop of the crystallisation path: a promoted draft that a human
	// reviewed and published can be released from the surface that produced
	// it, instead of being carried by hand to the release page by name. The
	// release itself is the existing one — same manager, same canary, same
	// halt-and-rollback, same audit. This only removes the transcription step
	// between two pages that each already existed and neither knew about.
	aiopsHandler.SetDraftReleaser(crystallizedReleaser{mgr: pluginReleaseMgr})
	switch {
	case cerr != nil:
		log.Error("loop: crystallize learner init failed; cost crystallisation disabled", slog.Any("err", cerr))
	case crystallization.enabled():
		log.Info("loop: cost crystallisation wired", slog.Int("tools", crystallization.tools))
	}
	loopOrchestrator, err := managerbizloop.NewOrchestrator(managerbizloop.OrchestratorDeps{
		// Locker: MySQL GET_LOCK/RELEASE_LOCK adapter (data/loop/store.NewLockerDB)
		// 是闭路编排的强制依赖；sqlDB==nil 已在上面 fail-fast（os.Exit(1)）。
		Locker:                 loopLocker,
		AdvisoryLockTimeoutSec: 5,
		EventRepo:              loopEventRepo,
		ContractRepo:           loopContractRepo,
		WorkerRegistry:         managerbizloop.NewWorkerRegistry(loopWorkers),
		Logger:                 log.With(slog.String("comp", "loop")),
		Crystallizer:           crystallization.crystallizer,
		Triggers:               crystallization.triggers,
	})
	if err != nil {
		log.Error("loop: orchestrator init", slog.Any("err", err))
	}
	loopMCPAdapter := managerbizloop.NewMCPAdapter(
		loopOrchestrator,
		recovery.VerifyRecoveryCallerAdapter{Tool: verifyRecoveryTool},
		managerbizloop.NewContractMCPRecoveryContextLoader(loopContractRepo),
	)
	// Chatdiagnose orchestrator adapter wraps loop.Orchestrator so the
	// chat path can drive Run() with a string-typed FromPhase. The
	// chatdiagnose service itself is constructed by the chat subagent
	// (Day 2/13 follow-up) once its repo / kb / runtime / audit deps
	// land. For Day 5 we only build the adapter so the wire-up seam is
	// in place; no service is instantiated yet.
	chatDiagLoopAdapter, err := managerbizchatdiagnose.NewOrchestratorAdapter(loopOrchestrator)
	if err != nil {
		log.Error("loop: chatdiagnose adapter init", slog.Any("err", err))
	}

	// ChatDiagnoseService wire-up (Day 6+).
	//
	// ConversationRepo: SQL-backed (data/chatdiagnose/store) when
	// sqlDB is set, falls back to in-memory fakes otherwise so the
	// service stays exercisable in dev/test.
	// KBLookup / ChatRuntime / AuditLogger are the real adapters wired
	// above; chatDiagRuntime degrades to a nil-runtime ReAct when no LLM
	// is configured, which the biz layer handles.
	var chatDiagRepo managerbizchatdiagnose.ConversationRepo
	if db != nil {
		chatDiagRepo = managerdatachatdiagnosestore.NewConversationRepoDB(db)
	} else {
		// In-memory fallback for dev/test (re-uses loop's in-memory
		// fake as a placeholder; replaced by real DB-backed repo in
		// production wire-up when sqlDB is set).
		chatDiagRepo = managerbizchatdiagnose.NewInMemoryConversationRepo()
	}
	// The nil check is load-bearing, not defensive: a nil *Runtime put
	// straight into the interface field would compare unequal to nil inside
	// ReAct and panic on the first diagnostic of a boot with no LLM
	// configured. See the note on chatDiagnoseReAct.ReAct.
	chatDiagReAct := chatDiagnoseReAct{}
	if chatRT != nil {
		chatDiagReAct.rt = chatRT
	}
	chatDiagRuntime := chatDiagReAct
	// Feature switches. Without this option the service keeps the zero
	// ChatFeatureFlag and POST /chat/diagnose 403s for the life of the
	// process — the flag had no other injection point. Promote stays on
	// by default (biz default) and only turns off when explicitly set to
	// "false"; diagnose and KB-first default off, matching the biz docs.
	chatDiagFlag := managerbizchatdiagnose.ChatFeatureFlag{
		ChatDiagnoseEnabled: os.Getenv("OPSKEEPER_CHAT_DIAGNOSE_ENABLED") == "true",
		KBFirstEnabled:      os.Getenv("OPSKEEPER_CHAT_KB_FIRST_ENABLED") == "true",
		ChatPromoteEnabled:  os.Getenv("OPSKEEPER_CHAT_PROMOTE_ENABLED") != "false",
	}
	chatDiagSvc := managerbizchatdiagnose.NewChatDiagnoseService(
		chatDiagRepo,
		chatDiagKB,
		chatDiagRuntime,
		chatDiagLoopAdapter,
		chatDiagAudit,
		managerbizchatdiagnose.WithFeatureFlag(chatDiagFlag),
	)
	if chatDiagFlag.ChatDiagnoseEnabled {
		log.Info("chat diagnose entry enabled (OPSKEEPER_CHAT_DIAGNOSE_ENABLED=true)",
			"kb_first", chatDiagFlag.KBFirstEnabled,
			"promote", chatDiagFlag.ChatPromoteEnabled)
	}

	// Loop HTTP handler — three routes (trigger / timeline / verify).
	// Day 6+: VerifyRecoveryCaller is wired to the real
	// aiops/tools.VerifyRecoveryTool via VerifyRecoveryCallerAdapter.
	// Day 9: chatdiagnose HTTP handler (3 endpoints).
	chatDiagHTTPHandler := managerserverchatdiagnose.NewHandler(chatDiagSvc)

	loopHTTPHandler, err := managerserverloop.NewHandler(
		loopOrchestrator,
		loopEventRepo,
		recovery.VerifyRecoveryCallerAdapter{Tool: verifyRecoveryTool},
	)
	if err != nil {
		log.Error("loop: http handler init", slog.Any("err", err))
	}

	// Test-only admin routes for the loop orchestrator (e2e runners).
	// Disabled by default; enable by exporting OPSKEEPER_ENABLE_TEST_ADMIN_ROUTES=1.
	// When enabled, exposes POST /v1/admin/loops/recovery_state/{incident_id}/increment
	// to force retry_count > MaxRetryCount for severity=dangerous e2e verification.
	loopAdminEnabled := os.Getenv("OPSKEEPER_ENABLE_TEST_ADMIN_ROUTES") == "1"
	if loopAdminEnabled {
		log.Warn("loop: test admin routes ENABLED (OPSKEEPER_ENABLE_TEST_ADMIN_ROUTES=1); do NOT use in production")
	}

	var healthDB managersvcsystemhealth.DBPinger
	if errDB == nil {
		healthDB = sqlDB
	}
	healthRules, healthIncidents := newAlertHealthProbe(alertSvc)
	systemHealthSvc := managersvcsystemhealth.New(managersvcsystemhealth.Config{
		Version:             version,
		PromEnabled:         cfg.Prom.Enabled,
		LogsEnabled:         cfg.Logs.URL != "",
		TracesEnabled:       cfg.Traces.URL != "",
		AlertEnabled:        cfg.Alert.Enabled,
		EvaluatorInterval:   cfg.Alert.EvaluatorInterval,
		NotifyCooldown:      cfg.Alert.Cooldown,
		FrontierAddr:        cfg.FrontierClient.Addr,
		FrontierDisabled:    cfg.FrontierClient.Disabled,
		LLMConfigured:       cfg.OpenAI.APIKey != "",
		EmbeddingConfigured: embErr == nil,
		VectorBackend:       cfg.Vector.Backend,
		QdrantURL:           qdrantURL,
		QdrantCollection:    managerbizknowledge.CollectionName,
	}, managersvcsystemhealth.Dependencies{
		DB:        healthDB,
		Prom:      promTester,
		Grafana:   grafanaSvc,
		Loki:      lokiProbe,
		Tempo:     tempoProbe,
		Rules:     healthRules,
		Incidents: healthIncidents,
		Edges:     edgeSvc,
		LLM:       llmSettingsResolver,
	})
	systemHealthHandler := managerserversystemhealth.NewHandler(systemHealthSvc)
	systemUpgradeSvc := managersvcsystemupgrade.New(managersvcsystemupgrade.Config{
		CurrentVersion: version,
	}, nil)
	systemUpgradeHandler := managerserversystemupgrade.NewHandler(systemUpgradeSvc)
	// Leader-only periodic check loop. In single-replica mode the
	// supervisor runs unconditionally; under leader election it's
	// driven by the leader.Manager.Register callback below.
	systemUpgradeSup = managersvcsystemupgrade.NewSupervisor(managersvcsystemupgrade.SupervisorConfig{
		Service:  systemUpgradeSvc,
		Interval: 1 * time.Hour,
		Logger:   log,
	})

	// HTTP handler for the knowledge base — built here, wired to routes
	// below. The biz Usecase + tool registry SetKnowledgeSearcher were
	// done earlier (before buildAIOpsRuntime) so the BaseTool bag picks
	// up query_knowledge.
	// knowledgeHandler may be nil if the embedder didn't initialize —
	// the route block below skips registration in that case.
	var knowledgeHandler *managerserverknowledge.Handler
	if knowledgeUC != nil {
		knowledgeHandler = managerserverknowledge.NewHandler(knowledgeUC)
		knowledgeHandler.SetAuthz(authzMW)
	}

	// L2 skill framework: builtin Executors registered via init() in
	// core/floor/skill/builtin (imported above). Service dispatches via
	// frontierbound.Client; audit goes to MySQL skill_executions.
	skillSvc := managerbizskill.New(
		fbClient,
		managerbizskill.NewGormAuditSink(db),
		log.With(slog.String("comp", "skill")),
	)
	// HLD-017: surface chatruntime SKILL.md skills (built-in + marketplace-
	// installed) in the /v1/skills catalog. They live in a separate registry
	// from skillcore, so without this an installed pack (e.g. terrashark) is
	// invisible in the catalog even though the agent already uses it.
	skillSvc.WithExtraSkills(func() []managerbizskill.SkillSummary {
		if bootstrapSkillReg == nil {
			return nil
		}
		var out []managerbizskill.SkillSummary
		for _, sk := range bootstrapSkillReg.All() {
			if sk == nil || sk.Name == "" {
				continue
			}
			scope := skillcore.ScopeManager
			if sk.Metadata.Opskeeper.Scope == string(skillcore.ScopeHost) {
				scope = skillcore.ScopeHost
			}
			out = append(out, managerbizskill.SkillSummary{
				Key:           sk.Name,
				Name:          sk.Name,
				Description:   sk.Description,
				Class:         skillcore.ClassSafe,
				Scope:         scope,
				Category:      "skill",
				Source:        firstNonEmpty(sk.Provenance.Source, "builtin"),
				InventoryOnly: true,
			})
		}
		return out
	})
	skillHandler := managerserverskill.NewHandler(skillSvc)

	// marketplace wiring. Install / List / Uninstall on
	// /v1/marketplace/*. The usecase reloads the chatruntime registries
	// after every mutation so newly installed skills appear in the next
	// chat without a restart. When the graph kernel didn't build (no
	// LLM provider configured) the registries are nil, the marketplace
	// still works for List/Install but the hot-reload is a no-op until
	// the next chatruntime construction picks the disk state up.
	var mpSkillReg managerbizmarketplace.SkillRegistry
	var mpAgentReg managerbizmarketplace.AgentRegistry
	if rt, ok := aiopsRuntime.(*aiopschatruntime.Runtime); ok && rt != nil {
		if sk := rt.SkillRegistry(); sk != nil {
			mpSkillReg = sk
		}
		if ag := rt.AgentRegistry(); ag != nil {
			mpAgentReg = ag
		}
	}
	mpRepo := managermarketplacedata.NewRepo(db)
	mpDevMode := marketplaceDevModeFromEnv(os.Getenv("OPSKEEPER_MARKETPLACE_DEVMODE"))
	mpRequireSigned := []string{"opskeeper-official"}
	if v := strings.TrimSpace(os.Getenv("OPSKEEPER_MARKETPLACE_REQUIRE_SIGNED_SOURCES")); v != "" {
		mpRequireSigned = mpRequireSigned[:0]
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				mpRequireSigned = append(mpRequireSigned, part)
			}
		}
	}
	mpPinnedKey := os.Getenv("OPSKEEPER_MARKETPLACE_PINNED_PUBKEY")
	// Remote registry indexes, in "name=url" form, comma separated:
	//
	//   OPSKEEPER_MARKETPLACE_REGISTRIES=opskeeper-official=https://internal/registry/index.json,mirror=https://mirror/index.json
	//
	// The name is checked against the marketplace allowlist (AllowedSources)
	// when a row is installed, so a registry becomes usable by being *named*
	// here and *allowed* there — configuring a URL is not on its own a grant.
	// That split is deliberate: pointing the catalog at a registry is a normal
	// operation, admitting an install from it is a policy decision.
	mpRegistries := parseRegistryIndexes(os.Getenv("OPSKEEPER_MARKETPLACE_REGISTRIES"))
	if len(mpRegistries) > 0 {
		log.Info("marketplace registries", slog.Int("count", len(mpRegistries)))
	}
	// Skill roots — see boot LoadAll block downstream for the full
	// rationale. Defined here too because marketplace UC is wired
	// before that block runs.
	builtinSkillsRoot := firstNonEmpty(os.Getenv("OPSKEEPER_BUILTIN_SKILLS_ROOT"), "./skills")
	builtinAgentsRoot := firstNonEmpty(os.Getenv("OPSKEEPER_BUILTIN_AGENTS_ROOT"), "./agents")
	marketplaceSkillsRoot := firstNonEmpty(os.Getenv("OPSKEEPER_SKILLS_ROOT"), "/var/lib/opskeeper/skills")
	if err := os.MkdirAll(marketplaceSkillsRoot, 0o755); err != nil {
		log.Warn("create marketplace skills root", slog.String("path", marketplaceSkillsRoot), slog.Any("err", err))
	}
	mpUC := managerbizmarketplace.NewUsecase(mpRepo, mpSkillReg, mpAgentReg, managerbizmarketplace.Config{
		SystemSkillsRoot:     marketplaceSkillsRoot,
		BuiltinSkillsRoots:   []string{builtinSkillsRoot},
		BuiltinAgentsRoots:   []string{builtinAgentsRoot},
		StagingDir:           filepath.Join(os.TempDir(), "opskeeper-marketplace-staging"),
		AllowedSources:       []string{"opskeeper-official", "local"},
		RequireSignedSources: mpRequireSigned,
		SignaturePinnedKey:   mpPinnedKey,
		RegistryIndexes:      mpRegistries,
		DevMode:              mpDevMode,
	}, log.With(slog.String("comp", "marketplace")))
	// Legacy container -> PiG package conversion (PLAN D2). The route is
	// admin-only and writes converted packages under the import root, which
	// is where an operator reviews them before publishing through the
	// release routes. Until OPSKEEPER_PLUGIN_IMPORT_DIR names a directory
	// the route answers 503: a converter with nowhere reviewed to write is
	// not half a feature, it is one that would put packages somewhere
	// nobody chose.
	//
	// The converter now holds a port instead of calling the agent runtime's
	// loader directly, and this is the one place the two are joined. The
	// adapter is named rather than inlined because a seam test needs to
	// hand the route a real converter too, and a method value on an
	// anonymous struct would have made that impossible to write
	// (decision 252).
	pluginImporter := managerbizpluginimport.New(aiopschatruntime.ContainerLoader{})
	marketplaceHandler := managerservermarketplace.NewHandler(
		mpUC, pluginImporter.Import, os.Getenv("OPSKEEPER_PLUGIN_IMPORT_DIR"))
	// HLD-017 generic secret vault: the single semantics-agnostic credential
	// store installed skills (and future external-MCP clients) inject from.
	secretUC := managerbizsecret.NewUsecase(managersecretdata.NewRepo(db))
	secretHandler := managerserversecret.NewHandler(secretUC)
	// HLD-018 MCP client: external MCP servers config + connect/list-tools.
	// Reuses the credential vault (secretUC) for server auth injection.
	mcpUC := managerbizmcp.NewUsecase(managermcpdata.NewRepo(db), secretUC, log.With(slog.String("comp", "mcp")))
	mcpHandler := managerservermcp.NewHandler(mcpUC)
	mcpHandler.SetAuthz(authzEnf)
	loopMCPDeps := aiopstoolsdec.Deps{
		Timeout:    5 * time.Minute,
		Audit:      managerservermcp.NewAuditSink(auditUC),
		Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
		Registerer: reg,
	}
	wrappedLoopMCPTools := make([]aiopstoolsbase.BaseTool, 0)
	wrappedMCPTools := make(map[string]aiopstoolsbase.BaseTool)
	for _, tool := range aiopstools.NewMCPBaseTools(rootCtx, loopMCPAdapter) {
		wrapped := aiopstoolsdec.Wrap(tool, loopMCPDeps)
		wrappedLoopMCPTools = append(wrappedLoopMCPTools, wrapped)
		if info, infoErr := wrapped.Info(rootCtx); infoErr == nil && info != nil {
			wrappedMCPTools[info.Name] = wrapped
		}
	}
	mcpBaseDeps := aiopstoolsdec.Deps{
		Timeout:    15 * time.Second,
		Audit:      managerservermcp.NewAuditSink(auditUC),
		Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
		Registerer: reg,
	}
	// HLD-018 + flow: MCP tools are schema-typed callables, so they're
	// first-class deterministic flow nodes (unlike SKILL.md skills). Wire a
	// LIVE source into the flow palette + dispatcher now that mcpUC exists —
	// the palette queries servers per editor load, and the tool node runs them
	// directly with NO approval (a published flow node is pre-authorized; the
	// inbox gate is only for agent-initiated calls). flowInvoker is a pointer,
	// so setting .mcp here is seen by the engine; re-set the catalog to the
	// MCP-aware one (WithToolCatalog just stores it).
	mcpFlowSrc := &flowMCPSource{uc: mcpUC, log: log.With(slog.String("comp", "flow-mcp"))}
	flowInvoker.mcp = mcpFlowSrc
	flowUC.WithToolCatalog(flowToolCatalog{reg: toolsReg, mcp: mcpFlowSrc})
	// HLD-017 propose-confirm inbox: human approval queue for dangerous
	// actions (agent cloud-shell, etc.). Additive — empty until a producer
	// proposes; producers register their execute-on-approve executor.
	// approvalUC is built at the top of main (next to auditUC) because the
	// chat runtime's kernel gate consumes it; see the marker there.
	approvalHandler := managerserverapproval.NewHandler(approvalUC)
	// HLD-029 Data-Guard 业务层防护（路径 A P1-3 阶段 1）：人工打标 / 启发式 / 继承。
	if err := internaldataguardstore.Migrate(db); err != nil {
		log.Warn("dataguard migrate failed", "err", err)
	}
	dgLabelMgr := internaldataguardlabel.NewLabelManager(
		internaldataguardstore.NewRepo(db),
		nil, // ParentResolver 由 Phase 2 接入（PG schema/table/column 链路）
		internaldataguardheuristic.NewCompositeEngine(),
		log.With(slog.String("comp", "dataguard")),
	)
	dataguardHandler := managerserverdataguard.NewHandler(dgLabelMgr)
	// The reader-tier gate every tool call now passes through (decision 361).
	//
	// It is assembled here because this is the one place allowed to hold both
	// halves: the label store, which knows how sensitive a resource is, and
	// the iam enforcer, which knows whether this caller may read at that
	// level. Until now both halves existed and neither was called from the
	// other side of the wall between them.
	readerGate = newSensitivityGate(
		dgLabelMgr,
		authzEnf,
		iambizauthz.NewSensitivityTierRepo(db),
		log.With(slog.String("comp", "sensitivity")),
	)
	// The write half of the same promise: an approval whose target carries a
	// sensitivity label is raised to the class that label demands, which is
	// what makes a Restricted resource cost two signatures (decision 363).
	//
	// Wired here rather than at construction because the label store is
	// assembled here — and an approval usecase with no escalator is a
	// deployment whose approvals are classified by their producers alone.
	if esc := newSensitivityEscalator(dgLabelMgr, log.With(slog.String("comp", "escalate"))); esc != nil {
		approvalUC.WithEscalator(esc)
		log.Info("dataguard: sensitivity escalation armed on the approval path")
	}
	if readerGate != nil {
		log.Info("dataguard: reader-tier gate armed on the console tool chain")
		// The two surfaces that run the tool bag without going through the
		// chat runtime are wired here, because the gate is built here and a
		// gate that covers two of four doors is a gate an operator
		// discovers the hard way.
		flowInvoker.gate = readerGate
	}
	_ = internaldataguard.Public // keep import for Sensitivity type alias
	// HLD-017 cloud_bash producer: register the execute-on-approve executor
	// (resolve the bound credential → inject into the Runner sandbox → run)
	// and wire the cloud_bash tool's proposer seam to the approval inbox.
	cloudBashRunner := runner.NewShellRunner()
	// HLD-019 agent workspace: per-session persistent cwd for cloud_bash so a
	// skill (e.g. terraform-runner) can write .tf/state in one command and read
	// it back in the next, instead of running in a throwaway temp dir. Root is
	// a persistent volume; empty disables it (falls back to today's temp dir).
	workspaceRoot := os.Getenv("OPSKEEPER_WORKSPACE_ROOT")
	if workspaceRoot == "" {
		workspaceRoot = "/var/lib/opskeeper/workspace"
	}
	wsMgr := workspace.New(workspaceRoot)
	// Eagerly create the workspace root so an unwritable state dir surfaces at
	// STARTUP with the env var that fixes it — not at execute time, after a
	// human already approved a change and the chat is blocked on it. The
	// workspace default is a container path (/var/lib/opskeeper) that a
	// non-root local/bare-metal run cannot write; serve_page and the
	// marketplace skills root already warn at startup for the same reason
	// (see toolwiring.apply and the marketplace wiring). An empty
	// OPSKEEPER_WORKSPACE_ROOT disables the workspace (temp-dir fallback),
	// so there is nothing to check in that case.
	if workspaceRoot != "" {
		if err := os.MkdirAll(workspaceRoot, 0o750); err != nil {
			log.Warn("cloud_bash workspace: mkdir root failed; approved cloud_bash commands will fail to execute",
				slog.String("dir", workspaceRoot),
				slog.String("hint", "set OPSKEEPER_WORKSPACE_ROOT to a writable path"),
				slog.Any("err", err))
		}
	}
	approvalUC.RegisterExecutor("cloud_bash", func(ctx context.Context, payloadJSON string) (string, error) {
		var p cloudBashPayload
		if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
			return "", err
		}
		names := append([]string(nil), p.Credentials...)
		if p.Credential != "" { // legacy single-credential approvals
			names = append(names, p.Credential)
		}
		// Resolve each bound credential's TYPE inject rule and merge into one
		// env. Later credentials win on key collisions (rare across types).
		env := map[string]string{}
		for _, name := range names {
			injected, _, err := secretUC.ResolveInjection(ctx, name)
			if err != nil {
				// Surface the available credential names so the agent can retry
				// with the right one instead of guessing (it tends to invent
				// e.g. "tencent" when the vault has "tencent-prod").
				return "", fmt.Errorf("resolve credential %q: %w%s", name, err, availableCredentialsHint(ctx, secretUC))
			}
			for k, v := range injected {
				env[k] = v
			}
		}
		// Tools live on a host-mounted persistent volume, NOT in the image:
		// they survive container recreation, don't bloat the image, and the
		// agent can install more at runtime (each install command is itself
		// gated by the human approval card). cloudBashToolsDir is the
		// PYTHONUSERBASE, so `pip install` (PIP_USER) drops packages +
		// entrypoint scripts under it; its bin dir + every installed skill's
		// bin dir go on PATH. PIP_BREAK_SYSTEM_PACKAGES sidesteps PEP 668 so a
		// non-root --user install isn't refused.
		env["PATH"] = cloudBashToolsDir + "/bin:" + skillBinPATH(marketplaceSkillsRoot)
		env["PYTHONUSERBASE"] = cloudBashToolsDir
		env["PIP_USER"] = "1"
		env["PIP_BREAK_SYSTEM_PACKAGES"] = "1"
		env["PIP_DISABLE_PIP_VERSION_CHECK"] = "1"
		// Optional pip index mirror — tccli + deps from pypi.org can take many
		// minutes from a China-based host; a mirror cuts it to seconds. Generic
		// (empty default = pypi); the test env sets it to a Tsinghua mirror.
		if idx := strings.TrimSpace(os.Getenv("OPSKEEPER_PIP_INDEX_URL")); idx != "" {
			env["PIP_INDEX_URL"] = idx
		}
		// Resolve the session's persistent workspace as cwd (HLD-019). Empty
		// workdir → runner uses a transient temp dir (legacy behavior).
		workdir, err := wsMgr.Session(p.SessionID)
		if err != nil {
			return "", err
		}
		// Give the command a writable HOME. The runner passes ONLY this env map
		// to the child (it does NOT inherit the manager's environment), so
		// without this HOME is unset and any tool that writes a dotdir on
		// startup — tccli → ~/.tccli, awscli → ~/.aws, terraform plugin cache —
		// fails with a permission/HOME error (the sandbox is non-root and the
		// passwd home doesn't exist). Point HOME at the session's persistent
		// workspace so that per-tool state also survives across commands.
		if workdir != "" {
			env["HOME"] = workdir
		}
		res, err := cloudBashRunner.Run(ctx, runner.Spec{Script: p.Command, Env: env, Workdir: workdir})
		if err != nil {
			return "", err
		}
		out, _ := json.Marshal(map[string]any{
			"stdout": res.Stdout, "stderr": res.Stderr,
			"exit_code": res.ExitCode, "truncated": res.Truncated,
		})
		return string(out), nil
	})
	approvalUC.RegisterExecutor("host_bash", func(ctx context.Context, payloadJSON string) (string, error) {
		var p hostBashPayload
		if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
			return "", err
		}
		tool := aiopstools.NewBashToolWithProposer(fbClient, edgeUC, deviceUC, nil, log)
		return tool.RunApproved(ctx, p.DeviceIDs, p.Command, p.TimeoutSeconds)
	})
	// HLD-018 P2: mcp_call executor — on approve, connect the server and run
	// the tool. Trusted servers skip this and run synchronously in the tool.
	approvalUC.RegisterExecutor("mcp_call", func(ctx context.Context, payloadJSON string) (string, error) {
		var p mcpCallPayload
		if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
			return "", err
		}
		out, err := mcpUC.CallTool(ctx, p.Server, p.Tool, p.Arguments)
		if err != nil {
			return "", err
		}
		res, _ := json.Marshal(map[string]any{"stdout": out, "exit_code": 0})
		return string(res), nil
	})
	// Conversational skill install (extensions): on approve, fetch + install
	// the pack from the user-provided source, then summarize what landed (incl.
	// credential slots, so the agent can next prompt to bind a credential).
	// Class=destructive — a skill can ship a binary cloud_bash later runs, so
	// this only runs after a human approves. The approval IS the authorization,
	// so the install runs with admin authority; installed_by = proposing user.
	approvalUC.RegisterExecutor("install_skill", func(ctx context.Context, payloadJSON string) (string, error) {
		var p installSkillPayload
		if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
			return "", err
		}
		src := managerbizmarketplace.Source{
			Type: managerbizmarketplace.SourceType(p.Type),
			URL:  p.URL,
			Ref:  p.Ref,
		}
		res, err := mpUC.Install(ctx, managerbizmarketplace.Caller{UserID: p.UserID, Role: "admin"}, src)
		if err != nil {
			return "", err
		}
		out, _ := json.Marshal(map[string]any{
			"installed":        res.Pack.PackID,
			"version":          res.Pack.Version,
			"credential_slots": res.Capabilities.Summary.CredentialSlots,
			"warnings":         res.Warnings,
		})
		return string(out), nil
	})
	// Everything that decides what the tool bag contains is in
	// toolRegistryWiring.apply — the one place those setters run, so a test
	// can assert a capability the roadmap calls delivered is actually in the
	// bag. See toolwiring.go for why that seam had to exist.
	toolWiring.Approval = approvalUC
	toolWiring.Channels = alertRepo
	toolWiring.Router = notifyRouter
	toolWiring.DB = db
	toolWiring.LLM = modelRegistry
	toolWiring.PagesDir = os.Getenv("OPSKEEPER_PAGES_DIR")
	pageStore := toolWiring.apply(toolsReg)
	// The BaseTool bridge onto the node's upcall channel.
	//
	// It is assembled HERE, after toolWiring.apply, and that ordering is
	// load-bearing rather than incidental. apply() is where every
	// post-construction dependency is injected, and six of the tools the
	// node packages declare depend on those late ones — the topology
	// graph, the audit seam, the code browser. Build the bag before
	// apply() and the bridge comes up holding the tools that do not need
	// a late dependency, which is a bridge that looks wired and answers
	// "no such tool" for exactly the tools that were missing.
	//
	// It gets its own bag rather than the MCP one below. That bag has
	// the node-local host_* probes appended to it, and those are the
	// node's own business: a node serves them locally, and sharing the
	// bag would make the control plane a second door to a question the
	// asker can answer without leaving the machine.
	//
	// The second argument is the registry's product vocabulary, and it
	// matters for exactly the calls the bag cannot answer: a deployment
	// that wired no knowledge service serves a bag without query_knowledge
	// while the node's manifest still offers it, and without the
	// vocabulary the bridge would let that fall through to "no such tool"
	// — a sentence about the product that is false, where the honest one
	// is about the deployment and an operator can act on it.
	agentTools.basetool = newBaseToolUpcall(toolsReg.BuildBaseTools(), toolsReg.KnownToolNames(), aiopstoolsdec.Deps{
		Timeout: 15 * time.Second,
		// Audit is deliberately empty. This channel's own ledger
		// (agentToolAudit) records every call it serves, and the
		// decorator chain's audit writes chat_tool_calls — writing both
		// would record one call in two places with two different
		// readers, and the two readers would conclude different things.
		Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
		Registerer: reg,
	}, log)
	// The MCP surface is assembled HERE, not where mcpHandler was built.
	// Everything that changes what the registry yields — SetHostBashProposer,
	// SetCloudBashProposer, SetIMSender, SetPageStore — runs after the handler
	// exists, so a list assembled earlier is a snapshot of an earlier
	// platform: cloud_bash, send_im_message and serve_page end up in the
	// registry and in /skills while the MCP tools/list never hears of them.
	// The chat tool bag had the identical defect (see the comment below) and
	// gets the identical treatment: read the registry once, at the point where
	// it is complete. Visibility is still decided per caller by the handler
	// (tool class -> casbin action, worker role -> MCPAuthorizer), so moving
	// the assembly changes what exists, not who may call it.
	mcpBaseBag := toolsReg.BuildBaseTools()
	mcpBaseBag = aiopshost.AppendHostFilesTools(mcpBaseBag, fbClient, edgeUC, deviceUC, log)
	mcpBaseTools := make([]mcpclient.Tool, 0)
	for _, tool := range mcpBaseBag.AllTools() {
		if tool == nil {
			continue
		}
		info, err := tool.Info(rootCtx)
		if err != nil {
			log.Warn("loop: inspect MCP BaseTool metadata", slog.Any("err", err))
			continue
		}
		if info == nil || info.Name == "" {
			continue
		}
		wrapped := aiopstoolsdec.Wrap(tool, mcpBaseDeps)
		wrappedMCPTools[info.Name] = wrapped
		mcpBaseTools = append(mcpBaseTools, mcpclient.Tool{
			Name:        info.Name,
			Description: info.Description,
			InputSchema: info.Parameters,
		})
	}
	invokeLoopMCPTool := func(ctx context.Context, tenantID, name string, arguments json.RawMessage) (json.RawMessage, error) {
		tool, exists := wrappedMCPTools[name]
		if !exists {
			return nil, managerbizloop.ErrMCPToolNotFound
		}
		output, err := aiopstoolsdec.WithSensitivity(tool, readerGate).InvokableRun(ctx, string(arguments), aiopstoolsbase.WithTenant(tenantID))
		if err != nil {
			return nil, err
		}
		return normalizeMCPToolOutput(output)
	}
	if err := mcpHandler.SetLoopTools(loopMCPAdapter, mcpBaseTools, invokeLoopMCPTool); err != nil {
		log.Error("loop: MCP adapter init", slog.Any("err", err))
		os.Exit(1)
	}
	mcpHandler.SetAuditEmitter(auditUC)
	toolClasses := make(map[string]string, len(wrappedMCPTools))
	for name, tool := range wrappedMCPTools {
		info, err := tool.Info(rootCtx)
		if err != nil || info == nil {
			log.Error("loop: inspect MCP tool metadata", slog.String("tool", name), slog.Any("err", err))
			os.Exit(1)
		}
		toolClasses[info.Name] = info.Class
	}
	mcpHandler.SetLoopToolMetadata(toolClasses)
	log.Info("mcp: host tool surface assembled",
		slog.Int("tools", len(mcpBaseTools)),
		slog.Int("loop_tools", len(wrappedLoopMCPTools)),
		slog.Int("classified", len(toolClasses)))
	// The chat runtime's tool bag was compiled far above (line ~1274)
	// BEFORE the cloud_bash proposer existed, so that BuildBaseTools didn't
	// yield cloud_bash. SetCloudBashProposer fixes /v1/skills and any FRESH
	// bag, but the already-built coordinator/worker graph still lacks the
	// tool — and because the system prompt tells the LLM about cloud_bash,
	// it issues a call the loop cannot route, failing the call with "tool
	// cloud_bash not found". Bolt it onto the
	// live bag here, exactly like the AgentTool trio above. The coordinator
	// (coordinatorToolNames) and specialist-ops (persona Tools list) filters
	// both whitelist cloud_bash, so this single append reaches both.
	if chatRT != nil {
		cbDeps := aiopstoolsdec.Deps{
			// HLD-021: cloud_bash now BLOCKS in-tool until the human approves
			// (synchronous propose-confirm), so the per-call timeout must
			// outlast the approval wait budget (approvalWaitTimeout = 30m) —
			// a minute longer so the tool's own clean timeout blob wins over a
			// decorator-imposed ErrToolTimeout. install_skill (same deps)
			// still returns instantly, so the long bound is harmless there.
			Timeout:    approvalWaitTimeout + time.Minute,
			Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
			Registerer: reg,
		}
		// serve_page + send_im_message are registered AFTER buildAIOpsRuntime
		// (SetPageStore / SetIMSender above), so like cloud_bash they're absent
		// from the startup chat bag and the LLM can't call them in chat — the
		// exact reason the agent "never triggered serve_page". They're instant
		// (no human-approval gate), so a short timeout, not cbDeps' 31m ceiling.
		// First registration on reg here (not in the startup bag) → no
		// double-register.
		quickDeps := aiopstoolsdec.Deps{
			Timeout:    60 * time.Second,
			Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
			Registerer: reg,
		}
		// host_bash and cloud_bash return a host's own output: on a host someone
		// else controls that text is theirs, so it goes to the model fenced, by
		// the same table BuildBaseTools marks from (the tools here are bolted on
		// after the bag was built).
		chatFencer := promptguard.NewFencer()
		chatRT.AppendToolBag([]aiopstoolsbase.BaseTool{
			aiopstoolsdec.Wrap(aiopstools.MarkUntrustedOutput(aiopstools.NewBashToolWithProposer(fbClient, edgeUC, deviceUC, hostBashProposerShim{uc: approvalUC}, log), chatFencer), cbDeps),
			aiopstoolsdec.Wrap(aiopstools.MarkUntrustedOutput(aiopstools.NewCloudBashTool(cloudBashProposerShim{uc: approvalUC}, log), chatFencer), cbDeps),
			aiopstoolsdec.Wrap(aiopstools.NewInstallSkillTool(installSkillProposerShim{uc: approvalUC}, log), cbDeps),
			aiopstoolsdec.Wrap(aiopstools.NewServePageTool(pageStore, log), quickDeps),
			aiopstoolsdec.Wrap(aiopstools.NewSendIMMessageTool(imSenderShim{channels: alertRepo, router: notifyRouter}, log), quickDeps),
		})
		log.Info("host_bash + cloud_bash + install_skill + serve_page + send_im_message bolted onto chat runtime bag", slog.Int("tool_count", chatRT.ToolCount()))
		// HLD-017: wire the active-skill → bound-credentials resolver so
		// cloud_bash auto-injects the credentials an active skill was bound
		// to at install time (design-time binding, no run-time choice).
		chatRT.SetCredentialBinder(mpUC)
		// Admin write-action gate: consult the agent/write_enabled system
		// setting live on every chat request. When an admin turns it off the
		// agent goes read-only (all non-read tools stripped from the LLM's
		// toolbag). Default (unset) resolves to enabled, preserving behaviour.
		chatRT.SetAgentWriteEnabledProvider(func(ctx context.Context) bool {
			return settingSvc.AgentWriteEnabled(ctx)
		})
		// HLD-018 P2: connect each enabled MCP server, pull its tools, and
		// bolt each onto the toolbag as mcp__<server>__<tool>. Trusted
		// servers' tools run synchronously; others queue to the approval
		// inbox. Best-effort per server — a slow/unreachable server is logged
		// and skipped, never blocks boot.
		mcpDeps := aiopstoolsdec.Deps{
			Timeout:    90 * time.Second,
			Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
			Registerer: reg,
		}
		mcpCaller := mcpCallerShim{uc: mcpUC}
		mcpProposer := mcpProposerShim{uc: approvalUC}
		// Chat path: bolt enabled servers' tools onto the chat toolbag (boot
		// snapshot; agent-initiated calls respect each server's trusted flag /
		// approval). The FLOW path uses the LIVE flowMCPSource wired above, so
		// it isn't touched here.
		if servers, err := mcpUC.ListEnabled(rootCtx); err == nil {
			var mcpTools []aiopstoolsbase.BaseTool
			for _, srv := range servers {
				connCtx, cancel := context.WithTimeout(rootCtx, 15*time.Second)
				cli, berr := mcpUC.BuildClient(connCtx, srv)
				if berr == nil {
					berr = cli.Initialize(connCtx)
				}
				var mtools []mcpclient.Tool
				if berr == nil {
					mtools, berr = cli.ListTools(connCtx)
				}
				cancel()
				if berr != nil {
					log.Warn("mcp: connect failed, skipping server", slog.String("server", srv.Name), slog.Any("err", berr))
					continue
				}
				for _, mt := range mtools {
					mcpTools = append(mcpTools, aiopstoolsdec.Wrap(
						aiopstools.NewMCPTool(srv.Name, mt.Name, mt.Description, mt.InputSchema, srv.Trusted, mcpCaller, mcpProposer, log),
						mcpDeps))
				}
				log.Info("mcp: server connected", slog.String("server", srv.Name), slog.Int("tools", len(mtools)), slog.Bool("trusted", srv.Trusted))
			}
			if len(mcpTools) > 0 {
				chatRT.AppendToolBag(mcpTools)
				// Declare each MCP tool settled at the gate. Their risk class
				// is inferred from the server's own naming (MCPToolClass), so
				// a name like mcp__k8s__delete_pod is write-class — and it
				// already owns its approval: a trusted server's call runs
				// directly, an untrusted one queues through ProposeMCPCall.
				// Declaring them here, where they are created, is what keeps
				// the declaration next to the decision.
				names := make([]string, 0, len(mcpTools))
				for _, t := range mcpTools {
					if info, ierr := t.Info(rootCtx); ierr == nil && info != nil {
						names = append(names, info.Name)
					}
				}
				kernelGate.Add(names...)
				log.Info("mcp tools bolted onto chat runtime bag", slog.Int("mcp_tool_count", len(mcpTools)), slog.Int("tool_count", chatRT.ToolCount()))
			}
		}
		// Last: assert every mutating tool in the FINAL bag has a declared
		// approval owner. The bag has just stopped growing (the coordination
		// trio, the proposer-backed shell tools and the MCP servers are all
		// bolted on above), so this is the first moment the check can see
		// cloud_bash and friends — and the last moment before the process
		// starts answering turns with them.
		if kernel == managersvcaiops.KernelPig {
			if cerr := checkMutatingToolsDeclared(rootCtx, chatRT.Tools(), kernelGate); cerr != nil {
				log.Error("aiops: refusing to serve the PiG kernel", slog.Any("err", cerr))
				return
			}
		}
	}
	if secretbox.KeyIsWeak() {
		log.Warn("secret vault: OPSKEEPER_SECRET_KEY unset — credentials encrypted with an INSECURE built-in key; set OPSKEEPER_SECRET_KEY (32+ random chars) for real at-rest protection")
	}
	log.Info("marketplace wired",
		slog.Bool("dev_mode", mpDevMode),
		slog.Bool("skill_reload", mpSkillReg != nil),
		slog.Bool("agent_reload", mpAgentReg != nil),
		slog.Any("require_signed_sources", mpRequireSigned),
		slog.Bool("pinned_pubkey", mpPinnedKey != ""),
	)

	// Build the manager-scoped web_search built-in with its dependencies
	// and put it back in the catalogue. Default provider is SearXNG
	// (zero-config, docker-internal). The skill returns a skipped_reason
	// envelope when the chosen provider is missing a key / unreachable, so
	// this is safe to call even before any operator configures the
	// integration.
	//
	// Replace rather than mutate: the executor init() registered has no
	// resolver and would answer every call with "SearXNG at its default
	// URL, no key" for the life of the process. A registered instance that
	// can be reconfigured after the fact is the thing this line used to do,
	// through a package-level setter, and it is the reason the skill could
	// not be tested in parallel.
	skillcore.Replace(skillbuiltin.NewWebSearch(skillbuiltin.WebSearchDeps{
		Resolver: managerbizsetting.NewWebSearchResolver(settingSvc),
	}))

	// Subprocess skill loader: walks each allowlist root and registers
	// SubprocessSkills for every skill.json found. Empty dir list =
	// nothing loaded; missing dirs are logged and skipped so a fresh
	// install with no /etc/opskeeper/skills boots cleanly.
	if loaded, err := skillcore.LoadDirs(skillcore.LoaderConfig{
		Dirs: cfg.Skills.ExternalDirs,
		Logger: func(format string, args ...any) {
			log.Info(fmt.Sprintf(format, args...), slog.String("comp", "skill-loader"))
		},
	}); err != nil {
		log.Warn("skill loader returned error",
			slog.Int("loaded", loaded),
			slog.Any("err", err),
		)
	} else if loaded > 0 {
		log.Info("subprocess skills loaded", slog.Int("count", loaded))
	}

	// Auto-register safe skills as LLM function-calling tools so the AI
	// agent can invoke them through the same audit + permission path
	// the HTTP layer uses. Mutating / dangerous classes are gated behind
	// PR-G4 SOP signing and never auto-registered for the LLM.
	toolsReg.RegisterSafeSkills(skillSvc)
	// Inventory bridge: register every BaseTool in the bag as a skill so
	// /skills surfaces the complete cloud-side capability inventory.
	// Runs regardless of agent kernel (legacy / graph) so the page is
	// populated either way. Skipped tools (already exist as skills via
	// skill_bridge) are silently bypassed. Idempotent.
	{
		invBag := toolsReg.BuildBaseTools()
		invBag = aiopshost.AppendHostFilesTools(invBag, fbClient, edgeUC, deviceUC, log)
		toolsReg.RegisterBaseToolsAsSkills(invBag, log.With(slog.String("comp", "inventory-bridge")))
		// Re-merge so flow `tool` nodes can run tools registered after the
		// invoker was first built — cloud_bash (its proposer is wired above)
		// + host-files tools. Without this they report "unknown tool".
		flowInvoker.mergeBag(invBag)
	}

	promProxySvc := managersvcprom.New(signer)
	// Wire the cloud-Prom query client into the proxy handler so the
	// SPA's Monitor page can issue range queries through the same
	// /v1/prometheus auth gate launch + auth already use. promQueryClient
	// is nil when OPSKEEPER_PROM_ENABLED=false; the handler 503s in that
	// case rather than crashing.
	var promProxyQuerier managerserverprom.PromQuerier
	if promQueryClient != nil {
		promProxyQuerier = promQueryClient
	}
	promProxyHandler := managerserverprom.NewHandlerWithProm(promProxySvc, promProxyQuerier)
	incidentHandler := managerserverincident.NewHandler(incidentcontrol.NewSQLRepository(db), repairPreviewRepository)

	// otelhttpmw is the OTel HTTP middleware factory. Each request gets
	// a span named after its method + matched chi route. Built once and
	// reused; nil-safe even when tracing.Init returned a no-op tracer
	// provider (otel global stays as the default no-op).
	otelhttpmw := func(next http.Handler) http.Handler {
		return otelhttp.NewHandler(next, "opskeeper-manager",
			otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
				if route := chi.RouteContext(r.Context()).RoutePattern(); route != "" {
					return r.Method + " " + route
				}
				return r.Method + " " + r.URL.Path
			}),
		)
	}

	// Top-level mux.
	mux := chi.NewRouter()
	// OTel HTTP middleware — wraps every request in a span named
	// "{METHOD} {ROUTE_PATTERN}" so Tempo's spanmetrics generator can
	// derive traces_spanmetrics_latency_bucket per route. Routes added
	// after this middleware get traced; the bare /healthz / /readyz
	// endpoints below are also wrapped (cheap; they get filtered later
	// by service_name=opskeeper-manager,span_name=GET /healthz if you
	// want to exclude them).
	mux.Use(otelhttpmw)
	// ADR-026 self-obs HTTP metrics — runs after OTel so chi has populated
	// RouteContext before we read RoutePattern for the histogram label.
	mux.Use(managermiddleware.MetricsMiddleware)
	// HLD-010 audit middleware — captures mutating requests + auth failures.
	// Handlers can supersede the heuristic by calling middleware.SetAuditEvent.
	mux.Use(managermiddleware.AuditMiddleware(auditUC))
	// Platform-base-ha: /healthz is always 200; /readyz runs probes.
	mux.Get("/healthz", probesReg.LivenessHandler())
	mux.Get("/readyz", probesReg.ReadinessHandler(
		func() string {
			if leaderMgr != nil {
				return leaderMgr.InstanceID()
			}
			return "standalone"
		}(),
		func() string {
			if leaderMgr != nil && leaderMgr.IsDraining() {
				return "draining"
			}
			if leaderMgr != nil && leaderMgr.IsLeaderAny() {
				return "leader"
			}
			if leaderMgr != nil {
				return "follower"
			}
			return "standalone"
		},
		nil,
	))
	// Data plane auth verify lives outside /api so nginx can reach it
	// without JWT. Network policy (docker-internal only) is the gate;
	// nginx must NOT proxy_pass external traffic to /internal/auth/*.
	edgeAuthHandler.Register(mux)
	// A node reaches this one with its own credential, not a console session.
	llmGateway.Register(mux)

	// All BC HTTP lives under /api. Public iam routes (login / refresh)
	// skip the auth middleware; everything else goes through it via
	// chi.Router.Group.
	mux.Route("/api", func(api chi.Router) {
		iamHandler.RegisterPublic(api)
		promProxyHandler.RegisterPublic(api)
		// IM webhooks live OUTSIDE the bearer group — Feishu / DingTalk
		// can't carry our manager JWT. Auth comes from the platform
		// signature scheme inside the handler. nil when the service
		// account could not be ensured at boot (S-2 fail closed): the
		// route is simply not registered, so no event can reach an
		// agent run.
		if imbridgeHandler != nil {
			imbridgeHandler.RegisterPublic(api)
		}
		if cfg.Alert.WebhookToken != "" {
			alertHandler.RegisterPublic(api)
		}
		// serve_page: public read of an assistant-hosted HTML page (under /api
		// so nginx proxies it to the manager). The random token IS the
		// capability; id is validated to block path traversal.
		// Public share route: a minted, TTL-bounded token grants login-free
		// read. Pages themselves are NOT public — in-app viewing is authed
		// (GET /api/pages/{id} in the protected group); only an explicit share
		// exposes a page off-platform, mirroring the report /r/{token} model.
		api.Get("/p/{token}", func(w http.ResponseWriter, r *http.Request) {
			id, ok := verifyPageShareToken(cfg.JWT.Secret, chi.URLParam(r, "token"))
			if !ok {
				http.NotFound(w, r)
				return
			}
			b, err := pageStore.readPageHTML(id)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			writePageHTML(w, b)
		})
		// (admin endpoints registered inside the protected group below)

		api.Group(func(protected chi.Router) {
			protected.Use(auth.Middleware(signer))
			gitArtifacts.RegisterProtected(protected)
			// /v1/version — manager binary version, used by the SPA to
			// flag edges whose agent_version drifts from the manager's.
			// Inline rather than its own handler package because the
			// payload is one field; growing this past version + maybe a
			// build SHA would warrant lifting it out.
			protected.Get("/v1/version", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("content-type", "application/json")
				_, _ = w.Write([]byte(`{"manager_version":"` + version + `"}`))
			})
			// /v1/about — 「关于」页：运行中二进制绑定的发布记录（来自内嵌
			// RELEASE_VERSION.json）。与 /v1/version 分开：那个是 SPA 比
			// edge 版本的稳定单字段契约，这个是给人看的 release 元数据。
			protected.Get("/v1/about", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("content-type", "application/json")
				_ = json.NewEncoder(w).Encode(aboutPayload())
			})
			// /v1/version/deployment — rich deployment view
			// (Manager, Worker, plugin, server composition + health
			// + dependencies + one worked recovery example). Auth
			// gated because health DB pings run on each poll. The
			// response is deliberately secret-free (no DSNs / URLs).
			deploymentHandler, err := managerserverversion.NewHandler(
				managerserverversion.ManagerVersion(version),
				managerserverversion.Source{
					PluginPath:    "plugins/opskeeper-teamharness/dashboard/plugin.json",
					SkillsDir:     "plugins/opskeeper-teamharness/skills/agent",
					HealthService: deploymentHealthAdapter{svc: systemHealthSvc},
				},
			)
			if err != nil {
				log.Error("version: deployment handler init", slog.Any("err", err))
			} else {
				deploymentHandler.Register(protected)
			}
			// Hosted-page management (serve_page artifacts) for the operations
			// UI. The page CONTENT is served publicly by token at
			// /api/pages/{id}; these authed routes list + delete them.
			protected.Get("/v1/pages", func(w http.ResponseWriter, r *http.Request) {
				items, err := pageStore.List(r.Context())
				if err != nil {
					items = []pageMeta{}
				}
				w.Header().Set("content-type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(items)})
			})
			protected.Delete("/v1/pages/{id}", deleteHostedPage(pageStore))
			// Authed in-app read of a page (the SPA fetches this with its bearer
			// and renders it via iframe srcdoc — the page is NOT public).
			protected.Get("/pages/{id}", func(w http.ResponseWriter, r *http.Request) {
				id := chi.URLParam(r, "id")
				if !isHexToken(id) {
					http.NotFound(w, r)
					return
				}
				b, err := pageStore.readPageHTML(id)
				if err != nil {
					http.NotFound(w, r)
					return
				}
				writePageHTML(w, b)
			})
			// Mint a TTL-bounded public share link for a page (off-platform,
			// login-free) — mirrors POST /v1/reports/{id}/share.
			protected.Post("/v1/pages/{id}/share", shareHostedPage(pageStore, cfg.JWT.Secret))
			iamHandler.RegisterProtected(protected)
			edgeHandler.Register(protected)
			webshellHandler.Register(protected)
			deviceHandler.Register(protected)
			topologyHandler.Register(protected)
			metricHandler.Register(protected)
			monitorHandler.Register(protected)
			logsHandler.Register(protected)
			tracesHandler.Register(protected)
			aiopsHandler.Register(protected)
			// ai-observability cost slice (tasks 4.1/4.2): price-table
			// admin routes + write-time pricing. The service is the
			// pricingadmin usecase over the same gorm DB; RegisterPrices
			// is separate from Register so the four routes mount only when
			// the service is wired (nil service → 501, the trace precedent).
			aiopsHandler.SetPriceService(manageraiopsdata.NewPriceTableService(db))
			aiopsHandler.RegisterPrices(protected)
			// ai-usage-identity C 组：ai_budgets 管理路由。budgetWiring 由
			// main 早处装配（kernel 需要它的门）；nil service = 预算环未
			// 接线，四条路由挂 501（与价格的 nil 语义同形）。
			if budgetWiring.Svc != nil {
				aiopsHandler.SetBudgetService(budgetWiring.Svc)
				aiopsHandler.SetBudgetMeasurer(budgetWiring.Svc)
				aiopsHandler.RegisterBudgets(protected)
			}
			if nodeAgentHandler != nil {
				nodeAgentHandler.Register(protected)
			}
			alertHandler.Register(protected)
			// paperclip 只读镜像：给 Paperclip 的 OpsKeeper 集成插件提供它
			// 期望的只读聚合契约（opskeeper-paperclip-feasibility 3.2 只读部分）。
			// 鉴权是 OPSKEEPER_PAPERCLIP_TOKEN（只读服务身份、路径精确限定），
			// 在 auth.Middleware 里放行。NewHandler 在 ConsoleOrigin 或 Token
			// 为空时返回 nil（fail closed）：没有它们端点造不出约定必填的
			// opskeeperUrl/token 通路，注册一个半残路由比不注册更糟。
			if h := paperclip.NewHandler(alertSvc, alertSvc,
				manageralertdata.NewInvestigationRepo(db),
				paperclip.Config{ConsoleOrigin: cfg.PublicURL, Token: os.Getenv("OPSKEEPER_PAPERCLIP_TOKEN")},
			); h != nil {
				h.Register(protected)
			}
			loopHTTPHandler.Register(protected)
			managerserverloop.RegisterAdminRoutes(protected, managerserverloop.AdminRouteDeps{
				Enabled:    loopAdminEnabled,
				StateStore: loopRecoveryStateStore,
			})
			chatDiagHTTPHandler.Register(protected)
			systemHealthHandler.Register(protected)
			incidentHandler.Register(protected)
			systemUpgradeHandler.Register(protected)
			managerservercluster.NewHandler(leaderMgr, probesReg, startedAt).Register(protected)
			if imbridgeHandler != nil {
				imbridgeHandler.RegisterProtected(protected)
			}
			skillHandler.Register(protected)
			if knowledgeHandler != nil {
				knowledgeHandler.Register(protected)
			}
			settingHandler.Register(protected)
			integrationHandler.Register(protected)
			if capabilityHandler != nil {
				capabilityHandler.Register(protected)
			}
			marketplaceHandler.Register(protected)
			pluginReleaseHandler.Register(protected)
			// Every route here is admin: enrolment mints a credential
			// that lets a remote process act for a cluster, and a
			// publish puts new code onto hosts this root does not
			// administer directly.
			federation.handler.Register(protected)
			secretHandler.Register(protected)
			// /v1/mcp/servers 等 admin CRUD 仍走 protected（admin auth）
			// /v1/mcp（Worker JSON-RPC 入口）/v1/state/*/v1/hitl/* 走 Bearer GatewayKey
			// Bearer-auth 子路由独立挂在下方 api.Group，绕过 JWT 中间件。
			mcpHandler.RegisterCRUD(protected)
			approvalHandler.Register(protected)
			hitlProposalHandler.Register(protected)
			if dataguardHandler != nil {
				dataguardHandler.Register(protected)
			}
			promProxyHandler.RegisterProtected(protected)
			managerserveraudit.NewHandler(auditUC).Register(protected)
			reportHandler.Register(protected)
			flowHandler.Register(protected)
			// Runtime registry (runtime-management-gap §1.2 首切片，决策
			// 449)：四条路由挂 protected；五个只读观察者在此装配。
			// agentteams 的插件注册表与 bearer 子路由用的是同一
			// OPSKEEPER_PLUGINS_DIR，这里再建一份只读实例，不共享闭包
			// 内的可变 handler。
			runtimeRegistryHandler := managerserverruntimemgmt.NewHandler(
				runtimeStoreAdapter{db: db},
				buildRuntimeObservationSources(
					edgeUC,
					chatRT,
					agentteamsstate.NewManager(agentteamsLedgerPath()),
					managerserveragentteams.NewPluginRegistry(os.Getenv("OPSKEEPER_PLUGINS_DIR")),
					ph,
					managerPluginsDir,
					teamHarnessManifestPath(),
					strings.TrimSpace(os.Getenv("OPSKEEPER_REPAIR_PREVIEW_DSN")) != "",
					strings.TrimSpace(os.Getenv("OPSKEEPER_REPAIR_PREVIEW_WORKLOAD_FINGERPRINT")),
					poolFixtureURL,
				),
				nil,
			)
			runtimeRegistryHandler.Register(protected)
			// Task lifecycle（runtime-management-gap §2.2+§2.3）：
			// /v1/runtime-tasks 十二条路由。装配在
			// runtimemgmt_task_wiring.go（ ADR D-1）。
			mountRuntimeTaskRoutes(protected, db)
		})

		// AgentTeams Bearer-auth sub-router: 独立挂在 /api 之下，绕过 JWT 中间件。
		// 这是合并 PR #11 后的回归修复：原方案把 bearer 子路由嵌在 protected.Group 里，
		// 导致 /v1/mcp 同时被 JWT 中间件（验签 OPSKEEPER_JWT_SECRET）和 Bearer 中间件
		// （查 Higress API key）覆盖，没有 token 能同时通过。
		// 现在 bearer 子路由只挂自己的 auth.Middleware，JWT 中间件不再拦截 Worker 调用。
		api.Group(func(agentteamsRouter chi.Router) {
			agentteamsHigress := internalagentteams.NewHigressHTTPClientFromEnv()
			agentteamsMinIO := internalagentteams.NewMinIOBackend(
				os.Getenv("OPSKEEPER_MINIO_ENDPOINT"),
				os.Getenv("OPSKEEPER_MINIO_ACCESS_KEY"),
				os.Getenv("OPSKEEPER_MINIO_SECRET_KEY"),
				os.Getenv("OPSKEEPER_MINIO_BUCKET"),
				os.Getenv("OPSKEEPER_MINIO_SECURE") == "true",
			)
			// The identity source is a constructor argument, not a setter.
			// Before the cut these routes called mcpauth.FromContext as a
			// package function, which is a dependency no port can narrow;
			// now that the read is a port, an unconditional port passed
			// through a setter is a port a boot path can forget. As an
			// argument the compiler asks for it at every construction site.
			//
			// ContextIdentity is a zero-size struct, so there is nothing to
			// keep in sync — it reads the same request context the
			// authenticator below fills.
			agentteamsHandler := managerserveragentteams.NewHandler(
				agentteamsMinIO, nil,
				os.Getenv("OPSKEEPER_SKILLS_DIR"),
				mcpauth.ContextIdentity{},
			)
			if knowledgeUC != nil {
				agentteamsHandler.SetKnowledgeWriter(knowledgeUC)
			}
			agentteamsHandler.SetIncidentRecorder(incidentcontrol.NewSQLRepository(db))
			// The adapter, not the usecase. The port is declared in the
			// agentteams package and names nothing from alert; the adapter is
			// what turns "a filter and twenty-five columns" into "the two
			// columns a recovery closure needs", and doing it here would have
			// put the alert entity back on the consumer's side of the
			// boundary it was just cut from.
			agentteamsHandler.SetAlertIncidentResolver(managerbizalert.OpenAlertResolver{UC: alertUC})
			_ = agentteamsHigress // 用于 cmd/opskeeper/auth_agentteams.go 的 Bearer 中间件

			// Plugin 生命周期管理：filesystem registry + Bearer-auth CRUD/sync
			pluginRegistry := managerserveragentteams.NewPluginRegistry(os.Getenv("OPSKEEPER_PLUGINS_DIR"))
			pluginSync := buildPluginSyncClient(os.Getenv("OPSKEEPER_PLUGIN_SYNC_MODE"), log)
			pluginMaxZipBytes := parsePluginMaxZipBytes(os.Getenv("OPSKEEPER_PLUGIN_MAX_ZIP_BYTES"))
			// Same source as the routes above, and for the same reason: the
			// plugin routes log which consumer asked, so an unwired identity
			// there writes an empty consumer name into the audit trail
			// rather than refusing the request.
			agentteamsPluginHandler := managerserveragentteams.NewPluginHandler(
				pluginRegistry, pluginSync, nil, pluginMaxZipBytes,
				mcpauth.ContextIdentity{},
			)

			bearerAuth := newAgentTeamsAuthenticator(nil, signer)
			agentteamsRouter.Use(bearerAuth.Middleware)
			mcpHandler.RegisterJSONRPC(agentteamsRouter)
			agentteamsHandler.Register(agentteamsRouter)
			agentteamsPluginHandler.Register(agentteamsRouter)
		})

		if demoScenarioHandler != nil {
			api.Group(func(demoRouter chi.Router) {
				demoScenarioHandler.Register(demoRouter)
			})
		}
	})

	// Public (unauthenticated) report share route: /r/{token}. Mounted
	// on the root mux outside the auth group so a shared report opens
	// without a login (30-day TTL enforced in the biz layer).
	reportHandler.RegisterPublic(mux)

	// Platform-base-ha: register the 4 leader-only workers (migrate:runner
	// intentionally skipped — it serialises via MySQL GET_LOCK). Start/Stop
	// callbacks follow the leader.WorkerFunc contract (return error,
	// idempotent, ctx-respecting). Worker types are nil-safe so a partial
	// wiring (e.g. reportSchedulerReady=false when LLM isn't configured)
	// stays a clean no-op.
	if cfg.Leader.Enabled {
		if reportScheduler != nil {
			leaderMgr.Register(leader.Role("scheduler:report"),
				reportScheduler.Start, reportScheduler.Stop)
		}
		if flowScheduler != nil {
			leaderMgr.Register(leader.Role("scheduler:flow"),
				flowScheduler.Start, flowScheduler.Stop)
		}
		leaderMgr.Register(leader.Role("harness:runner"),
			harnessrunner.HarnessStart, harnessrunner.HarnessStop)
		if systemUpgradeSup != nil {
			leaderMgr.Register(leader.Role("upgrade:checker"),
				systemUpgradeSup.Start, systemUpgradeSup.Stop)
		}
		go leaderMgr.Run(rootCtx)
		log.Info("leader election: 4 workers registered (scheduler:report, scheduler:flow, harness:runner, upgrade:checker)")
	} else if systemUpgradeSup != nil {
		// Single-replica: the upgrade check runs inline.
		if err := systemUpgradeSup.Start(rootCtx); err != nil {
			log.Warn("upgrade supervisor start failed", slog.Any("err", err))
		}
	}

	apiServer := httpserver.New(cfg.HTTPAddr, mux, log.With(slog.String("listener", "api")))

	// Dedicated metrics listener on a separate port.
	metricsMux := chi.NewRouter()
	metricsMux.Handle("/metrics", prom.Handler(reg))
	metricsServer := httpserver.New(cfg.MetricsAddr, metricsMux, log.With(slog.String("listener", "metrics")))

	eg, egCtx := errgroup.WithContext(rootCtx)
	// PR-F: legacy metricIngester.Start flush loop removed — no MySQL writes.
	// eg.Go(func() error { return metricIngester.Start(egCtx) })
	// Platform-base-ha: mark draining ASAP on SIGTERM so /readyz
	// returns 503 before the HTTP server finishes draining.
	go func() {
		<-rootCtx.Done()
		if leaderMgr != nil {
			leaderMgr.MarkDraining()
			log.Info("shutdown: marked draining (readyz → 503)")
		}
	}()
	eg.Go(func() error { return apiServer.Start(egCtx) })
	eg.Go(func() error { return metricsServer.Start(egCtx) })

	// ADR-026: DB pool sampler ticks every 10s. database/sql.DBStats is
	// the canonical source for OpenConnections / InUse / Idle / WaitCount
	// — same numbers the runtime would print under pprof. We pull through
	// gorm's underlying *sql.DB. WaitCount is a monotone counter inside
	// database/sql, so we expose the delta (DBStats already accumulates).
	eg.Go(func() error {
		if errDB != nil {
			log.Warn("db pool sampler: gorm.DB() failed; pool gauges will stay at zero", slog.Any("err", errDB))
			return nil
		}
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		var lastWait int64
		for {
			select {
			case <-egCtx.Done():
				return nil
			case <-t.C:
				s := sqlDB.Stats()
				prom.DBPoolOpenConns.Set(float64(s.OpenConnections))
				prom.DBPoolInUse.Set(float64(s.InUse))
				prom.DBPoolIdle.Set(float64(s.Idle))
				if s.WaitCount > lastWait {
					prom.DBPoolWaitCountTotal.Add(float64(s.WaitCount - lastWait))
					lastWait = s.WaitCount
				}
			}
		}
	})

	// The plugin release driver. It returns ctx.Err() on cancellation so
	// that stopping is never mistaken for finishing — its work is never
	// finished — but every other background loop here returns nil on
	// egCtx.Done() so that Ctrl-C is not reported as a failure. The
	// translation happens at this call site rather than inside Run, which
	// keeps Run honest for a caller that *wants* the distinction.
	eg.Go(func() error {
		err := pluginReleaseDriver.Run(egCtx)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	})

	// HLD-010: audit retention sweep — drops audit_logs rows older than
	// auditRetentionDays once a day at 03:00. Disabled when retention=0.
	eg.Go(func() error { return auditUC.RunRetention(egCtx, auditRetentionDays) })

	// ADR-026: chatruntime worker session sampler — surfaces orphan
	// worker accumulation as a gauge. The 161-orphan incident (v0.7.44)
	// would have lit up here at running > 10 for hours. Interval is 15s
	// because workers are short-lived and an orphan is unusual; faster
	// polling would just thrash the mutex.
	if chatRT != nil {
		eg.Go(func() error {
			t := time.NewTicker(15 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-egCtx.Done():
					return nil
				case <-t.C:
					running, pending := chatRT.CountWorkersByStatus()
					prom.SetWorkerSessions(running, pending)
				}
			}
		})
	}

	// RCA investigator inflight gauge — samples concurrency cap usage.
	// Same 15s cadence as the worker sampler; cheap channel-len read.
	if rcaInvConcrete != nil {
		eg.Go(func() error {
			t := time.NewTicker(15 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-egCtx.Done():
					return nil
				case <-t.C:
					prom.InvestigatorInflight.Set(float64(rcaInvConcrete.InflightCount()))
				}
			}
		})
	}

	// ai_call_dumps TTL sweeper (ai-session-audit D3, task 2.5): deletes
	// dump rows whose expires_at has passed. Hourly cadence — a 7-day TTL
	// leaves hours of slack between sweeps, so rows die at most ~1h past
	// their deadline and the sweep itself is one indexed range delete.
	// Runs unconditionally rather than only when the capture flag is on:
	// rows outlive a runtime flag flip by design (关掉开关后已落数据按
	// TTL 自然过期), so the sweeper must outlive the flag too or the
	// last captured payloads would persist forever. A fresh boot with
	// the flag off simply finds an empty table and deletes nothing.
	// dbx-backed delete through the dumpsink repo, same connection pool
	// as every aiops table.
	{
		dumpSweeper := aiopsdumpsink.NewSweeper(manageraiopsdata.NewDumpSinkRepo(db), log.With(slog.String("comp", "ai-dumpsink")))
		eg.Go(func() error {
			// One sweep at boot: rows left behind by a previous process
			// (crash, or a flag flipped off then a restart) should not
			// wait an hour to start dying.
			dumpSweeper.Sweep(egCtx)
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for {
				select {
				case <-egCtx.Done():
					return nil
				case <-t.C:
					dumpSweeper.Sweep(egCtx)
				}
			}
		})
	}

	// ai_usage_records retention sweeper (ai-observability 8.3): fold
	// complete UTC days older than the retention window (default 90d,
	// OPSKEEPER_AI_USAGE_RETENTION_DAYS) into ai_usage_daily and delete
	// them from the hot table. Runs unconditionally — the flag read at
	// boot (newLedgerCompleter) only gates writes, the rows already
	// written still age out.
	startUsageRetentionLoop(egCtx, db, log)

	// Device presence reconciler: per-event MarkOnline/MarkOffline can't
	// flip a device offline when its edge no longer exists (hard delete) or
	// re-registered under a new fingerprint, and a manager restart while an
	// edge is offline leaves the denormalised flag stale. This sweep flips
	// online devices back offline when no linked edge is online — healing
	// orphan "ghost" devices that otherwise read as perpetually online in
	// the device list / query_devices. Runs once at boot, then every 60s
	// (same cadence as edge offline detection). See #145.
	eg.Go(func() error {
		if _, err := deviceUC.ReconcilePresence(egCtx); err != nil {
			log.Warn("device presence reconcile (boot) failed", slog.Any("err", err))
		}
		t := time.NewTicker(60 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-egCtx.Done():
				return nil
			case <-t.C:
				if _, err := deviceUC.ReconcilePresence(egCtx); err != nil {
					log.Warn("device presence reconcile failed", slog.Any("err", err))
				}
			}
		}
	})

	// Pipeline evaluator: runs metric_raw / metric_anomaly /
	// metric_forecast / metric_burn_rate rules on a ticker. Also refreshes
	// the edge_last_seen_seconds_ago gauge (replacement
	// for edge_absence). PromQuerier is nil-safe — deployments without
	// cloud Prom skip every metric_* rule and just keep the gauge fresh.
	var alertPromQuerier managerbizalert.PromQuerier
	if promQueryClient != nil {
		alertPromQuerier = promQueryClient
	}
	if cfg.Alert.Enabled {
		eg.Go(func() error { return alertRules.Loop(egCtx) })
		// Phase-B log_match / log_volume kinds need a Loki
		// client. nil means those kinds are silently skipped per tick;
		// they still appear in the rules cache for UI listing.
		var alertLogQuerier managerbizalert.LogQuerier
		if cfg.Logs.URL != "" {
			alertLogQuerier = pkglogquery.New(cfg.Logs.URL, log.With(slog.String("comp", "alert-logquery")))
		}
		pipelineEval := managerbizalert.NewPipelineEvaluator(managerbizalert.PipelineEvaluatorOpts{
			Usecase:         alertUC,
			Rules:           alertRules,
			Notifier:        notifyRouter,
			Resolver:        alertResolver,
			Inhibitor:       alertInhibitor,
			DefaultChannels: cfg.Notification.DefaultChannels,
			Cooldown:        cfg.Alert.Cooldown,
			Interval:        cfg.Alert.EvaluatorInterval,
			EdgeLister:      edgeUC,
			PromQuerier:     alertPromQuerier,
			LogQuerier:      alertLogQuerier,
			Log:             log.With(slog.String("comp", "alert-pipeline")),
		})
		eg.Go(func() error { return pipelineEval.Loop(egCtx) })

		// Delivery retry worker drains failed notification_deliveries with
		// linear backoff (delivery_tracking).
		retryWorker := managerbizalert.NewRetryWorker(managerbizalert.RetryWorkerOpts{
			Repo:        alertRepo,
			Notifier:    notifyRouter,
			Resolver:    alertResolver,
			Usecase:     alertUC,
			MaxAttempts: 5,
			Tick:        cfg.Alert.EvaluatorInterval,
			Log:         log.With(slog.String("comp", "alert-retry")),
		})
		eg.Go(func() error { return retryWorker.Loop(egCtx) })
	}

	// Optional crons: wire when ready to enable (leave commented for now).
	// metricDownsampler := managerbizmetric.NewDownsampler(metricWriter, metricReader, log)
	// eg.Go(func() error { return metricDownsampler.Loop(egCtx) })
	// metricRetention := managerbizmetric.NewRetention(metricWriter, log)
	// eg.Go(func() error { return metricRetention.Loop(egCtx) })

	err = eg.Wait()

	// Platform-base-ha: graceful shutdown sequence. HTTP servers were
	// already drained by the errgroup; here we close leader locks +
	// DB pool + Redis client.
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer shutCancel()
	shutdown.Graceful(shutCtx, shutdown.Options{
		LeaderMgr: leaderMgr,
		DB:        db,
		Redis:     redisCli,
		Logger:    log,
	})

	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("shutdown with error", slog.Any("err", err))
		os.Exit(1)
	}
	log.Info("opskeeper shutdown complete")
}

type hitlRecoveryAuditRepo struct {
	repo *managerdatahitlstore.Repo
}

// investigationRunner and transcriptReader are the two places where the
// alert domain's words meet the agent kernel's, and they live here rather
// than in either domain. That placement is the point: decision 118 cut
// the last aiops <-> alert cycle by giving biz/alert/investigator ports
// stated in its own value types, and a translation still has to happen
// somewhere. Putting it in the composition root means the alert domain
// never learns the agent's struct names and the agent never learns the
// alert domain's — and a reader looking for "how does an alert become an
// investigation" finds both halves on one screen instead of hunting
// through two packages.

type investigationRunner struct {
	runtime interface {
		SpawnWorker(ctx context.Context, req aiopschatruntime.SpawnRequest) (*aiopschatruntime.Worker, error)
		StopWorker(ctx context.Context, workerID string) error
	}
}

func (r investigationRunner) RunInvestigation(
	ctx context.Context,
	req investigator.InvestigationRequest,
) (investigator.InvestigationOutcome, error) {
	// Background: false is the contract, not a preference: the caller
	// owns the report row's lifecycle and needs the answer before it can
	// choose between ready, failed and salvaged.
	worker, err := r.runtime.SpawnWorker(ctx, aiopschatruntime.SpawnRequest{
		AgentName:   req.AgentName,
		Prompt:      req.Prompt,
		Background:  false,
		SessionKind: req.SessionKind,
		OwnerUserID: req.OwnerUserID,
	})
	if err != nil {
		return investigator.InvestigationOutcome{}, err
	}
	if worker == nil {
		// The nil-worker guard that used to live in the alert usecase,
		// written as a defensive check against a fake, belongs here:
		// this is the only side that can produce that value. Turning it
		// into an error keeps the old behaviour — the report row still
		// reaches a terminal state — now that a value return can no
		// longer smuggle a silent success past the caller.
		return investigator.InvestigationOutcome{}, errors.New("investigation runner: runtime returned no worker")
	}
	return investigator.InvestigationOutcome{
		WorkerID:  worker.ID,
		SessionID: worker.SessionID,
		Result:    worker.Result,
		Err:       worker.Err,
	}, nil
}

// Spawn implements the investigator's InvestigationSpawner port: it
// translates the domain request to the chatruntime's spawn call and
// projects the worker back to the fields the domain reads. Keeping the
// translation here is what lets the alert domain hold a narrow port
// instead of importing the kernel (decision 118's cycle stays cut).
func (r investigationRunner) Spawn(ctx context.Context, req investigator.InvestigationSpawnRequest) (investigator.SpawnedInvestigation, error) {
	worker, err := r.runtime.SpawnWorker(ctx, aiopschatruntime.SpawnRequest{
		AgentName:   req.AgentName,
		Prompt:      req.Prompt,
		Background:  req.Background,
		SessionKind: req.SessionKind,
		OwnerUserID: req.OwnerUserID,
	})
	if err != nil {
		return investigator.SpawnedInvestigation{}, err
	}
	if worker == nil {
		return investigator.SpawnedInvestigation{}, fmt.Errorf("investigator: spawn returned no worker")
	}
	return investigator.SpawnedInvestigation{
		Answer:    worker.Result,
		SessionID: worker.SessionID,
		Err:       worker.Err,
	}, nil
}

func (r investigationRunner) StopWorker(ctx context.Context, workerID string) error {
	return r.runtime.StopWorker(ctx, workerID)
}

type transcriptReader struct {
	repo managerbizaiops.SessionRepo
}

// ListMessages narrows a transcript row to the three fields the salvage
// path reads. The row will keep gaining columns as the chat runtime
// grows; this projection is what keeps those additions out of the alert
// domain's contract. A nil element is dropped rather than mapped to a
// zero value, so a hole in the transcript is a gap in the rendered
// summary instead of a fake empty message attributed to the assistant.
func (t transcriptReader) ListMessages(
	ctx context.Context,
	sessionID string,
	limit int,
) ([]investigator.TranscriptMessage, error) {
	rows, err := t.repo.ListMessages(ctx, sessionID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]investigator.TranscriptMessage, 0, len(rows))
	for _, m := range rows {
		if m == nil {
			continue
		}
		out = append(out, investigator.TranscriptMessage{
			Role:     m.Role,
			Content:  m.Content,
			ToolName: m.ToolName,
		})
	}
	return out, nil
}

func recoveryApprovalQueryFromRequest(
	request recovery.RecoveryProposalRequest,
	now time.Time,
) managerdatahitlstore.RecoveryApprovalQuery {
	return managerdatahitlstore.RecoveryApprovalQuery{
		ProposalID: request.ProposalID,
		SessionID:  request.SessionID,
		Kind:       request.Kind,
		Action:     request.Action,
		Resource:   request.Resource,
		Execution:  recoveryExecutionTo(request.Execution),
		Now:        now,
	}
}

func (r hitlRecoveryAuditRepo) ReserveApprovedProposal(ctx context.Context, request recovery.RecoveryProposalRequest) error {
	return r.repo.ReserveApprovedForRecovery(
		ctx,
		recoveryApprovalQueryFromRequest(request, time.Now().UTC()),
	)
}

func (r hitlRecoveryAuditRepo) CompleteReservedProposal(ctx context.Context, proposalID string, success bool, resultJSON string) error {
	return r.repo.CompleteRecoveryExecution(ctx, proposalID, success, resultJSON, time.Now().UTC())
}

// pluginEndpointResolver implements edgebiz.EndpointResolver: maps a
// plugin name to the URL the edge subprocess should push to. Two-tier
// resolution:
//
//  1. Admin-supplied URL in system_settings (loki.url / tempo.url) —
//     when set to a browser-/edge-reachable URL (e.g.
//     https://loki.customer.com), the edge pushes there directly.
//  2. Fallback: manager's PublicURL + the per-plugin path. The cloud
//     nginx then auth_request-gates and proxy_pass's into the
//     docker-internal Loki/Tempo. This is the "out of the box" path
//     where loki.url still equals the env-seeded http://loki:3100,
//     which is unreachable from the edge.
//
// We treat any URL whose hostname looks like the docker-internal
// service name (loki, tempo, prometheus, grafana) — i.e. has no dot
// and no port-without-host — as a marker that the admin hasn't
// overridden the seed and we should fall through to PublicURL.
// modelEndpointResolver implements the manager half of the plan's 0.2:
// name the model endpoint once, cluster-wide, instead of provisioning each
// host's environment by hand.
//
// It is a sibling of pluginEndpointResolver and reads the same two inputs
// that one does — the manager's own public URL and a resolved model slug —
// so a node is pointed at the gateway the console's model picker already
// believes is the cluster default. When either is unknown it returns empty
// strings rather than guessing: an empty answer is the node's signal to
// leave its own configuration alone, which is the correct behaviour for a
// manager that has no public URL yet.
type modelEndpointResolver struct {
	publicURL string
	models    *pigmodel.Registry
}

// AgentEndpoint returns the base URL (suffix included) and the default model
// slug. Both may be empty; see the type comment.
func (r modelEndpointResolver) AgentEndpoint(ctx context.Context) (string, string) {
	if r.publicURL == "" {
		return "", ""
	}
	model := ""
	if r.models != nil {
		// The cluster default, resolved exactly as GET /v1/models resolves
		// it. A failure here is not an error the heartbeat should carry: a
		// node that cannot learn the slug still gets the endpoint and uses
		// the endpoint's own default, which is a working deployment.
		if resolved, _, err := r.models.Model(ctx, domain.ModelSelection{}); err == nil && resolved != nil {
			model = resolved.ID
		}
	}
	return strings.TrimRight(r.publicURL, "/") + "/v1", model
}

type pluginEndpointResolver struct {
	publicURL string
	loki      *managerbizsetting.LokiResolver
	tempo     *managerbizsetting.TempoResolver
}

func (r pluginEndpointResolver) Endpoint(ctx context.Context, plugin string) string {
	switch plugin {
	case "logs":
		if r.loki != nil {
			if u := edgeReachableLokiURL(r.loki.URL(ctx)); u != "" {
				return u + "/loki/api/v1/push"
			}
		}
		if r.publicURL == "" {
			return ""
		}
		return r.publicURL + "/loki/api/v1/push"
	case "traces":
		if r.tempo != nil {
			if u := edgeReachableTempoURL(r.tempo.URL(ctx)); u != "" {
				// If the admin URL already includes /v1/traces (some
				// OTLP endpoints publish the path inline), respect it.
				if strings.HasSuffix(u, "/v1/traces") {
					return u
				}
				return u + "/v1/traces"
			}
		}
		if r.publicURL == "" {
			return ""
		}
		return r.publicURL + "/v1/traces"
	}
	return ""
}

// edgeReachableLokiURL returns the URL when it looks like an
// admin-configured external endpoint (a public hostname or IP), and ""
// when it's the docker-internal seed which the edge can't reach. The
// caller falls back to the manager's PublicURL in the latter case.
func edgeReachableLokiURL(u string) string {
	if !isEdgeReachableURL(u) {
		return ""
	}
	return strings.TrimRight(u, "/")
}

func edgeReachableTempoURL(u string) string {
	if !isEdgeReachableURL(u) {
		return ""
	}
	return strings.TrimRight(u, "/")
}

// isEdgeReachableURL reports whether the URL looks reachable from an
// edge across the public internet. The seed values from cfg.Logs.URL /
// cfg.Traces.URL point at docker-service hostnames (loki, tempo) which
// resolve only on the manager's compose network.
func isEdgeReachableURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	parsed, err := neturl.Parse(raw)
	if err != nil || parsed.Host == "" {
		return false
	}
	host := parsed.Hostname()
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return false
	}
	// Docker compose service names have no dot and no IP form.
	if !strings.Contains(host, ".") {
		return false
	}
	return true
}

// edgeAuthAdapter bridges *managerbizedge.AccessKeyAuthenticator (which
// returns tunnel.Session) to the narrower edgeauth.Authenticator
// interface (which only needs the edge_id). Lives at the wiring site so
// edgeauth doesn't import the tunnel package.
type edgeAuthAdapter struct {
	authn *managerbizedge.AccessKeyAuthenticator
}

// globalTokenBudget adapts the console's daily-cap budget onto the node
// gateway's two-method seam.
//
// It exists because the two consumers want different shapes of the same
// question. The console's kernel asks per session and needs a user bucket;
// the gateway asks per node and has no user at all, so it passes the global
// bucket (user 0) — which is what the single-tenant deployment is, and is
// still correct in a multi-tenant one because the daily cap stays a global
// safety net (see config.LLMConfig.DailyTokenLimit).
//
// Both consumers hold the same *llm.InMemoryBudget, so a token spent by a
// node is the same token the console sees against its ceiling.
type globalTokenBudget struct {
	inner *llm.InMemoryBudget
}

// Check reports whether the global daily bucket has room for one more call.
func (b globalTokenBudget) Check(ctx context.Context, estPromptTokens int) error {
	return b.inner.Check(ctx, 0, estPromptTokens)
}

// Record adds a settled call's tokens to the global daily bucket.
func (b globalTokenBudget) Record(ctx context.Context, tokens int) error {
	return b.inner.Record(ctx, 0, tokens)
}

func (a edgeAuthAdapter) AuthenticateEdge(ctx context.Context, accessKey, secretKey string) (uint64, error) {
	sess, err := a.authn.Authenticate(ctx, accessKey, secretKey)
	if err != nil {
		return 0, err
	}
	return sess.EdgeID, nil
}

// firstNonEmpty returns the first non-empty string from its arguments,
// falling back to "" if all are empty. Used at the LLM provider wiring
// site to layer "config → env default → hard-coded default" without
// nesting ternaries.
// hypothesisAnglesFromEnv 解析 OPSKEEPER_INVESTIGATOR_HYPOTHESES：
// "default" → 内置四角度；逗号分隔 → 自定义；空/未设 → nil（单 worker）。
// patrolIntervalFromEnv 解析 OPSKEEPER_PATROL_INTERVAL（Go duration，默认 5m）。
func patrolIntervalFromEnv() time.Duration {
	if v := strings.TrimSpace(os.Getenv("OPSKEEPER_PATROL_INTERVAL")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return 5 * time.Minute
}

func hypothesisAnglesFromEnv() []string {
	v := strings.TrimSpace(os.Getenv("OPSKEEPER_INVESTIGATOR_HYPOTHESES"))
	if v == "" {
		return nil
	}
	if v == "default" {
		return investigator.DefaultHypothesisAngles
	}
	var angles []string
	for _, a := range strings.Split(v, ",") {
		if a = strings.TrimSpace(a); a != "" {
			angles = append(angles, a)
		}
	}
	return angles
}

// parseRegistryIndexes reads the registry env var.
//
// A malformed entry is dropped with a nil result rather than guessed at. The
// cost of dropping is a registry the operator configured that silently does
// not appear; the cost of guessing is fetching a URL nobody wrote down, which
// is the kind of thing an allowlist exists to prevent. Either way the caller
// logs the count, so a config that parsed to nothing is visible at boot.
func parseRegistryIndexes(v string) []managerbizmarketplace.RegistryIndex {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	var out []managerbizmarketplace.RegistryIndex
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, url, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		name, url = strings.TrimSpace(name), strings.TrimSpace(url)
		if name == "" || url == "" {
			continue
		}
		out = append(out, managerbizmarketplace.RegistryIndex{Name: name, URL: url})
	}
	return out
}

// marketplaceDevModeFromEnv resolves the marketplace DevMode flag from the
// raw OPSKEEPER_MARKETPLACE_DEVMODE value. Fail closed by design (S-1 of the
// marketplace-imbridge-fail-closed change): only an explicit "true" or "1"
// (case-insensitive) opens the bypass that skips the source allowlist and the
// signature gate. Unset, empty, "false", "0", and any misspelling all leave
// DevMode off — the previous reading treated unset as true, so a deployment
// that never mentioned the variable shipped with unsigned-pack installs
// allowed. Extracted as a function so the truth table is unit-testable;
// main.go's bare statements are not.
func marketplaceDevModeFromEnv(raw string) bool {
	v := strings.TrimSpace(raw)
	return strings.EqualFold(v, "true") || v == "1"
}

// normalizeMCPToolOutput keeps the MCP evidence chain whole when a BaseTool
// returns something that is not a JSON document. canonicalDigest (server/mcp)
// unmarshals the invoker's RawMessage to build the response digest, and the
// HTTP layer then embeds that digest in the audit-evidenced result — a plain
// string output (e.g. an HTML error page) would fail the unmarshal and the
// whole tools/call ends as an RPC error even though the tool ran and its
// audit pair was already booked. Wrapping here gives every downstream
// consumer (digest, structuredContent, client) one consistent JSON shape;
// already-valid JSON documents pass through untouched.
func normalizeMCPToolOutput(output string) (json.RawMessage, error) {
	if json.Valid([]byte(output)) {
		return json.RawMessage(output), nil
	}
	envelope, err := json.Marshal(map[string]string{"output": output})
	if err != nil {
		return nil, fmt.Errorf("normalize MCP tool output: %w", err)
	}
	return envelope, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func dedupeModels(vals ...string) []string {
	seen := make(map[string]struct{}, len(vals))
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// pigAgentDir picks the PiG configuration directory for this process.
//
// It holds no secret. OpsKeeper injects credentials into PiG's model
// registry rather than performing a login, so the only thing PiG ever
// writes here is the empty auth.json it creates on startup — the directory
// is agent *configuration*, not a key store.
//
// OPSKEEPER_PIG_HOME is honoured so an operator debugging "which model did
// the agent actually pick" can look at the directory rather than at a log
// line. The fallback is a per-process temp directory rather than a fixed
// path: two managers on one host must not share an agent directory, and a
// fixed path under the working directory would be picked up by whatever
// build artefact happened to be deployed there.
func pigAgentDir(log *slog.Logger) string {
	if dir := strings.TrimSpace(os.Getenv("OPSKEEPER_PIG_HOME")); dir != "" {
		return dir
	}
	dir, err := os.MkdirTemp("", "opskeeper-pig-")
	if err != nil {
		// Not fatal, and not worth failing a boot over: NewRuntime creates
		// the directory anyway, and a process that cannot make a temp dir
		// is going to fail on its database long before it fails here.
		log.Warn("pig: no temp dir for the agent configuration; falling back to ./.pig",
			slog.Any("err", err))
		return filepath.Join(".", ".pig")
	}
	log.Debug("pig: agent configuration directory", slog.String("dir", dir))
	return dir
}

// newPigRuntime builds the process-wide PiG runtime: the model registry every
// session resolves against, the extension runner, and the working directory
// every turn runs in.
//
// It is a named function rather than an inline literal so that the working
// directory can be asserted instead of read. The two fields below are the
// two halves of the containment story — where the credentials live, and
// where a tool's relative paths resolve — and both were wrong at least once
// in a way that no caller could see (decisions 31, 171).
func newPigRuntime(log *slog.Logger, abort context.Context) (*pigcoding.Runtime, error) {
	return pigcoding.NewRuntime(pigcoding.RuntimeOptions{
		AgentDir: pigAgentDir(log),
		// CWD is the one field here that is a containment decision rather
		// than a path. Every turn's relative paths resolve against it, and
		// PiG discovers a session's skills, prompt templates and context
		// files under it, so "." would mean "whatever directory the
		// operator happened to start the manager from" — the repository in
		// a developer checkout, the application root in a container — with
		// any file dropped there participating in the control plane's
		// prompt.
		//
		// SessionStartOptions.CWDOverride cannot fix this per turn: PiG only
		// reads it when resuming a session whose stored cwd is gone.
		// Measured in pigcontract (decision 171).
		CWD:          pigWorkDir(log),
		AbortContext: abort,
	})
}

// pigWorkDir is the working directory every control-plane agent turn runs in.
//
// It is empty, it is 0700, and the process owns it. The alternative — running
// every turn in the directory the manager was started from — is what this
// replaced: in a developer checkout that is the repository, and in a
// container it is the application root, so a relative path in a tool call
// would resolve against OpsKeeper's own source tree.
//
// It is deliberately NOT the agent directory. That one holds the PiG
// configuration (models.json, settings.json, auth state) and is read by the
// runtime to build the provider catalog; a working directory that shares a
// tree with the credential files is one path-resolution mistake away from
// being an exfiltration route.
//
// A failure to create it is not fatal in the way a missing database is,
// but it is not silently ignored either: falling back to "." would
// reinstate the exact behaviour this function exists to remove, so the
// fallback names the problem in the log and uses a fresh temp directory.
func pigWorkDir(log *slog.Logger) string {
	dir, err := os.MkdirTemp("", "opskeeper-pig-work-")
	if err != nil {
		log.Error("pig: no working directory for agent turns; relative paths "+
			"will resolve against the process working directory, which is "+
			"whatever directory the manager was started from",
			slog.Any("err", err))
		return "."
	}
	_ = os.Chmod(dir, 0o700)
	log.Debug("pig: agent working directory", slog.String("dir", dir))
	return dir
}

// reportLLMReady reports whether a report can actually be generated.
//
// It asks the Sync — the same published state an unpinned turn resolves
// against — rather than re-deriving a default from the settings rows. A
// readiness probe that computed its own answer was a second implementation
// of "the default", and two implementations drift: the probe reported green
// while the first report of the day failed, which is the worst possible split
// because the operator sees the green one.
func reportLLMReady(sync *llmpig.Sync) func(context.Context) error {
	return func(context.Context) error {
		if sync == nil || sync.Default() == "" {
			return fmt.Errorf("%w: LLM provider not configured", errs.ErrNotWiredYet)
		}
		return nil
	}
}

// dedupeModels returns vals with empty strings dropped and duplicates
// removed, preserving first-seen order. The OpenAI model catalog is built
// as [configuredModel, "gpt-4o", "gpt-4-turbo"]; out-of-box the configured
// model defaults to "gpt-4o", which would otherwise list "gpt-4o" twice in
// the SPA model picker.
// chainInvestigators fans an incident out to multiple alert.Investigator
// implementations (legacy ai_initial_diagnosis + new structured RCA).
// nil entries are skipped; an all-nil input returns nil so the caller
// can decide whether to even call SetInvestigator.
func chainInvestigators(invs ...managerbizalert.Investigator) managerbizalert.Investigator {
	live := make([]managerbizalert.Investigator, 0, len(invs))
	for _, i := range invs {
		if i != nil {
			live = append(live, i)
		}
	}
	if len(live) == 0 {
		return nil
	}
	if len(live) == 1 {
		return live[0]
	}
	return investigatorChain(live)
}

type investigatorChain []managerbizalert.Investigator

func (c investigatorChain) InvestigateAsync(in *managermodelalert.Incident) {
	for _, i := range c {
		i.InvestigateAsync(in)
	}
}

// mentionResolverAdapter shuttles between agent.Mention (the type
// agent.go uses internally to keep its dependency surface narrow) and
// mentions.Mention (the biz layer's type). One copy on each Run is
// negligible; the alternative — leaking biz/aiops/mentions into the
// agent package — would invert the dep direction.
type mentionResolverAdapter struct {
	inner *managerbizaiopsmentions.Searcher
}

func (a mentionResolverAdapter) Resolve(ctx context.Context, in []aiopsagent.Mention) []string {
	if a.inner == nil || len(in) == 0 {
		return nil
	}
	out := make([]managerbizaiopsmentions.Mention, 0, len(in))
	for _, m := range in {
		out = append(out, managerbizaiopsmentions.Mention{
			Type:  managerbizaiopsmentions.Type(m.Type),
			ID:    m.ID,
			Label: m.Label,
		})
	}
	return a.inner.Resolve(ctx, out)
}

// chatruntimeMentionAdapter is the same translation as
// mentionResolverAdapter but for the chatruntime.Mention shape (the
// new graph kernel's local type — kept separate from agent.Mention so
// chatruntime doesn't import agent).
type chatruntimeMentionAdapter struct {
	inner *managerbizaiopsmentions.Searcher
}

func (a chatruntimeMentionAdapter) Resolve(ctx context.Context, in []aiopschatruntime.Mention) []string {
	if a.inner == nil || len(in) == 0 {
		return nil
	}
	out := make([]managerbizaiopsmentions.Mention, 0, len(in))
	for _, m := range in {
		out = append(out, managerbizaiopsmentions.Mention{
			Type:  managerbizaiopsmentions.Type(m.Type),
			ID:    m.ID,
			Label: m.Label,
		})
	}
	return a.inner.Resolve(ctx, out)
}

// chatruntimeSpawnerShim adapts a *chatruntime.Runtime to the narrow
// tools.WorkerSpawner interface. The tools package can't import
// chatruntime (chatruntime already depends on tools/basetool), so this
// shim lives at the wiring site where both packages are visible.
//
// — the AgentTool / SendMessage / TaskStop trio talk
// through this shim; the shim translates between the seam-side request
// shape (tools.SpawnWorkerRequest) and the kernel's native shape
// (chatruntime.SpawnRequest), and threads the per-request streaming
// emitter from ctx so a background worker's task_notification frame
// lands on the user's SSE channel.
type chatruntimeSpawnerShim struct {
	rt *aiopschatruntime.Runtime
}

func (s chatruntimeSpawnerShim) SpawnWorker(ctx context.Context, req aiopstools.SpawnWorkerRequest) (*aiopstools.WorkerHandle, error) {
	w, err := s.rt.SpawnWorker(ctx, aiopschatruntime.SpawnRequest{
		AgentName:     req.AgentName,
		Prompt:        req.Prompt,
		Background:    req.Background,
		ParentSession: req.ParentSession,
		ParentEmit:    aiopschatruntime.EmitFromContext(ctx),
		Locale:        req.Locale,
		Provider:      req.Provider,
		Model:         req.Model,
	})
	if err != nil {
		return nil, err
	}
	return workerToHandle(w), nil
}

func (s chatruntimeSpawnerShim) SendToWorker(ctx context.Context, workerID, message string) error {
	return s.rt.SendToWorker(ctx, workerID, message)
}

func (s chatruntimeSpawnerShim) StopWorker(ctx context.Context, workerID string) error {
	return s.rt.StopWorker(ctx, workerID)
}

func (s chatruntimeSpawnerShim) GetWorker(workerID string) (*aiopstools.WorkerHandle, bool) {
	w, ok := s.rt.GetWorker(workerID)
	if !ok {
		return nil, false
	}
	return workerToHandle(w), true
}

// chatruntimeReviewSpawner lets the decorator chain wrap mutating base tools
// before the Runtime value exists. buildAIOpsRuntime binds the runtime after
// NewRuntime returns; until then mutating tools fail closed.
type chatruntimeReviewSpawner struct {
	mu sync.RWMutex
	rt *aiopschatruntime.Runtime
}

func (s *chatruntimeReviewSpawner) SetRuntime(rt *aiopschatruntime.Runtime) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rt = rt
}

func (s *chatruntimeReviewSpawner) SpawnReviewer(ctx context.Context, req aiopstoolsdec.ReviewSpawnRequest) (*aiopstoolsdec.ReviewSpawnResult, error) {
	s.mu.RLock()
	rt := s.rt
	s.mu.RUnlock()
	if rt == nil {
		return nil, fmt.Errorf("reviewer runtime not wired")
	}
	w, err := rt.SpawnWorker(ctx, aiopschatruntime.SpawnRequest{
		AgentName:  req.AgentName,
		Prompt:     req.Prompt,
		Background: false,
		ParentEmit: aiopschatruntime.EmitFromContext(ctx),
	})
	if err != nil {
		return nil, err
	}
	return &aiopstoolsdec.ReviewSpawnResult{
		TaskID: w.ID,
		Result: w.Result,
		Err:    w.Err,
	}, nil
}

// reportRunner is the second place where a domain's words meet the agent
// kernel's, and for the same reason as investigationRunner above: decision
// 253 gave biz/report a port stated in its own value types, and a
// translation still has to happen somewhere. It lives in the composition
// root so neither domain learns the other's struct names.
//
// It is deliberately a separate type from investigationRunner rather than a
// second method on it. The two requests genuinely differ — this one carries
// a Locale (a report is written for a person to read) and the alert domain's
// does not (its transcripts are salvaged into a summary, not shown) — so one
// shared type would have to carry both fields with one of them always zero,
// which is the mirror image of the problem decision 253 just fixed.
//
// Background is hard-coded false and that is the contract both callers
// share: the caller owns the row's lifecycle and has to choose a terminal
// state before it can flip it.
type reportRunner struct {
	rt *aiopschatruntime.Runtime
}

func (r reportRunner) RunReporter(
	ctx context.Context,
	req managerbizreport.ReporterRequest,
) (managerbizreport.ReporterOutcome, error) {
	worker, err := r.rt.SpawnWorker(ctx, aiopschatruntime.SpawnRequest{
		AgentName:   req.AgentName,
		Prompt:      req.Prompt,
		Background:  false,
		SessionKind: req.SessionKind,
		OwnerUserID: req.OwnerUserID,
		Locale:      req.Locale,
	})
	if err != nil {
		return managerbizreport.ReporterOutcome{}, err
	}
	if worker == nil {
		// The nil-worker guard that used to live in the report generator,
		// written as a defensive check against a fake, belongs here: this
		// is the only side that can produce that value. Turning it into
		// an error keeps the old behaviour — the report row still
		// reaches a terminal state — now that a value return can no
		// longer smuggle a silent success past the caller, which is what
		// a nil worker with a nil error used to do.
		return managerbizreport.ReporterOutcome{}, errors.New("report runner: runtime returned no worker")
	}
	return managerbizreport.ReporterOutcome{
		SessionID: worker.SessionID,
		WorkerID:  worker.ID,
		Result:    worker.Result,
		Err:       worker.Err,
	}, nil
}

// reportDelivererShim implements bizreport.Deliverer over the alert
// channel store + notify router, so biz/report stays free of the
// notify / alert imports. For each channel id it loads the
// notification_channels row, builds the matching notify.Sender
// (BuildSenderFromChannel — same path the alert notifier uses), and
// sends the report summary as a markdown message. v1 ships the
// markdown-text form across every channel type; a Feishu interactive
// card is a future enhancement that would extend notify.Sender.
type reportDelivererShim struct {
	channels *manageralertdata.Repo
	router   *notify.Router
}

func (s reportDelivererShim) Deliver(ctx context.Context, summary managerbizreport.DeliverySummary, channelIDs []uint64) []managerbizreport.DeliveryRecord {
	out := make([]managerbizreport.DeliveryRecord, 0, len(channelIDs))
	for _, id := range channelIDs {
		rec := managerbizreport.DeliveryRecord{ChannelID: id, SentAt: time.Now().UTC()}
		ch, err := s.channels.GetChannelByID(ctx, id)
		if err != nil {
			rec.Status = "failed"
			rec.Error = "channel not found"
			out = append(out, rec)
			continue
		}
		rec.ChannelType = ch.ChannelType
		if !ch.Enabled {
			rec.Status = "failed"
			rec.Error = "channel disabled"
			out = append(out, rec)
			continue
		}
		sender, err := managerbizalert.BuildSenderFromChannel(ch)
		if err != nil {
			rec.Status = "failed"
			rec.Error = err.Error()
			out = append(out, rec)
			continue
		}
		msg := notify.Message{
			Subject:    summary.Title,
			Body:       summary.MarkdownSummary(),
			Severity:   notify.SeverityInfo,
			Source:     "report",
			OccurredAt: time.Now().UTC(),
		}
		if err := s.router.SendVia(ctx, msg, sender); err != nil {
			rec.Status = "failed"
			rec.Error = err.Error()
		} else {
			rec.Status = "sent"
		}
		out = append(out, rec)
	}
	return out
}

// workerToHandle copies the chatruntime.Worker fields the tools layer
// cares about into the seam-side shape. Duration is computed from
// StartedAt + EndedAt when both are set; zero otherwise.
func workerToHandle(w *aiopschatruntime.Worker) *aiopstools.WorkerHandle {
	if w == nil {
		return nil
	}
	out := &aiopstools.WorkerHandle{
		ID:         w.ID,
		AgentName:  w.AgentName,
		Status:     string(w.Status),
		Background: w.Background,
		Result:     w.Result,
		Err:        w.Err,
	}
	if !w.StartedAt.IsZero() && w.EndedAt != nil {
		out.DurationMs = w.EndedAt.Sub(w.StartedAt).Milliseconds()
	}
	return out
}

// agentRegistryShim adapts *chatruntime.AgentRegistry to the local
// tools.SubagentRegistry seam. AgentTool only needs to validate
// that a subagent_type exists at args-parse time — see agent_tool.go.
type agentRegistryShim struct {
	inner *aiopschatruntime.AgentRegistry
}

func (s agentRegistryShim) HasAgent(name string) bool {
	if s.inner == nil {
		return false
	}
	_, ok := s.inner.ByName(name)
	return ok
}

// loadBootstrapRegistries walks ./agents + ./skills + the marketplace
// skill root and returns populated registries. Called once at boot
// regardless of kernel choice, so /v1/agents has data to render even
// when the chat runtime can't build (no LLM provider, build failure).
//
// Env knobs mirror the values buildAIOpsRuntime used to read inline:
//
//	OPSKEEPER_BUILTIN_AGENTS_ROOT  default ./agents
//	OPSKEEPER_BUILTIN_SKILLS_ROOT  default ./skills
//	OPSKEEPER_SKILLS_ROOT          default /var/lib/opskeeper/skills (marketplace mutable root)
func loadBootstrapRegistries(log *slog.Logger, modelCatalog *llmpig.CatalogView) (*aiopschatruntime.SkillRegistry, *aiopschatruntime.AgentRegistry) {
	builtinSkillsRoot := firstNonEmpty(os.Getenv("OPSKEEPER_BUILTIN_SKILLS_ROOT"), "./skills")
	builtinAgentsRoot := firstNonEmpty(os.Getenv("OPSKEEPER_BUILTIN_AGENTS_ROOT"), "./agents")
	marketplaceSkillsRoot := firstNonEmpty(os.Getenv("OPSKEEPER_SKILLS_ROOT"), "/var/lib/opskeeper/skills")
	skillReg := aiopschatruntime.NewSkillRegistry()
	agentReg := aiopschatruntime.NewAgentRegistry()
	loadRes, loadErr := aiopschatruntime.LoadAll(aiopschatruntime.LoadAllConfig{
		SkillsRoot:       builtinSkillsRoot,
		AgentsRoot:       builtinAgentsRoot,
		ExtraSkillsRoots: []string{marketplaceSkillsRoot},
	})
	if loadErr != nil {
		log.Warn("chatruntime: load all", slog.Any("err", loadErr))
		return skillReg, agentReg
	}
	skillReg.AddAll(loadRes.Skills)
	agentReg.AddAll(loadRes.Agents)
	// Persona model-binding validation (per-role-model-routing D2):
	// a binding that names an unknown provider or an unoffered model
	// degrades here — before any spawn can fail on it — and leaves a
	// warning the log loop below already knows how to surface.
	for _, ag := range loadRes.Agents {
		res := aiopschatruntime.ResolvePersonaBinding(modelCatalog, ag.Name, "agents/"+ag.Name, ag.Provider, ag.Model)
		if res.Warning != nil {
			ag.Provider, ag.Model = res.Provider, res.Model
			agentReg.AddWarnings([]aiopschatruntime.LoadWarning{*res.Warning})
		}
	}
	skillReg.AddWarnings(loadRes.Warnings)
	log.Info("chatruntime: loaded skills + agents",
		slog.Int("skills", len(loadRes.Skills)),
		slog.Int("agents", len(loadRes.Agents)),
		slog.Int("warnings", len(loadRes.Warnings)))
	for _, w := range skillReg.Warnings() {
		log.Warn("chatruntime: skill warning",
			slog.String("path", w.Path), slog.String("code", w.Code), slog.String("reason", w.Reason))
	}
	for _, w := range agentReg.Warnings() {
		log.Warn("chatruntime: agent warning",
			slog.String("path", w.Path), slog.String("code", w.Code), slog.String("reason", w.Reason))
	}
	return skillReg, agentReg
}

// personaBindingFor reads a persona's (already validated at load)
// provider/model binding from the registry. Empty strings mean
// unbound — the caller routes with the inherited or default model
// (per-role-model-routing D3). A missing persona is not an error:
// deployments can rename or drop personas, and the investigator's
// zero-config wiring must keep working when they do.
func personaBindingFor(reg *aiopschatruntime.AgentRegistry, name string) (provider, model string) {
	if reg == nil {
		return "", ""
	}
	ag, ok := reg.ByName(name)
	if !ok || ag == nil {
		return "", ""
	}
	return strings.TrimSpace(ag.Provider), strings.TrimSpace(ag.Model)
}

// invModelSource labels where an investigator's model choice came
// from, for the wiring log lines. persona-bound when the persona
// named both halves; llm_default when it named neither.
func invModelSource(provider, model string) string {
	if provider != "" || model != "" {
		return "persona_binding"
	}
	return "llm_default"
}

// kernelWiring groups the extras the PiG loop needs.
//
// Grouped rather than added as four more positional parameters because they
// are consumed together, by one branch: a caller either has a complete
// kernel wiring or it is not selecting that loop at all.
type kernelWiring struct {
	// Kernel is what the operator selected. Every chatruntime kernel builds
	// one — including the retired "graph" spelling, which no longer has a
	// graph under it but does still mean "use chatruntime.Runtime".
	Kernel managersvcaiops.Kernel
	// Models is the settings-backed registry the one-shot completer already
	// uses. The kernel resolves through the same object so a provider's
	// transport and its prompt-cache session id are shared, not duplicated.
	Models *pigmodel.Registry
	// Gate decides whether a mutating call may run.
	//
	// It is the concrete DeferredGate rather than ports.ApprovalGate because
	// the assembly keeps using it as one: the MCP registrar adds declared
	// tools to it (kernelGate.Add) and the boot check reads Declared().
	// The kernel itself never sees this value directly — buildAIOpsRuntime
	// hands it a RecoverGate wrapping it (open-webui-adopt-governance,
	// recover-to-human), so a gate that panics, errors, or returns a
	// decision the port cannot express is a refusal, never a grant.
	Gate *agentkernel.DeferredGate
	// Audit receives the gate's decisions. The same ledger the rest of the
	// control plane writes to.
	Audit *managerbizaudit.Usecase
	// PiGRuntime is the process-wide PiG container, required only by the
	// SDK driver (KernelPigSDK). It is threaded rather than constructed
	// here so that the runtime the sessions come from is provably the same
	// one the model catalogue was published into and the same one an
	// operator's plugins were loaded through. A second container would be
	// a second extension runner, and a plugin that loaded into it would be
	// invisible to a turn driven by the first.
	PiGRuntime *pigcoding.Runtime
	// Sensitivity is the reader-tier gate every console tool call passes
	// through. Optional: nil leaves the chain ungated, which is a deployment
	// with no Data-Guard tiers rather than one where everything is permitted.
	Sensitivity ports.SensitivityGate
	// StreamOptionsDecorator lifts the registry's per-turn dump transport
	// (StreamOptions.Fetch, ai-session-audit D3) into the SDK session's
	// provider requests — the seam the session loop never sets on its own.
	// Built here from the concrete registry the wiring already carries;
	// ModelResolver, the kernel's own seam, is deliberately too narrow to
	// expose it. Nil (no dump hook installed) leaves the session path
	// exactly as pre-audit builds ran it. pigai.Model/StreamOptions are the
	// same types the kernel's own decorator field spells — aliases, not
	// projections — so the function passes through unchanged.
	StreamOptionsDecorator func(ctx context.Context, model *pigai.Model, options pigai.StreamOptions) (pigai.StreamOptions, error)
}

// buildAIOpsRuntime builds the chatruntime.Runtime when
// OPSKEEPER_AGENT_KERNEL is graph or pig. Returns (nil, err) on failure so
// the caller can fall back to the legacy kernel without a panic.
//
// coordinatorExtraToolNames are policy exceptions that are intentionally
// coordinator-owned even though they are not registry core tools in every
// deployment. The rest of the coordinator whitelist is derived from the
// registered ToolBag core tier so new core read/query tools do not need a
// second hard-coded entry here.
var coordinatorExtraToolNames = []string{
	// Lightweight direct reads added by this routing fix: cheap snapshots /
	// rankings should not bounce through AgentTool.
	"host_bash",
	"rank_edges",
	"find_outlier_edges",
	"query_alert_rules",
	// Legacy / optional tools that are appended after the initial registry bag,
	// or still live outside the BaseTool registry in some deployments.
	"search_web",
	// Approval/output primitives: these do not execute infrastructure changes
	// without a human approval or an explicit pre-configured channel/page sink.
	"cloud_bash",
	"install_skill",
	"serve_page",
	"send_im_message",
}

const defaultCoordinatorMaxTurns = 30

func buildCoordinatorToolNames(registered []aiopstoolsbase.BaseTool) []string {
	names := aiopstools.CoreToolNames(registered)
	return appendUniqueToolNames(names, coordinatorExtraToolNames...)
}

func appendUniqueToolNames(names []string, extra ...string) []string {
	seen := make(map[string]bool, len(names)+len(extra))
	out := make([]string, 0, len(names)+len(extra))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, name := range extra {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// Heavy on parameters because every dep flows through this site
// exactly once — the alternative (build the runtime inline in main)
// would balloon main() further and make wiring harder to read.
func buildAIOpsRuntime(
	ctx context.Context,
	cfg *config.Config,
	llmClient pigmodel.Completer,
	toolsReg *aiopstools.Registry,
	sessions managerbizaiops.SessionRepo,
	fbClient *managersvcfb.Client,
	edgeUC *managerbizedge.Usecase,
	deviceUC *managerbizdevice.Usecase,
	reg prometheus.Registerer,
	log *slog.Logger,
	skillReg *aiopschatruntime.SkillRegistry,
	agentReg *aiopschatruntime.AgentRegistry,
	resolver *managerbizsetting.LLMSettingsResolver,
	wiring kernelWiring,
	dailyBudget *llm.InMemoryBudget,
	// observe receives what each chat model call cost. Passed in rather than
	// built here: the ledger writer it writes through is the one the model
	// plane assembled, and there is one of it.
	observe ports.UsageObserver,
	// The ai-budget loop parts (ai-usage-identity C 组): the kernel's budget
	// gate and the loop main starts. Passed in rather than built here for the
	// same reason observe is: the approval/alert collaborators and the route
	// mounting live in main, and the gate is the composition of them.
	budgetBudget *BudgetWiring,
) (*aiopschatruntime.Runtime, error) {
	// 1. Model availability. The loop resolves its per-turn model through
	//    the settings-backed PiG registry (pigRegistry) on every call, so
	//    there are no per-provider inner ChatModels to compose here any
	//    more: an admin key rotation lands on the next turn instead of at
	//    the next restart.
	//
	//    What is still worth checking at boot is that the cluster has at
	//    least one usable credential. Without one every turn fails with a
	//    provider error, and the operator reads that as the product being
	//    broken rather than as a missing key; refusing here lets main fall
	//    back to the legacy loop and log which one is live.
	if resolver != nil {
		provCfgs, _, rerr := resolver.ResolveProviders(ctx)
		if rerr != nil {
			log.Warn("chatruntime: resolve providers", slog.Any("err", rerr))
		} else {
			usable := 0
			for _, pc := range provCfgs {
				if strings.TrimSpace(pc.APIKey) != "" {
					usable++
				}
			}
			if usable == 0 {
				return nil, fmt.Errorf("chatruntime: no LLM provider configured")
			}
		}
	}

	// 2. Tool bag — Registry.BuildBaseTools + AppendHostFilesTools,
	//    then wrap the whole thing through the standard decorator
	//    chain so audit / timeout / rate-limit / metric apply
	//    uniformly. The audit sink stays nil for PR-9 (chat_tool_calls
	//    writes still happen via the persistence callback in the
	//    graph kernel).
	//
	//    BuildBaseTools now returns a *tools.ToolBag
	//    (deferred-loading wrapper). When the bag size is below the
	//    deferral threshold (default 30, override via
	//    OPSKEEPER_TOOLBAG_DEFERRAL_THRESHOLD) the LLM still sees full
	//    schemas for everything; once the marketplace pushes us past
	//    threshold the specialty tier auto-redacts and the LLM
	//    fetches schemas via the always-loaded ToolSearch tool.
	bag := toolsReg.BuildBaseTools()
	bag = aiopshost.AppendHostFilesTools(bag, fbClient, edgeUC, deviceUC, log)
	baseTools := bag.SchemasForLLM()
	reviewSpawner := &chatruntimeReviewSpawner{}
	deps := aiopstoolsdec.Deps{
		Timeout:       15 * time.Second,
		Limiter:       aiopstoolsdec.NewTokenBucketLimiter(0),
		Registerer:    reg,
		ReviewSpawner: reviewSpawner,
	}
	wrapped := make([]aiopstoolsbase.BaseTool, 0, len(baseTools))
	for _, t := range baseTools {
		wrapped = append(wrapped, aiopstoolsdec.Wrap(t, deps))
	}

	// 3. Skill / Agent registries — pre-loaded by loadBootstrapRegistries
	//    in main() so /v1/agents populates even when the chat runtime
	//    can't build (no LLM provider configured yet, etc). We just take
	//    the references handed in here and continue with the chat-wiring
	//    work below.

	// Register the virtual "default" persona — the top-level chat
	// coordinator. **Curated toolbag** (not full bag): the coordinator
	// owns cheap read-only fleet facts / rankings / snapshots, while
	// multi-step diagnosis and domain-specific RCA still go through
	// AgentTool specialists. This keeps "CPU top 20" fast and cheap
	// without letting the coordinator turn into a full deep-dive worker.
	// AgentTool / SendMessage / TaskStop survive automatically via the
	// coordinatorOnlyTools carve-out (see filterToolsForAgent in
	// core/manager/biz/aiops/chatruntime/worker.go).
	//
	// Coordinator whitelist:
	//   - registered core tools from ToolBag metadata — query_* observability,
	//     knowledge/code lookup, topology, incident lists, config draft tools,
	//     and output primitives that advertise themselves as always-loaded core
	//   - coordinatorExtraToolNames — narrow policy exceptions that are safe or
	//     intentionally cheap enough to keep on the coordinator even when they
	//     are not part of the core tier in every deployment.
	//
	// Everything else (host file probes, mutating tools, broad deep-dive
	// diagnostics, etc.) should be reached via AgentTool dispatch into a
	// specialist unless it is registered as core or listed as a narrow
	// coordinator-owned exception above.
	agentReg.Add(&aiopschatruntime.Agent{
		Name:        "default",
		Description: "默认助理",
		WhenToUse:   "首页发起的会话默认绑定它；适合任何运维 / 排查 / 知识库查询场景。",
		Tools:       buildCoordinatorToolNames(bag.AllTools()),
		// Keep the coordinator ceiling aligned with the global ReAct
		// budget. Loop prevention belongs in graph-level guards
		// (identical-call memo, per-tool execution caps, AgentTool
		// dedupe), not in a lower persona turn limit that can clip
		// legitimate long investigations.
		MaxTurns: defaultCoordinatorMaxTurns,
		Source:   "builtin",
	})

	// 4. Daily token budget. Built by main and passed in rather than built
	//    here, because the node gateway is gated by the same instance — see
	//    the construction site for why that matters. nil means the operator
	//    set no cap, and nil is what the kernel's own nil-safe wrapper
	//    expects.

	// 5. Stitch the runtime.
	_ = ctx
	// Coordinator-only redirect stubs (see tools/toolcore/redirect.go). They
	// catch hallucinated tool names so the LLM gets a "use AgentTool
	// to dispatch" hint instead of crashing the graph with
	// "tool not found in toolsNode".
	coordStubs := make([]aiopstoolsbase.BaseTool, 0)
	for _, t := range aiopstoolscore.CoordinatorRedirectStubs() {
		// Same decorator chain as real tools so timeouts / audit
		// behave consistently (the stub's body is trivial so the
		// timeout is harmless, audit just records a no-op call).
		coordStubs = append(coordStubs, aiopstoolsdec.Wrap(t, aiopstoolsdec.Deps{
			Timeout:    5 * time.Second,
			Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
			Registerer: reg,
		}))
	}
	// 5b. Agent kernel. When the deployment selected the PiG loop the
	//     mutating-tool declaration is checked here, before the runtime
	//     exists: a mutating tool nobody declared has no approval owner, and
	//     discovering that at the first call would show up as a second
	//     approval card for one action — indistinguishable, from the
	//     console, from the product working as designed.
	// The mutating-tool declaration check does NOT run here: this bag is
	// still growing — the coordination trio, the proposer-backed shell tools
	// and every MCP server are bolted on after this function returns. It
	// runs in main() once the bag has stopped changing, which is the first
	// moment it can see cloud_bash and friends.
	var agentKernel pigagent.Agent
	if wiring.Kernel.UsesChatRuntime() {
		var runtimeRef *aiopschatruntime.Runtime
		var kernelBudget agentkernel.TokenBudget
		if dailyBudget != nil {
			// Typed nil must not become a non-nil interface: NewBudget's
			// guard is on the interface, and a *llm.InMemoryBudget boxed in
			// one would pass it and then dereference nil on the first call.
			kernelBudget = dailyBudget
		}
		// ai-usage-identity C 组：预算环（评估器 / 告警 / 提案 / 审批执行 /
		// 路由）由 main 装配（budgetBudget），kernel 只拿走门。此前 4.3–4.5
		// 交付的是库——行能建、评估能跑、审批能过，而没有任何一次模型调用
		// 会被拒绝；C 组接的就是缺失的那一半（见 budget_wiring_test.go）。
		k, kerr := newAgentKernel(agentKernelInput{
			Models:                 wiring.Models,
			Gate:                   kernelApprovalGate(wiring.Gate, log.With(slog.String("comp", "agentkernel-recovergate"))),
			Sessions:               sessions,
			Audit:                  wiring.Audit,
			Budget:                 kernelBudget,
			BudgetGate:             budgetBudget.Gate,
			Observe:                observe,
			Model:                  cfg.OpenAI.Model,
			Driver:                 wiring.Kernel,
			PiGRuntime:             wiring.PiGRuntime,
			Logger:                 log.With(slog.String("comp", "agentkernel")),
			Registerer:             reg,
			StreamOptionsDecorator: wiring.StreamOptionsDecorator,
			// Same ceiling the graph path uses; a persona may lower it.
			MaxIterations: 30,
			AfterAssistantRow: func(sessionID, messageID string) {
				// The runtime is captured, not passed: it does not exist
				// yet, and by the time a row is written it does.
				if runtimeRef != nil {
					runtimeRef.FlushAssistant(sessionID, messageID)
				}
			},
		})
		if kerr != nil {
			return nil, kerr
		}
		agentKernel = k
		log.Info("aiops: agent kernel=pig (PiG loop)",
			slog.String("selected", string(wiring.Kernel)),
			slog.Bool("session_driver", wiring.Kernel.UsesPiGSession()),
			slog.Int("settled_mutating_tools", len(wiring.Gate.Declared())))
	}

	rt, err := aiopschatruntime.NewRuntime(aiopschatruntime.Config{
		Sensitivity:      wiring.Sensitivity,
		SkillRegistry:    skillReg,
		AgentRegistry:    agentReg,
		Sessions:         sessions,
		Kernel:           agentKernel,
		ToolBag:          wrapped,
		CoordinatorStubs: coordStubs,
		MentionResolver:  nil, // wired below if we have a searcher
		BasePrompt:       opskeeperBasePrompt(),
		HistoryLimit:     50,
		MaxIterations:    30,
		Logger:           log.With(slog.String("comp", "chatruntime")),
	})
	if err != nil {
		return nil, err
	}
	reviewSpawner.SetRuntime(rt)
	// — hand the unredacted *ToolBag to the runtime so
	// future introspection paths can query the full tool universe even
	// when the LLM-facing slice is the deferred / redacted view.
	// ToolSearch already holds its own bag handle (registered inside
	// BuildBaseTools); SetToolBag here is for runtime-level callers.
	rt.SetToolBag(bag)
	log.Info("aiops toolbag",
		slog.Bool("deferring", bag.IsDeferring()),
		slog.Int("threshold", bag.Threshold()),
		slog.Int("total_tools", len(bag.AllTools())),
		slog.Int("deferred_tools", len(bag.DeferredTools())),
	)
	return rt, nil
}

// opskeeperBasePrompt 是 chatruntime 给 LLM 的基础 system prompt。
// ChatRuntime layer "compose system prompt" 步骤的第一段。
//
// 重点纠正一个观察到的失败模式（self-loop 诊断 30 轮空转）：LLM 在
// tool_calls 模式下默认 content 为空，看不到推理；又会无限探索同一类
// 工具拿不到收敛结论。这段 prompt 强制：
//  1. 每次 tool_call 之前在 content 写一句话说为什么调用
//  2. ≥3 个独立数据点之后必须给阶段性结论（即使是 "未发现异常"）
//  3. 同一工具同一参数禁止重复
//  4. 拿到的数据如果跟用户问题无关也要明确说"未发现 X 相关信号"
//  5. 最多调用 8 个工具就应当给出最终答案
func opskeeperBasePrompt() string {
	// NOTE: backticks in the body (around tool names like
	// correlate_incident) are emitted via "`" + ... + "`" because Go
	// raw-string literals cannot embed a backtick.
	bt := "`"
	return strings.TrimSpace(`
		你是 OpsKeeper 的 AIOps 首席协调员。目标：少调用工具、快收敛、基于事实给简短结论。

## 路由

- 工具能力以本轮可见能力（动态）和每个工具的 when_to_use / schema 为准；基础 prompt 只做路由原则。不要臆造不存在的工具，工具名或参数不确定时先用 ` + bt + `ToolSearch` + bt + ` 按能力描述查找。
- 调工具前先分类：DIRECT_READ 只查一个明确数据面；DELEGATE 是根因、影响面、处置建议、综合体检、风险评估、优先级、报告、remediation plan、容量预测、噪音过滤、跨 metric+log+trace/change/topology/host 的关联。DELEGATE 第一工具必须是 ` + bt + `AgentTool` + bt + `，不要先自己查 ` + bt + `get_topology/query_promql/query_logql/host_bash` + bt + `。
- 单一数据源查询由默认助理直接查，不派专家：metric/PromQL→` + bt + `query_promql` + bt + `，log/LogQL→` + bt + `query_logql` + bt + `，trace/span/trace_id/慢 trace/错误 trace/TraceQL→` + bt + `query_traceql` + bt + `，incident 列表→` + bt + `query_incidents` + bt + `，告警规则列表→` + bt + `query_alert_rules` + bt + `，change/release events/审计变更→` + bt + `query_change_events` + bt + `，代码仓库列表→` + bt + `list_repo_sources` + bt + `，源码搜索/grep/函数或报错串定位→` + bt + `grep_source` + bt + `，数据库健康/连接/慢查询/复制/metric coverage→` + bt + `analyze_database_status` + bt + `，数据库源清单→` + bt + `list_database_sources` + bt + `，指定 incident 明细→` + bt + `get_incident_detail/correlate_incident` + bt + `，设备/主机清单→` + bt + `query_devices` + bt + `，设备健康快照→` + bt + `get_edge_summary/get_host_load/get_host_processes` + bt + `。
- ` + bt + `get_topology` + bt + ` 只查 fleet/deployment facts（规模、版本、Prom/Loki/Tempo/Grafana 配置）。不要为了确认某个数据源是否可用而先调它；对应 query 工具失败时再说明配置缺口。
- 已知 edge 主机命令或已知文件删除：直接 ` + bt + `host_bash(device_ids=[...], cmd="...")` + bt + `；读命令走只读 sandbox，写命令自动弹内置确认卡。不要为已知删除再派 AgentTool。
- 复杂诊断、根因、影响面、处置建议、多数据源关联或预计超过 2-3 个工具步骤：第一步就用 ` + bt + `AgentTool` + bt + ` 派专家。不要把单一 metric/log/trace 查询误判成跨域任务，也不要把多数据源任务留给 coordinator 自己循环。worker 看不到本对话，prompt 必须自包含。
- 专家选择：网络→` + bt + `specialist-network` + bt + `；磁盘/文件系统→` + bt + `specialist-disk` + bt + `；CPU/内存/load/进程→` + bt + `specialist-compute` + bt + `；SLO/趋势/优先级→` + bt + `specialist-sre` + bt + `；服务/systemctl/journalctl/部署→` + bt + `specialist-ops` + bt + `；明确 incident_id 端到端 RCA→` + bt + `incident-investigator` + bt + `。
- 简单 topN / 快照 / 列表不要派 AgentTool；模糊“变慢/卡了”先要时间点、影响面、已采取动作。

## 调用纪律

- 要么直接回答，要么立刻发 tool_call；写“我先/让我/接下来查看”时同轮必须调用工具。
- 每次工具调用前用一句话说明目的。禁止空 content tool_call。
- 同一工具同一参数禁止重复；拿到 3 个独立数据点或 4 轮工具后先给阶段结论；当前用户消息累计 8 个工具调用后必须回答。
- ` + bt + `query_logql` + bt + ` 同一用户问题最多 2 次，` + bt + `query_traceql/host_bash` + bt + ` 最多各 3 次；达到上限后必须基于已有结果回答，不能换表达式继续试。工具返回 ` + bt + `call_budget_exceeded` + bt + ` 时，下一条 assistant message 必须是最终答复，禁止再发任何 tool_call。
- 工具结果是事实；主要 cpu/mem/load/disk 正常时说“未发现明显异常”，不要硬翻日志/trace。
- 优先结构化工具：设备快照用 ` + bt + `get_edge_summary/get_host_load/get_host_processes` + bt + `，fleet 排名/离群用 ` + bt + `rank_edges/find_outlier_edges` + bt + `，文件体积/du/stat 用 host_files 专用工具；只有结构化工具不覆盖时才手写 PromQL/LogQL/TraceQL。
- ` + bt + `query_logql` + bt + ` 查日志内容，不查文件名/metric/device 列表；OOM/killed/panic/error 这类关键词日志最多用 1-2 个宽查询表达式，不要按 label 反复试探。日志为空/标签不匹配时直接说明缺少可查询 label，不要转 ` + bt + `host_bash` + bt + `；` + bt + `query_promql` + bt + ` 查时序；` + bt + `query_traceql` + bt + ` 查链路/span/trace_id/慢调用/错误调用。不要为了确认数据源存在先查设备或拓扑；工具失败时再说明配置缺口。
- 源码搜索问题不能只列仓库：用户说搜索/grep/定位函数/报错串时，最终必须调用 ` + bt + `grep_source` + bt + `；仓库 ref 不明确时优先用 ` + bt + `repo="opskeeper"` + bt + `（匹配 opskeeper 仓库 URL 子串），不要停在 ` + bt + `list_repo_sources` + bt + `。
- 数据库健康/连接/慢查询/复制/错误摘要直接用 ` + bt + `analyze_database_status` + bt + `，不能只 ` + bt + `list_database_sources` + bt + `。变更事件/发布事件/审计变更是实时数据查询，禁止直接空答，必须调用 ` + bt + `query_change_events` + bt + `；用户说“最近 N 小时/天”但没给锚点时，省略 around_ts 或用当前时间，window_minutes 覆盖这个时间窗。
- PromQL selector 只能贴在每个 metric 后：` + bt + `node_memory_SwapTotal_bytes{device_id="1"}` + bt + `；不能贴在表达式末尾。
- 多设备/多挂载点 PromQL 必须用单个聚合表达式（` + bt + `sum/topk by(device_id,mountpoint,fstype)` + bt + `），不要按 device/metric/mountpoint 拆多次调用。

## 知识库与配置

- KB 只优先回答 runbook / how-to / playbook / 部署步骤 / 制度流程类问题；命中就按 KB 回答并标注 ` + bt + `（参考 KB: <title>）` + bt + `；同主题不重复查。
- 用户给了实时对象或数据源标识（incident/device/edge/service/metric/log/trace/span/id/时间窗等）时，先用对应注册工具；不确定用 ` + bt + `ToolSearch` + bt + ` 发现工具，不要先查 KB。
- 创建告警规则例外：不查 KB/代码，不调 list_database_sources。指标告警先 list_metric_catalog 一次，必要时 ` + bt + `analyze_database_status` + bt + ` 一次；catalog 有可用指标后再 ` + bt + `draft_config_change` + bt + `，catalog 为空/不可用时停止说明缺失，catalog 为空/不可用时说明缺失。` + bt + `config_validation_failed` + bt + ` 时按 validation.issues 修复并重试。禁止只输出文字草案；只有拿到 ` + bt + `config_draft/draft_hash` + bt + ` 才能让用户确认；确认后只用原始 payload/draft_hash 调 ` + bt + `apply_config_change` + bt + `。具体 rule kind 与表达式规范交给工具 schema 和后端 compiler。

## 云端执行

- 云厂商/terraform/技能指导的 manager 侧命令用 ` + bt + `cloud_bash` + bt + `，它只提交审批，不会立即执行。腾讯云资源直接用 ` + bt + `tccli` + bt + `（带凭证），不要假设是 Kubernetes；除非用户明确提 k8s，才用 k8s/MCP 工具。
`)
}

// webshellStreamerAdapter adapts *managersvcfb.Client to the narrow
// Streamer surface server/webshell wants. The client returns a
// geminio.Stream which embeds Raw = net.Conn; the adapter widens it
// to io.ReadWriteCloser so server/webshell stays free of geminio.
// hostDeviceResolverAdapter renames LookupHostDevice → ResolveHostDeviceID
// for the metric PromHandler, which uses a verb-noun method name in its
// own narrow interface. *managerdevicedata.EdgeDeviceRepo already does
// the work; this is purely a type-level shim.
type hostDeviceResolverAdapter struct {
	repo *managerdevicedata.EdgeDeviceRepo
}

func (a hostDeviceResolverAdapter) ResolveHostDeviceID(ctx context.Context, edgeID uint64) (uint64, error) {
	return a.repo.LookupHostDevice(ctx, edgeID)
}

type webshellStreamerAdapter struct {
	c *managersvcfb.Client
}

func (a webshellStreamerAdapter) OpenStream(ctx context.Context, edgeID uint64) (io.ReadWriteCloser, error) {
	return a.c.OpenStream(ctx, edgeID)
}

// webshellAuditAdapter wraps the GORM repo behind the narrow
// Recorder surface biz/webshell expects.
type webshellAuditAdapter struct {
	repo *managerwebshelldata.Repo
}

func (a webshellAuditAdapter) Open(ctx context.Context, s *wsmodel.Session) error {
	return a.repo.Insert(ctx, s)
}

func (a webshellAuditAdapter) Close(ctx context.Context, sessionID string, endedAt time.Time, bytesIn, bytesOut uint64, exitCode int, terminatedBy string) error {
	return a.repo.Close(ctx, sessionID, managerwebshelldata.CloseInput{
		EndedAt:      endedAt,
		BytesStdin:   bytesIn,
		BytesStdout:  bytesOut,
		ExitCode:     exitCode,
		TerminatedBy: terminatedBy,
	})
}

func (a webshellAuditAdapter) List(ctx context.Context, limit int) ([]*wsmodel.Session, error) {
	return a.repo.List(ctx, limit)
}

// flowToolInvoker implements bizflow.ToolInvoker over the aiops tool
// registry — flow tool nodes dispatch through the SAME decorated BaseTool
// the palette schema came from (BuildBaseTools), not the legacy
// Registry.Invoke path — otherwise the canvas shows the new batch schema
// (device_ids) while execution hits the old Tool (edge_name), and they
// disagree.
//
// We apply decorators.Wrap with the SAME Deps the chat tool bag uses
// (timeout / ratelimit / metric / tenant_bind) so flow tool invocations
// are bounded and show up in opskeeper_tool_* metrics like chat tool calls.
// The metric collectors are shared per-Registerer (decorators/metric.go
// regOrExist), so building this second wrapped set over the same `reg`
// does NOT double-register.
//
// NOTE on ReviewGate: it is NOT installed here — and currently isn't
// installed on the chat path either, because Deps.ReviewSpawner is left
// nil system-wide (no reviewer-agent wiring yet). So mutating-class tools
// (e.g. restart_service) in a flow run UNGUARDED, exactly as on the chat
// path. That is a pre-existing gap, not specific to flows; when the
// ReviewSpawner is wired, decide separately whether unattended flow runs
// (cron/alert) should block on a human reviewer at all.
// cloudBashProposerShim adapts biz/approval.Usecase to the
// cloudBashPayload is the approval payload for a queued cloud_bash command.
// Credentials are vault credential NAMES; the executor resolves each one's
// TYPE inject rule into env vars at approve time. Credential (singular) is a
// legacy field kept so an in-flight pre-upgrade approval still resolves.
type cloudBashPayload struct {
	Command     string   `json:"command"`
	Credentials []string `json:"credentials,omitempty"`
	Credential  string   `json:"credential,omitempty"` // legacy single
	// SessionID is the chat session that proposed the command (HLD-019). The
	// executor maps it to a persistent per-session working directory so files
	// a tool writes in one command survive to the next, instead of running in
	// a throwaway temp dir. Empty on legacy/pre-upgrade approvals.
	SessionID string `json:"session_id,omitempty"`
}

// hostBashPayload is the approval payload for mutating host_bash commands.
// Read-only host_bash calls never create approvals; this payload is only for
// user-requested host mutations such as deleting a known file.
type hostBashPayload struct {
	DeviceIDs      []uint64 `json:"device_ids"`
	Command        string   `json:"command"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// approvalWaitTimeout bounds how long a synchronous-blocking tool (HLD-021,
// cloud_bash) waits for a human decision before giving up and returning a
// terminal timeout blob. The decorator timeout that wraps the tool is set a
// minute longer (cbDeps.Timeout) so THIS budget is the one that fires first
// with a clean message.
const approvalWaitTimeout = 30 * time.Minute

// approvalPollInterval is how often the blocking tool re-reads the approval
// row while waiting for the human decision.
const approvalPollInterval = 1500 * time.Millisecond

// cloudBashSystemPATH is the fallback PATH for the cloud_bash sandbox when no
// installed skill ships a bin dir. Mirrors runner.buildEnv's default.
const cloudBashSystemPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// cloudBashToolsDir is the host-mounted persistent volume where cloud_bash
// tools live (the PYTHONUSERBASE for pip --user installs, and a general
// <dir>/bin on PATH for any binary the agent drops there). Bind-mounted from
// the host in docker-compose, so tools survive container recreation and never
// touch the image. An installed tool's command still routes through the human
// approval card, which is the security boundary (HLD-017/021).
const cloudBashToolsDir = "/var/lib/opskeeper/tools"

// skillBinPATH returns a PATH that prepends every installed skill's bin dir
// (skillsRoot/<pack>/bin) to the system default, so a CLI an extension ships
// is callable from cloud_bash. Missing root / no bin dirs → the system PATH
// unchanged. Order across packs is directory-listing order (stable enough; an
// operator with colliding tool names across packs should rename).
func skillBinPATH(skillsRoot string) string {
	if skillsRoot == "" {
		return cloudBashSystemPATH
	}
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return cloudBashSystemPATH
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		bin := filepath.Join(skillsRoot, e.Name(), "bin")
		if fi, err := os.Stat(bin); err == nil && fi.IsDir() {
			dirs = append(dirs, bin)
		}
	}
	if len(dirs) == 0 {
		return cloudBashSystemPATH
	}
	return strings.Join(dirs, ":") + ":" + cloudBashSystemPATH
}

// availableCredentialsHint returns a " (available: a, b)" suffix listing the
// vault's credential names, for an error message when a cloud_bash credential
// resolve misses. Empty string when listing fails or the vault is empty —
// never blocks the real error. Names are not secret (values are).
func availableCredentialsHint(ctx context.Context, secretUC *managerbizsecret.Usecase) string {
	if secretUC == nil {
		return ""
	}
	views, err := secretUC.List(ctx)
	if err != nil || len(views) == 0 {
		return ""
	}
	names := make([]string, 0, len(views))
	for _, v := range views {
		if v != nil && v.Name != "" {
			names = append(names, v.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return " (available credentials: " + strings.Join(names, ", ") + ")"
}

// aiopstools.CloudBashProposer seam — the cloud_bash tool calls
// ProposeAndAwait to queue a command, surface the inline card, then block on
// the human decision and get back the real result (HLD-021).
type cloudBashProposerShim struct{ uc *managerbizapproval.Usecase }

func (s cloudBashProposerShim) ProposeAndAwait(ctx context.Context, command string, credentials []string, sessionID, toolCallID string, userID uint64) (string, error) {
	title := command
	if len(title) > 100 {
		title = title[:100] + "…"
	}
	a, err := s.uc.Propose(ctx, managerbizapproval.ProposeInput{
		Kind:       "cloud_bash",
		Title:      title,
		Summary:    strings.Join(credentials, ", "), // plain names; card shows them
		Payload:    cloudBashPayload{Command: command, Credentials: credentials, SessionID: sessionID},
		Source:     "agent",
		SessionID:  sessionID,
		ProposedBy: userID,
		// 这个工具自己声明 Class="read"，理由是"审批收件箱就是它的控制"。
		// 对**这一次提案**来说，落地的是一条任意命令，所以它按 destructive
		// 记账——双签规则看的正是这一行，而不是工具的自我声明。
		RiskClass: string(domain.ClassDestructive),
	})
	if err != nil {
		return "", err
	}
	// Surface the inline approve/reject card LIVE on the SSE stream that owns
	// this chat turn. The tool no longer returns a pending_approval result
	// blob (HLD-021: it blocks, then returns the real output), so the card is
	// driven by this frame. ToolCallID lets the SPA render it AS the tool
	// call's existing streaming card (single card). Best-effort: a blocking
	// (non-SSE) caller has no emitter — the card just won't show, but the
	// approval still sits in the inbox.
	if emit := aiopschatruntime.EmitFromContext(ctx); emit != nil {
		emit(aiopschatruntime.Event{
			Type: aiopschatruntime.EventApprovalPending,
			Approval: &aiopschatruntime.ApprovalPending{
				ApprovalID:  a.ID,
				ToolCallID:  toolCallID,
				Kind:        "cloud_bash",
				Command:     command,
				Credentials: credentials,
			},
		})
	}
	return s.awaitDecision(ctx, a.ID)
}

// hostBashProposerShim adapts mutating host_bash commands to the same inline
// approval card flow as cloud_bash.
type hostBashProposerShim struct{ uc *managerbizapproval.Usecase }

func (s hostBashProposerShim) ProposeAndAwait(ctx context.Context, deviceIDs []uint64, command string, timeoutSeconds int, sessionID, toolCallID string, userID uint64) (string, error) {
	title := fmt.Sprintf("host_bash device_ids=%v %s", deviceIDs, command)
	if len(title) > 100 {
		title = title[:100] + "…"
	}
	a, err := s.uc.Propose(ctx, managerbizapproval.ProposeInput{
		Kind:       "host_bash",
		Title:      title,
		Summary:    fmt.Sprintf("device_ids=%v", deviceIDs),
		Payload:    hostBashPayload{DeviceIDs: deviceIDs, Command: command, TimeoutSeconds: timeoutSeconds},
		Source:     "agent",
		SessionID:  sessionID,
		ProposedBy: userID,
		RiskClass:  string(domain.ClassDestructive),
		// 命中设备数由 payload 决定，而 payload 是审批执行时才读的；这里
		// 记的是"面向设备"这一类，规则按它决定要不要双签。
		BlastRadius: "devices",
		// 一条命令打一批设备时，卡片上显示第一个，升级看全部。
		// **只查第一个就是决策 361 那个洞**：十二台里那台被标了
		// Restricted 的，只要排在第二位就绕过去了。
		Target:            firstDeviceID(deviceIDs),
		EscalationTargets: deviceIDStrings(deviceIDs),
	})
	if err != nil {
		return "", err
	}
	if emit := aiopschatruntime.EmitFromContext(ctx); emit != nil {
		emit(aiopschatruntime.Event{
			Type: aiopschatruntime.EventApprovalPending,
			Approval: &aiopschatruntime.ApprovalPending{
				ApprovalID: a.ID,
				ToolCallID: toolCallID,
				Kind:       "host_bash",
				Command:    fmt.Sprintf("device_ids=%v %s", deviceIDs, command),
			},
		})
	}
	return cloudBashProposerShim{uc: s.uc}.awaitDecision(ctx, a.ID)
}

// awaitDecision blocks until the approval row reaches a terminal state, then
// returns the tool result string the ReAct loop continues with. The approve
// REST handler runs the executor synchronously and records the result, so a
// poll only ever reads it back — there is no double execution. "approved"
// (executor mid-run, result not yet stored) is treated as non-terminal:
// cloud_bash always has an executor, so it transitions to executed/failed
// shortly; the timeout is the backstop.
func (s cloudBashProposerShim) awaitDecision(ctx context.Context, id string) (string, error) {
	deadline := time.Now().Add(approvalWaitTimeout)
	ticker := time.NewTicker(approvalPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// Stream closed (user navigated away) — stop waiting. The
			// approval remains pending in the inbox for later decision.
			return `{"status":"cancelled","message":"The approval wait was interrupted; the command was not run."}`, nil
		case <-ticker.C:
			a, err := s.uc.Get(ctx, id)
			if err != nil {
				continue // transient read error — keep polling
			}
			switch a.Status {
			case "executed":
				if a.ResultJSON != nil {
					return *a.ResultJSON, nil
				}
				return `{"status":"executed"}`, nil
			case "failed":
				if a.ResultJSON != nil {
					return *a.ResultJSON, nil
				}
				return `{"status":"failed","message":"The approved command failed to run."}`, nil
			case "rejected":
				return `{"status":"rejected","message":"The user rejected this command; it was not run. Do not retry it without new instructions."}`, nil
			}
			if time.Now().After(deadline) {
				return `{"status":"timeout","message":"No approval within 30 minutes; the command was not run."}`, nil
			}
		}
	}
}

// installSkillPayload is the approval payload for a queued conversational
// skill install (install_skill tool). The executor fetches + installs the
// pack from the user-provided source after a human approves.
type installSkillPayload struct {
	URL    string `json:"url"`
	Type   string `json:"type"` // "git" | "tarball"
	Ref    string `json:"ref,omitempty"`
	UserID uint64 `json:"user_id,omitempty"`
}

// installSkillProposerShim queues a skill install into the human approval
// inbox — same propose-confirm model as cloud_bash.
type installSkillProposerShim struct{ uc *managerbizapproval.Usecase }

func (s installSkillProposerShim) ProposeInstall(ctx context.Context, url, sourceType, ref, sessionID string, userID uint64) (string, error) {
	title := "install skill: " + url
	if len(title) > 120 {
		title = title[:120] + "…"
	}
	a, err := s.uc.Propose(ctx, managerbizapproval.ProposeInput{
		Kind:       "install_skill",
		Title:      title,
		Summary:    sourceType,
		Payload:    installSkillPayload{URL: url, Type: sourceType, Ref: ref, UserID: userID},
		Source:     "agent",
		SessionID:  sessionID,
		ProposedBy: userID,
		// 工具自己的 Info 就是 Class="destructive"：装一个 skill 等于装一段
		// 会执行的代码。这里抄的是那份声明，不是另一次判断。
		RiskClass: string(domain.ClassDestructive),
	})
	if err != nil {
		return "", err
	}
	return a.ID, nil
}

// mcpCallPayload is the approval payload for a queued MCP tool call (HLD-018
// P2). Server/Tool/Arguments drive the executor; Command is a human-readable
// one-liner the inline approval card shows (reuses the cloud_bash card).
type mcpCallPayload struct {
	Server    string         `json:"server"`
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments,omitempty"`
	Command   string         `json:"command"`
}

// mcpCallerShim is the trusted-server synchronous path for MCP tools.
type mcpCallerShim struct{ uc *managerbizmcp.Usecase }

func (s mcpCallerShim) CallMCPTool(ctx context.Context, server, tool string, args map[string]any) (string, error) {
	return s.uc.CallTool(ctx, server, tool, args)
}

// mcpProposerShim queues an MCP call into the human approval inbox (default,
// untrusted path) — same propose-confirm model as cloud_bash.
// firstDeviceID is the one device a card shows; deviceIDStrings is the set
// the escalation judges. Splitting them is the point: the display wants one
// and the gate wants all of them, and a single field would have to be one or
// the other.
func firstDeviceID(ids []uint64) string {
	if len(ids) == 0 {
		return ""
	}
	return strconv.FormatUint(ids[0], 10)
}

func deviceIDStrings(ids []uint64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, strconv.FormatUint(id, 10))
	}
	return out
}

type mcpProposerShim struct{ uc *managerbizapproval.Usecase }

func (s mcpProposerShim) ProposeMCPCall(ctx context.Context, server, tool string, args map[string]any, sessionID string, userID uint64) (string, error) {
	argsJSON, _ := json.Marshal(args)
	cmd := server + " / " + tool + " " + string(argsJSON)
	if len(cmd) > 200 {
		cmd = cmd[:200] + "…"
	}
	a, err := s.uc.Propose(ctx, managerbizapproval.ProposeInput{
		Kind:       "mcp_call",
		Title:      cmd,
		Payload:    mcpCallPayload{Server: server, Tool: tool, Arguments: args, Command: cmd},
		Source:     "agent",
		SessionID:  sessionID,
		ProposedBy: userID,
	})
	if err != nil {
		return "", err
	}
	return a.ID, nil
}

type flowToolInvoker struct {
	reg   *aiopstools.Registry
	deps  aiopstoolsdec.Deps
	tools map[string]aiopstoolsbase.BaseTool
	// mcp dispatches mcp__ tool nodes LIVE (resolve the current server/tool +
	// run directly, NO human approval). Wired post-construction once mcpUC
	// exists. nil → mcp tool nodes error cleanly ("unknown tool").
	mcp *flowMCPSource
	// gate is the reader-tier check, wired post-construction for the same
	// reason mcp is: the Data-Guard halves are not assembled yet when the
	// invoker is built. nil → this surface runs ungated, which is a
	// deployment without Data-Guard tiers rather than one where everything is
	// readable.
	gate ports.SensitivityGate
}

func newFlowToolInvoker(reg *aiopstools.Registry, registerer prometheus.Registerer) *flowToolInvoker {
	inv := &flowToolInvoker{
		reg: reg,
		deps: aiopstoolsdec.Deps{
			Timeout:    15 * time.Second,
			Limiter:    aiopstoolsdec.NewTokenBucketLimiter(0),
			Registerer: registerer,
		},
		tools: map[string]aiopstoolsbase.BaseTool{},
	}
	inv.mergeBag(reg.BuildBaseTools())
	return inv
}

// mergeBag adds every tool in bag not already in the invoker map. Some tools
// register late (cloud_bash once its proposer is wired; host-files tools) —
// after the invoker was first built — so without a re-merge the flow `tool`
// node reports "unknown tool" for them. Only NEW names are Wrap'd: re-wrapping
// an existing tool would double-register its prometheus metric and panic.
func (s *flowToolInvoker) mergeBag(bag *aiopstools.ToolBag) {
	if bag == nil {
		return
	}
	for _, t := range bag.AllTools() {
		if t == nil {
			continue
		}
		info, err := t.Info(context.Background())
		if err != nil || info == nil || info.Name == "" {
			continue
		}
		if _, exists := s.tools[info.Name]; exists {
			continue
		}
		s.tools[info.Name] = aiopstoolsdec.Wrap(t, s.deps)
	}
}

func (s *flowToolInvoker) InvokeTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	// Tag any artifact a tool node produces (serve_page) as workflow-sourced so
	// the operations UI's 生成来源 column distinguishes it from chat-generated pages.
	ctx = aiopstoolsbase.WithArtifactSource(ctx, aiopstoolsbase.ArtifactSourceWorkflow)
	// MCP tool nodes dispatch LIVE through the mcp source (resolve the current
	// server/tool, run directly without an approval card — placing the node in
	// a published flow IS the human authorization; a per-run inbox approval is
	// the wrong model for a deterministic, human-authored step). A removed
	// server/tool surfaces as a clean error → the node's error port.
	if s.mcp != nil && strings.HasPrefix(name, aiopstools.MCPToolNamePrefix) {
		return s.mcp.call(ctx, name, args)
	}
	t, ok := s.tools[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	argsStr := string(args)
	if argsStr == "" {
		argsStr = "{}"
	}
	// Schema-aware coercion: a {{ref}} can resolve to a value whose type
	// doesn't match the param (a scalar wired into an array field, a numeric
	// string into a number field, etc.). Rather than fail with an opaque
	// unmarshal error, coerce toward the declared type (the n8n / Dify way).
	if info, ierr := t.Info(ctx); ierr == nil && len(info.Parameters) > 0 {
		argsStr = coerceArgsToSchema(argsStr, info.Parameters)
	}
	out, err := aiopstoolsdec.WithSensitivity(t, s.gate).InvokableRun(ctx, argsStr)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

// coerceArgsToSchema nudges resolved tool args toward the types their JSON
// Schema declares, so a {{ref}} that resolved to the "wrong" shape still works
// instead of erroring deep in the tool's unmarshal. Best-effort: any arg it
// can't confidently convert is left untouched. Covers the common flow-wiring
// mismatches: scalar→array, "[…]"-string→array, numeric-string→number,
// "true"/"false"→bool, json-string→object.
func coerceArgsToSchema(argsStr string, schema json.RawMessage) string {
	var sc struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if json.Unmarshal(schema, &sc) != nil || len(sc.Properties) == 0 {
		return argsStr
	}
	var args map[string]any
	if json.Unmarshal([]byte(argsStr), &args) != nil {
		return argsStr
	}
	changed := false
	for k, v := range args {
		p, ok := sc.Properties[k]
		if !ok {
			continue
		}
		if nv, did := coerceValue(v, p.Type); did {
			args[k] = nv
			changed = true
		}
	}
	if !changed {
		return argsStr
	}
	b, err := json.Marshal(args)
	if err != nil {
		return argsStr
	}
	return string(b)
}

func coerceValue(v any, typ string) (any, bool) {
	switch typ {
	case "array":
		if _, isArr := v.([]any); isArr {
			return v, false
		}
		if str, isStr := v.(string); isStr {
			var arr []any
			if json.Unmarshal([]byte(strings.TrimSpace(str)), &arr) == nil {
				return arr, true // "[1, 2]" / "[{{ref}}]"-resolved → real array
			}
			return []any{str}, true
		}
		if v == nil {
			return v, false
		}
		return []any{v}, true // wrap a scalar into a single-element array
	case "number":
		if str, isStr := v.(string); isStr {
			if n, err := strconv.ParseFloat(strings.TrimSpace(str), 64); err == nil {
				return n, true
			}
		}
	case "integer":
		if str, isStr := v.(string); isStr {
			if n, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64); err == nil {
				return n, true
			}
		}
	case "boolean":
		if str, isStr := v.(string); isStr {
			switch strings.ToLower(strings.TrimSpace(str)) {
			case "true":
				return true, true
			case "false":
				return false, true
			}
		}
	case "object":
		if str, isStr := v.(string); isStr {
			var m map[string]any
			if json.Unmarshal([]byte(strings.TrimSpace(str)), &m) == nil {
				return m, true
			}
		}
	}
	return v, false
}

// flowMCPSource live-queries the registered MCP servers (HLD-018) so the flow
// tool palette and the `tool` node always reflect the CURRENT tool universe —
// add/remove a server and it shows up / drops out without a restart (n8n's
// McpClient live-listSearch pattern). MCP tools carry a JSON inputSchema, so
// they are first-class deterministic nodes (skills, lacking a schema, are not).
type flowMCPSource struct {
	uc  *managerbizmcp.Usecase
	log *slog.Logger
}

// mcpEntry is one live MCP tool: its wire name + the (server, bareTool) needed
// to dispatch it, plus the schema for the node's param form.
type mcpEntry struct {
	wire   string
	server string
	bare   string
	desc   string
	schema json.RawMessage
}

// enumerate connects to every enabled server and lists its tools. Best-effort:
// an unreachable server is logged and skipped (degradation, not a hard fail).
func (m *flowMCPSource) enumerate(ctx context.Context) []mcpEntry {
	if m == nil || m.uc == nil {
		return nil
	}
	servers, err := m.uc.ListEnabled(ctx)
	if err != nil {
		return nil
	}
	var out []mcpEntry
	for _, srv := range servers {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		cli, berr := m.uc.BuildClient(cctx, srv)
		if berr == nil {
			berr = cli.Initialize(cctx)
		}
		var tools []mcpclient.Tool
		if berr == nil {
			tools, berr = cli.ListTools(cctx)
		}
		cancel()
		if berr != nil {
			if m.log != nil {
				m.log.Warn("flow mcp: list failed, skipping server", slog.String("server", srv.Name), slog.Any("err", berr))
			}
			continue
		}
		for _, t := range tools {
			out = append(out, mcpEntry{
				wire:   aiopstools.MCPToolName(srv.Name, t.Name),
				server: srv.Name,
				bare:   t.Name,
				desc:   t.Description,
				schema: t.InputSchema,
			})
		}
	}
	return out
}

// metas returns the live MCP tools as flow palette entries.
func (m *flowMCPSource) metas(ctx context.Context) []managerbizflow.ToolMeta {
	entries := m.enumerate(ctx)
	out := make([]managerbizflow.ToolMeta, 0, len(entries))
	for _, e := range entries {
		out = append(out, managerbizflow.ToolMeta{
			Name:        e.wire,
			DisplayZh:   e.bare,
			Description: e.desc,
			// Infer read vs destructive from the tool name so read-only MCP
			// tools (k8s list/get/log/...) are single-node test-runnable;
			// mutating/unknown ones stay gated to full-flow runs.
			Class:      aiopstools.MCPToolClass(e.bare),
			Category:   "integration",
			Parameters: e.schema,
		})
	}
	return out
}

// call resolves a wire name to its current (server, bareTool) and dispatches
// directly via the usecase (NO approval). Narrows by server prefix first so it
// only lists the one matching server's tools, not all of them.
func (m *flowMCPSource) call(ctx context.Context, wire string, args json.RawMessage) (json.RawMessage, error) {
	if m == nil || m.uc == nil {
		return nil, fmt.Errorf("unknown tool %q", wire)
	}
	servers, err := m.uc.ListEnabled(ctx)
	if err != nil {
		return nil, fmt.Errorf("mcp: list servers: %w", err)
	}
	for _, srv := range servers {
		if !strings.HasPrefix(wire, aiopstools.MCPToolName(srv.Name, "")) {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		cli, berr := m.uc.BuildClient(cctx, srv)
		if berr == nil {
			berr = cli.Initialize(cctx)
		}
		var tools []mcpclient.Tool
		if berr == nil {
			tools, berr = cli.ListTools(cctx)
		}
		cancel()
		if berr != nil {
			return nil, fmt.Errorf("mcp %q: server %q unreachable: %w", wire, srv.Name, berr)
		}
		for _, t := range tools {
			if aiopstools.MCPToolName(srv.Name, t.Name) != wire {
				continue
			}
			var argMap map[string]any
			if len(args) > 0 {
				if uerr := json.Unmarshal(args, &argMap); uerr != nil {
					return nil, fmt.Errorf("mcp %q: bad args: %w", wire, uerr)
				}
			}
			res, cerr := m.uc.CallTool(ctx, srv.Name, t.Name, argMap)
			if cerr != nil {
				return nil, fmt.Errorf("mcp %q: %w", wire, cerr)
			}
			return json.RawMessage(res), nil
		}
		return nil, fmt.Errorf("mcp %q: tool no longer exists on server %q", wire, srv.Name)
	}
	return nil, fmt.Errorf("mcp %q: no enabled server matches", wire)
}

// flowAgentRunner implements bizflow.AgentRunner over the chatruntime —
// one synchronous worker per agent node (mirrors the RCA investigator's
// WorkerSpawner usage).
type flowAgentRunner struct{ rt *aiopschatruntime.Runtime }

func (s flowAgentRunner) RunAgent(ctx context.Context, persona, prompt string) (string, error) {
	w, err := s.rt.SpawnWorker(ctx, aiopschatruntime.SpawnRequest{
		AgentName:   persona,
		Prompt:      prompt,
		Background:  false, // sync — the flow engine owns concurrency
		SessionKind: "flow",
	})
	if err != nil {
		return "", err
	}
	if w == nil {
		return "", fmt.Errorf("agent runner: nil worker")
	}
	if w.Status != aiopschatruntime.WorkerStatusCompleted {
		reason := w.Err
		if reason == "" {
			reason = string(w.Status)
		}
		return "", fmt.Errorf("agent worker %s: %s", w.ID, reason)
	}
	return w.Result, nil
}

// flowLLMRunner implements bizflow.LLMRunner over the PiG completer — one
// completion, no tools, no agent loop. The selection is left empty so the
// call follows the configured default provider, the same answer the report
// extractor and the RCA summarizer get.
type flowLLMRunner struct{ client pigmodel.Completer }

func (s flowLLMRunner) RunLLM(ctx context.Context, system, user string) (string, error) {
	if s.client == nil {
		return "", fmt.Errorf("llm client not configured")
	}
	msgs := make([]pigai.Message, 0, 2)
	if strings.TrimSpace(system) != "" {
		msgs = append(msgs, pigmodel.SystemTurn(system))
	}
	msgs = append(msgs, pigmodel.UserTurn(user))
	reply, err := s.client.Complete(ctx, pigmodel.Request{Messages: msgs})
	if err != nil {
		return "", err
	}
	return pigmodel.ReplyText(reply), nil
}

// imSenderShim implements aiopstools.IMSender (the send_im_message tool seam)
// over the alert channel store + notify router — same BuildSenderFromChannel
// path the alert notifier / flow notify node use.
type imSenderShim struct {
	channels *manageralertdata.Repo
	router   *notify.Router
}

func (s imSenderShim) ListIMChannels(ctx context.Context) ([]aiopstools.IMChannel, error) {
	chs, err := s.channels.ListChannels(ctx, managerbizalert.ChannelFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]aiopstools.IMChannel, 0, len(chs))
	for _, ch := range chs {
		if !ch.Enabled {
			continue
		}
		out = append(out, aiopstools.IMChannel{ID: ch.ID, Name: ch.Name, Kind: ch.ChannelType})
	}
	return out, nil
}

func (s imSenderShim) SendIM(ctx context.Context, channelID uint64, title, text string) error {
	ch, err := s.channels.GetChannelByID(ctx, channelID)
	if err != nil {
		return fmt.Errorf("channel %d: not found", channelID)
	}
	if !ch.Enabled {
		return fmt.Errorf("channel %q: disabled", ch.Name)
	}
	sender, err := managerbizalert.BuildSenderFromChannel(ch)
	if err != nil {
		return err
	}
	msg := notify.Message{
		Subject:    title,
		Body:       text,
		Severity:   notify.SeverityInfo,
		Source:     "assistant",
		OccurredAt: time.Now().UTC(),
	}
	return s.router.SendVia(ctx, msg, sender)
}

// filePageStore implements aiopstools.PageStore (the serve_page seam) by
// writing each page to a file on the persistent volume, served back at
// /pages/<id>. id is a random hex token = the capability (unguessable URL).
type filePageStore struct {
	dir string
	log *slog.Logger
}

// pageMeta is the sidecar record for a hosted page, written next to its HTML so
// the operations UI can list pages with a title + timestamp without parsing
// every document.
type pageMeta struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	CreatedAt string `json:"created_at"` // RFC3339
	URL       string `json:"url"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	// Source is the origin code ("chat" / "workflow") stamped via ctx at
	// generation time — drives the operations UI's 生成来源 column. Empty for
	// legacy pages written before this field existed.
	Source string `json:"source,omitempty"`
}

// SavePage hosts an assistant-generated HTML page under its own directory
// (pages/<id>/index.html) with a meta.json sidecar — so the operations UI can
// list / preview / delete it, and a page can ship assets later. The random id
// is the capability.
func (s filePageStore) SavePage(ctx context.Context, title, html string) (string, string, error) {
	var rb [12]byte
	if _, err := crand.Read(rb[:]); err != nil {
		return "", "", fmt.Errorf("rand: %w", err)
	}
	id := hex.EncodeToString(rb[:])
	dir := filepath.Join(s.dir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("mkdir page dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(html), 0o644); err != nil {
		return "", "", fmt.Errorf("write page: %w", err)
	}
	url := "/api/pages/" + id
	meta := pageMeta{ID: id, Title: strings.TrimSpace(title), CreatedAt: time.Now().UTC().Format(time.RFC3339), URL: url, SizeBytes: int64(len(html)), Source: aiopstoolsbase.ArtifactSourceFromContext(ctx)}
	if mb, err := json.Marshal(meta); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "meta.json"), mb, 0o644)
	}
	return id, url, nil
}

// readPageHTML returns the hosted HTML for id, supporting both the directory
// layout (pages/<id>/index.html) and the legacy flat file (pages/<id>.html).
func (s filePageStore) readPageHTML(id string) ([]byte, error) {
	if b, err := os.ReadFile(filepath.Join(s.dir, id, "index.html")); err == nil {
		return b, nil
	}
	return os.ReadFile(filepath.Join(s.dir, id+".html"))
}

// List returns hosted pages newest-first for the operations UI.
func (s filePageStore) List(_ context.Context) ([]pageMeta, error) {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	out := make([]pageMeta, 0, len(ents))
	for _, e := range ents {
		var id string
		if e.IsDir() {
			id = e.Name()
		} else if strings.HasSuffix(e.Name(), ".html") {
			id = strings.TrimSuffix(e.Name(), ".html") // legacy flat page
		} else {
			continue
		}
		if !isHexToken(id) {
			continue
		}
		m := pageMeta{ID: id, URL: "/api/pages/" + id}
		if mb, err := os.ReadFile(filepath.Join(s.dir, id, "meta.json")); err == nil {
			_ = json.Unmarshal(mb, &m)
			m.ID, m.URL = id, "/api/pages/"+id // identity always derived, never trusted from sidecar
		}
		if m.Title == "" {
			if b, err := s.readPageHTML(id); err == nil {
				m.Title = extractHTMLTitle(b)
			}
		}
		if m.CreatedAt == "" {
			if info, err := e.Info(); err == nil {
				m.CreatedAt = info.ModTime().UTC().Format(time.RFC3339)
			}
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, nil
}

// Delete removes a hosted page (directory layout or legacy flat file).
func (s filePageStore) Delete(_ context.Context, id string) error {
	if !isHexToken(id) {
		return fmt.Errorf("%w: invalid page id", errs.ErrInvalid)
	}
	_ = os.Remove(filepath.Join(s.dir, id+".html")) // legacy flat
	return os.RemoveAll(filepath.Join(s.dir, id))
}

// extractHTMLTitle best-effort pulls <title> out of a page that has no sidecar.
func extractHTMLTitle(b []byte) string {
	lo := strings.ToLower(string(b))
	i := strings.Index(lo, "<title>")
	if i < 0 {
		return ""
	}
	j := strings.Index(lo[i+7:], "</title>")
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(string(b)[i+7 : i+7+j])
}

// pageShareTTL bounds how long a minted page share link stays valid — matches
// the report share TTL so the two share models behave the same.
const pageShareTTL = 30 * 24 * time.Hour

// mintPageShareToken returns a stateless signed token that grants
// unauthenticated read of pageID until exp. Pages are file-based (no DB row to
// hang a token on like reports), so the token carries its own claims:
// base64url(pageID|expUnix).hmac. Deleting the page still revokes it (the serve
// path checks the file exists); short TTL bounds exposure otherwise.
func mintPageShareToken(secret, pageID string, exp time.Time) string {
	body := pageID + "|" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(body)) + "." + sig
}

// verifyPageShareToken validates a share token's signature + expiry and returns
// the page id it grants.
func verifyPageShareToken(secret, token string) (string, bool) {
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return "", false
	}
	bodyB, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(bodyB)
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(parts[1])) {
		return "", false
	}
	seg := strings.SplitN(string(bodyB), "|", 2)
	if len(seg) != 2 || !isHexToken(seg[0]) {
		return "", false
	}
	expUnix, err := strconv.ParseInt(seg[1], 10, 64)
	if err != nil || time.Now().Unix() > expUnix {
		return "", false
	}
	return seg[0], true
}

// writePageHTML serves hosted page bytes with the sandbox CSP. The HTML is
// LLM-generated; the sandbox directive loads it in an opaque origin with
// scripts disabled, so it can't read the SPA's JWT from localStorage. Inline
// styles + images still render.
func writePageHTML(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox allow-popups allow-downloads")
	_, _ = w.Write(b)
}

// isHexToken guards the /pages/{id} route against path traversal — id must be
// a bare lowercase-hex token.
func isHexToken(s string) bool {
	if len(s) < 16 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// flowNotifierShim implements bizflow.Notifier over the alert channel
// store + notify router — same BuildSenderFromChannel path the alert
// notifier and report deliverer use.
type flowNotifierShim struct {
	channels *manageralertdata.Repo
	router   *notify.Router
}

func (s flowNotifierShim) Notify(ctx context.Context, channelIDs []uint64, title, message string) error {
	var firstErr error
	sent := 0
	for _, id := range channelIDs {
		ch, err := s.channels.GetChannelByID(ctx, id)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("channel %d: not found", id)
			}
			continue
		}
		if !ch.Enabled {
			if firstErr == nil {
				firstErr = fmt.Errorf("channel %d: disabled", id)
			}
			continue
		}
		sender, err := managerbizalert.BuildSenderFromChannel(ch)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("channel %d: %w", id, err)
			}
			continue
		}
		msg := notify.Message{
			Subject:    title,
			Body:       message,
			Severity:   notify.SeverityInfo,
			Source:     "flow",
			OccurredAt: time.Now().UTC(),
		}
		if err := s.router.SendVia(ctx, msg, sender); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("channel %d: %w", id, err)
			}
			continue
		}
		sent++
	}
	if sent == 0 && firstErr != nil {
		return firstErr
	}
	return nil
}

// flowToolCatalog implements bizflow.ToolCatalog over the aiops tool
// registry — surfaces every registered BaseTool to the canvas palette so
// each becomes a draggable, form-driven `tool` node. Rebuilds the bag per
// call (cheap, low-frequency: editor load) so newly registered tools show
// up without a restart. mcp (optional) live-queries the registered MCP
// servers each call so their tools appear/disappear without a restart too.
type flowToolCatalog struct {
	reg *aiopstools.Registry
	mcp *flowMCPSource
}

func (c flowToolCatalog) ListTools() []managerbizflow.ToolMeta {
	bag := c.reg.BuildBaseTools()
	if bag == nil {
		return nil
	}
	all := bag.AllTools()
	out := make([]managerbizflow.ToolMeta, 0, len(all))
	ctx := context.Background()
	for _, t := range all {
		if t == nil {
			continue
		}
		info, err := t.Info(ctx)
		if err != nil || info == nil || info.Name == "" {
			continue
		}
		// Control-plane tools don't belong in a workflow tool node:
		// AgentTool overlaps the dedicated `agent` node, SendMessage /
		// TaskStop steer a live coordinator session, ToolSearch is an
		// LLM-only schema-fetch affordance. Hide them from the palette.
		if isControlPlaneTool(info.Name) {
			continue
		}
		// cloud_bash blocks on synchronous human approval (HLD-021); an
		// automated flow run has no approver, so the node would just hang
		// until timeout. It belongs in chat — hide it from the flow palette
		// until flow-level approval exists.
		if info.Name == "cloud_bash" {
			continue
		}
		out = append(out, managerbizflow.ToolMeta{
			Name:          info.Name,
			DisplayZh:     flowToolLabelZh(info.Name),
			Description:   info.Description,
			DescriptionZh: flowToolDescZh(info.Name),
			WhenToUse:     info.WhenToUse,
			Class:         info.Class,
			Category:      categorizeFlowTool(info.Name),
			Parameters:    info.Parameters,
		})
	}
	// Live MCP tools (HLD-018) — queried fresh per editor load so adding /
	// removing a server is reflected without a restart.
	if c.mcp != nil {
		out = append(out, c.mcp.metas(ctx)...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// isControlPlaneTool reports whether a tool is the coordinator's
// sub-agent control surface — excluded from the workflow palette. Names
// are the registered (CamelCase) forms.
func isControlPlaneTool(name string) bool {
	switch name {
	case "AgentTool", "SendMessage", "TaskStop", "ToolSearch":
		return true
	}
	return false
}

// categorizeFlowTool buckets a tool name into a palette group. Explicit
// map for the hand-written tools, prefix rules for the families; unknown
// names fall to "other" so the palette never drops a tool.
func categorizeFlowTool(name string) string {
	switch name {
	case "correlate_incident", "get_incident_detail", "query_incidents", "query_alert_rules":
		return "incident"
	case "get_edge_summary", "query_devices", "query_edges", "query_change_events", "rank_edges", "find_outlier_edges":
		return "sre"
	case "get_topology", "find_topology_node", "expand_topology":
		return "topology"
	case "query_knowledge", "list_repo_sources", "read_source", "grep_source":
		return "knowledge"
	case "list_database_sources", "analyze_database_status":
		return "observability"
	case "agent_tool", "send_message", "task_stop", "tool_search":
		return "control"
	}
	switch {
	case strings.HasPrefix(name, "mcp__"):
		return "integration" // MCP server tools (HLD-018)
	case strings.HasPrefix(name, "query_"):
		return "observability"
	case strings.HasPrefix(name, "host_") || strings.HasPrefix(name, "get_host_") || strings.Contains(name, "restart_service"):
		return "host"
	case strings.Contains(name, "topology"):
		return "topology"
	case strings.Contains(name, "incident") || strings.Contains(name, "alert"):
		return "incident"
	case strings.Contains(name, "source") || strings.Contains(name, "knowledge"):
		return "knowledge"
	default:
		return "other"
	}
}

// flowToolLabelZh maps a tool wire name to its Chinese display label for
// the canvas palette. Single source of truth (the tools register here in
// main.go, so the zh names live next to them rather than drifting in the
// frontend). Unmapped tools fall back to the wire name.
var flowToolLabelZhMap = map[string]string{
	// observability
	"query_promql":            "查询指标 (PromQL)",
	"query_logql":             "查询日志 (LogQL)",
	"query_traceql":           "查询链路 (TraceQL)",
	"list_database_sources":   "列出数据库源",
	"analyze_database_status": "数据库健康分析",
	// host
	"host_bash":            "主机命令",
	"host_restart_service": "重启服务",
	"get_host_load":        "主机负载",
	"get_host_processes":   "进程列表",
	// topology
	"get_topology":       "拓扑全图",
	"find_topology_node": "查找拓扑节点",
	"expand_topology":    "拓扑爆炸半径",
	// incident
	"correlate_incident":  "关联事件证据",
	"get_incident_detail": "事件详情",
	"query_incidents":     "查询事件",
	"query_alert_rules":   "查询告警规则",
	// sre
	"get_edge_summary":    "边端概览",
	"query_devices":       "查询设备",
	"query_change_events": "查询变更事件",
	"rank_edges":          "边端排名",
	"find_outlier_edges":  "离群边端",
	// knowledge
	"query_knowledge":   "知识库检索",
	"list_repo_sources": "列出代码仓",
	"read_source":       "读源码",
	"grep_source":       "搜源码",
}

func flowToolLabelZh(name string) string {
	if zh, ok := flowToolLabelZhMap[name]; ok {
		return zh
	}
	return name
}

// flowToolDescZhMap is the Chinese one-line description per tool, shown in
// the palette + config drawer when the UI is in zh-CN. Same single-source
// rationale as flowToolLabelZhMap. Unmapped → empty (frontend falls back
// to the English Description).
var flowToolDescZhMap = map[string]string{
	"query_promql":            "用 PromQL 查询指标时序数据。",
	"query_logql":             "用 LogQL 查询 Loki 日志。",
	"query_traceql":           "用 TraceQL 查询 Tempo 链路。",
	"list_database_sources":   "列出已发现的数据库指标采集源。",
	"analyze_database_status": "对数据库指标源做健康巡检（连接/慢查/复制等）。",
	"host_bash":               "在边端主机上执行受白名单约束的只读命令。",
	"host_restart_service":    "重启白名单内的 systemd 服务（写操作，走二审）。",
	"get_host_load":           "获取主机 CPU / 内存 / 负载快照。",
	"get_host_processes":      "获取主机 Top 进程列表。",
	"get_topology":            "拉取业务拓扑全图（节点 + 关系）。",
	"find_topology_node":      "按名称搜索拓扑节点。",
	"expand_topology":         "从某节点 BFS 扩散，算故障爆炸半径。",
	"correlate_incident":      "围绕某事件融合 指标 + 日志 + 链路 证据。",
	"get_incident_detail":     "获取单条事件详情。",
	"query_incidents":         "查询事件列表。",
	"query_alert_rules":       "查询告警规则。",
	"get_edge_summary":        "按边端聚合健康概览。",
	"query_devices":           "查询设备 / 边端清单。",
	"query_change_events":     "查询某时刻附近的变更事件（审计）。",
	"rank_edges":              "按某个 PromQL 指标给边端排名。",
	"find_outlier_edges":      "基于统计找出离群边端。",
	"query_knowledge":         "在 playbook + 代码仓里做语义检索。",
	"list_repo_sources":       "列出已注册的代码仓来源。",
	"read_source":             "读取代码仓里的源文件。",
	"grep_source":             "在代码仓里 grep 搜索。",
}

func flowToolDescZh(name string) string {
	return flowToolDescZhMap[name]
}

// buildPluginSyncClient 根据 OPSKEEPER_PLUGIN_SYNC_MODE env 选择 PluginSyncClient 实现。
//
// mode 取值（大小写不敏感）：
//
//	"auto"                  按可用性自动选 controller-discovery > worker-http > local-harness
//	"controller-discovery"  AgentTeams Controller /api/v1/workers 自动发现
//	"worker-http"           静态 worker endpoints（OPSKEEPER_PLUGIN_SYNC_ENDPOINTS[_FILE]）
//	"local-harness"         单机 / 单副本：POST 本地 qwenpaw 控制台
//	                       （默认 http://127.0.0.1:8088；env OPSKEEPER_LOCAL_HARNESS_URL 覆盖）
//	"stub" / 其它           LoggingSyncClient（仅写日志，dev / 离线回退）
//
// mode 空字符串默认 "auto"。auto 模式下若三者皆不可用，回退 LoggingSyncClient 并 warn。
//
// Mode 取值：
//
//	"worker-http"             — WorkerHTTPClient，真发 POST 到各 worker qwenpaw plugin /sync 端点（静态配置）
//	"controller-discovery"     — ControllerWorkerDiscovery + DiscoveredWorkerClient，调 AgentTeams Controller /api/v1/workers 自动发现（K8s / Docker 推荐）
//	"stub" / "" / 其他          — LoggingSyncClient，仅写日志（默认 / 单机模式）
//
// worker-http 模式额外 env：
//
//	OPSKEEPER_PLUGIN_SYNC_BEARER          — 调 worker 时带的 Bearer token（可选）
//	OPSKEEPER_PLUGIN_SYNC_ENDPOINTS       — JSON 数组（直传）
//	OPSKEEPER_PLUGIN_SYNC_ENDPOINTS_FILE  — JSON 文件路径（推荐）
//
// controller-discovery 模式额外 env：
//
//	AGENTTEAMS_CONTROLLER_URL              — Controller base（必填，例如 http://agentteams-controller.default.svc:8080）
//	AGENTTEAMS_CONTROLLER_BEARER          — 调 Controller 时带的 Bearer token（可选）
//	OPSKEEPER_PLUGIN_SYNC_PATH            — 覆盖默认 /api/opskeeper-teamharness/sync
//	OPSKEEPER_PLUGIN_SYNC_BEARER          — 调 worker 时带的 Bearer token
//
// WorkerEndpoint JSON 格式：
//
//	[{"worker_name":"w1","base_url":"http://w1:8088","plugin_path":"/api/<id>/sync"}, ...]
func buildPluginSyncClient(mode string, log *slog.Logger) internalagentteams.PluginSyncClient {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	switch mode {
	case "auto":
		// 自动按可用性选择 controller-discovery > worker-http (endpoints file) > local-harness > stub。
		// 设计动机：让 opskeeper 默认是真 sync — 多数产品演示 / 单机部署都能命中 local-harness。
		if c, ok := tryControllerDiscovery(log); ok {
			return c
		}
		if c, ok := tryWorkerHTTPFromEnv(log); ok {
			return c
		}
		if c, ok := tryLocalHarness(log); ok {
			return c
		}
		log.Warn("plugin sync: no real backend available — falling back to LoggingSyncClient (no-op)",
			"hint", "set OPSKEEPER_PLUGIN_SYNC_MODE=local-harness|worker-http|controller-discovery OR run a worker on the configured URL")
		return &internalagentteams.LoggingSyncClient{Log: log}
	case "worker-http":
		if c, ok := tryWorkerHTTPFromEnv(log); ok {
			return c
		}
		log.Warn("plugin sync: worker-http mode but no endpoints configured — falling back to LoggingSyncClient",
			"hint", "set OPSKEEPER_PLUGIN_SYNC_ENDPOINTS_FILE or OPSKEEPER_PLUGIN_SYNC_ENDPOINTS")
		return &internalagentteams.LoggingSyncClient{Log: log}
	case "controller-discovery":
		if c, ok := tryControllerDiscovery(log); ok {
			return c
		}
		log.Warn("plugin sync: controller-discovery mode but AGENTTEAMS_CONTROLLER_URL not set — falling back to LoggingSyncClient")
		return &internalagentteams.LoggingSyncClient{Log: log}
	case "local-harness":
		if c, ok := tryLocalHarness(log); ok {
			return c
		}
		log.Warn("plugin sync: local-harness mode but no URL available — falling back to LoggingSyncClient",
			"hint", "set OPSKEEPER_LOCAL_HARNESS_URL or run qwenpaw on http://127.0.0.1:8088")
		return &internalagentteams.LoggingSyncClient{Log: log}
	case "stub", "logging":
		log.Info("plugin sync: explicit LoggingSyncClient (no-op stub)",
			"hint", "set OPSKEEPER_PLUGIN_SYNC_MODE=auto|local-harness|worker-http|controller-discovery for real sync")
		return &internalagentteams.LoggingSyncClient{Log: log}
	default:
		log.Warn("plugin sync: unknown mode — falling back to LoggingSyncClient (no-op)",
			"mode", mode, "hint", "valid: auto | local-harness | worker-http | controller-discovery | stub")
		return &internalagentteams.LoggingSyncClient{Log: log}
	}
}

// tryControllerDiscovery 若 AGENTTEAMS_CONTROLLER_URL 已配置，返回 DiscoveredWorkerClient；否则 ok=false。
func tryControllerDiscovery(log *slog.Logger) (internalagentteams.PluginSyncClient, bool) {
	if strings.TrimSpace(os.Getenv("AGENTTEAMS_CONTROLLER_URL")) == "" {
		return nil, false
	}
	cfg := internalagentteams.DefaultDiscoveryConfig()
	if v := os.Getenv("AGENTTEAMS_CONTROLLER_BEARER"); v != "" {
		cfg.BearerToken = v
	}
	if v := os.Getenv("OPSKEEPER_PLUGIN_SYNC_PATH"); v != "" {
		cfg.PluginPath = v
	}
	disc := internalagentteams.NewControllerWorkerDiscovery(cfg)
	log.Info("plugin sync: using ControllerWorkerDiscovery (auto-discover)",
		"controller_url", cfg.ControllerURL,
		"plugin_path", cfg.PluginPath)
	return internalagentteams.NewDiscoveredWorkerClient(
		disc,
		os.Getenv("OPSKEEPER_PLUGIN_SYNC_BEARER"),
		log,
	), true
}

// tryWorkerHTTPFromEnv 若 endpoints file 或 env 已给到非空 endpoints，返回 WorkerHTTPClient；否则 ok=false。
func tryWorkerHTTPFromEnv(log *slog.Logger) (internalagentteams.PluginSyncClient, bool) {
	var endpoints []internalagentteams.WorkerEndpoint
	if file := strings.TrimSpace(os.Getenv("OPSKEEPER_PLUGIN_SYNC_ENDPOINTS_FILE")); file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			log.Warn("plugin sync: read endpoints file failed",
				"file", file, "err", err.Error())
			return nil, false
		}
		eps, err := internalagentteams.UnmarshalWorkerEndpoints(data)
		if err != nil {
			log.Warn("plugin sync: parse endpoints file failed",
				"file", file, "err", err.Error())
			return nil, false
		}
		endpoints = eps
	} else if raw := strings.TrimSpace(os.Getenv("OPSKEEPER_PLUGIN_SYNC_ENDPOINTS")); raw != "" {
		eps, err := internalagentteams.UnmarshalWorkerEndpoints([]byte(raw))
		if err != nil {
			log.Warn("plugin sync: parse OPSKEEPER_PLUGIN_SYNC_ENDPOINTS failed",
				"err", err.Error())
			return nil, false
		}
		endpoints = eps
	}
	if len(endpoints) == 0 {
		return nil, false
	}
	log.Info("plugin sync: using WorkerHTTPClient", "endpoints", len(endpoints))
	return internalagentteams.NewWorkerHTTPClient(
		endpoints,
		os.Getenv("OPSKEEPER_PLUGIN_SYNC_BEARER"),
		log,
	), true
}

// tryLocalHarness 若本地 qwenpaw 控制台可达，返回 LocalHarnessSyncClient；否则 ok=false。
//
// 默认 URL = http://127.0.0.1:8088（qwenpaw 控制台默认端口），可通过
// OPSKEEPER_LOCAL_HARNESS_URL 覆盖。
//
// 启动期 healthcheck 仅 best-effort：失败不阻塞构造（返回 ok=false 让调用方走 fallback）；
// 同步调用本身会重试，避免 opskeeper 启动被外部 harness 状态阻塞。
func tryLocalHarness(log *slog.Logger) (internalagentteams.PluginSyncClient, bool) {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("OPSKEEPER_LOCAL_HARNESS_URL")), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8088"
	}
	client, err := internalagentteams.NewLocalHarnessSyncClient(
		baseURL,
		os.Getenv("OPSKEEPER_PLUGIN_SYNC_BEARER"),
		log,
	)
	if err != nil {
		log.Warn("plugin sync: local harness URL invalid",
			"base_url", baseURL, "err", err.Error())
		return nil, false
	}
	probeCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if err := client.HealthCheck(probeCtx); err != nil {
		log.Info("plugin sync: local harness healthcheck failed (sync calls will retry)",
			"base_url", baseURL, "err", err.Error())
		return nil, false
	}
	log.Info("plugin sync: using LocalHarnessSyncClient (single-replica / local)",
		"base_url", baseURL)
	return client, true
}

// parsePluginMaxZipBytes 解析 OPSKEEPER_PLUGIN_MAX_ZIP_BYTES env（十进制字节数 + 单位后缀）。
//
// 单位后缀（不区分大小写）：K / KB / KiB / M / MB / MiB / G / GB / GiB。
// 解析失败 / 空 / 0 / 负数返回 0 — 调用方传 0 给 NewPluginHandler 即 fallback 到 DefaultMaxPluginZipBytes。
//
// 设计动机：让 helm values.yaml 的 maxZipBytes: "20Mi" 等可直接透传 env，零学习成本。
func parsePluginMaxZipBytes(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	upper := strings.ToUpper(s)
	var mult int64 = 1
	suffixLen := 0
	switch {
	case strings.HasSuffix(upper, "GIB"):
		mult = 1024 * 1024 * 1024
		suffixLen = 3
	case strings.HasSuffix(upper, "GB"):
		mult = 1000 * 1000 * 1000
		suffixLen = 2
	case strings.HasSuffix(upper, "MIB"):
		mult = 1024 * 1024
		suffixLen = 3
	case strings.HasSuffix(upper, "MB"):
		mult = 1000 * 1000
		suffixLen = 2
	case strings.HasSuffix(upper, "KIB"):
		mult = 1024
		suffixLen = 3
	case strings.HasSuffix(upper, "KB"):
		mult = 1000
		suffixLen = 2
	}
	numStr := s
	if suffixLen > 0 {
		numStr = strings.TrimSpace(s[:len(s)-suffixLen])
	}
	n, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n * mult
}

// deploymentHealthAdapter bridges systemHealthSvc to the
// version.HealthSource seam. The adapter is intentionally narrow
// (one method) so the version package does not need to import
// systemhealth.
type deploymentHealthAdapter struct {
	svc *managersvcsystemhealth.Service
}

func (a deploymentHealthAdapter) Health(ctx context.Context) (managerserverversion.HealthSummary, error) {
	if a.svc == nil {
		return managerserverversion.HealthSummary{Overall: "unknown", Note: "systemhealth not wired"}, nil
	}
	// The probe takes no caller: the health report is the same for
	// everyone, and the two alert questions it asks discard the identity
	// they are handed. The admin gate lives in the route handler.
	report, err := a.svc.Check(ctx)
	if err != nil {
		return managerserverversion.HealthSummary{Overall: "unknown", Note: err.Error()}, nil
	}
	// Roll up per-component statuses from the report's checks. The
	// panel renders these as small chips ("DB ✓ · Prom ✓ · LLM ✗"),
	// so we derive the component-level rollup rather than copying
	// the whole report (the report includes per-rule detail the
	// version page doesn't need).
	summary := managerserverversion.HealthSummary{
		Overall: string(report.Status),
	}
	if report.Summary.Failed > 0 {
		summary.Overall = "failed"
	} else if report.Summary.Degraded > 0 {
		summary.Overall = "degraded"
	}
	for _, c := range report.Checks {
		switch c.Group {
		case "db", "postgres":
			summary.DB = string(c.Status)
		case "prom", "prometheus":
			summary.Prom = string(c.Status)
		case "logs", "loki":
			summary.Logs = string(c.Status)
		case "traces", "tempo", "otel":
			summary.Traces = string(c.Status)
		case "llm":
			summary.LLM = string(c.Status)
		}
	}
	return managerserverversion.HealthSummary(summary), nil
}

// edgeInventoryFleet adapts the edge service to the release manager's
// inventory port.
//
// It returns every registered edge, including ones that are offline. That
// is deliberate: a node that is down is a node whose install fails, and the
// failure is named in the release's status. A release that quietly skipped
// the offline nodes would leave the fleet uneven with nothing recording why
// — and the operator would find out when a node came back and was the only
// one without the package.
type edgeInventoryFleet struct {
	svc *managersvcedge.Service
}

// edgeVersionInventory is the compatibility matrix's only input.
//
// Both axes are the node's own self-reports, read from the row it last
// registered or heartbeated — columns the control plane already keeps, so
// the matrix costs one query and no tunnel traffic. That last part is the
// whole design: nodefleet.Fleet.Health is a live per-node RPC, and asking
// every node every time an operator opens a page is how a read becomes an
// outage. So neither version is polled; both are reported.
//
// The PiG axis rides the heartbeat rather than register_edge, and that is
// not a detail. It is the one version on a node that changes after the
// handshake: an upgraded edge restarts onto a new binary and keeps
// heartbeating, and a value captured at connect time would have frozen at
// the old build forever — the matrix would cheerfully clear a package
// against a node that had already moved. The heartbeat is already the
// node's periodic "this is what I currently am" report, so the version
// belongs on it by construction rather than by a second mechanism.
//
// A node that reports no PiG version — an edge predating the field, or a
// build that declines to — leaves the column empty, and
// pluginmanifest.CheckVersions fails closed on it: the node says it
// "cannot tell", which is the truth rather than a verdict nobody earned.
// No shipped package declares min_pig_version yet, so that refusal costs
// nothing today; it becomes the correct answer the moment one does.
type edgeVersionInventory struct {
	svc *managersvcedge.Service
}

// NodeVersions implements managersvcplugin.Versions.
func (v *edgeVersionInventory) NodeVersions(ctx context.Context) ([]managersvcplugin.NodeVersions, error) {
	if v == nil || v.svc == nil {
		return nil, fmt.Errorf("the edge service is not wired")
	}
	edges, err := v.svc.List(ctx, managerbizedge.ListFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]managersvcplugin.NodeVersions, 0, len(edges))
	for _, e := range edges {
		if e == nil {
			continue
		}
		out = append(out, managersvcplugin.NodeVersions{
			NodeID:      e.ID,
			Name:        e.Name,
			EdgeVersion: e.AgentVersion,
			PigVersion:  e.PigVersion,
		})
	}
	return out, nil
}

func (f *edgeInventoryFleet) EdgeIDs(ctx context.Context) ([]uint64, error) {
	if f == nil || f.svc == nil {
		return nil, fmt.Errorf("the edge service is not wired")
	}
	edges, err := f.svc.List(ctx, managerbizedge.ListFilter{})
	if err != nil {
		return nil, err
	}
	ids := make([]uint64, 0, len(edges))
	for _, e := range edges {
		if e != nil {
			ids = append(ids, e.ID)
		}
	}
	return ids, nil
}

// agentToolUpcall adapts the aiops tool registry to the transport's
// agent.tool handler.
//
// It is a composition-root adapter on purpose. The registry is the control
// plane's tool surface and the handler is a transport concern; wiring them
// together here keeps frontierbound from importing the aiops registry, and
// keeps the registry from knowing that a node process is one of its
// callers.
type agentToolUpcall struct {
	reg   *aiopstools.Registry
	fleet *managerbiznodefleet.Fleet
	// middleware is the second registry this handler dispatches from: the
	// adapters that talk to PostgreSQL, Redis, Kubernetes and the brokers.
	//
	// Two registries rather than one because they are two different
	// things. The aiops registry holds the tools that answer *about* the
	// fleet — the graph, the alert table, the metric store. The middleware
	// registry holds the tools that reach *into* the systems the control
	// plane is connected to. Merging them would mean one registry whose
	// entries have two different lifecycles: the aiops tools exist because
	// the binary was built with them, and the middleware tools exist
	// because an operator configured a DSN for them.
	//
	// It is nil on a deployment that wired no adapters, which is not an
	// error: the node's package then offers tools that answer "not
	// configured", which is the correct answer.
	middleware *middlewareregistry.Registry

	// basetool is the third surface this handler dispatches from: the
	// BaseTool implementations the control plane builds from the same
	// registry, behind the same decorator chain.
	//
	// It is a separate surface rather than another entry in the aiops
	// registry because the aiops registry is the *closure* form of the
	// capability — name, schema, executor — and the BaseTool form is the
	// object form, with a class, an origin and a decorator chain around
	// it. The same capability exists in both, and the node's schema is
	// generated from the BaseTool one, so a node's arguments are shaped
	// for the BaseTool and the bridge is what answers them.
	//
	// nil on a deployment that wired no bridge, which is not an error:
	// the node's package then gets "not available on this control
	// plane", which is the correct answer.
	basetool *baseToolUpcall

	//
	// audit is the record of what this channel ran on a node's behalf.
	// Every exit below goes through it, including the two refusals, so
	// that "the control plane did this for my host" is a question the
	// ledger can answer (决策 203). nil-safe: a deployment with no audit
	// repository still serves tool calls.
	audit *agentToolAudit
}

// RunAgentTool runs one tool a node's agent asked for.
//
// The session is the node's claim about whose conversation this is, and it
// is checked rather than believed. A node authenticated as edge A naming a
// conversation that belongs to edge B gets the answer for nobody: without
// this check, one compromised node could drive the control plane under
// another node's operator, and the audit trail would attribute it to
// whichever conversation it happened to guess.
//
// An empty session is allowed through, because a node talking to itself —
// a health probe, a package install check — has no conversation to name and
// is not thereby impersonating one.
func (a *agentToolUpcall) RunAgentTool(ctx context.Context, edgeID uint64, sessionID, tool string, args json.RawMessage) (json.RawMessage, error) {
	started := time.Now()
	result, surface, denied, reason, err := a.dispatchAgentTool(ctx, edgeID, sessionID, tool, args)
	a.audit.record(ctx, agentToolCall{
		EdgeID:    edgeID,
		SessionID: sessionID,
		Tool:      tool,
		Surface:   surface,
		Args:      args,
		Result:    result,
		Started:   started,
		Duration:  time.Since(started),
		Denied:    denied,
		Reason:    reason,
		Err:       err,
	})
	return result, err
}

// The surfaces an agent.tool upcall can be served by, as they are recorded
// on the audit row.
//
// A reader asking "what did the control plane run" needs to know whether the
// answer came from a tool that knows about the fleet, one that reaches into
// a customer's database, or one of the BaseTool implementations the node's
// package was written against. The surface is recorded from the dispatch
// that actually served the call rather than inferred from the tool name:
// the name does not say which of the three it was, and a ledger that
// guesses is a ledger that lies.
const (
	// agentToolSurfaceAiops is the closure registry (registry.go).
	agentToolSurfaceAiops = "aiops"
	// agentToolSurfaceMiddleware is the adapter registry — the tools that
	// reach into PostgreSQL, Redis, Kubernetes and the brokers.
	agentToolSurfaceMiddleware = "middleware"
	// agentToolSurfaceBaseTool is the BaseTool bridge — the object form of
	// the same capabilities, behind the decorator chain.
	agentToolSurfaceBaseTool = "basetool"
	// agentToolSurfaceUnknown is recorded when no surface served the call:
	// the control plane was still starting, the node named a session it
	// does not own, or no surface carries that name. Naming a surface
	// that did not serve the call would be a worse lie than admitting it.
	agentToolSurfaceUnknown = "unknown"
)

// dispatchAgentTool is the whole of RunAgentTool's decision-making, kept
// separate so that the audit write has exactly one place to happen. A
// second `return` added to RunAgentTool later cannot skip it, which is the
// failure mode this shape exists to prevent.
//
// It returns the surface that served the call, so that the audit row
// records the answer rather than a guess about it.
func (a *agentToolUpcall) dispatchAgentTool(ctx context.Context, edgeID uint64, sessionID, tool string, args json.RawMessage) (json.RawMessage, string, bool, string, error) {
	if a.reg == nil {
		// A call in the window between the transport coming up and the
		// registry being built. Refusing is right: a half-built registry
		// would answer for the tools it happened to have registered so far.
		return nil, agentToolSurfaceUnknown, true, "the control plane is still starting", fmt.Errorf(
			"%s is not available: the control plane is still starting", tool)
	}
	if a.fleet != nil && sessionID != "" {
		if _, ok := a.fleet.Stats(edgeID, sessionID); !ok {
			return nil, agentToolSurfaceUnknown, true, "the node named a session it does not own", fmt.Errorf(
				"%s was not run: this node has no open conversation %q, so the call cannot be attributed to an operator",
				tool, sessionID)
		}
	}
	// A middleware family goes to its own registry. Routing by prefix
	// rather than by trying one registry and then the other is deliberate:
	// a lookup-order fallback would let a middleware tool be shadowed by an
	// aiops tool of the same name, and the two surfaces are reviewed by
	// different people for different reasons.
	if toolset.ParseFamily(tool) != "" {
		res, denied, reason, err := a.runMiddlewareTool(ctx, tool, args)
		return res, agentToolSurfaceMiddleware, denied, reason, err
	}

	// The BaseTool bridge comes before the closure registry, and the order
	// is the opposite of the middleware one above for a reason that has
	// nothing to do with prefixes.
	//
	// The middleware routing is by prefix because a family prefix is a
	// *type marker*: `redis.info` can only be a middleware tool, and no
	// aiops tool is named that way, so there is no ambiguity to resolve
	// and each surface can be reviewed on its own.
	//
	// The bridge and the closure registry are the same namespace holding
	// two implementations of the same capability, and their argument
	// shapes have already diverged — the closure form takes `edge_name`,
	// the BaseTool form takes `device_ids[]`. The node's schema is
	// generated from the BaseTool metadata, so the arguments a node sends
	// are shaped for the BaseTool. Letting the closure registry answer
	// first would make the tool "exist" and still fail on every call:
	// the same gap, wearing a different hat.
	res, denied, reason, err := a.runBaseTool(ctx, tool, args)
	switch {
	case err == nil:
		return res, agentToolSurfaceBaseTool, false, "", nil
	case errors.Is(err, errBaseToolNotHere):
		// The bridge does not carry that name; the closure registry may.
	case errors.Is(err, errBaseToolKnownUnwired):
		// The product has the tool and this deployment does not. The
		// answer is the bridge's own — falling through to the closure
		// registry would at best re-derive the same miss and at worst
		// shadow the configuration sentence with "no such tool", which
		// is the one sentence here nobody can act on.
		return nil, agentToolSurfaceBaseTool, denied, reason, err
	default:
		return nil, agentToolSurfaceBaseTool, denied, reason, err
	}

	res2, err := a.reg.Invoke(ctx, tool, args)
	if err != nil {
		// The error is the model's to read, so it is passed through
		// rather than flattened into a transport failure. "no such tool"
		// and "the alert service is down" are different sentences and the
		// model reacts to them differently.
		if errors.Is(err, errs.ErrNotFound) {
			if a.basetool == nil {
				// No surface carries the name, and one of the surfaces
				// is not even wired here. Saying "no such tool" alone
				// would be a claim this deployment cannot support: the
				// tool may exist in the BaseTool surface that this
				// process did not wire. "Not configured" is the
				// sentence an operator can act on.
				return nil, agentToolSurfaceUnknown, false, "", fmt.Errorf(
					"%s: %w (the BaseTool surface is not wired on this control plane)", tool, err)
			}
			return nil, agentToolSurfaceUnknown, false, "", fmt.Errorf("%s: %w", tool, err)
		}
		return nil, agentToolSurfaceAiops, false, "", fmt.Errorf("%s: %w", tool, err)
	}
	return res2.ResultJSON, agentToolSurfaceAiops, false, "", nil
}

// runBaseTool dispatches a BaseTool the node's agent asked for.
//
// The bridge itself decides what this channel serves, so this function is
// thin on purpose: the exposure rules live in one place (basetool_upcall.go)
// rather than being re-stated at the call site, where a second copy would
// drift.
//
// A name the bridge does not carry comes back as errBaseToolNotHere, which
// is not a failure — it is the signal to try the closure registry. The
// distinction matters for the answer the model eventually reads: "this
// control plane will not run that for you" and "there is no tool by that
// name" are different sentences, and only the second is worth chasing.
func (a *agentToolUpcall) runBaseTool(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, bool, string, error) {
	if a.basetool == nil {
		// A deployment that wired no bridge. The answer says the surface
		// is not configured rather than that the tool does not exist,
		// because from here the two are indistinguishable and the first
		// is the one an operator can act on.
		return nil, false, "", fmt.Errorf(
			"%w: %s is not available on this control plane: the BaseTool surface is not wired here",
			errBaseToolNotHere, tool)
	}
	return a.basetool.invoke(ctx, tool, args)
}

// runMiddlewareTool dispatches a middleware tool the node's agent asked for.
//
// Three checks stand between the request and the adapter, and none of them
// is the allow-list — that already ran on the node, twice: once in the
// courier extension before the call left the agent process, and again in the
// broker, which consults the admitted manifests before it dispatches. What
// is added here is the check the node cannot make for itself.
//
//   - The tool must be registered in this deployment. An adapter with no DSN
//     registers nothing, so a package's declared tool can legitimately not
//     exist here, and "not configured on this deployment" is a different
//     sentence from "no such tool". The first one an operator can act on.
//   - The tool must be a read. This channel has no approval queue: a call
//     that arrives on it is dispatched immediately and attributed to a
//     conversation, and the adapters in this registry also offer
//     pg.kill_session, k8s.drain and redis.flushdb. Those are reachable
//     through the closed loop's approved dispatch, where a reviewer sees
//     the blast radius; offering them here would be a second door into the
//     same room with nobody behind it.
//   - The result must marshal. The agent reads JSON, and a tool that
//     returned a channel or a function would otherwise surface as a
//     transport error that reads like the control plane being down.
//
// The class is re-derived here rather than trusted from the manifest for
// the reason the node's gate re-derives it: a manifest is a claim, and a
// claim that can widen a channel is worth checking twice.
func (a *agentToolUpcall) runMiddlewareTool(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, bool, string, error) {
	if a.middleware == nil {
		return nil, true, "no middleware adapters are configured on this control plane", fmt.Errorf(
			"%s is a middleware tool and this control plane wired no adapters, so it cannot run", tool)
	}
	spec, ok := a.middleware.GetTool(tool)
	if !ok {
		return nil, true, "the adapter backing this tool is not configured", fmt.Errorf(
			"%s is not available on this deployment: the %s adapter is not configured",
			tool, toolset.ParseFamily(tool))
	}
	// The one refusal on this channel that is a security decision rather
	// than a configuration fact, and so the one an operator most wants to
	// see afterwards: a node's agent reaching for a write tool.
	if !toolset.IsRead(spec.RiskLevel) {
		return nil, true, "a write-classed tool was offered on a read-only channel", fmt.Errorf(
			"%s is a %s tool and this channel does not carry writes; it is reachable through the "+
				"approved remediation path, where the change is reviewed before it runs",
			tool, spec.RiskLevel)
	}
	var parsed map[string]interface{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &parsed); err != nil {
			return nil, false, "", fmt.Errorf("%s: the arguments were not an object: %w", tool, err)
		}
	}
	// The caller's ctx, not context.Background(). Dropping it here meant a
	// handler that wanted the tenant, the deadline or the request id had
	// nothing to read them from, and the audit row written one frame up
	// was the only thing that could say who asked.
	out, err := a.middleware.CallTool(ctx, tool, parsed)
	if err != nil {
		return nil, false, "", fmt.Errorf("%s: %w", tool, err)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, false, "", fmt.Errorf("%s ran, but its result could not be encoded for the agent: %w", tool, err)
	}
	return body, false, "", nil
}

// recoveryExecutionTo converts the recovery tool's own parameter struct into
// the hitl domain's, field by field (decision 277). The two shapes are
// declared on either side of the boundary on purpose — the hitl one is what
// gets marshalled and digested, so it cannot move — and the conversion is
// explicit rather than a cast so that a field added on one side without the
// other is a compile error here instead of an absent key in the digest.
// recoverycontract_test.go in the recovery package holds the two shapes
// against each other; this function is the other half of that pin.
func recoveryExecutionTo(e recovery.RecoveryExecution) hitlmodel.RecoveryExecutionParameters {
	return hitlmodel.RecoveryExecutionParameters{
		Command:            e.Command,
		DeviceID:           e.DeviceID,
		Service:            e.Service,
		Reason:             e.Reason,
		IncidentID:         e.IncidentID,
		FixtureManifestID:  e.FixtureManifestID,
		PoolManifestID:     e.PoolManifestID,
		PreviewRunID:       e.PreviewRunID,
		PreviewCandidateID: e.PreviewCandidateID,
	}
}
