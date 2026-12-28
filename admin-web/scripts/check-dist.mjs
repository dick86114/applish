#!/usr/bin/env node
// Verify the production bundle stays self-contained (no external runtime assets).
// Run after `npm run build`: npm run check:dist
import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs';
import { join, extname } from 'node:path';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

const distDir = fileURLToPath(new URL('../dist/', import.meta.url));
const failures = [];

function fail(message) {
  failures.push(message);
}

function walk(dir) {
  const out = [];
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) out.push(...walk(full));
    else out.push(full);
  }
  return out;
}

function requireDistFile(value, message) {
  const rel = value.slice('/admin/'.length);
  const target = join(distDir, rel);
  try {
    if (!statSync(target).isFile()) throw new Error('not a file');
  } catch {
    fail(message);
  }
}

let files;
try {
  files = walk(distDir);
} catch {
  console.error('dist/ not found — run "npm run build" first.');
  process.exit(1);
}

const indexFile = join(distDir, 'index.html');
let indexHtml = '';
try {
  indexHtml = readFileSync(indexFile, 'utf8');
} catch {
  fail('dist/index.html is missing');
}
if (indexHtml) {
  const assetTag = /(?:src|href)\s*=\s*["']([^"']+)["']/g;
  let match;
  let foundAdminAsset = false;
  while ((match = assetTag.exec(indexHtml)) !== null) {
    const value = match[1];
    if (/^(https?:)?\/\//i.test(value)) {
      fail(`index.html references an external resource: ${value}`);
      continue;
    }
    if (/^data:/i.test(value)) {
      fail(`index.html contains an inline data URI resource: ${value.slice(0, 60)}…`);
      continue;
    }
    if (value.startsWith('/admin/')) {
      if (value.startsWith('/admin/assets/')) foundAdminAsset = true;
      requireDistFile(value, `index.html references a missing local asset: ${value}`);
    }
  }
  if (!foundAdminAsset) {
    fail('index.html does not reference any /admin/assets/* bundle');
  }
}

// The /admin CSP is script-src 'self' (no 'unsafe-inline'): the built shell
// must not contain inline scripts, inline event handlers or javascript: URLs,
// and the theme bootstrap must be an external same-origin script.
let foundThemeInit = false;
const scriptTagRe = /<script\b([^>]*)>([\s\S]*?)<\/script>/gi;
let scriptMatch;
while ((scriptMatch = scriptTagRe.exec(indexHtml)) !== null) {
  const attrs = scriptMatch[1];
  const inlineBody = scriptMatch[2];
  const srcMatch = /\bsrc\s*=\s*["']([^"']+)["']/i.exec(attrs);
  if (!srcMatch) {
    fail("index.html contains an inline <script>; CSP script-src 'self' would block it");
    continue;
  }
  if (inlineBody.trim() !== '') {
    fail(
      `index.html <script src="${srcMatch[1]}"> contains inline code; CSP script-src 'self' would block it`,
    );
  }
  if (srcMatch[1] === '/admin/theme-init.js') foundThemeInit = true;
}
if (indexHtml && !foundThemeInit) {
  fail('index.html must load the external /admin/theme-init.js theme bootstrap');
}
if (/\son[a-z]+\s*=/i.test(indexHtml)) {
  fail("index.html contains an inline event handler; CSP script-src 'self' would block it");
}
if (/javascript:/i.test(indexHtml)) {
  fail("index.html contains a javascript: URL; CSP script-src 'self' would block it");
}

// Execute the external theme bootstrap in a minimal DOM sandbox to prove it
// still applies stored light/dark themes (and tolerates blocked storage)
// without any inline script running.
const themeInitFile = join(distDir, 'theme-init.js');
if (existsSync(themeInitFile)) {
  const source = readFileSync(themeInitFile, 'utf8');
  const runThemeInit = (storage) => {
    const attrs = new Map();
    const sandbox = {
      window: { localStorage: storage },
      document: {
        documentElement: {
          setAttribute: (name, value) => attrs.set(name, String(value)),
        },
      },
    };
    vm.runInNewContext(source, sandbox, { timeout: 1000 });
    return attrs.get('data-theme') ?? null;
  };
  try {
    if (runThemeInit({ getItem: () => 'dark' }) !== 'dark') {
      fail('theme-init.js did not apply stored dark theme');
    }
    if (runThemeInit({ getItem: () => 'light' }) !== 'light') {
      fail('theme-init.js did not apply stored light theme');
    }
    if (runThemeInit({ getItem: () => null }) !== null) {
      fail('theme-init.js applied a theme when none is stored');
    }
    if (
      runThemeInit({
        getItem: () => {
          throw new Error('blocked');
        },
      }) !== null
    ) {
      fail('theme-init.js should tolerate unavailable localStorage');
    }
  } catch (err) {
    fail(`theme-init.js failed in sandbox: ${err.message}`);
  }
} else if (indexHtml) {
  fail('dist/theme-init.js is missing');
}

