import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import {
  createSampleAdmin,
  FakeXMLHttpRequest,
  makeRelease,
  type FakeAdminServer,
} from './fakeAdmin';

let server: FakeAdminServer;
const INITIAL_VIEWPORT_WIDTH = window.innerWidth;

beforeEach(() => {
  server = createSampleAdmin();
  vi.stubGlobal('fetch', server.fetch);
  FakeXMLHttpRequest.server = server;
  FakeXMLHttpRequest.instances = [];
  FakeXMLHttpRequest.gate = null;
  vi.stubGlobal('XMLHttpRequest', FakeXMLHttpRequest);
  // Desktop inspector tests run in the wide three-pane layout; the 769–1180
  // drawer behaviour is covered in layout.test.tsx.
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    writable: true,
    value: 1440,
  });
});

afterEach(() => {
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    writable: true,
    value: INITIAL_VIEWPORT_WIDTH,
  });
});

type User = ReturnType<typeof userEvent.setup>;

async function loginAs(user: User): Promise<void> {
  render(<App />);
  const input = await screen.findByLabelText('管理口令');
  await user.type(input, server.token);
  await user.click(screen.getByRole('button', { name: '登录' }));
  await screen.findByRole('tab', { name: /^macOS/ });
}

describe('login and session', () => {
  it('renders the brand mark image instead of an inline SVG on login', async () => {
    render(<App />);
    expect(await screen.findByLabelText('管理口令')).toBeInTheDocument();
    const mark = document.querySelector('.login-mark');
    expect(mark).not.toBeNull();
    const img = mark?.querySelector('img');
    expect(img).not.toBeNull();
    expect(img).toHaveAttribute('src', '/admin/icon-192x192.png');
    expect(img).toHaveAttribute('alt', '');
    expect(img).toHaveAttribute('aria-hidden', 'true');
    expect(img).toHaveAttribute('decoding', 'async');
    expect(img).not.toHaveAttribute('draggable', 'true');
    expect(mark?.querySelector('svg')).toBeNull();
    expect(screen.getByText('applish')).toHaveClass('login-kicker');
    expect(screen.getByText('仅限管理员')).toBeInTheDocument();
    expect(screen.queryByText(/使用管理口令登录/)).toBeNull();
  });

  it('validates the token and maps 401 / 429 / 503 login errors', async () => {
    const user = userEvent.setup();
    render(<App />);
    const input = await screen.findByLabelText('管理口令');
    const submit = screen.getByRole('button', { name: '登录' });

    await user.click(submit);
    expect(await screen.findByText('请输入管理口令。')).toBeInTheDocument();

    await user.type(input, 'wrong');
    await user.click(submit);
    expect(await screen.findByText('管理口令不正确，请重试。')).toBeInTheDocument();

    server.setFailure(429, 'rate_limited', 'too many attempts', {
      method: 'POST',
      pathIncludes: '/login',
    });
    await user.click(submit);
    expect(await screen.findByText('尝试次数过多，请稍后再试。')).toBeInTheDocument();

    server.setFailure(503, 'admin_not_configured', 'not configured', {
      method: 'POST',
      pathIncludes: '/login',
    });
    await user.click(submit);
    expect(await screen.findByText(/尚未配置管理口令/)).toBeInTheDocument();

    await user.clear(input);
    await user.type(input, server.token);
    await user.click(submit);
    expect(await screen.findByRole('tab', { name: /^macOS/ })).toBeInTheDocument();
  });

  it('shows a retryable error state when initial loading fails', async () => {
    server.authenticated = true;
    server.setFailure(500, 'internal_error', 'boom', {
      method: 'GET',
      pathIncludes: '/products',
    });
    const user = userEvent.setup();
    render(<App />);

    expect(await screen.findByText('无法加载管理数据')).toBeInTheDocument();
    expect(screen.getByText('服务端内部错误，请稍后重试。')).toBeInTheDocument();
    const state = screen.getByText('无法加载管理数据').closest('.workspace-state');
    const stateMark = state?.querySelector('img');
    expect(stateMark).not.toBeNull();
    expect(stateMark).toHaveAttribute('src', '/admin/icon-192x192.png');
    expect(stateMark).toHaveClass('state-mark');
    expect(state?.querySelector('svg')).toBeNull();

    server.clearFailure();
    await user.click(screen.getByRole('button', { name: '重试' }));
    expect(await screen.findByRole('tab', { name: /^macOS/ })).toBeInTheDocument();
  });

  it('redirects to login when an authenticated request returns 401', async () => {
    server.authenticated = true;
    server.setFailure(401, 'unauthorized', 'expired', {
      method: 'GET',
      pathIncludes: '/releases',
    });
    render(<App />);

    expect(await screen.findByLabelText('管理口令')).toBeInTheDocument();
    expect(await screen.findByText('登录已过期，请重新登录。')).toBeInTheDocument();
  });

  it('shows an empty state when the product has no releases', async () => {
    server.products.get('mytoken')!.releases = [];
    const user = userEvent.setup();
    render(<App />);
    const input = await screen.findByLabelText('管理口令');
    await user.type(input, server.token);
    await user.click(screen.getByRole('button', { name: '登录' }));

    expect(await screen.findByRole('heading', { name: '暂无版本记录' })).toBeInTheDocument();
    expect(screen.getByText('上传第一个安装包，创建第一个版本。')).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '选择版本' })).toBeInTheDocument();
    expect(screen.getByText('从左侧选择版本查看详情。')).toBeInTheDocument();
  });
});

