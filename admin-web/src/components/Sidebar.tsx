import type { ProductProfile } from '../api/types';
import type { ThemeMode } from '../lib/theme';
import { isValidHttpURL } from '../lib/validation';
import {
  IconAnalytics,
  IconDatabase,
  IconExternal,
  IconLayers,
  IconLogout,
  IconSliders,
  IconUpload,
} from './Icons';
import { ProductIcon } from './ProductIcon';
import { ThemeSwitch } from './ThemeSwitch';

export type WorkspaceView = 'releases' | 'storage' | 'analytics';

interface SidebarProps {
  profile: ProductProfile | null;
  productId: string;
  releaseCount: number;
  theme: ThemeMode;
  view: WorkspaceView;
  loggingOut: boolean;
  onThemeChange: (mode: ThemeMode) => void;
  onNavigate: (view: WorkspaceView) => void;
  onLogout: () => void;
  onOpenUpload: () => void;
  onOpenProduct: () => void;
}

export function Sidebar({
  profile,
  productId,
  releaseCount,
  theme,
  view,
  loggingOut,
  onThemeChange,
  onNavigate,
  onLogout,
  onOpenUpload,
  onOpenProduct,
}: SidebarProps) {
  const name = profile?.name || productId;
  const websiteURL = profile?.websiteURL && isValidHttpURL(profile.websiteURL) ? profile.websiteURL : null;
  const releasesURL =
    profile?.releasesURL && isValidHttpURL(profile.releasesURL) ? profile.releasesURL : null;

  return (
    <aside className="side" aria-label="后台导航">
      <div className="side-product">
        <span className="sp-icon">
          <ProductIcon profile={profile} product={productId} />
        </span>
        <div className="side-product-text">
          <p className="sp-name">{name}</p>
        </div>
      </div>
      <nav className="side-nav" aria-label="工作区">
        <button
          className={`nav-item ${view === 'releases' ? 'active' : ''}`}
          type="button"
          aria-current={view === 'releases' ? 'page' : undefined}
          onClick={() => onNavigate('releases')}
        >
          <IconLayers />
          版本与发布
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
        <button className="nav-item" type="button" onClick={onOpenUpload}>
          <IconUpload />
          上传安装包
        </button>
        <button className="nav-item" type="button" onClick={onOpenProduct}>
          <IconSliders />
          编辑产品信息
        </button>
      </nav>

      <div className="side-block">
        <a
          className="side-link mono"
          href={`/p/${encodeURIComponent(productId)}/`}
          target="_blank"
          rel="noopener noreferrer"
        >
          /p/{productId}/
          <IconExternal />
        </a>
      </div>

      <div className="side-block">
        {websiteURL ? (
          <a className="side-link" href={websiteURL} target="_blank" rel="noopener noreferrer">
            官网与源码
            <IconExternal />
          </a>
        ) : null}
        {releasesURL ? (
          <a className="side-link" href={releasesURL} target="_blank" rel="noopener noreferrer">
            发布页
            <IconExternal />
          </a>
        ) : null}
        {!websiteURL && !releasesURL ? (
          <p className="side-hint">尚未填写官网或发布页链接，可在「编辑产品信息」补充。</p>
        ) : null}
      </div>

      <div className="side-footer">
        <ThemeSwitch value={theme} onChange={onThemeChange} compact />
        <button className="btn btn-secondary btn-sm logout-btn" type="button" onClick={onLogout} disabled={loggingOut}>
          <IconLogout />
          {loggingOut ? '正在退出…' : '退出登录'}
        </button>
      </div>
    </aside>
  );
}