const manifestFile = join(distDir, 'manifest.json');
if (existsSync(manifestFile)) {
  let manifest;
  try {
    manifest = JSON.parse(readFileSync(manifestFile, 'utf8'));
  } catch (err) {
    fail(`dist/manifest.json is not valid JSON: ${err.message}`);
  }
  if (manifest && typeof manifest === 'object') {
    if (manifest.start_url !== '/admin/') {
      fail(`manifest.json start_url must be /admin/, got ${JSON.stringify(manifest.start_url)}`);
    }
    if (manifest.scope !== '/admin/') {
      fail(`manifest.json scope must be /admin/, got ${JSON.stringify(manifest.scope)}`);
    }
    if (!Array.isArray(manifest.icons) || manifest.icons.length === 0) {
      fail('manifest.json has no icons');
    } else {
      manifest.icons.forEach((icon, index) => {
        const src = icon && typeof icon.src === 'string' ? icon.src : '';
        if (!src.startsWith('/admin/')) {
          fail(`manifest.json icons[${index}].src is not under /admin/: ${src || '(missing)'}`);
          return;
        }
        requireDistFile(
          src,
          `manifest.json icons[${index}].src references a missing file: ${src}`,
        );
      });
    }
  }
}

// Must stay in sync with adminStaticExtensions in
// server/internal/publish/admin_static.go (enforced by the Go drift test
// TestAdminStaticWhitelistMatchesCheckDist).
const allowedStaticExt = new Set([
  '.html',
  '.htm',
  '.js',
  '.mjs',
  '.css',
  '.json',
  '.map',
  '.webmanifest',
  '.svg',
  '.png',
  '.jpg',
  '.jpeg',
  '.webp',
  '.gif',
  '.avif',
  '.ico',
  '.woff2',
  '.woff',
  '.txt',
]);
const bannedAssetExt = new Set(['.woff', '.woff2', '.ttf', '.otf', '.eot']);
const forbiddenCss = [/@import\b/i, /@font-face\b/i, /url\(\s*["']?(?:https?:)?\/\//i];
const forbiddenJs = [
  /fonts\.googleapis\.com/i,
  /fonts\.gstatic\.com/i,
  /cdn\.jsdelivr\.net/i,
  /unpkg\.com/i,
  /cdnjs\.cloudflare\.com/i,
  /kit\.fontawesome\.com/i,
  /use\.typekit\.net/i,
  /googletagmanager\.com/i,
  /google-analytics\.com/i,
];

let cssCount = 0;
let jsCount = 0;
for (const file of files) {
  const ext = extname(file).toLowerCase();
  if (!allowedStaticExt.has(ext)) {
    fail(`dist file extension ${ext} is outside the admin static whitelist: ${file}`);
  }
  if (bannedAssetExt.has(ext)) fail(`unexpected font file in dist: ${file}`);
  if (ext === '.css') {
    cssCount += 1;
    const css = readFileSync(file, 'utf8');
    for (const pattern of forbiddenCss) {
      if (pattern.test(css)) fail(`external reference in ${file}: ${pattern}`);
    }
  }
  if (ext === '.js') {
    jsCount += 1;
    const js = readFileSync(file, 'utf8');
    for (const pattern of forbiddenJs) {
      if (pattern.test(js)) fail(`external CDN/font reference in ${file}: ${pattern}`);
    }
  }
}

if (cssCount === 0 || jsCount === 0) {
  fail('expected at least one CSS and one JS bundle in dist/assets');
}

if (failures.length > 0) {
  for (const message of failures) console.error(`✗ ${message}`);
  process.exit(1);
}

console.log(
  `✓ dist check passed: ${jsCount} JS + ${cssCount} CSS bundles, /admin/ base, local brand assets + manifest, no external runtime resources`,
);
