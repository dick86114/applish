import { useCallback, useEffect, useRef, useState } from 'react';
import { getAnalytics } from '../api/client';
import { ApiError, describeError } from '../api/errors';
import type { AnalyticsResponse, AnalyticsRetentionWindow } from '../api/types';
import {
  adoptionCheckpoints,
  ANALYTICS_RANGES,
  ANALYTICS_SAMPLE_BADGE,
  ANALYTICS_SAMPLE_NOTE_FALLBACK,
  checkVersionLabel,
  clamp01,
  comparePlatforms,
  dayOverDayChange,
  formatCount,
  formatDecimal,
  formatLatency,
  formatLocalClock,
  formatPercent,
  hasRetentionD14,
  isHeartbeatEmpty,
  retentionCardDisplay,
  sortChecks,
  sortDownloads,
  sortPlatformShares,
  sortUpdateEvents,
  sortVersionDistribution,
  summarizeAdoption,
  topDownloads,
  widthRatio,
  widthShare,
  type RetentionWindowKey,
} from '../lib/analytics';
import { archLabel, formatDate, platformLabel, versionLabel } from '../lib/format';
import {
  AdoptionCurveChart,
  ShareBar,
  summarizeTrend,
  TREND_METRICS,
  TrendChart,
  type TrendMetric,
} from './AnalyticsCharts';
import {
  IconAlert,
  IconAndroid,
  IconCheck,
  IconChevronDown,
  IconClose,
  IconInfo,
  IconLayers,
  IconMac,
  IconRefresh,
  IconServer,
} from './Icons';
import type { ToastKind } from './Toast';

interface AnalyticsViewProps {
  productId: string;
  productName: string;
  showToast: (message: string, kind?: ToastKind) => void;
  /** Incremented by the mobile shell topbar refresh button. */
  refreshSignal?: number;
}

const RETENTION_COLUMNS: Array<{ key: RetentionWindowKey; label: string }> = [
  { key: 'd1', label: 'D1' },
  { key: 'd7', label: 'D7' },
  { key: 'd14', label: 'D14' },
  { key: 'd30', label: 'D30' },
];

const RETENTION_CARD_KEYS = ['d1', 'd7', 'd30'] as const;
const VERSION_PREVIEW_COUNT = 4;

function HeatCell({
  label,
  window,
}: {
  label: string;
  window: AnalyticsRetentionWindow;
}) {
  const hasEligible = window.eligible > 0;
  const alpha = 0.04 + 0.3 * clamp01(window.rate);
  return (
    <td
      className="heat-cell"
      style={{ backgroundColor: `rgba(0, 113, 227, ${alpha.toFixed(3)})` }}
      title={`${label} 留存：${window.retained} / ${window.eligible}`}
    >
      <span className="heat-rate">{hasEligible ? formatPercent(window.rate) : '—'}</span>
      <span className="heat-frac">
        {formatCount(window.retained)}/{formatCount(window.eligible)}
      </span>
    </td>
  );
}

function EmptyLine({ children }: { children: string }) {
  return <p className="analytics-empty-inline">{children}</p>;
}

function PlatformGlyph({ platform }: { platform: string }) {
  if (platform === 'mac') return <IconMac />;
  if (platform === 'android') return <IconAndroid />;
  return <IconLayers />;
}

function platformTone(platform: string): 'mac' | 'android' | 'other' {
  if (platform === 'mac') return 'mac';
  if (platform === 'android') return 'android';
  return 'other';
}

