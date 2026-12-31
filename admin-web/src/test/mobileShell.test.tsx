import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import {
  createSampleAdmin,
  FakeXMLHttpRequest,
  fakeSha,
  makeRelease,
  type FakeAdminServer,
} from './fakeAdmin';

let server: FakeAdminServer;
let writeText: ReturnType<typeof vi.fn>;
const INITIAL_VIEWPORT_WIDTH = window.innerWidth;

function setViewportWidth(width: number): void {
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    writable: true,
    value: width,
  });
  act(() => {
    window.dispatchEvent(new Event('resize'));
  });
}

beforeEach(() => {
  server = createSampleAdmin();
  vi.stubGlobal('fetch', server.fetch);
  FakeXMLHttpRequest.server = server;
  FakeXMLHttpRequest.instances = [];
  FakeXMLHttpRequest.gate = null;
  vi.stubGlobal('XMLHttpRequest', FakeXMLHttpRequest);
  writeText = vi.fn(async () => undefined);
  Object.defineProperty(navigator, 'clipboard', {
    value: { writeText },
    configurable: true,
  });
  setViewportWidth(390);
});

afterEach(() => {
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    writable: true,
    value: INITIAL_VIEWPORT_WIDTH,
  });
});

type User = ReturnType<typeof userEvent.setup>;

function setupUser(): User {
  const user = userEvent.setup();
  Object.defineProperty(navigator, 'clipboard', {
    value: { writeText },
    configurable: true,
  });
  return user;
}

async function loginAs(user: User): Promise<void> {
  render(<App />);
  const input = await screen.findByLabelText('管理口令');
  await user.type(input, server.token);
  await user.click(screen.getByRole('button', { name: '登录' }));
  await screen.findByRole('navigation', { name: '主导航' });
  await screen.findByRole('tab', { name: /^macOS/ });
}

function getTabbar(): HTMLElement {
  return screen.getByRole('navigation', { name: '主导航' });
}

