import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent } from 'react';
import type { Release, ReleaseAsset } from '../api/types';
import {
  canViewLandingPage,
  landingDownloadHref,
  releaseNotesHref,
  resolveAssetDownloadURL,
} from '../lib/download';
import {
  archLabel,
  assetSummary,
  channelBadgeLabel,
  channelsPresent,
  compactAssetSummary,
  formatBytes,
  formatDate,
  formatShortDate,
  platformsPresent,
  releaseKey,
  versionLabel,
} from '../lib/format';
import {
  IconAlert,
  IconAndroid,
  IconCheck,
  IconChevronDown,
  IconDownload,
  IconEdit,
  IconExternal,
  IconLayers,
  IconLink,
  IconMac,
  IconMore,
  IconRollback,
  IconSearch,
  IconUpload,
} from './Icons';
import { RowMenu, type RowMenuItem } from './RowMenu';

interface VersionListProps {
  productId: string;
  releases: Release[];
  selectedKey: string | null;
  activePlatform: string;
  onPlatformChange: (platform: string) => void;
  onSelect: (key: string) => void;
  onEdit: (key: string) => void;
  onRequestSetCurrent: (release: Release) => void;
  onOpenUpload: () => void;
  /** <=768px mobile shell: compact rows, action sheet trigger instead of menu. */
  mobile?: boolean;
  onOpenActions?: (release: Release) => void;
  searchOpen?: boolean;
  onSearchOpenChange?: (open: boolean) => void;
  searchQuery?: string;
  onSearchQueryChange?: (query: string) => void;
}

function PlatformGlyph({ platform }: { platform: string }) {
  if (platform === 'mac') return <IconMac />;
  if (platform === 'android') return <IconAndroid />;
  return <IconLayers />;
}

interface SingleAssetDownloadProps {
  asset: ReleaseAsset;
  release: Release;
  productId: string;
  version: string;
  context: string;
}

function SingleAssetDownload({
  asset,
  release,
  productId,
  version,
  context,
}: SingleAssetDownloadProps) {
  const downloadURL = resolveAssetDownloadURL(asset, release, productId);
  if (!downloadURL) return null;
  return (
    <a
      className="row-icon-btn accent v-download-btn"
      href={downloadURL}
      download={asset.filename}
      referrerPolicy="no-referrer"
      aria-label={`下载安装包 ${version}（${context}）`}
      title={`下载安装包 ${version}（${context}）`}
    >
      <IconDownload />
      <span className="visually-hidden">下载安装包</span>
    </a>
  );
}

interface ReleaseRowProps {
  release: Release;
  productId: string;
  context: string;
  selected: boolean;
  mobile: boolean;
  onSelect: (key: string) => void;
  onEdit: (key: string) => void;
  onRequestSetCurrent: (release: Release) => void;
  onOpenActions?: (release: Release) => void;
}

