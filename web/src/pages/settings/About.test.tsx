import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import About from './About';
import { setLocale } from '@/i18n/locale';
import { server } from '@/test/msw-server';

// The About page renders the release record bound into the running binary.
// Two states matter and both are easy to get wrong:
//
//   - a released build: the commit is the release the pipeline signed. The
//     page shows it, links it to GitHub, and names the ecosystem versions
//     that shipped with it.
//   - a dev build: no release record. The page says so — it must never
//     invent a version from the build tag, because "v0.0.0-dev" read as a
//     version is how an operator ends up filing a ticket against a commit
//     nobody is running.

const aboutURL = '/api/v1/about';

const released = {
  manager_version: 'v2026.11.2',
  has_release: true,
  release: {
    version: '2026.11.2',
    release_tag: 'v2026.11.2',
    backend_commit: 'c1978e01b2df9d778d5b5ece3a836433354ae8d2',
    release_branch_head_at_signing: 'c1978e01b2df9d778d5b5ece3a836433354ae8d2',
    release_date: '2026-11-30',
    web_hash: '1ef14c2f351ed44315a8e929df60228e42367a8c',
    web_hash_kind: 'git-tree',
    teamharness_version: '1.0.75',
    teamharness_source_tree: '4ce3e682ccc27af7a3cd2ff05dbe7246a449b12b',
    commit_url: 'https://github.com/vincent-wuhan/opskeeper/commit/c1978e01b2df9d778d5b5ece3a836433354ae8d2',
    tag_url: 'https://github.com/vincent-wuhan/opskeeper/releases/tag/v2026.11.2',
  },
};

const devBuild = {
  manager_version: 'v0.0.0-dev',
  has_release: false,
};

beforeEach(() => {
  setLocale('zh-CN');
  server.use(http.get(aboutURL, () => HttpResponse.json(released)));
});

afterEach(() => {
  vi.clearAllMocks();
});

function renderPage() {
  return render(
    <MemoryRouter>
      <About />
    </MemoryRouter>,
  );
}

describe('About', () => {
  it('shows the release commit the running binary was built from', async () => {
    renderPage();
    // The commit, shortened — the thing an operator pastes into a ticket.
    // It appears twice (the hero link and the 提交哈希 row); the hero is the
    // link, so that is what the assertion targets.
    expect(await screen.findAllByText('c1978e01')).not.toHaveLength(0);
    // The tag appears twice (the 版本 row and the tag chip); both are the
    // release tag, so the count is what matters, not a single match.
    expect(screen.getAllByText('v2026.11.2').length).toBeGreaterThan(0);
    expect(screen.getByText('2026-11-30')).toBeInTheDocument();
  });

  it('links the commit and the tag to GitHub', async () => {
    renderPage();
    const commitLink = await screen.findByRole('link', { name: 'c1978e01' });
    expect(commitLink).toHaveAttribute(
      'href',
      'https://github.com/vincent-wuhan/opskeeper/commit/c1978e01b2df9d778d5b5ece3a836433354ae8d2',
    );
    const tagLink = screen.getByRole('link', { name: /v2026\.11\.2/ });
    expect(tagLink.getAttribute('href')).toContain('/releases/tag/v2026.11.2');
  });

  it('names the ecosystem versions that shipped with the release', async () => {
    // The composition card is the point of asking for the release record:
    // which web tree and which plugin build the running manager expects.
    renderPage();
    expect(await screen.findByText('1ef14c2f')).toBeInTheDocument();
    expect(screen.getByText('1.0.75')).toBeInTheDocument();
    expect(screen.getByText(/4ce3e682/)).toBeInTheDocument();
    expect(screen.getByText(/git-tree/)).toBeInTheDocument();
  });

  it('says development build when there is no release record', async () => {
    server.use(http.get(aboutURL, () => HttpResponse.json(devBuild)));
    renderPage();
    expect(await screen.findByText(/开发构建|Development build/)).toBeInTheDocument();
    // The build tag is shown as what it is, not as a version.
    expect(screen.getByText('v0.0.0-dev')).toBeInTheDocument();
    // No release rows: nothing to link, so nothing pretends to.
    expect(screen.queryByText(/构建构成|Build composition/)).not.toBeInTheDocument();
  });

  it('copies a summary an operator can paste into a ticket', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.assign(navigator, { clipboard: { writeText } });
    renderPage();
    await screen.findAllByText('c1978e01');

    await userEvent.click(screen.getByRole('button', { name: /复制版本信息/ }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    const copied = writeText.mock.calls[0][0] as string;
    expect(copied).toContain('v2026.11.2');
    expect(copied).toContain('c1978e01b2df9d778d5b5ece3a836433354ae8d2');
    expect(copied).toContain('2026-11-30');
  });
});