describe('mobile shell (<=768px)', () => {
  it('renders appbar and bottom tabs instead of the sidebar and desktop titlebar', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    expect(screen.queryByRole('complementary', { name: '后台导航' })).toBeNull();
    expect(document.querySelector('.titlebar')).toBeNull();
    expect(document.querySelector('.side')).toBeNull();
    expect(document.querySelector('.admin-window')).toHaveClass('admin-mobile');

    const appbar = document.querySelector('.m-appbar') as HTMLElement;
    expect(appbar).not.toBeNull();
    const productButton = within(appbar).getByRole('button', { name: /MyToken/ });
    expect(productButton).toHaveAttribute('aria-haspopup', 'dialog');
    expect(within(appbar).getByRole('button', { name: '编辑产品信息' })).toHaveAttribute(
      'title',
      '编辑产品信息',
    );
    expect(within(appbar).getByRole('button', { name: '搜索版本' })).toHaveAttribute(
      'aria-expanded',
      'false',
    );
    expect(within(appbar).getByRole('button', { name: '更多' })).toBeInTheDocument();
    expect(within(appbar).queryByRole('button', { name: '刷新数据' })).toBeNull();

    const tabbar = getTabbar();
    const tabs = within(tabbar).getAllByRole('button');
    expect(tabs.map((tab) => tab.textContent)).toEqual(['版本', '统计', '存储']);
    expect(within(tabbar).getByRole('button', { name: '版本' })).toHaveAttribute(
      'aria-current',
      'page',
    );
    expect(within(tabbar).getByRole('button', { name: '统计' })).not.toHaveAttribute(
      'aria-current',
    );
    expect(within(tabbar).getByRole('button', { name: '存储' })).not.toHaveAttribute(
      'aria-current',
    );

    expect(screen.getByRole('heading', { name: '版本' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '上传新安装包' })).toHaveClass('upload-btn');
    expect(screen.getByRole('tablist', { name: '平台' })).toBeInTheDocument();
    expect(document.querySelector('.platform-tabs')).toHaveClass('platform-tabs-mobile');
  });

  it('switches bottom tabs to analytics and storage, wires the analytics refresh icon, and keeps dialogs usable', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(within(getTabbar()).getByRole('button', { name: '统计' }));
    expect(await screen.findByRole('heading', { name: '数据统计' })).toBeInTheDocument();
    expect(within(getTabbar()).getByRole('button', { name: '统计' })).toHaveAttribute(
      'aria-current',
      'page',
    );
    expect(within(getTabbar()).getByRole('button', { name: '版本' })).not.toHaveAttribute(
      'aria-current',
    );
    const appbar = document.querySelector('.m-appbar') as HTMLElement;
    const refreshButton = within(appbar).getByRole('button', { name: '刷新数据' });
    expect(within(appbar).queryByRole('button', { name: '搜索版本' })).toBeNull();
    const analyticsBefore = server.calls.filter((call) =>
      call.path.includes('/analytics'),
    ).length;
    await user.click(refreshButton);
    await waitFor(() =>
      expect(
        server.calls.filter((call) => call.path.includes('/analytics')).length,
      ).toBeGreaterThan(analyticsBefore),
    );

    await user.click(within(getTabbar()).getByRole('button', { name: '存储' }));
    expect(await screen.findByRole('heading', { name: '存储与清理' })).toBeInTheDocument();
    await screen.findByRole('heading', { name: '版本存储' });
    expect(within(getTabbar()).getByRole('button', { name: '存储' })).toHaveAttribute(
      'aria-current',
      'page',
    );
    await user.click(screen.getByRole('button', { name: '删除 v6.5.5（macOS）' }));
    const dialog = await screen.findByRole('dialog', { name: '删除版本' });
    expect(dialog).toHaveClass('dialog');
    expect(dialog.parentElement).toHaveClass('overlay', 'overlay-center');
    await user.click(within(dialog).getByRole('button', { name: '取消' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '删除版本' })).toBeNull());

    await user.click(within(getTabbar()).getByRole('button', { name: '版本' }));
    expect(await screen.findByRole('tab', { name: /^macOS/ })).toBeInTheDocument();
  });

  it('toggles search from the appbar, clears it on navigation, and collapses with Esc', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    const appbar = document.querySelector('.m-appbar') as HTMLElement;
    const searchButton = within(appbar).getByRole('button', { name: '搜索版本' });
    expect(searchButton).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByLabelText('搜索版本或文件名')).toBeNull();
    await user.click(searchButton);
    const input = await screen.findByLabelText('搜索版本或文件名');
    expect(input).toHaveFocus();
    expect(searchButton).toHaveAttribute('aria-expanded', 'true');
    expect(searchButton).toHaveAttribute('aria-label', '关闭搜索');
    // The mobile list does not duplicate the desktop toggle button.
    expect(document.querySelector('[data-search-toggle]')).toBeNull();
    await user.type(input, '6.5.6');
    expect(screen.getByRole('button', { name: /^v6\.5\.6/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();

    // Tapping the same appbar button closes and clears the search.
    await user.click(searchButton);
    expect(screen.queryByLabelText('搜索版本或文件名')).toBeNull();
    expect(searchButton).toHaveAttribute('aria-expanded', 'false');
    expect(searchButton).toHaveAttribute('aria-label', '搜索版本');
    expect(searchButton).toHaveFocus();
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();

    // Switching tabs away from versions resets search state and query.
    await user.click(searchButton);
    await user.type(await screen.findByLabelText('搜索版本或文件名'), '6.5.6');
    expect(screen.queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();
    await user.click(within(getTabbar()).getByRole('button', { name: '统计' }));
    expect(await screen.findByRole('heading', { name: '数据统计' })).toBeInTheDocument();
    await user.click(within(getTabbar()).getByRole('button', { name: '版本' }));
    await screen.findByRole('tab', { name: /^macOS/ });
    const returnedAppbar = document.querySelector('.m-appbar') as HTMLElement;
    const returnedSearch = within(returnedAppbar).getByRole('button', { name: '搜索版本' });
    expect(returnedSearch).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByLabelText('搜索版本或文件名')).toBeNull();
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();

    // Reopening starts empty and focused, and Esc still collapses/clears.
    await user.click(returnedSearch);
    const reopened = await screen.findByLabelText('搜索版本或文件名');
    expect(reopened).toHaveValue('');
    expect(reopened).toHaveFocus();
    await user.type(reopened, '6.5.6');
    expect(screen.queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();
    await user.keyboard('{Escape}');
    expect(screen.queryByLabelText('搜索版本或文件名')).toBeNull();
    expect(returnedSearch).toHaveAttribute('aria-expanded', 'false');
    expect(returnedSearch).toHaveAttribute('aria-label', '搜索版本');
    expect(returnedSearch).toHaveFocus();
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();
  });

  it('opens the product and settings bottom sheet with products, theme, links, session and logout', async () => {
    server.products.set('demo', {
      product: 'demo',
      profile: {
        schemaVersion: 1,
        product: 'demo',
        name: 'Demo App',
        tagline: '',
        websiteURL: 'https://example.com/demo',
        releasesURL: 'https://example.com/demo/releases',
      },
      releases: [
        makeRelease({
          product: 'demo',
          platform: 'mac',
          channel: 'stable',
          version: '1.0.0',
          isLatest: true,
        }),
      ],
    });
    const user = setupUser();
    await loginAs(user);

    const appbar = document.querySelector('.m-appbar') as HTMLElement;
    const moreButton = within(appbar).getByRole('button', { name: '更多' });
    await user.click(moreButton);
    let sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    expect(sheet).toHaveClass('bottom-sheet');
    expect(sheet).toHaveAttribute('aria-modal', 'true');
    expect(sheet.parentElement).toHaveClass('overlay', 'overlay-bottom-sheet');

    // Product list with current product selected.
    const productGroup = within(sheet).getByRole('group', { name: '切换产品' });
    const current = within(productGroup).getByRole('button', { name: /MyToken/ });
    expect(current).toHaveAttribute('aria-pressed', 'true');
    expect(current).toHaveFocus();
    const other = within(productGroup).getByRole('button', { name: /Demo App/ });
    expect(other).toHaveAttribute('aria-pressed', 'false');
    expect(within(productGroup).getByRole('button', { name: /新增产品/ })).toBeInTheDocument();

    // Appearance section reuses the existing theme group.
    const theme = within(sheet).getByRole('group', { name: '界面外观' });
    await user.click(within(theme).getByRole('button', { name: '深色' }));
    expect(document.documentElement).toHaveAttribute('data-theme', 'dark');
    expect(window.localStorage.getItem('dist-admin-theme')).toBe('dark');
    await user.click(within(theme).getByRole('button', { name: '浅色' }));
    expect(document.documentElement).toHaveAttribute('data-theme', 'light');
    await user.click(within(theme).getByRole('button', { name: '跟随系统' }));
    expect(document.documentElement).not.toHaveAttribute('data-theme');

    // Links (only valid http(s) website/releases links).
    const publicLink = within(sheet).getByRole('link', { name: /打开公开页/ });
    expect(publicLink).toHaveAttribute('href', '/p/mytoken/');
    expect(publicLink).toHaveAttribute('target', '_blank');
    expect(publicLink).toHaveAttribute('rel', 'noopener noreferrer');
    const websiteLink = within(sheet).getByRole('link', { name: '官网与源码' });
    expect(websiteLink).toHaveAttribute('href', 'https://github.com/dick86114/MyToken');
    expect(websiteLink).toHaveAttribute('target', '_blank');
    expect(websiteLink).toHaveAttribute('rel', 'noopener noreferrer');
    const releasesLink = within(sheet).getByRole('link', { name: '发布页' });
    expect(releasesLink).toHaveAttribute('href', 'https://github.com/dick86114/MyToken/releases');

    // Session status + expiry + logout.
    expect(within(sheet).getByText('管理会话已连接')).toBeInTheDocument();
    expect(within(sheet).getByText('会话至 2026-12-25 08:00 UTC')).toBeInTheDocument();
    expect(within(sheet).getByRole('button', { name: '退出登录' })).toBeInTheDocument();

    // Esc closes and returns focus to the trigger.
    await user.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '产品与设置' })).toBeNull());
    expect(moreButton).toHaveFocus();

    // Reopen from the product switch button; backdrop click closes with focus restore.
    const productButton = within(appbar).getByRole('button', { name: /MyToken/ });
    await user.click(productButton);
    sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    fireEvent.mouseDown(sheet.parentElement as HTMLElement);
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '产品与设置' })).toBeNull());
    expect(productButton).toHaveFocus();

    // Focus trap keeps Tab inside the sheet.
    await user.click(moreButton);
    sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    const focusables = Array.from(
      sheet.querySelectorAll<HTMLElement>('a[href], button:not([disabled]), [tabindex]:not([tabindex="-1"])'),
    );
    const last = focusables[focusables.length - 1];
    last.focus();
    fireEvent.keyDown(document, { key: 'Tab' });
    expect(focusables[0]).toHaveFocus();
    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
    expect(last).toHaveFocus();

    // Switching product closes the sheet and updates the topbar + list.
    await user.click(within(sheet).getByRole('button', { name: /Demo App/ }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '产品与设置' })).toBeNull());
    expect(await screen.findByRole('button', { name: /Demo App/ })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^v1\.0\.0/ })).toBeInTheDocument();

    // Opening 新增产品… swaps to the full-screen create dialog.
    await user.click(
      within(document.querySelector('.m-appbar') as HTMLElement).getByRole('button', { name: '更多' }),
    );
    sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    await user.click(within(sheet).getByRole('button', { name: /新增产品/ }));
    const createDialog = await screen.findByRole('dialog', { name: '新增产品' });
    expect(createDialog).toBeInTheDocument();
    expect(screen.queryByRole('dialog', { name: '产品与设置' })).toBeNull();
    await user.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '新增产品' })).toBeNull());

    // Logout from the sheet.
    await user.click(
      within(document.querySelector('.m-appbar') as HTMLElement).getByRole('button', { name: '更多' }),
    );
    sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    await user.click(within(sheet).getByRole('button', { name: '退出登录' }));
    expect(await screen.findByLabelText('管理口令')).toBeInTheDocument();
    expect(server.authenticated).toBe(false);
  });

  it('focuses the active product option in the settings sheet when it is not the first option', async () => {
    server.products.set('demo', {
      product: 'demo',
      profile: {
        schemaVersion: 1,
        product: 'demo',
        name: 'Demo App',
        tagline: '',
        websiteURL: '',
        releasesURL: '',
      },
      releases: [
        makeRelease({
          product: 'demo',
          platform: 'mac',
          channel: 'stable',
          version: '1.0.0',
          isLatest: true,
        }),
      ],
    });
    const user = userEvent.setup();
    await loginAs(user);

    // Switch to the second product (Demo App) through the settings sheet.
    await user.click(
      within(document.querySelector('.m-appbar') as HTMLElement).getByRole('button', { name: '更多' }),
    );
    let sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    await user.click(within(sheet).getByRole('button', { name: /Demo App/ }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '产品与设置' })).toBeNull());
    await screen.findByRole('button', { name: /^v1\.0\.0/ });

    await user.click(
      within(document.querySelector('.m-appbar') as HTMLElement).getByRole('button', { name: '更多' }),
    );
    sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    const group = within(sheet).getByRole('group', { name: '切换产品' });
    const options = within(group)
      .getAllByRole('button')
      .filter((button) => button.classList.contains('m-product-option'));
    expect(options[0]).toHaveAccessibleName(/MyToken/);
    expect(options[0]).toHaveAttribute('aria-pressed', 'false');
    const active = within(group).getByRole('button', { name: /Demo App/ });
    expect(active).toHaveAttribute('aria-pressed', 'true');
    expect(active).not.toBe(options[0]);
    expect(active).toHaveFocus();
  });

  it('hides invalid website/releases links in the settings sheet', async () => {
    server.products.get('mytoken')!.profile.websiteURL = 'javascript:alert(1)';
    server.products.get('mytoken')!.profile.releasesURL = '';
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(within(document.querySelector('.m-appbar') as HTMLElement).getByRole('button', { name: '更多' }));
    const sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    expect(within(sheet).getByRole('link', { name: /打开公开页/ })).toBeInTheDocument();
    expect(within(sheet).queryByRole('link', { name: '官网与源码' })).toBeNull();
    expect(within(sheet).queryByRole('link', { name: '发布页' })).toBeNull();
  });

  it('opens the existing ProductModal full-screen from the pencil button', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    const appbar = document.querySelector('.m-appbar') as HTMLElement;
    const pencil = within(appbar).getByRole('button', { name: '编辑产品信息' });
    await user.click(pencil);
    const dialog = await screen.findByRole('dialog', { name: '编辑产品信息' });
    expect(dialog).toHaveClass('dialog');
    expect(dialog.parentElement).toHaveClass('overlay', 'overlay-center');
    expect(dialog.parentElement).not.toHaveClass('overlay-bottom-sheet');
    expect(within(dialog).getByRole('button', { name: '关闭编辑产品信息窗口' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: '取消' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: '保存' })).toBeInTheDocument();
    expect(within(dialog).getByRole('heading', { name: '编辑产品信息' })).toBeInTheDocument();
    // The form body scrolls between the full-screen header and footer.
    expect(dialog.querySelector('.dialog-body')).not.toBeNull();
    expect(dialog.querySelector('.dialog-foot')).not.toBeNull();

    await user.click(within(dialog).getByRole('button', { name: '取消' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑产品信息' })).toBeNull());
    expect(pencil).toHaveFocus();
  });
});

