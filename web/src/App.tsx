import { lazy, type ReactNode } from 'react';
import { Navigate, Route, Routes, useLocation, useSearchParams } from 'react-router-dom';
import { Layout } from '@/components/Layout';
import { ConfirmProvider } from '@/components/ui';
import { useAuth } from '@/store/auth';

const LoginPage = lazy(() => import('@/pages/Login'));
const HomePage = lazy(() => import('@/pages/Home'));
const ChatThreadPage = lazy(() => import('@/pages/ChatThread'));
// ai-session-audit 审计视图（D5）：新组件，非 ChatThread 改造；两视图
// 共享同一 trace 数据源端点。
const SessionTracePage = lazy(() => import('@/pages/SessionTrace'));
const EdgesPage = lazy(() => import('@/pages/Edges'));
const EdgeDetailPage = lazy(() => import('@/pages/EdgeDetail'));
const DeviceShellPage = lazy(() => import('@/pages/DeviceShell'));
const DashboardPage = lazy(() => import('@/pages/Dashboard'));
const MonitorPage = lazy(() => import('@/pages/Monitor'));
const LogsPage = lazy(() => import('@/pages/Logs'));
const TracesPage = lazy(() => import('@/pages/Traces'));
const AlertsPage = lazy(() => import('@/pages/Alerts'));
const AlertRulesPage = lazy(() => import('@/pages/AlertRules'));
const IncidentDetailPage = lazy(() => import('@/pages/IncidentDetail'));
const ClosedLoopTimelinePage = lazy(() => import('@/pages/Incidents/ClosedLoopTimeline'));
const ChatDrawerPage = lazy(() => import('@/pages/Incidents/ChatDrawer').then(m => ({ default: m.ChatDrawerPage })));
const ReportDetailPage = lazy(() => import('@/pages/ReportDetail'));
const TasksPage = lazy(() => import('@/pages/Tasks'));
const PagesPage = lazy(() => import('@/pages/Pages'));
const PageViewPage = lazy(() => import('@/pages/PageView'));
const ApprovalsPage = lazy(() => import('@/pages/Approvals'));
const SkillRunPage = lazy(() => import('@/pages/SkillRun'));
const AgentsPage = lazy(() => import('@/pages/Agents'));
const NodeAgentsPage = lazy(() => import('@/pages/NodeAgents'));
// Discover — one shell over the three extension surfaces, plus the three
// legacy-route redirects (/skills, /plugins, /crystallized). Every one is a
// NAMED export of Discover.tsx, so each gets its own lazy() with a `.then`
// adapter (same shape as ChatDrawerPage above). A static
// `import { SkillsRedirect } from '@/pages/Discover'` would instead pull the
// whole Discover module — and the three pages it statically imports — into the
// entry chunk, defeating the code split.
const DiscoverPage = lazy(() => import('@/pages/Discover').then((m) => ({ default: m.Discover })));
const SkillsRedirect = lazy(() => import('@/pages/Discover').then((m) => ({ default: m.SkillsRedirect })));
const PluginsRedirect = lazy(() => import('@/pages/Discover').then((m) => ({ default: m.PluginsRedirect })));
const CrystalsRedirect = lazy(() => import('@/pages/Discover').then((m) => ({ default: m.CrystalsRedirect })));
const McpPage = lazy(() => import('@/pages/Mcp'));
const FlowsPage = lazy(() => import('@/pages/Flows'));
const FlowEditorPage = lazy(() => import('@/pages/FlowEditor'));
const KnowledgePage = lazy(() => import('@/pages/Knowledge'));
const KnowledgeReposPage = lazy(() => import('@/pages/KnowledgeRepos'));
const TopologyPage = lazy(() => import('@/pages/Topology'));
const SettingsLayout = lazy(() => import('@/pages/SettingsLayout'));
const SettingsLLM = lazy(() => import('@/pages/settings/LLM'));
// Notifications = one-way alert delivery channels (Slack/Telegram/Larksuite
// /DingTalk/WeCom/Webhook); Channels = two-way IM bots (Slack/Telegram/
// Larksuite/DingTalk). The pages are deliberately paired: sender / receiver
// halves of the same comms surface, kept on adjacent /settings/* paths so
// admin nav stays predictable.
const SettingsNotifications = lazy(() => import('@/pages/settings/Notifications'));
const SettingsChannels = lazy(() => import('@/pages/settings/Channels'));
const SettingsIntegrations = lazy(() => import('@/pages/settings/Integrations'));
const SettingsPreferences = lazy(() => import('@/pages/settings/Preferences'));
const SettingsAgent = lazy(() => import('@/pages/settings/Agent'));
const SettingsAbout = lazy(() => import('@/pages/settings/About'));
// 关于（独立入口）：同一个 About 组件，两个路由——设置内的分类页与侧边栏
// 的独立项。页面的内容只有一份，入口有两个：低频查版本的运维不必先走进
// 设置的左 rail。
const StandaloneAbout = lazy(() => import('@/pages/settings/About'));
const SettingsSecrets = lazy(() => import('@/pages/settings/Secrets'));
const SettingsHealth = lazy(() => import('@/pages/settings/Health'));
const SettingsUpgrade = lazy(() => import('@/pages/settings/Upgrade'));
// Admin section (top-level "管理" tab) — platform governance pages.
// Lifted out of /settings so adding RBAC editor / audit log doesn't
// keep cluttering the settings rail. /settings now answers "how the
// platform behaves"; /admin answers "who uses it + what did they do".
const AdminLayout = lazy(() => import('@/pages/AdminLayout'));
const AdminUsers = lazy(() => import('@/pages/settings/Users'));
const AdminOrgs = lazy(() => import('@/pages/settings/Orgs'));
const AdminAuditLog = lazy(() => import('@/pages/settings/AuditLog'));
const AdminWebshell = lazy(() => import('@/pages/settings/Webshell'));
// Plugin release console — the fleet-side half of the plugin ecosystem.
// Sits under /admin because a release puts L2 code (tools that can restart
// services) onto hosts, so it is governance rather than product config.
const AdminPluginReleases = lazy(() => import('@/pages/settings/PluginReleases'));
// Deployment / runtime / version composition page.
const RuntimePage = lazy(() => import('@/pages/admin/Runtime'));
// AI 观测区（ai-observability tasks 2.2 / 3.3）：会话观测 + 供应商观测。
// 挂在 /admin/observability 下——用量/成本/健康是运营（governance）侧读面，
// 与 users/orgs/audit 同一 rail。
const SessionsObservabilityPage = lazy(() => import('@/pages/observability/SessionsObservability'));
const ProviderObservabilityPage = lazy(() => import('@/pages/observability/ProviderObservability'));
// 价目管理（task 4.1）：provider/model 的 token 单价、折扣与生效区间。
const PriceTablesPage = lazy(() => import('@/pages/observability/PriceTables'));
// 预算管理（task 4.3）：scope × 周期的 token / 成本上限。
const BudgetsPage = lazy(() => import('@/pages/observability/Budgets'));
// 成本看板（task 4.7）：按用户/任务/事件/consumer/供应商/模型/时间段聚合。
const CostDashboardPage = lazy(() => import('@/pages/observability/CostDashboard'));

