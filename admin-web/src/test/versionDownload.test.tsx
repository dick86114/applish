import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import { VersionList } from '../components/VersionList';
import {
  createSampleAdmin,
  FakeXMLHttpRequest,
  makeRelease,
  type FakeAdminServer,
} from './fakeAdmin';

let server: FakeAdminServer;

beforeEach(() => {
  server = createSampleAdmin();
  vi.stubGlobal('fetch', server.fetch);
  FakeXMLHttpRequest.server = server;
  FakeXMLHttpRequest.instances = [];
  FakeXMLHttpRequest.gate = null;
  vi.stubGlobal('XMLHttpRequest', FakeXMLHttpRequest);
});

type User = ReturnType<typeof userEvent.setup>;

async function loginAs(user: User): Promise<void> {
  render(<App />);
  const input = await screen.findByLabelText('管理口令');
  await user.type(input, server.token);
  await user.click(screen.getByRole('button', { name: '登录' }));
  await screen.findByRole('tab', { name: /^macOS/ });
}

async function openMenu(user: User, rowLabel: string): Promise<HTMLElement> {
  await user.click(screen.getByRole('button', { name: `更多操作 ${rowLabel}` }));
  return screen.findByRole('menu');
}

async function closeMenu(user: User): Promise<void> {
  await user.keyboard('{Escape}');
  await waitFor(() => expect(screen.queryByRole('menu')).toBeNull());
}

