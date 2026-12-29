import type { ReactElement } from 'react';
import type { ProductProfile, ProductSummary, SessionInfo } from '../api/types';
import { formatDate } from '../lib/format';
import type { ThemeMode } from '../lib/theme';
import { isValidHttpURL } from '../lib/validation';
import {
  IconAnalytics,
  IconCheck,
  IconChevronDown,
  IconDatabase,
  IconEdit,
  IconExternal,
  IconGlobe,
  IconLayers,
  IconLink,
  IconLogout,
  IconMore,
  IconPlus,
  IconRefresh,
  IconSearch,
  IconTag,
} from './Icons';
import { Modal } from './Modal';
import { ProductIcon } from './ProductIcon';
import { ThemeSwitch } from './ThemeSwitch';
import type { WorkspaceView } from './Sidebar';

interface MobileAppbarProps {
  product: ProductSummary;
  view: WorkspaceView;
  onOpenSettings: () => void;
  onOpenProduct: () => void;
  searchOpen?: boolean;
  onToggleSearch?: () => void;
  onRefresh?: () => void;
}

/** 52px mobile top bar: product switch + pencil + contextual action + more. */
export function MobileAppbar({
  product,
  view,
  onOpenSettings,
  onOpenProduct,
  searchOpen = false,
  onToggleSearch,
  onRefresh,
}: MobileAppbarProps) {
  const displayName = product.profile.name || product.product;
  return (
    <header className="m-appbar">
      <div className="m-product">
        <button
          className="m-product-btn"
          type="button"
          aria-haspopup="dialog"
          aria-label={`${displayName}（${product.product}）`}
          onClick={onOpenSettings}
        >
          <span className="pb-icon">
            <ProductIcon profile={product.profile} product={product.product} />
          </span>
          <span className="m-pname">{displayName}</span>
          <IconChevronDown />
        </button>
        <button
          className="m-icon-btn edit-btn"
          type="button"
          aria-label="编辑产品信息"
          title="编辑产品信息"
          onClick={onOpenProduct}
        >
          <IconEdit />
        </button>
      </div>
      <div className="m-appbar-right">
        {view === 'releases' && onToggleSearch ? (
          <button
            className="m-icon-btn"
            type="button"
            data-mobile-search
            aria-expanded={searchOpen}
            aria-label={searchOpen ? '关闭搜索' : '搜索版本'}
            title={searchOpen ? '关闭搜索' : '搜索版本'}
            onClick={onToggleSearch}
          >
            <IconSearch />
          </button>
        ) : null}
        {view === 'analytics' && onRefresh ? (
          <button
            className="m-icon-btn"
            type="button"
            aria-label="刷新数据"
            title="刷新数据"
            onClick={onRefresh}
          >
            <IconRefresh />
          </button>
        ) : null}
        <button
          className="m-icon-btn"
          type="button"
          aria-label="更多"
          title="更多"
          onClick={onOpenSettings}
        >
          <IconMore />
        </button>
      </div>
    </header>
  );
}

const MOBILE_TABS: Array<{ view: WorkspaceView; label: string; icon: ReactElement }> = [
  { view: 'releases', label: '版本', icon: <IconLayers /> },
  { view: 'analytics', label: '统计', icon: <IconAnalytics /> },
  { view: 'storage', label: '存储', icon: <IconDatabase /> },
];

interface MobileTabbarProps {
  view: WorkspaceView;
  onNavigate: (view: WorkspaceView) => void;
}

/** Fixed 56px bottom navigation with three equivalent destinations. */
export function MobileTabbar({ view, onNavigate }: MobileTabbarProps) {
  return (
    <nav className="m-tabbar" aria-label="主导航">
      {MOBILE_TABS.map((tab) => {
        const active = tab.view === view;
        return (
          <button
            key={tab.view}
            className={`m-tab ${active ? 'active' : ''}`}
            type="button"
            aria-current={active ? 'page' : undefined}
            onClick={() => onNavigate(tab.view)}
          >
            {tab.icon}
            <span>{tab.label}</span>
          </button>
        );
      })}
    </nav>
  );
}

interface MobileSettingsSheetProps {
  products: ProductSummary[];
  product: ProductSummary;
  profile: ProductProfile | null;
  productId: string;
  theme: ThemeMode;
  session: SessionInfo | null;
  host: string;
  loggingOut: boolean;
  /** Formatted running version (e.g. "v0.2.4"); null hides the label. */
  version?: string | null;
  onSwitchProduct: (productId: string) => void;
  onOpenCreateProduct: () => void;
  onThemeChange: (mode: ThemeMode) => void;
  onLogout: () => void;
  onClose: () => void;
}