function ReleaseRow({
  release,
  productId,
  context,
  selected,
  mobile,
  onSelect,
  onEdit,
  onRequestSetCurrent,
  onOpenActions,
}: ReleaseRowProps) {
  const [expanded, setExpanded] = useState(false);
  const panelId = useId();
  const key = releaseKey(release);
  const version = versionLabel(release.version);
  const assets = release.assets ?? [];
  const multiple = assets.length > 1;
  const landingHref = canViewLandingPage(release)
    ? landingDownloadHref(productId, release.platform)
    : null;
  const notesHref = releaseNotesHref(release);
  const shortDate = formatShortDate(release.publishedAt);
  const fullDate = formatDate(release.publishedAt);

  const menuItems: RowMenuItem[] = [
    {
      key: 'edit',
      label: '编辑更新日志',
      ariaLabel: `编辑 ${version}（${context}）`,
      icon: <IconEdit />,
      onSelect: () => onEdit(key),
    },
  ];
  if (!release.isLatest) {
    menuItems.push({
      key: 'current',
      label: '设为当前版本',
      ariaLabel: `设为当前 ${version}（${context}）`,
      icon: <IconRollback />,
      onSelect: () => onRequestSetCurrent(release),
    });
  }
  if (notesHref) {
    menuItems.push({
      key: 'notes',
      label: '发布说明',
      ariaLabel: `发布说明 ${version}（${context}）`,
      icon: <IconExternal />,
      href: notesHref,
    });
  }
  if (landingHref) {
    menuItems.push({
      key: 'landing',
      label: '查看下载页',
      ariaLabel: `查看下载页 ${version}（${context}）`,
      icon: <IconLink />,
      href: landingHref,
    });
  }

  return (
    <li className={`vrow ${selected ? 'selected' : ''} ${expanded ? 'expanded' : ''}`}>
      <div className="vrow-main">
        <button
          className="vselect"
          type="button"
          aria-pressed={selected}
          onClick={() => onSelect(key)}
        >
          <span className="v-main">
            <span className="v-line">
              <span className="v-ver">{version}</span>
              {release.isLatest ? (
                <span className="badge badge-current" title="当前 latest">
                  <IconCheck className="badge-ic" />
                  latest
                </span>
              ) : null}
              {release.channel !== 'stable' ? (
                <span className="badge badge-beta">{channelBadgeLabel(release.channel)}</span>
              ) : null}
              {release.mandatory ? (
                <span
                  className="badge badge-mandatory"
                  title="客户端将要求用户必须更新到此版本"
                >
                  <IconAlert className="badge-ic" />
                  强制更新
                </span>
              ) : null}
            </span>
            <span className="v-sub">
              {mobile ? compactAssetSummary(release) : assetSummary(release)}
              {mobile ? (
                <span className="v-date-inline" title={fullDate}>
                  {' '}
                  · {shortDate}
                </span>
              ) : null}
            </span>
          </span>
          <span className="v-date" title={fullDate}>
            {shortDate}
          </span>
        </button>
        <div className="v-actions">
          {multiple ? (
            <button
              className="row-icon-btn accent v-download-toggle"
              type="button"
              aria-expanded={expanded}
              aria-controls={panelId}
              aria-label={`下载安装包 (${assets.length}) ${version}（${context}）`}
              title={`下载安装包 (${assets.length}) ${version}（${context}）`}
              onClick={() => setExpanded((value) => !value)}
            >
              <IconDownload />
              <span className="visually-hidden">下载安装包 ({assets.length})</span>
              <IconChevronDown className="v-chevron" />
            </button>
          ) : assets.length === 1 ? (
            <SingleAssetDownload
              asset={assets[0]}
              release={release}
              productId={productId}
              version={version}
              context={context}
            />
          ) : null}
          {mobile ? (
            <button
              className="row-icon-btn v-more-btn"
              type="button"
              aria-label={`更多操作 ${version}（${context}）`}
              aria-haspopup="dialog"
              title="更多操作"
              onClick={() => onOpenActions?.(release)}
            >
              <IconMore />
            </button>
          ) : (
            <RowMenu
              triggerLabel={`更多操作 ${version}（${context}）`}
              menuLabel={`${version} 操作`}
              items={menuItems}
            />
          )}
        </div>
      </div>
      {multiple ? (
        <div className="v-download-panel" id={panelId} hidden={!expanded}>
          <ul className="v-download-list" aria-label={`${version} 安装包列表`}>
            {assets.map((asset, index) => {
              const downloadURL = resolveAssetDownloadURL(asset, release, productId);
              const displayName = (asset.displayName ?? '').trim() || archLabel(asset.arch);
              return (
                <li
                  className="v-download-item"
                  key={`${asset.arch}:${asset.filename}:${index}`}
                >
                  <span className="v-download-info">
                    <span className="v-download-title">{displayName}</span>
                    <span className="v-download-file mono">{asset.filename}</span>
                    <span className="v-download-meta">{formatBytes(asset.size)}</span>
                  </span>
                  {downloadURL ? (
                    <a
                      className="row-btn accent v-download-link"
                      href={downloadURL}
                      download={asset.filename}
                      referrerPolicy="no-referrer"
                      aria-label={`下载 ${asset.filename}（${version} · ${context}）`}
                    >
                      <IconDownload />
                      下载
                    </a>
                  ) : (
                    <span className="v-download-unavailable meta">下载地址不可用</span>
                  )}
                </li>
              );
            })}
          </ul>
        </div>
      ) : null}
    </li>
  );
}

