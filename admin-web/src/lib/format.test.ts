import { describe, expect, it } from 'vitest';
import {
  assetSummary,
  channelBadgeLabel,
  channelsPresent,
  cleanupReasonLabel,
  compactAssetSummary,
  defaultSelectionKey,
  formatShortDate,
  initialPlatformFor,
  platformLabel,
  platformOfReleaseKey,
  platformSelectionKey,
  platformsPresent,
  releasesForPlatform,
  runtimeVersionLabel,
  selectionForPlatformChange,
  sortReleases,
} from './format';
import type { Release } from '../api/types';

function release(
  platform: string,
  version: string,
  overrides: Partial<Release> = {},
): Release {
  return {
    schemaVersion: 1,
    product: 'demo',
    platform,
    channel: 'stable',
    version,
    versionCode: platform === 'android' ? 100 : 0,
    publishedAt: '2026-12-23T10:15:00Z',
    notes: '',
    mandatory: false,
    minSupportedVersion: null,
    releasePageURL: '',
    isLatest: false,
    assets: [
      {
        arch: platform === 'android' ? 'universal' : 'arm64',
        filename: `${platform}-${version}.bin`,
        url: `/files/demo/${platform}/${version}/file`,
        sha256: 'a'.repeat(64),
        size: 2_000_000,
        displayName: 'Demo',
      },
    ],
    ...overrides,
  };
}

describe('cleanupReasonLabel', () => {
  it('maps every backend reason code precisely', () => {
    expect(cleanupReasonLabel('exceeds_keep_versions')).toBe('超出保留数量');
    expect(cleanupReasonLabel('exceeds_keep_versions_and_days')).toBe('超出保留数量与天数');
    expect(cleanupReasonLabel('referenced_by_latest')).toBe('仍被 latest 引用');
    expect(cleanupReasonLabel('missing_published_at')).toBe('发布时间缺失，保守保留');
    expect(cleanupReasonLabel('invalid_published_at')).toBe('发布时间缺失，保守保留');
    expect(cleanupReasonLabel('latest_check_failed')).toBe('无法确认 latest 引用，保守保留');
  });

  it('passes through Chinese text and unknown codes, and falls back for legacy substrings', () => {
    expect(cleanupReasonLabel(undefined)).toBe('—');
    expect(cleanupReasonLabel('')).toBe('—');
    expect(cleanupReasonLabel('超出保留数量')).toBe('超出保留数量');
    expect(cleanupReasonLabel('something_new')).toBe('something_new');
    // Legacy substring fallbacks must not collapse compound / check-failed codes.
    expect(cleanupReasonLabel('exceeds_keep_versions_and_days ')).toBe('超出保留数量与天数');
    expect(cleanupReasonLabel('latest_check_failed ')).toBe('无法确认 latest 引用，保守保留');
    expect(cleanupReasonLabel('exceeds keepVersions')).toBe('超出保留数量');
    expect(cleanupReasonLabel('exceeds keepDays')).toBe('超出保留天数');
    expect(cleanupReasonLabel('referenced by latest')).toBe('仍被 latest 引用');
  });
});

describe('channelBadgeLabel', () => {
  it('uses compact channel names without the preview suffix', () => {
    expect(channelBadgeLabel('stable')).toBe('stable');
    expect(channelBadgeLabel('beta')).toBe('beta');
    expect(channelBadgeLabel('preview')).toBe('preview');
    expect(channelBadgeLabel('nightly')).toBe('nightly');
  });
});

