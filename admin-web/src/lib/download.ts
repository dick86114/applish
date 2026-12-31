import type { Release, ReleaseAsset } from '../api/types';
import { MAX_URL_LENGTH, isValidHttpURL } from './validation';

const CONTROL_OR_WHITESPACE_RE = /[\u0000-\u001f\u007f\s]/;
const HTTP_PREFIX_RE = /^https?:\/\/[^/\\]/i;

function isSafeHttpURL(value: string): boolean {
  return HTTP_PREFIX_RE.test(value) && isValidHttpURL(value);
}

/**
 * Accept only absolute http(s) URLs or same-origin absolute paths (a single
 * leading "/"). Protocol-relative URLs (`//host`, `/\host`) and any other
 * scheme (javascript:, data:, blob:, ...) are rejected.
 */
export function sanitizeDownloadURL(raw: string | null | undefined): string | null {
  const value = (raw ?? '').trim();
  if (!value || CONTROL_OR_WHITESPACE_RE.test(value)) return null;
  if (value.startsWith('/')) {
    if (value.length > MAX_URL_LENGTH) return null;
    if (value.startsWith('//') || value.startsWith('/\\')) return null;
    return value;
  }
  return isSafeHttpURL(value) ? value : null;
}

/** Accept only absolute http(s) URLs (release notes / external links). */
export function sanitizeHttpURL(raw: string | null | undefined): string | null {
  const value = (raw ?? '').trim();
  if (!value || CONTROL_OR_WHITESPACE_RE.test(value)) return null;
  return isSafeHttpURL(value) ? value : null;
}

/** Same layout as the server's manifest.ChannelFilePath, with every segment encoded. */
export function fallbackAssetPath(
  productId: string,
  release: Pick<Release, 'product' | 'platform' | 'channel' | 'version'>,
  filename: string,
): string | null {
  const product = (productId || release.product || '').trim();
  const platform = (release.platform ?? '').trim();
  const channel = (release.channel || 'stable').trim();
  const version = (release.version ?? '').trim();
  const file = (filename ?? '').trim();
  if (!product || !platform || !channel || !version || !file) return null;
  return `/files/${encodeURIComponent(product)}/${encodeURIComponent(platform)}/${encodeURIComponent(
    channel,
  )}/${encodeURIComponent(version)}/${encodeURIComponent(file)}`;
}

/**
 * Prefer the public asset URL; fall back to the deterministic `/files/...`
 * path when it is missing. An explicitly present but unsafe URL is dropped
 * (returns null) instead of being silently rewritten.
 */
export function resolveAssetDownloadURL(
  asset: Pick<ReleaseAsset, 'url' | 'filename'>,
  release: Pick<Release, 'product' | 'platform' | 'channel' | 'version'>,
  productId: string,
): string | null {
  const raw = (asset.url ?? '').trim();
  if (raw) return sanitizeDownloadURL(raw);
  return sanitizeDownloadURL(fallbackAssetPath(productId, release, asset.filename));
}

/**
 * Only the current stable release is shown on the public landing page, so
 * beta/preview (and non-latest) rows must not link to it.
 */
export function canViewLandingPage(release: Pick<Release, 'isLatest' | 'channel'>): boolean {
  return release.isLatest === true && release.channel === 'stable';
}

export function landingDownloadHref(productId: string, platform: string): string | null {
  const product = (productId ?? '').trim();
  if (!product) return null;
  const anchor = platform === 'mac' ? 'macos' : platform === 'android' ? 'android' : 'download';
  return `/p/${encodeURIComponent(product)}/#${anchor}`;
}

export function releaseNotesHref(release: Pick<Release, 'releasePageURL'>): string | null {
  return sanitizeHttpURL(release.releasePageURL);
}
