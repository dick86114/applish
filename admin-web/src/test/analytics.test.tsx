import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
// Node builtins are available at test time; the app tsconfig intentionally
// omits @types/node (zero new dependencies), so suppress the missing types.
// @ts-expect-error node:fs is provided by the Vitest runtime
import { readFileSync } from 'node:fs';
// @ts-expect-error node:path is provided by the Vitest runtime
import { resolve } from 'node:path';
import App from '../App';
import {
  createSampleAdmin,
  emptySampleAnalytics,
  FakeXMLHttpRequest,
  makeRelease,
  sampleAnalytics,
  sampleProduct,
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
});

type User = ReturnType<typeof userEvent.setup>;

function setViewportWidth(width: number): void {
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    writable: true,
    value: width,
  });
  window.dispatchEvent(new Event('resize'));
}

async function loginAs(user: User): Promise<void> {
  render(<App />);
  const input = await screen.findByLabelText('管理口令');
  await user.type(input, server.token);
  await user.click(screen.getByRole('button', { name: '登录' }));
  await screen.findByRole('tab', { name: /^macOS/ });
}

async function openAnalytics(user: User): Promise<void> {
  await loginAs(user);
  await user.click(screen.getByRole('button', { name: '数据统计' }));
  await screen.findByRole('heading', { name: '数据统计' });
  await screen.findByRole('region', { name: '核心指标' });
}

function analyticsCalls(): string[] {
  return server.calls
    .filter((call) => call.method === 'GET' && call.path.includes('/analytics'))
    .map((call) => call.path);
}

function region(name: string): HTMLElement {
  return screen.getByRole('region', { name });
}

function findRow(table: HTMLElement, text: string): HTMLElement {
  const row = within(table)
    .getAllByRole('row')
    .find((item) => item.textContent?.includes(text));
  if (!row) throw new Error(`row containing "${text}" not found`);
  return row;
}

function kpiCard(container: HTMLElement, name: string): HTMLElement {
  return within(container).getByRole('article', { name });
}

function getSummary(details: HTMLElement): HTMLElement {
  const summary = Array.from(details.children).find(
    (child) => child.tagName === 'SUMMARY',
  ) as HTMLElement | undefined;
  if (!summary) throw new Error('summary not found');
  return summary;
}

async function openDetails(user: User, container: HTMLElement, title: string): Promise<HTMLElement> {
  const details = Array.from(container.querySelectorAll('details')).find((item) =>
    getSummary(item).textContent?.includes(title),
  ) as HTMLDetailsElement | undefined;
  if (!details) throw new Error(`details "${title}" not found`);
  if (!details.open) {
    await user.click(getSummary(details));
  }
  if (!details.open) {
    fireEvent.click(getSummary(details));
  }
  if (!details.open) throw new Error(`details "${title}" did not open`);
  return details;
}

async function openMore(user: User): Promise<HTMLElement> {
  const more = region('更多分析');
  const toggle = within(more).getByRole('button', { name: /更多分析/ });
  if (toggle.getAttribute('aria-expanded') !== 'true') {
    await user.click(toggle);
  }
  return more;
}

