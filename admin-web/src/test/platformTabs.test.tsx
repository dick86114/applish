import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import { computeRowMenuPosition } from '../components/RowMenu';
import {
  createSampleAdmin,
  FakeXMLHttpRequest,
  makeRelease,
  type FakeAdminServer,
} from './fakeAdmin';

let server: FakeAdminServer;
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
  setViewportWidth(1440);
});

afterEach(() => {
  document.body.classList.remove('is-resizing-inspector');
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    writable: true,
    value: INITIAL_VIEWPORT_WIDTH,
  });
});

type User = ReturnType<typeof userEvent.setup>;

async function loginAs(user: User, tabName: RegExp = /^macOS/): Promise<void> {
  render(<App />);
  const input = await screen.findByLabelText('管理口令');
  await user.type(input, server.token);
  await user.click(screen.getByRole('button', { name: '登录' }));
  await screen.findByRole('tab', { name: tabName });
}

function getTab(name: RegExp): HTMLElement {
  return within(screen.getByRole('tablist', { name: '平台' })).getByRole('tab', { name });
}

describe('platform tabs', () => {
  it('derives tabs from release data and adds a tab for unknown platforms', async () => {
    // Unknown platforms are sorted after the known ones regardless of the
    // order they appear in the release array.
    server.products.get('mytoken')!.releases.unshift(
      makeRelease({
        platform: 'linux',
        channel: 'stable',
        version: '1.0.0',
        isLatest: true,
      }),
    );
    const user = userEvent.setup();
    await loginAs(user);

    const tabs = screen.getByRole('tablist', { name: '平台' });
    const allTabs = within(tabs).getAllByRole('tab');
    expect(allTabs.map((tab) => tab.textContent)).toEqual(['macOS3', 'Android3', 'linux1']);
    const linuxTab = getTab(/^linux/);
    expect(linuxTab.querySelector('svg')).toHaveAttribute('aria-hidden', 'true');
    expect(linuxTab).toHaveAttribute('aria-selected', 'false');
    expect(linuxTab).toHaveAttribute('aria-controls');
    expect(linuxTab).toHaveAttribute('tabindex', '-1');

    await user.click(linuxTab);
    expect(linuxTab).toHaveAttribute('aria-selected', 'true');
    expect(linuxTab).toHaveAttribute('tabindex', '0');
    const panel = document.getElementById(linuxTab.getAttribute('aria-controls') as string)!;
    expect(panel).toHaveAttribute('role', 'tabpanel');
    expect(panel).toHaveAttribute('aria-labelledby', linuxTab.id);
    expect(panel).not.toHaveAttribute('hidden');
    expect(within(panel).getByRole('button', { name: /^v1\.0\.0/ })).toBeInTheDocument();
    // Unknown platform only has one channel, so the filter is hidden.
    expect(screen.queryByRole('button', { name: '全部通道' })).toBeNull();
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v1.0.0' })).toBeInTheDocument();
    expect(within(inspector).getByText('linux')).toBeInTheDocument();
  });

  it('selects the first platform when macOS is absent and keeps the inspector in the visible platform', async () => {
    const product = server.products.get('mytoken')!;
    product.releases = [
      makeRelease({
        platform: 'android',
        channel: 'stable',
        version: '6.5.7',
        versionCode: 6507,
        isLatest: true,
      }),
      makeRelease({
        platform: 'android',
        channel: 'stable',
        version: '6.5.6',
        versionCode: 6506,
      }),
    ];
    const user = userEvent.setup();
    await loginAs(user, /^Android/);

    expect(screen.queryByRole('tab', { name: /^macOS/ })).toBeNull();
    const androidTab = getTab(/^Android/);
    expect(androidTab).toHaveAttribute('aria-selected', 'true');
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.7' })).toBeInTheDocument();
    expect(within(inspector).getByText('versionCode 6507')).toBeInTheDocument();
  });

  it('supports roving tabindex and Arrow/Home/End keyboard navigation across tabs', async () => {
    server.products.get('mytoken')!.releases.push(
      makeRelease({ platform: 'linux', channel: 'stable', version: '1.0.0' }),
    );
    const user = userEvent.setup();
    await loginAs(user);

    const macTab = getTab(/^macOS/);
    const androidTab = getTab(/^Android/);
    const linuxTab = getTab(/^linux/);
    macTab.focus();
    expect(macTab).toHaveFocus();

    await user.keyboard('{ArrowRight}');
    expect(androidTab).toHaveAttribute('aria-selected', 'true');
    expect(androidTab).toHaveFocus();
    expect(macTab).toHaveAttribute('tabindex', '-1');

    await user.keyboard('{ArrowRight}');
    expect(linuxTab).toHaveAttribute('aria-selected', 'true');
    expect(linuxTab).toHaveFocus();
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v1.0.0' })).toBeInTheDocument();

    await user.keyboard('{ArrowRight}');
    expect(macTab).toHaveAttribute('aria-selected', 'true');
    expect(macTab).toHaveFocus();

    await user.keyboard('{End}');
    expect(linuxTab).toHaveFocus();
    await user.keyboard('{Home}');
    expect(macTab).toHaveFocus();
    await user.keyboard('{ArrowLeft}');
    expect(linuxTab).toHaveFocus();
  });

  it('updates the inspector to the new platform default when switching and to the row selected afterwards', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    let inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.8' })).toBeInTheDocument();
    expect(within(inspector).getByText('macOS')).toBeInTheDocument();

    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.8' })).toBeInTheDocument();
    expect(within(inspector).getByText('Android')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /^v6\.5\.7/ }));
    inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.7' })).toBeInTheDocument();
    expect(within(inspector).getByText('versionCode 6507')).toBeInTheDocument();

    // Switching back to macOS moves the selection (and inspector) to the macOS default.
    await user.click(screen.getByRole('tab', { name: /^macOS/ }));
    inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.8' })).toBeInTheDocument();
    expect(within(inspector).getByText('macOS')).toBeInTheDocument();
    expect(within(inspector).queryByText('versionCode 6507')).toBeNull();
  });

  it('hides the channel filter for single-channel platforms and filters multi-channel platforms', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    expect(screen.queryByRole('button', { name: '全部通道' })).toBeNull();
    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    const all = screen.getByRole('button', { name: '全部通道' });
    expect(all).toHaveTextContent('全部');
    expect(all).toHaveAttribute('aria-pressed', 'true');
    const stable = screen.getByRole('button', { name: 'stable' });
    const beta = screen.getByRole('button', { name: 'beta' });
    expect(stable).toHaveAttribute('aria-pressed', 'false');

    await user.click(beta);
    expect(beta).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByText('v6.4.7-preview.1')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();
    expect(screen.queryByRole('button', { name: /^v6\.5\.7/ })).toBeNull();

    await user.click(stable);
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^v6\.4\.7-preview\.1/ })).toBeNull();
  });

  it('resets the channel filter to 全部通道 when switching platforms', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    await user.click(screen.getByRole('button', { name: 'beta' }));
    expect(screen.getByRole('button', { name: 'beta' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();

    // macOS has one channel, so the chip group is hidden while there.
    await user.click(screen.getByRole('tab', { name: /^macOS/ }));
    expect(screen.queryByRole('button', { name: '全部通道' })).toBeNull();

    // Returning to Android starts from 全部 instead of restoring beta.
    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    expect(screen.getByRole('button', { name: '全部通道' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByRole('button', { name: 'beta' })).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();
    expect(screen.getByText('v6.4.7-preview.1')).toBeInTheDocument();

    // Keyboard tab switching resets it the same way.
    await user.click(screen.getByRole('button', { name: 'beta' }));
    const androidTab = screen.getByRole('tab', { name: /^Android/ });
    androidTab.focus();
    await user.keyboard('{Home}');
    expect(screen.getByRole('tab', { name: /^macOS/ })).toHaveFocus();
    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    expect(screen.getByRole('button', { name: '全部通道' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByRole('button', { name: 'beta' })).toHaveAttribute('aria-pressed', 'false');
  });

  it('collapses search behind an icon, focuses on open, filters and clears with Esc', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    const toggle = screen.getByRole('button', { name: '搜索版本' });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByLabelText('搜索版本或文件名')).toBeNull();

    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    const input = screen.getByLabelText('搜索版本或文件名');
    expect(input).toHaveFocus();
    await user.type(input, '6.5.7');
    expect(screen.getByRole('button', { name: /^v6\.5\.7/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^v6\.5\.8/ })).toBeNull();

    await user.keyboard('{Escape}');
    expect(screen.queryByLabelText('搜索版本或文件名')).toBeNull();
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(toggle).toHaveFocus();
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();

    // Matching by asset filename still works after reopening (query was cleared).
    await user.click(toggle);
    const reopened = screen.getByLabelText('搜索版本或文件名');
    expect(reopened).toHaveValue('');
    await user.type(reopened, 'android.apk');
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();
  });

  it('shows an inline filter-empty state with a clear button and no legacy footer', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    await user.click(screen.getByRole('button', { name: 'beta' }));
    await user.click(screen.getByRole('button', { name: '搜索版本' }));
    await user.type(screen.getByLabelText('搜索版本或文件名'), 'does-not-exist');

    expect(screen.getByRole('heading', { name: '没有符合条件的版本' })).toBeInTheDocument();
    expect(screen.queryByText(/共 \d+ 条记录/)).toBeNull();
    expect(document.querySelector('.list-foot')).toBeNull();
    expect(document.querySelector('.vgroup-head')).toBeNull();

    await user.click(screen.getByRole('button', { name: '清除筛选' }));
    expect(screen.getByLabelText('搜索版本或文件名')).toHaveValue('');
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();
    expect(screen.getByText('v6.4.7-preview.1')).toBeInTheDocument();
  });

  it('keeps the global upload empty state when there are no releases at all', async () => {
    server.products.get('mytoken')!.releases = [];
    const user = userEvent.setup();
    render(<App />);
    const input = await screen.findByLabelText('管理口令');
    await user.type(input, server.token);
    await user.click(screen.getByRole('button', { name: '登录' }));
    expect(await screen.findByRole('heading', { name: '暂无版本记录' })).toBeInTheDocument();
    expect(screen.queryByRole('tablist', { name: '平台' })).toBeNull();
    expect(screen.getAllByRole('button', { name: '上传新安装包' })).toHaveLength(2);
    expect(screen.getByRole('heading', { name: '选择版本' })).toBeInTheDocument();
  });
});

describe('release rows and row menu', () => {
  it('renders compact dates, status badges and only download + more actions per row', async () => {
    server.products.get('mytoken')!.releases[0].mandatory = true;
    const user = userEvent.setup();
    await loginAs(user);

    const latestRow = screen.getByRole('button', { name: /^v6\.5\.8/ }).closest('li') as HTMLElement;
    expect(latestRow.querySelector('.v-date')).toHaveTextContent('12-23');
    expect(latestRow.querySelector('.v-date')).toHaveAttribute('title', '2026-12-23 10:15 UTC');
    const latestBadge = within(latestRow).getByText('latest', { selector: '.badge' });
    expect(latestBadge.querySelector('svg')).not.toBeNull();
    expect(latestBadge).toHaveAttribute('title', '当前 latest');
    const mandatoryBadge = within(latestRow).getByText('强制更新', { selector: '.badge' });
    expect(mandatoryBadge).toHaveAttribute('title', '客户端将要求用户必须更新到此版本');
    expect(mandatoryBadge.querySelector('svg')).not.toBeNull();
    // Stable rows omit a redundant stable badge.
    expect(within(latestRow).queryByText('stable', { selector: '.badge' })).toBeNull();
    // The row only keeps the icon download action and the ⋯ menu trigger.
    const rowButtons = Array.from(latestRow.querySelectorAll<HTMLElement>('.v-actions > *'));
    expect(rowButtons).toHaveLength(2);
    expect(rowButtons[0].tagName).toBe('A');
    expect(rowButtons[1]).toHaveAttribute('aria-haspopup', 'menu');

    // The header upload button keeps the accessible name compatible with existing tests.
    const upload = screen.getByRole('button', { name: '上传新安装包' });
    expect(upload).toHaveTextContent('上传安装包');
  });

  it('renders the row menu in a portal with fixed positioning, keyboard navigation, Esc and outside-click focus restore', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    const trigger = screen.getByRole('button', { name: '更多操作 v6.5.8（macOS · stable）' });
    expect(trigger).toHaveAttribute('aria-haspopup', 'menu');
    expect(trigger).toHaveAttribute('aria-expanded', 'false');
    await user.click(trigger);

    const menu = await screen.findByRole('menu');
    expect(trigger).toHaveAttribute('aria-expanded', 'true');
    expect(menu.parentElement).toBe(document.body);
    expect(menu).toHaveClass('row-menu');
    expect(menu.style.position).toBe('fixed');
    expect(menu.style.top).not.toBe('');
    expect(menu.style.left).not.toBe('');
    // The menu is portalled outside the list scroll container so it cannot be clipped.
    expect(menu.closest('.list-scroll')).toBeNull();

    const items = within(menu).getAllByRole('menuitem');
    expect(items.map((item) => item.getAttribute('aria-label'))).toEqual([
      '编辑 v6.5.8（macOS · stable）',
      '发布说明 v6.5.8（macOS · stable）',
      '查看下载页 v6.5.8（macOS · stable）',
    ]);
    expect(items[0]).toHaveFocus();

    await user.keyboard('{ArrowDown}');
    expect(items[1]).toHaveFocus();
    await user.keyboard('{End}');
    expect(items[2]).toHaveFocus();
    await user.keyboard('{ArrowDown}');
    expect(items[0]).toHaveFocus();
    await user.keyboard('{ArrowUp}');
    expect(items[2]).toHaveFocus();
    await user.keyboard('{Home}');
    expect(items[0]).toHaveFocus();

    // Tab restores the trigger before the browser advances focus from it.
    fireEvent.keyDown(document, { key: 'Tab' });
    expect(screen.queryByRole('menu')).toBeNull();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    expect(await screen.findByRole('menu')).toBeInTheDocument();
    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
    expect(screen.queryByRole('menu')).toBeNull();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    expect(await screen.findByRole('menu')).toBeInTheDocument();
    await user.keyboard('{Escape}');
    expect(screen.queryByRole('menu')).toBeNull();
    expect(trigger).toHaveAttribute('aria-expanded', 'false');
    expect(trigger).toHaveFocus();

    // Outside mousedown on a non-focusable blank area prevents the browser's
    // default focus correction and returns focus to the trigger.
    await user.click(trigger);
    expect(await screen.findByRole('menu')).toBeInTheDocument();
    const blank = document.querySelector('.list-scroll') as HTMLElement;
    const blankDown = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
    blank.dispatchEvent(blankDown);
    expect(blankDown.defaultPrevented).toBe(true);
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull());
    expect(trigger).toHaveFocus();

    // Outside mousedown on a focusable control closes without preventing its
    // default focus transfer.
    await user.click(trigger);
    expect(await screen.findByRole('menu')).toBeInTheDocument();
    const searchToggle = screen.getByRole('button', { name: '搜索版本' });
    const focusableDown = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
    searchToggle.dispatchEvent(focusableDown);
    expect(focusableDown.defaultPrevented).toBe(false);
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull());
  });

  it('closes the menu and restores focus when the trigger scrolls fully out of the viewport', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    const trigger = screen.getByRole('button', { name: '更多操作 v6.5.8（macOS · stable）' });
    await user.click(trigger);
    expect(await screen.findByRole('menu')).toBeInTheDocument();
    const spy = vi.spyOn(trigger, 'getBoundingClientRect').mockReturnValue({
      top: -120,
      bottom: -80,
      left: 0,
      right: 40,
      width: 40,
      height: 40,
      x: 0,
      y: -120,
      toJSON: () => ({}),
    } as DOMRect);
    fireEvent.scroll(window);
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull());
    expect(trigger).toHaveFocus();
    spy.mockRestore();
  });

  it('returns focus to the menu trigger when a set-current confirmation is cancelled', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    const trigger = screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' });
    await user.click(trigger);
    const menu = await screen.findByRole('menu');
    await user.click(
      within(menu).getByRole('menuitem', { name: '设为当前 v6.5.6（macOS · stable）' }),
    );
    const dialog = await screen.findByRole('dialog', { name: '设为当前版本' });
    await user.click(within(dialog).getByRole('button', { name: '取消' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '设为当前版本' })).toBeNull());
    expect(trigger).toHaveFocus();
  });

  it('computes menu placement below, flips above near the bottom, and clamps to the viewport', () => {
    expect(computeRowMenuPosition({ top: 100, bottom: 134, right: 400 }, 3, 1200, 900)).toEqual({
      top: 138,
      left: 196,
    });
    // Near the bottom edge the menu flips above the trigger.
    expect(computeRowMenuPosition({ top: 820, bottom: 854, right: 400 }, 4, 1200, 900)).toEqual({
      top: 820 - (4 * 38 + 12) - 4,
      left: 196,
    });
    // Right edge overflow is clamped to the right margin.
    expect(computeRowMenuPosition({ top: 100, bottom: 134, right: 1199 }, 2, 1200, 900).left).toBe(
      1200 - 204 - 8,
    );
    expect(computeRowMenuPosition({ top: 100, bottom: 134, right: 50 }, 2, 1200, 900).left).toBe(8);
    // Every branch stays inside all four viewport margins, including when the
    // trigger itself has scrolled above or below the viewport.
    const cases: Array<{
      rect: { top: number; bottom: number; right: number };
      count: number;
      vw: number;
      vh: number;
    }> = [
      { rect: { top: -100, bottom: -60, right: 500 }, count: 4, vw: 1200, vh: 420 },
      { rect: { top: 360, bottom: 400, right: 500 }, count: 4, vw: 1200, vh: 420 },
      { rect: { top: 100, bottom: 134, right: 1200 }, count: 6, vw: 1024, vh: 420 },
      { rect: { top: 220, bottom: 252, right: 320 }, count: 4, vw: 320, vh: 280 },
    ];
    for (const item of cases) {
      const pos = computeRowMenuPosition(item.rect, item.count, item.vw, item.vh);
      const menuHeight = Math.min(360, item.count * 38 + 12);
      expect(pos.top).toBeGreaterThanOrEqual(8);
      expect(pos.left).toBeGreaterThanOrEqual(8);
      expect(pos.top + menuHeight).toBeLessThanOrEqual(item.vh - 8);
      expect(pos.left + 204).toBeLessThanOrEqual(item.vw - 8);
    }
    // Tiny viewport still stays inside the margins.
    const tiny = computeRowMenuPosition({ top: 100, bottom: 134, right: 300 }, 8, 320, 240);
    expect(tiny.top).toBeGreaterThanOrEqual(8);
    expect(tiny.left).toBeGreaterThanOrEqual(8);
    expect(tiny.left + 204).toBeLessThanOrEqual(320 - 8);
  });

  it('closes the menu and focuses the row notes when choosing 编辑更新日志', async () => {
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.6（macOS · stable）' }));
    const menu = await screen.findByRole('menu');
    await user.click(within(menu).getByRole('menuitem', { name: '编辑 v6.5.6（macOS · stable）' }));
    expect(screen.queryByRole('menu')).toBeNull();
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    expect(within(inspector).getByRole('heading', { name: 'v6.5.6' })).toBeInTheDocument();
    await waitFor(() => expect(within(inspector).getByLabelText('更新日志')).toHaveFocus());
  });
});