describe('version list and inspector', () => {
  it('switches platform tabs, filters, searches, selects and edits a release', async () => {
    server.products.get('mytoken')!.releases[0].mandatory = true;
    const user = userEvent.setup();
    await loginAs(user);

    const tabs = screen.getByRole('tablist', { name: '平台' });
    const macTab = within(tabs).getByRole('tab', { name: /^macOS/ });
    const androidTab = within(tabs).getByRole('tab', { name: /^Android/ });
    expect(within(tabs).getAllByRole('tab')).toHaveLength(2);
    expect(macTab).toHaveAttribute('aria-selected', 'true');
    expect(androidTab).toHaveAttribute('aria-selected', 'false');
    expect(macTab).toHaveTextContent('3');
    expect(androidTab).toHaveTextContent('3');
    const macPanel = document.getElementById(macTab.getAttribute('aria-controls') as string)!;
    const androidPanel = document.getElementById(androidTab.getAttribute('aria-controls') as string)!;
    expect(macPanel).toHaveAttribute('role', 'tabpanel');
    expect(macPanel).not.toHaveAttribute('hidden');
    expect(androidPanel).toHaveAttribute('hidden');
    expect(within(macPanel).getByText('强制更新')).toHaveAttribute(
      'title',
      '客户端将要求用户必须更新到此版本',
    );
    expect(within(macPanel).getByText('强制更新', { selector: '.badge' }).querySelector('svg')).not.toBeNull();
    // The hidden Android panel still keeps its rows in the DOM.
    expect(
      within(androidPanel).getByRole('button', { name: /^v6\.5\.8/, hidden: true }),
    ).toBeInTheDocument();
    expect(within(androidPanel).queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();
    expect(screen.queryByRole('heading', { name: 'macOS' })).toBeNull();
    expect(screen.queryByText(/共 \d+ 条记录/)).toBeNull();
    expect(screen.queryByText(/公开落地页仅展示 stable/)).toBeNull();
    // macOS only has stable in the sample data, so the channel filter is hidden.
    expect(screen.queryByRole('button', { name: '全部通道' })).toBeNull();

    // Latest row has no "set current" action; older row exposes it in the ⋯ menu.
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.8（macOS · stable）' }));
    let menu = await screen.findByRole('menu');
    expect(within(menu).queryByRole('menuitem', { name: /设为当前/ })).toBeNull();
    expect(within(menu).getByRole('menuitem', { name: '编辑 v6.5.8（macOS · stable）' })).toBeInTheDocument();
    await user.keyboard('{Escape}');
    expect(screen.queryByRole('menu')).toBeNull();
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' }));
    menu = await screen.findByRole('menu');
    expect(
      within(menu).getByRole('menuitem', { name: '设为当前 v6.5.6（macOS · stable）' }),
    ).toBeInTheDocument();
    await user.keyboard('{Escape}');

    // Switching tabs hides the macOS rows and moves the inspector to the Android selection.
    await user.click(androidTab);
    expect(androidTab).toHaveAttribute('aria-selected', 'true');
    expect(macPanel).toHaveAttribute('hidden');
    expect(androidPanel).not.toHaveAttribute('hidden');
    // The hidden macOS panel still keeps its rows in the DOM.
    expect(
      within(macPanel).getByRole('button', { name: /^v6\.5\.8/, hidden: true }),
    ).toBeInTheDocument();
    expect(within(macPanel).queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();
    expect(within(androidPanel).getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();
    let inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.8' })).toBeInTheDocument();
    expect(within(inspector).getByText('Android')).toBeInTheDocument();
    // Android has two channels, so the compact channel filter appears.
    expect(screen.getByRole('button', { name: '全部通道' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '全部通道' })).toHaveTextContent('全部');
    await user.click(screen.getByRole('button', { name: 'beta' }));
    expect(screen.getByText('v6.4.7-preview.1')).toBeInTheDocument();
    expect(within(androidPanel).queryByText('v6.5.8', { selector: '.v-ver' })).toBeNull();
    await user.click(screen.getByRole('button', { name: '全部通道' }));

    // Search is collapsed behind an icon until opened.
    const searchToggle = screen.getByRole('button', { name: '搜索版本' });
    expect(searchToggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByLabelText('搜索版本或文件名')).toBeNull();
    await user.click(searchToggle);
    expect(searchToggle).toHaveAttribute('aria-expanded', 'true');
    const search = screen.getByLabelText('搜索版本或文件名');
    expect(search).toHaveFocus();
    await user.type(search, '6.5.7');
    expect(screen.getByRole('button', { name: /^v6\.5\.7/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();
    expect(screen.queryByRole('button', { name: /^v6\.4\.7-preview\.1/ })).toBeNull();

    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.7（Android · stable）' }));
    menu = await screen.findByRole('menu');
    await user.click(
      within(menu).getByRole('menuitem', { name: '编辑 v6.5.7（Android · stable）' }),
    );
    inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.7' })).toBeInTheDocument();
    expect(within(inspector).getByText('Android')).toBeInTheDocument();
    expect(within(inspector).getByText('versionCode 6507')).toBeInTheDocument();
    expect(inspector.querySelector('.insp-platform svg')).not.toBeNull();

    await user.click(screen.getByRole('button', { name: /^v6\.5\.7/ }));
    inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.7' })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.7（Android · stable）' }));
    menu = await screen.findByRole('menu');
    await user.click(
      within(menu).getByRole('menuitem', { name: '编辑 v6.5.7（Android · stable）' }),
    );
    inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    await waitFor(() => expect(within(inspector).getByLabelText('更新日志')).toHaveFocus());
  });

  it('shows channel-specific public-page notes info for preview channels', async () => {
    server.products.get('mytoken')!.releases.push(
      makeRelease({
        platform: 'android',
        channel: 'preview',
        version: '6.4.8-preview.2',
      }),
    );
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    await user.click(
      screen.getByRole('button', { name: '更多操作 v6.4.8-preview.2（Android · preview）' }),
    );
    const menu = await screen.findByRole('menu');
    await user.click(
      within(menu).getByRole('menuitem', { name: '编辑 v6.4.8-preview.2（Android · preview）' }),
    );
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    const notesInfo = within(inspector).getByRole('img', {
      name: '保存后不会改动公开页 /p/mytoken/（preview 通道不公开展示）',
    });
    expect(notesInfo).toHaveAttribute(
      'title',
      '保存后不会改动公开页 /p/mytoken/（preview 通道不公开展示）',
    );
  });

  it('validates and saves inspector edits, then refreshes the list and inspector', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    const dateEl = inspector.querySelector('.insp-date');
    expect(dateEl).toHaveTextContent('2026-12-23');
    expect(dateEl).toHaveAttribute(
      'title',
      '路径 mytoken/mac/stable · 发布于 2026-12-23 10:15 UTC',
    );
    expect(dateEl).toHaveAttribute(
      'aria-label',
      '路径 mytoken/mac/stable · 发布于 2026-12-23 10:15 UTC',
    );
    expect(dateEl).toHaveAttribute('tabindex', '0');
    (dateEl as HTMLElement).focus();
    expect(dateEl).toHaveFocus();
    const constraints = within(inspector)
      .getByText('版本约束与链接')
      .closest('details') as HTMLDetailsElement;
    expect(constraints).not.toHaveAttribute('open');
    expect(within(constraints).getByText('已设发布页')).toBeInTheDocument();
    const saveButton = within(inspector).getByRole('button', { name: '保存更改' });
    expect(saveButton).toBeDisabled();
    const saveState = within(inspector).getByRole('status');
    expect(saveState).toHaveTextContent('');
    expect(within(inspector).queryByText(/字符/)).toBeNull();
    expect(
      within(inspector).getByRole('checkbox', { name: /强制更新/ }).closest('label'),
    ).toHaveAttribute('title', '客户端将要求用户必须更新到此版本');

    const notes = within(inspector).getByLabelText('更新日志');
    await user.clear(notes);
    await user.type(notes, '新的更新日志\n第二行');
    expect(saveButton).toBeEnabled();
    expect(within(inspector).getByText('有未保存的更改')).toBeInTheDocument();
    expect(saveState).toHaveTextContent('有未保存的更改');

    const filename = within(inspector).getByLabelText('文件名');
    await user.clear(filename);
    await user.type(filename, 'bad name.dmg');
    const displayName = within(inspector).getByLabelText('安装包显示名');
    await user.clear(displayName);
    await user.type(displayName, 'macOS · 新版');
    const releaseUrl = within(inspector).getByLabelText('发布页地址');
    await user.clear(releaseUrl);
    await user.type(releaseUrl, 'https://example.com/releases/v6.5.8');
    const minVersion = within(inspector).getByLabelText('最低支持版本');
    expect(minVersion).toHaveAttribute('placeholder', '6.4.0（可留空）');
    await user.type(minVersion, '9.0.0');
    await user.click(saveButton);

    expect(
      await within(inspector).findByText('文件名只能包含字母、数字、点、下划线和连字符。'),
    ).toBeInTheDocument();
    await user.clear(filename);
    await user.type(filename, 'MyToken-6.5.8-arm64.pkg');
    await user.click(saveButton);
    expect(
      await within(inspector).findByText('安装包文件名不能修改扩展名（需保持 .dmg）。'),
    ).toBeInTheDocument();
    await user.clear(filename);
    await user.type(filename, 'MyToken-6.5.8-arm64.zip');
    await user.click(saveButton);
    expect(
      await within(inspector).findByText('安装包文件名不能修改扩展名（需保持 .dmg）。'),
    ).toBeInTheDocument();
    expect(server.calls.some((call) => call.method === 'PATCH')).toBe(false);
    await user.clear(filename);
    await user.type(filename, 'MyToken-6.5.8-arm64-new.dmg');
    await user.click(saveButton);
    expect(
      await within(inspector).findByText('最低支持版本必须低于当前版本。'),
    ).toBeInTheDocument();
    expect(
      within(inspector).getByText('版本约束与链接').closest('details'),
    ).toHaveAttribute('open');
    expect(server.calls.some((call) => call.method === 'PATCH')).toBe(false);

    await user.clear(minVersion);
    await user.type(minVersion, '6.4.0');
    await user.click(within(inspector).getByRole('checkbox', { name: /强制更新/ }));
    await user.click(saveButton);

    expect(
      await screen.findByText('已保存 v6.5.8 的更改，公开页已重新生成'),
    ).toBeInTheDocument();
    const patchCall = server.calls.find((call) => call.method === 'PATCH');
    expect(patchCall?.path).toBe('/products/mytoken/releases/mac/stable/6.5.8');
    expect(JSON.parse(String(patchCall?.body))).toEqual({
      notes: '新的更新日志\n第二行',
      mandatory: true,
      minSupportedVersion: '6.4.0',
      releasePageURL: 'https://example.com/releases/v6.5.8',
      assets: [
        {
          arch: 'arm64',
          filename: 'MyToken-6.5.8-arm64-new.dmg',
          displayName: 'macOS · 新版',
        },
      ],
    });

    await waitFor(() =>
      expect(within(inspector).getByRole('button', { name: '保存更改' })).toBeDisabled(),
    );
    expect(within(inspector).queryByText('所有更改已保存')).toBeNull();
    expect(saveState).toHaveTextContent('');
    expect(within(inspector).getByText('强制更新', { selector: '.badge' })).toHaveAttribute(
      'title',
      '客户端将要求用户必须更新到此版本',
    );
    const filenameInfo = within(inspector).getByRole('img', {
      name: '修改文件名/显示名不会影响已发出的旧下载链接。',
    });
    expect(filenameInfo).toHaveAttribute(
      'title',
      '修改文件名/显示名不会影响已发出的旧下载链接。',
    );
    expect(within(inspector).queryByText('修改文件名/显示名不会影响已发出的旧下载链接。')).toBeNull();
    const notesInfo = within(inspector).getByRole('img', {
      name: '保存后公开页 /p/mytoken/ 将按新内容重新生成',
    });
    expect(notesInfo).toHaveAttribute(
      'title',
      '保存后公开页 /p/mytoken/ 将按新内容重新生成',
    );
    expect(within(inspector).getByText('最低 6.4.0')).toBeInTheDocument();
    expect(within(inspector).getByText('已设发布页')).toBeInTheDocument();
    expect(
      within(inspector).getByRole('button', { name: '复制 SHA-256' }),
    ).toBeInTheDocument();
    expect(within(inspector).getByLabelText('更新日志')).toHaveValue('新的更新日志\n第二行');
    expect(
      screen.getByText(/MyToken-6\.5\.8-arm64-new\.dmg · Apple Silicon \(arm64\)/),
    ).toBeInTheDocument();

    // beta saves mention that the public page is untouched
    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    await user.click(
      screen.getByRole('button', { name: '更多操作 v6.4.7-preview.1（Android · beta）' }),
    );
    const betaMenu = await screen.findByRole('menu');
    await user.click(
      within(betaMenu).getByRole('menuitem', { name: '编辑 v6.4.7-preview.1（Android · beta）' }),
    );
    const betaInspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    const betaNotesInfo = within(betaInspector).getByRole('img', {
      name: '保存后不会改动公开页 /p/mytoken/（beta 通道不公开展示）',
    });
    expect(betaNotesInfo).toHaveAttribute(
      'title',
      '保存后不会改动公开页 /p/mytoken/（beta 通道不公开展示）',
    );
    const betaNotes = within(betaInspector).getByLabelText('更新日志');
    await user.type(betaNotes, ' 追加');
    await user.click(within(betaInspector).getByRole('button', { name: '保存更改' }));
    expect(
      await screen.findByText(
        '已保存 v6.4.7-preview.1 的更改（beta 通道，不影响公开落地页）',
      ),
    ).toBeInTheDocument();
  });

  it('confirms set-current and rollback changes', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' }));
    let menu = await screen.findByRole('menu');
    await user.click(within(menu).getByRole('menuitem', { name: '设为当前 v6.5.6（macOS · stable）' }));
    let dialog = await screen.findByRole('dialog', { name: '设为当前版本' });
    expect(
      within(dialog).getByText('将 macOS · stable 的当前版本设为 v6.5.6？'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: '确认设为当前' }));
    expect(
      await screen.findByText('已设为当前版本，公开页已更新（v6.5.6）'),
    ).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.8（macOS · stable）' }));
    menu = await screen.findByRole('menu');
    expect(
      within(menu).getByRole('menuitem', { name: '设为当前 v6.5.8（macOS · stable）' }),
    ).toBeInTheDocument();
    await user.keyboard('{Escape}');
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' }));
    menu = await screen.findByRole('menu');
    expect(within(menu).queryByRole('menuitem', { name: /设为当前/ })).toBeNull();
    await user.keyboard('{Escape}');

    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByText('当前 latest')).toBeInTheDocument();
    const rollbackButton = within(inspector).getByRole('button', { name: '回滚' });
    expect(rollbackButton).toHaveAttribute('title', '回滚到上一个版本…');
    await user.click(rollbackButton);

    dialog = await screen.findByRole('dialog', { name: '回滚当前版本' });
    expect(
      within(dialog).getByText(
        '将 macOS · stable 的当前版本从 v6.5.6 回滚到 v6.5.5？',
      ),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: '确认回滚到 v6.5.5' }));
    expect(
      await screen.findByText('已回滚：公开页当前展示 v6.5.5'),
    ).toBeInTheDocument();
    const rollbackCalls = server.calls.filter(
      (call) => call.method === 'POST' && call.path === '/products/mytoken/rollback',
    );
    const rollbackCall = rollbackCalls[rollbackCalls.length - 1];
    expect(JSON.parse(String(rollbackCall?.body))).toEqual({
      platform: 'mac',
      channel: 'stable',
      version: '6.5.5',
    });
  });

  it('offers asset tabs, a collapsible constraints summary and a copy button in the inspector', async () => {
    const product = server.products.get('mytoken')!;
    const baseAsset = product.releases[0].assets[0];
    product.releases[0].assets = [
      baseAsset,
      {
        ...baseAsset,
        arch: 'x86_64',
        filename: 'mytoken-6.5.8-x86_64.dmg',
        url: '/files/mytoken/mac/6.5.8/mytoken-6.5.8-x86_64.dmg',
        displayName: 'macOS · Intel (x86_64)',
      },
    ];
    const user = userEvent.setup();
    await loginAs(user);
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });

    const tabs = within(inspector).getByRole('group', { name: '选择安装包' });
    const tabButtons = within(tabs).getAllByRole('button');
    expect(tabButtons).toHaveLength(2);
    expect(tabButtons[0]).toHaveAttribute('aria-pressed', 'true');
    expect(tabButtons[1]).toHaveAttribute('aria-pressed', 'false');
    expect(within(inspector).getByLabelText('文件名')).toHaveValue('mytoken-6.5.8-arm64.dmg');
    await user.click(tabButtons[1]);
    expect(tabButtons[1]).toHaveAttribute('aria-pressed', 'true');
    expect(within(inspector).getByLabelText('文件名')).toHaveValue('mytoken-6.5.8-x86_64.dmg');
    expect(within(inspector).getByText(/· Intel \(x86_64\)/)).toBeInTheDocument();

    const constraints = within(inspector)
      .getByText('版本约束与链接')
      .closest('details') as HTMLDetailsElement;
    expect(constraints).not.toHaveAttribute('open');
    await user.click(within(constraints).getByText('版本约束与链接'));
    expect(constraints).toHaveAttribute('open');
    expect(within(inspector).getByLabelText('最低支持版本')).toBeInTheDocument();
    expect(within(inspector).getByRole('button', { name: '复制 SHA-256' })).toBeInTheDocument();
  });

  it('keeps the rollback dialog open and shows server errors', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' }));
    const menu = await screen.findByRole('menu');
    await user.click(within(menu).getByRole('menuitem', { name: '设为当前 v6.5.6（macOS · stable）' }));
    const dialog = await screen.findByRole('dialog', { name: '设为当前版本' });
    server.setFailure(500, 'internal_error', 'boom', {
      method: 'POST',
      pathIncludes: '/rollback',
    });
    await user.click(within(dialog).getByRole('button', { name: '确认设为当前' }));
    expect(
      await within(dialog).findByText('服务端内部错误，请稍后重试。'),
    ).toBeInTheDocument();
    expect(screen.getByRole('dialog', { name: '设为当前版本' })).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: '取消' }));
    expect(screen.queryByRole('dialog', { name: '设为当前版本' })).toBeNull();
  });
});

