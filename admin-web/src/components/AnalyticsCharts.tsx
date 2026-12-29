import { useLayoutEffect, useRef, useState } from 'react';
import type { PointerEvent as ReactPointerEvent } from 'react';
import type { AnalyticsAdoption, AnalyticsDailyPoint } from '../api/types';
import {
  adoptionDayOffset,
  adoptionRelativeDayLabel,
  clamp01,
  comparePlatforms,
  formatCount,
  formatPercent,
  offsetMarkerLabel,
  trendPointIndexFromPointer,
  widthRatio,
} from '../lib/analytics';
import { platformLabel, versionLabel } from '../lib/format';

export type TrendMetric = 'active' | 'updates' | 'downloads' | 'checks';

export const TREND_METRICS: Array<{ key: TrendMetric; label: string; unit: string }> = [
  { key: 'active', label: '活跃', unit: '活跃设备' },
  { key: 'updates', label: '更新', unit: '更新次数' },
  { key: 'downloads', label: '下载', unit: '下载请求' },
  { key: 'checks', label: '检查', unit: '检查请求' },
];

export function trendMetricLabel(metric: TrendMetric): string {
  return TREND_METRICS.find((item) => item.key === metric)?.label ?? metric;
}

export function trendMetricUnit(metric: TrendMetric): string {
  return TREND_METRICS.find((item) => item.key === metric)?.unit ?? metric;
}

/** Horizontal share bar used inside tables (aria-hidden; numbers stay readable as text). */
export function ShareBar({ value, max = 1 }: { value: number; max?: number }) {
  return (
    <span className="bar-track" aria-hidden="true">
      <span className="bar-fill" style={{ width: widthRatio(value, max) }} />
    </span>
  );
}

type TrendTone = 'mac' | 'android' | 'other' | 'single';

interface TrendSeries {
  key: string;
  label: string;
  tone: TrendTone;
  values: number[];
}

function valueForMetric(point: AnalyticsDailyPoint, metric: TrendMetric): number {
  switch (metric) {
    case 'updates':
      return point.updates;
    case 'downloads':
      return point.downloads;
    case 'checks':
      return point.checks;
    default:
      return point.active;
  }
}

function buildTrendSeries(points: AnalyticsDailyPoint[], metric: TrendMetric): TrendSeries[] {
  if (metric !== 'active') {
    return [
      {
        key: metric,
        label: trendMetricUnit(metric),
        tone: 'single',
        values: points.map((point) => valueForMetric(point, metric)),
      },
    ];
  }
  const platformKeys = new Set<string>();
  for (const point of points) {
    for (const key of Object.keys(point.byPlatform)) platformKeys.add(key);
  }
  const ordered = [...platformKeys].sort(comparePlatforms);
  if (ordered.length === 0) {
    return [
      {
        key: 'active',
        label: '活跃设备',
        tone: 'single',
        values: points.map((point) => point.active),
      },
    ];
  }
  return ordered.map((platform) => ({
    key: platform,
    label: platformLabel(platform),
    tone: platform === 'mac' ? 'mac' : platform === 'android' ? 'android' : 'other',
    values: points.map((point) => point.byPlatform[platform] ?? 0),
  }));
}

export interface TrendSummary {
  metric: TrendMetric;
  label: string;
  unit: string;
  peak: number;
  last: number;
  firstDate: string;
  lastDate: string;
}

/** Peak / last-day summary shared by the card meta line and the chart legend. */
export function summarizeTrend(points: AnalyticsDailyPoint[], metric: TrendMetric): TrendSummary {
  const series = buildTrendSeries(points, metric);
  const totals =
    metric === 'active'
      ? points.map((point) => (Number.isFinite(point.active) ? point.active : 0))
      : (series[0]?.values ?? []);
  const peak = totals.reduce((max, value) => Math.max(max, value), 0);
  const last = totals.length > 0 ? (totals[totals.length - 1] ?? 0) : 0;
  return {
    metric,
    label: trendMetricLabel(metric),
    unit: trendMetricUnit(metric),
    peak,
    last,
    firstDate: points[0]?.date ?? '',
    lastDate: points[points.length - 1]?.date ?? '',
  };
}

const TREND_WIDTH = 640;
const TREND_HEIGHT = 216;
const TREND_MARGIN = { top: 16, right: 16, bottom: 28, left: 46 };
const TREND_PLOT_WIDTH = TREND_WIDTH - TREND_MARGIN.left - TREND_MARGIN.right;
const TREND_POINTER_GEOMETRY = {
  viewBoxWidth: TREND_WIDTH,
  marginLeft: TREND_MARGIN.left,
  plotWidth: TREND_PLOT_WIDTH,
};