export function VersionList({
  productId,
  releases,
  selectedKey,
  activePlatform,
  onPlatformChange,
  onSelect,
  onEdit,
  onRequestSetCurrent,
  onOpenUpload,
  mobile = false,
  onOpenActions,
  searchOpen,
  onSearchOpenChange,
  searchQuery,
  onSearchQueryChange,
}: VersionListProps) {
  const [channelFilter, setChannelFilter] = useState('all');
  const [localSearchOpen, setLocalSearchOpen] = useState(false);
  const [localQuery, setLocalQuery] = useState('');
  const baseId = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const lastPlatformRef = useRef('');

  const searchIsOpen = searchOpen ?? localSearchOpen;
  const query = searchQuery ?? localQuery;

  const setSearchOpen = (open: boolean) => {
    if (onSearchOpenChange) onSearchOpenChange(open);
    else setLocalSearchOpen(open);
  };
  const setQuery = (value: string) => {
    if (onSearchQueryChange) onSearchQueryChange(value);
    else setLocalQuery(value);
  };

  const platforms = useMemo(() => platformsPresent(releases), [releases]);
  const effectivePlatform = platforms.some((item) => item.platform === activePlatform)
    ? activePlatform
    : (platforms[0]?.platform ?? '');
  const platformReleases = useMemo(
    () => releases.filter((release) => release.platform === effectivePlatform),
    [releases, effectivePlatform],
  );
  const channels = useMemo(() => channelsPresent(platformReleases), [platformReleases]);
  const effectiveChannel =
    channelFilter === 'all' || channels.includes(channelFilter) ? channelFilter : 'all';
  const normalizedQuery = query.trim().toLowerCase();

  useEffect(() => {
    if (searchIsOpen) inputRef.current?.focus();
  }, [searchIsOpen]);

  // A channel filter belongs to the platform it was chosen on; switching
  // platforms (by tab, keyboard, or a refresh changing the active platform)
  // always falls back to 全部通道.
  useEffect(() => {
    if (lastPlatformRef.current === effectivePlatform) return;
    lastPlatformRef.current = effectivePlatform;
    setChannelFilter('all');
  }, [effectivePlatform]);

  const handlePlatformSelect = (platform: string) => {
    if (platform === effectivePlatform) return;
    setChannelFilter('all');
    onPlatformChange(platform);
  };

  const matchesQuery = (release: Release): boolean => {
    if (!normalizedQuery) return true;
    const haystack = [
      release.version,
      release.channel,
      ...release.assets.flatMap((a) => [a.filename, a.displayName ?? '']),
    ]
      .join(' ')
      .toLowerCase();
    return haystack.includes(normalizedQuery);
  };

  const rowsForPlatform = (platform: string): Release[] => {
    const scoped = releases.filter((release) => release.platform === platform);
    const scopedChannels = channelsPresent(scoped);
    const channel =
      platform === effectivePlatform
        ? effectiveChannel
        : channelFilter !== 'all' && scopedChannels.includes(channelFilter)
          ? channelFilter
          : 'all';
    return scoped.filter((release) => {
      if (channel !== 'all' && release.channel !== channel) return false;
      return matchesQuery(release);
    });
  };

  const clearFilters = () => {
    setChannelFilter('all');
    setQuery('');
  };

  const closeSearch = () => {
    setQuery('');
    setSearchOpen(false);
    const target =
      document.querySelector<HTMLElement>('[data-search-toggle]') ??
      document.querySelector<HTMLElement>('[data-mobile-search]');
    target?.focus({ preventScroll: true });
  };

  const handleTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>, index: number) => {
    if (platforms.length === 0) return;
    let next: number | null = null;
    if (event.key === 'ArrowRight') next = (index + 1) % platforms.length;
    else if (event.key === 'ArrowLeft') next = (index - 1 + platforms.length) % platforms.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = platforms.length - 1;
    if (next === null) return;
    event.preventDefault();
    handlePlatformSelect(platforms[next].platform);
    tabRefs.current[next]?.focus();
  };

  if (releases.length === 0) {
    return (
      <div className="empty-state">
        <span className="empty-icon" aria-hidden="true">
          <IconUpload />
        </span>
        <h2>暂无版本记录</h2>
        <p>上传第一个安装包，创建第一个版本。</p>
        <button className="btn btn-primary" type="button" onClick={onOpenUpload}>
          <IconUpload />
          上传新安装包
        </button>
      </div>
    );
  }

  return (
    <>
      <div
        className={`platform-tabs ${mobile ? 'platform-tabs-mobile' : ''}`}
        role="tablist"
        aria-label="平台"
      >
        {platforms.map((platform, index) => {
          const selected = platform.platform === effectivePlatform;
          return (
            <button
              key={platform.platform}
              ref={(node) => {
                tabRefs.current[index] = node;
              }}
              id={`${baseId}-tab-${index}`}
              className={`ptab ${selected ? 'active' : ''}`}
              type="button"
              role="tab"
              aria-selected={selected}
              aria-controls={`${baseId}-panel-${index}`}
              tabIndex={selected ? 0 : -1}
              onClick={() => {
                handlePlatformSelect(platform.platform);
              }}
              onKeyDown={(event) => handleTabKeyDown(event, index)}
            >
              <PlatformGlyph platform={platform.platform} />
              {platform.label}
              <span className="ptab-count">{platform.count}</span>
            </button>
          );
        })}
      </div>

      <div className="filters list-toolbar">
        {channels.length > 1 ? (
          <div className="seg channel-seg" role="group" aria-label="按通道筛选">
            <button
              className={`seg-btn ${effectiveChannel === 'all' ? 'active' : ''}`}
              type="button"
              aria-pressed={effectiveChannel === 'all'}
              aria-label="全部通道"
              onClick={() => setChannelFilter('all')}
            >
              全部
            </button>
            {channels.map((channel) => (
              <button
                key={channel}
                className={`seg-btn ${effectiveChannel === channel ? 'active' : ''}`}
                type="button"
                aria-pressed={effectiveChannel === channel}
                onClick={() => setChannelFilter(channel)}
              >
                {channel}
              </button>
            ))}
          </div>
        ) : null}
        <div className="search-box">
          {!mobile ? (
            <button
              className="icon-btn search-toggle"
              type="button"
              data-search-toggle
              aria-label="搜索版本"
              title="搜索版本"
              aria-expanded={searchIsOpen}
              onClick={() => {
                if (searchIsOpen) closeSearch();
                else setSearchOpen(true);
              }}
            >
              <IconSearch />
            </button>
          ) : null}
          {searchIsOpen ? (
            <label className="search">
              <IconSearch />
              <input
                ref={inputRef}
                type="search"
                value={query}
                placeholder="搜索版本或文件名"
                aria-label="搜索版本或文件名"
                onChange={(event) => setQuery(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key === 'Escape') {
                    event.preventDefault();
                    closeSearch();
                  }
                }}
              />
            </label>
          ) : null}
        </div>
      </div>

      <div className="list-scroll">
        {platforms.map((platform, index) => {
          const visible = platform.platform === effectivePlatform;
          const rows = rowsForPlatform(platform.platform);
          return (
            <section
              key={platform.platform}
              id={`${baseId}-panel-${index}`}
              role="tabpanel"
              aria-labelledby={`${baseId}-tab-${index}`}
              className="platform-panel"
              hidden={!visible}
            >
              {rows.length === 0 ? (
                <div className="empty-state empty-state-compact">
                  <h2>没有符合条件的版本</h2>
                  <button className="btn btn-secondary" type="button" onClick={clearFilters}>
                    清除筛选
                  </button>
                </div>
              ) : (
                <ul className="vlist" aria-label={`${platform.label} 版本列表`}>
                  {rows.map((release) => {
                    const key = releaseKey(release);
                    const context = `${platform.label} · ${release.channel}`;
                    return (
                      <ReleaseRow
                        key={key}
                        release={release}
                        productId={productId}
                        context={context}
                        selected={key === selectedKey}
                        mobile={mobile}
                        onSelect={onSelect}
                        onEdit={onEdit}
                        onRequestSetCurrent={onRequestSetCurrent}
                        onOpenActions={onOpenActions}
                      />
                    );
                  })}
                </ul>
              )}
            </section>
          );
        })}
      </div>
    </>
  );
}