describe('upload installer', () => {
  it('validates the form, shows upload progress and publishes a new release', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(screen.getByRole('button', { name: '上传新安装包' }));
    const dialog = await screen.findByRole('dialog', { name: '上传新安装包' });
    expect(within(dialog).getByText('为 MyToken 创建版本并发布。')).toBeInTheDocument();
    expect(within(dialog).queryByText(/semver/)).toBeNull();
    expect(within(dialog).queryByText(/客户端将要求用户/)).toBeNull();
    expect(within(dialog).getByText('强制更新').closest('label')).toHaveAttribute(
      'title',
      '客户端将要求用户必须更新到此版本',
    );
    expect(within(dialog).queryByText(/字符/)).toBeNull();

    await user.click(within(dialog).getByRole('button', { name: '发布到 stable' }));
    expect(within(dialog).getByText('请输入版本号。')).toBeInTheDocument();
    expect(within(dialog).getByText('请选择要上传的安装包文件。')).toBeInTheDocument();
    expect(server.calls.some((call) => call.path.endsWith('/publish'))).toBe(false);

    await user.type(within(dialog).getByLabelText('版本号'), '6.5.9');
    const fileInput = within(dialog).getByLabelText('选择安装包文件') as HTMLInputElement;
    const dmg = new File(['dmg-bytes'], 'MyToken-6.5.9-arm64.dmg', {
      type: 'application/octet-stream',
    });
    fireEvent.change(fileInput, { target: { files: [dmg] } });
    expect(await within(dialog).findByText('MyToken-6.5.9-arm64.dmg')).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText('更新说明'), '新版本说明');
    await user.type(
      within(dialog).getByLabelText('发布页地址（可选）'),
      'https://example.com/releases/v6.5.9',
    );
    await user.type(
      within(dialog).getByLabelText('安装包显示名（可选）'),
      'macOS · Apple Silicon (arm64)',
    );

    let releaseGate!: () => void;
    FakeXMLHttpRequest.gate = new Promise<void>((resolve) => {
      releaseGate = resolve;
    });
    await user.click(within(dialog).getByRole('button', { name: '发布到 stable' }));

    expect(await within(dialog).findByText('正在上传 50%…')).toBeInTheDocument();
    expect(within(dialog).getByRole('progressbar', { name: '上传进度' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: '正在发布…' })).toBeDisabled();

    await act(async () => {
      releaseGate();
    });

    expect(await screen.findByText('已发布 v6.5.9 到 stable，公开页已更新')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '上传新安装包' })).toBeNull());
    expect(await screen.findByRole('button', { name: /^v6\.5\.9/ })).toHaveAttribute(
      'aria-pressed',
      'true',
    );
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.9' })).toBeInTheDocument();

    const form = server.lastPublishForm;
    expect(form?.get('platform')).toBe('mac');
    expect(form?.get('channel')).toBe('stable');
    expect(form?.get('version')).toBe('6.5.9');
    expect(form?.has('versionCode')).toBe(false);
    expect(form?.get('arch')).toBe('arm64');
    expect(form?.get('notes')).toBe('新版本说明');
    expect(form?.get('releasePageURL')).toBe('https://example.com/releases/v6.5.9');
    expect(form?.get('displayName')).toBe('macOS · Apple Silicon (arm64)');
    expect((form?.get('file') as File).name).toBe('MyToken-6.5.9-arm64.dmg');
  });

  it('validates Android fields, accepts drag-and-drop and surfaces publish conflicts', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(screen.getByRole('button', { name: '上传新安装包' }));
    const dialog = await screen.findByRole('dialog', { name: '上传新安装包' });

    await user.click(within(dialog).getByRole('button', { name: 'Android' }));
    await user.type(within(dialog).getByLabelText('版本号'), '6.5.8');
    await user.click(within(dialog).getByRole('button', { name: '发布到 stable' }));
    expect(
      await within(dialog).findByText('Android 版本必须填写 versionCode。'),
    ).toBeInTheDocument();

    const dropzone = within(dialog).getByRole('button', { name: '选择或拖拽安装包文件' });
    const dmg = new File(['dmg'], 'MyToken-6.5.8.dmg');
    fireEvent.drop(dropzone, { dataTransfer: { files: [dmg] } });
    expect(
      await within(dialog).findByText('Android 安装包扩展名需为 .apk。'),
    ).toBeInTheDocument();

    const apk = new File(['apk'], 'MyToken-6.5.8-android.apk');
    fireEvent.drop(dropzone, { dataTransfer: { files: [apk] } });
    expect(await within(dialog).findByText('MyToken-6.5.8-android.apk')).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText('versionCode'), '6508');

    await user.click(within(dialog).getByRole('button', { name: '发布到 stable' }));
    expect(
      await within(dialog).findByText(
        '该版本已存在且内容不同；请更换版本号，或勾选「允许覆盖已有版本」。',
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('dialog', { name: '上传新安装包' })).toBeInTheDocument();

    await user.click(within(dialog).getByRole('checkbox', { name: /允许覆盖已有版本/ }));
    await user.click(within(dialog).getByRole('button', { name: '发布到 stable' }));
    expect(await screen.findByText('已发布 v6.5.8 到 stable，公开页已更新')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '上传新安装包' })).toBeNull());

    const form = server.lastPublishForm;
    expect(form?.get('platform')).toBe('android');
    expect(form?.get('arch')).toBe('universal');
    expect(form?.get('versionCode')).toBe('6508');
    expect(form?.get('allowReplace')).toBe('true');
    expect((form?.get('file') as File).name).toBe('MyToken-6.5.8-android.apk');
  });
});