describe('platform tabs and selection helpers', () => {
  it('orders platforms mac → android → other derived from data and labels unknown platforms as-is', () => {
    const releases = [
      release('linux', '1.0.0'),
      release('windows', '2.0.0'),
      release('android', '6.5.8', { versionCode: 6508 }),
      release('mac', '6.5.8'),
      release('mac', '6.5.6'),
    ];
    expect(platformsPresent(releases)).toEqual([
      { platform: 'mac', label: 'macOS', count: 2 },
      { platform: 'android', label: 'Android', count: 1 },
      { platform: 'linux', label: 'linux', count: 1 },
      { platform: 'windows', label: 'windows', count: 1 },
    ]);
    expect(platformLabel('linux')).toBe('linux');
    expect(platformsPresent([])).toEqual([]);
  });

  it('computes channels per platform in canonical order', () => {
    const releases = [
      release('android', '1.0.0'),
      release('android', '1.1.0', { channel: 'beta' }),
      release('android', '1.2.0', { channel: 'preview' }),
      release('android', '1.3.0', { channel: 'nightly' }),
      release('mac', '1.0.0'),
    ];
    expect(channelsPresent(releasesForPlatform(releases, 'android'))).toEqual([
      'stable',
      'beta',
      'preview',
      'nightly',
    ]);
    expect(channelsPresent(releasesForPlatform(releases, 'mac'))).toEqual(['stable']);
    expect(releasesForPlatform(releases, 'none')).toEqual([]);
  });

  it('defaults the platform tab to the macOS default selection, else the first platform', () => {
    const withMac = [
      release('android', '6.5.8', { versionCode: 6508, isLatest: true }),
      release('mac', '6.5.7', { isLatest: true }),
    ];
    expect(initialPlatformFor(withMac)).toBe('mac');

    const androidOnly = [
      release('android', '6.5.7', { versionCode: 6507, isLatest: true }),
      release('android', '6.5.6', { versionCode: 6506 }),
    ];
    expect(initialPlatformFor(androidOnly)).toBe('android');

    const unknownOnly = [release('linux', '1.0.0')];
    expect(initialPlatformFor(unknownOnly)).toBe('linux');
    expect(initialPlatformFor([])).toBeNull();
  });

  it('selects stable latest within a platform and preserves same-platform selections', () => {
    const releases = [
      release('mac', '6.5.8', { isLatest: true }),
      release('mac', '6.5.6'),
      release('mac', '6.6.0', { channel: 'beta', isLatest: true }),
      release('android', '6.5.8', { versionCode: 6508, isLatest: true }),
      release('android', '6.5.7', { versionCode: 6507 }),
    ];
    expect(platformSelectionKey(releases, 'mac')).toBe('mac/stable/6.5.8');
    expect(platformSelectionKey(releases, 'android')).toBe('android/stable/6.5.8');
    expect(defaultSelectionKey(sortReleases(releases))).toBe('mac/stable/6.5.8');
    expect(platformOfReleaseKey(releases, 'android/stable/6.5.7')).toBe('android');
    expect(platformOfReleaseKey(releases, 'missing')).toBeNull();

    // Switching to the platform that owns the current key keeps it.
    expect(
      selectionForPlatformChange(releases, 'mac', 'mac/stable/6.5.6'),
    ).toBe('mac/stable/6.5.6');
    // Switching to a different platform selects that platform's default.
    expect(
      selectionForPlatformChange(releases, 'android', 'mac/stable/6.5.6'),
    ).toBe('android/stable/6.5.8');
    expect(selectionForPlatformChange(releases, 'android', null)).toBe('android/stable/6.5.8');
  });

  it('formats short row dates in UTC and keeps full times available separately', () => {
    expect(formatShortDate('2026-12-23T10:15:00Z')).toBe('12-23');
    expect(formatShortDate('2026-01-02T23:59:00Z')).toBe('01-02');
    expect(formatShortDate('')).toBe('—');
    expect(formatShortDate('not-a-date')).toBe('not-a-date');
  });

  it('builds full and compact row asset summaries', () => {
    const mac = release('mac', '6.5.8', {
      assets: [
        {
          arch: 'arm64',
          filename: 'demo-6.5.8-arm64.dmg',
          url: '/files/demo/mac/6.5.8/file',
          sha256: 'a'.repeat(64),
          size: 8_600_000,
          displayName: 'macOS',
        },
      ],
    });
    expect(assetSummary(mac)).toBe(
      'demo-6.5.8-arm64.dmg · Apple Silicon (arm64) · 8.2 MB',
    );
    expect(compactAssetSummary(mac)).toBe('Apple Silicon (arm64) · 8.2 MB');

    const androidMulti = release('android', '6.5.8', {
      versionCode: 6508,
      assets: [
        {
          arch: 'universal',
          filename: 'a.apk',
          url: '',
          sha256: 'a'.repeat(64),
          size: 12_000_000,
        },
        {
          arch: 'arm64',
          filename: 'b.apk',
          url: '',
          sha256: 'b'.repeat(64),
          size: 10_000_000,
        },
      ],
    });
    expect(assetSummary(androidMulti)).toBe(
      'a.apk · 通用 APK · versionCode 6508 · 11.4 MB · 共 2 个安装包',
    );
    expect(compactAssetSummary(androidMulti)).toBe(
      '通用 APK · versionCode 6508 · 11.4 MB · 共 2 个安装包',
    );
    expect(assetSummary(release('mac', '1.0.0', { assets: [] }))).toBe('无安装包');
    expect(compactAssetSummary(release('mac', '1.0.0', { assets: [] }))).toBe('无安装包');
  });
});

describe('runtimeVersionLabel', () => {
  it('prefixes numeric release versions for display', () => {
    expect(runtimeVersionLabel('0.2.4')).toBe('v0.2.4');
    expect(runtimeVersionLabel(' 0.2.4 ')).toBe('v0.2.4');
    expect(runtimeVersionLabel('0.2.4-rc.1')).toBe('v0.2.4-rc.1');
    expect(runtimeVersionLabel('0.2.4-rc.1+build')).toBe('v0.2.4-rc.1+build');
    expect(runtimeVersionLabel('0.2.4+dirty')).toBe('v0.2.4+dirty');
    expect(runtimeVersionLabel('v0.2.4')).toBe('v0.2.4');
    expect(runtimeVersionLabel('v0.2.4-rc.1+build')).toBe('v0.2.4-rc.1+build');
  });

  it('keeps dev and non-semver build stamps verbatim', () => {
    expect(runtimeVersionLabel('dev')).toBe('dev');
    expect(runtimeVersionLabel('ci-abc1234')).toBe('ci-abc1234');
    expect(runtimeVersionLabel('20261229')).toBe('20261229');
  });

  it('returns null for missing or invalid values instead of a fake version', () => {
    expect(runtimeVersionLabel(undefined)).toBeNull();
    expect(runtimeVersionLabel(null)).toBeNull();
    expect(runtimeVersionLabel('')).toBeNull();
    expect(runtimeVersionLabel('   ')).toBeNull();
    expect(runtimeVersionLabel(123)).toBeNull();
    expect(runtimeVersionLabel('0.2.4<script>')).toBeNull();
    expect(runtimeVersionLabel('0.2.4 test')).toBeNull();
    expect(runtimeVersionLabel('a'.repeat(65))).toBeNull();
    expect(runtimeVersionLabel('a'.repeat(64))).toBe('a'.repeat(64));
  });
});