describe('analytics dashboard: KPIs, popover and core sections', () => {
  it('loads analytics with days=30 and renders the four core KPIs from API fields', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);

    expect(analyticsCalls()).toEqual(['/products/mytoken/analytics?days=30']);
    // Subtitle is gone: product identity lives in the titlebar and the range
    // control already carries the unit.
    expect(screen.queryByText('MyToken · 最近 30 天')).toBeNull();
    expect(screen.getByRole('button', { name: '30 天' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByRole('button', { name: '7 天' })).toHaveAttribute('aria-pressed', 'false');

    const updated = document.querySelector('.analytics-updated') as HTMLElement;
    expect(updated).not.toBeNull();
    expect(updated).toHaveTextContent('12-24 12:00');
    expect(updated).toHaveTextContent(/最后更新：2026-12-24 12:00 UTC/);
    expect(updated).toHaveTextContent(/本地刷新 \d{2}:\d{2}:\d{2}/);
    expect(updated).toHaveAttribute(
      'title',
      expect.stringContaining('服务端生成 2026-12-24 12:00 UTC'),
    );

    const kpi = region('核心指标');
    expect(within(kpi).getAllByRole('article')).toHaveLength(4);

    const today = kpiCard(kpi, '今日活跃');
    expect(within(today).getByText('42')).toBeInTheDocument();
    // 2026-12-23 = 31 active → 2026-12-24 = 42 active = +11 (+35.5%).
    const delta = today.querySelector('.kpi-delta');
    expect(delta).toHaveTextContent('▲');
    expect(delta).toHaveTextContent('35.5%');
    expect(within(today).getByText('较昨日')).toBeInTheDocument();
    expect(delta).toHaveAttribute('title', '较前一日 +11 台');
    const spark = today.querySelector('.kpi-spark');
    expect(spark).toHaveAttribute('aria-hidden', 'true');
    expect(spark?.querySelector('polyline')?.getAttribute('points')).toBeTruthy();
    expect(within(today).getByText('样本')).toHaveAttribute(
      'title',
      expect.stringContaining('DAU'),
    );

    const week = kpiCard(kpi, '近 7 天活跃');
    expect(within(week).getByText('88')).toBeInTheDocument();
    expect(within(week).getByText('近 30 天 140 · 按设备去重')).toBeInTheDocument();

    const adoption = kpiCard(kpi, '最新版采用率');
    // 90 latest installs / 140 total installs = 64.3%.
    expect(within(adoption).getByText('64.3%')).toBeInTheDocument();
    // outdated 40 / knownActiveInstalls 138 = 29%.
    expect(within(adoption).getByText('待更新 40 台（29%）')).toBeInTheDocument();
    const tag = within(adoption).getByText('v6.6.0 · 样本');
    expect(tag).toHaveAttribute(
      'title',
      expect.stringContaining('macOS 65.2% · Android 65.2% · linux —'),
    );
    const progress = adoption.querySelector('.kpi-progress');
    expect(progress).toHaveAttribute('aria-hidden', 'true');
    expect(progress?.querySelector('.seg-latest')).toHaveStyle({ width: '64.3%' });
    expect(progress?.querySelector('.seg-outdated')).toHaveStyle({ width: '29%' });

    const updates = kpiCard(kpi, '更新次数');
    expect(within(updates).getByText('27')).toBeInTheDocument();
    expect(within(updates).getByText('每活跃设备 0.21 次')).toBeInTheDocument();

    expect(screen.queryByText('DAU')).toBeNull();
    expect(screen.queryByText('WAU')).toBeNull();
    expect(screen.queryByText('DAU/MAU 粘性')).toBeNull();
    expect(screen.queryByText('暂无匿名统计心跳样本')).toBeNull();

    // All main regions are present.
    expect(region('活跃趋势')).toBeInTheDocument();
    expect(region('版本分布')).toBeInTheDocument();
    expect(region('新装留存')).toBeInTheDocument();
    expect(region('更新与采用')).toBeInTheDocument();
    expect(region('分发请求')).toBeInTheDocument();
    expect(region('更多分析')).toBeInTheDocument();
  });

  it('keeps the caliber/privacy explanation inside the ⓘ popover (closed by default)', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);

    const infoButton = screen.getByRole('button', { name: '口径与隐私说明' });
    expect(infoButton).toHaveAttribute('aria-expanded', 'false');
    expect(infoButton).toHaveAttribute('aria-controls', 'analytics-caliber-popover');
    expect(screen.queryByRole('note', { name: '样本口径与隐私说明' })).toBeNull();
    const popover = document.getElementById('analytics-caliber-popover') as HTMLElement;
    expect(popover).toHaveAttribute('hidden');

    await user.click(infoButton);
    expect(infoButton).toHaveAttribute('aria-expanded', 'true');
    expect(popover).not.toHaveAttribute('hidden');
    expect(screen.getByRole('note', { name: '样本口径与隐私说明' })).toBeVisible();
    expect(popover).toHaveTextContent(
      '活跃/版本/留存数据仅来自开启匿名使用统计的设备样本；下载与检查为服务端请求计数',
    );
    expect(popover).toHaveTextContent(/不含账号、密钥、用量与个人数据/);
    expect(popover).toHaveTextContent(/默认关闭/);
    expect(popover).toHaveTextContent(/下载请求数不代表安装成功/);
    expect(popover).toHaveTextContent(/不可直接相除/);
    expect(popover).toHaveTextContent(/DIST_SERVE_STATIC=false/);
    expect(popover).toHaveTextContent(/第 N 天留存率 = 第 N 天仍活跃设备 ÷ 第 N 天到期设备/);
    expect(popover).toHaveTextContent(/日汇总保留 400 天/);
    expect(popover).toHaveTextContent(/365 天未活跃后清理/);
    expect(popover).toHaveTextContent(/服务端生成 2026-12-24 12:00 UTC/);
    expect(popover).toHaveTextContent(/本地刷新 \d{2}:\d{2}:\d{2}/);

    await user.click(within(popover).getByRole('button', { name: '关闭口径说明' }));
    expect(infoButton).toHaveAttribute('aria-expanded', 'false');
    expect(popover).toHaveAttribute('hidden');
    expect(infoButton).toHaveFocus();

    // Esc closes and returns focus to the trigger even when focus moved elsewhere.
    await user.click(infoButton);
    const refreshButton = screen.getByRole('button', { name: '刷新' });
    refreshButton.focus();
    expect(refreshButton).toHaveFocus();
    await user.keyboard('{Escape}');
    expect(popover).toHaveAttribute('hidden');
    expect(infoButton).toHaveAttribute('aria-expanded', 'false');
    expect(infoButton).toHaveFocus();

    // Clicking outside closes the popover.
    await user.click(infoButton);
    expect(popover).not.toHaveAttribute('hidden');
    await user.click(region('核心指标'));
    expect(popover).toHaveAttribute('hidden');
  });

  it('renders the inline SVG trend chart, switches metrics and keeps the data table', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);
    const trend = region('活跃趋势');

    const chart = within(trend).getByRole('img', { name: /每日活跃趋势图/ });
    expect(chart.tagName.toLowerCase()).toBe('svg');
    expect(chart).toHaveAttribute('aria-label', expect.stringContaining('峰值 59 活跃设备'));
    expect(chart).toHaveAttribute('aria-label', expect.stringContaining('最后一日 42 活跃设备'));
    expect(chart).toHaveAttribute('aria-label', expect.stringContaining('2026-11-25 至 2026-12-24'));
    expect(within(trend).getByText('峰值 59 活跃设备 · 最后一日 42 活跃设备')).toBeInTheDocument();
    // Active series split by platform (macOS / Android) using CSS-variable classes.
    expect(trend.querySelectorAll('.chart-line')).toHaveLength(2);
    expect(trend.querySelector('.chart-line.tone-stroke-mac')).not.toBeNull();
    expect(trend.querySelector('.chart-line.tone-stroke-android')).not.toBeNull();
    expect(trend.querySelector('.chart-area')).toBeNull();
    expect(trend.querySelector('.chart-bars')).toBeNull();
    const trendLegend = trend.querySelector('.chart-legend') as HTMLElement;
    expect(within(trendLegend).getByText('macOS')).toBeInTheDocument();
    expect(within(trendLegend).getByText('Android')).toBeInTheDocument();

    await user.click(getSummary(trend.querySelector('details') as HTMLElement));
    const trendTable = within(trend).getByRole('table', { name: /每日活跃趋势逐日数据/ });
    const lastDay = findRow(trendTable, '2026-12-24');
    expect(within(lastDay).getByText('26')).toBeInTheDocument();
    expect(within(lastDay).getByText('16')).toBeInTheDocument();
    expect(within(lastDay).getByText('42')).toBeInTheDocument();

    const metricGroup = within(trend).getByRole('group', { name: '趋势指标' });
    await user.click(within(metricGroup).getByRole('button', { name: '更新' }));
    expect(within(trend).getByRole('img', { name: /每日更新趋势图/ })).toBeInTheDocument();
    expect(within(trend).getByText('峰值 5 更新次数 · 最后一日 5 更新次数')).toBeInTheDocument();
    expect(trend.querySelector('.chart-area.tone-fill-single')).not.toBeNull();
    expect(trend.querySelectorAll('.chart-line')).toHaveLength(1);
    const updateTable = within(trend).getByRole('table', { name: /每日更新趋势逐日数据/ });
    expect(within(findRow(updateTable, '2026-12-24')).getByText('5')).toBeInTheDocument();

    await user.click(within(metricGroup).getByRole('button', { name: '下载' }));
    expect(within(trend).getByRole('img', { name: /每日下载趋势图/ })).toBeInTheDocument();
    expect(within(trend).getByText('峰值 4 下载请求 · 最后一日 4 下载请求')).toBeInTheDocument();
    await user.click(within(metricGroup).getByRole('button', { name: '检查' }));
    expect(within(trend).getByRole('img', { name: /每日检查趋势图/ })).toBeInTheDocument();
    expect(within(metricGroup).getByRole('button', { name: '检查' })).toHaveAttribute(
      'aria-pressed',
      'true',
    );
    expect(within(trend).getByRole('table', { name: /每日检查趋势逐日数据/ })).toBeInTheDocument();
  });

  it('maps pointer hover through plot margins to the nearest first/last/middle day', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);
    const trend = region('活跃趋势');
    const wrap = trend.querySelector('.chart-wrap') as HTMLElement;
    const svg = trend.querySelector('svg.trend-svg') as SVGSVGElement;
    // Rendered svg: 640 CSS px wide starting at left=100 (same aspect as viewBox 640×216).
    vi.spyOn(svg, 'getBoundingClientRect').mockReturnValue({
      x: 100,
      y: 0,
      left: 100,
      top: 0,
      right: 740,
      bottom: 216,
      width: 640,
      height: 216,
      toJSON: () => ({}),
    } as DOMRect);

    // Plot spans x=46..624 inside the 640 viewBox (margins 46 / 16).
    fireEvent.pointerMove(wrap, { clientX: 100 + 46 });
    expect(trend.querySelector('.chart-tip')).toHaveTextContent('2026-11-25');
    expect(trend.querySelector('.chart-tip')).toHaveTextContent('合计 59 活跃设备');

    // Middle point of 30 days is index 14 → 2026-12-09.
    fireEvent.pointerMove(wrap, { clientX: 100 + 46 + (14 / 29) * 578 });
    expect(trend.querySelector('.chart-tip')).toHaveTextContent('2026-12-09');

    // Last point index 29 sits at x=624 (not the viewBox right edge 640).
    fireEvent.pointerMove(wrap, { clientX: 100 + 624 });
    expect(trend.querySelector('.chart-tip')).toHaveTextContent('2026-12-24');
    expect(trend.querySelector('.chart-tip')).toHaveTextContent('合计 42 活跃设备');

    // The hover cursor line matches the point's real x coordinate (46 → 624).
    const cursor = trend.querySelector('.chart-cursor') as SVGLineElement;
    expect(Number(cursor.getAttribute('x1'))).toBeCloseTo(624, 3);

    // Hovering left of the plot clamps to the first day instead of shifting.
    fireEvent.pointerMove(wrap, { clientX: 100 });
    expect(trend.querySelector('.chart-tip')).toHaveTextContent('2026-11-25');
    const firstCursor = trend.querySelector('.chart-cursor') as SVGLineElement;
    expect(Number(firstCursor.getAttribute('x1'))).toBeCloseTo(46, 3);

    fireEvent.pointerLeave(wrap);
    expect(trend.querySelector('.chart-tip')).toBeNull();
  });

  it('renders version distribution (top 4 + expand) beside platform share', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);
    const dist = region('版本分布');

    expect(within(dist).getByText(/占比为平台内活跃样本占比/)).toBeInTheDocument();
    expect(within(dist).getByText(/占比为平台内活跃样本占比/)).toHaveAttribute(
      'title',
      expect.stringContaining('该版本活跃样本设备数 ÷ 该平台活跃样本设备数'),
    );

    const rows = Array.from(dist.querySelectorAll('.dist-row')) as HTMLElement[];
    expect(rows).toHaveLength(6);
    // Sorted by installs descending: 60, 30, 24, 16 visible; 8 and 2 hidden.
    expect(rows.slice(0, 4).every((row) => !row.hasAttribute('hidden'))).toBe(true);
    expect(rows[4]).toHaveAttribute('hidden');
    expect(rows[5]).toHaveAttribute('hidden');

    expect(within(rows[0]).getByText('v6.6.0')).toBeInTheDocument();
    expect(within(rows[0]).getByText('macOS')).toBeInTheDocument();
    expect(within(rows[0]).getByText('60 台 · 65.2%')).toBeInTheDocument();
    expect(within(rows[0]).getByText('最新版本')).toBeInTheDocument();
    expect(within(rows[0]).queryByText('待更新')).toBeNull();

    expect(within(rows[1]).getByText('v6.6.0')).toBeInTheDocument();
    expect(within(rows[1]).getByText('Android')).toBeInTheDocument();
    expect(within(rows[1]).getByText('30 台 · 65.2%')).toBeInTheDocument();
    expect(within(rows[1]).getByText('最新版本')).toBeInTheDocument();

    expect(within(rows[2]).getByText('v6.5.9')).toBeInTheDocument();
    expect(within(rows[2]).getByText('24 台 · 26.1%')).toBeInTheDocument();
    expect(within(rows[2]).getByText('待更新')).toBeInTheDocument();
    expect(within(rows[2]).queryByText('最新版本')).toBeNull();

    expect(within(rows[3]).getByText('v6.5.8')).toBeInTheDocument();
    expect(within(rows[3]).getByText('16 台 · 34.8%')).toBeInTheDocument();
    expect(within(rows[3]).getByText('待更新')).toBeInTheDocument();

    // Preview ahead of latest and linux without a known latest are not flagged.
    expect(within(rows[4]).getByText('v6.7.0-preview.1')).toBeInTheDocument();
    expect(within(rows[4]).queryByText('最新版本')).toBeNull();
    expect(within(rows[4]).queryByText('待更新')).toBeNull();
    expect(within(rows[5]).getByText('v1.0.0')).toBeInTheDocument();
    expect(within(rows[5]).getByText('2 台 · 100%')).toBeInTheDocument();
    expect(within(rows[5]).queryByText('最新版本')).toBeNull();
    expect(within(rows[5]).queryByText('待更新')).toBeNull();

    const expand = within(dist).getByRole('button', { name: '全部 6' });
    expect(expand).toHaveAttribute('aria-expanded', 'false');
    expect(expand).toHaveAttribute('aria-controls', 'analytics-version-list');
    await user.click(expand);
    expect(expand).toHaveAttribute('aria-expanded', 'true');
    expect(expand).toHaveTextContent('收起');
    expect(rows[4]).not.toHaveAttribute('hidden');
    expect(rows[5]).not.toHaveAttribute('hidden');
    await user.click(expand);
    expect(expand).toHaveTextContent('全部 6');
    expect(rows[4]).toHaveAttribute('hidden');

    const psLegend = dist.querySelector('.ps-legend') as HTMLElement;
    expect(within(dist).getByText('平台占比')).toBeInTheDocument();
    expect(within(psLegend).getByText('macOS')).toBeInTheDocument();
    expect(within(psLegend).getByText(/84 台 · 65%/)).toBeInTheDocument();
    expect(within(psLegend).getByText(/46 台 · 35%/)).toBeInTheDocument();
    const stackSegs = Array.from(dist.querySelectorAll('.stack-bar .stack-seg'));
    expect(stackSegs).toHaveLength(2);
    expect(stackSegs[0]).toHaveStyle({ width: '65%' });
    expect(stackSegs[1]).toHaveStyle({ width: '35%' });
  });

  it('renders D1/D7/D30 retention (— for immature D30) and update/adoption mini KPIs', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);

    const retention = region('新装留存');
    const d1 = within(retention).getByRole('group', { name: '次日 D1 留存' });
    expect(within(d1).getByText('75%')).toBeInTheDocument();
    expect(within(d1).getByText('9 / 12 台')).toBeInTheDocument();
    const d7 = within(retention).getByRole('group', { name: '7 日 D7 留存' });
    expect(within(d7).getByText('56%')).toBeInTheDocument();
    expect(within(d7).getByText('5 / 9 台')).toBeInTheDocument();
    // eligible=0 in the 30-day range → "—" instead of a misleading 0%.
    const d30 = within(retention).getByRole('group', { name: '30 日 D30 留存' });
    expect(within(d30).getByText('—')).toBeInTheDocument();
    expect(within(d30).getByText('窗口不足 30 天')).toBeInTheDocument();
    expect(within(retention).queryByText('0%')).toBeNull();
    expect(within(retention).queryByText('D14')).toBeNull();

    const update = region('更新与采用');
    const updated = within(update).getByRole('group', { name: '更新设备数' });
    expect(within(updated).getByText('23')).toBeInTheDocument();
    expect(within(updated).getByText('迁移去重')).toBeInTheDocument();
    const firstLaunch = within(update).getByRole('group', { name: '首装最新版' });
    expect(within(firstLaunch).getByText('8')).toBeInTheDocument();
    expect(within(firstLaunch).getByText('新装设备')).toBeInTheDocument();
    const p50 = within(update).getByRole('group', { name: '50% 采用时延' });
    expect(within(p50).getByText('18.5 小时')).toBeInTheDocument();
    expect(within(p50).getByText('p50 · 中位数')).toBeInTheDocument();
    expect(p50).toHaveAttribute('title', expect.stringContaining('p75 = 42 小时'));
    const p90 = within(update).getByRole('group', { name: '90% 采用时延' });
    expect(within(p90).getByText('96 小时')).toBeInTheDocument();
    expect(within(p90).getByText('p90 · 90 分位')).toBeInTheDocument();
    expect(p90).toHaveAttribute('title', expect.stringContaining('p50 = 18.5 小时'));
  });

  it('shows — for null adoption latency percentiles', async () => {
    const product = server.products.get('mytoken')!;
    product.analytics = (days) => {
      const base = sampleAnalytics('mytoken', days);
      return { ...base, releaseAdoption: { p50Hours: null, p75Hours: null, p90Hours: null } };
    };
    const user = userEvent.setup();
    await openAnalytics(user);
    const update = region('更新与采用');
    const p50 = within(update).getByRole('group', { name: '50% 采用时延' });
    expect(within(p50).getByText('—')).toBeInTheDocument();
    expect(p50).toHaveAttribute('title', expect.stringContaining('p50 = —'));
    expect(p50).toHaveAttribute('title', expect.stringContaining('p75 = —'));
    const p90 = within(update).getByRole('group', { name: '90% 采用时延' });
    expect(within(p90).getByText('—')).toBeInTheDocument();
    expect(p90).toHaveAttribute('title', expect.stringContaining('p90 = —'));
  });

  it('renders the standalone distribution requests card with caliber labels and top-3 downloads', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);
    const requests = region('分发请求');

    expect(within(requests).getByRole('heading', { name: '分发请求' })).toBeInTheDocument();
    expect(within(requests).getByText('服务端请求计数')).toBeInTheDocument();
    expect(
      within(requests).getByText('≠ 独立设备数 · 不等于安装成功 · 不与样本指标相除'),
    ).toBeInTheDocument();
    const checks = within(requests).getByRole('group', { name: '检查请求' });
    expect(within(checks).getByText('210')).toBeInTheDocument();
    const downloadsTotal = within(requests).getByRole('group', { name: '下载请求' });
    expect(within(downloadsTotal).getByText('64')).toBeInTheDocument();

    expect(within(requests).getByText('下载最多')).toBeInTheDocument();
    const rows = within(requests).getAllByRole('listitem');
    expect(rows).toHaveLength(3);
    expect(
      rows.map((row) => row.querySelector('.td-file')?.textContent),
    ).toEqual([
      'MyToken-6.6.0-arm64.dmg',
      'MyToken-6.6.0-android.apk',
      'MyToken-6.5.9-arm64.dmg',
    ]);
    expect(rows.map((row) => row.querySelector('b')?.textContent)).toEqual(['34', '18', '12']);
    expect(within(rows[0]).getByText('34')).toBeInTheDocument();
    expect(within(rows[2]).getByText('12')).toBeInTheDocument();
    // No funnel conversion ratio is fabricated anywhere in the card.
    expect(within(requests).queryByText(/转化|÷/)).toBeNull();
  });

  it('truncates the download top list to three when more packages exist', async () => {
    const product = server.products.get('mytoken')!;
    product.analytics = (days) => {
      const base = sampleAnalytics('mytoken', days);
      return {
        ...base,
        downloads: [
          ...base.downloads,
          {
            version: '6.0.0',
            platform: 'mac',
            filename: 'MyToken-6.0.0-legacy.dmg',
            count: 5,
            web: 5,
            app: 0,
            lastDownloadedAt: '2026-12-01T00:00:00Z',
          },
        ],
      };
    };
    const user = userEvent.setup();
    await openAnalytics(user);
    const requests = region('分发请求');
    const rows = within(requests).getAllByRole('listitem');
    expect(rows).toHaveLength(3);
    expect(rows.map((row) => row.querySelector('.td-file')?.textContent)).toEqual([
      'MyToken-6.6.0-arm64.dmg',
      'MyToken-6.6.0-android.apk',
      'MyToken-6.5.9-arm64.dmg',
    ]);
    expect(rows.map((row) => row.querySelector('b')?.textContent)).toEqual(['34', '18', '12']);
    expect(within(requests).queryByText('MyToken-6.0.0-legacy.dmg')).toBeNull();
  });
});

