import { describe, expect, it } from 'vitest';
import {
  adoptionCheckpoints,
  adoptionDayOffset,
  adoptionRelativeDayLabel,
  aggregateRetention,
  ANALYTICS_SAMPLE_NOTE_FALLBACK,
  checkVersionLabel,
  dateStringToDay,
  dayOverDayChange,
  formatCount,
  formatDecimal,
  formatLatency,
  formatPercent,
  hasRetentionD14,
  isHeartbeatEmpty,
  offsetMarkerLabel,
  releaseDayNumber,
  retentionCardDisplay,
  sortChecks,
  sortDownloads,
  sortUpdateEvents,
  summarizeAdoption,
  topDownloads,
  trendIndexFromViewBoxX,
  trendPointIndexFromPointer,
  widthRatio,
  widthShare,
} from './analytics';
import { emptySampleAnalytics, sampleAnalytics } from '../test/fakeAdmin';

describe('analytics formatting helpers', () => {
  it('keeps the fallback sample note aligned with the server default', () => {
    expect(ANALYTICS_SAMPLE_NOTE_FALLBACK).toBe(
      '活跃/版本/留存数据仅来自开启匿名使用统计的设备样本；下载与检查为服务端请求计数',
    );
  });

  it('formats counts, percentages, decimals and latency safely', () => {
    expect(formatCount(0)).toBe('0');
    expect(formatCount(1234567)).toBe('1,234,567');
    expect(formatCount(Number.NaN)).toBe('—');
    expect(formatPercent(0)).toBe('0%');
    expect(formatPercent(0.71)).toBe('71%');
    expect(formatPercent(90 / 130)).toBe('69.2%');
    expect(formatPercent(0.667)).toBe('66.7%');
    expect(formatDecimal(0.21, 2)).toBe('0.21');
    expect(formatDecimal(5 / 42, 2)).toBe('0.12');
    expect(formatDecimal(Number.NaN)).toBe('—');
    expect(formatLatency(null)).toBe('—');
    expect(formatLatency(18.5)).toBe('18.5 小时');
    expect(formatLatency(42)).toBe('42 小时');
    expect(widthRatio(5, 10)).toBe('50%');
    expect(widthRatio(0, 10)).toBe('0%');
    expect(widthRatio(5, 0)).toBe('0%');
    expect(widthShare(0.65)).toBe('65%');
    expect(widthShare(2)).toBe('100%');
    expect(widthShare(-1)).toBe('0%');
    expect(checkVersionLabel('unknown')).toBe('未知版本');
    expect(checkVersionLabel('')).toBe('未知版本');
    expect(checkVersionLabel('6.6.0')).toBe('v6.6.0');
    expect(checkVersionLabel('v6.6.0')).toBe('v6.6.0');
  });

  it('derives latest adoption rate and pending update share from the version distribution', () => {
    const sample = sampleAnalytics();
    const summary = summarizeAdoption(sample.versionDistribution, sample.latestVersions);
    expect(summary.hasLatest).toBe(true);
    expect(summary.totalInstalls).toBe(140);
    expect(summary.knownActiveInstalls).toBe(138);
    expect(summary.latestInstalls).toBe(90);
    expect(summary.outdatedInstalls).toBe(40);
    expect(summary.rate).toBeCloseTo(90 / 140, 5);
    expect(summary.pendingShare).toBeCloseTo(40 / 138, 5);
    expect(summary.byPlatform).toEqual([
      {
        platform: 'mac',
        hasLatest: true,
        activeInstalls: 92,
        latestInstalls: 60,
        outdatedInstalls: 24,
        rate: 60 / 92,
        pendingShare: 24 / 92,
      },
      {
        platform: 'android',
        hasLatest: true,
        activeInstalls: 46,
        latestInstalls: 30,
        outdatedInstalls: 16,
        rate: 30 / 46,
        pendingShare: 16 / 46,
      },
      {
        platform: 'linux',
        hasLatest: false,
        activeInstalls: 2,
        latestInstalls: 0,
        outdatedInstalls: 0,
        rate: 0,
        pendingShare: 0,
      },
    ]);
    const empty = summarizeAdoption([], {});
    expect(empty.hasLatest).toBe(false);
    expect(empty.totalInstalls).toBe(0);
    expect(empty.rate).toBe(0);
    expect(empty.pendingShare).toBe(0);
    expect(empty.byPlatform).toEqual([]);
  });

  it('only trusts outdated (not !isLatest) and handles preview / missing-latest platforms', () => {
    // Preview ahead-of-latest builds are neither latest nor outdated; only
    // rows the backend flags `outdated` count toward pending updates.
    const withPreview = summarizeAdoption(
      [
        { version: '6.6.0', platform: 'mac', installs: 60, share: 0.65, isLatest: true, outdated: false },
        { version: '6.5.9', platform: 'mac', installs: 24, share: 0.26, isLatest: false, outdated: true },
        { version: '6.7.0-preview.1', platform: 'mac', installs: 8, share: 0.09, isLatest: false, outdated: false },
      ],
      { mac: '6.6.0' },
    );
    expect(withPreview.outdatedInstalls).toBe(24);
    expect(withPreview.pendingShare).toBeCloseTo(24 / 92, 5);

    // A platform missing from latestVersions is excluded from the pending
    // denominator and never inferred as 100% outdated.
    const missingLatest = summarizeAdoption(
      [
        { version: '6.6.0', platform: 'mac', installs: 10, share: 1, isLatest: false, outdated: false },
        { version: '6.5.9', platform: 'mac', installs: 10, share: 1, isLatest: false, outdated: false },
      ],
      {},
    );
    expect(missingLatest.hasLatest).toBe(false);
    expect(missingLatest.latestInstalls).toBe(0);
    expect(missingLatest.outdatedInstalls).toBe(0);
    expect(missingLatest.rate).toBe(0);
    expect(missingLatest.pendingShare).toBe(0);
    expect(missingLatest.byPlatform[0]).toMatchObject({
      platform: 'mac',
      hasLatest: false,
      activeInstalls: 20,
      latestInstalls: 0,
      outdatedInstalls: 0,
      rate: 0,
      pendingShare: 0,
    });

    // Mixed platforms: known platform drives pending share; missing platform is ignored.
    const mixed = summarizeAdoption(
      [
        { version: '6.6.0', platform: 'mac', installs: 10, share: 1, isLatest: true, outdated: false },
        { version: '6.5.9', platform: 'mac', installs: 10, share: 1, isLatest: false, outdated: true },
        { version: '6.7.0-preview.1', platform: 'mac', installs: 4, share: 1, isLatest: false, outdated: false },
        { version: '1.0.0', platform: 'linux', installs: 5, share: 1, isLatest: false, outdated: false },
      ],
      { mac: '6.6.0' },
    );
    expect(mixed.hasLatest).toBe(true);
    expect(mixed.totalInstalls).toBe(29);
    expect(mixed.knownActiveInstalls).toBe(24);
    expect(mixed.rate).toBeCloseTo(10 / 29, 5);
    expect(mixed.pendingShare).toBeCloseTo(10 / 24, 5);
  });

  it('detects empty heartbeat samples per §§2.1 rules', () => {
    const sample = sampleAnalytics();
    expect(isHeartbeatEmpty(sample)).toBe(false);

    const empty = emptySampleAnalytics();
    expect(isHeartbeatEmpty(empty)).toBe(true);
    expect(isHeartbeatEmpty({ ...sample, telemetry: { installsKnown: 0, lastHeartbeatAt: null } })).toBe(
      true,
    );
    expect(
      isHeartbeatEmpty({
        ...sample,
        telemetry: { installsKnown: 5, lastHeartbeatAt: null },
      }),
    ).toBe(false);
    expect(
      isHeartbeatEmpty({
        ...empty,
        telemetry: { installsKnown: 3, lastHeartbeatAt: null },
        totals: { ...empty.totals, activeInstalls: { '1d': 0, '7d': 0, '30d': 0 } },
      }),
    ).toBe(true);
    expect(
      isHeartbeatEmpty({
        ...empty,
        telemetry: { installsKnown: 2, lastHeartbeatAt: null },
        totals: { ...empty.totals, activeInstalls: { '1d': 2, '7d': 2, '30d': 2 } },
      }),
    ).toBe(false);
  });

  it('aggregates retention windows, d14 detection, checkpoints and sorting', () => {
    const sample = sampleAnalytics();
    const cohorts = sample.retention.cohorts;
    expect(aggregateRetention(cohorts, 'd1')).toEqual({ eligible: 12, retained: 9, rate: 0.75 });
    expect(aggregateRetention(cohorts, 'd7')).toEqual({ eligible: 9, retained: 5, rate: 5 / 9 });
    expect(aggregateRetention(cohorts, 'd14')).toEqual({ eligible: 5, retained: 2, rate: 0.4 });
    expect(aggregateRetention(cohorts, 'd30')).toEqual({ eligible: 0, retained: 0, rate: 0 });
    expect(hasRetentionD14(sample)).toBe(true);
    expect(
      hasRetentionD14({
        ...sample,
        retention: {
          cohorts: cohorts.map(({ d14: _d14, ...rest }) => rest),
          d1Rate: 0.75,
          d7Rate: 0.56,
          d30Rate: 0,
        },
      }),
    ).toBe(false);

    const mac = sample.adoption[0];
    const checkpoints = adoptionCheckpoints(mac);
    expect(checkpoints.map((item) => item.label)).toEqual(['D0', 'D1', 'D7']);
    expect(checkpoints.map((item) => item.index)).toEqual([0, 1, null]);
    expect(checkpoints[0].point).toEqual({ date: '2026-12-20', installs: 18, share: 0.35 });
    expect(checkpoints[1].point).toEqual({ date: '2026-12-21', installs: 30, share: 0.5 });
    expect(checkpoints[2].point).toBeNull();

    // Clamped old release: series starts at D50, so D0/D1/D7 are outside the window.
    const oldRelease = {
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
    };
    expect(adoptionDayOffset(oldRelease, 0)).toBe(50);
    expect(adoptionDayOffset(oldRelease, 1)).toBe(51);
    expect(adoptionDayOffset(oldRelease, 2)).toBe(52);
    expect(adoptionDayOffset(oldRelease, 3)).toBeNull();
    expect(adoptionCheckpoints(oldRelease).map((item) => item.point)).toEqual([null, null, null]);
    expect(adoptionRelativeDayLabel(50)).toBe('D50');
    expect(adoptionRelativeDayLabel(-1)).toBe('发布前 1 天');
    expect(offsetMarkerLabel(0)).toBe('D0');
    expect(offsetMarkerLabel(1)).toBe('D1');
    expect(offsetMarkerLabel(7)).toBe('D7');
    expect(offsetMarkerLabel(50)).toBeNull();
    expect(offsetMarkerLabel(null)).toBeNull();

    // UTC+8 day boundary: 2025-09-30T17:00Z is 2025-10-01 01:00 in UTC+8.
    expect(releaseDayNumber('2025-09-30T17:00:00Z')).toBe(dateStringToDay('2025-10-01'));
    expect(releaseDayNumber('2025-09-30T15:59:59Z')).toBe(dateStringToDay('2025-09-30'));
    expect(adoptionDayOffset({ ...oldRelease, publishedAt: '2025-09-30T17:00:00Z' }, 0)).toBe(50);
    expect(dateStringToDay('2026-02-31')).toBeNull();
    expect(dateStringToDay('not-a-date')).toBeNull();
    expect(releaseDayNumber('invalid')).toBeNull();
    // Malformed dates fall back to index-based offsets.
    expect(
      adoptionDayOffset(
        { ...oldRelease, publishedAt: 'invalid', dailyInstalls: [{ date: 'bad', installs: 1, share: 0 }] },
        0,
      ),
    ).toBe(0);

    expect(sortDownloads(sample.downloads).map((row) => row.count)).toEqual([34, 18, 12]);
    expect(sortChecks(sample.checks).map((row) => row.count)).toEqual([100, 50, 30, 30]);
    expect(sortUpdateEvents(sample.updateEvents).map((row) => row.count)).toEqual([14, 9, 4]);
  });

  it('derives day-over-day change from the last two daily points', () => {
    const sample = sampleAnalytics();
    // 2026-12-23 = 31 active, 2026-12-24 = 42 active → +11 (+35.5%).
    expect(dayOverDayChange(sample.daily)).toEqual({
      delta: 11,
      percent: 11 / 31,
      direction: 'up',
    });
    expect(
      dayOverDayChange([
        { ...sample.daily[0], active: 20 },
        { ...sample.daily[1], active: 10 },
      ]),
    ).toEqual({ delta: -10, percent: -0.5, direction: 'down' });
    expect(
      dayOverDayChange([
        { ...sample.daily[0], active: 10 },
        { ...sample.daily[1], active: 10 },
      ]),
    ).toEqual({ delta: 0, percent: 0, direction: 'flat' });
    // Missing / zero previous day cannot produce a meaningful percentage.
    expect(dayOverDayChange([])).toBeNull();
    expect(dayOverDayChange([{ ...sample.daily[0], active: 42 }])).toBeNull();
    expect(
      dayOverDayChange([
        { ...sample.daily[0], active: 0 },
        { ...sample.daily[1], active: 42 },
      ]),
    ).toBeNull();
  });

  it('computes D1/D7/D30 retention card display and shows — for immature windows', () => {
    const sample = sampleAnalytics();
    const d1 = retentionCardDisplay(sample.retention, 30, 'd1');
    expect(d1).toMatchObject({
      windowLabel: '次日 D1',
      available: true,
      value: '75%',
      retained: 9,
      eligible: 12,
      note: '9 / 12 台',
    });
    const d7 = retentionCardDisplay(sample.retention, 30, 'd7');
    expect(d7).toMatchObject({
      windowLabel: '7 日 D7',
      available: true,
      value: '56%',
      retained: 5,
      eligible: 9,
      note: '5 / 9 台',
    });
    // Default 30-day range cannot contain a mature D30 cohort; eligible=0 rate=0 → "—".
    const d30 = retentionCardDisplay(sample.retention, 30, 'd30');
    expect(d30).toMatchObject({
      windowLabel: '30 日 D30',
      available: false,
      value: '—',
      eligible: 0,
      note: '窗口不足 30 天',
    });
    // Longer range with still no eligible cohort → "暂无满期队列".
    expect(retentionCardDisplay(sample.retention, 90, 'd30')).toMatchObject({
      available: false,
      value: '—',
      note: '暂无满期队列',
    });
    // Range shorter than the window shows "—" even if summary rates are nonzero.
    expect(retentionCardDisplay(sample.retention, 7, 'd7')).toMatchObject({
      available: false,
      value: '—',
      note: '窗口不足 7 天',
    });
    expect(retentionCardDisplay(sample.retention, 7, 'd1').available).toBe(true);

    const empty = emptySampleAnalytics();
    expect(retentionCardDisplay(empty.retention, 30, 'd1')).toMatchObject({
      available: false,
      value: '—',
      note: '暂无满期队列',
    });
  });

  it('picks the top downloaded packages by request count', () => {
    const sample = sampleAnalytics();
    expect(topDownloads(sample.downloads).map((row) => row.count)).toEqual([34, 18, 12]);
    expect(topDownloads(sample.downloads, 2).map((row) => row.filename)).toEqual([
      'MyToken-6.6.0-arm64.dmg',
      'MyToken-6.6.0-android.apk',
    ]);
    expect(topDownloads([], 3)).toEqual([]);
    expect(topDownloads(sample.downloads, 0)).toEqual([]);
    const withFourth = [
      ...sample.downloads,
      { version: '6.0.0', platform: 'mac', filename: 'MyToken-6.0.0-legacy.dmg', count: 5, web: 5, app: 0, lastDownloadedAt: '' },
    ];
    expect(topDownloads(withFourth, 3).map((row) => row.count)).toEqual([34, 18, 12]);
    expect(topDownloads(withFourth, 3).some((row) => row.filename.includes('legacy'))).toBe(false);
  });

  it('maps pointer/viewBox coordinates to the nearest trend point with plot margins', () => {
    const geometry = { viewBoxWidth: 640, marginLeft: 46, plotWidth: 578 };
    // 30 points: index 0 sits at x=46 (not x=0) and index 29 at x=624 (not x=640).
    expect(trendIndexFromViewBoxX(0, geometry, 30)).toBe(0);
    expect(trendIndexFromViewBoxX(46, geometry, 30)).toBe(0);
    expect(trendIndexFromViewBoxX(46 + 578 / 29, geometry, 30)).toBe(1);
    const midX = 46 + (14 / 29) * 578;
    expect(trendIndexFromViewBoxX(midX, geometry, 30)).toBe(14);
    expect(trendIndexFromViewBoxX(46 + 578, geometry, 30)).toBe(29);
    expect(trendIndexFromViewBoxX(640, geometry, 30)).toBe(29);
    expect(trendIndexFromViewBoxX(-20, geometry, 30)).toBe(0);

    // 180 points: first / middle / last still land on exact indices.
    expect(trendIndexFromViewBoxX(46, geometry, 180)).toBe(0);
    expect(trendIndexFromViewBoxX(46 + (90 / 179) * 578, geometry, 180)).toBe(90);
    expect(trendIndexFromViewBoxX(624, geometry, 180)).toBe(179);

    // Pointer mapping: rendered SVG width 1000 starting at clientX=100.
    const clientXFor = (viewBoxX: number) => 100 + (viewBoxX / 640) * 1000;
    expect(trendPointIndexFromPointer(clientXFor(46), 100, 1000, geometry, 30)).toBe(0);
    expect(trendPointIndexFromPointer(clientXFor(midX), 100, 1000, geometry, 30)).toBe(14);
    expect(trendPointIndexFromPointer(clientXFor(624), 100, 1000, geometry, 30)).toBe(29);
    // Pointers outside the svg clamp to the first / last point.
    expect(trendPointIndexFromPointer(0, 100, 1000, geometry, 30)).toBe(0);
    expect(trendPointIndexFromPointer(2000, 100, 1000, geometry, 30)).toBe(29);
    // Degenerate inputs never throw or return out-of-range indices.
    expect(trendPointIndexFromPointer(100, 100, 0, geometry, 30)).toBe(0);
    expect(trendPointIndexFromPointer(Number.NaN, 100, 1000, geometry, 30)).toBe(0);
    expect(trendIndexFromViewBoxX(46, geometry, 1)).toBe(0);
    expect(trendIndexFromViewBoxX(46, geometry, 0)).toBe(0);
  });
});
