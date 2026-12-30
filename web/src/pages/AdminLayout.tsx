// AdminLayout — top-level "管理" section. Mirrors SettingsLayout but
// holds platform-governance pages (who has access, who did what)
// instead of product-behavior config (LLM provider, integrations).
//
// Why split out of /settings:
//   - Settings answers "how does the platform behave" (deploy-time)
//   - Admin answers "who uses it + what did they do" (operations)
//   - Different visitors, different cadence; mixing made /settings
//     a junk drawer as RBAC + audit landed.
//
// Routes mounted under /admin/*:
//   /admin/users — system users (superuser-only writes)
//   /admin/orgs — orgs + memberships
//   /admin/audit — audit log (who did what, when)
//   /admin/webshell — WebSSH session audit + admin-kill
//
// Future additions: /admin/roles, /admin/security.
//
// /admin/runtime — Manager / Worker / plugin / server
// composition + health + dependencies + one worked recovery
// example (the main scenario). Lives here so reviewers
// find it from the same rail as Users / Orgs / Audit.
import { Suspense } from 'react';
import { NavLink, Outlet, useLocation } from 'react-router-dom';
import {
  Activity,
  Building2,
  Gauge,
  Loader2,
  Package,
  ScrollText,
  Server,
  Users as UsersIcon,
} from 'lucide-react';
import { cn } from '@/lib/cn';
import { Coins } from 'lucide-react';
import type { IconType } from '@/lib/icon';
import { PageHeader } from '@/components/ui';
import { tr } from '@/i18n/locale';
import { usePermissions } from '@/store/me';

type RailItem = {
  to: string;
  icon: IconType;
  label: string;
  hint: string;
};

function railItems(): RailItem[] {
  return [
    { to: 'users', icon: UsersIcon, label: tr('用户', 'Users'), hint: tr('系统用户与系统角色', 'System users and system role') },
    { to: 'orgs', icon: Building2, label: tr('组织', 'Orgs'), hint: tr('组织与组织成员管理', 'Orgs and org memberships') },
    { to: 'audit', icon: ScrollText, label: tr('审计日志', 'Audit log'), hint: tr('谁在何时做了什么', 'Who did what, when') },
    // Deployment composition lives next to users/orgs/audit
    // so the demo's "how is it wired" question answers from
    // the same rail. The icon (Server) is shared with the Manager
    // card on the page itself.
    { to: 'runtime', icon: Server, label: tr('运行时版本', 'Runtime / Version'), hint: tr('Manager / Worker / 插件 / 服务端 组合 + 健康检查 + 一次完整恢复操作', 'Manager / Worker / plugin / server composition + health + recovery example') },
    // A plugin release is the widest-blast-radius action the console can
    // take — it puts new code, including L2 tools that can restart
    // services, onto hosts. That is why it is in Admin next to the audit
    // log rather than in Settings next to the marketplace.
    { to: 'plugins', icon: Package, label: tr('插件发布', 'Plugin releases'), hint: tr('把插件包推到节点舰队：逐波推进 / 停止 / 回滚', 'Push plugin packages to the fleet: advance / halt / roll back') },
    // AI 观测区（ai-observability）：会话用量 + 供应商健康。admin-only
    // （账本含身份链/成本），不放给非 admin 的 audit/runtime 只读档。
    { to: 'observability', icon: Activity, label: tr('AI 观测', 'AI observability'), hint: tr('会话用量 / 供应商健康 / 成本', 'Session usage / provider health / cost') },
  ];
}

// "AI 观测"分组下的子页。
function observabilityChildren() {
  return [
    { to: 'observability', icon: Activity, label: tr('会话观测', 'Session observability') },
    { to: 'observability/providers', icon: Activity, label: tr('供应商观测', 'Provider observability') },
    // admin-only（含成本口径），靠上面的 observabilityExpanded 过滤。
    { to: 'observability/prices', icon: Coins, label: tr('价目管理', 'Price tables') },
    { to: 'observability/budgets', icon: Gauge, label: tr('预算管理', 'Budgets') },
    { to: 'observability/cost', icon: Activity, label: tr('成本看板', 'Cost dashboard') },
  ];
}

