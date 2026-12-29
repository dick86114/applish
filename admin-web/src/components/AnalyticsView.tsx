import { useCallback, useEffect, useRef, useState } from 'react';
import { getAnalytics } from '../api/client';
import { ApiError, describeError } from '../api/errors';
import type { AnalyticsResponse, AnalyticsRetentionWindow } from '../api/types';
import {
  adoptionCheckpoints,
  aggregateRetention,
  ANALYTICS_RANGES,
  ANALYTICS_SAMPLE_BADGE,
  ANALYTICS_SAMPLE_NOTE_FALLBACK,
  checkVersionLabel,
  clamp01,
  comparePlatforms,
  formatCount,
  formatDecimal,
  formatLatency,
  formatLocalClock,
  formatPercent,
  hasRetentionD14,
  isHeartbeatEmpty,
  sortChecks,
  sortDownloads,
  sortPlatformShares,
  sortUpdateEvents,
  sortVersionDistribution,
  summarizeAdoption,
  type RetentionWindowKey,
} from '../lib/analytics';
import { archLabel, formatDate, platformLabel, versionLabel } from '../lib/format';
import { AdoptionCurveChart, DailyTrendChart, ShareBar, TREND_METRICS, type TrendMetric } from './AnalyticsCharts';
import { IconInfo, IconRefresh } from './Icons';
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