describe('mobile release detail page', () => {
  it('drills into a full-screen detail page, hides the tabbar, validates and saves, then returns focus to the row', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    const row = screen.getByRole('button', { name: /^v6\.5\.8/ });
    await user.click(row);

    const detail = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    expect(detail).toHaveClass('inspector-fullscreen');
    expect(detail).toHaveAttribute('aria-modal', 'true');
    expect(detail).not.toHaveClass('inspector-drawer');
    expect(screen.queryByRole('navigation', { name: '主导航' })).toBeNull();
    expect(document.querySelector('.m-appbar')).toBeNull();
    expect(document.querySelector('.shell')).toHaveAttribute('hidden');
    expect(within(detail).getByRole('heading', { name: 'v6.5.8' })).toBeInTheDocument();
    expect(within(detail).getByText('当前 latest')).toBeInTheDocument();
    expect(within(detail).getByText('stable', { selector: '.badge' })).toBeInTheDocument();
    expect(within(detail).getByRole('button', { name: '返回版本列表' })).toHaveAttribute(
      'title',
      '返回版本列表',
    );
    expect(detail.querySelector('.insp-mobile-title')).toHaveFocus();

    // Same inspector form feature set.
    expect(within(detail).getByLabelText('更新日志')).toBeInTheDocument();
    expect(within(detail).getByRole('checkbox', { name: /强制更新/ })).toBeInTheDocument();
    expect(within(detail).getByText('版本约束与链接')).toBeInTheDocument();
    expect(within(detail).getByLabelText('安装包显示名')).toBeInTheDocument();
    expect(within(detail).getByLabelText('文件名')).toBeInTheDocument();
    expect(within(detail).getByRole('button', { name: '复制 SHA-256' })).toBeInTheDocument();
    const save = within(detail).getByRole('button', { name: '保存更改' });
    expect(save).toBeDisabled();
    const rollback = within(detail).getByRole('button', { name: '回滚' });
    expect(rollback).toHaveAttribute('title', '回滚到上一个版本…');
    expect(within(detail).getByRole('status')).toHaveTextContent('');

    // Validation keeps the same strict minSupportedVersion < current rule.
    const notes = within(detail).getByLabelText('更新日志');
    await user.clear(notes);
    await user.type(notes, '移动端更新日志');
    expect(within(detail).getByText('有未保存的更改')).toBeInTheDocument();
    expect(save).toBeEnabled();
    const constraints = within(detail)
      .getByText('版本约束与链接')
      .closest('details') as HTMLDetailsElement;
    await user.click(within(constraints).getByText('版本约束与链接'));
    const minVersion = within(detail).getByLabelText('最低支持版本');
    await user.type(minVersion, '9.0.0');
    await user.click(save);
    expect(
      await within(detail).findByText('最低支持版本必须低于当前版本。'),
    ).toBeInTheDocument();
    expect(server.calls.some((call) => call.method === 'PATCH')).toBe(false);

    await user.clear(minVersion);
    await user.type(minVersion, '6.4.0');
    await user.click(save);
    expect(await screen.findByText('已保存 v6.5.8 的更改，公开页已重新生成')).toBeInTheDocument();
    const patchCall = server.calls.find((call) => call.method === 'PATCH');
    expect(patchCall?.path).toBe('/products/mytoken/releases/mac/stable/6.5.8');
    await waitFor(() =>
      expect(within(detail).getByRole('button', { name: '保存更改' })).toBeDisabled(),
    );

    // Back closes the full-screen page, restores the tabbar and focuses the row.
    const back = within(detail).getByRole('button', { name: '返回版本列表' });
    back.focus();
    await user.click(back);
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '版本详情与编辑' })).toBeNull(),
    );
    expect(screen.getByRole('navigation', { name: '主导航' })).toBeInTheDocument();
    expect(document.querySelector('.shell')).not.toHaveAttribute('hidden');
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toHaveFocus();
  });

  it('asks before discarding unsaved changes when returning or pressing Esc from full-screen detail', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    const row = screen.getByRole('button', { name: /^v6\.5\.6/ });
    await user.click(row);
    let detail = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    expect(detail).toHaveAttribute('aria-modal', 'true');
    const notes = within(detail).getByLabelText('更新日志');
    await user.clear(notes);
    await user.type(notes, '未保存草稿');
    expect(within(detail).getByText('有未保存的更改')).toBeInTheDocument();

    // Back opens the confirmation with Cancel focused; cancelling keeps the draft.
    const back = within(detail).getByRole('button', { name: '返回版本列表' });
    await user.click(back);
    let confirm = await screen.findByRole('dialog', { name: '放弃未保存的更改？' });
    expect(detail).not.toHaveAttribute('aria-modal');
    expect(within(confirm).getByRole('button', { name: '取消' })).toHaveFocus();
    await user.keyboard('{Escape}');
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '放弃未保存的更改？' })).toBeNull(),
    );
    expect(detail).toHaveAttribute('aria-modal', 'true');
    expect(within(detail).getByLabelText('更新日志')).toHaveValue('未保存草稿');
    expect(back).toHaveFocus();

    // Esc while editing the textarea opens the same confirmation instead of
    // silently discarding the draft.
    notes.focus();
    await user.keyboard('{Escape}');
    confirm = await screen.findByRole('dialog', { name: '放弃未保存的更改？' });
    expect(detail).not.toHaveAttribute('aria-modal');
    expect(within(confirm).getByRole('button', { name: '取消' })).toHaveFocus();
    await user.click(within(confirm).getByRole('button', { name: '取消' }));
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '放弃未保存的更改？' })).toBeNull(),
    );
    expect(within(detail).getByLabelText('更新日志')).toHaveValue('未保存草稿');

    // Confirming discards the draft, closes the page and returns focus to the row.
    await user.click(back);
    confirm = await screen.findByRole('dialog', { name: '放弃未保存的更改？' });
    await user.click(within(confirm).getByRole('button', { name: '放弃更改' }));
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '版本详情与编辑' })).toBeNull(),
    );
    expect(screen.getByRole('navigation', { name: '主导航' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^v6\.5\.6/ })).toHaveFocus();

    // Reopening shows the persisted notes, not the discarded draft.
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    detail = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    expect(within(detail).getByLabelText('更新日志')).not.toHaveValue('未保存草稿');
  });

  it('confirms set-current and rollback from the detail footer with nested modal focus handling', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    let detail = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    expect(within(detail).getByRole('heading', { name: 'v6.5.6' })).toBeInTheDocument();
    const setCurrent = within(detail).getByRole('button', { name: '设为当前…' });
    await user.click(setCurrent);
    let confirm = await screen.findByRole('dialog', { name: '设为当前版本' });
    expect(detail).not.toHaveAttribute('aria-modal');
    expect(confirm.contains(document.activeElement)).toBe(true);
    await user.keyboard('{Escape}');
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '设为当前版本' })).toBeNull(),
    );
    expect(setCurrent).toHaveFocus();

    // Back to the list, then open the latest release and roll back.
    await user.click(within(detail).getByRole('button', { name: '返回版本列表' }));
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '版本详情与编辑' })).toBeNull(),
    );
    await user.click(screen.getByRole('button', { name: /^v6\.5\.8/ }));
    detail = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    await user.click(within(detail).getByRole('button', { name: '回滚' }));
    confirm = await screen.findByRole('dialog', { name: '回滚当前版本' });
    expect(
      within(confirm).getByText('将 macOS · stable 的当前版本从 v6.5.8 回滚到 v6.5.6？'),
    ).toBeInTheDocument();
    await user.click(within(confirm).getByRole('button', { name: '确认回滚到 v6.5.6' }));
    expect(await screen.findByText('已回滚：公开页当前展示 v6.5.6')).toBeInTheDocument();
    const rollbackCall = server.calls.find(
      (call) => call.method === 'POST' && call.path === '/products/mytoken/rollback',
    );
    expect(JSON.parse(String(rollbackCall?.body))).toEqual({
      platform: 'mac',
      channel: 'stable',
      version: '6.5.6',
    });
  });
});

