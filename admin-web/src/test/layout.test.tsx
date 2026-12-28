import { act, fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import {
  INSPECTOR_WIDTH_KEY,
  clampInspectorWidth,
  defaultInspectorWidth,
  inspectorBounds,
  parseStoredInspectorWidth,
  readStoredInspectorWidth,
  writeStoredInspectorWidth,
} from '../lib/layout';
import {
  createSampleAdmin,
  FakeXMLHttpRequest,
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

async function loginAs(user: User): Promise<void> {
  render(<App />);
  const input = await screen.findByLabelText('管理口令');
  await user.type(input, server.token);
  await user.click(screen.getByRole('button', { name: '登录' }));
  await screen.findByRole('button', { name: '编辑 v6.5.8（macOS · stable）' });
}

function getSeparator(): HTMLElement {
  return screen.getByRole('separator', { name: '调整详情栏宽度' });
}

function getShell(separator: HTMLElement): HTMLElement {
  return separator.closest('.shell') as HTMLElement;
}

describe('layout width helpers', () => {
  it('computes the default clamp(400px, 30vw, 460px) width', () => {
    expect(defaultInspectorWidth(1181)).toBe(400);
    expect(defaultInspectorWidth(1280)).toBe(400);
    expect(defaultInspectorWidth(1440)).toBe(432);
    expect(defaultInspectorWidth(1600)).toBe(460);
    expect(defaultInspectorWidth(1920)).toBe(460);
    expect(defaultInspectorWidth(Number.NaN)).toBe(400);
    expect(defaultInspectorWidth(0)).toBe(400);
  });

  it('keeps the draggable bounds within 360–720px, 55% viewport and the main-column minimum', () => {
    expect(inspectorBounds(1181)).toEqual({ min: 360, max: 605 });
    expect(inspectorBounds(1440)).toEqual({ min: 360, max: 720 });
    expect(inspectorBounds(1920)).toEqual({ min: 360, max: 720 });
    for (const vw of [1181, 1200, 1280, 1281, 1300, 1440, 1600, 1920]) {
      const { min, max } = inspectorBounds(vw);
      expect(min).toBe(360);
      expect(max).toBeLessThanOrEqual(720);
      expect(max).toBeLessThanOrEqual(Math.floor(vw * 0.55));
      const sidebar = vw >= 1281 ? 232 : 208;
      expect(vw - max - sidebar - 8).toBeGreaterThanOrEqual(360);
    }
  });

  it('clamps requested widths to the effective bounds', () => {
    expect(clampInspectorWidth(100, 1440)).toBe(360);
    expect(clampInspectorWidth(600, 1440)).toBe(600);
    expect(clampInspectorWidth(9999, 1440)).toBe(720);
    expect(clampInspectorWidth(9999, 1181)).toBe(605);
    expect(clampInspectorWidth(9999, 1281)).toBe(681);
    expect(clampInspectorWidth(Number.NaN, 1440)).toBe(432);
  });

  it('parses stored widths and falls back on non-numeric or out-of-range values', () => {
    expect(parseStoredInspectorWidth(null)).toBeNull();
    expect(parseStoredInspectorWidth(undefined)).toBeNull();
    expect(parseStoredInspectorWidth('')).toBeNull();
    expect(parseStoredInspectorWidth('   ')).toBeNull();
    expect(parseStoredInspectorWidth('abc')).toBeNull();
    expect(parseStoredInspectorWidth('NaN')).toBeNull();
    expect(parseStoredInspectorWidth('Infinity')).toBeNull();
    expect(parseStoredInspectorWidth('-1')).toBeNull();
    expect(parseStoredInspectorWidth('359')).toBeNull();
    expect(parseStoredInspectorWidth('721')).toBeNull();
    expect(parseStoredInspectorWidth('360')).toBe(360);
    expect(parseStoredInspectorWidth('500')).toBe(500);
    expect(parseStoredInspectorWidth('720')).toBe(720);
    expect(parseStoredInspectorWidth(' 500.4 ')).toBe(500);
  });

  it('reads and writes the UI preference in localStorage', () => {
    writeStoredInspectorWidth(480);
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('480');
    expect(readStoredInspectorWidth()).toBe(480);
    writeStoredInspectorWidth(null);
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBeNull();
    expect(readStoredInspectorWidth()).toBeNull();
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, 'bogus');
    expect(readStoredInspectorWidth()).toBeNull();
  });

  it('tolerates unavailable localStorage', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    expect(readStoredInspectorWidth()).toBeNull();
    expect(() => writeStoredInspectorWidth(500)).not.toThrow();
    expect(() => writeStoredInspectorWidth(null)).not.toThrow();
  });
});

