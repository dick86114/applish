import { useEffect, useRef, useState } from 'react';
import { patchRelease } from '../api/client';
import { ApiError, describeError } from '../api/errors';
import type { Release, ReleasePatch } from '../api/types';
import { copyText } from '../lib/clipboard';
import { focusInitialTarget, restoreFocus, trapTabKey } from '../lib/focus';
import { INSPECTOR_ELEMENT_ID } from '../lib/layout';
import {
  archLabel,
  channelBadgeLabel,
  formatBytes,
  formatDate,
  platformLabel,
  versionLabel,
} from '../lib/format';
import {
  validateDisplayName,
  validateFilename,
  validateHttpURL,
  validateMinSupportedVersion,
  validateNotes,
} from '../lib/validation';
import {
  IconAlert,
  IconAndroid,
  IconCheck,
  IconChevronLeft,
  IconClock,
  IconClose,
  IconCopy,
  IconInfo,
  IconLayers,
  IconMac,
  IconRollback,
} from './Icons';
import { ConfirmModal } from './ConfirmModal';
import type { ToastKind } from './Toast';

interface EditableAsset {
  arch: string;
  filename: string;
  displayName: string;
}

// PATCH /releases requires an asset rename to keep the existing extension; the
// server compares extensions case-insensitively.
function extensionOf(name: string): string {
  const idx = name.lastIndexOf('.');
  return idx >= 0 ? name.slice(idx).toLowerCase() : '';
}

function PlatformGlyph({ platform }: { platform: string }) {
  if (platform === 'mac') return <IconMac />;
  if (platform === 'android') return <IconAndroid />;
  return <IconLayers />;
}

interface InspectorProps {
  productId: string;
  release: Release;
  rollbackTarget: string | null;
  focusNotesToken: number;
  onSave: (release: Release) => Promise<void>;
  onRequestRollback: (release: Release) => void;
  showToast: (message: string, kind?: ToastKind) => void;
  /** Render as a right-side overlay dialog (769–1180px drawer layout). */
  drawer?: boolean;
  drawerOpen?: boolean;
  /** Render as a full-screen drill page in the <=768px mobile shell. */
  fullscreen?: boolean;
  /** Another modal (rollback/confirm/product…) is open above the drawer. */
  modalAbove?: boolean;
  onCloseDrawer?: () => void;
}