describe('analytics more section (progressive disclosure)', () => {
  it('is collapsed by default, keeps content mounted, and expands to all eight analyses', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);
    const more = region('更多分析');
    const toggle = within(more).getByRole('button', { name: /更多分析/ });
    const body = document.getElementById('analytics-more-body') as HTMLElement;

    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(toggle).toHaveAttribute('aria-controls', 'analytics-more-body');
    expect(body).toHaveAttribute('hidden');
    // Content stays in the DOM while collapsed.
    const summaryTitles = Array.from(body.querySelectorAll(':scope > details > summary')).map(
      (summary) => summary.textContent ?? '',
    );
    expect(summaryTitles).toHaveLength(8);
    expect(summaryTitles[0]).toContain('新装队列留存');
    expect(summaryTitles[1]).toContain('版本采用曲线');
    expect(summaryTitles[2]).toContain('旧版本滞留');
    expect(summaryTitles[3]).toContain('版本迁移 Top');
    expect(summaryTitles[4]).toContain('更新节奏');
    expect(summaryTitles[5]).toContain('下载与检查排行');
    expect(summaryTitles[6]).toContain('用户画像');
    expect(summaryTitles[7]).toContain('设备结构');
    expect(body.querySelectorAll('table').length).toBeGreaterThan(6);

    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(body).not.toHaveAttribute('hidden');

    // 1. Cohort retention heat table (D14 included when the backend provides it).
    const retentionDetails = await openDetails(user, body, '新装队列留存');
    const cohortTable = within(retentionDetails).getByRole('table', {
      name: /新装队列留存表/,
    });
    expect(within(cohortTable).getByText('D14')).toBeInTheDocument();
    const firstCohort = findRow(cohortTable, '2026-12-10');
    expect(within(firstCohort).getByText('5')).toBeInTheDocument();
    expect(within(firstCohort).getByText('80%')).toBeInTheDocument();
    expect(within(firstCohort).getByText('4/5')).toBeInTheDocument();
    expect(within(firstCohort).getByText('60%')).toBeInTheDocument();
    expect(within(firstCohort).getByText('3/5')).toBeInTheDocument();
    expect(within(firstCohort).getByText('40%')).toBeInTheDocument();
    expect(within(firstCohort).getByText('2/5')).toBeInTheDocument();
    expect(within(firstCohort).getByText('—')).toBeInTheDocument();
    expect(within(firstCohort).getByText('0/0')).toBeInTheDocument();
    const recentCohort = findRow(cohortTable, '2026-12-20');
    expect(within(recentCohort).getByText('66.7%')).toBeInTheDocument();
    expect(within(recentCohort).getByText('2/3')).toBeInTheDocument();
    expect(retentionDetails.querySelector('summary')).toHaveTextContent(
      'D1 / D7 / D14 / D30 · 热力表',
    );

    // 2. Version adoption curve with selector, Chinese badges and D0/D1/D7.
    const adoptionDetails = await openDetails(user, body, '版本采用曲线');
    const selector = within(adoptionDetails).getByLabelText('选择版本');
    expect(selector).toHaveValue('mac/6.6.0');
    expect(within(adoptionDetails).getByText('24 小时占比 42%')).toBeInTheDocument();
    expect(within(adoptionDetails).getByText('7 天占比 71%')).toBeInTheDocument();
    expect(within(adoptionDetails).getByText('当前占比 71%')).toBeInTheDocument();
    const checkpoints = within(adoptionDetails).getByLabelText('D0 / D1 / D7 采用检查点');
    expect(within(checkpoints).getByText('D0')).toBeInTheDocument();
    expect(within(checkpoints).getByText('18 台')).toBeInTheDocument();
    expect(within(checkpoints).getByText('D1')).toBeInTheDocument();
    expect(within(checkpoints).getByText('30 台')).toBeInTheDocument();
    expect(within(checkpoints).getByText('D7')).toBeInTheDocument();
    expect(within(checkpoints).getByText('—')).toBeInTheDocument();
    expect(
      within(adoptionDetails).getByRole('img', { name: /v6\.6\.0（macOS）发布后采用曲线/ }),
    ).toBeInTheDocument();
    await openDetails(user, adoptionDetails, '数据表');
    const adoptionTable = within(adoptionDetails).getByRole('table', {
      name: /v6\.6\.0（macOS）\s*发布后每日采用/,
    });
    const d0Row = findRow(adoptionTable, 'D0');
    expect(within(d0Row).getByText('2026-12-20')).toBeInTheDocument();
    expect(within(d0Row).getByText('18')).toBeInTheDocument();
    expect(within(d0Row).getByText('35%')).toBeInTheDocument();
    await user.selectOptions(selector, 'android/6.6.0');
    expect(
      within(adoptionDetails).getByRole('img', { name: /v6\.6\.0（Android）发布后采用曲线/ }),
    ).toBeInTheDocument();
    expect(within(adoptionDetails).getByText('24 小时占比 38%')).toBeInTheDocument();
    expect(within(adoptionDetails).getByText('7 天占比 65%')).toBeInTheDocument();
    const androidCheckpoints = within(adoptionDetails).getByLabelText('D0 / D1 / D7 采用检查点');
    expect(within(androidCheckpoints).getByText('12 台')).toBeInTheDocument();
    expect(within(androidCheckpoints).getByText('20 台')).toBeInTheDocument();

    // 3. Stale versions table.
    const staleDetails = await openDetails(user, body, '旧版本滞留');
    const staleTable = within(staleDetails).getByRole('table', { name: /旧版本滞留/ });
    const staleMac = findRow(staleTable, 'v6.5.9');
    expect(within(staleMac).getByText('macOS')).toBeInTheDocument();
    expect(within(staleMac).getByText('24')).toBeInTheDocument();
    expect(within(staleMac).getByText('26.1%')).toBeInTheDocument();
    expect(within(staleMac).getByText('落后 1 个版本')).toBeInTheDocument();
    expect(within(staleMac).getByText('2026-12-10 03:00 UTC')).toBeInTheDocument();
    expect(within(staleMac).getByText('已发布 14 天')).toBeInTheDocument();
    const staleNoRelease = findRow(staleTable, 'v6.4.0');
    expect(within(staleNoRelease).getByText('3')).toBeInTheDocument();
    expect(within(staleNoRelease).getByText('落后 2 个版本')).toBeInTheDocument();
    expect(within(staleNoRelease).getAllByText('—')).toHaveLength(2);
    expect(within(staleNoRelease).queryByText(/已发布/)).toBeNull();

    // 4. Update transition ranking.
    const eventsDetails = await openDetails(user, body, '版本迁移 Top');
    const eventsTable = within(eventsDetails).getByRole('table', { name: /版本迁移排行/ });
    const topEvent = findRow(eventsTable, 'v6.5.9 → v6.6.0');
    expect(within(topEvent).getByText('macOS')).toBeInTheDocument();
    expect(within(topEvent).getByText('14')).toBeInTheDocument();
    expect(within(topEvent).getByText('51.9%')).toBeInTheDocument();

    // 5. Update rhythm.
    const rhythmDetails = await openDetails(user, body, '更新节奏');
    const totalUpdatesCard = within(rhythmDetails).getByRole('group', { name: '更新总次数' });
    expect(within(totalUpdatesCard).getByText('27')).toBeInTheDocument();
    const perActiveCard = within(rhythmDetails).getByRole('group', {
      name: '每活跃设备更新次数',
    });
    expect(within(perActiveCard).getByText('0.21')).toBeInTheDocument();
    const rhythmTable = within(rhythmDetails).getByRole('table', { name: /每日更新节奏/ });
    const lastRhythm = findRow(rhythmTable, '2026-12-24');
    expect(within(lastRhythm).getByText('5')).toBeInTheDocument();
    expect(within(lastRhythm).getByText('0.12')).toBeInTheDocument();

    // 6. Downloads and checks rankings.
    const rankingsDetails = await openDetails(user, body, '下载与检查排行');
    const downloadsTable = within(rankingsDetails).getByRole('table', {
      name: /安装包下载排行/,
    });
    const bundleRow = findRow(downloadsTable, 'MyToken-6.6.0-arm64.dmg');
    expect(within(bundleRow).getByText('v6.6.0')).toBeInTheDocument();
    expect(within(bundleRow).getByText('macOS')).toBeInTheDocument();
    expect(within(bundleRow).getByText('34')).toBeInTheDocument();
    expect(within(bundleRow).getByText('22')).toBeInTheDocument();
    expect(within(bundleRow).getByText('12')).toBeInTheDocument();
    expect(within(bundleRow).getByText('2026-12-24 09:30 UTC')).toBeInTheDocument();
    const checksTable = within(rankingsDetails).getByRole('table', {
      name: /更新检查请求排行/,
    });
    const checkRow = findRow(checksTable, 'v6.6.0');
    expect(within(checkRow).getByText('macOS')).toBeInTheDocument();
    expect(within(checkRow).getByText('100')).toBeInTheDocument();
    expect(within(checkRow).getByText('47.6%')).toBeInTheDocument();
    const unknownCheck = findRow(checksTable, '未知版本');
    expect(within(unknownCheck).getByText('Android')).toBeInTheDocument();
    expect(within(unknownCheck).getByText('30')).toBeInTheDocument();
    expect(within(unknownCheck).getByText('14.3%')).toBeInTheDocument();

    // 7. User profile segments.
    const profileDetails = await openDetails(user, body, '用户画像');
    const archTable = within(profileDetails).getByRole('table', { name: /架构分布/ });
    const armRow = findRow(archTable, 'Apple Silicon (arm64)');
    expect(within(armRow).getByText('70')).toBeInTheDocument();
    expect(within(armRow).getByText('83%')).toBeInTheDocument();
    const osTable = within(profileDetails).getByRole('table', { name: /系统版本分布/ });
    const osRow = findRow(osTable, '26.1');
    expect(within(osRow).getByText('50')).toBeInTheDocument();
    expect(within(osRow).getByText('60%')).toBeInTheDocument();
    const localeTable = within(profileDetails).getByRole('table', { name: /语言分布/ });
    const zhRow = findRow(localeTable, 'zh-CN');
    expect(within(zhRow).getByText('90')).toBeInTheDocument();
    expect(within(zhRow).getByText('69%')).toBeInTheDocument();

    // 8. Device structure & stickiness.
    const devicesDetails = await openDetails(user, body, '设备结构');
    expect(
      within(within(devicesDetails).getByRole('group', { name: '已知设备' })).getByText('160'),
    ).toBeInTheDocument();
    expect(
      within(within(devicesDetails).getByRole('group', { name: '新增设备' })).getByText('12'),
    ).toBeInTheDocument();
    expect(
      within(within(devicesDetails).getByRole('group', { name: '回访设备' })).getByText('118'),
    ).toBeInTheDocument();
    expect(
      within(within(devicesDetails).getByRole('group', { name: '沉默设备（30 天）' })).getByText(
        '18',
      ),
    ).toBeInTheDocument();
    expect(
      within(within(devicesDetails).getByRole('group', { name: '活跃粘性' })).getByText('32%'),
    ).toBeInTheDocument();
    expect(within(devicesDetails).getByText(/不随所选窗口变化/)).toBeInTheDocument();

    // Every table keeps a caption and scoped header cells.
    const tables = Array.from(body.querySelectorAll('table'));
    expect(tables.length).toBeGreaterThan(8);
    for (const table of tables) {
      expect(table.querySelector('caption')).not.toBeNull();
      expect(table.querySelector('th[scope="col"]')).not.toBeNull();
    }
  });

  it('reads D14 from the payload and hides D14 when the backend omits it', async () => {
    const product = server.products.get('mytoken')!;
    const base = sampleAnalytics('mytoken', 30);
    product.analytics = (days) => {
      const current = sampleAnalytics('mytoken', days);
      return {
        ...current,
        retention: {
          cohorts: current.retention.cohorts.map((cohort) => ({
            ...cohort,
            d14: { eligible: cohort.newInstalls, retained: 3, rate: 0.6 },
          })),
          d1Rate: 0.75,
          d7Rate: 0.56,
          d14Rate: 0.5,
          d30Rate: 0,
        },
      };
    };
    const user = userEvent.setup();
    await openAnalytics(user);
    await openMore(user);
    const more = region('更多分析');
    const retentionDetails = await openDetails(user, more, '新装队列留存');
    const table = within(retentionDetails).getByRole('table', { name: /新装队列留存表/ });
    expect(within(table).getByText('D14')).toBeInTheDocument();
    const firstCohort = findRow(table, '2026-12-10');
    expect(within(firstCohort).getAllByText('60%')).toHaveLength(2);
    expect(within(firstCohort).getAllByText('3/5')).toHaveLength(2);

    product.analytics = (days) => {
      const current = sampleAnalytics('mytoken', days);
      return {
        ...base,
        days,
        retention: {
          cohorts: current.retention.cohorts.map(({ d14: _d14, ...rest }) => rest),
          d1Rate: 0.75,
          d7Rate: 0.56,
          d30Rate: 0,
        },
      };
    };
    // Switch range to force a reload with the D14-less payload.
    await user.click(screen.getByRole('button', { name: '90 天' }));
    await screen.findByRole('region', { name: '核心指标' });
    await openMore(user);
    const body = document.getElementById('analytics-more-body') as HTMLElement;
    expect(within(body).queryByText('D14')).toBeNull();
    const retention90 = await openDetails(user, body, '新装队列留存');
    const table90 = within(retention90).getByRole('table', { name: /新装队列留存表/ });
    expect(within(table90).queryByText('D14')).toBeNull();
    expect(retention90.querySelector('summary')).not.toHaveTextContent('D14');
  });

  it('shows — instead of 0% when no platform has a known latest version', async () => {
    const product = server.products.get('mytoken')!;
    product.analytics = (days) => {
      const base = sampleAnalytics('mytoken', days);
      return {
        ...base,
        latestVersions: {},
        versionDistribution: [
          {
            version: '6.7.0-preview.1',
            platform: 'mac',
            installs: 10,
            share: 1,
            isLatest: false,
            outdated: false,
          },
          {
            version: '6.6.0',
            platform: 'android',
            installs: 5,
            share: 1,
            isLatest: false,
            outdated: false,
          },
        ],
      };
    };
    const user = userEvent.setup();
    await openAnalytics(user);

    const kpi = region('核心指标');
    const adoption = kpiCard(kpi, '最新版采用率');
    expect(within(adoption).getByText('—')).toBeInTheDocument();
    expect(within(adoption).getByText('暂无已知最新版本')).toBeInTheDocument();
    expect(within(adoption).queryByText('0%')).toBeNull();
    expect(within(adoption).getByText('样本')).toBeInTheDocument();

    const dist = region('版本分布');
    const rows = Array.from(dist.querySelectorAll('.dist-row'));
    expect(rows).toHaveLength(2);
    expect(within(dist).queryByText('最新版本')).toBeNull();
    expect(within(dist).queryByText('待更新')).toBeNull();
    expect(within(rows[0] as HTMLElement).getByText('v6.7.0-preview.1')).toBeInTheDocument();
    expect(within(rows[0] as HTMLElement).getByText('10 台 · 100%')).toBeInTheDocument();
  });

  it('computes adoption D-offsets from publishedAt for clamped old releases', async () => {
    const product = server.products.get('mytoken')!;
    product.analytics = (days) => {
      const base = sampleAnalytics('mytoken', days);
      return {
        ...base,
        adoption: [
          {
            version: '6.4.0',
            platform: 'mac',
            publishedAt: '2025-10-01T03:00:00Z',
            daysSinceRelease: 449,
            installs: 4,
            shareOfActive: 0.05,
            share24h: 0.1,
            share7d: 0.2,
            dailyInstalls: [
              { date: '2025-11-20', installs: 2, share: 0.02 },
              { date: '2025-11-21', installs: 3, share: 0.03 },
              { date: '2025-11-22', installs: 4, share: 0.04 },
            ],
          },
        ],
      };
    };
    const user = userEvent.setup();
    await openAnalytics(user);
    await openMore(user);
    const more = region('更多分析');
    const adoptionDetails = await openDetails(user, more, '版本采用曲线');
    expect(within(adoptionDetails).getByLabelText('选择版本')).toHaveValue('mac/6.4.0');

    // Series starts at D50 (400-day retention clamp): D0/D1/D7 are outside the window.
    const checkpoints = within(adoptionDetails).getByRole('group', {
      name: 'D0 / D1 / D7 采用检查点',
    });
    expect(within(checkpoints).getAllByText('—')).toHaveLength(3);
    expect(within(checkpoints).queryByText(/台/)).toBeNull();
    expect(within(checkpoints).getByText('D0')).toBeInTheDocument();
    expect(within(checkpoints).getByText('D7')).toBeInTheDocument();

    const chart = within(adoptionDetails).getByRole('img', {
      name: /v6\.4\.0（macOS）发布后采用曲线/,
    });
    expect(chart).toHaveAttribute('aria-label', expect.stringContaining('窗口自发布后 D50 起'));
    expect(adoptionDetails.querySelectorAll('.svg-marker-label')).toHaveLength(0);
    expect(adoptionDetails.querySelectorAll('.svg-marker-line')).toHaveLength(0);

    await openDetails(user, adoptionDetails, '数据表');
    const adoptionTable = within(adoptionDetails).getByRole('table', {
      name: /v6\.4\.0（macOS）\s*发布后每日采用/,
    });
    const firstRow = findRow(adoptionTable, '2025-11-20');
    expect(within(firstRow).getByText('D50')).toBeInTheDocument();
    expect(within(firstRow).getByText('2')).toBeInTheDocument();
    expect(within(firstRow).getByText('2%')).toBeInTheDocument();
    expect(within(findRow(adoptionTable, '2025-11-21')).getByText('D51')).toBeInTheDocument();
    const lastRow = findRow(adoptionTable, '2025-11-22');
    expect(within(lastRow).getByText('D52')).toBeInTheDocument();
    expect(within(lastRow).getByText('4')).toBeInTheDocument();
    expect(within(lastRow).getByText('4%')).toBeInTheDocument();
  });
});