function RequireAuth({ children }: { children: ReactNode }) {
  const token = useAuth((s) => s.token);
  const location = useLocation();
  if (!token) {
    return <Navigate to="/login" replace state={{ from: location.pathname }} />;
  }
  return <>{children}</>;
}

function PublicOnly({ children, forceLoginForm = false }: { children: ReactNode; forceLoginForm?: boolean }) {
  const token = useAuth((s) => s.token);
  if (token && !forceLoginForm) return <Navigate to="/dashboard" replace />;
  return <>{children}</>;
}

export default function App() {
  const [searchParams] = useSearchParams();
  const forceLoginForm = searchParams.get('account') === 'switch';

  return (
    <ConfirmProvider>
      <Routes>
      <Route
        path="/login"
        element={
          <PublicOnly forceLoginForm={forceLoginForm}>
            <LoginPage />
          </PublicOnly>
        }
      />
      <Route
        element={
          <RequireAuth>
            <Layout />
          </RequireAuth>
        }
      >
        {/* `/` still redirects to /dashboard on purpose: the console is the
            existing primary entry IA. The Teamily-style workbench lives at
            /home and is reachable from the sidebar's 首页 entry. */}
        <Route path="/" element={<Navigate to="/dashboard" replace />} />
        <Route path="/dashboard" element={<DashboardPage />} />
        {/* /about — 版本信息（运行中二进制绑定的发布记录）。侧边栏独立入口。 */}
        <Route path="/about" element={<StandaloneAbout />} />
        <Route path="/home" element={<HomePage />} />
        <Route path="/chat/:sessionId" element={<ChatThreadPage />} />
        {/* ai-session-audit：会话审计视图（逐轮 token/成本/耗时 + dump
            抽屉 + 子代理下钻）。挂在 /chat 命名空间下——审计对象是具体
            会话，与 ChatThread 同域，入口由 ChatThread 页头按钮进入。 */}
        <Route path="/chat/:sessionId/trace" element={<SessionTracePage />} />
        {/* /edges is the legacy route, kept as an alias to /devices for
            backward-compatible bookmarks; the canonical name post-split
            is /devices. */}
        <Route path="/edges" element={<Navigate to="/devices" replace />} />
        <Route path="/edges/:edgeId" element={<EdgeDetailPage />} />
        <Route path="/devices" element={<EdgesPage />} />
        <Route path="/devices/:edgeId" element={<EdgeDetailPage />} />
        {/* WebSSH: deviceId is the Prom-label device_id, not the edge.id.
            See DeviceShell.tsx for the rationale. */}
        <Route path="/devices/:deviceId/shell" element={<DeviceShellPage />} />
        <Route path="/monitor" element={<MonitorPage />} />
        <Route path="/logs" element={<LogsPage />} />
        <Route path="/traces" element={<TracesPage />} />
        <Route path="/alerts" element={<AlertsPage />} />
        <Route path="/alerts/rules" element={<AlertRulesPage />} />
        <Route path="/alerts/incidents/:id" element={<IncidentDetailPage />} />
        <Route path="/incidents/:id/loop" element={<ClosedLoopTimelinePage />} />
        <Route path="/incidents/:id/diagnose" element={<ChatDrawerPage />} />
        {/* 报告 folded into 产物's 报告 tab; schedules became 任务. Old links redirect. */}
        <Route path="/reports" element={<Navigate to="/pages?tab=reports" replace />} />
        <Route path="/reports/schedules" element={<Navigate to="/tasks" replace />} />
        <Route path="/reports/:id" element={<ReportDetailPage />} />
        <Route path="/tasks" element={<TasksPage />} />
        <Route path="/tasks/:id" element={<TasksPage />} />
        <Route path="/pages" element={<PagesPage />} />
        <Route path="/pages/:id" element={<PagesPage />} />
        <Route path="/discover" element={<DiscoverPage />} />
        <Route path="/skills" element={<SkillsRedirect />} />
        <Route path="/approvals" element={<ApprovalsPage />} />
        <Route path="/skills/:key" element={<SkillRunPage />} />
        <Route path="/agents" element={<AgentsPage />} />
        <Route path="/node-agents" element={<NodeAgentsPage />} />
        <Route path="/plugins" element={<PluginsRedirect />} />
        <Route path="/crystallized" element={<CrystalsRedirect />} />
        <Route path="/mcp" element={<McpPage />} />
        <Route path="/workflows" element={<FlowsPage />} />
        <Route path="/workflows/:id" element={<FlowEditorPage />} />
        <Route path="/knowledge" element={<KnowledgePage />} />
        <Route path="/knowledge/repos" element={<KnowledgeReposPage />} />
        <Route path="/topology" element={<TopologyPage />} />
        {/* Old per-entity routes — folded into /topology with a type
            chip. Redirect (without query string) so bookmarks open the
            unified page; the operator picks the type chip themselves. */}
        <Route path="/services" element={<Navigate to="/topology" replace />} />
        <Route path="/clusters" element={<Navigate to="/topology" replace />} />
        <Route path="/apps" element={<Navigate to="/topology" replace />} />
        <Route path="/racks" element={<Navigate to="/topology" replace />} />
        {/* WebSSH 会话审计住在设备侧 — 不在 /admin（管理）里，因为
            它和具体设备紧耦合。AdminLayout 不再列这个 tab。 */}
        <Route path="/edges/shell-sessions" element={<AdminWebshell />} />
        <Route path="/admin/webshell" element={<Navigate to="/edges/shell-sessions" replace />} />
        <Route path="/webshell/sessions" element={<Navigate to="/edges/shell-sessions" replace />} />
        <Route path="/settings/webshell" element={<Navigate to="/edges/shell-sessions" replace />} />
        <Route path="/settings/users" element={<Navigate to="/admin/users" replace />} />
        <Route path="/settings/orgs" element={<Navigate to="/admin/orgs" replace />} />
        {/* 2026-05-30 naming sweep: the alert-delivery page is now
            "Notifications" (one-way), the IM-bot page is now "Channels"
            (two-way). URL ↔ label is uniform across nav + page title.
            Old paths (/communications, /bots, /communication) redirect
            here so any bookmark or deep-link survives. */}
        <Route path="/settings/communication" element={<Navigate to="/settings/notifications" replace />} />
        <Route path="/settings/communications" element={<Navigate to="/settings/notifications" replace />} />
        <Route path="/settings/bots" element={<Navigate to="/settings/channels" replace />} />
        <Route path="/settings/im-apps" element={<Navigate to="/settings/channels" replace />} />
        <Route path="/settings/advanced" element={<Navigate to="/settings/integrations" replace />} />
        <Route path="/settings/monitor" element={<Navigate to="/settings/integrations" replace />} />
        <Route path="/settings/general" element={<Navigate to="/settings/integrations" replace />} />
        <Route path="/settings" element={<SettingsLayout />}>
          <Route index element={<Navigate to="health" replace />} />
          <Route path="llm" element={<SettingsLLM />} />
          <Route path="secrets" element={<SettingsSecrets />} />
          <Route path="notifications" element={<SettingsNotifications />} />
          <Route path="channels" element={<SettingsChannels />} />
          <Route path="integrations" element={<SettingsIntegrations />} />
          <Route path="health" element={<SettingsHealth />} />
          <Route path="upgrade" element={<SettingsUpgrade />} />
          {/* /settings/marketplace retired (2026-05-19). Install surface
              is currently hidden from visible nav (no AIOps skill
              ecosystem yet); reachable via /discover?tab=install URL only,
              which lands on Discover's skills panel and — for an admin —
              its install sub-surface. Redirect kept for any
              operator-bookmarked old URL. */}
          <Route path="marketplace" element={<Navigate to="/discover?tab=install" replace />} />
          <Route path="agent" element={<SettingsAgent />} />
          <Route path="preferences" element={<SettingsPreferences />} />
          <Route path="about" element={<SettingsAbout />} />
        </Route>
        <Route path="/admin" element={<AdminLayout />}>
          <Route index element={<Navigate to="users" replace />} />
          {/* AI 观测区：会话观测为默认落点，供应商观测为兄弟 tab。 */}
          <Route path="observability" element={<SessionsObservabilityPage />} />
          <Route path="observability/providers" element={<ProviderObservabilityPage />} />
          <Route path="observability/prices" element={<PriceTablesPage />} />
          <Route path="observability/budgets" element={<BudgetsPage />} />
          <Route path="observability/cost" element={<CostDashboardPage />} />
          <Route path="users" element={<AdminUsers />} />
          <Route path="orgs" element={<AdminOrgs />} />
          <Route path="audit" element={<AdminAuditLog />} />
          {/* Deployment / runtime / version page sits
              under Admin so incident views can route reviewers
              from any incident detail screen straight to the
              Manager / Worker / plugin composition view. */}
          <Route path="runtime" element={<RuntimePage />} />
          <Route path="plugins" element={<AdminPluginReleases />} />
        </Route>
        {/* Audit log lives under the Admin (Users & Orgs) section — it's
            platform governance ("who did what"), grouped with users/orgs,
            not in the always-visible sidebar footer. Old /audit links
            redirect so bookmarks keep working. */}
        <Route path="/audit" element={<Navigate to="/admin/audit" replace />} />
      </Route>
      {/* Full-screen artifact viewer — opened in a NEW TAB from 产物's 打开 button.
          Authed (token in localStorage, shared across tabs) but deliberately
          OUTSIDE the Layout group so the hosted page fills the whole tab with no
          sidebar/chrome. Clean URL (/pages/<id>/view) instead of a blob: URL. */}
      <Route
        path="/pages/:id/view"
        element={
          <RequireAuth>
            <PageViewPage />
          </RequireAuth>
        }
      />
      <Route path="*" element={<Navigate to="/dashboard" replace />} />
      </Routes>
    </ConfirmProvider>
  );
}
