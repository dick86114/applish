import { useId, useState } from 'react';
import type { Release } from '../api/types';
import { copyText } from '../lib/clipboard';
import {
  archLabel,
  formatBytes,
  formatDate,
  platformLabel,
  versionLabel,
} from '../lib/format';
import {
  canViewLandingPage,
  landingDownloadHref,
  releaseNotesHref,
  resolveAssetDownloadURL,
} from '../lib/download';
import {
  IconCheck,
  IconChevronDown,
  IconCopy,
  IconDownload,
  IconEdit,
  IconExternal,
  IconLink,
  IconRollback,
  IconTag,
} from './Icons';
import { Modal } from './Modal';
import type { ToastKind } from './Toast';

interface MobileActionSheetProps {
  release: Release;
  productId: string;
  onClose: () => void;
  onEdit: () => void;
  onRequestSetCurrent: (release: Release) => void;
  showToast: (message: string, kind?: ToastKind) => void;
}

/** Row actions bottom sheet for the mobile version list. */
export function MobileActionSheet({
  release,
  productId,
  onClose,
  onEdit,
  onRequestSetCurrent,
  showToast,
}: MobileActionSheetProps) {
  const [downloadsOpen, setDownloadsOpen] = useState(false);
  const panelId = useId();
  const version = versionLabel(release.version);
  const platform = platformLabel(release.platform);
  const context = `${platform} · ${release.channel}`;
  const assets = release.assets ?? [];
  const multiple = assets.length > 1;
  const totalBytes = assets.reduce((sum, asset) => sum + (Number.isFinite(asset.size) ? asset.size : 0), 0);
  const firstAsset = assets[0];
  const landingHref = canViewLandingPage(release)
    ? landingDownloadHref(productId, release.platform)
    : null;
  const notesHref = releaseNotesHref(release);

  const handleCopyHash = async (asset: (typeof assets)[number]) => {
    const ok = await copyText(asset.sha256);
    showToast(ok ? '已复制 SHA-256' : '复制失败，请手动选择复制', ok ? 'success' : 'error');
  };

  return (
    <Modal onClose={onClose} labelledBy="mobile-action-title" variant="bottom-sheet">
      <div className="m-sheet-inner">
        <div className="m-sheet-handle" aria-hidden="true" />
        <h2 id="mobile-action-title" className="m-sheet-title">
          <span className="visually-hidden">版本操作 </span>
          <span>{version}</span>
          <span className={`badge ${release.channel !== 'stable' ? 'badge-beta' : ''}`}>
            {release.channel}
          </span>
          {release.isLatest ? (
            <span className="badge badge-current">
              <IconCheck className="badge-ic" />
              latest
            </span>
          ) : null}
          <span className="sub">
            {platform} · {formatDate(release.publishedAt)}
          </span>
        </h2>

        <div className="m-sheet-group">
          {multiple ? (
            <>
              <button
                className="m-action"
                type="button"
                aria-expanded={downloadsOpen}
                aria-controls={panelId}
                aria-label={`下载安装包 (${assets.length}) ${version}（${context}）`}
                onClick={() => setDownloadsOpen((value) => !value)}
              >
                <IconDownload />
                <span>下载安装包 ({assets.length})</span>
                <span className="sub">
                  {assets.length} 个 · {formatBytes(totalBytes)}
                </span>
                <IconChevronDown className="chev" />
              </button>
              <div className="v-download-panel m-download-panel" id={panelId} hidden={!downloadsOpen}>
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
            </>
          ) : assets.length === 1 && firstAsset ? (
            (() => {
              const downloadURL = resolveAssetDownloadURL(firstAsset, release, productId);
              if (!downloadURL) {
                return (
                  <span className="m-action is-disabled">
                    <IconDownload />
                    <span>下载地址不可用</span>
                  </span>
                );
              }
              return (
                <a
                  className="m-action"
                  href={downloadURL}
                  download={firstAsset.filename}
                  referrerPolicy="no-referrer"
                  aria-label={`下载安装包 ${version}（${context}）`}
                >
                  <IconDownload />
                  <span>下载安装包</span>
                  <span className="sub">{formatBytes(firstAsset.size)}</span>
                </a>
              );
            })()
          ) : (
            <span className="m-action is-disabled">
              <IconDownload />
              <span>本次发布没有安装包</span>
            </span>
          )}

          <button
            className="m-action"
            type="button"
            aria-label={`编辑 ${version}（${context}）`}
            onClick={() => {
              onClose();
              onEdit();
            }}
          >
            <IconEdit />
            <span>编辑更新日志</span>
          </button>
          {!release.isLatest ? (
            <button
              className="m-action"
              type="button"
              aria-label={`设为当前 ${version}（${context}）`}
              onClick={() => {
                onClose();
                onRequestSetCurrent(release);
              }}
            >
              <IconRollback />
              <span>设为当前版本</span>
            </button>
          ) : null}
          {multiple
            ? assets.map((asset) => (
                <button
                  key={`${asset.arch}:${asset.filename}`}
                  className="m-action"
                  type="button"
                  aria-label={`复制 SHA-256 · ${asset.arch || asset.filename}`}
                  onClick={() => void handleCopyHash(asset)}
                >
                  <IconCopy />
                  <span>复制 SHA-256</span>
                  <span className="sub">{archLabel(asset.arch)}</span>
                </button>
              ))
            : firstAsset ? (
                <button
                  className="m-action"
                  type="button"
                  aria-label="复制 SHA-256"
                  onClick={() => void handleCopyHash(firstAsset)}
                >
                  <IconCopy />
                  <span>复制 SHA-256</span>
                </button>
              ) : null}
        </div>

        {landingHref || notesHref ? (
          <div className="m-sheet-group">
            {notesHref ? (
              <a
                className="m-action"
                href={notesHref}
                target="_blank"
                rel="noopener noreferrer"
                aria-label={`发布说明 ${version}（${context}）`}
              >
                <IconTag />
                <span>发布说明</span>
                <IconExternal className="chev" />
              </a>
            ) : null}
            {landingHref ? (
              <a
                className="m-action"
                href={landingHref}
                target="_blank"
                rel="noopener noreferrer"
                aria-label={`查看下载页 ${version}（${context}）`}
              >
                <IconLink />
                <span>查看下载页</span>
                <IconExternal className="chev" />
              </a>
            ) : null}
          </div>
        ) : null}

        <button className="m-action m-action-cancel" type="button" onClick={onClose}>
          取消
        </button>
      </div>
    </Modal>
  );
}
