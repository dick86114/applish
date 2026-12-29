import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import { createSampleAdmin, FakeXMLHttpRequest, type FakeAdminServer } from './fakeAdmin';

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

describe('running version display', () => {
  it.each([1440, 1180, 1024, 769])(
    'shows the session version at the bottom of the desktop sidebar (%ipx)',
    async (width) => {
      setViewportWidth(width);
      const user = userEvent.setup();
      await loginAs(user);

      const sidebar = screen.getByRole('complementary', { name: '后台导航' });
      const version = sidebar.querySelector('.side-version') as HTMLElement;
      expect(version).not.toBeNull();
      expect(version).toHaveTextContent('版本 v0.2.4');
      expect(within(version).getByText('v0.2.4')).toBeInTheDocument();
      expect(version).toHaveAttribute('title', '版本 v0.2.4');
      // No extra explanatory sentence is added next to the label.
      expect(within(sidebar).queryByText(/当前版本/)).toBeNull();
    },
  );

  it.each([390, 768])(
    'shows the same session version inside the mobile settings sheet (%ipx)',
    async (width) => {
      setViewportWidth(width);
      const user = userEvent.setup();
      await loginAs(user);

      expect(screen.queryByRole('complementary', { name: '后台导航' })).toBeNull();
      const appbar = document.querySelector('.m-appbar') as HTMLElement;
      expect(appbar).not.toBeNull();
      expect(within(appbar).queryByText('v0.2.4')).toBeNull();

      await user.click(within(appbar).getByRole('button', { name: '更多' }));
      const sheet = await screen.findByRole('dialog', { name: '产品与设置' });
      const version = sheet.querySelector('.m-sheet-version') as HTMLElement;
      expect(version).not.toBeNull();
      expect(version).toHaveTextContent('版本 v0.2.4');
      expect(within(version).getByText('v0.2.4')).toBeInTheDocument();
      expect(version).toHaveAttribute('title', '版本 v0.2.4');
      expect(within(sheet).queryByText(/当前版本/)).toBeNull();
    },
  );

  it('renders a non-hardcoded build version from the session response', async () => {
    setViewportWidth(1440);
    server.version = '0.2.5-test';
    const user = userEvent.setup();
    await loginAs(user);

    const sidebar = screen.getByRole('complementary', { name: '后台导航' });
    const version = sidebar.querySelector('.side-version') as HTMLElement;
    expect(version).toHaveTextContent('版本 v0.2.5-test');
    expect(within(sidebar).queryByText('v0.2.4')).toBeNull();
  });

  it('shows the truthful dev build label instead of a fake release version', async () => {
    setViewportWidth(1440);
    server.version = 'dev';
    const user = userEvent.setup();
    await loginAs(user);

    const sidebar = screen.getByRole('complementary', { name: '后台导航' });
    const version = sidebar.querySelector('.side-version') as HTMLElement;
    expect(version).toHaveTextContent('版本 dev');
    expect(version).not.toHaveTextContent('vdev');
    expect(version).not.toHaveTextContent(/v\d+\.\d+\.\d+/);
  });

  it('hides the desktop label when the server reports no version', async () => {
    setViewportWidth(1440);
    server.version = null;
    const user = userEvent.setup();
    await loginAs(user);

    const sidebar = screen.getByRole('complementary', { name: '后台导航' });
    expect(sidebar).toBeInTheDocument();
    expect(sidebar.querySelector('.side-version')).toBeNull();
    expect(screen.queryByText(/v0\.2\.4/)).toBeNull();
  });

  it('hides the mobile label when the server reports no version', async () => {
    setViewportWidth(390);
    server.version = null;
    const user = userEvent.setup();
    await loginAs(user);

    const appbar = document.querySelector('.m-appbar') as HTMLElement;
    await user.click(within(appbar).getByRole('button', { name: '更多' }));
    const sheet = await screen.findByRole('dialog', { name: '产品与设置' });
    expect(sheet.querySelector('.m-sheet-version')).toBeNull();
  });

  it('hides the label when the post-login session refresh fails without breaking the workspace', async () => {
    setViewportWidth(1440);
    render(<App />);
    const input = await screen.findByLabelText('管理口令');
    server.setFailure(500, 'internal_error', 'session unavailable', {
      method: 'GET',
      pathIncludes: '/session',
    });
    const user = userEvent.setup();
    await user.type(input, server.token);
    await user.click(screen.getByRole('button', { name: '登录' }));

    const sidebar = await screen.findByRole('complementary', { name: '后台导航' });
    await waitFor(() => expect(sidebar.querySelector('.side-version')).toBeNull());
    expect(await screen.findByRole('tab', { name: /^macOS/ })).toBeInTheDocument();
  });
});