describe('resizable inspector separator', () => {
  it('renders an accessible separator in the wide three-pane layout with the default width', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);

    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-orientation', 'vertical');
    expect(separator).toHaveAttribute('aria-valuemin', '360');
    expect(separator).toHaveAttribute('aria-valuemax', '720');
    expect(separator).toHaveAttribute('aria-valuenow', '432');
    expect(separator).toHaveAttribute('aria-valuetext', '432px');
    expect(separator).toHaveAttribute('tabindex', '0');
    expect(separator.getAttribute('title')).toContain('拖动调整详情栏宽度');
    const shell = getShell(separator);
    expect(shell).toHaveClass('shell-resizable');
    expect(shell.style.getPropertyValue('--insp-w')).toBe('');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBeNull();
  });

  it.each([
    [1440, 432],
    [1920, 460],
  ])('uses the default clamp width at %ipx (%ipx)', async (width, expected) => {
    setViewportWidth(width);
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-valuenow', String(expected));
    expect(separator).toHaveAttribute('aria-valuemin', '360');
    expect(separator).toHaveAttribute('aria-valuemax', '720');
  });

  it('widens with ArrowLeft and narrows with ArrowRight by 16px and clamps with Home/End', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    const shell = getShell(separator);
    separator.focus();
    expect(separator).toHaveFocus();

    await user.keyboard('{ArrowLeft}');
    expect(separator).toHaveAttribute('aria-valuenow', '448');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('448');
    expect(shell.style.getPropertyValue('--insp-w')).toBe('448px');

    await user.keyboard('{ArrowRight}');
    expect(separator).toHaveAttribute('aria-valuenow', '432');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('432');

    await user.keyboard('{ArrowRight}');
    expect(separator).toHaveAttribute('aria-valuenow', '416');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('416');

    await user.keyboard('{Home}');
    expect(separator).toHaveAttribute('aria-valuenow', '360');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('360');

    await user.keyboard('{ArrowRight}');
    expect(separator).toHaveAttribute('aria-valuenow', '360');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('360');

    await user.keyboard('{End}');
    expect(separator).toHaveAttribute('aria-valuenow', '720');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('720');

    await user.keyboard('{ArrowLeft}');
    expect(separator).toHaveAttribute('aria-valuenow', '720');
    expect(shell.style.getPropertyValue('--insp-w')).toBe('720px');
  });

  it('drags 1:1 with pointer events, clamps, toggles the body class and persists on pointerup', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    const shell = getShell(separator);

    fireEvent.pointerDown(separator, { pointerId: 1, button: 0, clientX: 1000 });
    expect(document.body).toHaveClass('is-resizing-inspector');
    expect(separator).toHaveClass('is-dragging');

    fireEvent.pointerMove(window, { pointerId: 1, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '532');
    expect(shell.style.getPropertyValue('--insp-w')).toBe('532px');
    expect(separator).toHaveTextContent('532px');
    // Dragging previews live but only persists once the drag ends.
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBeNull();

    fireEvent.pointerMove(window, { pointerId: 1, clientX: 0 });
    expect(separator).toHaveAttribute('aria-valuenow', '720');

    fireEvent.pointerMove(window, { pointerId: 1, clientX: 2000 });
    expect(separator).toHaveAttribute('aria-valuenow', '360');

    fireEvent.pointerMove(window, { pointerId: 1, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '532');

    fireEvent.pointerUp(window, { pointerId: 1, clientX: 900 });
    expect(document.body).not.toHaveClass('is-resizing-inspector');
    expect(separator).not.toHaveClass('is-dragging');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('532');
    expect(separator).toHaveAttribute('aria-valuenow', '532');
  });

  it('ignores pointer moves from other pointers while dragging', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    fireEvent.pointerDown(separator, { pointerId: 1, button: 0, clientX: 1000 });
    fireEvent.pointerMove(window, { pointerId: 2, clientX: 500 });
    expect(separator).toHaveAttribute('aria-valuenow', '432');
    fireEvent.pointerUp(window, { pointerId: 2, clientX: 500 });
    expect(document.body).toHaveClass('is-resizing-inspector');
    fireEvent.pointerUp(window, { pointerId: 1, clientX: 500 });
    expect(document.body).not.toHaveClass('is-resizing-inspector');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBeNull();
  });

  it('cancels an in-progress drag with Escape and restores the persisted width', async () => {
    setViewportWidth(1440);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '500');
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-valuenow', '500');

    fireEvent.pointerDown(separator, { pointerId: 1, button: 0, clientX: 1000 });
    fireEvent.pointerMove(window, { pointerId: 1, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '600');
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(separator).toHaveAttribute('aria-valuenow', '500');
    expect(document.body).not.toHaveClass('is-resizing-inspector');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('500');

    fireEvent.pointerUp(window, { pointerId: 1, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '500');
  });

  it('resets to the default width and clears storage on double click', async () => {
    setViewportWidth(1440);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '500');
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    const shell = getShell(separator);
    expect(separator).toHaveAttribute('aria-valuenow', '500');
    expect(shell.style.getPropertyValue('--insp-w')).toBe('500px');

    await user.dblClick(separator);
    expect(separator).toHaveAttribute('aria-valuenow', '432');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBeNull();
    expect(shell.style.getPropertyValue('--insp-w')).toBe('');
  });

  it('restores a stored width on mount', async () => {
    setViewportWidth(1440);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '500');
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-valuenow', '500');
    expect(getShell(separator).style.getPropertyValue('--insp-w')).toBe('500px');
  });

  it.each(['abc', '0', '-10', '359', '721', 'NaN', ''])(
    'falls back to the default width for invalid stored value %j',
    async (raw) => {
      setViewportWidth(1440);
      window.localStorage.setItem(INSPECTOR_WIDTH_KEY, raw);
      const user = userEvent.setup();
      await loginAs(user);
      const separator = getSeparator();
      expect(separator).toHaveAttribute('aria-valuenow', '432');
      expect(getShell(separator).style.getPropertyValue('--insp-w')).toBe('');
    },
  );

  it('tolerates blocked localStorage in the workspace', async () => {
    setViewportWidth(1440);
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-valuenow', '432');
    separator.focus();
    await user.keyboard('{ArrowLeft}');
    expect(separator).toHaveAttribute('aria-valuenow', '448');
    fireEvent.doubleClick(separator);
    expect(separator).toHaveAttribute('aria-valuenow', '432');
  });

  it('clamps stored overrides to the 1181px bounds and appends the effective width', async () => {
    setViewportWidth(1181);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '720');
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-valuemin', '360');
    expect(separator).toHaveAttribute('aria-valuemax', '605');
    expect(separator).toHaveAttribute('aria-valuenow', '605');
    expect(getShell(separator).style.getPropertyValue('--insp-w')).toBe('605px');

    fireEvent.doubleClick(separator);
    expect(separator).toHaveAttribute('aria-valuenow', '400');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBeNull();
    expect(getShell(separator).style.getPropertyValue('--insp-w')).toBe('');
  });

  it('does not render the separator at 1180px or narrower and re-evaluates on resize', async () => {
    setViewportWidth(1180);
    const user = userEvent.setup();
    await loginAs(user);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.querySelector('.shell')).not.toHaveClass('shell-resizable');

    setViewportWidth(1440);
    expect(screen.getByRole('separator', { name: '调整详情栏宽度' })).toBeInTheDocument();
    expect(document.querySelector('.shell')).toHaveClass('shell-resizable');

    setViewportWidth(1000);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.querySelector('.shell')).not.toHaveClass('shell-resizable');
  });

  it('omits the separator on analytics and storage views and restores it on releases', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);
    expect(getSeparator()).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: '数据统计' }));
    expect(await screen.findByRole('heading', { name: '数据统计' })).toBeInTheDocument();
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.querySelector('.shell')).toHaveClass('shell-analytics');

    await user.click(screen.getByRole('button', { name: '存储与清理' }));
    expect(await screen.findByRole('heading', { name: '存储与清理' })).toBeInTheDocument();
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.querySelector('.shell')).toHaveClass('shell-storage');

    await user.click(screen.getByRole('button', { name: /^版本/ }));
    expect(await screen.findByRole('heading', { name: '版本' })).toBeInTheDocument();
    expect(getSeparator()).toBeInTheDocument();
    expect(document.querySelector('.shell')).toHaveClass('shell-resizable');
  });
});