describe('mobile row actions bottom sheet', () => {
  it('shows row actions, closes on Esc/backdrop/cancel and restores focus to the kebab trigger', async () => {
    const user = setupUser();
    await loginAs(user);

    const trigger = screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' });
    await user.click(trigger);
    let sheet = await screen.findByRole('dialog', { name: /版本操作/ });
    expect(sheet).toHaveClass('bottom-sheet');
    expect(sheet).toHaveAttribute('aria-modal', 'true');
    expect(sheet).toHaveTextContent('v6.5.6');
    expect(sheet).toHaveTextContent('macOS');
    expect(sheet).toHaveTextContent('2026-12-22');

    const download = within(sheet).getByRole('link', {
      name: '下载安装包 v6.5.6（macOS · stable）',
    });
    expect(download).toHaveAttribute(
      'href',
      '/files/mytoken/mac/stable/6.5.6/mytoken-6.5.6-arm64.dmg',
    );
    expect(download).toHaveAttribute('download', 'mytoken-6.5.6-arm64.dmg');
    expect(download).toHaveAttribute('referrerpolicy', 'no-referrer');
    expect(download).toHaveTextContent('8.1 MB');
    expect(
      within(sheet).getByRole('button', { name: '编辑 v6.5.6（macOS · stable）' }),
    ).toBeInTheDocument();
    expect(
      within(sheet).getByRole('button', { name: '设为当前 v6.5.6（macOS · stable）' }),
    ).toBeInTheDocument();
    expect(within(sheet).getByRole('button', { name: '复制 SHA-256' })).toBeInTheDocument();
    expect(within(sheet).queryByRole('link', { name: /查看下载页/ })).toBeNull();
    expect(within(sheet).queryByRole('link', { name: /发布说明/ })).toBeNull();
    expect(within(sheet).getByRole('button', { name: '取消' })).toBeInTheDocument();

    await user.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByRole('dialog', { name: /版本操作/ })).toBeNull());
    expect(trigger).toHaveFocus();

    // Backdrop click closes and restores focus.
    await user.click(trigger);
    sheet = await screen.findByRole('dialog', { name: /版本操作/ });
    fireEvent.mouseDown(sheet.parentElement as HTMLElement);
    await waitFor(() => expect(screen.queryByRole('dialog', { name: /版本操作/ })).toBeNull());
    expect(trigger).toHaveFocus();

    // Cancel button closes and restores focus.
    await user.click(trigger);
    sheet = await screen.findByRole('dialog', { name: /版本操作/ });
    await user.click(within(sheet).getByRole('button', { name: '取消' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: /版本操作/ })).toBeNull());
    expect(trigger).toHaveFocus();
  });

  it('shows latest-only links, copies SHA-256, and expands multiple asset downloads', async () => {
    const product = server.products.get('mytoken')!;
    const latestMac = product.releases[0];
    latestMac.assets = [
      ...latestMac.assets,
      {
        arch: 'x86_64',
        filename: 'MyToken-6.5.8-x86_64.dmg',
        url: '/files/mytoken/mac/6.5.8/MyToken-6.5.8-x86_64.dmg',
        sha256: fakeSha('b'),
        size: 9_200_000,
        displayName: 'macOS · Intel (x86_64)',
      },
    ];
    product.releases[1].releasePageURL = 'https://example.com/releases/v6.5.6';
    const user = setupUser();
    await loginAs(user);

    // Non-latest row exposes its release notes link in the sheet.
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' }));
    let sheet = await screen.findByRole('dialog', { name: /版本操作/ });
    const notes = within(sheet).getByRole('link', {
      name: '发布说明 v6.5.6（macOS · stable）',
    });
    expect(notes).toHaveAttribute('href', 'https://example.com/releases/v6.5.6');
    expect(notes).toHaveAttribute('target', '_blank');
    expect(notes).toHaveAttribute('rel', 'noopener noreferrer');
    expect(within(sheet).queryByRole('link', { name: /查看下载页/ })).toBeNull();
    await user.click(within(sheet).getByRole('button', { name: '复制 SHA-256' }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(fakeSha('6')));
    expect(await screen.findByText('已复制 SHA-256')).toBeInTheDocument();
    await user.click(within(sheet).getByRole('button', { name: '取消' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: /版本操作/ })).toBeNull());

    // Latest row: landing link, no set-current, multi-asset download toggle.
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.8（macOS · stable）' }));
    sheet = await screen.findByRole('dialog', { name: /版本操作/ });
    expect(within(sheet).queryByRole('button', { name: /设为当前/ })).toBeNull();
    const landing = within(sheet).getByRole('link', {
      name: '查看下载页 v6.5.8（macOS · stable）',
    });
    expect(landing).toHaveAttribute('href', '/p/mytoken/#macos');
    expect(landing).toHaveAttribute('target', '_blank');
    expect(landing).toHaveAttribute('rel', 'noopener noreferrer');
    expect(within(sheet).getByRole('link', { name: '发布说明 v6.5.8（macOS · stable）' })).toBeInTheDocument();

    // Multi-asset versions expose one copy action per asset and copy its own hash.
    expect(within(sheet).queryByRole('button', { name: '复制 SHA-256' })).toBeNull();
    const copyArm = within(sheet).getByRole('button', { name: '复制 SHA-256 · arm64' });
    const copyIntel = within(sheet).getByRole('button', { name: '复制 SHA-256 · x86_64' });
    expect(copyArm).toHaveTextContent('Apple Silicon (arm64)');
    expect(copyIntel).toHaveTextContent('Intel (x86_64)');
    const armSha = latestMac.assets[0].sha256;
    writeText.mockClear();
    await user.click(copyIntel);
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(fakeSha('b')));
    writeText.mockClear();
    await user.click(copyArm);
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(armSha));
    writeText.mockClear();

    const toggle = within(sheet).getByRole('button', {
      name: '下载安装包 (2) v6.5.8（macOS · stable）',
    });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    const panelId = toggle.getAttribute('aria-controls');
    const panel = document.getElementById(panelId as string);
    expect(panel).not.toBeNull();
    expect(panel).toHaveAttribute('hidden');
    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(panel).not.toHaveAttribute('hidden');
    expect(toggle).toHaveTextContent('2 个');
    const links = within(panel as HTMLElement).getAllByRole('link');
    expect(links).toHaveLength(2);
    expect(links[0]).toHaveAttribute('referrerpolicy', 'no-referrer');
    expect(links[0]).toHaveAccessibleName(
      '下载 mytoken-6.5.8-arm64.dmg（v6.5.8 · macOS · stable）',
    );
    expect(links[1]).toHaveAccessibleName(
      '下载 MyToken-6.5.8-x86_64.dmg（v6.5.8 · macOS · stable）',
    );
  });

  it('opens the edit action into the detail page and focuses the notes field', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' }));
    const sheet = await screen.findByRole('dialog', { name: /版本操作/ });
    await user.click(within(sheet).getByRole('button', { name: '编辑 v6.5.6（macOS · stable）' }));
    const detail = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    expect(within(detail).getByRole('heading', { name: 'v6.5.6' })).toBeInTheDocument();
    await waitFor(() => expect(within(detail).getByLabelText('更新日志')).toHaveFocus());
    expect(screen.queryByRole('dialog', { name: /版本操作/ })).toBeNull();
  });

  it('opens the set-current confirmation from the action sheet', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    const trigger = screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' });
    await user.click(trigger);
    const sheet = await screen.findByRole('dialog', { name: /版本操作/ });
    await user.click(within(sheet).getByRole('button', { name: '设为当前 v6.5.6（macOS · stable）' }));
    const confirm = await screen.findByRole('dialog', { name: '设为当前版本' });
    expect(screen.queryByRole('dialog', { name: /版本操作/ })).toBeNull();
    expect(confirm.contains(document.activeElement)).toBe(true);
    await user.click(within(confirm).getByRole('button', { name: '确认设为当前' }));
    expect(await screen.findByText('已设为当前版本，公开页已更新（v6.5.6）')).toBeInTheDocument();
  });
});

describe('mobile boundary (768 vs 769)', () => {
  it('uses the mobile shell at 768px and the tablet drawer shell at 769px', async () => {
    setViewportWidth(768);
    const user = userEvent.setup();
    await loginAs(user);
    expect(screen.getByRole('navigation', { name: '主导航' })).toBeInTheDocument();
    expect(screen.queryByRole('complementary', { name: '后台导航' })).toBeNull();
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    const mobileDetail = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    expect(mobileDetail).toHaveClass('inspector-fullscreen');
    expect(mobileDetail).not.toHaveClass('inspector-drawer');
    await user.click(within(mobileDetail).getByRole('button', { name: '返回版本列表' }));

    setViewportWidth(769);
    expect(screen.queryByRole('navigation', { name: '主导航' })).toBeNull();
    expect(document.querySelector('.m-appbar')).toBeNull();
    expect(screen.getByRole('complementary', { name: '后台导航' })).toBeInTheDocument();
    expect(document.querySelector('.titlebar')).not.toBeNull();
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    const drawer = await screen.findByRole('dialog', { name: '版本详情与编辑' });
    expect(drawer).toHaveClass('inspector-drawer', 'is-open');
    expect(drawer).not.toHaveClass('inspector-fullscreen');
  });
});