interface TrendChartProps {
  points: AnalyticsDailyPoint[];
  metric: TrendMetric;
  title?: string;
}

/**
 * Hand-rolled inline SVG trend chart (zero dependencies, CSP-safe): multi-line
 * by platform for active devices, single area+line for updates/downloads/checks.
 * Includes pointer tooltip, legend and a <details> data table fallback.
 */
export function TrendChart({ points, metric, title }: TrendChartProps) {
  const [activeIndex, setActiveIndex] = useState<number | null>(null);
  const [tipCenterPx, setTipCenterPx] = useState<number | null>(null);
  const wrapRef = useRef<HTMLDivElement>(null);
  const svgRef = useRef<SVGSVGElement>(null);
  const tipRef = useRef<HTMLDivElement>(null);
  const series = buildTrendSeries(points, metric);
  const totals =
    metric === 'active'
      ? points.map((point) => (Number.isFinite(point.active) ? point.active : 0))
      : (series[0]?.values ?? []);
  const summary = summarizeTrend(points, metric);
  const unit = summary.unit;
  const heading = title ?? `每日${summary.label}趋势`;

  // Clamp the tooltip's center using its measured width so long values never
  // clip past the chart / viewport edge. Runs before paint to avoid flicker.
  useLayoutEffect(() => {
    if (activeIndex === null || points.length === 0) {
      setTipCenterPx(null);
      return;
    }
    const wrap = wrapRef.current;
    const tip = tipRef.current;
    if (!wrap || !tip) return;
    const wrapWidth = wrap.clientWidth;
    const tipWidth = tip.offsetWidth;
    if (wrapWidth <= 0 || tipWidth <= 0) {
      setTipCenterPx(null);
      return;
    }
    const pointX =
      points.length <= 1
        ? TREND_MARGIN.left + TREND_PLOT_WIDTH / 2
        : TREND_MARGIN.left + (activeIndex / (points.length - 1)) * TREND_PLOT_WIDTH;
    const desiredCenter = (pointX / TREND_WIDTH) * wrapWidth;
    const minCenter = tipWidth / 2 + 4;
    const maxCenter = wrapWidth - tipWidth / 2 - 4;
    const lower = Math.min(minCenter, maxCenter);
    const upper = Math.max(minCenter, maxCenter);
    setTipCenterPx(Math.min(Math.max(desiredCenter, lower), upper));
  }, [activeIndex, points, metric]);

  if (points.length === 0) {
    return (
      <div className="chart-block">
        <p className="chart-empty">暂无{summary.label}趋势数据。</p>
      </div>
    );
  }

  const width = TREND_WIDTH;
  const height = TREND_HEIGHT;
  const margin = TREND_MARGIN;
  const plotWidth = TREND_PLOT_WIDTH;
  const plotHeight = height - margin.top - margin.bottom;
  const baseline = margin.top + plotHeight;
  const seriesMax = series.reduce(
    (max, item) => item.values.reduce((inner, value) => Math.max(inner, value), max),
    0,
  );
  const yScaleMax = Math.max(summary.peak, seriesMax, 1);
  const xFor = (index: number): number =>
    points.length <= 1
      ? margin.left + plotWidth / 2
      : margin.left + (index / (points.length - 1)) * plotWidth;
  const yFor = (value: number): number =>
    margin.top + plotHeight * (1 - clamp01(value / yScaleMax));

  const firstDate = summary.firstDate;
  const lastDate = summary.lastDate;
  const ariaLabel =
    `${heading}图：${points.length} 天（${firstDate} 至 ${lastDate}），` +
    `峰值 ${formatCount(summary.peak)} ${unit}，最后一日 ${formatCount(summary.last)} ${unit}；` +
    '可在下方「数据表」读取逐日数值。';

  const xLabelIndexes = Array.from(
    new Set([0, Math.floor((points.length - 1) / 2), points.length - 1]),
  );
  const showDots = points.length <= 62;
  const activePoint = activeIndex !== null ? points[activeIndex] : null;
  const activeX = activeIndex !== null ? xFor(activeIndex) : null;
  const tipLeft =
    activeX !== null
      ? Math.min(88, Math.max(12, (activeX / width) * 100))
      : 50;
  const tipStyle = tipCenterPx !== null ? { left: `${tipCenterPx}px` } : { left: `${tipLeft}%` };

  const handlePointerMove = (event: ReactPointerEvent<HTMLDivElement>) => {
    const svg = svgRef.current;
    const rect = (svg ?? event.currentTarget).getBoundingClientRect();
    if (rect.width <= 0) return;
    setActiveIndex(
      trendPointIndexFromPointer(
        event.clientX,
        rect.left,
        rect.width,
        TREND_POINTER_GEOMETRY,
        points.length,
      ),
    );
  };

  return (
    <div className="chart-block">
      <div
        className="chart-wrap"
        ref={wrapRef}
        onPointerMove={handlePointerMove}
        onPointerLeave={() => setActiveIndex(null)}
      >
        <svg
          ref={svgRef}
          className="trend-svg"
          viewBox={`0 0 ${width} ${height}`}
          role="img"
          aria-label={ariaLabel}
          preserveAspectRatio="xMidYMid meet"
        >
          {[0, 0.5, 1].map((fraction) => {
            const y = margin.top + plotHeight * (1 - fraction);
            return (
              <g key={fraction}>
                <line
                  x1={margin.left}
                  x2={width - margin.right}
                  y1={y}
                  y2={y}
                  className="svg-grid"
                />
                <text x={margin.left - 8} y={y + 3} textAnchor="end" className="chart-axis-text">
                  {formatCount(summary.peak * fraction)}
                </text>
              </g>
            );
          })}
          {xLabelIndexes.map((index) => {
            const x = xFor(index);
            const anchor =
              points.length === 1
                ? 'middle'
                : index === 0
                  ? 'start'
                  : index === points.length - 1
                    ? 'end'
                    : 'middle';
            return (
              <text
                key={`x-${index}`}
                x={x}
                y={height - 8}
                textAnchor={anchor}
                className="chart-axis-text"
              >
                {points[index].date.slice(5)}
              </text>
            );
          })}

          {series.length === 1 && points.length > 1
            ? (() => {
                const coords = series[0].values.map((value, index) => ({
                  x: xFor(index),
                  y: yFor(value),
                }));
                const linePoints = coords
                  .map((point) => `${point.x.toFixed(1)},${point.y.toFixed(1)}`)
                  .join(' ');
                const areaPath =
                  `M ${coords[0].x.toFixed(1)} ${baseline.toFixed(1)} ` +
                  coords.map((point) => `L ${point.x.toFixed(1)} ${point.y.toFixed(1)}`).join(' ') +
                  ` L ${coords[coords.length - 1].x.toFixed(1)} ${baseline.toFixed(1)} Z`;
                return (
                  <g>
                    <path
                      d={areaPath}
                      className={`chart-area tone-fill-${series[0].tone}`}
                    />
                    <polyline
                      points={linePoints}
                      className={`chart-line tone-stroke-${series[0].tone}`}
                    />
                  </g>
                );
              })()
            : null}

          {series.length > 1
            ? series.map((item) => {
                const linePoints = item.values
                  .map(
                    (value, index) =>
                      `${xFor(index).toFixed(1)},${yFor(value).toFixed(1)}`,
                  )
                  .join(' ');
                if (points.length === 1) return null;
                return (
                  <polyline
                    key={item.key}
                    points={linePoints}
                    className={`chart-line tone-stroke-${item.tone}`}
                  />
                );
              })
            : null}

          {showDots
            ? series.map((item) =>
                item.values.map((value, index) => (
                  <circle
                    key={`dot-${item.key}-${points[index].date}`}
                    cx={xFor(index)}
                    cy={yFor(value)}
                    r={series.length > 1 ? 2.2 : 2.6}
                    className={`chart-dot tone-fill-${item.tone}`}
                  />
                )),
              )
            : null}

          {activeX !== null && activePoint ? (
            <g aria-hidden="true">
              <line
                x1={activeX}
                x2={activeX}
                y1={margin.top}
                y2={baseline}
                className="chart-cursor"
              />
              {series.map((item) => {
                const value = item.values[activeIndex ?? 0] ?? 0;
                return (
                  <circle
                    key={`cursor-${item.key}`}
                    cx={activeX}
                    cy={yFor(value)}
                    r={4}
                    className={`chart-cursor-dot tone-fill-${item.tone}`}
                  />
                );
              })}
            </g>
          ) : null}
        </svg>
        {activePoint && activeIndex !== null ? (
          <div
            ref={tipRef}
            className="chart-tip"
            aria-hidden="true"
            style={tipStyle}
          >
            <strong>{activePoint.date}</strong>
            {metric === 'active' ? (
              <>
                <span>
                  合计 {formatCount(totals[activeIndex] ?? 0)} {unit}
                </span>
                {series.map((item) => (
                  <span key={item.key}>
                    {item.label} {formatCount(item.values[activeIndex] ?? 0)}
                  </span>
                ))}
              </>
            ) : (
              <span>
                {formatCount(series[0].values[activeIndex] ?? 0)} {unit}
              </span>
            )}
          </div>
        ) : null}
      </div>
      <div className="chart-legend">
        {series.map((item) => (
          <span className="legend-item" key={item.key}>
            <span className={`legend-line tone-bg-${item.tone}`} aria-hidden="true" />
            {item.label}
          </span>
        ))}
        <span className="legend-peak">
          峰值 {formatCount(summary.peak)} {unit}
        </span>
      </div>
      <details className="chart-table">
        <summary>数据表</summary>
        <div className="table-scroll chart-table-scroll">
          <table>
            <caption className="visually-hidden">
              {heading}逐日数据（{firstDate} 至 {lastDate}）
            </caption>
            <thead>
              <tr>
                <th scope="col">日期</th>
                {series.map((item) => (
                  <th scope="col" key={item.key}>
                    {item.label}
                  </th>
                ))}
                {series.length > 1 ? <th scope="col">合计</th> : null}
              </tr>
            </thead>
            <tbody>
              {points.map((point, index) => (
                <tr key={point.date}>
                  <th scope="row">{point.date}</th>
                  {series.map((item) => (
                    <td key={item.key}>{formatCount(item.values[index] ?? 0)}</td>
                  ))}
                  {series.length > 1 ? <td>{formatCount(totals[index] ?? 0)}</td> : null}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </div>
  );
}

interface AdoptionCurveChartProps {
  adoption: AnalyticsAdoption;
}

/** Inline SVG chart (bars = active installs on that version, line = platform share). */
export function AdoptionCurveChart({ adoption }: AdoptionCurveChartProps) {
  const points = adoption.dailyInstalls;
  if (points.length === 0) {
    return (
      <div className="chart-block">
        <p className="chart-empty">暂无发布后每日采用数据。</p>
      </div>
    );
  }

  const width = 640;
  const height = 220;
  const margin = { top: 18, right: 48, bottom: 36, left: 46 };
  const plotWidth = width - margin.left - margin.right;
  const plotHeight = height - margin.top - margin.bottom;
  const maxInstalls = Math.max(1, ...points.map((point) => point.installs));
  const maxShare = Math.max(0.0001, ...points.map((point) => point.share));
  const step = plotWidth / points.length;
  const barWidth = Math.max(2, Math.min(40, step * 0.62));
  const baseline = margin.top + plotHeight;

  const barGeometry = points.map((point, idx) => {
    const barHeight = (Math.max(0, point.installs) / maxInstalls) * plotHeight;
    const x = margin.left + idx * step + (step - barWidth) / 2;
    return {
      x,
      y: baseline - barHeight,
      height: barHeight,
      width: barWidth,
    };
  });
  const linePoints = points.map((point, idx) => {
    const cx = margin.left + idx * step + step / 2;
    const cy = baseline - (Math.max(0, point.share) / maxShare) * plotHeight;
    return { x: cx, y: cy };
  });
  const polyline = linePoints.map((p) => `${p.x.toFixed(1)},${p.y.toFixed(1)}`).join(' ');
  const pointOffsets = points.map((_, idx) => adoptionDayOffset(adoption, idx));
  const markers = pointOffsets
    .map((offset, idx) => ({ label: offsetMarkerLabel(offset), index: idx }))
    .filter((item): item is { label: string; index: number } => item.label !== null);

  const peakInstalls = Math.max(...points.map((point) => point.installs));
  const versionText = `${versionLabel(adoption.version)}（${platformLabel(adoption.platform)}）`;
  const startOffset = pointOffsets[0];
  const windowNote =
    startOffset !== null && startOffset > 0 ? `（窗口自发布后 D${startOffset} 起）` : '';
  const ariaLabel =
    `${versionText}发布后采用曲线：${points.length} 天数据${windowNote}，最高活跃设备 ${formatCount(peakInstalls)} 台；` +
    `发布后 24 小时占比 ${formatPercent(adoption.share24h)}，7 天占比 ${formatPercent(adoption.share7d)}；` +
    '可在下方「数据表」读取逐日数值。';

  return (
    <div className="chart-block">
      <div className="chart-legend" aria-hidden="true">
        <span className="legend-item">
          <span className="legend-swatch tone-bg-single" />
          活跃设备数（柱）
        </span>
        <span className="legend-item">
          <span className="legend-swatch legend-line-swatch" />
          平台占比（线）
        </span>
        <span className="legend-peak">
          峰值 {formatCount(maxInstalls)} 台 · 占比上限 {formatPercent(maxShare)}
        </span>
      </div>
      <svg
        className="adoption-svg"
        viewBox={`0 0 ${width} ${height}`}
        role="img"
        aria-label={ariaLabel}
        preserveAspectRatio="xMidYMid meet"
      >
        <title>{versionText} 版本采用曲线</title>
        {[0, 0.5, 1].map((fraction) => {
          const y = margin.top + plotHeight * (1 - fraction);
          return (
            <g key={fraction}>
              <line
                x1={margin.left}
                x2={width - margin.right}
                y1={y}
                y2={y}
                className="svg-grid"
              />
              <text x={margin.left - 6} y={y + 4} textAnchor="end" className="svg-axis-label">
                {formatCount(maxInstalls * fraction)}
              </text>
            </g>
          );
        })}
        <text
          x={width - margin.right + 6}
          y={margin.top + 4}
          textAnchor="start"
          className="svg-axis-label"
        >
          {formatPercent(maxShare)}
        </text>
        <text
          x={width - margin.right + 6}
          y={baseline + 4}
          textAnchor="start"
          className="svg-axis-label"
        >
          0%
        </text>
        {barGeometry.map((bar, idx) => (
          <rect
            key={points[idx].date}
            x={bar.x}
            y={bar.y}
            width={bar.width}
            height={bar.height}
            rx={Math.min(3, bar.width / 2)}
            className="svg-bar"
          >
            <title>
              {points[idx].date}：{formatCount(points[idx].installs)} 台 · 占比{' '}
              {formatPercent(points[idx].share)}
            </title>
          </rect>
        ))}
        <polyline points={polyline} className="svg-line" />
        {linePoints.map((point, idx) => (
          <circle
            key={`dot-${points[idx].date}`}
            cx={point.x}
            cy={point.y}
            r={2.6}
            className="svg-dot"
          >
            <title>
              {points[idx].date} 占比 {formatPercent(points[idx].share)}
            </title>
          </circle>
        ))}
        {markers.map((marker) => {
          const point = points[marker.index];
          const x = margin.left + marker.index * step + step / 2;
          return (
            <g key={marker.label}>
              <line
                x1={x}
                x2={x}
                y1={margin.top}
                y2={baseline}
                className="svg-marker-line"
              />
              <text x={x} y={height - 12} textAnchor="middle" className="svg-marker-label">
                {marker.label}
              </text>
              <title>
                {marker.label}（{point.date}）：{formatCount(point.installs)} 台 ·{' '}
                {formatPercent(point.share)}
              </title>
            </g>
          );
        })}
        {points.map((point, idx) => {
          if (offsetMarkerLabel(pointOffsets[idx] ?? null) !== null) return null;
          const only = points.length <= 1 || idx === 0 || idx === points.length - 1;
          if (!only) return null;
          const x = margin.left + idx * step + step / 2;
          return (
            <text
              key={`x-${point.date}`}
              x={x}
              y={height - 12}
              textAnchor="middle"
              className="svg-axis-label"
            >
              {point.date.slice(5)}
            </text>
          );
        })}
      </svg>
      <details className="chart-table">
        <summary>数据表</summary>
        <div className="table-scroll chart-table-scroll">
          <table>
            <caption className="visually-hidden">
              {versionText} 发布后每日采用（相对发布日 D0）
            </caption>
            <thead>
              <tr>
                <th scope="col">相对日</th>
                <th scope="col">日期</th>
                <th scope="col">活跃设备数</th>
                <th scope="col">平台占比</th>
              </tr>
            </thead>
            <tbody>
              {points.map((point, idx) => {
                const offset = pointOffsets[idx];
                return (
                  <tr key={point.date}>
                    <th scope="row">
                      {adoptionRelativeDayLabel(offset === null ? idx : offset)}
                    </th>
                    <td>{point.date}</td>
                    <td>{formatCount(point.installs)}</td>
                    <td>{formatPercent(point.share)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </details>
    </div>
  );
}