describe('version row download actions', () => {
  it('shows a direct download link for a single asset in the row actions', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    const macLink = screen.getByRole('link', {
      name: '下载安装包 v6.5.8（macOS · stable）',
    });
    expect(macLink).toHaveAttribute(
      'href',
      '/files/mytoken/mac/stable/6.5.8/mytoken-6.5.8-arm64.dmg',
    );
    expect(macLink).toHaveAttribute('download', 'mytoken-6.5.8-arm64.dmg');
    expect(macLink).toHaveAttribute('referrerpolicy', 'no-referrer');
    expect(macLink).toHaveTextContent('下载安装包');
    expect(macLink.getAttribute('aria-label')).toContain('6.5.8');
    expect(macLink.closest('.v-actions')).not.toBeNull();
    expect(macLink.closest('.filters')).toBeNull();
    expect(macLink.tagName).toBe('A');

    // The Android row lives in its own hidden platform tab panel until the
    // tab is selected; assert both its hidden DOM presence and visible state.
    const androidTab = screen.getByRole('tab', { name: /^Android/ });
    const androidPanel = document.getElementById(
      androidTab.getAttribute('aria-controls') as string,
    ) as HTMLElement;
    expect(
      within(androidPanel).getByRole('link', {
        name: '下载安装包 v6.5.8（Android · stable）',
        hidden: true,
      }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole('link', { name: '下载安装包 v6.5.8（Android · stable）' }),
    ).toBeNull();
    await user.click(androidTab);
    const androidLink = screen.getByRole('link', {
      name: '下载安装包 v6.5.8（Android · stable）',
    });
    expect(androidLink).toHaveAttribute(
      'href',
      '/files/mytoken/android/stable/6.5.8/mytoken-6.5.8-android.apk',
    );
    expect(androidLink).toHaveAttribute('download', 'mytoken-6.5.8-android.apk');

    const filters = document.querySelector('.filters');
    expect(filters).not.toBeNull();
    expect(within(filters as HTMLElement).queryByRole('link')).toBeNull();
    expect(within(filters as HTMLElement).queryByText('下载安装包')).toBeNull();
  });

  it('falls back to the encoded /files path when asset.url is missing', async () => {
    const product = server.products.get('mytoken')!;
    product.releases[0].assets[0].url = '';
    const user = userEvent.setup();
    await loginAs(user);

    const link = screen.getByRole('link', { name: '下载安装包 v6.5.8（macOS · stable）' });
    expect(link).toHaveAttribute('href', '/files/mytoken/mac/stable/6.5.8/mytoken-6.5.8-arm64.dmg');
    expect(link).toHaveAttribute('download', 'mytoken-6.5.8-arm64.dmg');
  });

  it('does not render a download link for an unsafe asset url', async () => {
    const product = server.products.get('mytoken')!;
    product.releases[0].assets[0].url = 'javascript:alert(1)';
    const user = userEvent.setup();
    await loginAs(user);

    expect(
      screen.queryByRole('link', { name: '下载安装包 v6.5.8（macOS · stable）' }),
    ).toBeNull();
    // Other releases still render their own links.
    expect(
      screen.getByRole('link', { name: '下载安装包 v6.5.6（macOS · stable）' }),
    ).toBeInTheDocument();
  });

  it('encodes every fallback path segment and the landing page product id', async () => {
    const release = makeRelease({
      product: 'other',
      platform: 'mac',
      channel: 'stable',
      version: '1.0.0',
      isLatest: true,
      assets: [
        {
          arch: 'arm64',
          filename: 'My App.dmg',
          url: '',
          sha256: 'a'.repeat(64),
          size: 1_000_000,
          displayName: 'macOS · Apple Silicon (arm64)',
        },
      ],
    });
    const user = userEvent.setup();
    render(
      <VersionList
        productId="My Token/α"
        releases={[release]}
        selectedKey={null}
        activePlatform="mac"
        onPlatformChange={vi.fn()}
        onSelect={vi.fn()}
        onEdit={vi.fn()}
        onRequestSetCurrent={vi.fn()}
        onOpenUpload={vi.fn()}
      />,
    );

    const download = screen.getByRole('link', {
      name: '下载安装包 v1.0.0（macOS · stable）',
    });
    expect(download).toHaveAttribute(
      'href',
      '/files/My%20Token%2F%CE%B1/mac/stable/1.0.0/My%20App.dmg',
    );
    const menu = await openMenu(user, 'v1.0.0（macOS · stable）');
    const landing = within(menu).getByRole('menuitem', {
      name: '查看下载页 v1.0.0（macOS · stable）',
    });
    expect(landing).toHaveAttribute('href', '/p/My%20Token%2F%CE%B1/#macos');
    expect(landing).toHaveAttribute('target', '_blank');
    expect(landing).toHaveAttribute('rel', 'noopener noreferrer');
  });

  it('expands multiple assets inline with aria state, file details and keyboard support', async () => {
    const product = server.products.get('mytoken')!;
    const latestMac = product.releases[0];
    latestMac.assets = [
      {
        arch: 'arm64',
        filename: 'MyToken-6.5.8-arm64.dmg',
        url: '/files/mytoken/mac/6.5.8/MyToken-6.5.8-arm64.dmg',
        sha256: 'a'.repeat(64),
        size: 8_600_000,
        displayName: 'macOS · Apple Silicon (arm64)',
      },
      {
        arch: 'x86_64',
        filename: 'MyToken-6.5.8-x86_64.zip',
        url: 'https://cdn.example.com/files/mytoken/mac/6.5.8/MyToken-6.5.8-x86_64.zip',
        sha256: 'b'.repeat(64),
        size: 9_200_000,
        displayName: 'macOS · Intel (x86_64)',
      },
    ];
    const user = userEvent.setup();
    await loginAs(user);

    expect(
      screen.queryByRole('link', { name: '下载安装包 v6.5.8（macOS · stable）' }),
    ).toBeNull();
    const toggle = screen.getByRole('button', {
      name: '下载安装包 (2) v6.5.8（macOS · stable）',
    });
    expect(toggle).toHaveTextContent('下载安装包 (2)');
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    const panelId = toggle.getAttribute('aria-controls');
    expect(panelId).toBeTruthy();
    const panel = document.getElementById(panelId as string);
    expect(panel).not.toBeNull();
    expect(panel).toHaveAttribute('hidden');
    expect(within(panel as HTMLElement).queryByRole('link')).toBeNull();

    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(panel).not.toHaveAttribute('hidden');
    expect(within(panel as HTMLElement).getByText('macOS · Apple Silicon (arm64)')).toBeInTheDocument();
    expect(within(panel as HTMLElement).getByText('macOS · Intel (x86_64)')).toBeInTheDocument();
    expect(within(panel as HTMLElement).getByText('MyToken-6.5.8-arm64.dmg')).toBeInTheDocument();
    expect(within(panel as HTMLElement).getByText('MyToken-6.5.8-x86_64.zip')).toBeInTheDocument();
    expect(within(panel as HTMLElement).getByText('8.2 MB')).toBeInTheDocument();
    expect(within(panel as HTMLElement).getByText('8.8 MB')).toBeInTheDocument();

    const links = within(panel as HTMLElement).getAllByRole('link');
    expect(links).toHaveLength(2);
    expect(links[0]).toHaveAttribute('href', '/files/mytoken/mac/6.5.8/MyToken-6.5.8-arm64.dmg');
    expect(links[0]).toHaveAttribute('download', 'MyToken-6.5.8-arm64.dmg');
    expect(links[0]).toHaveAttribute('referrerpolicy', 'no-referrer');
    expect(links[0]).toHaveAccessibleName(
      '下载 MyToken-6.5.8-arm64.dmg（v6.5.8 · macOS · stable）',
    );
    expect(links[1]).toHaveAttribute(
      'href',
      'https://cdn.example.com/files/mytoken/mac/6.5.8/MyToken-6.5.8-x86_64.zip',
    );
    expect(links[1]).toHaveAttribute('download', 'MyToken-6.5.8-x86_64.zip');
    expect(links[1]).toHaveAttribute('referrerpolicy', 'no-referrer');

    // Keyboard: Enter expands, Space collapses again.
    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(panel).toHaveAttribute('hidden');
    expect(within(panel as HTMLElement).queryByRole('link')).toBeNull();

    toggle.focus();
    await user.keyboard('{Enter}');
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(panel).not.toHaveAttribute('hidden');
    await user.keyboard(' ');
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(panel).toHaveAttribute('hidden');
    expect(within(panel as HTMLElement).queryByRole('link')).toBeNull();
  });

  it('shows the landing page link only for the current stable release', async () => {
    const product = server.products.get('mytoken')!;
    product.releases.push(
      makeRelease({
        platform: 'android',
        channel: 'preview',
        version: '7.0.0-preview.1',
        versionCode: 7000,
        isLatest: true,
        releasePageURL: 'https://example.com/releases/preview',
      }),
    );
    const user = userEvent.setup();
    await loginAs(user);

    let menu = await openMenu(user, 'v6.5.8（macOS · stable）');
    const macLanding = within(menu).getByRole('menuitem', {
      name: '查看下载页 v6.5.8（macOS · stable）',
    });
    expect(macLanding).toHaveAttribute('href', '/p/mytoken/#macos');
    expect(macLanding).toHaveAttribute('target', '_blank');
    expect(macLanding).toHaveAttribute('rel', 'noopener noreferrer');
    expect(macLanding).toHaveTextContent('查看下载页');
    await closeMenu(user);

    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    menu = await openMenu(user, 'v6.5.8（Android · stable）');
    const androidLanding = within(menu).getByRole('menuitem', {
      name: '查看下载页 v6.5.8（Android · stable）',
    });
    expect(androidLanding).toHaveAttribute('href', '/p/mytoken/#android');
    await closeMenu(user);

    for (const rowLabel of [
      'v6.5.7（Android · stable）',
      'v6.4.7-preview.1（Android · beta）',
      'v7.0.0-preview.1（Android · preview）',
    ]) {
      menu = await openMenu(user, rowLabel);
      expect(within(menu).queryByRole('menuitem', { name: /查看下载页/ })).toBeNull();
      await closeMenu(user);
    }

    await user.click(screen.getByRole('tab', { name: /^macOS/ }));
    menu = await openMenu(user, 'v6.5.6（macOS · stable）');
    expect(within(menu).queryByRole('menuitem', { name: /查看下载页/ })).toBeNull();
    await closeMenu(user);
  });

  it('shows release notes for any channel when releasePageURL is a valid http(s) url', async () => {
    const product = server.products.get('mytoken')!;
    product.releases[1].releasePageURL = 'javascript:alert(1)';
    const beta = product.releases.find(
      (release) => release.channel === 'beta' && release.version === '6.4.7-preview.1',
    )!;
    beta.releasePageURL = 'https://example.com/releases/beta';
    product.releases.push(
      makeRelease({
        platform: 'android',
        channel: 'preview',
        version: '7.0.0-preview.1',
        versionCode: 7000,
        isLatest: true,
        releasePageURL: 'https://example.com/releases/preview',
      }),
    );
    const user = userEvent.setup();
    await loginAs(user);

    let menu = await openMenu(user, 'v6.5.8（macOS · stable）');
    const stableNotes = within(menu).getByRole('menuitem', {
      name: '发布说明 v6.5.8（macOS · stable）',
    });
    expect(stableNotes).toHaveAttribute(
      'href',
      'https://github.com/dick86114/MyToken/releases/tag/v6.5.8',
    );
    expect(stableNotes).toHaveAttribute('target', '_blank');
    expect(stableNotes).toHaveAttribute('rel', 'noopener noreferrer');
    expect(stableNotes).toHaveTextContent('发布说明');
    await closeMenu(user);

    // Unsafe / missing releasePageURL renders no notes link.
    for (const rowLabel of ['v6.5.6（macOS · stable）', 'v6.5.5（macOS · stable）']) {
      menu = await openMenu(user, rowLabel);
      expect(within(menu).queryByRole('menuitem', { name: /发布说明/ })).toBeNull();
      await closeMenu(user);
    }

    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    menu = await openMenu(user, 'v6.4.7-preview.1（Android · beta）');
    const betaNotes = within(menu).getByRole('menuitem', {
      name: '发布说明 v6.4.7-preview.1（Android · beta）',
    });
    expect(betaNotes).toHaveAttribute('href', 'https://example.com/releases/beta');
    expect(betaNotes).toHaveAttribute('target', '_blank');
    expect(betaNotes).toHaveAttribute('rel', 'noopener noreferrer');
    await closeMenu(user);

    menu = await openMenu(user, 'v7.0.0-preview.1（Android · preview）');
    const previewNotes = within(menu).getByRole('menuitem', {
      name: '发布说明 v7.0.0-preview.1（Android · preview）',
    });
    expect(previewNotes).toHaveAttribute('href', 'https://example.com/releases/preview');
  });
});