/** Product switch + appearance + links + session + logout bottom sheet. */
export function MobileSettingsSheet({
  products,
  product,
  profile,
  productId,
  theme,
  session,
  host,
  loggingOut,
  version,
  onSwitchProduct,
  onOpenCreateProduct,
  onThemeChange,
  onLogout,
  onClose,
}: MobileSettingsSheetProps) {
  const websiteURL =
    profile?.websiteURL && isValidHttpURL(profile.websiteURL) ? profile.websiteURL : null;
  const releasesURL =
    profile?.releasesURL && isValidHttpURL(profile.releasesURL) ? profile.releasesURL : null;
  const publicPath = `/p/${encodeURIComponent(productId)}/`;
  const sessionNote = session?.expiresAt
    ? `会话至 ${formatDate(session.expiresAt)}`
    : '管理 API 同源连接';
  const connectionStatus = `已连接 · ${host}，${sessionNote}`;

  return (
    <Modal
      onClose={onClose}
      labelledBy="mobile-settings-title"
      variant="bottom-sheet"
      initialFocusSelector=".m-product-option[aria-pressed='true']"
    >
      <div className="m-sheet-inner">
        <div className="m-sheet-handle" aria-hidden="true" />
        <h2 id="mobile-settings-title" className="visually-hidden">
          产品与设置
        </h2>
        <div className="m-sheet-label">产品</div>
        <div className="m-sheet-group" role="group" aria-label="切换产品">
          {products.map((item) => {
            const active = item.product === product.product;
            return (
              <button
                key={item.product}
                className="m-action m-product-option"
                type="button"
                aria-pressed={active}
                onClick={() => {
                  onClose();
                  if (!active) onSwitchProduct(item.product);
                }}
              >
                <span className="mi-icon">
                  <ProductIcon profile={item.profile} product={item.product} />
                </span>
                <span>{item.profile.name || item.product}</span>
                {active ? <IconCheck className="chev m-check" /> : null}
              </button>
            );
          })}
          <button
            className="m-action"
            type="button"
            onClick={() => {
              onClose();
              onOpenCreateProduct();
            }}
          >
            <IconPlus />
            <span>新增产品…</span>
          </button>
        </div>

        <div className="m-sheet-label">外观</div>
        <div className="m-sheet-theme">
          <ThemeSwitch value={theme} onChange={onThemeChange} />
        </div>

        <div className="m-sheet-group">
          <a
            className="m-action"
            href={publicPath}
            target="_blank"
            rel="noopener noreferrer"
            title={`打开公开页 ${publicPath}`}
          >
            <IconGlobe />
            <span>打开公开页</span>
            <span className="sub">/p/{productId}/</span>
            <IconExternal className="chev" />
          </a>
          {websiteURL ? (
            <a
              className="m-action"
              href={websiteURL}
              target="_blank"
              rel="noopener noreferrer"
              title={`官网与源码 ${websiteURL}`}
            >
              <IconTag />
              <span>官网与源码</span>
              <IconExternal className="chev" />
            </a>
          ) : null}
          {releasesURL ? (
            <a
              className="m-action"
              href={releasesURL}
              target="_blank"
              rel="noopener noreferrer"
              title={`发布页 ${releasesURL}`}
            >
              <IconLink />
              <span>发布页</span>
              <IconExternal className="chev" />
            </a>
          ) : null}
        </div>

        <div className="m-sheet-group">
          <div
            className="m-action m-session"
            role="status"
            aria-label={connectionStatus}
            title={connectionStatus}
          >
            <span className="dot dot-green" aria-hidden="true" />
            <span>管理会话已连接</span>
            <span className="sub">{sessionNote}</span>
          </div>
          <button
            className="m-action danger"
            type="button"
            disabled={loggingOut}
            onClick={() => {
              onClose();
              onLogout();
            }}
          >
            <IconLogout />
            <span>{loggingOut ? '正在退出…' : '退出登录'}</span>
          </button>
        </div>
        {version ? (
          <div className="m-sheet-version" title={`版本 ${version}`}>
            <span className="visually-hidden">版本 </span>
            <span className="m-sheet-version-value">{version}</span>
          </div>
        ) : null}
      </div>
    </Modal>
  );
}