describe('product info', () => {
  it('validates fields and icon, saves profile + icon and refreshes the UI', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(screen.getByRole('button', { name: '编辑产品信息' }));
    const dialog = await screen.findByRole('dialog', { name: '编辑产品信息' });
    const productId = within(dialog).getByLabelText('产品 ID');
    expect(productId).toHaveValue('mytoken');
    expect(productId).toHaveAttribute('readonly');

    const nameInput = within(dialog).getByLabelText('产品名称');
    await user.clear(nameInput);
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(await within(dialog).findByText('请输入产品名称。')).toBeInTheDocument();

    await user.type(nameInput, 'MyToken 新版');
    const website = within(dialog).getByLabelText('官网地址');
    await user.clear(website);
    await user.type(website, 'ftp://example.com');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(
      await within(dialog).findByText('官网地址需为 http/https 绝对地址。'),
    ).toBeInTheDocument();
    expect(server.calls.some((call) => call.method === 'PUT')).toBe(false);

    await user.clear(website);
    await user.type(website, 'https://example.com/mytoken');
    const tagline = within(dialog).getByLabelText('副标题');
    await user.clear(tagline);
    await user.type(tagline, '新的副标题');

    const iconInput = within(dialog).getByLabelText('选择产品图标文件') as HTMLInputElement;
    const gif = new File(['GIF89a'], 'icon.gif', { type: 'image/gif' });
    fireEvent.change(iconInput, { target: { files: [gif] } });
    expect(await within(dialog).findByText('图标仅支持 PNG 或 JPEG 图片。')).toBeInTheDocument();

    const png = new File([new Uint8Array([137, 80, 78, 71])], 'icon.png', { type: 'image/png' });
    fireEvent.change(iconInput, { target: { files: [png] } });
    expect(await within(dialog).findByText(/已选择 icon\.png/)).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(await screen.findByText('产品信息已保存，公开页已重新生成')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑产品信息' })).toBeNull());

    const putCall = server.calls.find((call) => call.method === 'PUT');
    expect(putCall?.path).toBe('/products/mytoken/profile');
    expect(JSON.parse(String(putCall?.body))).toEqual({
      name: 'MyToken 新版',
      tagline: '新的副标题',
      websiteURL: 'https://example.com/mytoken',
      releasesURL: 'https://github.com/dick86114/MyToken/releases',
    });
    const iconCall = server.calls.find(
      (call) => call.method === 'POST' && call.path === '/products/mytoken/icon',
    );
    expect(iconCall?.body).toBeInstanceOf(FormData);
    expect(((iconCall?.body as FormData).get('file') as File).name).toBe('icon.png');

    expect(await screen.findByRole('button', { name: /MyToken 新版.*mytoken/ })).toBeInTheDocument();
    expect(screen.getAllByText('MyToken 新版').length).toBeGreaterThan(0);
    expect(
      document.querySelector('img[src="/p/mytoken/assets/icon-0123456789ab.png"]'),
    ).not.toBeNull();
  });

  it('removes the icon when requested', async () => {
    server.products.get('mytoken')!.profile.iconURL = '/p/mytoken/assets/icon-abcdef012345.png';
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(screen.getByRole('button', { name: '编辑产品信息' }));
    const dialog = await screen.findByRole('dialog', { name: '编辑产品信息' });
    expect(document.querySelector('img[src="/p/mytoken/assets/icon-abcdef012345.png"]')).not.toBeNull();

    await user.click(within(dialog).getByRole('button', { name: '移除图标' }));
    expect(within(dialog).getByText(/保存后移除图标/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(await screen.findByText('产品信息已保存，公开页已重新生成')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑产品信息' })).toBeNull());

    expect(
      server.calls.some(
        (call) => call.method === 'DELETE' && call.path === '/products/mytoken/icon',
      ),
    ).toBe(true);
    expect(document.querySelector('img[src="/p/mytoken/assets/icon-abcdef012345.png"]')).toBeNull();
  });
});

describe('theme, product switch and logout', () => {
  it('switches appearance, products and logs out', async () => {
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
          assets: [
            {
              arch: 'arm64',
              filename: 'Demo-1.0.0-arm64.dmg',
              url: '/files/demo/mac/stable/1.0.0/Demo-1.0.0-arm64.dmg',
              sha256: 'f'.repeat(64),
              size: 1_000_000,
            },
          ],
        }),
      ],
    });
    const user = userEvent.setup();
    await loginAs(user);

    expect(screen.queryByText('外观')).toBeNull();
    expect(screen.getByRole('group', { name: '界面外观' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: '深色' }));
    expect(document.documentElement).toHaveAttribute('data-theme', 'dark');
    expect(window.localStorage.getItem('dist-admin-theme')).toBe('dark');
    await user.click(screen.getByRole('button', { name: '浅色' }));
    expect(document.documentElement).toHaveAttribute('data-theme', 'light');
    await user.click(screen.getByRole('button', { name: '跟随系统' }));
    expect(document.documentElement).not.toHaveAttribute('data-theme');

    await user.click(screen.getByRole('button', { name: /MyToken.*mytoken/ }));
    const menu = await screen.findByRole('menu', { name: '切换产品' });
    await user.click(within(menu).getByRole('menuitemradio', { name: 'Demo App' }));
    expect(await screen.findByRole('button', { name: /^v1\.0\.0/ })).toBeInTheDocument();
    const sidebar = screen.getByRole('complementary', { name: '后台导航' });
    expect(screen.queryByText(/尚未填写官网或发布页链接/)).toBeNull();
    expect(within(sidebar).queryByRole('link', { name: /官网与源码/ })).toBeNull();
    expect(within(sidebar).queryByRole('link', { name: /发布页/ })).toBeNull();
    expect(within(sidebar).getByRole('link', { name: '/p/demo/' })).toHaveAttribute(
      'href',
      '/p/demo/',
    );

    await user.click(screen.getByRole('button', { name: '退出登录' }));
    expect(await screen.findByLabelText('管理口令')).toBeInTheDocument();
    expect(await screen.findByText('已退出登录')).toBeInTheDocument();
    expect(server.authenticated).toBe(false);
    expect(server.calls.some((call) => call.method === 'POST' && call.path === '/logout')).toBe(
      true,
    );
  });
});