export default function AdminLayout() {
  const { isAdmin } = usePermissions();
  const items = railItems().filter(
    (item) => isAdmin || item.to === 'audit' || item.to === 'runtime',
  );
  const { pathname } = useLocation();
  // "AI 观测"是可展开分组：选中时在 rail 里列出子页（会话 / 供应商 /
  // 价目管理 / 预算管理），沿既有 admin-only 过滤——非 admin 看不到价目入口。
  const observabilityExpanded = pathname.startsWith('/admin/observability') && isAdmin;
  return (
    <main className="anim-fade flex flex-1 flex-col overflow-hidden">
      {/* Section title, so it names the SECTION and not the first leaf.
          It used to read 用户管理 / "Users" unconditionally, which put an
          <h1>Users</h1> above the audit log, the runtime view and the plugin
          release console too — every admin page looked like the user list, and
          a screen-reader user landing on 审计日志 was told they were on Users.
          Each leaf renders its own PageHeader below, so this one only has to
          say "you are somewhere under Admin". Matches SettingsLayout. */}
      <PageHeader
        title={tr('平台管理', 'Admin')}
        subtitle={isAdmin ? tr('用户 / 组织 / 审计 / 运行时；platform governance', 'Users / orgs / audit / runtime — platform governance') : tr('审计与运行时只读视图', 'Audit and runtime read-only view')}
      />

      <div className="flex-1 overflow-hidden">
        <div className="grid h-full grid-cols-1 lg:grid-cols-[240px_1fr]">
          <nav
            aria-label={tr('管理分类', 'Admin categories')}
            className={cn(
              'border-zinc-800 bg-zinc-950/40',
              'lg:h-full lg:overflow-y-auto lg:border-r',
              'flex shrink-0 gap-1 overflow-x-auto border-b px-3 py-3 lg:flex-col lg:gap-0.5 lg:px-3 lg:py-4',
            )}
          >
            {items.map((item) => (
              <div key={item.to}>
                <RailLink item={item} />
                {item.to === 'observability' && observabilityExpanded && (
                  <div className="mb-1 ml-[13px] flex flex-col gap-0.5 border-l border-zinc-800 pl-3">
                    {observabilityChildren().map((child) => (
                      <NavLink
                        key={child.to}
                        to={child.to}
                        className={({ isActive }) =>
                          cn(
                            'rounded-md px-2 py-1.5 text-xs transition-colors',
                            isActive ? 'text-zinc-100' : 'text-zinc-500 hover:text-zinc-200',
                          )
                        }
                      >
                        <span className="flex items-center gap-2">
                          <child.icon size={12} />
                          {child.label}
                        </span>
                      </NavLink>
                    ))}
                  </div>
                )}
              </div>
            ))}
          </nav>

          <div className="overflow-y-auto">
            {/* Local Suspense — keeps the rail + page header mounted
                while a lazy-loaded leaf route resolves; otherwise the
                fallback bubbles to Layout.tsx and the whole admin
                shell flashes / re-fades on every rail click. */}
            <Suspense
              fallback={
                <div className="flex h-32 items-center justify-center text-sm text-zinc-500">
                  <Loader2 size={14} className="mr-2 animate-spin" /> {tr('加载中…', 'Loading…')}
                </div>
              }
            >
              <Outlet />
            </Suspense>
          </div>
        </div>
      </div>
    </main>
  );
}

function RailLink({ item }: { item: RailItem }) {
  const Icon = item.icon;
  return (
    <NavLink
      to={item.to}
      className={({ isActive }) =>
        cn(
          'group relative flex shrink-0 items-center gap-2 rounded-md px-3 py-2 text-sm transition-colors',
          'lg:gap-3',
          isActive
            ? 'bg-zinc-800 text-zinc-100'
            : 'text-zinc-400 hover:bg-zinc-800/60 hover:text-zinc-100',
        )
      }
    >
      {({ isActive }) => (
        <>
          {isActive && (
            <span
              aria-hidden
              className="absolute inset-y-1.5 left-0 hidden w-0.5 rounded-r bg-accent lg:block"
            />
          )}
          <Icon
            size={14}
            className={cn(
              'shrink-0',
              isActive ? 'text-accent' : 'text-zinc-500 group-hover:text-zinc-300',
            )}
          />
          <div className="min-w-0 flex-1">
            <div className="truncate text-[13px] font-medium">{item.label}</div>
            <div className="hidden truncate text-[11px] text-zinc-500 lg:block">{item.hint}</div>
          </div>
        </>
      )}
    </NavLink>
  );
}
