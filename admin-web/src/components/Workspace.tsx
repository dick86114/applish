import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
} from 'react';
import { getReleases, listProducts, rollbackRelease } from '../api/client';
import { ApiError, describeError } from '../api/errors';
import type { ProductProfile, ProductSummary, Release, SessionInfo } from '../api/types';
import {
  canRotateProductToken,
  defaultSelectionKey,
  initialPlatformFor,
  platformLabel,
  platformOfReleaseKey,
  platformsPresent,
  productSourceOf,
  releaseKey,
  releasesForPlatform,
  runtimeVersionLabel,
  selectionForPlatformChange,
  sortReleases,
  versionLabel,
} from '../lib/format';
import {
  INSPECTOR_ELEMENT_ID,
  clampInspectorWidth,
  defaultInspectorWidth,
  inspectorBounds,
  inspectorLayoutModeFor,
  isMobileViewport,
  readStoredInspectorWidth,
  useViewportWidth,
  writeStoredInspectorWidth,
} from '../lib/layout';
import { focusElement } from '../lib/focus';
import type { ThemeMode } from '../lib/theme';
import { compareSemver } from '../lib/validation';
import { AnalyticsView } from './AnalyticsView';
import { BrandMark, IconLayers, IconUpload } from './Icons';
import { Inspector } from './Inspector';
import { CreateProductModal } from './CreateProductModal';
import { MobileActionSheet } from './MobileActionSheet';
import { MobileAppbar, MobileSettingsSheet, MobileTabbar } from './MobileShell';
import { ProductModal } from './ProductModal';
import { ResizeHandle } from './ResizeHandle';
import { RollbackModal } from './RollbackModal';
import { Sidebar, type WorkspaceView } from './Sidebar';
import { StorageView } from './StorageView';
import { Titlebar } from './Titlebar';
import type { ToastKind } from './Toast';
import { UploadModal, type PublishedInfo } from './UploadModal';
import { VersionList } from './VersionList';

const EMPTY_RELEASES: Release[] = [];

interface RollbackState {
  release: Release;
  targetVersion: string;
  isRollback: boolean;
}

interface WorkspaceProps {
  theme: ThemeMode;
  onThemeChange: (mode: ThemeMode) => void;
  session: SessionInfo | null;
  onLogout: () => void;
  loggingOut: boolean;
  showToast: (message: string, kind?: ToastKind) => void;
}