describe('wide workspace shell', () => {
  it('renders the full-width shell with deduplicated sidebar, topbar status and pencil edit entry', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);

    const shell = document.querySelector('.shell') as HTMLElement;
    expect(shell).toHaveClass('shell-resizable');
    expect(shell.parentElement).toBe(document.querySelector('.admin-window'));

    const sidebar = screen.getByRole('complementary', { name: '后台导航' });
    expect(sidebar.querySelector('.side-product')).toBeNull();
    expect(within(sidebar).queryByRole('button', { name: /上传安装包/ })).toBeNull();
    expect(within(sidebar).queryByRole('button', { name: '编辑产品信息' })).toBeNull();
    expect(within(sidebar).queryByText(/尚未填写官网或发布页链接/)).toBeNull();
    expect(within(sidebar).queryByText('MyToken')).toBeNull();
    const websiteLink = within(sidebar).getByRole('link', { name: '官网与源码' });
    expect(websiteLink).toHaveAttribute('target', '_blank');
    expect(websiteLink).toHaveAttribute('rel', 'noopener noreferrer');
    expect(websiteLink.getAttribute('title')).toContain('官网与源码');
    const releasesLink = within(sidebar).getByRole('link', { name: '发布页' });
    expect(releasesLink).toHaveAttribute('target', '_blank');
    expect(releasesLink).toHaveAttribute('rel', 'noopener noreferrer');
    const publicSideLink = within(sidebar).getByRole('link', { name: '/p/mytoken/' });
    expect(publicSideLink).toHaveAttribute('href', '/p/mytoken/');
    expect(publicSideLink).toHaveAttribute('rel', 'noopener noreferrer');

    const titlebar = document.querySelector('.titlebar') as HTMLElement;
    const productButton = within(titlebar).getByRole('button', { name: /MyToken.*mytoken/ });
    const editButton = within(titlebar).getByRole('button', { name: '编辑产品信息' });
    expect(editButton).toHaveAttribute('title', '编辑产品信息');
    expect(productButton.contains(editButton)).toBe(false);
    expect(editButton.parentElement).toBe(productButton.parentElement);
    expect(editButton.querySelector('svg')).toHaveAttribute('aria-hidden', 'true');
    editButton.focus();
    expect(editButton).toHaveFocus();
    productButton.focus();
    expect(productButton).toHaveFocus();

    const publicLink = within(titlebar).getByRole('link', { name: '打开公开页' });
    expect(publicLink).toHaveAttribute('href', '/p/mytoken/');
    expect(publicLink).toHaveAttribute('target', '_blank');
    expect(publicLink).toHaveAttribute('rel', 'noopener noreferrer');
    expect(publicLink.querySelector('svg')).toHaveAttribute('aria-hidden', 'true');

    const status = titlebar.querySelector('.tb-status');
    expect(status).not.toBeNull();
    expect(status?.getAttribute('title')).toBe(
      `已连接 · ${window.location.host}，会话至 2026-12-25 08:00 UTC`,
    );
    expect(status?.querySelector('.dot-green')).toHaveAttribute('aria-hidden', 'true');
    expect(status?.querySelector('.visually-hidden')).toHaveTextContent(
      `已连接 · ${window.location.host}，会话至 2026-12-25 08:00 UTC`,
    );
    expect(titlebar.querySelector('.tb-center')).toBeNull();

    await user.click(editButton);
    expect(await screen.findByRole('dialog', { name: '编辑产品信息' })).toBeInTheDocument();
  });

  it('does not render the pencil or separator when there are no products', async () => {
    setViewportWidth(1440);
    server.products.clear();
    const user = userEvent.setup();
    render(<App />);
    const input = await screen.findByLabelText('管理口令');
    await user.type(input, server.token);
    await user.click(screen.getByRole('button', { name: '登录' }));
    expect(await screen.findByRole('heading', { name: '尚未配置产品' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: '编辑产品信息' })).toBeNull();
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(screen.getByRole('button', { name: '新增产品' })).toBeInTheDocument();
  });
});