function MetricCard({
  label,
  value,
  sub,
}: {
  label: string;
  value: string;
  sub?: string;
}) {
  return (
    <div className="stat-card analytics-metric">
      <span className="stat-label">{label}</span>
      <strong className="stat-value">{value}</strong>
      {sub ? <span className="stat-sub">{sub}</span> : null}
    </div>
  );
}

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

  const seqRef = useRef(0);
  const dataRef = useRef<AnalyticsResponse | null>(null);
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

  const hasGeneratedAt = Boolean(data?.generatedAt);
  const updatedText = data?.generatedAt
    ? formatDate(data.generatedAt)
    : localRefreshedAt
      ? `本地刷新 ${localRefreshedAt}`
      : '—';

  const header = (
    <div className="main-head analytics-head">
      <div>
        <h1>数据统计</h1>
        <p>
          {productName} · 最近 {days} 天
        </p>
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
          className="btn btn-secondary btn-sm"
          type="button"
          onClick={() => void load(days, 'refresh')}
          disabled={refreshing || status === 'loading'}
        >
          <IconRefresh />
          {refreshing ? '正在刷新…' : '刷新'}
        </button>
        <span className="analytics-updated" title={localRefreshedAt ? `本地刷新 ${localRefreshedAt}` : undefined}>
          最后更新：{updatedText}
          {hasGeneratedAt && localRefreshedAt ? (
            <span className="visually-hidden">；本地刷新 {localRefreshedAt}</span>
          ) : null}
        </span>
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
          {Array.from({ length: 8 }).map((_, index) => (
            <span className="skeleton-card" key={index} />
          ))}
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
  const sampleNote = data.sampleNote || ANALYTICS_SAMPLE_NOTE_FALLBACK;
  const adoptionSummary = summarizeAdoption(data.versionDistribution, data.latestVersions);
  const platformAdoptionSub =
    adoptionSummary.byPlatform.length > 0
      ? adoptionSummary.byPlatform
          .map(
            (item) =>
              `${platformLabel(item.platform)} ${item.hasLatest ? formatPercent(item.rate) : '—'}`,
          )
          .join(' · ')
      : '暂无版本分布样本';
  const pendingValue = adoptionSummary.hasLatest
    ? formatPercent(adoptionSummary.pendingShare)
    : '—';
  const pendingSub = !adoptionSummary.hasLatest
    ? adoptionSummary.totalInstalls > 0
      ? '暂无已知最新版本（无法计算待更新占比）'
      : '暂无版本分布样本'
    : adoptionSummary.knownActiveInstalls > 0
      ? `未更新到最新版本：${formatCount(adoptionSummary.outdatedInstalls)} / ${formatCount(
          adoptionSummary.knownActiveInstalls,
        )} 台${
          adoptionSummary.knownActiveInstalls < adoptionSummary.totalInstalls
            ? '（仅含已知 latest 平台）'
            : ''
        }`
      : '暂无版本分布样本';

  const showD14 = hasRetentionD14(data);
  const retentionWindows = RETENTION_COLUMNS.filter((item) => item.key !== 'd14' || showD14);
  const retentionSummaryRate = (key: RetentionWindowKey): number => {
    if (key === 'd1') return data.retention.d1Rate;
    if (key === 'd7') return data.retention.d7Rate;
    if (key === 'd30') return data.retention.d30Rate;
    if (key === 'd14') {
      return data.retention.d14Rate ?? aggregateRetention(data.retention.cohorts, 'd14').rate;
    }
    return 0;
  };

  const sampleTrendUnavailable =
    heartbeatEmpty && (trendMetric === 'active' || trendMetric === 'updates');

  const versionRows = sortVersionDistribution(data.versionDistribution);
  const maxVersionInstalls = versionRows.reduce((max, row) => Math.max(max, row.installs), 0);
  const latestVersionEntries = Object.entries(data.latestVersions).sort((a, b) =>
    comparePlatforms(a[0], b[0]),
  );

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

  const platformShares = sortPlatformShares(data.platforms);
  const maxPlatformInstalls = platformShares.reduce(
    (max, row) => Math.max(max, row.activeInstalls),
    0,
  );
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
        <div className="analytics-notice" role="note" aria-label="样本口径与隐私说明">
          <div className="analytics-badge-row">
            <span
              className="badge badge-current analytics-sample-badge"
              title={sampleNote}
              aria-describedby="analytics-sample-note"
            >
              {ANALYTICS_SAMPLE_BADGE}
            </span>
            <span id="analytics-sample-note" className="visually-hidden">
              {sampleNote}
            </span>
          </div>
          <p className="analytics-privacy">
            <strong>隐私说明：</strong>仅展示聚合数据，不含账号、密钥、用量与个人数据；匿名使用统计需在客户端主动开启（默认关闭）。
          </p>
          <p className="analytics-privacy">
            下载与检查为服务端请求计数（同指纹 10 分钟去重，包含未开启匿名统计的旧客户端），不代表独立设备数；下载请求数不代表安装成功。
            <span className="mono">DIST_SERVE_STATIC=false</span> 时显示为 0。
          </p>
        </div>

        {heartbeatEmpty ? (
          <div className="banner banner-info analytics-empty-banner" role="status">
            <strong>暂无匿名统计心跳样本</strong>
            <p>用户开启「匿名使用统计」后开始显示活跃/版本/更新数据；下载与检查统计已实时可用。</p>
          </div>
        ) : null}

        {/* ---- A. Overview ---- */}
        <section className="analytics-panel" aria-labelledby="analytics-overview-title">
          <div className="storage-section-head">
            <h2 id="analytics-overview-title">概览</h2>
            <span className="storage-meta">
              样本已知设备 {formatCount(data.totals.knownInstalls)} · 最近心跳{' '}
              {data.telemetry.lastHeartbeatAt ? formatDate(data.telemetry.lastHeartbeatAt) : '暂无'}
            </span>
          </div>
          <div className="stat-grid analytics-stat-grid">
            <MetricCard
              label="DAU"
              value={formatCount(data.totals.activeInstalls['1d'])}
              sub="今日活跃设备"
            />
            <MetricCard
              label="WAU"
              value={formatCount(data.totals.activeInstalls['7d'])}
              sub="近 7 天活跃设备"
            />
            <MetricCard
              label="MAU"
              value={formatCount(data.totals.activeInstalls['30d'])}
              sub="近 30 天活跃设备"
            />
            <MetricCard
              label="DAU/MAU 粘性"
              value={formatPercent(data.totals.stickinessDauMau)}
              sub="DAU ÷ MAU"
            />
            <MetricCard
              label="新增设备"
              value={formatCount(data.totals.newInstalls)}
              sub="窗口内首次上报的设备"
            />
            <MetricCard
              label="回访设备"
              value={formatCount(data.totals.returningInstalls)}
              sub="窗口内活跃且早于窗口起点的设备"
            />
            <MetricCard
              label="沉默设备（30 天）"
              value={formatCount(data.totals.inactiveInstalls30d)}
              sub="曾上报但 ≥30 天未活跃"
            />
            <MetricCard
              label="更新次数"
              value={formatCount(data.totals.updates)}
              sub="窗口内版本迁移事件"
            />
            <MetricCard
              label="下载次数"
              value={formatCount(data.totals.downloads)}
              sub="服务端下载请求计数"
            />
            <MetricCard
              label="检查次数"
              value={formatCount(data.totals.checks)}
              sub="服务端更新检查请求计数"
            />
            <MetricCard
              label="最新版本采用率"
              value={formatPercent(adoptionSummary.rate)}
              sub={platformAdoptionSub}
            />
            <MetricCard
              label="待更新设备占比"
              value={pendingValue}
              sub={pendingSub}
            />
          </div>
        </section>

        {/* ---- B. Activity & retention ---- */}
        <section className="analytics-panel" aria-labelledby="analytics-activity-title">
          <div className="storage-section-head">
            <h2 id="analytics-activity-title">活跃与留存</h2>
            <span className="storage-meta">
              UTC+8 · {formatCount(data.daily.length)} 天
            </span>
          </div>

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>每日趋势</h3>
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
              <EmptyLine>暂无匿名统计样本数据。</EmptyLine>
            ) : (
              <DailyTrendChart
                points={data.daily}
                metric={trendMetric}
                title={`每日${trendMetric === 'active' ? '活跃' : trendMetric === 'updates' ? '更新' : trendMetric === 'downloads' ? '下载' : '检查'}趋势`}
              />
            )}
          </div>

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>新装队列留存</h3>
              <span className="storage-meta">按首次上报日分组</span>
            </div>
            <p className="analytics-note">
              第 N 天留存率 = 第 N 天仍活跃设备 / 第 N 天到期设备；汇总率按各队列合计计算。
            </p>
            <div className="stat-grid analytics-retention-grid">
              {retentionWindows.map((item) => {
                const aggregate = aggregateRetention(data.retention.cohorts, item.key);
                return (
                  <MetricCard
                    key={item.key}
                    label={`${item.label} 留存率`}
                    value={formatPercent(retentionSummaryRate(item.key))}
                    sub={`${formatCount(aggregate.retained)} / ${formatCount(aggregate.eligible)} 台`}
                  />
                );
              })}
            </div>
            {data.retention.cohorts.length === 0 ? (
              <EmptyLine>暂无可计算的留存队列（需要新装样本设备并满对应天数）。</EmptyLine>
            ) : (
              <div className="table-scroll">
                <table className="analytics-table retention-table">
                  <caption className="visually-hidden">新装队列留存表（留存设备 / 到期设备与留存率）</caption>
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
                          return <HeatCell key={item.key} label={item.label} window={window} />;
                        })}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </section>

        {/* ---- C. Versions & adoption ---- */}
        <section className="analytics-panel" aria-labelledby="analytics-versions-title">
          <div className="storage-section-head">
            <h2 id="analytics-versions-title">版本与更新采用</h2>
            <span className="storage-meta">
              最新版本：
              {latestVersionEntries.length > 0
                ? latestVersionEntries
                    .map(([platform, version]) => `${platformLabel(platform)} ${versionLabel(version)}`)
                    .join(' · ')
                : '暂无发布记录'}
            </span>
          </div>

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>版本分布</h3>
            </div>
            {versionRows.length === 0 ? (
              <EmptyLine>暂无版本分布样本数据。</EmptyLine>
            ) : (
              <div className="table-scroll">
                <table className="analytics-table">
                  <caption className="visually-hidden">版本分布（版本、平台、活跃设备数、占比、是否为最新版本）</caption>
                  <thead>
                    <tr>
                      <th scope="col">版本</th>
                      <th scope="col">平台</th>
                      <th scope="col">活跃设备</th>
                      <th scope="col">占比</th>
                      <th scope="col">状态</th>
                    </tr>
                  </thead>
                  <tbody>
                    {versionRows.map((row) => (
                      <tr key={`${row.platform}/${row.version}`}>
                        <th scope="row">{versionLabel(row.version)}</th>
                        <td>{platformLabel(row.platform)}</td>
                        <td className="num">{formatCount(row.installs)}</td>
                        <td>
                          <div className="bar-cell">
                            <ShareBar value={row.installs} max={maxVersionInstalls} />
                            <span className="num">{formatPercent(row.share)}</span>
                          </div>
                        </td>
                        <td>
                          <span className="badge-row">
                            {row.isLatest ? (
                              <span className="badge badge-current">最新版本</span>
                            ) : null}
                            {row.outdated ? (
                              <span className="badge badge-beta">待更新</span>
                            ) : null}
                          </span>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>版本采用曲线</h3>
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
            </div>
            {selectedAdoption ? (
              <>
                <div className="adoption-meta">
                  <span className="badge">发布后 {formatCount(selectedAdoption.daysSinceRelease)} 天</span>
                  <span className="badge badge-current">
                    24h 占比 {formatPercent(selectedAdoption.share24h)}
                  </span>
                  <span className="badge">7d 占比 {formatPercent(selectedAdoption.share7d)}</span>
                  <span className="badge">当前占比 {formatPercent(selectedAdoption.shareOfActive)}</span>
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
                      <strong>{checkpoint.point ? `${formatCount(checkpoint.point.installs)} 台` : '—'}</strong>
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

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>更新节奏</h3>
            </div>
            <div className="stat-grid analytics-rhythm-grid">
              <MetricCard
                label="更新总次数"
                value={formatCount(data.totals.updates)}
                sub="窗口内版本迁移事件数"
              />
              <MetricCard
                label="每活跃设备更新次数"
                value={formatDecimal(data.totals.updatesPerActive, 2)}
                sub="更新事件数 ÷ 活跃设备数"
              />
            </div>
            {updateFrequencyRows.length === 0 ? (
              <EmptyLine>暂无更新节奏数据。</EmptyLine>
            ) : (
              <div className="table-scroll analytics-table-tall">
                <table className="analytics-table">
                  <caption className="visually-hidden">每日更新节奏（每日更新次数与每活跃设备更新次数）</caption>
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

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>版本迁移排行</h3>
              <span className="storage-meta">
                共 {formatCount(totalUpdateEvents)} 次 · 前 {topUpdateEvents.length} 项
              </span>
            </div>
            {topUpdateEvents.length === 0 ? (
              <EmptyLine>暂无版本迁移事件。</EmptyLine>
            ) : (
              <div className="table-scroll">
                <table className="analytics-table">
                  <caption className="visually-hidden">版本迁移排行（迁移、平台、次数、占比）</caption>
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

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>采用时延</h3>
              <span className="storage-meta">单位：小时</span>
            </div>
            <p className="analytics-note">
              发布后更新时延（小时）= update 事件时间 − 目标版本 publishedAt；无匹配更新事件显示 —。
            </p>
            <div className="stat-grid analytics-latency-grid">
              <MetricCard label="p50 采用时延" value={formatLatency(data.releaseAdoption.p50Hours)} sub="中位数" />
              <MetricCard label="p75 采用时延" value={formatLatency(data.releaseAdoption.p75Hours)} sub="75 分位" />
              <MetricCard label="p90 采用时延" value={formatLatency(data.releaseAdoption.p90Hours)} sub="90 分位" />
            </div>
          </div>
        </section>

        {/* ---- D. Update funnel ---- */}
        <section className="analytics-panel" aria-labelledby="analytics-funnel-title">
          <div className="storage-section-head">
            <h2 id="analytics-funnel-title">更新漏斗</h2>
          </div>
          <div className="note-box analytics-funnel-note" role="note">
            <IconInfo />
            <span>
              <strong>口径差异：</strong>检查请求与下载请求为服务端请求计数（10 分钟指纹去重，包含未开启匿名统计的旧客户端，不是设备数）；迁移设备数与新装最新版设备数为已开启匿名统计的样本设备数。分母口径不同，
              <strong>不可直接相除</strong>，仅作并列参考。
            </span>
          </div>
          <div className="stat-grid analytics-funnel-grid">
            <MetricCard
              label="检查请求"
              value={formatCount(data.updateFunnel.checks)}
              sub="latest.json 服务端请求计数"
            />
            <MetricCard
              label="下载请求"
              value={formatCount(data.updateFunnel.downloads)}
              sub="安装包下载服务端请求计数"
            />
            <MetricCard
              label="迁移设备数"
              value={formatCount(data.updateFunnel.updatedDevices)}
              sub="窗口内发生版本迁移的样本设备（去重）"
            />
            <MetricCard
              label="新装最新版设备数"
              value={formatCount(data.updateFunnel.firstLaunchNewVersion)}
              sub="首次上报即运行最新版本的样本设备"
            />
          </div>
        </section>

        {/* ---- E. Downloads & checks ranking ---- */}
        <section className="analytics-panel" aria-labelledby="analytics-downloads-title">
          <div className="storage-section-head">
            <h2 id="analytics-downloads-title">下载与检查排行</h2>
          </div>

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>安装包下载排行</h3>
            </div>
            {downloads.length === 0 ? (
              <EmptyLine>暂无下载记录（需 DIST_SERVE_STATIC=true）。</EmptyLine>
            ) : (
              <div className="table-scroll">
                <table className="analytics-table">
                  <caption className="visually-hidden">安装包下载排行（版本、平台、安装包、下载次数、网页/应用内来源、最后下载时间）</caption>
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
                        <td className="num">{row.lastDownloadedAt ? formatDate(row.lastDownloadedAt) : '—'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <div className="analytics-sub">
            <div className="analytics-sub-head">
              <h3>检查请求排行</h3>
            </div>
            {checks.length === 0 ? (
              <EmptyLine>暂无更新检查记录（需 DIST_SERVE_STATIC=true）。</EmptyLine>
            ) : (
              <div className="table-scroll">
                <table className="analytics-table">
                  <caption className="visually-hidden">更新检查请求排行（版本、平台、检查次数、占比）</caption>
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
        </section>

        {/* ---- F. Stale versions ---- */}
        <section className="analytics-panel" aria-labelledby="analytics-stale-title">
          <div className="storage-section-head">
            <h2 id="analytics-stale-title">旧版本滞留</h2>
            <span className="storage-meta">{stale.length} 个版本低于最新版</span>
          </div>
          <p className="analytics-note">活跃样本设备中，版本落后于该平台最新正式版的分布。</p>
          {stale.length === 0 ? (
            <EmptyLine>
              {heartbeatEmpty
                ? '暂无匿名统计样本数据。'
                : '所有活跃样本设备均已更新到最新版本。'}
            </EmptyLine>
          ) : (
            <div className="table-scroll">
              <table className="analytics-table">
                <caption className="visually-hidden">旧版本滞留（版本、平台、活跃设备数、占比、落后版本数、发布时间与天数）</caption>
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
        </section>

        {/* ---- G. User profile / segments ---- */}
        <section className="analytics-panel" aria-labelledby="analytics-profile-title">
          <div className="storage-section-head">
            <h2 id="analytics-profile-title">用户画像</h2>
            <span className="storage-meta">仅匿名聚合样本，不含个人数据</span>
          </div>
          <div className="analytics-split">
            <div className="analytics-sub analytics-split-card">
              <div className="analytics-sub-head">
                <h3>平台分布</h3>
                <span className="storage-meta">活跃设备占比</span>
              </div>
              {platformShares.length === 0 ? (
                <EmptyLine>暂无样本数据。</EmptyLine>
              ) : (
                <div className="table-scroll">
                  <table className="analytics-table">
                    <caption className="visually-hidden">平台分布（平台、活跃设备数、占比）</caption>
                    <thead>
                      <tr>
                        <th scope="col">平台</th>
                        <th scope="col">活跃设备</th>
                        <th scope="col">占比</th>
                      </tr>
                    </thead>
                    <tbody>
                      {platformShares.map((row) => (
                        <tr key={row.platform}>
                          <th scope="row">{platformLabel(row.platform)}</th>
                          <td className="num">{formatCount(row.activeInstalls)}</td>
                          <td>
                            <div className="bar-cell">
                              <ShareBar value={row.activeInstalls} max={maxPlatformInstalls} />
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

            <div className="analytics-sub analytics-split-card">
              <div className="analytics-sub-head">
                <h3>架构分布</h3>
                <span className="storage-meta">匿名</span>
              </div>
              {archs.length === 0 ? (
                <EmptyLine>暂无样本数据。</EmptyLine>
              ) : (
                <div className="table-scroll">
                  <table className="analytics-table">
                    <caption className="visually-hidden">架构分布（平台、架构、设备数、占比）</caption>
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

            <div className="analytics-sub analytics-split-card">
              <div className="analytics-sub-head">
                <h3>系统版本分布</h3>
                <span className="storage-meta">匿名</span>
              </div>
              {osVersions.length === 0 ? (
                <EmptyLine>暂无样本数据。</EmptyLine>
              ) : (
                <div className="table-scroll">
                  <table className="analytics-table">
                    <caption className="visually-hidden">系统版本分布（平台、系统版本、设备数、占比）</caption>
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

            <div className="analytics-sub analytics-split-card">
              <div className="analytics-sub-head">
                <h3>语言分布</h3>
                <span className="storage-meta">语言</span>
              </div>
              {locales.length === 0 ? (
                <EmptyLine>暂无样本数据。</EmptyLine>
              ) : (
                <div className="table-scroll">
                  <table className="analytics-table">
                    <caption className="visually-hidden">语言分布（语言、设备数、占比）</caption>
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
          <p className="analytics-note analytics-foot-note">
            数据保留：日汇总 400 天，设备记录 365 天未活跃后清理；占比按对应活跃样本计算。
          </p>
        </section>
      </div>
    </main>
  );
}
