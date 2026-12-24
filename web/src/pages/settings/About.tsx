// Settings → About. Product identity: the release record bound into the
// running binary (/v1/about → the embedded RELEASE_VERSION.json), the
// public GitHub repo, and the license.
//
// The version shown is the release the binary was built from — the commit
// the release pipeline signed — not the Git state of whatever machine
// compiled it. A dev build carries no release record and says so instead of
// guessing one.
import { useEffect, useState } from 'react';
import {
  Boxes,
  Copy,
  ExternalLink,
  GitCommitHorizontal,
  Github,
  Layers,
  Scale,
  ShieldCheck,
  Tag,
} from 'lucide-react';
import { useI18n } from '@/i18n/locale';
import { getAboutInfo, type AboutInfo } from '@/api/about';
import { OpskeeperLogo } from '@/components/OpskeeperLogo';

const GITHUB_URL = 'https://github.com/vincent-wuhan/opskeeper';
const LICENSE_URL = `${GITHUB_URL}/blob/main/LICENSE`;

function short(hash: string): string {
  return hash.slice(0, 8);
}

export default function About() {
  const { tr } = useI18n();
  const [info, setInfo] = useState<AboutInfo | null>(null);
  // loaded 区分「还在读」与「读到了、但没有发布记录」：请求返回之前
  // info 也是 null，若无此标志，加载中会先闪现一帧「开发构建」的假状态，
  // 随后再跳成真状态。同理，请求失败 (loaded && info === null) 要显示
  // 「版本信息不可用」，不能冒充开发构建。
  const [loaded, setLoaded] = useState(false);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    let cancelled = false;
    void getAboutInfo()
      .then((r) => {
        if (!cancelled) {
          setInfo(r);
          setLoaded(true);
        }
      })
      .catch(() => {
        if (!cancelled) {
          setInfo(null);
          setLoaded(true);
        }
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const release = info?.has_release ? info?.release : undefined;
  const managerVersion = (info?.manager_version || '').trim();

  const copySummary = async () => {
    if (!info) return;
    const parts = [
      `OpsKeeper ${managerVersion || 'dev'}`,
      release ? `release ${release.release_tag || release.version}` : '',
      release?.backend_commit ? `commit ${release.backend_commit}` : '',
      release?.release_date ? `released ${release.release_date}` : '',
    ].filter(Boolean);
    try {
      await navigator.clipboard.writeText(parts.join(' · '));
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    } catch {
      // Clipboard permission denied — the button stays; the operator can select
      // and copy manually.
    }
  };

  return (
    <div className="mx-auto max-w-2xl space-y-4">
      {/* Card 1: brand + the release record bound into this binary */}
      <div className="rounded-xl border border-zinc-200 bg-white p-6 dark:border-zinc-800/60 dark:bg-zinc-900/40">
        <div className="flex items-center gap-3">
          <OpskeeperLogo size={44} className="shrink-0" />
          <div className="min-w-0">
            <h2 className="text-base font-semibold text-zinc-900 dark:text-zinc-100">OpsKeeper</h2>
            <p className="text-xs text-zinc-500">{tr('AIOps 平台', 'AIOps platform')}</p>
          </div>
          {release && (
            <span className="ml-auto inline-flex shrink-0 items-center gap-1.5 rounded-full border border-green-600/30 bg-green-50 px-2.5 py-0.5 text-xs text-green-700 dark:border-green-500/30 dark:bg-green-950/60 dark:text-green-300">
              <ShieldCheck size={12} />
              {tr('已绑定发布版本', 'Pinned to a release')}
            </span>
          )}
        </div>

        {!loaded ? (
          <div className="mt-4 rounded-lg border border-dashed border-zinc-200 px-4 py-5 text-center text-xs text-zinc-400 dark:border-zinc-800 dark:text-zinc-500">
            {tr('正在读取版本信息…', 'Loading version info…')}
          </div>
        ) : release ? (
          <>
            {/* The commit as the hero: large monospace hash, linked to GitHub */}
            <div className="mt-4 flex items-baseline gap-2.5">
              <a
                href={release.commit_url || `${GITHUB_URL}/commit/${release.backend_commit}`}
                target="_blank"
                rel="noreferrer"
                className="font-mono text-xl font-semibold text-zinc-900 hover:underline dark:text-zinc-100"
              >
                {short(release.backend_commit)}
              </a>
              {release.commit_url && (
                <a
                  href={release.commit_url}
                  target="_blank"
                  rel="noreferrer"
                  aria-label={tr('在 GitHub 查看此提交', 'View this commit on GitHub')}
                  className="inline-flex items-center text-indigo-600 hover:underline dark:text-indigo-300"
                >
                  <ExternalLink size={13} />
                </a>
              )}
              <span className="min-w-0 truncate text-xs text-zinc-500">
                {tr(
                  `发布于 ${release.release_date}`,
                  `released ${release.release_date}`,
                )}
              </span>
            </div>

            <dl className="mt-4 grid grid-cols-2 gap-x-6 gap-y-3 text-[13px] sm:grid-cols-3">
              <Meta label={tr('版本', 'Version')}>
                <span className="font-mono text-zinc-800 dark:text-zinc-200">
                  {release.release_tag || release.version}
                </span>
              </Meta>
              <Meta label={tr('构建标签', 'Build tag')}>
                <span className="font-mono text-zinc-800 dark:text-zinc-200">
                  {managerVersion || '—'}
                </span>
              </Meta>
              <Meta label={tr('提交哈希', 'Commit')}>
                <span className="font-mono text-zinc-800 dark:text-zinc-200">
                  {short(release.backend_commit)}
                </span>
              </Meta>
              <Meta label={tr('发布日期', 'Release date')}>
                <span className="font-mono text-zinc-800 dark:text-zinc-200">
                  {release.release_date || '—'}
                </span>
              </Meta>
              <Meta label={tr('发布分支头', 'Branch head at signing')}>
                <span className="font-mono text-zinc-800 dark:text-zinc-200">
                  {short(release.release_branch_head_at_signing) || '—'}
                </span>
              </Meta>
              <Meta label={tr('Git 标签', 'Git tag')}>
                {release.release_tag ? (
                  <a
                    href={release.tag_url || `${GITHUB_URL}/releases/tag/${release.release_tag}`}
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex items-center gap-1 rounded-md bg-indigo-50 px-2 py-0.5 font-mono text-xs text-indigo-600 hover:underline dark:bg-indigo-950/60 dark:text-indigo-300"
                  >
                    <Tag size={11} />
                    {release.release_tag}
                  </a>
                ) : (
                  <span className="text-zinc-400">{tr('无标签', 'untagged')}</span>
                )}
              </Meta>
            </dl>
          </>
        ) : info === null ? (
          /* Fetch failed: do not claim a dev build — say the info could not be read. */
          <div className="mt-4 rounded-lg border border-dashed border-zinc-200 px-4 py-5 text-center text-xs text-zinc-500 dark:border-zinc-800 dark:text-zinc-400">
            {tr('无法读取版本信息（/v1/about 请求失败）', 'Could not read version info (/v1/about failed)')}
          </div>
        ) : (
          /* No release record: a dev build. Say so instead of guessing. */
          <div className="mt-4 rounded-lg border border-dashed border-zinc-200 px-4 py-5 text-center dark:border-zinc-800">
            <p className="text-sm text-zinc-600 dark:text-zinc-300">
              {tr('开发构建', 'Development build')}
            </p>
            <p className="mt-1 text-xs text-zinc-500">
              {tr(
                '当前进程没有绑定发布记录。构建标签 ',
                'This process carries no release record. Build tag ',
              )}
              <span className="font-mono">{managerVersion || 'dev'}</span>
              {tr(
                '，发布元数据由 RELEASE_VERSION.json 在构建时嵌入。',
                '; release metadata is embedded at build time from RELEASE_VERSION.json.',
              )}
            </p>
          </div>
        )}

        <button
          type="button"
          onClick={copySummary}
          className="mt-4 inline-flex items-center gap-1.5 rounded-md border border-zinc-200 px-2.5 py-1 text-xs text-zinc-500 hover:border-zinc-300 hover:text-zinc-700 dark:border-zinc-800 dark:text-zinc-400 dark:hover:border-zinc-700 dark:hover:text-zinc-200"
        >
          <Copy size={12} />
          {copied
            ? tr('已复制', 'Copied')
            : tr('复制版本信息（版本 · 提交 · 发布日期）', 'Copy version info')}
        </button>
      </div>

      {/* Card 2: build composition — the ecosystem versions in this release */}
      {release && (
        <div className="rounded-xl border border-zinc-200 bg-white p-6 dark:border-zinc-800/60 dark:bg-zinc-900/40">
          <h3 className="flex items-center gap-2 text-[13px] font-semibold text-zinc-900 dark:text-zinc-100">
            <Layers size={14} /> {tr('构建构成', 'Build composition')}
          </h3>
          <p className="mt-1 text-xs text-zinc-500">
            {tr(
              '本次发布内嵌的各组件版本',
              'Component versions bound into this release',
            )}
          </p>
          <dl className="mt-3 divide-y divide-zinc-100 text-sm dark:divide-zinc-800/60">
            <Row icon={<Boxes size={14} />} label={tr('Manager 后端', 'Manager backend')}>
              <span className="font-mono text-zinc-800 dark:text-zinc-200">
                {short(release.backend_commit)}
              </span>
            </Row>
            <Row icon={<GitCommitHorizontal size={14} />} label={tr('Web 前端', 'Web frontend')}>
              <a
                href={`${GITHUB_URL}/commit/${release.web_hash}`}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 rounded-md bg-zinc-100 px-2 py-0.5 font-mono text-xs text-zinc-700 hover:underline dark:bg-zinc-800 dark:text-zinc-200"
              >
                {short(release.web_hash)} <ExternalLink size={10} />
              </a>
              <span className="ml-1 text-[11px] text-zinc-400">
                {release.web_hash_kind || 'git-tree'}
              </span>
            </Row>
            <Row icon={<Github size={14} />} label={tr('Teamharness 插件', 'Teamharness plugin')}>
              <span className="font-mono text-zinc-800 dark:text-zinc-200">
                {release.teamharness_version}
              </span>
              <span className="ml-1 font-mono text-xs text-zinc-400">
                · {short(release.teamharness_source_tree)}
              </span>
            </Row>
            <Row icon={<Scale size={14} />} label={tr('许可证', 'License')}>
              <a
                href={LICENSE_URL}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-indigo-600 hover:underline dark:text-indigo-300"
              >
                Apache-2.0 <ExternalLink size={11} />
              </a>
            </Row>
          </dl>
        </div>
      )}

      <p className="px-1 text-xs leading-relaxed text-zinc-500">
        {tr(
          '云端 AI 智能体 + 边缘隧道的一体化运维平台。哈希与标签可点击跳转 GitHub；版本与升级命令见「设置 → 升级」。',
          'A unified AIOps platform: a cloud AI agent + an edge tunnel. Hashes and tags link to GitHub; for upgrade commands see Settings → Upgrade.',
        )}
      </p>
    </div>
  );
}

function Meta({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <dt className="text-[11.5px] text-zinc-500">{label}</dt>
      <dd className="mt-0.5">{children}</dd>
    </div>
  );
}

function Row({ icon, label, children }: { icon: React.ReactNode; label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-4 py-2.5">
      <span className="flex items-center gap-2 text-zinc-500">
        {icon} {label}
      </span>
      <span className="min-w-0 text-right">{children}</span>
    </div>
  );
}
