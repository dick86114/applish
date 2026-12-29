import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import {
  INSPECTOR_ELEMENT_ID,
  INSPECTOR_WIDTH_KEY,
  clampInspectorWidth,
  defaultInspectorWidth,
  inspectorBounds,
  inspectorLayoutModeFor,
  parseStoredInspectorWidth,
  readStoredInspectorWidth,
  sidebarWidthFor,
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
  await screen.findByRole('tab', { name: /^macOS/ });
}

function getSeparator(): HTMLElement {
  return screen.getByRole('separator', { name: '调整详情栏宽度' });
}

function getShell(separator: HTMLElement): HTMLElement {
  return separator.closest('.shell') as HTMLElement;
}

describe('layout width helpers', () => {
  it('maps viewport widths to three-pane, drawer and stacked inspector modes', () => {
    expect(inspectorLayoutModeFor(1920)).toBe('three-pane');
    expect(inspectorLayoutModeFor(1181)).toBe('three-pane');
    expect(inspectorLayoutModeFor(1180)).toBe('drawer');
    expect(inspectorLayoutModeFor(1024)).toBe('drawer');
    expect(inspectorLayoutModeFor(769)).toBe('drawer');
    expect(inspectorLayoutModeFor(768)).toBe('stacked');
    expect(inspectorLayoutModeFor(390)).toBe('stacked');
  });

  it('computes the default clamp(400px, 30vw, 460px) width', () => {
    expect(defaultInspectorWidth(1181)).toBe(400);
    expect(defaultInspectorWidth(1280)).toBe(400);
    expect(defaultInspectorWidth(1440)).toBe(432);
    expect(defaultInspectorWidth(1600)).toBe(460);
    expect(defaultInspectorWidth(1920)).toBe(460);
    expect(defaultInspectorWidth(Number.NaN)).toBe(400);
    expect(defaultInspectorWidth(0)).toBe(400);
  });

  it('keeps draggable bounds within 360–720px, 55% viewport and the 480px main-column minimum', () => {
    expect(sidebarWidthFor(1281)).toBe(232);
    expect(sidebarWidthFor(1280)).toBe(208);
    expect(sidebarWidthFor(1181)).toBe(208);
    expect(sidebarWidthFor(1180)).toBe(196);
    expect(inspectorBounds(1181)).toEqual({ min: 360, max: 485 });
    expect(inspectorBounds(1182)).toEqual({ min: 360, max: 486 });
    expect(inspectorBounds(1280)).toEqual({ min: 360, max: 584 });
    expect(inspectorBounds(1281)).toEqual({ min: 360, max: 561 });
    expect(inspectorBounds(1309)).toEqual({ min: 360, max: 589 });
    expect(inspectorBounds(1440)).toEqual({ min: 360, max: 720 });
    expect(inspectorBounds(1920)).toEqual({ min: 360, max: 720 });
    for (const vw of [1181, 1200, 1280, 1281, 1300, 1440, 1600, 1920]) {
      const { min, max } = inspectorBounds(vw);
      expect(min).toBe(360);
      expect(max).toBeLessThanOrEqual(720);
      expect(max).toBeLessThanOrEqual(Math.floor(vw * 0.55));
      const sidebar = vw >= 1281 ? 232 : 208;
      expect(vw - max - sidebar - 8).toBeGreaterThanOrEqual(480);
    }
  });

  it('clamps requested widths to the effective bounds', () => {
    expect(clampInspectorWidth(100, 1440)).toBe(360);
    expect(clampInspectorWidth(600, 1440)).toBe(600);
    expect(clampInspectorWidth(9999, 1440)).toBe(720);
    expect(clampInspectorWidth(9999, 1280)).toBe(584);
    expect(clampInspectorWidth(9999, 1281)).toBe(561);
    expect(clampInspectorWidth(9999, 1181)).toBe(485);
    expect(clampInspectorWidth(Number.NaN, 1440)).toBe(432);
    expect(clampInspectorWidth(Infinity, 1440)).toBe(432);
    expect(clampInspectorWidth(-Infinity, 1440)).toBe(432);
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
    expect(separator).toHaveAttribute('aria-controls', INSPECTOR_ELEMENT_ID);
    expect(separator).toHaveAttribute('tabindex', '0');
    expect(separator.getAttribute('title')).toContain('拖动调整详情栏宽度');
    expect(document.getElementById(INSPECTOR_ELEMENT_ID)).toHaveClass('inspector');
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

  it('keeps the stored width on no-op keyboard steps at clamped bounds', async () => {
    setViewportWidth(1181);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '720');
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-valuenow', '485');
    expect(separator).toHaveAttribute('aria-valuemax', '485');

    separator.focus();
    await user.keyboard('{ArrowLeft}');
    expect(separator).toHaveAttribute('aria-valuenow', '485');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('720');

    await user.keyboard('{End}');
    expect(separator).toHaveAttribute('aria-valuenow', '485');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('720');

    // The untouched 720px preference becomes effective again on a wider viewport.
    setViewportWidth(1440);
    const wideSeparator = getSeparator();
    expect(wideSeparator).toHaveAttribute('aria-valuenow', '720');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('720');

    // A no-op ArrowLeft at the 720px max still keeps storage intact.
    wideSeparator.focus();
    await user.keyboard('{ArrowLeft}');
    expect(wideSeparator).toHaveAttribute('aria-valuenow', '720');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('720');

    // A real change persists as usual.
    await user.keyboard('{ArrowRight}');
    expect(wideSeparator).toHaveAttribute('aria-valuenow', '704');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('704');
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

  it('reverts to the pre-drag width without persisting on pointercancel', async () => {
    setViewportWidth(1440);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '500');
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    expect(separator).toHaveAttribute('aria-valuenow', '500');

    fireEvent.pointerDown(separator, { pointerId: 1, button: 0, clientX: 1000 });
    fireEvent.pointerMove(window, { pointerId: 1, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '600');
    expect(separator).toHaveClass('is-dragging');
    expect(document.body).toHaveClass('is-resizing-inspector');

    // A pointercancel for another pointer is ignored while this drag is active.
    fireEvent.pointerCancel(window, { pointerId: 2, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '600');

    fireEvent.pointerCancel(window, { pointerId: 1, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '500');
    expect(separator).not.toHaveClass('is-dragging');
    expect(document.body).not.toHaveClass('is-resizing-inspector');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('500');
    expect(getShell(separator).style.getPropertyValue('--insp-w')).toBe('500px');

    fireEvent.pointerUp(window, { pointerId: 1, clientX: 900 });
    expect(separator).toHaveAttribute('aria-valuenow', '500');
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('500');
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
    expect(separator).toHaveAttribute('aria-valuemax', '485');
    expect(separator).toHaveAttribute('aria-valuenow', '485');
    expect(getShell(separator).style.getPropertyValue('--insp-w')).toBe('485px');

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

  it('omits the separator and stored width on analytics/storage and restores both on releases', async () => {
    setViewportWidth(1440);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '500');
    const user = userEvent.setup();
    await loginAs(user);
    expect(getSeparator()).toBeInTheDocument();
    expect((document.querySelector('.shell') as HTMLElement).style.getPropertyValue('--insp-w')).toBe(
      '500px',
    );

    await user.click(screen.getByRole('button', { name: '数据统计' }));
    expect(await screen.findByRole('heading', { name: '数据统计' })).toBeInTheDocument();
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.querySelector('.shell')).toHaveClass('shell-analytics');
    expect((document.querySelector('.shell') as HTMLElement).style.getPropertyValue('--insp-w')).toBe(
      '',
    );

    await user.click(screen.getByRole('button', { name: '存储与清理' }));
    expect(await screen.findByRole('heading', { name: '存储与清理' })).toBeInTheDocument();
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.querySelector('.shell')).toHaveClass('shell-storage');
    expect((document.querySelector('.shell') as HTMLElement).style.getPropertyValue('--insp-w')).toBe(
      '',
    );

    await user.click(screen.getByRole('button', { name: /^版本/ }));
    expect(await screen.findByRole('heading', { name: '版本' })).toBeInTheDocument();
    expect(getSeparator()).toBeInTheDocument();
    expect(document.querySelector('.shell')).toHaveClass('shell-resizable');
    expect((document.querySelector('.shell') as HTMLElement).style.getPropertyValue('--insp-w')).toBe(
      '500px',
    );
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('500');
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


describe('tablet inspector drawer (769–1180px)', () => {
  function queryDrawer(): HTMLElement | null {
    return screen.queryByRole('dialog', { name: '版本详情与编辑' });
  }

  function getBackdrop(): HTMLElement {
    return document.querySelector('.inspector-backdrop') as HTMLElement;
  }

  it('opens the inspector as an accessible modal drawer and restores focus when closed', async () => {
    setViewportWidth(1024);
    const user = userEvent.setup();
    await loginAs(user);

    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(queryDrawer()).toBeNull();
    expect(screen.queryByRole('complementary', { name: '版本详情与编辑' })).toBeNull();
    expect(getBackdrop()).not.toHaveClass('is-open');

    const row = screen.getByRole('button', { name: /^v6\.5\.6/ });
    await user.click(row);

    let drawer = queryDrawer() as HTMLElement;
    expect(drawer).not.toBeNull();
    expect(drawer).toHaveAttribute('aria-modal', 'true');
    expect(drawer).toHaveClass('inspector-drawer', 'is-open');
    expect(drawer).not.toHaveAttribute('aria-hidden');
    expect(getBackdrop()).toHaveClass('is-open');
    expect(within(drawer).getByRole('heading', { name: 'v6.5.6' })).toBeInTheDocument();
    const closeButton = within(drawer).getByRole('button', { name: '关闭版本详情' });
    expect(closeButton).toHaveAttribute('title', '关闭版本详情');
    expect(closeButton).toHaveFocus();
    // The list stays rendered behind the drawer while it is open.
    expect(screen.getByRole('button', { name: /^v6\.5\.8/ })).toBeInTheDocument();

    // Tab focus is trapped inside the drawer (first <-> last).
    const focusables = Array.from(
      drawer.querySelectorAll<HTMLElement>(
        'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])',
      ),
    ).filter((el) => el.tabIndex >= 0);
    const last = focusables[focusables.length - 1];
    expect(last).not.toBe(closeButton);
    last.focus();
    fireEvent.keyDown(document, { key: 'Tab' });
    expect(closeButton).toHaveFocus();
    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
    expect(last).toHaveFocus();

    await user.click(closeButton);
    expect(queryDrawer()).toBeNull();
    expect(getBackdrop()).not.toHaveClass('is-open');
    expect(row).toHaveFocus();
    expect(row).toBeVisible();

    // Escape closes and returns focus to the trigger as well.
    await user.click(row);
    drawer = queryDrawer() as HTMLElement;
    expect(closeButtonIn(drawer)).toBeInTheDocument();
    await user.keyboard('{Escape}');
    expect(queryDrawer()).toBeNull();
    expect(row).toHaveFocus();

    // Backdrop mousedown closes the drawer and restores focus.
    await user.click(row);
    expect(queryDrawer()).not.toBeNull();
    await user.click(getBackdrop());
    expect(queryDrawer()).toBeNull();
    expect(row).toHaveFocus();
  });

  function closeButtonIn(drawer: HTMLElement): HTMLElement {
    return within(drawer).getByRole('button', { name: '关闭版本详情' });
  }

  it('updates drawer content when a different release is selected and keeps form behavior', async () => {
    setViewportWidth(1040);
    const user = userEvent.setup();
    await loginAs(user);

    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    let drawer = queryDrawer() as HTMLElement;
    expect(within(drawer).getByRole('heading', { name: 'v6.5.6' })).toBeInTheDocument();
    await user.click(closeButtonIn(drawer));

    // Selecting another version on another platform tab opens the drawer with the matching inspector.
    await user.click(screen.getByRole('tab', { name: /^Android/ }));
    await user.click(screen.getByRole('button', { name: /^v6\.5\.7/ }));
    drawer = queryDrawer() as HTMLElement;
    expect(within(drawer).getByRole('heading', { name: 'v6.5.7' })).toBeInTheDocument();
    expect(within(drawer).getByText('Android')).toBeInTheDocument();
    expect(within(drawer).getByText('versionCode 6507')).toBeInTheDocument();
    expect(within(drawer).getByRole('button', { name: '复制 SHA-256' })).toBeInTheDocument();
    expect(within(drawer).getByText('版本约束与链接')).toBeInTheDocument();
    await user.click(closeButtonIn(drawer));

    // Save flows stay the same inside the drawer.
    await user.click(screen.getByRole('tab', { name: /^macOS/ }));
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    drawer = queryDrawer() as HTMLElement;
    const notes = within(drawer).getByLabelText('更新日志');
    await user.clear(notes);
    await user.type(notes, '抽屉内更新日志');
    expect(within(drawer).getByText('有未保存的更改')).toBeInTheDocument();
    const saveButton = within(drawer).getByRole('button', { name: '保存更改' });
    expect(saveButton).toBeEnabled();
    await user.click(saveButton);
    expect(await screen.findByText('已保存 v6.5.6 的更改，公开页已重新生成')).toBeInTheDocument();
    const patchCall = server.calls.find((call) => call.method === 'PATCH');
    expect(patchCall?.path).toBe('/products/mytoken/releases/mac/stable/6.5.6');
    expect(JSON.parse(String(patchCall?.body))).toEqual({ notes: '抽屉内更新日志' });
    await waitFor(() =>
      expect(within(drawer).getByRole('button', { name: '保存更改' })).toBeDisabled(),
    );

    // A confirmation modal opened from the drawer owns Escape; the drawer stays open.
    await user.click(within(drawer).getByRole('button', { name: '设为当前…' }));
    const confirm = await screen.findByRole('dialog', { name: '设为当前版本' });
    expect(confirm).toBeInTheDocument();
    expect(queryDrawer()).not.toBeNull();
    // The drawer drops aria-modal while a nested modal owns the top layer.
    expect(queryDrawer()).not.toHaveAttribute('aria-modal');
    await user.keyboard('{Escape}');
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '设为当前版本' })).toBeNull(),
    );
    expect(queryDrawer()).not.toBeNull();
    expect(queryDrawer()).toHaveAttribute('aria-modal', 'true');
  });

  it('opens the drawer on the row edit action and focuses the release notes', async () => {
    setViewportWidth(1024);
    const user = userEvent.setup();
    await loginAs(user);

    expect(queryDrawer()).toBeNull();
    await user.click(screen.getByRole('button', { name: '更多操作 v6.5.8（macOS · stable）' }));
    const menu = await screen.findByRole('menu');
    await user.click(
      within(menu).getByRole('menuitem', { name: '编辑 v6.5.8（macOS · stable）' }),
    );
    const drawer = queryDrawer() as HTMLElement;
    expect(drawer).not.toBeNull();
    await waitFor(() =>
      expect(within(drawer).getByLabelText('更新日志')).toHaveFocus(),
    );
  });

  it.each([769, 1024, 1180])('uses the overlay drawer at %ipx without the separator', async (width) => {
    setViewportWidth(width);
    const user = userEvent.setup();
    await loginAs(user);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.querySelector('.shell')).not.toHaveClass('shell-resizable');
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    expect(queryDrawer()).not.toBeNull();
    await user.click(
      within(queryDrawer() as HTMLElement).getByRole('button', { name: '关闭版本详情' }),
    );
    expect(queryDrawer()).toBeNull();
  });

  it('does not apply or write the stored three-pane width in drawer mode', async () => {
    setViewportWidth(1024);
    window.localStorage.setItem(INSPECTOR_WIDTH_KEY, '500');
    const user = userEvent.setup();
    await loginAs(user);
    const shell = document.querySelector('.shell') as HTMLElement;
    expect(shell.style.getPropertyValue('--insp-w')).toBe('');
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    expect(queryDrawer()).not.toBeNull();
    expect(window.localStorage.getItem(INSPECTOR_WIDTH_KEY)).toBe('500');
    expect(shell.style.getPropertyValue('--insp-w')).toBe('');
  });

  it('stays three-pane with the separator at 1181px and renders no drawer', async () => {
    setViewportWidth(1181);
    const user = userEvent.setup();
    await loginAs(user);
    expect(getSeparator()).toBeInTheDocument();
    expect(screen.getByRole('complementary', { name: '版本详情与编辑' })).toBeInTheDocument();
    expect(queryDrawer()).toBeNull();
    expect(document.querySelector('.inspector-backdrop')).toBeNull();
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    expect(screen.getByRole('complementary', { name: '版本详情与编辑' })).toBeInTheDocument();
    expect(queryDrawer()).toBeNull();
    expect(document.querySelector('.inspector-backdrop')).toBeNull();

    // Crossing back into the drawer range keeps the inspector available as a drawer.
    setViewportWidth(1024);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(queryDrawer()).toBeNull();
    expect(screen.queryByRole('complementary', { name: '版本详情与编辑' })).toBeNull();
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    expect(queryDrawer()).not.toBeNull();
  });

  it.each([1181])(
    'keeps focus inside a nested confirm modal when the drawer closes across a resize to %ipx',
    async (width) => {
      setViewportWidth(1024);
      const user = userEvent.setup();
      await loginAs(user);

      await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
      const drawer = queryDrawer() as HTMLElement;
      await user.click(within(drawer).getByRole('button', { name: '设为当前…' }));
      const modal = await screen.findByRole('dialog', { name: '设为当前版本' });
      expect(modal.contains(document.activeElement)).toBe(true);

      setViewportWidth(width);
      expect(queryDrawer()).toBeNull();
      expect(screen.queryByRole('dialog', { name: '设为当前版本' })).not.toBeNull();
      expect(modal.contains(document.activeElement)).toBe(true);
      expect(document.activeElement).not.toBe(document.body);

      await user.keyboard('{Escape}');
      await waitFor(() =>
        expect(screen.queryByRole('dialog', { name: '设为当前版本' })).toBeNull(),
      );
      expect(screen.getByRole('button', { name: '设为当前…' })).toHaveFocus();
    },
  );

  it('restores focus to a visible fallback when a modal closes after three-pane shrinks into the hidden drawer', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);

    const selectedRow = screen.getByRole('button', { name: /^v6\.5\.6/ });
    await user.click(selectedRow);
    const inspector = screen.getByRole('complementary', { name: '版本详情与编辑' });
    await user.click(within(inspector).getByRole('button', { name: '设为当前…' }));
    const modal = await screen.findByRole('dialog', { name: '设为当前版本' });
    expect(modal.contains(document.activeElement)).toBe(true);

    setViewportWidth(1024);
    expect(queryDrawer()).toBeNull();
    expect(document.getElementById(INSPECTOR_ELEMENT_ID)).toHaveAttribute('aria-hidden', 'true');
    expect(modal.contains(document.activeElement)).toBe(true);

    await user.keyboard('{Escape}');
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '设为当前版本' })).toBeNull(),
    );
    expect(document.activeElement).not.toBe(document.body);
    expect(selectedRow).toHaveFocus();
  });

  it('repositions focus when crossing between the three-pane inspector and the hidden drawer', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);

    const notes = screen.getByLabelText('更新日志');
    notes.focus();
    expect(notes).toHaveFocus();

    // Three-pane → closed drawer: the focused textarea becomes hidden.
    setViewportWidth(1024);
    expect(document.getElementById(INSPECTOR_ELEMENT_ID)).toHaveAttribute('aria-hidden', 'true');
    const selectedRow = document.querySelector<HTMLElement>('.vselect[aria-pressed="true"]')!;
    expect(selectedRow).toHaveFocus();
    expect(document.activeElement).not.toBe(document.body);

    // Reopen the drawer and shrink back to three-pane: focus stays in the
    // still-visible inspector instead of dropping to <body>.
    await user.click(selectedRow);
    const drawer = queryDrawer() as HTMLElement;
    const drawerNotes = within(drawer).getByLabelText('更新日志');
    drawerNotes.focus();
    expect(drawerNotes).toHaveFocus();

    setViewportWidth(1440);
    expect(screen.getByRole('complementary', { name: '版本详情与编辑' })).toBeInTheDocument();
    expect(drawerNotes).toHaveFocus();
  });

  it('moves focus from the unmounted separator to the selected row when shrinking', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    separator.focus();
    expect(separator).toHaveFocus();

    setViewportWidth(1180);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    const selectedRow = document.querySelector<HTMLElement>('.vselect[aria-pressed="true"]');
    expect(selectedRow).not.toBeNull();
    expect(document.activeElement).not.toBe(document.body);
    expect(selectedRow).toHaveFocus();

    setViewportWidth(1440);
    const wideSeparator = getSeparator();
    wideSeparator.focus();
    setViewportWidth(768);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(document.activeElement).not.toBe(document.body);
    expect(document.querySelector('.vselect[aria-pressed="true"]')).toHaveFocus();
  });

  it('clears the stale resizer focus region when clicking outside the separator', async () => {
    setViewportWidth(1440);
    const user = userEvent.setup();
    await loginAs(user);
    const separator = getSeparator();
    separator.focus();
    expect(separator).toHaveFocus();

    // A pointerdown outside the separator resets the tracked region even when
    // the target is not focusable and jsdom/browser focus does not emit focusin.
    fireEvent.pointerDown(document.querySelector('.main') as HTMLElement);
    setViewportWidth(1180);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    const selectedRow = document.querySelector<HTMLElement>('.vselect[aria-pressed="true"]');
    expect(selectedRow).not.toBeNull();
    expect(selectedRow).not.toHaveFocus();
  });

  it('uses the mobile full-screen detail page at 768px without drawer or separator', async () => {
    setViewportWidth(768);
    const user = userEvent.setup();
    await loginAs(user);
    expect(screen.queryByRole('separator', { name: '调整详情栏宽度' })).toBeNull();
    expect(queryDrawer()).toBeNull();
    expect(document.querySelector('.inspector-backdrop')).toBeNull();
    expect(screen.queryByRole('complementary', { name: '版本详情与编辑' })).toBeNull();
    expect(screen.getByRole('tab', { name: /^macOS/ })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    const detail = queryDrawer() as HTMLElement;
    expect(detail).not.toBeNull();
    expect(detail).toHaveClass('inspector-fullscreen');
    expect(detail).not.toHaveClass('inspector-drawer');
    expect(within(detail).getByRole('heading', { name: 'v6.5.6' })).toBeInTheDocument();
    expect(within(detail).getByRole('button', { name: '返回版本列表' })).toBeInTheDocument();
  });

  it('keeps focus off <body> when a nested modal closes after crossing drawer → mobile at 768px', async () => {
    setViewportWidth(1024);
    const user = userEvent.setup();
    await loginAs(user);
    await user.click(screen.getByRole('button', { name: /^v6\.5\.6/ }));
    const drawer = queryDrawer() as HTMLElement;
    await user.click(within(drawer).getByRole('button', { name: '设为当前…' }));
    const modal = await screen.findByRole('dialog', { name: '设为当前版本' });
    expect(modal.contains(document.activeElement)).toBe(true);

    setViewportWidth(768);
    expect(queryDrawer()).toBeNull();
    expect(screen.queryByRole('dialog', { name: '设为当前版本' })).not.toBeNull();
    expect(modal.contains(document.activeElement)).toBe(true);

    await user.keyboard('{Escape}');
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: '设为当前版本' })).toBeNull(),
    );
    expect(document.activeElement).not.toBe(document.body);
    expect(document.querySelector('.vselect[aria-pressed="true"]')).toHaveFocus();
  });
});