function Sparkline({ values }: { values: number[] }) {
  if (values.length < 2) return null;
  const max = Math.max(...values);
  if (max <= 0) return null;
  const min = Math.min(...values);
  const span = max - min || 1;
  const width = 72;
  const height = 26;
  const points = values
    .map((value, index) => {
      const x = (index / (values.length - 1)) * (width - 4) + 2;
      const y = height - 3 - ((value - min) / span) * (height - 6);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(' ');
  return (
    <svg
      className="kpi-spark"
      viewBox={`0 0 ${width} ${height}`}
      aria-hidden="true"
      focusable="false"
    >
      <polyline points={points} />
    </svg>
  );
}

function MiniKpi({
  label,
  value,
  note,
  title,
  groupName,
}: {
  label: string;
  value: string;
  note: string;
  title?: string;
  groupName?: string;
}) {
  return (
    <div className="mini-kpi" role="group" aria-label={groupName ?? label} title={title}>
      <span>{label}</span>
      <strong>{value}</strong>
      <em>{note}</em>
    </div>
  );
}

export function AnalyticsView({
  productId,
  productName,
  showToast,
  refreshSignal,
}: AnalyticsViewProps) {
  const [days, setDays] = useState<number>(30);
  const [data, setData] = useState<AnalyticsResponse | null>(null);
  const [status, setStatus] = useState<'loading' | 'ready' | 'error'>('loading');
  const [loadError, setLoadError] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [localRefreshedAt, setLocalRefreshedAt] = useState('');
  const [trendMetric, setTrendMetric] = useState<TrendMetric>('active');
  const [adoptionKey, setAdoptionKey] = useState<string | null>(null);
  const [versionsExpanded, setVersionsExpanded] = useState(false);
  const [moreOpen, setMoreOpen] = useState(false);
  const [caliberOpen, setCaliberOpen] = useState(false);

  const seqRef = useRef(0);
  const dataRef = useRef<AnalyticsResponse | null>(null);
  const popoverRootRef = useRef<HTMLDivElement>(null);
  const infoBtnRef = useRef<HTMLButtonElement>(null);
  dataRef.current = data;

  const load = useCallback(
    async (requestedDays: number, mode: 'initial' | 'refresh' = 'initial') => {
      const seq = ++seqRef.current;
      if (mode === 'refresh') {
        setRefreshing(true);
      } else {
        setStatus('loading');
        setLoadError(null);
        dataRef.current = null;
        setData(null);
      }
      try {
        const res = await getAnalytics(productId, requestedDays);
        if (seq !== seqRef.current) return;
        dataRef.current = res;
        setData(res);
        setStatus('ready');
        setLoadError(null);
        setLocalRefreshedAt(formatLocalClock(new Date()));
      } catch (err) {
        if (seq !== seqRef.current) return;
        if (err instanceof ApiError && err.status === 401) return;
        const message = describeError(err);
        if (mode === 'refresh' && dataRef.current) {
          showToast(message, 'error');
        } else {
          setData(null);
          setStatus('error');
          setLoadError(message);
        }
      } finally {
        if (seq === seqRef.current) setRefreshing(false);
      }
    },
    [productId, showToast],
  );

  useEffect(() => {
    void load(days, 'initial');
    return () => {
      seqRef.current += 1;
    };
  }, [days, load]);

  const lastRefreshSignalRef = useRef(refreshSignal);
  useEffect(() => {
    if (lastRefreshSignalRef.current === refreshSignal) return;
    lastRefreshSignalRef.current = refreshSignal;
    if (refreshSignal === undefined) return;
    void load(days, 'refresh');
    // Only react to explicit refresh triggers from the shell; `days` changes
    // are already handled by the initial-load effect above.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshSignal]);

  useEffect(() => {
    if (!caliberOpen) return undefined;
    const onPointerDown = (event: MouseEvent) => {
      if (
        popoverRootRef.current &&
        !popoverRootRef.current.contains(event.target as Node)
      ) {
        setCaliberOpen(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setCaliberOpen(false);
        infoBtnRef.current?.focus();
      }
    };
    document.addEventListener('mousedown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [caliberOpen]);

  const generatedFull = data?.generatedAt ? formatDate(data.generatedAt) : '—';
  const updatedVisible = data?.generatedAt
    ? formatDate(data.generatedAt).slice(5, 16)
    : localRefreshedAt
      ? localRefreshedAt.slice(0, 5)
      : '—';
  const updatedTitle = data?.generatedAt
    ? `服务端生成 ${generatedFull}${localRefreshedAt ? ` · 本地刷新 ${localRefreshedAt}` : ''}`
    : localRefreshedAt
      ? `本地刷新 ${localRefreshedAt}`
      : undefined;
  const updatedHidden = data?.generatedAt
    ? `最后更新：${formatDate(data.generatedAt)}${
        localRefreshedAt ? `；本地刷新 ${localRefreshedAt}` : ''
      }`
    : localRefreshedAt
      ? `本地刷新 ${localRefreshedAt}`
      : '最后更新：—';
  const sampleNote = data?.sampleNote || ANALYTICS_SAMPLE_NOTE_FALLBACK;

  const header = (
    <div className="analytics-top" ref={popoverRootRef}>
      <div className="main-head analytics-head">
        <div>
          <h1>数据统计</h1>
        </div>
        <div className="analytics-controls">
          <div className="seg" role="group" aria-label="统计范围">
            {ANALYTICS_RANGES.map((range) => (
              <button
                key={range}
                className={`seg-btn ${days === range ? 'active' : ''}`}
                type="button"
                aria-pressed={days === range}
                onClick={() => {
                  if (range !== days) setDays(range);
                }}
              >
                {range} 天
              </button>
            ))}
          </div>
          <button
            className={`icon-btn analytics-refresh ${refreshing ? 'is-spinning' : ''}`}
            type="button"
            aria-label="刷新"
            title={refreshing ? '正在刷新…' : '刷新数据'}
            onClick={() => void load(days, 'refresh')}
            disabled={refreshing || status === 'loading'}
          >
            <IconRefresh />
          </button>
          <button
            ref={infoBtnRef}
            className="icon-btn"
            type="button"
            aria-label="口径与隐私说明"
            title="口径与隐私说明"
            aria-expanded={caliberOpen}
            aria-controls="analytics-caliber-popover"
            onClick={() => setCaliberOpen((prev) => !prev)}
          >
            <IconInfo />
          </button>
          <span className="analytics-updated" title={updatedTitle}>
            {updatedVisible}
            <span className="visually-hidden">{updatedHidden}</span>
          </span>
          <span className="visually-hidden" role="status">
            {refreshing ? '正在刷新…' : ''}
          </span>
        </div>
      </div>
      <div
        id="analytics-caliber-popover"
        className="an-popover"
        role="note"
        aria-label="样本口径与隐私说明"
        hidden={!caliberOpen}
      >
        <div className="an-popover-head">
          <strong>口径与隐私说明</strong>
          <button
            className="icon-btn an-popover-close"
            type="button"
            aria-label="关闭口径说明"
            onClick={() => {
              setCaliberOpen(false);
              infoBtnRef.current?.focus();
            }}
          >
            <IconClose />
          </button>
        </div>
        <p className="an-popover-badge">{ANALYTICS_SAMPLE_BADGE}</p>
        <p>
          <strong>样本数据：</strong>
          {sampleNote}。仅展示聚合数据，不含账号、密钥、用量与个人数据；匿名使用统计需在客户端主动开启（默认关闭）。
        </p>
        <p>
          <strong>分发请求：</strong>
          检查请求与下载请求为服务端请求计数（同指纹 10 分钟去重，包含未开启匿名统计的旧客户端），不代表独立设备数，下载请求数不代表安装成功；
          <code>DIST_SERVE_STATIC=false</code> 时显示为 0。两类口径不同，<strong>不可直接相除</strong>。
        </p>
        <p>
          <strong>留存口径：</strong>
          第 N 天留存率 = 第 N 天仍活跃设备 ÷ 第 N 天到期设备；按首次上报日（UTC+8）分队列；窗口不足或无满期队列时显示「—」。
        </p>
        <p>
          <strong>采用时延：</strong>
          发布后更新时延（小时）= update 事件时间 − 目标版本 publishedAt；无匹配更新事件显示「—」。
        </p>
        <p>
          <strong>保留策略：</strong>
          日汇总保留 400 天，设备记录 365 天未活跃后清理；日界为 UTC+8。
        </p>
        <p>
          <strong>更新时间：</strong>
          服务端生成 {generatedFull}
          {localRefreshedAt ? `；本地刷新 ${localRefreshedAt}` : ''}。
        </p>
      </div>
    </div>
  );

  if (status === 'loading') {
    return (
      <main className="main analytics-main" aria-label="数据统计">
        {header}
        <div className="main-state analytics-loading" role="status">
          <span className="spinner" aria-hidden="true" />
          <p>正在加载 {productName} 的统计数据…</p>
        </div>
        <div className="analytics-skeleton" aria-hidden="true">
          {Array.from({ length: 4 }).map((_, index) => (
            <span className="skeleton-card kpi-skeleton" key={`kpi-${index}`} />
          ))}
          <span className="skeleton-card skeleton-chart" />
          <span className="skeleton-card skeleton-side" />
        </div>
      </main>
    );
  }

  if (status === 'error' || !data) {
    return (
      <main className="main analytics-main" aria-label="数据统计">
        {header}
        <div className="main-state" role="alert">
          <h2>无法加载数据统计</h2>
          <p>{loadError ?? '请稍后重试。'}</p>
          <button className="btn btn-primary" type="button" onClick={() => void load(days, 'initial')}>
            重试
          </button>
        </div>
      </main>
    );
  }

  const heartbeatEmpty = isHeartbeatEmpty(data);
  const sampleTrendUnavailable =
    heartbeatEmpty && (trendMetric === 'active' || trendMetric === 'updates');
  const rangeDays = data.days || days;

  const adoptionSummary = summarizeAdoption(data.versionDistribution, data.latestVersions);
  const adoptionValue = adoptionSummary.hasLatest
    ? formatPercent(adoptionSummary.rate)
    : '—';
  const adoptionSub = !adoptionSummary.hasLatest
    ? adoptionSummary.totalInstalls > 0
      ? '暂无已知最新版本'
      : '暂无版本分布样本'
    : adoptionSummary.knownActiveInstalls > 0
      ? `待更新 ${formatCount(adoptionSummary.outdatedInstalls)} 台（${formatPercent(
          adoptionSummary.pendingShare,
        )}）`
      : '暂无版本分布样本';
  const adoptionByPlatform =
    adoptionSummary.byPlatform.length > 0
      ? adoptionSummary.byPlatform
          .map(
            (item) =>
              `${platformLabel(item.platform)} ${item.hasLatest ? formatPercent(item.rate) : '—'}`,
          )
          .join(' · ')
      : '暂无版本分布样本';
  const knownPlatforms = new Set(data.versionDistribution.map((row) => row.platform));
  const knownLatestVersions = [
    ...new Set(
      Object.entries(data.latestVersions)
        .filter(([platform]) => knownPlatforms.has(platform))
        .map(([, version]) => version.trim())
        .filter(Boolean),
    ),
  ];
  const adoptionTag = adoptionSummary.hasLatest
    ? knownLatestVersions.length === 1
      ? `${versionLabel(knownLatestVersions[0])} · 样本`
      : knownLatestVersions.length > 1
        ? '最新版 · 样本'
        : '样本'
    : '样本';
  const adoptionTagTitle = `运行平台最新版本的活跃样本设备 ÷ 活跃样本设备；按平台：${adoptionByPlatform}`;

  const todayDelta = dayOverDayChange(data.daily);
  const todaySpark = data.daily.slice(-7).map((point) => point.active);

  const trendSummary = summarizeTrend(data.daily, trendMetric);
  const trendMeta =
    data.daily.length === 0
      ? '暂无趋势数据'
      : `峰值 ${formatCount(trendSummary.peak)} ${trendSummary.unit} · 最后一日 ${formatCount(
          trendSummary.last,
        )} ${trendSummary.unit}`;

  const versionRows = [...sortVersionDistribution(data.versionDistribution)].sort((a, b) => {
    if (a.installs !== b.installs) return b.installs - a.installs;
    const platformCmp = comparePlatforms(a.platform, b.platform);
    if (platformCmp !== 0) return platformCmp;
    return a.version < b.version ? 1 : a.version > b.version ? -1 : 0;
  });
  const maxVersionInstalls = versionRows.reduce((max, row) => Math.max(max, row.installs), 0);
  const platformShares = sortPlatformShares(data.platforms);

  const retentionCards = RETENTION_CARD_KEYS.map((key) =>
    retentionCardDisplay(data.retention, rangeDays, key),
  );
  const showD14 = hasRetentionD14(data);
  const retentionWindows = RETENTION_COLUMNS.filter((item) => item.key !== 'd14' || showD14);
  const retentionMeta = `D1 / D7${showD14 ? ' / D14' : ''} / D30 · 热力表`;

  const latencyTitle = `发布后更新时延（update 事件时间 − 目标版本 publishedAt）：p50 = ${formatLatency(
    data.releaseAdoption.p50Hours,
  )}，p75 = ${formatLatency(data.releaseAdoption.p75Hours)}，p90 = ${formatLatency(
    data.releaseAdoption.p90Hours,
  )}`;

  const topDownloadRows = topDownloads(data.downloads, 3);
  const topDownloadMax = topDownloadRows.reduce((max, row) => Math.max(max, row.count), 0);

  const adoptionOptions = data.adoption;
  const selectedAdoption =
    adoptionOptions.find((item) => `${item.platform}/${item.version}` === adoptionKey) ??
    adoptionOptions[0] ??
    null;
  const selectedAdoptionValue = selectedAdoption
    ? `${selectedAdoption.platform}/${selectedAdoption.version}`
    : '';

  const updateFrequencyRows = [...data.updateFrequency].reverse();
  const maxUpdateFrequency = updateFrequencyRows.reduce((max, row) => Math.max(max, row.updates), 0);

  const updateEvents = sortUpdateEvents(data.updateEvents);
  const topUpdateEvents = updateEvents.slice(0, 10);
  const totalUpdateEvents = updateEvents.reduce((sum, row) => sum + row.count, 0);
  const maxUpdateEventCount = updateEvents.reduce((max, row) => Math.max(max, row.count), 0);

  const downloads = sortDownloads(data.downloads);
  const maxDownloadCount = downloads.reduce((max, row) => Math.max(max, row.count), 0);
  const checks = sortChecks(data.checks);
  const maxCheckCount = checks.reduce((max, row) => Math.max(max, row.count), 0);
  const totalChecks = checks.reduce((sum, row) => sum + row.count, 0);

  const stale = [...data.stale].sort((a, b) => b.installs - a.installs);
  const maxStaleInstalls = stale.reduce((max, row) => Math.max(max, row.installs), 0);

  const archs = [...data.segments.archs].sort((a, b) => {
    const p = comparePlatforms(a.platform, b.platform);
    if (p !== 0) return p;
    return b.installs - a.installs;
  });
  const maxArchInstalls = archs.reduce((max, row) => Math.max(max, row.installs), 0);
  const osVersions = [...data.segments.osVersions].sort((a, b) => {
    const p = comparePlatforms(a.platform, b.platform);
    if (p !== 0) return p;
    return b.installs - a.installs;
  });
  const maxOsInstalls = osVersions.reduce((max, row) => Math.max(max, row.installs), 0);
  const locales = [...data.segments.locales].sort((a, b) => b.installs - a.installs);
  const maxLocaleInstalls = locales.reduce((max, row) => Math.max(max, row.installs), 0);

  return (
    <main className="main analytics-main" aria-label="数据统计">
      {header}
      <div className="analytics-scroll">
        {heartbeatEmpty ? (
          <div className="banner banner-info analytics-empty-banner" role="status">
            <strong>暂无匿名统计心跳样本</strong>
            <p>用户开启「匿名使用统计」后开始显示活跃/版本/更新数据；下载与检查统计已实时可用。</p>
          </div>
        ) : null}

        {/* ---- Core KPIs ---- */}
        <section className="kpi-grid" aria-label="核心指标">
          <article className="kpi-card kpi-primary" aria-label="今日活跃">
            <div className="kpi-top">
              <span className="kpi-label">今日活跃</span>
              <span
                className="kpi-tag"
                title="样本设备：今日上报心跳的去重设备数（DAU）"
              >
                样本
              </span>
            </div>
            <strong className="kpi-value">{formatCount(data.totals.activeInstalls['1d'])}</strong>
            <div className="kpi-foot">
              {todayDelta ? (
                <>
                  <span
                    className={`kpi-delta ${todayDelta.direction}`}
                    title={`较前一日 ${todayDelta.delta >= 0 ? '+' : ''}${formatCount(todayDelta.delta)} 台`}
                  >
                    <span aria-hidden="true">
                      {todayDelta.direction === 'up'
                        ? '▲'
                        : todayDelta.direction === 'down'
                          ? '▼'
                          : '—'}
                    </span>{' '}
                    {formatPercent(Math.abs(todayDelta.percent))}
                    <span className="visually-hidden">
                      {todayDelta.direction === 'up'
                        ? '上升'
                        : todayDelta.direction === 'down'
                          ? '下降'
                          : '持平'}
                    </span>
                  </span>
                  <span className="kpi-sub">较昨日</span>
                </>
              ) : (
                <span className="kpi-sub">较昨日 —</span>
              )}
              <Sparkline values={todaySpark} />
            </div>
          </article>

          <article className="kpi-card" aria-label="近 7 天活跃">
            <div className="kpi-top">
              <span className="kpi-label">近 7 天活跃</span>
              <span
                className="kpi-tag"
                title="样本设备：最近 7 天去重活跃设备数（WAU）"
              >
                样本
              </span>
            </div>
            <strong className="kpi-value">{formatCount(data.totals.activeInstalls['7d'])}</strong>
            <div className="kpi-foot">
              <span className="kpi-sub">
                近 30 天 {formatCount(data.totals.activeInstalls['30d'])} · 按设备去重
              </span>
            </div>
          </article>

          <article className="kpi-card" aria-label="最新版采用率">
            <div className="kpi-top">
              <span className="kpi-label">最新版采用率</span>
              <span className="kpi-tag" title={adoptionTagTitle}>
                {adoptionTag}
              </span>
            </div>
            <strong className="kpi-value">{adoptionValue}</strong>
            <div className="kpi-adopt-foot">
              <div className="kpi-progress" aria-hidden="true">
                <span
                  className="seg-latest"
                  style={{ width: widthShare(adoptionSummary.rate) }}
                />
                <span
                  className="seg-outdated"
                  style={{ width: widthShare(adoptionSummary.pendingShare) }}
                />
              </div>
              <span className="kpi-sub">{adoptionSub}</span>
            </div>
          </article>

          <article className="kpi-card" aria-label="更新次数">
            <div className="kpi-top">
              <span className="kpi-label">更新次数</span>
              <span className="kpi-tag" title="窗口内版本迁移事件总数（样本设备）">
                样本
              </span>
            </div>
            <strong className="kpi-value">{formatCount(data.totals.updates)}</strong>
            <div className="kpi-foot">
              <span className="kpi-sub">
                每活跃设备 {formatDecimal(data.totals.updatesPerActive, 2)} 次
              </span>
            </div>
          </article>
        </section>

        {/* ---- Main trend + version distribution ---- */}
        <div className="an-grid-main">
          <section className="an-card" aria-labelledby="analytics-trend-title">
            <div className="card-head">
              <div>
                <h2 id="analytics-trend-title">活跃趋势</h2>
                <span className="card-meta">{trendMeta}</span>
              </div>
              <div className="seg" role="group" aria-label="趋势指标">
                {TREND_METRICS.map((item) => (
                  <button
                    key={item.key}
                    className={`seg-btn ${trendMetric === item.key ? 'active' : ''}`}
                    type="button"
                    aria-pressed={trendMetric === item.key}
                    onClick={() => setTrendMetric(item.key)}
                  >
                    {item.label}
                  </button>
                ))}
              </div>
            </div>
            {sampleTrendUnavailable ? (
              <EmptyLine>暂无匿名统计样本数据；可切换「下载」或「检查」查看服务端请求计数。</EmptyLine>
            ) : (
              <TrendChart
                points={data.daily}
                metric={trendMetric}
                title={`每日${trendMetric === 'active' ? '活跃' : trendMetric === 'updates' ? '更新' : trendMetric === 'downloads' ? '下载' : '检查'}趋势`}
              />
            )}
          </section>

          <section className="an-card" aria-labelledby="analytics-dist-title">
            <div className="card-head">
              <div>
                <h2 id="analytics-dist-title">版本分布</h2>
                <span
                  className="card-meta"
                  title="占比 = 该版本活跃样本设备数 ÷ 该平台活跃样本设备数（API versionDistribution[].share）"
                >
                  活跃样本设备 · 占比为平台内活跃样本占比
                </span>
              </div>
              {versionRows.length > VERSION_PREVIEW_COUNT ? (
                <button
                  className="an-link-btn"
                  type="button"
                  aria-expanded={versionsExpanded}
                  aria-controls="analytics-version-list"
                  onClick={() => setVersionsExpanded((prev) => !prev)}
                >
                  {versionsExpanded ? '收起' : `全部 ${versionRows.length}`}
                </button>
              ) : null}
            </div>
            {versionRows.length === 0 ? (
              <EmptyLine>暂无版本分布样本数据。</EmptyLine>
            ) : (
              <ul className="dist-list" id="analytics-version-list">
                {versionRows.map((row, index) => (
                  <li
                    className={`dist-row${row.outdated ? ' outdated' : ''}`}
                    key={`${row.platform}/${row.version}`}
                    hidden={!versionsExpanded && index >= VERSION_PREVIEW_COUNT}
                  >
                    <span className="dist-plat" title={platformLabel(row.platform)}>
                      <PlatformGlyph platform={row.platform} />
                      <span className="visually-hidden">{platformLabel(row.platform)}</span>
                    </span>
                    <span className="dist-ver">{versionLabel(row.version)}</span>
                    {row.isLatest ? (
                      <span className="dist-flag latest" title="最新版本">
                        <IconCheck />
                        <span className="visually-hidden">最新版本</span>
                      </span>
                    ) : row.outdated ? (
                      <span className="dist-flag outdated" title="待更新">
                        <IconAlert />
                        <span className="visually-hidden">待更新</span>
                      </span>
                    ) : (
                      <span className="dist-flag" aria-hidden="true" />
                    )}
                    <span className="dist-bar" aria-hidden="true">
                      <i style={{ width: widthRatio(row.installs, maxVersionInstalls) }} />
                    </span>
                    <span className="dist-num">
                      {formatCount(row.installs)} 台 · {formatPercent(row.share)}
                    </span>
                  </li>
                ))}
              </ul>
            )}

            <div className="platform-share">
              <div className="ps-head">
                <span>平台占比</span>
                <span className="card-meta">活跃样本</span>
              </div>
              {platformShares.length === 0 ? (
                <EmptyLine>暂无平台样本数据。</EmptyLine>
              ) : (
                <>
                  <div className="stack-bar" aria-hidden="true">
                    {platformShares.map((row) => (
                      <span
                        key={row.platform}
                        className={`stack-seg tone-bg-${platformTone(row.platform)}`}
                        style={{ width: widthShare(row.share) }}
                      />
                    ))}
                  </div>
                  <div className="ps-legend">
                    {platformShares.map((row) => (
                      <span className="ps-legend-item" key={row.platform}>
                        <span
                          className={`legend-dot tone-bg-${platformTone(row.platform)}`}
                          aria-hidden="true"
                        />
                        <b>{platformLabel(row.platform)}</b>{' '}
                        {formatCount(row.activeInstalls)} 台 · {formatPercent(row.share)}
                      </span>
                    ))}
                  </div>
                </>
              )}
            </div>
          </section>
        </div>

        {/* ---- Retention + update adoption ---- */}
        <div className="an-grid-two">
          <section className="an-card" aria-labelledby="analytics-retention-title">
            <div className="card-head">
              <div>
                <h2 id="analytics-retention-title">新装留存</h2>
                <span className="card-meta">新装样本设备 · 按首次上报日分队列</span>
              </div>
            </div>
            <div className="mini-kpis">
              {retentionCards.map((item) => (
                <MiniKpi
                  key={item.key}
                  label={item.windowLabel}
                  value={item.value}
                  note={item.note}
                  title={item.tooltip}
                  groupName={`${item.windowLabel} 留存`}
                />
              ))}
            </div>
          </section>

          <section className="an-card" aria-labelledby="analytics-update-title">
            <div className="card-head">
              <div>
                <h2 id="analytics-update-title">更新与采用</h2>
                <span className="card-meta">样本设备 · 窗口内</span>
              </div>
            </div>
            <div className="mini-kpis four">
              <MiniKpi
                label="更新设备"
                value={formatCount(data.updateFunnel.updatedDevices)}
                note="迁移去重"
                title="窗口内发生版本迁移的去重样本设备"
                groupName="更新设备数"
              />
              <MiniKpi
                label="首装最新版"
                value={formatCount(data.updateFunnel.firstLaunchNewVersion)}
                note="新装设备"
                title="首次上报即运行平台最新版本的样本设备"
                groupName="首装最新版"
              />
              <MiniKpi
                label="50% 采用时延"
                value={formatLatency(data.releaseAdoption.p50Hours)}
                note="p50 · 中位数"
                title={latencyTitle}
                groupName="50% 采用时延"
              />
              <MiniKpi
                label="90% 采用时延"
                value={formatLatency(data.releaseAdoption.p90Hours)}
                note="p90 · 90 分位"
                title={latencyTitle}
                groupName="90% 采用时延"
              />
            </div>
          </section>
        </div>

        {/* ---- Distribution requests (server request counts) ---- */}
        <section className="an-card request-card" aria-labelledby="analytics-request-title">
          <div className="card-head">
            <div className="request-title">
              <h2 id="analytics-request-title">分发请求</h2>
              <span className="tag-outline">
                <IconServer />
                服务端请求计数
              </span>
            </div>
            <span
              className="card-meta"
              title="同一指纹 10 分钟去重，包含未开启匿名统计的旧客户端；服务端请求计数不等于独立设备数，也不等于安装成功数；不可与样本设备指标相除；DIST_SERVE_STATIC=false 时显示为 0。"
            >
              ≠ 独立设备数 · 不等于安装成功 · 不与样本指标相除
            </span>
          </div>
          <div className="request-grid">
            <div className="req-stat" role="group" aria-label="检查请求">
              <span className="kpi-label">检查请求</span>
              <strong>{formatCount(data.updateFunnel.checks)}</strong>
              <span className="kpi-sub">更新检查 · 服务端计数</span>
            </div>
            <div className="req-stat" role="group" aria-label="下载请求">
              <span className="kpi-label">下载请求</span>
              <strong>{formatCount(data.updateFunnel.downloads)}</strong>
              <span className="kpi-sub">安装包下载 · 服务端计数</span>
            </div>
            <div className="top-downloads">
              <span className="kpi-label">下载最多</span>
              {topDownloadRows.length === 0 ? (
                <EmptyLine>暂无下载记录（未启用静态分发时为 0）。</EmptyLine>
              ) : (
                <ol className="td-list">
                  {topDownloadRows.map((row) => (
                    <li
                      className="td-row"
                      key={`${row.platform}/${row.version}/${row.filename}`}
                    >
                      <span
                        className="td-name"
                        title={`${row.filename} · ${versionLabel(row.version)}（${platformLabel(row.platform)}）`}
                      >
                        <span className="td-file">{row.filename}</span>
                        <span className="visually-hidden">
                          （{versionLabel(row.version)} · {platformLabel(row.platform)}）
                        </span>
                      </span>
                      <span className="bar-mini" aria-hidden="true">
                        <i style={{ width: widthRatio(row.count, topDownloadMax) }} />
                      </span>
                      <b>{formatCount(row.count)}</b>
                    </li>
                  ))}
                </ol>
              )}
            </div>
          </div>
        </section>

        {/* ---- More analytics (progressive disclosure) ---- */}
        <section className="more-section" aria-labelledby="analytics-more-title">
          <button
            className="more-toggle"
            type="button"
            aria-expanded={moreOpen}
            aria-controls="analytics-more-body"
            onClick={() => setMoreOpen((prev) => !prev)}
          >
            <span className="more-title">
              <IconLayers />
              <span id="analytics-more-title">更多分析</span>
            </span>
            <span className="more-sub">
              留存队列 · 采用曲线 · 旧版本滞留 · 版本迁移 · 更新节奏 · 下载与检查排行 · 用户画像 · 设备结构
            </span>
            <IconChevronDown className="chev" />
          </button>
          <div className="more-body" id="analytics-more-body" hidden={!moreOpen}>
            <details className="an-acc">
              <summary>
                新装队列留存
                <span className="acc-meta">{retentionMeta}</span>
              </summary>
              <div className="an-acc-body">
                <p className="analytics-note">
                  第 N 天留存率 = 第 N 天仍活跃设备 / 第 N 天到期设备；汇总率按各队列合计计算；无满期队列显示「—」。
                </p>
                {data.retention.cohorts.length === 0 ? (
                  <EmptyLine>暂无可计算的留存队列（需要新装样本设备并满对应天数）。</EmptyLine>
                ) : (
                  <div className="table-scroll">
                    <table className="analytics-table retention-table">
                      <caption className="visually-hidden">
                        新装队列留存表（留存设备 / 到期设备与留存率）
                      </caption>
                      <thead>
                        <tr>
                          <th scope="col">队列日期</th>
                          <th scope="col">新装设备</th>
                          {retentionWindows.map((item) => (
                            <th scope="col" key={item.key}>
                              {item.label}
                            </th>
                          ))}
                        </tr>
                      </thead>
                      <tbody>
                        {data.retention.cohorts.map((cohort) => (
                          <tr key={cohort.cohortDate}>
                            <th scope="row">{cohort.cohortDate}</th>
                            <td className="num">{formatCount(cohort.newInstalls)}</td>
                            {retentionWindows.map((item) => {
                              const window = item.key === 'd14' ? cohort.d14 : cohort[item.key];
                              if (!window) {
                                return (
                                  <td key={item.key} className="heat-cell">
                                    —
                                  </td>
                                );
                              }
                              return (
                                <HeatCell key={item.key} label={item.label} window={window} />
                              );
                            })}
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </details>

            <details className="an-acc">
              <summary>
                版本采用曲线
                <span className="acc-meta">发布后每日活跃样本与平台占比</span>
              </summary>
              <div className="an-acc-body">
                {adoptionOptions.length > 0 ? (
                  <div className="inline-field">
                    <label htmlFor="analytics-adoption-select">选择版本</label>
                    <select
                      id="analytics-adoption-select"
                      className="input select-input"
                      value={selectedAdoptionValue}
                      onChange={(event) => setAdoptionKey(event.target.value)}
                    >
                      {adoptionOptions.map((item) => {
                        const value = `${item.platform}/${item.version}`;
                        return (
                          <option key={value} value={value}>
                            {versionLabel(item.version)}（{platformLabel(item.platform)}）
                          </option>
                        );
                      })}
                    </select>
                  </div>
                ) : null}
                {selectedAdoption ? (
                  <>
                    <div className="adoption-meta">
                      <span className="badge">
                        发布后 {formatCount(selectedAdoption.daysSinceRelease)} 天
                      </span>
                      <span className="badge badge-current">
                        24 小时占比 {formatPercent(selectedAdoption.share24h)}
                      </span>
                      <span className="badge">
                        7 天占比 {formatPercent(selectedAdoption.share7d)}
                      </span>
                      <span className="badge">
                        当前占比 {formatPercent(selectedAdoption.shareOfActive)}
                      </span>
                      <span className="storage-meta">
                        发布于 {formatDate(selectedAdoption.publishedAt)} · 当前活跃设备{' '}
                        {formatCount(selectedAdoption.installs)} 台
                      </span>
                    </div>
                    <div
                      className="adoption-checkpoints"
                      role="group"
                      aria-label="D0 / D1 / D7 采用检查点"
                    >
                      {adoptionCheckpoints(selectedAdoption).map((checkpoint) => (
                        <div className="adoption-checkpoint" key={checkpoint.label}>
                          <span className="stat-label">{checkpoint.label}</span>
                          <strong>
                            {checkpoint.point
                              ? `${formatCount(checkpoint.point.installs)} 台`
                              : '—'}
                          </strong>
                          <span className="stat-sub">
                            {checkpoint.point
                              ? `占比 ${formatPercent(checkpoint.point.share)} · ${checkpoint.point.date}`
                              : '暂无数据'}
                          </span>
                        </div>
                      ))}
                    </div>
                    <AdoptionCurveChart adoption={selectedAdoption} />
                  </>
                ) : (
                  <EmptyLine>暂无版本采用曲线数据（需要已发布的正式版本与样本心跳）。</EmptyLine>
                )}
              </div>
            </details>

            <details className="an-acc">
              <summary>
                旧版本滞留
                <span className="acc-meta">落后于最新版的活跃样本</span>
              </summary>
              <div className="an-acc-body">
                <p className="analytics-note">
                  活跃样本设备中，版本落后于该平台最新正式版的分布。
                </p>
                {stale.length === 0 ? (
                  <EmptyLine>
                    {heartbeatEmpty
                      ? '暂无匿名统计样本数据。'
                      : '所有活跃样本设备均已更新到最新版本。'}
                  </EmptyLine>
                ) : (
                  <div className="table-scroll">
                    <table className="analytics-table">
                      <caption className="visually-hidden">
                        旧版本滞留（版本、平台、活跃设备数、占比、落后版本数、发布时间与天数）
                      </caption>
                      <thead>
                        <tr>
                          <th scope="col">版本</th>
                          <th scope="col">平台</th>
                          <th scope="col">活跃设备</th>
                          <th scope="col">占比</th>
                          <th scope="col">落后版本数</th>
                          <th scope="col">发布时间</th>
                          <th scope="col">已发布天数</th>
                        </tr>
                      </thead>
                      <tbody>
                        {stale.map((row) => (
                          <tr key={`${row.platform}/${row.version}`}>
                            <th scope="row">{versionLabel(row.version)}</th>
                            <td>{platformLabel(row.platform)}</td>
                            <td className="num">{formatCount(row.installs)}</td>
                            <td>
                              <div className="bar-cell">
                                <ShareBar value={row.installs} max={maxStaleInstalls} />
                                <span className="num">{formatPercent(row.share)}</span>
                              </div>
                            </td>
                            <td>落后 {formatCount(row.versionsBehind)} 个版本</td>
                            <td className="num">{row.releasedAt ? formatDate(row.releasedAt) : '—'}</td>
                            <td className="num">
                              {row.releasedAt
                                ? `已发布 ${formatCount(row.daysSinceRelease)} 天`
                                : '—'}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </details>

            <details className="an-acc">
              <summary>
                版本迁移 Top
                <span className="acc-meta">来源 → 目标 · 更新事件</span>
              </summary>
              <div className="an-acc-body">
                <div className="acc-sub-head">
                  <h3 className="acc-h3">版本迁移排行</h3>
                  <span className="storage-meta">
                    共 {formatCount(totalUpdateEvents)} 次 · 前 {topUpdateEvents.length} 项
                  </span>
                </div>
                {topUpdateEvents.length === 0 ? (
                  <EmptyLine>暂无版本迁移事件。</EmptyLine>
                ) : (
                  <div className="table-scroll">
                    <table className="analytics-table">
                      <caption className="visually-hidden">
                        版本迁移排行（迁移、平台、次数、占比）
                      </caption>
                      <thead>
                        <tr>
                          <th scope="col">迁移</th>
                          <th scope="col">平台</th>
                          <th scope="col">次数</th>
                          <th scope="col">占比</th>
                        </tr>
                      </thead>
                      <tbody>
                        {topUpdateEvents.map((row) => {
                          const share = totalUpdateEvents > 0 ? row.count / totalUpdateEvents : 0;
                          return (
                            <tr key={`${row.platform}/${row.from}→${row.to}`}>
                              <th scope="row">
                                {versionLabel(row.from)} → {versionLabel(row.to)}
                              </th>
                              <td>{platformLabel(row.platform)}</td>
                              <td className="num">{formatCount(row.count)}</td>
                              <td>
                                <div className="bar-cell">
                                  <ShareBar value={row.count} max={maxUpdateEventCount} />
                                  <span className="num">{formatPercent(share)}</span>
                                </div>
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </details>

            <details className="an-acc">
              <summary>
                更新节奏
                <span className="acc-meta">每日更新次数 · 每活跃设备更新</span>
              </summary>
              <div className="an-acc-body">
                <div className="mini-kpis two">
                  <MiniKpi
                    label="更新总次数"
                    value={formatCount(data.totals.updates)}
                    note="窗口内版本迁移事件数"
                    groupName="更新总次数"
                  />
                  <MiniKpi
                    label="每活跃设备更新次数"
                    value={formatDecimal(data.totals.updatesPerActive, 2)}
                    note="更新事件数 ÷ 活跃设备数"
                    groupName="每活跃设备更新次数"
                  />
                </div>
                {updateFrequencyRows.length === 0 ? (
                  <EmptyLine>暂无更新节奏数据。</EmptyLine>
                ) : (
                  <div className="table-scroll analytics-table-tall">
                    <table className="analytics-table">
                      <caption className="visually-hidden">
                        每日更新节奏（每日更新次数与每活跃设备更新次数）
                      </caption>
                      <thead>
                        <tr>
                          <th scope="col">日期</th>
                          <th scope="col">每日更新次数</th>
                          <th scope="col">每活跃设备更新次数</th>
                        </tr>
                      </thead>
                      <tbody>
                        {updateFrequencyRows.map((row) => (
                          <tr key={row.date}>
                            <th scope="row">{row.date}</th>
                            <td>
                              <div className="bar-cell">
                                <ShareBar value={row.updates} max={maxUpdateFrequency || 1} />
                                <span className="num">{formatCount(row.updates)}</span>
                              </div>
                            </td>
                            <td className="num">{formatDecimal(row.updatesPerActive, 2)}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </details>

            <details className="an-acc">
              <summary>
                下载与检查排行
                <span className="acc-meta">服务端请求计数 · 按安装包 / 版本</span>
              </summary>
              <div className="an-acc-body">
                <div className="split-tables">
                  <div>
                    <h3 className="acc-h3">安装包下载排行</h3>
                    {downloads.length === 0 ? (
                      <EmptyLine>暂无下载记录（需 DIST_SERVE_STATIC=true）。</EmptyLine>
                    ) : (
                      <div className="table-scroll">
                        <table className="analytics-table">
                          <caption className="visually-hidden">
                            安装包下载排行（版本、平台、安装包、下载次数、网页/应用内来源、最后下载时间）
                          </caption>
                          <thead>
                            <tr>
                              <th scope="col">版本</th>
                              <th scope="col">平台</th>
                              <th scope="col">安装包</th>
                              <th scope="col">下载次数</th>
                              <th scope="col">网页来源</th>
                              <th scope="col">应用内来源</th>
                              <th scope="col">最后下载时间</th>
                            </tr>
                          </thead>
                          <tbody>
                            {downloads.map((row) => (
                              <tr key={`${row.platform}/${row.version}/${row.filename}`}>
                                <th scope="row">{versionLabel(row.version)}</th>
                                <td>{platformLabel(row.platform)}</td>
                                <td className="mono filename-cell">{row.filename}</td>
                                <td>
                                  <div className="bar-cell">
                                    <ShareBar value={row.count} max={maxDownloadCount} />
                                    <span className="num">{formatCount(row.count)}</span>
                                  </div>
                                </td>
                                <td className="num">{formatCount(row.web)}</td>
                                <td className="num">{formatCount(row.app)}</td>
                                <td className="num">
                                  {row.lastDownloadedAt ? formatDate(row.lastDownloadedAt) : '—'}
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>
                  <div>
                    <h3 className="acc-h3">检查请求排行</h3>
                    {checks.length === 0 ? (
                      <EmptyLine>暂无更新检查记录（需 DIST_SERVE_STATIC=true）。</EmptyLine>
                    ) : (
                      <div className="table-scroll">
                        <table className="analytics-table">
                          <caption className="visually-hidden">
                            更新检查请求排行（版本、平台、检查次数、占比）
                          </caption>
                          <thead>
                            <tr>
                              <th scope="col">版本</th>
                              <th scope="col">平台</th>
                              <th scope="col">检查请求数</th>
                              <th scope="col">占比</th>
                            </tr>
                          </thead>
                          <tbody>
                            {checks.map((row) => {
                              const share = totalChecks > 0 ? row.count / totalChecks : 0;
                              return (
                                <tr key={`${row.platform}/${row.version}`}>
                                  <th scope="row">{checkVersionLabel(row.version)}</th>
                                  <td>{platformLabel(row.platform)}</td>
                                  <td>
                                    <div className="bar-cell">
                                      <ShareBar value={row.count} max={maxCheckCount || 1} />
                                      <span className="num">{formatCount(row.count)}</span>
                                    </div>
                                  </td>
                                  <td className="num">{formatPercent(share)}</td>
                                </tr>
                              );
                            })}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>
                </div>
              </div>
            </details>

            <details className="an-acc">
              <summary>
                用户画像
                <span className="acc-meta">匿名聚合 · 架构 / 系统 / 语言</span>
              </summary>
              <div className="an-acc-body">
                <p className="analytics-note">
                  仅匿名聚合样本，不含个人数据；平台分布见上方「平台占比」。
                </p>
                <div className="split-tables">
                  <div>
                    <h3 className="acc-h3">架构分布</h3>
                    {archs.length === 0 ? (
                      <EmptyLine>暂无样本数据。</EmptyLine>
                    ) : (
                      <div className="table-scroll">
                        <table className="analytics-table">
                          <caption className="visually-hidden">
                            架构分布（平台、架构、设备数、占比）
                          </caption>
                          <thead>
                            <tr>
                              <th scope="col">平台</th>
                              <th scope="col">架构</th>
                              <th scope="col">设备数</th>
                              <th scope="col">占比</th>
                            </tr>
                          </thead>
                          <tbody>
                            {archs.map((row) => (
                              <tr key={`${row.platform}/${row.arch}`}>
                                <td>{platformLabel(row.platform)}</td>
                                <th scope="row">{archLabel(row.arch)}</th>
                                <td className="num">{formatCount(row.installs)}</td>
                                <td>
                                  <div className="bar-cell">
                                    <ShareBar value={row.installs} max={maxArchInstalls} />
                                    <span className="num">{formatPercent(row.share)}</span>
                                  </div>
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>
                  <div>
                    <h3 className="acc-h3">系统版本分布</h3>
                    {osVersions.length === 0 ? (
                      <EmptyLine>暂无样本数据。</EmptyLine>
                    ) : (
                      <div className="table-scroll">
                        <table className="analytics-table">
                          <caption className="visually-hidden">
                            系统版本分布（平台、系统版本、设备数、占比）
                          </caption>
                          <thead>
                            <tr>
                              <th scope="col">平台</th>
                              <th scope="col">系统版本</th>
                              <th scope="col">设备数</th>
                              <th scope="col">占比</th>
                            </tr>
                          </thead>
                          <tbody>
                            {osVersions.map((row) => (
                              <tr key={`${row.platform}/${row.osVersion}`}>
                                <td>{platformLabel(row.platform)}</td>
                                <th scope="row">{row.osVersion}</th>
                                <td className="num">{formatCount(row.installs)}</td>
                                <td>
                                  <div className="bar-cell">
                                    <ShareBar value={row.installs} max={maxOsInstalls} />
                                    <span className="num">{formatPercent(row.share)}</span>
                                  </div>
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>
                </div>
                <div>
                  <h3 className="acc-h3">语言分布</h3>
                  {locales.length === 0 ? (
                    <EmptyLine>暂无样本数据。</EmptyLine>
                  ) : (
                    <div className="table-scroll">
                      <table className="analytics-table">
                        <caption className="visually-hidden">
                          语言分布（语言、设备数、占比）
                        </caption>
                        <thead>
                          <tr>
                            <th scope="col">语言</th>
                            <th scope="col">设备数</th>
                            <th scope="col">占比</th>
                          </tr>
                        </thead>
                        <tbody>
                          {locales.map((row) => (
                            <tr key={row.locale}>
                              <th scope="row">{row.locale}</th>
                              <td className="num">{formatCount(row.installs)}</td>
                              <td>
                                <div className="bar-cell">
                                  <ShareBar value={row.installs} max={maxLocaleInstalls} />
                                  <span className="num">{formatPercent(row.share)}</span>
                                </div>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </div>
            </details>

            <details className="an-acc">
              <summary>
                设备结构
                <span className="acc-meta">已知 / 新增 / 回访 / 沉默 / 粘性</span>
              </summary>
              <div className="an-acc-body">
                <p className="analytics-note">
                  沉默设备（30 天）为固定 30 天口径，不随所选窗口变化；粘性 = 今日活跃 ÷ 近 30 天活跃。
                </p>
                <div className="mini-kpis device-grid">
                  <MiniKpi
                    label="已知设备"
                    value={formatCount(data.totals.knownInstalls)}
                    note="样本已知设备"
                    groupName="已知设备"
                  />
                  <MiniKpi
                    label="新增设备"
                    value={formatCount(data.totals.newInstalls)}
                    note="窗口内首次上报"
                    groupName="新增设备"
                  />
                  <MiniKpi
                    label="回访设备"
                    value={formatCount(data.totals.returningInstalls)}
                    note="窗口内活跃且早于窗口起点"
                    groupName="回访设备"
                  />
                  <MiniKpi
                    label="沉默设备（30 天）"
                    value={formatCount(data.totals.inactiveInstalls30d)}
                    note="≥30 天未活跃 · 不随窗口变化"
                    groupName="沉默设备（30 天）"
                  />
                  <MiniKpi
                    label="活跃粘性"
                    value={formatPercent(data.totals.stickinessDauMau)}
                    note="今日 ÷ 近 30 天（DAU/MAU）"
                    groupName="活跃粘性"
                  />
                </div>
              </div>
            </details>
          </div>
        </section>
      </div>
    </main>
  );
}