export function Inspector({
  productId,
  release,
  rollbackTarget,
  focusNotesToken,
  onSave,
  onRequestRollback,
  showToast,
  drawer = false,
  drawerOpen = false,
  fullscreen = false,
  modalAbove = false,
  onCloseDrawer,
}: InspectorProps) {
  const [notes, setNotes] = useState(release.notes);
  const [mandatory, setMandatory] = useState(release.mandatory);
  const [minSupportedVersion, setMinSupportedVersion] = useState(release.minSupportedVersion ?? '');
  const [releasePageURL, setReleasePageURL] = useState(release.releasePageURL ?? '');
  const [assets, setAssets] = useState<EditableAsset[]>(() =>
    release.assets.map((a) => ({ arch: a.arch, filename: a.filename, displayName: a.displayName ?? '' })),
  );
  const [assetIndex, setAssetIndex] = useState(0);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [formError, setFormError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [discardConfirmOpen, setDiscardConfirmOpen] = useState(false);
  const notesRef = useRef<HTMLTextAreaElement>(null);
  const constraintsRef = useRef<HTMLDetailsElement>(null);
  const dialogRef = useRef<HTMLElement>(null);
  const previouslyFocused = useRef<HTMLElement | null>(null);
  const onCloseDrawerRef = useRef(onCloseDrawer);
  const modalAboveRef = useRef(modalAbove || discardConfirmOpen);
  const requestCloseRef = useRef<() => void>(() => {});
  onCloseDrawerRef.current = onCloseDrawer;
  modalAboveRef.current = modalAbove || discardConfirmOpen;

  useEffect(() => {
    setNotes(release.notes);
    setMandatory(release.mandatory);
    setMinSupportedVersion(release.minSupportedVersion ?? '');
    setReleasePageURL(release.releasePageURL ?? '');
    setAssets(
      release.assets.map((a) => ({ arch: a.arch, filename: a.filename, displayName: a.displayName ?? '' })),
    );
    setAssetIndex(0);
    setErrors({});
    setFormError(null);
    setDiscardConfirmOpen(false);
  }, [release]);

  // Drawer focus management mirrors Modal: trap Tab, close on Escape, and
  // restore focus to the trigger element when the drawer closes/unmounts.
  useEffect(() => {
    if (!drawer || !drawerOpen) return undefined;
    const dialog = dialogRef.current;
    previouslyFocused.current =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;
    if (dialog) focusInitialTarget(dialog);

    const onKeyDown = (event: KeyboardEvent) => {
      // A nested modal (rollback / confirm / product…) owns Escape and Tab.
      if (document.querySelector('.overlay')) return;
      if (event.key === 'Escape') {
        event.preventDefault();
        onCloseDrawerRef.current?.();
        return;
      }
      if (dialogRef.current) trapTabKey(event, dialogRef.current);
    };

    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('keydown', onKeyDown);
      // A nested modal owns focus while open (including across breakpoint
      // resizes, when this drawer unmounts or hides behind it).
      if (document.querySelector('.overlay') || modalAboveRef.current) return;
      const root = dialogRef.current;
      // Cross-breakpoint to three-pane/stacked: the same inspector stays
      // visible, so keep focus where it is instead of pulling it to the row.
      if (
        root &&
        root.isConnected &&
        !root.hasAttribute('aria-hidden') &&
        !root.classList.contains('inspector-drawer')
      ) {
        return;
      }
      restoreFocus(previouslyFocused.current);
    };
  }, [drawer, drawerOpen]);

  useEffect(() => {
    if (!fullscreen) return undefined;
    const dialog = dialogRef.current;
    previouslyFocused.current =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;
    if (dialog) focusInitialTarget(dialog, '.insp-mobile-title');

    const onKeyDown = (event: KeyboardEvent) => {
      // A nested modal (rollback / confirm / product…) owns Escape and Tab.
      if (document.querySelector('.overlay')) return;
      if (event.key === 'Escape') {
        event.preventDefault();
        requestCloseRef.current();
        return;
      }
      if (dialogRef.current) trapTabKey(event, dialogRef.current);
    };

    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('keydown', onKeyDown);
      if (document.querySelector('.overlay') || modalAboveRef.current) return;
      const root = dialogRef.current;
      // Crossing to the desktop shell keeps the same inspector visible.
      if (
        root &&
        root.isConnected &&
        !root.classList.contains('inspector-fullscreen') &&
        !root.hasAttribute('aria-hidden')
      ) {
        return;
      }
      restoreFocus(previouslyFocused.current);
    };
  }, [fullscreen]);

  useEffect(() => {
    if (focusNotesToken > 0) notesRef.current?.focus();
  }, [focusNotesToken]);

  const safeIndex = Math.min(assetIndex, Math.max(assets.length - 1, 0));
  const asset = assets[safeIndex] ?? null;
  const originalAsset = release.assets[safeIndex] ?? null;

  const assetsChanged = assets.some((a, i) => {
    const orig = release.assets[i];
    if (!orig) return false;
    return (
      a.filename.trim() !== orig.filename || a.displayName.trim() !== (orig.displayName ?? '')
    );
  });

  const dirty =
    notes !== release.notes ||
    mandatory !== release.mandatory ||
    minSupportedVersion.trim() !== (release.minSupportedVersion ?? '') ||
    releasePageURL.trim() !== (release.releasePageURL ?? '') ||
    assetsChanged;

  // Mobile drill page: return/back discards the draft only after confirmation;
  // the desktop three-pane/drawer keeps its draft and closes/toggles freely.
  requestCloseRef.current = () => {
    if (!fullscreen) {
      onCloseDrawerRef.current?.();
      return;
    }
    if (dirty) {
      setDiscardConfirmOpen(true);
      return;
    }
    onCloseDrawerRef.current?.();
  };

  const clearError = (key: string) => {
    setErrors((prev) => {
      if (!(key in prev)) return prev;
      const next = { ...prev };
      delete next[key];
      return next;
    });
    setFormError(null);
  };

  const updateAsset = (field: 'filename' | 'displayName', value: string) => {
    if (safeIndex < 0) return;
    setAssets((prev) => prev.map((a, i) => (i === safeIndex ? { ...a, [field]: value } : a)));
    clearError(`asset-${safeIndex}-${field}`);
  };

  const validateAll = (): Record<string, string> => {
    const next: Record<string, string> = {};
    const notesErr = validateNotes(notes);
    if (notesErr) next.notes = notesErr;
    const msvErr = validateMinSupportedVersion(minSupportedVersion, release.version);
    if (msvErr) next.minSupportedVersion = msvErr;
    const urlErr = validateHttpURL(releasePageURL, '发布页地址');
    if (urlErr) next.releasePageURL = urlErr;
    assets.forEach((a, i) => {
      const filename = a.filename.trim();
      const original = release.assets[i];
      const originalExt = original ? extensionOf(original.filename) : '';
      const newExt = extensionOf(filename);
      let filenameErr: string | null = null;
      if (filename && originalExt && newExt && newExt !== originalExt) {
        filenameErr = `安装包文件名不能修改扩展名（需保持 ${originalExt}）。`;
      } else {
        filenameErr = validateFilename(release.platform, filename);
      }
      if (filenameErr) {
        next[`asset-${i}-filename`] = filenameErr;
      } else if (assets.some((other, j) => j < i && other.filename.trim() === filename)) {
        next[`asset-${i}-filename`] = '文件名与其他安装包重复。';
      }
      const displayErr = validateDisplayName(a.displayName);
      if (displayErr) next[`asset-${i}-displayName`] = displayErr;
    });
    return next;
  };

  const handleSave = async () => {
    if (saving || !dirty) return;
    const nextErrors = validateAll();
    if (Object.keys(nextErrors).length > 0) {
      setErrors(nextErrors);
      setFormError('请先修正表单中的错误。');
      if (
        (nextErrors.minSupportedVersion || nextErrors.releasePageURL) &&
        constraintsRef.current
      ) {
        constraintsRef.current.open = true;
      }
      return;
    }

    const patch: ReleasePatch = {};
    if (notes !== release.notes) patch.notes = notes;
    if (mandatory !== release.mandatory) patch.mandatory = mandatory;
    if (minSupportedVersion.trim() !== (release.minSupportedVersion ?? '')) {
      patch.minSupportedVersion = minSupportedVersion.trim();
    }
    if (releasePageURL.trim() !== (release.releasePageURL ?? '')) {
      patch.releasePageURL = releasePageURL.trim();
    }
    if (assetsChanged) {
      patch.assets = assets.map((a) => ({
        arch: a.arch,
        filename: a.filename.trim(),
        displayName: a.displayName.trim(),
      }));
    }
    if (Object.keys(patch).length === 0) return;

    setSaving(true);
    setFormError(null);
    setErrors({});
    try {
      const result = await patchRelease(
        productId,
        release.platform,
        release.channel,
        release.version,
        patch,
      );
      const fallback: Release = {
        ...release,
        notes: patch.notes ?? release.notes,
        mandatory: patch.mandatory ?? release.mandatory,
        minSupportedVersion:
          patch.minSupportedVersion !== undefined
            ? patch.minSupportedVersion === ''
              ? null
              : patch.minSupportedVersion
            : release.minSupportedVersion,
        releasePageURL: patch.releasePageURL ?? release.releasePageURL,
        assets: patch.assets
          ? release.assets.map((a, i) => ({
              ...a,
              filename: patch.assets?.[i]?.filename ?? a.filename,
              displayName: patch.assets?.[i]?.displayName || undefined,
            }))
          : release.assets,
      };
      await onSave(result.release ? { ...fallback, ...result.release } : fallback);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      setFormError(describeError(err));
    } finally {
      setSaving(false);
    }
  };

  const handleCopyHash = async () => {
    if (!originalAsset) return;
    const ok = await copyText(originalAsset.sha256);
    showToast(ok ? '已复制 SHA-256' : '复制失败，请手动选择复制', ok ? 'success' : 'error');
  };

  const isNonStable = release.channel !== 'stable';
  const canRollback = !release.isLatest || rollbackTarget !== null;
  const publishedFull = formatDate(release.publishedAt);
  const publishedShort = /^\d{4}-\d{2}-\d{2}/.test(publishedFull)
    ? publishedFull.slice(0, 10)
    : publishedFull;
  const releasePath = `${productId}/${release.platform}/${release.channel}`;
  const dateDetails = `路径 ${releasePath} · 发布于 ${publishedFull}`;
  const notesInfoText =
    release.channel === 'stable'
      ? `保存后公开页 /p/${productId}/ 将按新内容重新生成`
      : `保存后不会改动公开页 /p/${productId}/（${release.channel} 通道不公开展示）`;
  const filenameInfoText = '修改文件名/显示名不会影响已发出的旧下载链接。';
  const rollbackTitle = !canRollback
    ? '该通道没有其他版本可回滚'
    : release.isLatest
      ? '回滚到上一个版本…'
      : '设为当前版本…';

  const rootClassName = [
    'inspector',
    drawer ? 'inspector-drawer' : '',
    drawer && drawerOpen ? 'is-open' : '',
    fullscreen ? 'inspector-fullscreen' : '',
  ]
    .filter(Boolean)
    .join(' ');

  const badges = (
    <>
      <span className={`badge ${isNonStable ? 'badge-beta' : ''}`}>
        {isNonStable ? channelBadgeLabel(release.channel) : 'stable'}
      </span>
      {release.isLatest ? (
        <span className="badge badge-current">
          <IconCheck className="badge-ic" />
          当前 latest
        </span>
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
    </>
  );

  return (
    <>
      <aside
        id={INSPECTOR_ELEMENT_ID}
        ref={dialogRef}
        className={rootClassName}
        aria-label="版本详情与编辑"
        role={drawer || fullscreen ? 'dialog' : undefined}
        aria-modal={
          (drawer && drawerOpen && !modalAbove && !discardConfirmOpen) ||
          (fullscreen && !modalAbove && !discardConfirmOpen)
            ? 'true'
            : undefined
        }
        aria-hidden={drawer && !drawerOpen ? 'true' : undefined}
        tabIndex={drawer || fullscreen ? -1 : undefined}
      >
        {fullscreen ? (
          <div className="m-navbar insp-m-navbar">
            <button
              className="m-icon-btn insp-back"
              type="button"
              aria-label="返回版本列表"
              title="返回版本列表"
              onClick={() => requestCloseRef.current()}
            >
            <IconChevronLeft />
          </button>
          <div className="insp-m-title">
            <h2
              id="insp-mobile-title"
              className="insp-mobile-title"
              tabIndex={-1}
              aria-label={versionLabel(release.version)}
            >
              {versionLabel(release.version)}
            </h2>
            <div className="insp-kicker">{badges}</div>
          </div>
        </div>
      ) : null}
      <div className={`insp-head ${fullscreen ? 'insp-head-mobile' : ''}`}>
        {!fullscreen ? (
          <div className="insp-head-top">
            <div className="insp-kicker">{badges}</div>
            {drawer ? (
              <button
                className="icon-btn inspector-close"
                type="button"
                aria-label="关闭版本详情"
                title="关闭版本详情"
                onClick={onCloseDrawer}
              >
                <IconClose />
              </button>
            ) : null}
          </div>
        ) : null}
        <div className="insp-title-row">
          {fullscreen ? null : <h2>{versionLabel(release.version)}</h2>}
          <span className="insp-platform">
            <PlatformGlyph platform={release.platform} />
            {platformLabel(release.platform)}
          </span>
          <span
            className="insp-date"
            title={dateDetails}
            aria-label={dateDetails}
            tabIndex={0}
          >
            <IconClock />
            {publishedShort}
          </span>
        </div>
        {release.versionCode > 0 ? (
          <p className="insp-versioncode">versionCode {release.versionCode}</p>
        ) : null}
      </div>

      <div className="insp-scroll">
        <div className="field">
          <div className="field-head">
            <div className="label-with-info">
              <label htmlFor="notes-input">更新日志</label>
              <span
                className="info-dot"
                tabIndex={0}
                role="img"
                aria-label={notesInfoText}
                title={notesInfoText}
              >
                <IconInfo />
              </span>
            </div>
          </div>
          <textarea
            ref={notesRef}
            id="notes-input"
            className="textarea"
            rows={5}
            spellCheck={false}
            value={notes}
            disabled={saving}
            aria-invalid={errors.notes ? true : undefined}
            aria-describedby={errors.notes ? 'notes-error' : undefined}
            onChange={(event) => {
              setNotes(event.target.value);
              clearError('notes');
            }}
          />
          {errors.notes ? (
            <p id="notes-error" className="field-error" role="alert">
              {errors.notes}
            </p>
          ) : null}
        </div>

        <section className="insp-section field-group">
          <div className="section-head">
            <h3 className="section-title">发布设置</h3>
            <label className="switch" title="客户端将要求用户必须更新到此版本">
              <input
                type="checkbox"
                checked={mandatory}
                disabled={saving}
                onChange={(event) => {
                  setMandatory(event.target.checked);
                  clearError('mandatory');
                }}
              />
              <span className="switch-ui" aria-hidden="true" />
              <span>强制更新</span>
            </label>
          </div>
          <details className="disclosure" ref={constraintsRef}>
            <summary>
              <span>版本约束与链接</span>
              {minSupportedVersion.trim() ? (
                <span className="chip-summary">最低 {minSupportedVersion.trim()}</span>
              ) : null}
              {releasePageURL.trim() ? (
                <span className="chip-summary">已设发布页</span>
              ) : null}
            </summary>
            <div className="disclosure-body">
              <div className="field-row settings-row">
                <div className="field">
                  <label htmlFor="min-version-input">最低支持版本</label>
                  <input
                    id="min-version-input"
                    className="input mono-input"
                    type="text"
                    value={minSupportedVersion}
                    placeholder="6.4.0（可留空）"
                    disabled={saving}
                    aria-invalid={errors.minSupportedVersion ? true : undefined}
                    aria-describedby={
                      errors.minSupportedVersion ? 'min-version-error' : undefined
                    }
                    onChange={(event) => {
                      setMinSupportedVersion(event.target.value);
                      clearError('minSupportedVersion');
                    }}
                  />
                  {errors.minSupportedVersion ? (
                    <p id="min-version-error" className="field-error" role="alert">
                      {errors.minSupportedVersion}
                    </p>
                  ) : null}
                </div>
                <div className="field">
                  <label htmlFor="release-url-input">发布页地址</label>
                  <input
                    id="release-url-input"
                    className="input mono-input"
                    type="url"
                    value={releasePageURL}
                    placeholder="https://…/releases/tag/v6.5.8"
                    disabled={saving}
                    aria-invalid={errors.releasePageURL ? true : undefined}
                    aria-describedby={
                      errors.releasePageURL ? 'release-url-error' : undefined
                    }
                    onChange={(event) => {
                      setReleasePageURL(event.target.value);
                      clearError('releasePageURL');
                    }}
                  />
                  {errors.releasePageURL ? (
                    <p id="release-url-error" className="field-error" role="alert">
                      {errors.releasePageURL}
                    </p>
                  ) : null}
                </div>
              </div>
            </div>
          </details>
        </section>

        <section className="insp-section field-group">
          <div className="section-head">
            <h3 className="section-title">安装包</h3>
            {assets.length > 1 ? (
              <span className="section-meta">{assets.length} 个</span>
            ) : null}
          </div>
          {assets.length > 1 ? (
            <div className="seg seg-wide asset-tabs" role="group" aria-label="选择安装包">
              {assets.map((item, index) => (
                <button
                  key={item.arch}
                  type="button"
                  className={`seg-btn ${index === safeIndex ? 'active' : ''}`}
                  aria-pressed={index === safeIndex}
                  disabled={saving}
                  onClick={() => setAssetIndex(index)}
                >
                  {archLabel(item.arch)}
                </button>
              ))}
            </div>
          ) : null}

          {asset && originalAsset ? (
            <>
              <div className="field">
                <label htmlFor="display-name-input">安装包显示名</label>
                <input
                  id="display-name-input"
                  className="input"
                  type="text"
                  value={asset.displayName}
                  placeholder="例如 macOS · Apple Silicon (arm64)"
                  disabled={saving}
                  aria-invalid={errors[`asset-${safeIndex}-displayName`] ? true : undefined}
                  aria-describedby={
                    errors[`asset-${safeIndex}-displayName`]
                      ? 'display-name-error'
                      : undefined
                  }
                  onChange={(event) => updateAsset('displayName', event.target.value)}
                />
                {errors[`asset-${safeIndex}-displayName`] ? (
                  <p id="display-name-error" className="field-error" role="alert">
                    {errors[`asset-${safeIndex}-displayName`]}
                  </p>
                ) : null}
              </div>

              <div className="field">
                <div className="field-head">
                  <div className="label-with-info">
                    <label htmlFor="filename-input">文件名</label>
                    <span
                      id="filename-note"
                      className="info-dot"
                      tabIndex={0}
                      role="img"
                      aria-label={filenameInfoText}
                      title={filenameInfoText}
                    >
                      <IconInfo />
                    </span>
                  </div>
                  <span className="field-hint">
                    {formatBytes(originalAsset.size)} · {archLabel(originalAsset.arch)}
                  </span>
                </div>
                <input
                  id="filename-input"
                  className="input mono-input"
                  type="text"
                  value={asset.filename}
                  disabled={saving}
                  aria-invalid={errors[`asset-${safeIndex}-filename`] ? true : undefined}
                  aria-describedby={
                    errors[`asset-${safeIndex}-filename`] ? 'filename-error' : 'filename-note'
                  }
                  onChange={(event) => updateAsset('filename', event.target.value)}
                />
                {errors[`asset-${safeIndex}-filename`] ? (
                  <p id="filename-error" className="field-error" role="alert">
                    {errors[`asset-${safeIndex}-filename`]}
                  </p>
                ) : null}
              </div>

              <div className="field">
                <div className="field-head">
                  <span className="label-text">SHA-256</span>
                  <button
                    className="icon-btn copy-btn"
                    type="button"
                    aria-label="复制 SHA-256"
                    title="复制 SHA-256"
                    onClick={handleCopyHash}
                  >
                    <IconCopy />
                  </button>
                </div>
                <code className="hash">{originalAsset.sha256}</code>
              </div>
            </>
          ) : (
            <p className="help">该版本没有安装包记录。</p>
          )}
        </section>
      </div>

      <div className="insp-footer">
        {formError ? (
          <div className="banner banner-error" role="alert">
            {formError}
          </div>
        ) : null}
        <div className="insp-actions">
          <button
            className="btn btn-primary"
            type="button"
            disabled={saving || !dirty}
            onClick={handleSave}
          >
            {saving ? '正在保存…' : '保存更改'}
          </button>
          <button
            className="btn btn-secondary insp-secondary"
            type="button"
            disabled={saving || !canRollback}
            title={rollbackTitle}
            aria-label={release.isLatest ? '回滚' : '设为当前…'}
            onClick={() => onRequestRollback(release)}
          >
            <IconRollback />
            <span className="btn-label">{release.isLatest ? '回滚' : '设为当前…'}</span>
          </button>
        </div>
        <p className={`save-state ${saving || dirty ? 'dirty' : ''}`} role="status">
          {saving ? (
            '正在保存…'
          ) : dirty ? (
            <>
              <span className="save-dot" aria-hidden="true" />
              有未保存的更改
            </>
          ) : (
            ''
          )}
        </p>
      </div>
      </aside>
      {fullscreen && discardConfirmOpen ? (
        <ConfirmModal
          title="放弃未保存的更改？"
          confirmLabel="放弃更改"
          danger
          initialFocusSelector=".confirm-cancel"
          onClose={() => setDiscardConfirmOpen(false)}
          onConfirm={async () => {
            onCloseDrawerRef.current?.();
          }}
        >
          <p>返回版本列表将丢失当前未保存的更改。</p>
        </ConfirmModal>
      ) : null}
    </>
  );
}
