import { describe, expect, it } from 'vitest';
import {
  canViewLandingPage,
  fallbackAssetPath,
  landingDownloadHref,
  releaseNotesHref,
  resolveAssetDownloadURL,
  sanitizeDownloadURL,
  sanitizeHttpURL,
} from './download';

const baseRelease = { product: 'mytoken', platform: 'mac', channel: 'stable', version: '6.5.8' };

describe('sanitizeDownloadURL', () => {
  it('accepts http(s) URLs and same-origin absolute paths', () => {
    expect(sanitizeDownloadURL('/files/mytoken/mac/6.5.8/a.dmg')).toBe(
      '/files/mytoken/mac/6.5.8/a.dmg',
    );
    expect(sanitizeDownloadURL('https://download.example.com/files/a.dmg')).toBe(
      'https://download.example.com/files/a.dmg',
    );
    expect(sanitizeDownloadURL('  http://example.com/a.dmg  ')).toBe('http://example.com/a.dmg');
  });

  it('rejects unsafe schemes, protocol-relative URLs, relative paths and control characters', () => {
    const rejected = [
      '',
      '   ',
      'javascript:alert(1)',
      'JaVaScRiPt:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      'blob:https://example.com/123',
      'ftp://example.com/a.dmg',
      '//evil.example/a.dmg',
      '/\\evil.example/a.dmg',
      '\\\\evil.example/a.dmg',
      'files/mytoken/mac/6.5.8/a.dmg',
      'https://',
      'https:///a.dmg',
      'https://user:pass@example.com/a.dmg',
      `/files/${'a'.repeat(2048)}.dmg`,
      '/files/a b.dmg',
      'java\nscript:alert(1)',
      '/files/a\t.dmg',
    ];
    for (const raw of rejected) {
      expect(sanitizeDownloadURL(raw), raw).toBeNull();
    }
  });
});

describe('sanitizeHttpURL', () => {
  it('accepts only absolute http(s) URLs', () => {
    expect(sanitizeHttpURL('https://example.com/releases/v6.5.8')).toBe(
      'https://example.com/releases/v6.5.8',
    );
    expect(sanitizeHttpURL('http://example.com/notes')).toBe('http://example.com/notes');
    expect(sanitizeHttpURL('')).toBeNull();
    expect(sanitizeHttpURL('   ')).toBeNull();
    expect(sanitizeHttpURL('/p/mytoken/#macos')).toBeNull();
    expect(sanitizeHttpURL('javascript:alert(1)')).toBeNull();
    expect(sanitizeHttpURL('data:text/html,x')).toBeNull();
    expect(sanitizeHttpURL('https://example.com/a b')).toBeNull();
  });
});

describe('fallbackAssetPath / resolveAssetDownloadURL', () => {
  it('builds the channel-isolated server layout and encodes every segment', () => {
    expect(fallbackAssetPath('mytoken', baseRelease, 'App-6.5.8-arm64.dmg')).toBe(
      '/files/mytoken/mac/stable/6.5.8/App-6.5.8-arm64.dmg',
    );
    expect(
      fallbackAssetPath(
        'mytoken',
        { ...baseRelease, channel: 'preview', version: '6.7.1-preview.1' },
        'App-6.7.1-preview.1-arm64.dmg',
      ),
    ).toBe('/files/mytoken/mac/preview/6.7.1-preview.1/App-6.7.1-preview.1-arm64.dmg');
    expect(
      fallbackAssetPath(
        'my token/alpha',
        { ...baseRelease, channel: 'beta', version: '1.0.0+build?' },
        'My App.dmg',
      ),
    ).toBe('/files/my%20token%2Falpha/mac/beta/1.0.0%2Bbuild%3F/My%20App.dmg');
    expect(fallbackAssetPath('mytoken', baseRelease, '')).toBeNull();
    expect(fallbackAssetPath('mytoken', { ...baseRelease, platform: '' }, 'a.dmg')).toBeNull();
    expect(
      fallbackAssetPath('mytoken', { ...baseRelease, channel: '' }, 'a.dmg'),
    ).toBe('/files/mytoken/mac/stable/6.5.8/a.dmg');
  });

  it('prefers asset.url, falls back only when missing, and drops unsafe urls', () => {
    const release = { ...baseRelease };
    expect(
      resolveAssetDownloadURL(
        { filename: 'a.dmg', url: 'https://cdn.example.com/a.dmg' },
        release,
        'mytoken',
      ),
    ).toBe('https://cdn.example.com/a.dmg');
    expect(resolveAssetDownloadURL({ filename: 'a.dmg', url: '' }, release, 'mytoken')).toBe(
      '/files/mytoken/mac/stable/6.5.8/a.dmg',
    );
    expect(
      resolveAssetDownloadURL(
        { filename: 'a.dmg', url: '   ' },
        release,
        'my token',
      ),
    ).toBe('/files/my%20token/mac/stable/6.5.8/a.dmg');
    // A present but unsafe URL is dropped rather than silently replaced.
    expect(
      resolveAssetDownloadURL({ filename: 'a.dmg', url: 'javascript:alert(1)' }, release, 'mytoken'),
    ).toBeNull();
    expect(
      resolveAssetDownloadURL({ filename: 'a.dmg', url: '//evil.example/a.dmg' }, release, 'mytoken'),
    ).toBeNull();
    expect(resolveAssetDownloadURL({ filename: 'a.dmg', url: '' }, release, '')).toBe(
      '/files/mytoken/mac/stable/6.5.8/a.dmg',
    );
  });
});

describe('landing page and release notes helpers', () => {
  it('only allows the landing page for the current stable release', () => {
    expect(canViewLandingPage({ isLatest: true, channel: 'stable' })).toBe(true);
    expect(canViewLandingPage({ isLatest: false, channel: 'stable' })).toBe(false);
    expect(canViewLandingPage({ isLatest: true, channel: 'beta' })).toBe(false);
    expect(canViewLandingPage({ isLatest: true, channel: 'preview' })).toBe(false);
  });

  it('maps platforms to landing anchors and encodes the product id', () => {
    expect(landingDownloadHref('mytoken', 'mac')).toBe('/p/mytoken/#macos');
    expect(landingDownloadHref('mytoken', 'android')).toBe('/p/mytoken/#android');
    expect(landingDownloadHref('mytoken', 'windows')).toBe('/p/mytoken/#download');
    expect(landingDownloadHref('My Token', 'mac')).toBe('/p/My%20Token/#macos');
    expect(landingDownloadHref('', 'mac')).toBeNull();
  });

  it('accepts only valid http(s) release page URLs', () => {
    expect(releaseNotesHref({ releasePageURL: 'https://example.com/releases' })).toBe(
      'https://example.com/releases',
    );
    expect(releaseNotesHref({ releasePageURL: '' })).toBeNull();
    expect(releaseNotesHref({ releasePageURL: 'javascript:alert(1)' })).toBeNull();
    expect(releaseNotesHref({ releasePageURL: '/relative/notes' })).toBeNull();
  });
});