describe('analytics range switching, refresh, product switching, empty & error states', () => {
  it('re-requests with days=7/30/90/180, keeps aria-pressed in sync and refreshes', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);
    expect(analyticsCalls()).toEqual(['/products/mytoken/analytics?days=30']);

    await user.click(screen.getByRole('button', { name: '7 天' }));
    await waitFor(() =>
      expect(analyticsCalls()).toEqual([
        '/products/mytoken/analytics?days=30',
        '/products/mytoken/analytics?days=7',
      ]),
    );
    await screen.findByRole('region', { name: '核心指标' });
    expect(screen.getByRole('button', { name: '7 天' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.queryByText(/MyToken · 最近/)).toBeNull();
    expect(
      screen.getByRole('img', { name: /每日活跃趋势图：7 天（2026-12-18 至 2026-12-24）/ }),
    ).toBeInTheDocument();
    // 7-day range cannot contain a mature D7 cohort.
    const d7 = within(region('新装留存')).getByRole('group', { name: '7 日 D7 留存' });
    expect(within(d7).getByText('—')).toBeInTheDocument();
    expect(within(d7).getByText('窗口不足 7 天')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: '90 天' }));
    await waitFor(() =>
      expect(analyticsCalls()).toContain('/products/mytoken/analytics?days=90'),
    );
    await screen.findByRole('region', { name: '核心指标' });
    expect(screen.getByRole('button', { name: '90 天' })).toHaveAttribute('aria-pressed', 'true');
    const d30 = within(region('新装留存')).getByRole('group', { name: '30 日 D30 留存' });
    expect(within(d30).getByText('—')).toBeInTheDocument();
    expect(within(d30).getByText('暂无满期队列')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: '180 天' }));
    await waitFor(() =>
      expect(analyticsCalls()).toContain('/products/mytoken/analytics?days=180'),
    );
    await screen.findByRole('region', { name: '核心指标' });
    expect(screen.getByRole('button', { name: '180 天' })).toHaveAttribute('aria-pressed', 'true');

    const before = analyticsCalls().length;
    await user.click(screen.getByRole('button', { name: '刷新' }));
    await waitFor(() => expect(analyticsCalls().length).toBe(before + 1));
    expect(analyticsCalls()[analyticsCalls().length - 1]).toBe(
      '/products/mytoken/analytics?days=180',
    );
    expect(await screen.findByRole('region', { name: '核心指标' })).toBeInTheDocument();
  });

  it('shows a toast and keeps data when a manual refresh fails', async () => {
    const user = userEvent.setup();
    await openAnalytics(user);
    server.setFailure(500, 'internal_error', 'boom', {
      method: 'GET',
      pathIncludes: '/analytics',
    });
    await user.click(screen.getByRole('button', { name: '刷新' }));
    expect(await screen.findByText('服务端内部错误，请稍后重试。')).toBeInTheDocument();
    expect(screen.getByRole('region', { name: '核心指标' })).toBeInTheDocument();
  });

  it('fetches analytics for the switched product and shows its values', async () => {
    const other = sampleProduct();
    other.product = 'other';
    other.profile = { ...other.profile, product: 'other', name: 'OtherApp' };
    other.releases = [
      makeRelease({
        product: 'other',
        platform: 'mac',
        channel: 'stable',
        version: '1.0.0',
        isLatest: true,
      }),
    ];
    other.analytics = (days) => {
      const base = sampleAnalytics('other', days, '2026-12-24T13:00:00Z');
      return {
        ...base,
        totals: {
          ...base.totals,
          activeInstalls: { '1d': 999, '7d': 1000, '30d': 1200 },
          stickinessDauMau: 0.8325,
        },
      };
    };
    server.products.set('other', other);

    const user = userEvent.setup();
    await openAnalytics(user);
    expect(within(kpiCard(region('核心指标'), '今日活跃')).getByText('42')).toBeInTheDocument();

    const productButton = screen.getByRole('button', { name: /mytoken/ });
    await user.click(productButton);
    await user.click(screen.getByRole('menuitemradio', { name: /OtherApp/ }));

    await waitFor(() =>
      expect(analyticsCalls()).toContain('/products/other/analytics?days=30'),
    );
    await screen.findByRole('region', { name: '核心指标' });
    await waitFor(() =>
      expect(
        within(kpiCard(region('核心指标'), '今日活跃')).getByText('999'),
      ).toBeInTheDocument(),
    );
    await openMore(user);
    const devicesDetails = await openDetails(
      user,
      region('更多分析'),
      '设备结构',
    );
    expect(
      within(within(devicesDetails).getByRole('group', { name: '活跃粘性' })).getByText('83.3%'),
    ).toBeInTheDocument();
    const updated = document.querySelector('.analytics-updated') as HTMLElement;
    expect(updated).toHaveTextContent(/最后更新：2026-12-24 13:00 UTC/);
  });

  it('shows the empty heartbeat state while still rendering server request counters', async () => {
    const product = server.products.get('mytoken')!;
    product.analytics = emptySampleAnalytics();
    const user = userEvent.setup();
    await openAnalytics(user);

    expect(
      screen.getByText(
        '用户开启「匿名使用统计」后开始显示活跃/版本/更新数据；下载与检查统计已实时可用。',
      ),
    ).toBeInTheDocument();
    expect(screen.getByText('暂无匿名统计心跳样本')).toBeInTheDocument();

    const kpi = region('核心指标');
    const today = kpiCard(kpi, '今日活跃');
    expect(within(today).getByText('0')).toBeInTheDocument();
    expect(within(today).queryByText(/▲|▼/)).toBeNull();
    expect(within(today).getByText('较昨日 —')).toBeInTheDocument();
    expect(within(kpiCard(kpi, '近 7 天活跃')).getByText('近 30 天 0 · 按设备去重')).toBeInTheDocument();
    const adoption = kpiCard(kpi, '最新版采用率');
    expect(within(adoption).getByText('—')).toBeInTheDocument();
    expect(within(adoption).getByText('暂无版本分布样本')).toBeInTheDocument();
    expect(within(kpiCard(kpi, '更新次数')).getByText('0')).toBeInTheDocument();

    const retention = region('新装留存');
    expect(
      within(within(retention).getByRole('group', { name: '次日 D1 留存' })).getByText('—'),
    ).toBeInTheDocument();
    expect(
      within(within(retention).getByRole('group', { name: '30 日 D30 留存' })).getByText(
        '窗口不足 30 天',
      ),
    ).toBeInTheDocument();
    const update = region('更新与采用');
    expect(
      within(within(update).getByRole('group', { name: '50% 采用时延' })).getByText('—'),
    ).toBeInTheDocument();
    expect(
      within(within(update).getByRole('group', { name: '90% 采用时延' })).getByText('—'),
    ).toBeInTheDocument();

    // Sample-only sections show empty messages.
    const trend = region('活跃趋势');
    expect(within(trend).getByText(/暂无匿名统计样本数据/)).toBeInTheDocument();
    // Support trend metric still works for downloads (server requests).
    const metricGroup = within(trend).getByRole('group', { name: '趋势指标' });
    await user.click(within(metricGroup).getByRole('button', { name: '下载' }));
    expect(within(trend).getByRole('img', { name: /每日下载趋势图/ })).toBeInTheDocument();

    const dist = region('版本分布');
    expect(within(dist).getByText('暂无版本分布样本数据。')).toBeInTheDocument();
    expect(within(dist).getByText('暂无平台样本数据。')).toBeInTheDocument();

    // Server request counts and download/check rankings stay visible.
    const requests = region('分发请求');
    const checks = within(requests).getByRole('group', { name: '检查请求' });
    expect(within(checks).getByText('30')).toBeInTheDocument();
    const downloadsTotal = within(requests).getByRole('group', { name: '下载请求' });
    expect(within(downloadsTotal).getByText('12')).toBeInTheDocument();
    const topRows = within(requests).getAllByRole('listitem');
    expect(topRows).toHaveLength(1);
    expect(within(topRows[0]).getByText('MyToken-6.6.0-arm64.dmg')).toBeInTheDocument();
    expect(within(topRows[0]).getByText('12')).toBeInTheDocument();

    await openMore(user);
    const more = region('更多分析');
    const staleDetails = await openDetails(user, more, '旧版本滞留');
    expect(within(staleDetails).getByText('暂无匿名统计样本数据。')).toBeInTheDocument();
    const adoptionDetails = await openDetails(user, more, '版本采用曲线');
    expect(
      within(adoptionDetails).getByText(
        '暂无版本采用曲线数据（需要已发布的正式版本与样本心跳）。',
      ),
    ).toBeInTheDocument();
    const rankingsDetails = await openDetails(user, more, '下载与检查排行');
    const downloadsTable = within(rankingsDetails).getByRole('table', {
      name: /安装包下载排行/,
    });
    const bundleRow = findRow(downloadsTable, 'MyToken-6.6.0-arm64.dmg');
    expect(within(bundleRow).getByText('12')).toBeInTheDocument();
    const checksTable = within(rankingsDetails).getByRole('table', {
      name: /更新检查请求排行/,
    });
    expect(within(findRow(checksTable, 'v6.6.0')).getByText('30')).toBeInTheDocument();
  });

  it('shows a retryable error state and maps analytics error codes', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    server.setFailure(500, 'internal_error', 'boom', {
      method: 'GET',
      pathIncludes: '/analytics',
    });
    await user.click(screen.getByRole('button', { name: '数据统计' }));
    expect(await screen.findByRole('heading', { name: '无法加载数据统计' })).toBeInTheDocument();
    expect(screen.getByText('服务端内部错误，请稍后重试。')).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: '核心指标' })).toBeNull();

    server.setFailure(400, 'invalid_days', 'bad days', {
      method: 'GET',
      pathIncludes: '/analytics',
    });
    await user.click(screen.getByRole('button', { name: '重试' }));
    expect(
      await screen.findByText('统计范围不合法：请选择 7/30/90/180 天（服务端支持 1–365 天）。'),
    ).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '无法加载数据统计' })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: '重试' }));
    expect(await screen.findByRole('region', { name: '核心指标' })).toBeInTheDocument();
    expect(within(kpiCard(region('核心指标'), '今日活跃')).getByText('42')).toBeInTheDocument();
  });

  it('renders an accessible loading state while analytics is pending', async () => {
    const user = userEvent.setup();
    await loginAs(user);
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const originalFetch = server.fetch;
    vi.stubGlobal('fetch', async (input: string | URL | Request, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes('/analytics')) await gate;
      return originalFetch(input, init);
    });
    await user.click(screen.getByRole('button', { name: '数据统计' }));
    const loadingText = await screen.findByText(/正在加载 MyToken 的统计数据/);
    const loading = loadingText.closest('.main-state');
    expect(loading).not.toBeNull();
    expect(loading).toHaveAttribute('role', 'status');
    expect(loading?.querySelector('.spinner')).not.toBeNull();
    const skeleton = document.querySelector('.analytics-skeleton');
    expect(skeleton).not.toBeNull();
    expect(skeleton?.querySelectorAll('.kpi-skeleton')).toHaveLength(4);
    expect(screen.getByText('最后更新：—')).toBeInTheDocument();
    release();
    expect(await screen.findByRole('region', { name: '核心指标' })).toBeInTheDocument();
  });
});

