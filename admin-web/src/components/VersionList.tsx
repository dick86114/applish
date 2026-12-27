import { useId, useMemo, useState } from 'react';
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
  formatBytes,
  formatDate,
  groupReleases,
  platformsPresent,
  releaseKey,
  versionLabel,
} from '../lib/format';
import {
  IconAndroid,
  IconChevronDown,
  IconDownload,
  IconLayers,
  IconMac,
  IconSearch,
  IconUpload,
} from './Icons';

interface VersionListProps {
  productId: string;
  releases: Release[];
  selectedKey: string | null;
  onSelect: (key: string) => void;
  onEdit: (key: string) => void;
  onRequestSetCurrent: (release: Release) => void;
  onOpenUpload: () => void;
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
      className="row-btn accent v-download-btn"
      href={downloadURL}
      download={asset.filename}
      referrerPolicy="no-referrer"
      aria-label={`下载安装包 ${version}（${context}）`}
    >
      <IconDownload />
      下载安装包
    </a>
  );
}

interface ReleaseRowProps {
  release: Release;
  productId: string;
  groupLabel: string;
  selected: boolean;
  onSelect: (key: string) => void;
  onEdit: (key: string) => void;
  onRequestSetCurrent: (release: Release) => void;
}

function ReleaseRow({
  release,
  productId,
  groupLabel,
  selected,
  onSelect,
  onEdit,
  onRequestSetCurrent,
}: ReleaseRowProps) {
  const [expanded, setExpanded] = useState(false);
  const panelId = useId();
  const key = releaseKey(release);
  const version = versionLabel(release.version);
  const context = `${groupLabel} · ${release.channel}`;
  const assets = release.assets ?? [];
  const multiple = assets.length > 1;
  const landingHref = canViewLandingPage(release)
    ? landingDownloadHref(productId, release.platform)
    : null;
  const notesHref = releaseNotesHref(release);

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
                <span className="badge badge-current">当前 latest</span>
              ) : null}
              {release.channel !== 'stable' ? (
                <span className="badge badge-beta">{channelBadgeLabel(release.channel)}</span>
              ) : null}
              {release.mandatory ? (
                <span className="badge badge-mandatory">强制更新</span>
              ) : null}
            </span>
            <span className="v-sub meta">{assetSummary(release)}</span>
          </span>
          <span className="v-date">{formatDate(release.publishedAt)}</span>
        </button>
        <div className="v-actions">
          <button
            className="row-btn"
            type="button"
            aria-label={`编辑 ${version}（${context}）`}
            onClick={() => onEdit(key)}
          >
            编辑
          </button>
          {!release.isLatest ? (
            <button
              className="row-btn accent"
              type="button"
              aria-label={`设为当前 ${version}（${context}）`}
              onClick={() => onRequestSetCurrent(release)}
            >
              设为当前
            </button>
          ) : null}
          {multiple ? (
            <button
              className="row-btn accent v-download-toggle"
              type="button"
              aria-expanded={expanded}
              aria-controls={panelId}
              aria-label={`下载安装包 (${assets.length}) ${version}（${context}）`}
              onClick={() => setExpanded((value) => !value)}
            >
              <IconDownload />
              下载安装包 ({assets.length})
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
          {landingHref ? (
            <a
              className="row-btn"
              href={landingHref}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={`查看下载页 ${version}（${context}）`}
            >
              查看下载页
            </a>
          ) : null}
          {notesHref ? (
            <a
              className="row-btn"
              href={notesHref}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={`发布说明 ${version}（${context}）`}
            >
              发布说明
            </a>
          ) : null}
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
  onSelect,
  onEdit,
  onRequestSetCurrent,
  onOpenUpload,
}: VersionListProps) {
  const [platformFilter, setPlatformFilter] = useState('all');
  const [channelFilter, setChannelFilter] = useState('all');
  const [query, setQuery] = useState('');

  const platforms = useMemo(() => platformsPresent(releases), [releases]);
  const channels = useMemo(() => channelsPresent(releases), [releases]);

  const effectivePlatform =
    platformFilter === 'all' || platforms.some((p) => p.platform === platformFilter)
      ? platformFilter
      : 'all';
  const effectiveChannel =
    channelFilter === 'all' || channels.includes(channelFilter) ? channelFilter : 'all';

  const normalizedQuery = query.trim().toLowerCase();

  const filtered = useMemo(() => {
    return releases.filter((release) => {
      if (effectivePlatform !== 'all' && release.platform !== effectivePlatform) return false;
      if (effectiveChannel !== 'all' && release.channel !== effectiveChannel) return false;
      if (normalizedQuery) {
        const haystack = [
          release.version,
          release.channel,
          ...release.assets.flatMap((a) => [a.filename, a.displayName ?? '']),
        ]
          .join(' ')
          .toLowerCase();
        if (!haystack.includes(normalizedQuery)) return false;
      }
      return true;
    });
  }, [releases, effectivePlatform, effectiveChannel, normalizedQuery]);

  const groups = useMemo(() => groupReleases(filtered), [filtered]);

  if (releases.length === 0) {
    return (
      <div className="empty-state">
        <span className="empty-icon" aria-hidden="true">
          <IconUpload />
        </span>
        <h2>暂无版本记录</h2>
        <p>上传第一个安装包，创建版本并发布到通道；公开落地页只展示 stable 通道的当前版本。</p>
        <button className="btn btn-primary" type="button" onClick={onOpenUpload}>
          <IconUpload />
          上传新安装包
        </button>
      </div>
    );
  }

  return (
    <>
      <div className="filters">
        <div className="seg" role="group" aria-label="按平台筛选">
          <button
            className={`seg-btn ${effectivePlatform === 'all' ? 'active' : ''}`}
            type="button"
            aria-pressed={effectivePlatform === 'all'}
            onClick={() => setPlatformFilter('all')}
          >
            全部 <span className="seg-count">{releases.length}</span>
          </button>
          {platforms.map((platform) => (
            <button
              key={platform.platform}
              className={`seg-btn ${effectivePlatform === platform.platform ? 'active' : ''}`}
              type="button"
              aria-pressed={effectivePlatform === platform.platform}
              onClick={() => setPlatformFilter(platform.platform)}
            >
              {platform.label} <span className="seg-count">{platform.count}</span>
            </button>
          ))}
        </div>
        <div className="seg" role="group" aria-label="按通道筛选">
          <button
            className={`seg-btn ${effectiveChannel === 'all' ? 'active' : ''}`}
            type="button"
            aria-pressed={effectiveChannel === 'all'}
            onClick={() => setChannelFilter('all')}
          >
            全部通道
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
        <label className="search">
          <IconSearch />
          <input
            type="search"
            value={query}
            placeholder="搜索版本或文件名"
            aria-label="搜索版本或文件名"
            onChange={(event) => setQuery(event.target.value)}
          />
        </label>
      </div>

      <div className="list-scroll">
        {groups.length === 0 ? (
          <div className="empty-state empty-state-compact">
            <h2>没有符合条件的版本</h2>
            <p>尝试清除筛选条件或更换搜索关键词。</p>
            <button
              className="btn btn-secondary"
              type="button"
              onClick={() => {
                setPlatformFilter('all');
                setChannelFilter('all');
                setQuery('');
              }}
            >
              清除筛选
            </button>
          </div>
        ) : (
          groups.map((group) => (
            <section
              key={group.platform}
              className="vgroup"
              aria-labelledby={`group-${group.platform}`}
            >
              <div className="vgroup-head">
                <h2 id={`group-${group.platform}`}>
                  <PlatformGlyph platform={group.platform} />
                  {group.label}
                </h2>
                <span>{group.releases.length} 个版本</span>
              </div>
              <ul className="vlist">
                {group.releases.map((release) => {
                  const key = releaseKey(release);
                  return (
                    <ReleaseRow
                      key={key}
                      release={release}
                      productId={productId}
                      groupLabel={group.label}
                      selected={key === selectedKey}
                      onSelect={onSelect}
                      onEdit={onEdit}
                      onRequestSetCurrent={onRequestSetCurrent}
                    />
                  );
                })}
              </ul>
            </section>
          ))
        )}
      </div>

      <p className="list-foot meta">
        共 {filtered.length} 条记录 · 公开落地页仅展示 stable 通道的当前版本
      </p>
    </>
  );
}
