import type { ProductProfile } from '../api/types';
import type { ThemeMode } from '../lib/theme';
import { isValidHttpURL } from '../lib/validation';
import {
  IconAnalytics,
  IconDatabase,
  IconExternal,
  IconGlobe,
  IconLayers,
  IconLink,
  IconLogout,
  IconTag,
} from './Icons';
import { ThemeSwitch } from './ThemeSwitch';

export type WorkspaceView = 'releases' | 'storage' | 'analytics';

interface SidebarProps {
  profile: ProductProfile | null;
  productId: string;
  releaseCount: number;
  theme: ThemeMode;
  view: WorkspaceView;
  loggingOut: boolean;
  /** Formatted running version (e.g. "v0.2.4"); null hides the label. */
  version?: string | null;
  onThemeChange: (mode: ThemeMode) => void;
  onNavigate: (view: WorkspaceView) => void;
  onLogout: () => void;
}

export function Sidebar({
  profile,
  productId,
  releaseCount,
  theme,
  view,
  loggingOut,
  version,
  onThemeChange,
  onNavigate,
  onLogout,
}: SidebarProps) {
  const websiteURL =
    profile?.websiteURL && isValidHttpURL(profile.websiteURL) ? profile.websiteURL : null;
  const releasesURL =
    profile?.releasesURL && isValidHttpURL(profile.releasesURL) ? profile.releasesURL : null;
  const publicPath = `/p/${encodeURIComponent(productId)}/`;

  return (
    <aside className="side" aria-label="后台导航">
      <nav className="side-nav" aria-label="工作区">
        <button
          className={`nav-item ${view === 'releases' ? 'active' : ''}`}
          type="button"
          aria-current={view === 'releases' ? 'page' : undefined}
          onClick={() => onNavigate('releases')}
        >
          <IconLayers />
          版本
          <span className="nav-count">{releaseCount}</span>
        </button>
        <button
          className={`nav-item ${view === 'analytics' ? 'active' : ''}`}
          type="button"
          aria-current={view === 'analytics' ? 'page' : undefined}
          onClick={() => onNavigate('analytics')}
        >
          <IconAnalytics />
          数据统计
        </button>
        <button
          className={`nav-item ${view === 'storage' ? 'active' : ''}`}
          type="button"
          aria-current={view === 'storage' ? 'page' : undefined}
          onClick={() => onNavigate('storage')}
        >
          <IconDatabase />
          存储与清理
        </button>
      </nav>

      <div className="side-links">
        <a
          className="side-link mono"
          href={publicPath}
          target="_blank"
          rel="noopener noreferrer"
          title={`公开页 ${publicPath}`}
        >
          <IconGlobe />
          <span>/p/{productId}/</span>
          <IconExternal className="side-link-ext" />
        </a>
        {websiteURL ? (
          <a
            className="side-link"
            href={websiteURL}
            target="_blank"
            rel="noopener noreferrer"
            title={`官网与源码 ${websiteURL}`}
          >
            <IconTag />
            <span>官网与源码</span>
            <IconExternal className="side-link-ext" />
          </a>
        ) : null}
        {releasesURL ? (
          <a
            className="side-link"
            href={releasesURL}
            target="_blank"
            rel="noopener noreferrer"
            title={`发布页 ${releasesURL}`}
          >
            <IconLink />
            <span>发布页</span>
            <IconExternal className="side-link-ext" />
          </a>
        ) : null}
      </div>

      <div className="side-footer">
        <ThemeSwitch value={theme} onChange={onThemeChange} compact />
        <button
          className="btn btn-secondary btn-sm logout-btn"
          type="button"
          onClick={onLogout}
          disabled={loggingOut}
        >
          <IconLogout />
          {loggingOut ? '正在退出…' : '退出登录'}
        </button>
        {version ? (
          <div className="side-version" title={`版本 ${version}`}>
            <span className="visually-hidden">版本 </span>
            <span className="side-version-value">{version}</span>
          </div>
        ) : null}
      </div>
    </aside>
  );
}