describe('analytics mobile layout (<=768px) and overflow safeguards', () => {
  it('renders inside the mobile shell with all sections and working disclosure', async () => {
    setViewportWidth(390);
    const user = userEvent.setup();
    render(<App />);
    const input = await screen.findByLabelText('管理口令');
    await user.type(input, server.token);
    await user.click(screen.getByRole('button', { name: '登录' }));
    await user.click(screen.getByRole('button', { name: '统计' }));
    await screen.findByRole('heading', { name: '数据统计' });
    await screen.findByRole('region', { name: '核心指标' });

    expect(within(region('核心指标')).getAllByRole('article')).toHaveLength(4);
    expect(region('活跃趋势')).toBeInTheDocument();
    expect(region('版本分布')).toBeInTheDocument();
    expect(region('分发请求')).toBeInTheDocument();
    const appbar = document.querySelector('.m-appbar') as HTMLElement;
    expect(within(appbar).getByRole('button', { name: '刷新数据' })).toBeInTheDocument();

    await openMore(user);
    expect(document.getElementById('analytics-more-body')).not.toHaveAttribute('hidden');
    await user.click(screen.getByRole('button', { name: '口径与隐私说明' }));
    expect(screen.getByRole('note', { name: '样本口径与隐私说明' })).toBeVisible();
    setViewportWidth(INITIAL_VIEWPORT_WIDTH);
  });

  it('carries CSS safeguards against horizontal overflow at mobile widths', () => {
    const cwd = (globalThis as unknown as { process: { cwd(): string } }).process.cwd();
    const styles = readFileSync(resolve(cwd, 'src/styles.css'), 'utf8') as string;
    const mobileBlock = styles.slice(styles.indexOf('@media (max-width: 768px)'));
    const compactBlock = styles.slice(
      styles.indexOf('@media (max-width: 980px)'),
      styles.indexOf('@media (max-width: 768px)'),
    );
    expect(compactBlock).toMatch(
      /\.kpi-grid\s*\{\s*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/s,
    );
    expect(compactBlock).toContain('.an-grid-two { grid-template-columns: 1fr; }');
    expect(mobileBlock).toContain('.an-card, .storage-panel { padding: 12px; min-width: 0; }');
    expect(mobileBlock).toContain('.more-sub { display: none; }');
    expect(mobileBlock).toContain('.kpi-value { font-size: 22px; }');
    expect(mobileBlock).toContain('.td-row { grid-template-columns: minmax(0, 1fr) 64px 36px; }');
    expect(styles).toMatch(/\.analytics-scroll\s*\{[^}]*overflow-x:\s*hidden/s);
    expect(styles).toMatch(/\.kpi-value\s*\{[^}]*overflow-wrap:\s*anywhere/s);
    expect(styles).toMatch(/\.td-file\s*\{[^}]*text-overflow:\s*ellipsis/s);
    expect(styles).toMatch(/\.more-sub\s*\{[^}]*text-overflow:\s*ellipsis/s);
    expect(styles).toMatch(/\.dist-ver\s*\{[^}]*text-overflow:\s*ellipsis/s);
    expect(styles).toMatch(/\.an-grid-main\s*\{[^}]*minmax\(0,\s*1\.65fr\)\s*minmax\(0,\s*1fr\)/s);
    expect(styles).toMatch(/\.analytics-scroll\s*>\s*\*\s*\{\s*flex:\s*0 0 auto;\s*\}/s);
    // Data tables scroll independently inside their cards (never the page).
    expect(styles).toMatch(/\.table-scroll\s*\{[^}]*overflow:\s*auto;[^}]*max-width:\s*100%/s);
    // Tooltip no longer forces min-width: max-content over its max-width.
    expect(styles).not.toMatch(/\.chart-tip\s*\{[^}]*min-width:\s*max-content/s);
    expect(styles).toMatch(/\.chart-tip\s*\{[^}]*width:\s*max-content;[^}]*max-width:\s*min\(240px,\s*calc\(100% - 8px\)\)/s);
    expect(styles).toMatch(/\.an-popover\s*\{[^}]*overflow-wrap:\s*anywhere/s);
    // CSP-safe stylesheet: no external resources or imports.
    expect(styles).not.toMatch(/@import\b/i);
    expect(styles).not.toMatch(/@font-face\b/i);
    expect(styles).not.toMatch(/url\(\s*["']?(?:https?:)?\/\//i);
  });
});

describe('fake admin analytics contract', () => {
  it('enforces auth, days validation, method and product errors like the backend', async () => {
    const unauth = await server.handle(
      'GET',
      '/api/v1/admin/products/mytoken/analytics?days=30',
      undefined,
    );
    expect(unauth).toEqual({
      status: 401,
      body: { error: 'unauthorized', message: 'authentication required' },
    });
    server.authenticated = true;

    const defaultDays = await server.handle(
      'GET',
      '/api/v1/admin/products/mytoken/analytics',
      undefined,
    );
    expect(defaultDays.status).toBe(200);
    expect((defaultDays.body as { days: number }).days).toBe(30);

    const sevenDays = await server.handle(
      'GET',
      '/api/v1/admin/products/mytoken/analytics?days=7',
      undefined,
    );
    expect(sevenDays.status).toBe(200);
    expect((sevenDays.body as { days: number }).days).toBe(7);

    for (const query of ['days=', 'days=0', 'days=366', 'days=abc', 'days=30.5']) {
      const res = await server.handle(
        'GET',
        `/api/v1/admin/products/mytoken/analytics?${query}`,
        undefined,
      );
      expect(res.status).toBe(400);
      expect((res.body as { error: string }).error).toBe('invalid_days');
    }

    const post = await server.handle(
      'POST',
      '/api/v1/admin/products/mytoken/analytics',
      undefined,
    );
    expect(post.status).toBe(405);
    expect((post.body as { error: string }).error).toBe('method_not_allowed');

    const invalidProduct = await server.handle(
      'GET',
      '/api/v1/admin/products/Bad%20Product/analytics?days=30',
      undefined,
    );
    expect(invalidProduct.status).toBe(400);
    expect((invalidProduct.body as { error: string }).error).toBe('invalid_product');

    const missingProduct = await server.handle(
      'GET',
      '/api/v1/admin/products/missing/analytics?days=30',
      undefined,
    );
    expect(missingProduct.status).toBe(404);
    expect((missingProduct.body as { error: string }).error).toBe('product_not_found');

    const missingRoute = await server.handle('GET', '/api/v1/admin/nope', undefined);
    expect(missingRoute.status).toBe(404);
    expect((missingRoute.body as { error: string }).error).toBe('not_found');

    await server.handle('POST', '/api/v1/admin/logout', undefined);
    const afterLogout = await server.handle(
      'GET',
      '/api/v1/admin/products/mytoken/analytics?days=30',
      undefined,
    );
    expect(afterLogout.status).toBe(401);
    expect((afterLogout.body as { error: string }).error).toBe('unauthorized');
  });
});