export function Workspace({
  theme,
  onThemeChange,
  session,
  onLogout,
  loggingOut,
  showToast,
}: WorkspaceProps) {
  const [products, setProducts] = useState<ProductSummary[] | null>(null);
  const [productId, setProductId] = useState<string | null>(null);
  const [profile, setProfile] = useState<ProductProfile | null>(null);
  const [releases, setReleases] = useState<Release[] | null>(null);
  const [selectedKey, setSelectedKey] = useState<string | null>(null);
  const [activePlatform, setActivePlatform] = useState<string | null>(null);
  const [status, setStatus] = useState<'loading' | 'ready' | 'error'>('loading');
  const [loadError, setLoadError] = useState<string | null>(null);
  const [modal, setModal] = useState<'upload' | 'product' | 'create-product' | null>(null);
  const [view, setView] = useState<WorkspaceView>('releases');
  const [rollback, setRollback] = useState<RollbackState | null>(null);
  const [focusNotesToken, setFocusNotesToken] = useState(0);
  const [inspectorWidth, setInspectorWidth] = useState<number | null>(() =>
    readStoredInspectorWidth(),
  );
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [actionRelease, setActionRelease] = useState<Release | null>(null);
  const [mobileDetailOpen, setMobileDetailOpen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [searchQuery, setSearchQuery] = useState('');
  const [mobileRefreshSignal, setMobileRefreshSignal] = useState(0);
  const viewportWidth = useViewportWidth();
  const mobile = isMobileViewport(viewportWidth);
  const seqRef = useRef(0);
  const productIdRef = useRef<string | null>(null);
  productIdRef.current = productId;
  const activePlatformRef = useRef<string | null>(null);
  activePlatformRef.current = activePlatform;
  const prevInspectorModeRef = useRef(inspectorLayoutModeFor(viewportWidth));
  const focusInInspectorRef = useRef(false);
  const focusRegionRef = useRef<'inspector' | 'resizer' | 'other'>('other');

  const loadAll = useCallback(async (preferredProduct?: string) => {
    const seq = ++seqRef.current;
    setStatus('loading');
    setLoadError(null);
    setActivePlatform(null);
    setMobileDetailOpen(false);
    setSettingsOpen(false);
    setActionRelease(null);
    setSearchOpen(false);
    setSearchQuery('');
    setDrawerOpen(false);
    try {
      const { products: list } = await listProducts();
      if (seq !== seqRef.current) return;
      setProducts(list);
      if (list.length === 0) {
        setProductId(null);
        setProfile(null);
        setReleases([]);
        setSelectedKey(null);
        setStatus('ready');
        return;
      }
      const pid =
        preferredProduct && list.some((item) => item.product === preferredProduct)
          ? preferredProduct
          : list[0].product;
      setProductId(pid);
      setProfile(null);
      setReleases(null);
      setSelectedKey(null);
      const detail = await getReleases(pid);
      if (seq !== seqRef.current) return;
      setProfile(detail.profile);
      setReleases(detail.releases);
      setActivePlatform(initialPlatformFor(detail.releases));
      setSelectedKey(defaultSelectionKey(sortReleases(detail.releases)));
      setStatus('ready');
    } catch (err) {
      if (seq !== seqRef.current) return;
      setStatus('error');
      setLoadError(describeError(err));
    }
  }, []);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const switchProduct = async (pid: string) => {
    if (pid === productIdRef.current) return;
    setDrawerOpen(false);
    setMobileDetailOpen(false);
    setSettingsOpen(false);
    setActionRelease(null);
    setSearchOpen(false);
    setSearchQuery('');
    setActivePlatform(null);
    const seq = ++seqRef.current;
    setProductId(pid);
    setProfile(null);
    setReleases(null);
    setSelectedKey(null);
    setFocusNotesToken(0);
    setStatus('loading');
    setLoadError(null);
    try {
      const detail = await getReleases(pid);
      if (seq !== seqRef.current) return;
      setProfile(detail.profile);
      setReleases(detail.releases);
      setActivePlatform(initialPlatformFor(detail.releases));
      setSelectedKey(defaultSelectionKey(sortReleases(detail.releases)));
      setStatus('ready');
    } catch (err) {
      if (seq !== seqRef.current) return;
      setStatus('error');
      setLoadError(describeError(err));
    }
  };

  const refresh = useCallback(
    async (opts: { select?: string; productId?: string } = {}) => {
      const pid = opts.productId ?? productIdRef.current;
      if (!pid) return;
      const seq = ++seqRef.current;
      try {
        const [productsRes, detail] = await Promise.all([listProducts(), getReleases(pid)]);
        if (seq !== seqRef.current) return;
        setProducts(productsRes.products);
        setProfile(detail.profile);
        setReleases(detail.releases);
        const selectedTarget =
          opts.select && detail.releases.some((r) => releaseKey(r) === opts.select)
            ? detail.releases.find((r) => releaseKey(r) === opts.select) ?? null
            : null;
        if (selectedTarget) {
          setActivePlatform(selectedTarget.platform);
          setSelectedKey(opts.select ?? null);
        } else {
          setSelectedKey((prev) => {
            if (prev && detail.releases.some((r) => releaseKey(r) === prev)) return prev;
            const platform =
              activePlatformRef.current && detail.releases.some((r) => r.platform === activePlatformRef.current)
                ? activePlatformRef.current
                : initialPlatformFor(detail.releases);
            return defaultSelectionKey(sortReleases(releasesForPlatform(detail.releases, platform)));
          });
        }
        setStatus('ready');
        setLoadError(null);
      } catch (err) {
        if (seq !== seqRef.current) return;
        if (err instanceof ApiError && err.status === 401) return;
        showToast(describeError(err), 'error');
      }
    },
    [showToast],
  );

  const currentSummary = products?.find((item) => item.product === productId) ?? null;
  const activeSummary = currentSummary ?? products?.[0] ?? null;
  const activeProductId = activeSummary?.product ?? productId ?? '';
  const displayProfile = profile ?? activeSummary?.profile ?? null;
  const currentReleases = releases ?? EMPTY_RELEASES;

  // Active platform is derived from current data; the state mirrors user
  // selection so it survives refreshes while stale platforms are ignored.
  const platforms = useMemo(() => platformsPresent(currentReleases), [currentReleases]);
  const effectivePlatform = useMemo(() => {
    if (activePlatform && platforms.some((item) => item.platform === activePlatform)) {
      return activePlatform;
    }
    return initialPlatformFor(currentReleases);
  }, [activePlatform, platforms, currentReleases]);
  const platformReleases = useMemo(
    () => releasesForPlatform(currentReleases, effectivePlatform),
    [currentReleases, effectivePlatform],
  );

  // Keep platform/selection valid whenever release data changes.
  useEffect(() => {
    if (!releases) return;
    const list = platformsPresent(releases);
    const currentPlatform =
      activePlatform && list.some((item) => item.platform === activePlatform)
        ? activePlatform
        : initialPlatformFor(releases);
    if (currentPlatform !== activePlatform) setActivePlatform(currentPlatform);
    const keyPlatform = platformOfReleaseKey(releases, selectedKey);
    if (
      selectedKey &&
      keyPlatform === currentPlatform &&
      releases.some((release) => releaseKey(release) === selectedKey)
    ) {
      return;
    }
    const nextKey = defaultSelectionKey(sortReleases(releasesForPlatform(releases, currentPlatform)));
    if (nextKey !== selectedKey) setSelectedKey(nextKey);
    // Intentionally keyed on release data only: explicit platform changes
    // update selectedKey synchronously in handlePlatformChange.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [releases]);

  const inspectorBoundsValue = inspectorBounds(viewportWidth);
  const effectiveInspectorWidth =
    inspectorWidth === null
      ? clampInspectorWidth(defaultInspectorWidth(viewportWidth), viewportWidth)
      : clampInspectorWidth(inspectorWidth, viewportWidth);
  const inspectorMode = inspectorLayoutModeFor(viewportWidth);
  const drawerMode = inspectorMode === 'drawer';
  const resizerEnabled =
    !mobile && view === 'releases' && inspectorMode === 'three-pane' && Boolean(activeSummary);
  const shellClass =
    view === 'storage'
      ? 'shell shell-storage'
      : view === 'analytics'
        ? 'shell shell-analytics'
        : resizerEnabled
          ? 'shell shell-resizable'
          : 'shell';
  const shellStyle =
    !mobile && view === 'releases' && inspectorMode === 'three-pane' && inspectorWidth !== null
      ? ({ '--insp-w': `${effectiveInspectorWidth}px` } as CSSProperties)
      : undefined;

  useEffect(() => {
    if (!drawerMode) setDrawerOpen(false);
  }, [drawerMode]);

  useEffect(() => {
    if (!mobile) {
      setMobileDetailOpen(false);
      setSettingsOpen(false);
      setActionRelease(null);
    }
  }, [mobile]);

  // Track whether focus is inside the inspector / on the separator so a
  // breakpoint resize can tell whether focus was hidden/unmounted by the
  // layout switch.
  useEffect(() => {
    const onFocusIn = (event: FocusEvent) => {
      const target = event.target;
      if (!(target instanceof HTMLElement)) {
        focusRegionRef.current = 'other';
        focusInInspectorRef.current = false;
        return;
      }
      if (target.closest(`#${INSPECTOR_ELEMENT_ID}`)) {
        focusRegionRef.current = 'inspector';
        focusInInspectorRef.current = true;
      } else if (target.closest('.resize-handle')) {
        focusRegionRef.current = 'resizer';
        focusInInspectorRef.current = false;
      } else {
        focusRegionRef.current = 'other';
        focusInInspectorRef.current = false;
      }
    };
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (target instanceof Element && target.closest('.resize-handle')) return;
      focusRegionRef.current = 'other';
      focusInInspectorRef.current = false;
    };
    document.addEventListener('focusin', onFocusIn);
    document.addEventListener('pointerdown', onPointerDown, true);
    return () => {
      document.removeEventListener('focusin', onFocusIn);
      document.removeEventListener('pointerdown', onPointerDown, true);
    };
  }, []);

  // When three-pane switches to the closed drawer, the inspector becomes
  // hidden. Move focus that was inside it (or on the unmounted separator) to
  // a visible target so it never drops to <body>. Leaving the drawer, the
  // Inspector cleanup keeps focus in the still-visible inspector (or this
  // moves a lost close button focus to the row).
  useLayoutEffect(() => {
    const previousMode = prevInspectorModeRef.current;
    if (previousMode === inspectorMode) return;
    prevInspectorModeRef.current = inspectorMode;
    const inspector = document.getElementById(INSPECTOR_ELEMENT_ID);
    const active = document.activeElement;
    const activeInside =
      inspector !== null && active instanceof Node && inspector.contains(active);
    const focusTarget = (): boolean => {
      const candidates = [
        '#release-inspector.is-open .inspector-close',
        '#release-inspector.inspector-fullscreen .insp-back',
        '.vselect[aria-pressed="true"]',
        '.main-head h1',
      ];
      for (const selector of candidates) {
        for (const node of Array.from(document.querySelectorAll<HTMLElement>(selector))) {
          if (focusElement(node)) return true;
        }
      }
      return false;
    };

    // Low-1: the separator unmounts when shrinking >=1181 -> <=1180/768;
    // focus falls to <body> without a focusin event for the lost element.
    if (focusRegionRef.current === 'resizer') {
      focusRegionRef.current = 'other';
      focusTarget();
      return;
    }
    if (!activeInside && !focusInInspectorRef.current) return;
    if (inspectorMode === 'drawer' && !drawerOpen) {
      focusTarget();
    } else if (inspectorMode !== 'drawer') {
      const nextInspector = document.getElementById(INSPECTOR_ELEMENT_ID);
      const activeIsBody =
        active === document.body || active === document.documentElement || active === null;
      if (activeIsBody || !nextInspector || !nextInspector.contains(active)) {
        focusTarget();
      }
    }
  }, [inspectorMode, drawerOpen]);

  const handleDragWidth = useCallback(
    (width: number) => {
      setInspectorWidth(clampInspectorWidth(width, viewportWidth));
    },
    [viewportWidth],
  );
  const handleCommitWidth = useCallback(
    (width: number) => {
      const next = clampInspectorWidth(width, viewportWidth);
      setInspectorWidth(next);
      writeStoredInspectorWidth(next);
    },
    [viewportWidth],
  );
  const handleResetWidth = useCallback(() => {
    setInspectorWidth(null);
    writeStoredInspectorWidth(null);
  }, []);
  const handleCancelDragWidth = useCallback(() => {
    setInspectorWidth(readStoredInspectorWidth());
  }, []);

  const selectedRelease = useMemo(
    () => platformReleases.find((release) => releaseKey(release) === selectedKey) ?? null,
    [platformReleases, selectedKey],
  );
  const mobileDetailVisible = mobile && mobileDetailOpen && Boolean(selectedRelease) && releases !== null;
  const rollbackTargetFor = (release: Release): string | null => {
    const others = currentReleases.filter(
      (item) =>
        item.platform === release.platform &&
        item.channel === release.channel &&
        item.version !== release.version,
    );
    if (others.length === 0) return null;
    const lower = others
      .filter((item) => compareSemver(item.version, release.version) < 0)
      .sort((a, b) => compareSemver(b.version, a.version));
    if (lower.length > 0) return lower[0].version;
    const sorted = [...others].sort((a, b) => compareSemver(b.version, a.version));
    return sorted[0].version;
  };

  useEffect(() => {
    if (!selectedRelease || !releases) {
      setDrawerOpen(false);
      setMobileDetailOpen(false);
      setActionRelease(null);
    }
  }, [selectedRelease, releases]);

  const handlePlatformChange = (platform: string) => {
    setActivePlatform(platform);
    if (releases) {
      setSelectedKey((prev) => selectionForPlatformChange(releases, platform, prev));
    }
    setFocusNotesToken(0);
    if (mobile) setMobileDetailOpen(false);
  };

  const handleSelect = (key: string) => {
    setSelectedKey(key);
    setFocusNotesToken(0);
    if (drawerMode) setDrawerOpen(true);
    if (mobile) setMobileDetailOpen(true);
  };

  const handleEdit = (key: string) => {
    setSelectedKey(key);
    setFocusNotesToken((token) => token + 1);
    if (drawerMode) setDrawerOpen(true);
    if (mobile) setMobileDetailOpen(true);
  };

  const handleNavigate = (next: WorkspaceView) => {
    if (next !== 'releases') {
      setDrawerOpen(false);
      setMobileDetailOpen(false);
      setActionRelease(null);
      setSearchOpen(false);
      setSearchQuery('');
    }
    setView(next);
  };

  const handleReleaseSaved = async (updated: Release) => {
    await refresh();
    if (updated.channel === 'stable') {
      showToast(`已保存 ${versionLabel(updated.version)} 的更改，公开页已重新生成`, 'success');
    } else {
      showToast(
        `已保存 ${versionLabel(updated.version)} 的更改（${updated.channel} 通道，不影响公开落地页）`,
        'success',
      );
    }
  };

  const handlePublished = async (info: PublishedInfo) => {
    const key = `${info.platform}/${info.channel}/${info.version}`;
    setView('releases');
    await refresh({ select: key });
    if (info.channel === 'stable') {
      showToast(`已发布 ${versionLabel(info.version)} 到 stable，公开页已更新`, 'success');
    } else {
      showToast(`已发布 ${versionLabel(info.version)} 到 ${info.channel}（不影响公开落地页）`, 'success');
    }
  };

  const handleProductSaved = async () => {
    await refresh();
    setModal(null);
    showToast('产品信息已保存，公开页已重新生成', 'success');
  };

  const handleProductCreated = useCallback(
    async ({ product }: { product: string; profile: ProductProfile }) => {
      setView('releases');
      await loadAll(product);
    },
    [loadAll],
  );

  const requestRollback = (release: Release) => {
    if (release.isLatest) {
      const target = rollbackTargetFor(release);
      if (!target) return;
      setRollback({ release, targetVersion: target, isRollback: true });
    } else {
      setRollback({ release, targetVersion: release.version, isRollback: false });
    }
  };

  const requestSetCurrent = (release: Release) => {
    if (release.isLatest) return;
    setRollback({ release, targetVersion: release.version, isRollback: false });
  };

  const confirmRollback = async () => {
    if (!rollback || !activeProductId) return;
    const { release, targetVersion, isRollback } = rollback;
    await rollbackRelease(activeProductId, {
      platform: release.platform,
      channel: release.channel,
      version: targetVersion,
    });
    await refresh();
    if (release.channel === 'stable') {
      showToast(
        isRollback
          ? `已回滚：公开页当前展示 ${versionLabel(targetVersion)}`
          : `已设为当前版本，公开页已更新（${versionLabel(targetVersion)}）`,
        'success',
      );
    } else {
      showToast(
        isRollback
          ? `已回滚 ${release.channel} 通道到 ${versionLabel(targetVersion)}（不影响公开页）`
          : `已更新 ${release.channel} 通道当前版本为 ${versionLabel(targetVersion)}（不影响公开页）`,
        'success',
      );
    }
  };

  const host =
    typeof window !== 'undefined' && window.location.host ? window.location.host : '本机';
  // Running container/build version reported by GET /api/v1/admin/session;
  // hidden when absent or invalid instead of showing a placeholder.
  const runtimeVersion = runtimeVersionLabel(session?.version);

  if (!products) {
    return (
      <div className="desktop">
        <div className="admin-window">
          {status === 'error' ? (
            <div className="workspace-state" role="alert">
              <BrandMark className="state-mark" />
              <h1>无法加载管理数据</h1>
              <p>{loadError ?? '请稍后重试。'}</p>
              <button
                className="btn btn-primary"
                type="button"
                onClick={() => void loadAll(productId ?? undefined)}
              >
                重试
              </button>
            </div>
          ) : (
            <div className="workspace-state" role="status">
              <span className="spinner" aria-hidden="true" />
              <p>正在加载产品与版本…</p>
            </div>
          )}
        </div>
      </div>
    );
  }

  const renderReleaseHeader = () => (
    <div className="main-head">
      <h1 tabIndex={-1}>版本</h1>
      <button
        className="btn btn-primary upload-btn"
        type="button"
        aria-label="上传新安装包"
        title="上传新安装包"
        onClick={() => setModal('upload')}
      >
        <IconUpload />
        <span className="upload-label">上传安装包</span>
      </button>
    </div>
  );

  return (
    <div className={`desktop ${mobile ? 'is-mobile' : ''}`}>
      <div className={`admin-window ${mobile ? 'admin-mobile' : ''}`}>
        {products.length === 0 || !activeSummary ? (
          <div className="workspace-state">
            <BrandMark className="state-mark" />
            <h1>尚未配置产品</h1>
            <p>
              服务端还没有可管理的产品。点击「新增产品」生成发布令牌，或在服务端配置 DIST_TOKENS
              后刷新。
            </p>
            <div className="state-actions">
              <button
                className="btn btn-primary"
                type="button"
                onClick={() => setModal('create-product')}
              >
                新增产品
              </button>
              <button className="btn btn-secondary" type="button" onClick={() => void loadAll()}>
                刷新
              </button>
              <button
                className="btn btn-secondary"
                type="button"
                onClick={onLogout}
                disabled={loggingOut}
              >
                退出登录
              </button>
            </div>
          </div>
        ) : (
          <>
            {mobile ? (
              mobileDetailVisible ? null : (
                <MobileAppbar
                  product={activeSummary}
                  view={view}
                  onOpenSettings={() => setSettingsOpen(true)}
                  onOpenProduct={() => setModal('product')}
                  searchOpen={searchOpen}
                  onToggleSearch={() => {
                    if (searchOpen) {
                      setSearchOpen(false);
                      setSearchQuery('');
                    } else {
                      setSearchOpen(true);
                    }
                  }}
                  onRefresh={() => setMobileRefreshSignal((value) => value + 1)}
                />
              )
            ) : (
              <Titlebar
                products={products}
                product={activeSummary}
                host={host}
                session={session}
                onSwitchProduct={(pid) => void switchProduct(pid)}
                onOpenCreateProduct={() => setModal('create-product')}
                onOpenProduct={() => setModal('product')}
              />
            )}
            <div
              className={shellClass}
              style={shellStyle}
              hidden={mobileDetailVisible ? true : undefined}
            >
              {!mobile ? (
                <Sidebar
                  profile={displayProfile}
                  productId={activeProductId}
                  releaseCount={releases ? releases.length : activeSummary.releaseCount}
                  theme={theme}
                  view={view}
                  loggingOut={loggingOut}
                  version={runtimeVersion}
                  onThemeChange={onThemeChange}
                  onNavigate={handleNavigate}
                  onLogout={onLogout}
                />
              ) : null}

              {view === 'storage' ? (
                <StorageView
                  key={activeProductId}
                  productId={activeProductId}
                  productName={displayProfile?.name || activeProductId}
                  releases={currentReleases}
                  showToast={showToast}
                  onChanged={() => refresh()}
                />
              ) : view === 'analytics' ? (
                <AnalyticsView
                  key={activeProductId}
                  productId={activeProductId}
                  productName={displayProfile?.name || activeProductId}
                  showToast={showToast}
                  refreshSignal={mobile ? mobileRefreshSignal : undefined}
                />
              ) : (
                <>
                  <main className="main">
                    {renderReleaseHeader()}

                    {status === 'error' && releases === null ? (
                      <div className="main-state" role="alert">
                        <h2>无法加载版本</h2>
                        <p>{loadError ?? '请稍后重试。'}</p>
                        <button
                          className="btn btn-primary"
                          type="button"
                          onClick={() => void loadAll(activeProductId)}
                        >
                          重试
                        </button>
                      </div>
                    ) : status === 'loading' && releases === null ? (
                      <div className="main-state" role="status">
                        <span className="spinner" aria-hidden="true" />
                        <p>正在加载 {displayProfile?.name || activeProductId} 的版本…</p>
                      </div>
                    ) : (
                      <VersionList
                        key={activeProductId}
                        productId={activeProductId}
                        releases={currentReleases}
                        selectedKey={selectedKey}
                        activePlatform={effectivePlatform ?? ''}
                        onPlatformChange={handlePlatformChange}
                        onSelect={handleSelect}
                        onEdit={handleEdit}
                        onRequestSetCurrent={requestSetCurrent}
                        onOpenUpload={() => setModal('upload')}
                        mobile={mobile}
                        onOpenActions={mobile ? (release) => setActionRelease(release) : undefined}
                        searchOpen={searchOpen}
                        onSearchOpenChange={setSearchOpen}
                        searchQuery={searchQuery}
                        onSearchQueryChange={setSearchQuery}
                      />
                    )}
                  </main>

                  {!mobile ? (
                    <>
                      {resizerEnabled ? (
                        <ResizeHandle
                          width={effectiveInspectorWidth}
                          min={inspectorBoundsValue.min}
                          max={inspectorBoundsValue.max}
                          viewportWidth={viewportWidth}
                          onDragWidth={handleDragWidth}
                          onCommitWidth={handleCommitWidth}
                          onReset={handleResetWidth}
                          onCancelDrag={handleCancelDragWidth}
                        />
                      ) : null}

                      {drawerMode ? (
                        <div
                          className={`inspector-backdrop ${
                            drawerOpen && selectedRelease && releases ? 'is-open' : ''
                          }`}
                          aria-hidden="true"
                          onMouseDown={(event) => {
                            if (event.target !== event.currentTarget) return;
                            // Keep the trigger's focus from blurring to <body> so the
                            // drawer cleanup can restore it when the backdrop closes.
                            event.preventDefault();
                            setDrawerOpen(false);
                          }}
                        />
                      ) : null}

                      {selectedRelease && releases ? (
                        <Inspector
                          key={`${activeProductId}:${releaseKey(selectedRelease)}`}
                          productId={activeProductId}
                          release={selectedRelease}
                          rollbackTarget={
                            selectedRelease.isLatest
                              ? rollbackTargetFor(selectedRelease)
                              : selectedRelease.version
                          }
                          focusNotesToken={focusNotesToken}
                          onSave={handleReleaseSaved}
                          onRequestRollback={requestRollback}
                          showToast={showToast}
                          drawer={drawerMode}
                          drawerOpen={drawerMode && drawerOpen}
                          modalAbove={Boolean(modal || rollback)}
                          onCloseDrawer={() => setDrawerOpen(false)}
                        />
                      ) : drawerMode ? null : (
                        <aside
                          id={INSPECTOR_ELEMENT_ID}
                          className="inspector inspector-empty"
                          aria-label="版本详情与编辑"
                        >
                          <div className="insp-empty">
                            <IconLayers className="insp-empty-icon" />
                            <h2>选择版本</h2>
                            <p>从左侧选择版本查看详情。</p>
                          </div>
                        </aside>
                      )}
                    </>
                  ) : null}
                </>
              )}
            </div>

            {mobileDetailVisible && selectedRelease && releases ? (
              <Inspector
                key={`${activeProductId}:${releaseKey(selectedRelease)}`}
                productId={activeProductId}
                release={selectedRelease}
                rollbackTarget={
                  selectedRelease.isLatest
                    ? rollbackTargetFor(selectedRelease)
                    : selectedRelease.version
                }
                focusNotesToken={focusNotesToken}
                onSave={handleReleaseSaved}
                onRequestRollback={requestRollback}
                showToast={showToast}
                fullscreen
                modalAbove={Boolean(modal || rollback)}
                onCloseDrawer={() => setMobileDetailOpen(false)}
              />
            ) : null}

            {mobile && !mobileDetailVisible ? (
              <MobileTabbar view={view} onNavigate={handleNavigate} />
            ) : null}
          </>
        )}

        {mobile && settingsOpen && activeSummary && products.length > 0 ? (
          <MobileSettingsSheet
            products={products}
            product={activeSummary}
            profile={displayProfile}
            productId={activeProductId}
            theme={theme}
            session={session}
            host={host}
            loggingOut={loggingOut}
            version={runtimeVersion}
            onSwitchProduct={(pid) => void switchProduct(pid)}
            onOpenCreateProduct={() => setModal('create-product')}
            onThemeChange={onThemeChange}
            onLogout={onLogout}
            onClose={() => setSettingsOpen(false)}
          />
        ) : null}
        {mobile && actionRelease ? (
          <MobileActionSheet
            release={actionRelease}
            productId={activeProductId}
            onClose={() => setActionRelease(null)}
            onEdit={() => {
              if (actionRelease) handleEdit(releaseKey(actionRelease));
            }}
            onRequestSetCurrent={requestSetCurrent}
            showToast={showToast}
          />
        ) : null}
        {modal === 'upload' && activeSummary ? (
          <UploadModal
            productId={activeProductId}
            productName={displayProfile?.name || activeProductId}
            onClose={() => setModal(null)}
            onPublished={handlePublished}
          />
        ) : null}
        {modal === 'product' && displayProfile && activeSummary ? (
          <ProductModal
            productId={activeProductId}
            profile={displayProfile}
            source={productSourceOf(activeSummary)}
            canRotateToken={canRotateProductToken(activeSummary)}
            onClose={() => setModal(null)}
            onSaved={handleProductSaved}
          />
        ) : null}
        {modal === 'create-product' ? (
          <CreateProductModal onClose={() => setModal(null)} onCreated={handleProductCreated} />
        ) : null}
        {rollback ? (
          <RollbackModal
            platformLabel={platformLabel(rollback.release.platform)}
            channel={rollback.release.channel}
            fromVersion={rollback.release.version}
            toVersion={rollback.targetVersion}
            isRollback={rollback.isRollback}
            onClose={() => setRollback(null)}
            onConfirm={confirmRollback}
          />
        ) : null}
      </div>
    </div>
  );
}
