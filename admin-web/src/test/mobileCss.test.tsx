import { describe, expect, it } from 'vitest';
// Node builtins are available at test time; the app tsconfig intentionally
// omits @types/node (zero new dependencies), so suppress the missing types.
// @ts-expect-error node:fs is provided by the Vitest runtime
import { readFileSync } from 'node:fs';
// @ts-expect-error node:path is provided by the Vitest runtime
import { resolve } from 'node:path';

const cwd = (globalThis as unknown as { process: { cwd(): string } }).process.cwd();
const styles = readFileSync(resolve(cwd, 'src/styles.css'), 'utf8') as string;
const indexHtml = readFileSync(resolve(cwd, 'index.html'), 'utf8') as string;

describe('mobile CSS and markup contracts', () => {
  it('updates the static viewport meta with viewport-fit=cover and no inline scripts', () => {
    expect(indexHtml).toContain(
      '<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover" />',
    );
    expect(indexHtml).not.toMatch(/\son[a-z]+\s*=/i);
    expect(indexHtml).not.toMatch(/javascript:/i);
    const scriptTags = indexHtml.match(/<script\b[^>]*>[\s\S]*?<\/script>/gi) ?? [];
    expect(scriptTags).toHaveLength(2);
    expect(scriptTags[0]).toContain('src="/admin/theme-init.js"');
    expect(scriptTags[1]).toContain('src="/src/main.tsx"');
    for (const tag of scriptTags) {
      expect(tag.replace(/<script\b[^>]*>/, '').replace(/<\/script>$/, '').trim()).toBe('');
    }
  });

  it('keeps desktop/tablet breakpoints and adds the <=768px mobile shell with dvh + safe areas', () => {
    expect(styles).toContain('@media (min-width: 769px) and (max-width: 1180px)');
    expect(styles).toContain('@media (max-width: 768px)');
    expect(styles).toContain('--m-appbar-h: 52px;');
    expect(styles).toContain('--m-tabbar-h: 56px;');
    expect(styles).toContain('height: 100vh; height: 100dvh;');
    expect(styles).toContain('env(safe-area-inset-top, 0px)');
    expect(styles).toContain('env(safe-area-inset-bottom, 0px)');
    expect(styles).toMatch(/\.m-tabbar\s*\{[^}]*env\(safe-area-inset-bottom, 0px\)/s);
    expect(styles).toMatch(/\.m-appbar\s*\{[^}]*env\(safe-area-inset-top, 0px\)/s);
    expect(styles).toContain('.m-tab {');
    expect(styles).toMatch(/\.m-tab\s*\{[^}]*min-height:\s*var\(--m-tabbar-h\)/s);
  });

  it('defines horizontal platform tabs, compact channel chips and mobile row cards', () => {
    const mobileBlock = styles.slice(styles.indexOf('@media (max-width: 768px)'));
    expect(mobileBlock).toMatch(/\.platform-tabs\s*\{[^}]*overflow-x:\s*auto/s);
    expect(mobileBlock).toMatch(/\.platform-tabs\s*\{[^}]*mask-image:\s*linear-gradient/s);
    expect(mobileBlock).toMatch(/\.platform-tabs::-webkit-scrollbar\s*\{\s*display:\s*none/);
    expect(mobileBlock).toContain('.seg.channel-seg');
    expect(mobileBlock).toMatch(/\.vrow\s*\{[^}]*border-radius:\s*12px/s);
    expect(mobileBlock).toMatch(/\.vselect\s*\{[^}]*min-height:\s*54px/s);
  });

  it('makes the full-screen release detail page scroll internally with a fixed footer', () => {
    expect(styles).toMatch(/\.inspector-fullscreen\s*\{[^}]*height:\s*100vh;\s*height:\s*100dvh/s);
    expect(styles).toMatch(/\.inspector-fullscreen\s*\{[^}]*display:\s*flex;\s*flex-direction:\s*column/s);
    expect(styles).toMatch(/\.insp-scroll\s*\{[^}]*flex:\s*1 1 auto;\s*min-height:\s*0;\s*overflow-y:\s*auto/s);
    expect(styles).toMatch(/\.inspector-fullscreen \.insp-footer\s*\{[^}]*env\(safe-area-inset-bottom/s);
    expect(styles).toContain('scroll-margin-bottom: 120px;');
    expect(styles).toMatch(/\.inspector-fullscreen \.insp-actions \.insp-secondary \.btn-label/s);
  });

  it('renders bottom sheets and full-screen dialogs on mobile', () => {
    expect(styles).toMatch(/\.bottom-sheet\s*\{[^}]*border-radius:\s*22px 22px 0 0/s);
    expect(styles).toMatch(/\.m-action\s*\{[^}]*min-height:\s*48px/s);
    expect(styles).toMatch(/\.overlay \.sheet, \.overlay \.dialog\s*\{[^}]*height:\s*100vh;\s*height:\s*100dvh/s);
    expect(styles).toMatch(/\.overlay \.sheet, \.overlay \.dialog\s*\{[^}]*border-radius:\s*0/s);
    expect(styles).toMatch(/\.overlay-bottom-sheet\s*\{\s*padding:\s*0;\s*align-items:\s*flex-end;/s);
    expect(styles).toMatch(/\.dialog-foot, \.sheet-foot\s*\{[^}]*flex:\s*0 0 auto/s);
  });

  it('enforces >=44px touch targets under (pointer: coarse) and in the mobile shell', () => {
    const coarseStart = styles.indexOf('@media (pointer: coarse)');
    const coarse = styles.slice(coarseStart);
    expect(coarse).toContain('.row-icon-btn');
    expect(coarse).toContain('var(--touch)');
    expect(coarse).toMatch(/\.m-tab\s*\{\s*min-height:\s*56px;\s*\}/);
    expect(coarse).toMatch(/\.m-action\s*\{\s*min-height:\s*48px;\s*\}/);
    // Higher-specificity coarse overrides for controls that mobile/desktop
    // rules otherwise leave at 34–40px.
    const coarseBlock = styles.slice(
      coarseStart,
      styles.indexOf('@media (prefers-reduced-motion: reduce)'),
    );
    expect(coarseBlock).toMatch(
      /\.seg\.channel-seg \.seg-btn,\s*\.m-sheet-theme \.seg-btn,\s*\.seg-wide \.seg-btn,\s*\.analytics-controls \.btn,\s*\.password-wrap \.input\s*\{\s*min-height:\s*var\(--touch\)/s,
    );
    // Statistics controls with more specific base rules (range/trend segmented
    // buttons 28px, icon buttons 32px, accordion summaries 42px) must also
    // reach 44px under coarse pointers.
    expect(coarseBlock).toMatch(
      /\.analytics-controls \.seg-btn,\s*\.card-head \.seg-btn\s*\{\s*min-height:\s*var\(--touch\);\s*min-width:\s*var\(--touch\);\s*\}/s,
    );
    expect(coarseBlock).toMatch(
      /\.analytics-controls \.icon-btn\s*\{\s*width:\s*var\(--touch\);\s*height:\s*var\(--touch\);\s*\}/s,
    );
    expect(coarseBlock).toMatch(
      /\.an-acc > summary\s*\{\s*min-height:\s*var\(--touch\);\s*\}/s,
    );
    const mobileBlock = styles.slice(styles.indexOf('@media (max-width: 768px)'));
    expect(mobileBlock).toMatch(/\.upload-btn\s*\{[^}]*width:\s*var\(--touch\)/s);
    expect(styles).toMatch(/\.inspector-fullscreen \.input, \.inspector-fullscreen \.textarea\s*\{[^}]*min-height:\s*var\(--touch\)/s);
    expect(styles).toContain("@media (prefers-reduced-motion: reduce)");
  });

  it('restores the scoped storage platform header rules and caps the row menu height', () => {
    expect(styles).toMatch(
      /\.storage-platform \.vgroup-head\s*\{[^}]*display:\s*flex;[^}]*align-items:\s*center;[^}]*justify-content:\s*space-between;[^}]*gap:\s*10px;[^}]*padding:\s*0 4px 6px/s,
    );
    expect(styles).toMatch(
      /\.storage-platform \.vgroup-head h2\s*\{[^}]*margin:\s*0;[^}]*display:\s*flex;[^}]*align-items:\s*center;[^}]*gap:\s*6px;[^}]*font-size:\s*13px;[^}]*font-weight:\s*600;[^}]*color:\s*var\(--muted\)/s,
    );
    expect(styles).toMatch(
      /\.storage-platform \.vgroup-head h2 svg\s*\{\s*width:\s*15px;\s*height:\s*15px;\s*\}/s,
    );
    expect(styles).toMatch(
      /\.menu\.row-menu\s*\{[^}]*max-height:\s*calc\(100vh - 16px\);[^}]*overflow-y:\s*auto;/s,
    );
  });

  it('keeps runtime version labels visible and wraps long versions inside narrow containers', () => {
    for (const [root, value] of [
      ['side-version', 'side-version-value'],
      ['m-sheet-version', 'm-sheet-version-value'],
    ] as const) {
      const rootRule = new RegExp(`\\.${root}\\s*\\{([^}]*)\\}`, 's').exec(styles)?.[1] ?? '';
      expect(rootRule).toContain('display: flex');
      expect(rootRule).not.toMatch(/display:\s*none/);
      expect(rootRule).not.toMatch(/visibility:\s*hidden/);
      expect(rootRule).toContain('min-width: 0');
      expect(rootRule).toContain('max-width: 100%');
      const valueRule = new RegExp(`\\.${value}\\s*\\{([^}]*)\\}`, 's').exec(styles)?.[1] ?? '';
      expect(valueRule).toContain('min-width: 0');
      expect(valueRule).toContain('max-width: 100%');
      expect(valueRule).toContain('overflow-wrap: anywhere');
      expect(valueRule).toContain('word-break: break-word');
      expect(valueRule).toContain('text-align: center');
    }
    // No later rule may hide the version labels again.
    expect(styles).not.toMatch(/\.side-version[^{}]*\{[^}]*display:\s*none/s);
    expect(styles).not.toMatch(/\.m-sheet-version[^{}]*\{[^}]*display:\s*none/s);
  });

  it('stays CSP-safe: no @import, @font-face or external url() in CSS', () => {
    expect(styles).not.toMatch(/@import\b/i);
    expect(styles).not.toMatch(/@font-face\b/i);
    expect(styles).not.toMatch(/url\(\s*["']?(?:https?:)?\/\//i);
  });
});
