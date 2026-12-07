import React, { useState, useEffect, useMemo, useCallback, useRef } from 'react';
import { ComposedChart, Area, Line, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine } from 'recharts';
import { Layers } from 'lucide-react';
import { fetchTrends, isAbortError, type TrendOverlayData } from '../../api';
import useMediaQuery from '../../hooks/useMediaQuery';
import FoodInsightsSection from './FoodInsightsSection';
import { agpTicksForViewport } from './agpTicks';

/** Fields of one AGP chart row the custom tooltip reads. */
interface TrendTooltipDatum {
  label?: string;
  p10?: number;
  p25?: number;
  p50?: number;
  p75?: number;
  p90?: number;
  pred_p50?: number;
}

/** Props Recharts injects into the custom AGP tooltip content. */
interface TrendsTooltipProps {
  active?: boolean;
  payload?: { payload?: TrendTooltipDatum }[];
  theme?: string;
}

/**
 * One AGP chart row. Percentile series stay undefined for unobserved buckets
 * (sparse gaps); individual day traces write into computed `day_<n>` keys.
 */
interface TrendChartEntry {
  minute: number;
  label: string;
  observed_p50: boolean;
  p10?: number;
  p25?: number;
  p50?: number;
  p75?: number;
  p90?: number;
  pred_p50?: number;
  [dayKey: `day_${number}`]: number | undefined;
}

/** The subset of Recharts dot props the sparse-median dot renderer reads. */
interface MedianDotProps {
  cx?: number;
  cy?: number;
  index?: number;
  payload?: { observed_p50?: boolean };
}

interface TrendsTabProps {
  theme: string;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

// Color palette for individual day traces
const DAY_COLORS = [
  '#94a3b8', '#60a5fa', '#34d399', '#fbbf24', '#f87171', '#a78bfa', '#fb923c',
  '#2dd4bf', '#e879f9', '#38bdf8', '#4ade80', '#facc15', '#f472b6', '#818cf8',
];

const TrendsTooltip: React.FC<TrendsTooltipProps> = ({ active, payload, theme }) => {
  if (!active || !payload?.length) return null;
  const d = payload[0]?.payload;
  if (!d) return null;

  return (
    <div style={{
      background: theme === 'dark' ? 'rgba(15, 23, 42, 0.95)' : 'rgba(255, 255, 255, 0.95)',
      borderRadius: '10px',
      border: '1px solid var(--border-color)',
      padding: '10px 14px',
      fontSize: '0.8rem',
      lineHeight: '1.6',
    }}>
      <div style={{ fontWeight: 600, marginBottom: 4, color: 'var(--text-main)' }}>{d.label}</div>
      {d.p50 !== undefined && (
        <>
          <div style={{ color: '#10b981' }}>Median: <b>{d.p50?.toFixed(0)}</b> mg/dL</div>
          <div style={{ color: 'var(--text-muted)' }}>P25–P75: {d.p25?.toFixed(0)}–{d.p75?.toFixed(0)}</div>
          <div style={{ color: 'var(--text-muted)' }}>P10–P90: {d.p10?.toFixed(0)}–{d.p90?.toFixed(0)}</div>
        </>
      )}
      {d.pred_p50 !== undefined && (
        <div style={{ color: '#f59e0b', marginTop: 4 }}>Model Prediction: <b>{d.pred_p50?.toFixed(0)}</b></div>
      )}
    </div>
  );
};

const TrendsTab: React.FC<TrendsTabProps> = ({ theme, showNotification }) => {
  const [trendData, setTrendData] = useState<TrendOverlayData | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [days, setDays] = useState(7);
  const [showDayTraces, setShowDayTraces] = useState(true);
  const [showPredictions, setShowPredictions] = useState(true);
  const trendsAbortRef = useRef<AbortController | null>(null);
  // App-wide mobile breakpoint (< 640px): thins AGP X-axis ticks to 6-hour
  // boundaries so HH:MM labels never collide on 375px-wide screens.
  const isMobileViewport = useMediaQuery('(max-width: 639px)');

  const loadTrends = useCallback(async (signal?: AbortSignal) => {
    const controller = signal ? null : new AbortController();
    if (controller) {
      trendsAbortRef.current?.abort();
      trendsAbortRef.current = controller;
    }
    const activeSignal = signal ?? controller!.signal;
    setIsLoading(true);
    try {
      const data = await fetchTrends(days, activeSignal);
      if (!activeSignal.aborted) {
        setTrendData(data);
      }
    } catch (err: unknown) {
      if (!isAbortError(err) && !activeSignal.aborted) {
        showNotification('Failed to load trend data', 'error');
      }
    } finally {
      if (!activeSignal.aborted) {
        setIsLoading(false);
      }
    }
  }, [days, showNotification]);

  useEffect(() => {
    const controller = new AbortController();
    const run = async () => {
      await loadTrends(controller.signal);
    };
    void run();
    return () => {
      controller.abort();
      trendsAbortRef.current?.abort();
    };
  }, [loadTrends]);

  // Detect whether observations are sparse/gapped (e.g., fingersticks with multi-hour voids)
  // and build linear chart series without cubic/monotone spline overshoot or cross-void bridges.
  const { chartData, isSparse } = useMemo(() => {
    if (!trendData?.bands) return { chartData: [], isSparse: false };

    const bands = trendData.bands;
    let observedBuckets = 0;
    let currentGap = 0;
    let maxGap = 0;
    for (const b of bands) {
      if (b.count > 0) {
        observedBuckets++;
        if (currentGap > maxGap) maxGap = currentGap;
        currentGap = 0;
      } else {
        currentGap++;
      }
    }
    if (currentGap > maxGap) maxGap = currentGap;

    const sparse = observedBuckets < bands.length * 0.5 || maxGap > 12;
    const MAX_LINEAR_BRIDGE = 24; // 24 * 5m = 2 hours max bridge on sparse charts

    const bridgeShortGaps = (raw: (number | undefined)[]): (number | undefined)[] => {
      if (!sparse) return raw;
      const out = [...raw];
      let prevIdx = -1;
      for (let i = 0; i < raw.length; i++) {
        if (raw[i] !== undefined) {
          if (prevIdx >= 0) {
            const gap = i - prevIdx;
            if (gap > 1 && gap <= MAX_LINEAR_BRIDGE) {
              const v0 = raw[prevIdx]!;
              const v1 = raw[i]!;
              for (let k = prevIdx + 1; k < i; k++) {
                out[k] = v0 + ((k - prevIdx) / gap) * (v1 - v0);
              }
            }
          }
          prevIdx = i;
        }
      }
      return out;
    };

    const p10Series = bridgeShortGaps(bands.map((b) => (b.count > 0 ? b.p10 : undefined)));
    const p25Series = bridgeShortGaps(bands.map((b) => (b.count > 0 ? b.p25 : undefined)));
    const p50Series = bridgeShortGaps(bands.map((b) => (b.count > 0 ? b.p50 : undefined)));
    const p75Series = bridgeShortGaps(bands.map((b) => (b.count > 0 ? b.p75 : undefined)));
    const p90Series = bridgeShortGaps(bands.map((b) => (b.count > 0 ? b.p90 : undefined)));

    const daySeries: Record<number, (number | undefined)[]> = {};
    if (showDayTraces && trendData.day_traces) {
      trendData.day_traces.forEach((trace, dayIdx) => {
        const rawDay = bands.map((_, i) => {
          const point = trace.points.find((p) => Math.floor(p.minute / 5) === i);
          return point ? point.bg : undefined;
        });
        daySeries[dayIdx] = bridgeShortGaps(rawDay);
      });
    }

    const built = bands.map((bucket, i) => {
      const entry: TrendChartEntry = {
        minute: bucket.minute,
        label: bucket.label,
        observed_p50: bucket.count > 0,
        p10: p10Series[i],
        p25: p25Series[i],
        p50: p50Series[i],
        p75: p75Series[i],
        p90: p90Series[i],
      };

      if (showPredictions && trendData.prediction_bands?.[i]?.count > 0) {
        entry.pred_p50 = trendData.prediction_bands[i].p50;
      }

      if (showDayTraces && trendData.day_traces) {
        trendData.day_traces.forEach((_, dayIdx) => {
          const val = daySeries[dayIdx]?.[i];
          if (val !== undefined) {
            entry[`day_${dayIdx}`] = val;
          }
        });
      }

      return entry;
    });

    return { chartData: built, isSparse: sparse };
  }, [trendData, showDayTraces, showPredictions]);

  // Explicit tick array (not CSS clipping): Recharts never renders skipped labels.
  const agpTicks = useMemo(
    () => agpTicksForViewport(isMobileViewport, chartData.map((entry) => entry.label)),
    [isMobileViewport, chartData]
  );

  // Overall stats across all blocks
  const overallStats = useMemo(() => {
    if (!trendData?.event_summary) return null;
    let totalTIR = 0, totalTBR = 0, totalTAR = 0, count = 0;
    trendData.event_summary.forEach(s => {
      totalTIR += s.tir;
      totalTBR += s.tbr;
      totalTAR += s.tar;
      count++;
    });
    return count > 0 ? {
      tir: totalTIR / count,
      tbr: totalTBR / count,
      tar: totalTAR / count,
    } : null;
  }, [trendData]);

  return (
    <div className="custom-scroll" style={{ display: 'flex', flexDirection: 'column', height: '100%', overflowY: 'auto', paddingRight: '4px' }}>
      {/* Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.95rem', gap: '0.75rem', flexWrap: 'wrap' }}>
        <div style={{ display: 'flex', flexDirection: 'column' }}>
          <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.3rem', margin: 0 }}>
            Ambulatory Glucose Profile
          </h2>
          <span className="tabular-nums" style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
            {days}-day overlay — {trendData?.day_traces?.length ?? 0} days of data · Percentile bands with model prediction comparison
          </span>
        </div>
        <div style={{ display: 'flex', gap: '0.65rem', alignItems: 'center', flexWrap: 'wrap' }}>
          <select
            value={days}
            onChange={(e) => setDays(Number(e.target.value))}
            style={{
              padding: '0.42rem 0.75rem',
              background: 'var(--bg-inset)',
              border: '1px solid var(--border-subtle)',
              borderRadius: '8px',
              color: 'var(--text-main)',
              fontSize: '0.84rem',
              fontWeight: 600,
            }}
          >
            <option value={3}>3 Days</option>
            <option value={7}>7 Days</option>
            <option value={14}>14 Days</option>
            <option value={30}>30 Days</option>
          </select>
          <label style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.76rem', color: 'var(--text-muted)', cursor: 'pointer', whiteSpace: 'nowrap' }}>
            <input type="checkbox" checked={showDayTraces} onChange={(e) => setShowDayTraces(e.target.checked)} />
            Day traces
          </label>
          <label style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.76rem', color: 'var(--text-muted)', cursor: 'pointer', whiteSpace: 'nowrap' }}>
            <input type="checkbox" checked={showPredictions} onChange={(e) => setShowPredictions(e.target.checked)} />
            Model overlay
          </label>
          <button type="button" className="btn-primary" onClick={() => loadTrends()} disabled={isLoading} style={{ fontSize: '0.8rem', padding: '0.45rem 0.95rem' }}>
            {isLoading ? 'Loading...' : 'Refresh'}
          </button>
        </div>
      </div>

      {/* Overall TIR Metrics */}
      {overallStats && (
        <div className="result-cards" style={{ marginBottom: '0.9rem', gridTemplateColumns: 'repeat(3, 1fr)' }}>
          <div className="stat-card">
            <span className="stat-label">Time In Range</span>
            <div className="stat-value" style={{ fontSize: '1.5rem', color: overallStats.tir >= 70 ? 'var(--status-ok)' : 'var(--status-warn)' }}>{overallStats.tir.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
          </div>
          <div className="stat-card">
            <span className="stat-label">Time Below Range</span>
            <div className="stat-value" style={{ fontSize: '1.5rem', color: overallStats.tbr > 4 ? 'var(--status-crit)' : undefined }}>{overallStats.tbr.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
          </div>
          <div className="stat-card">
            <span className="stat-label">Time Above Range</span>
            <div className="stat-value" style={{ fontSize: '1.5rem', color: overallStats.tar > 25 ? 'var(--status-warn)' : undefined }}>{overallStats.tar.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
          </div>
        </div>
      )}

      {!trendData || chartData.length === 0 ? (
        <div style={{ minHeight: '220px', display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
          <Layers size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
          <p>{isLoading ? 'Loading trend data...' : 'No trend data available. Need at least 2 days of CGM data.'}</p>
        </div>
      ) : (
        <>
          {/* AGP Chart */}
          <div className="chart-container" style={{ height: '360px', flexShrink: 0, width: '100%' }}>
            <ResponsiveContainer width="100%" height="100%">
              <ComposedChart data={chartData} margin={{ top: 20, right: 20, left: -20, bottom: 0 }}>
                <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)'} />
                <XAxis
                  dataKey="label"
                  stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                  fontSize={11}
                  ticks={agpTicks}
                  tickFormatter={(val) => val}
                />
                <YAxis
                  stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                  domain={[40, 300]}
                  fontSize={11}
                  ticks={[40, 70, 100, 130, 180, 250, 300]}
                />
                <Tooltip content={<TrendsTooltip theme={theme} />} />

                {/* Target range */}
                <ReferenceLine y={180} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                <ReferenceLine y={70} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                <ReferenceLine y={120} stroke="var(--accent-emerald)" strokeOpacity={0.15} strokeDasharray="4 4" />

                {/* P10–P90 band (outer, lightest) */}
                <Area type={isSparse ? 'linear' : 'monotone'} dataKey="p90" stroke="none" fill="none" isAnimationActive={false} connectNulls={!isSparse} />
                <Area type={isSparse ? 'linear' : 'monotone'} dataKey="p10" stroke="none" fill="var(--accent-cyan)" fillOpacity={0.06} isAnimationActive={false} connectNulls={!isSparse} />

                {/* P25–P75 band (inner, medium) */}
                <Area type={isSparse ? 'linear' : 'monotone'} dataKey="p75" stroke="none" fill="none" isAnimationActive={false} connectNulls={!isSparse} />
                <Area type={isSparse ? 'linear' : 'monotone'} dataKey="p25" stroke="none" fill="var(--accent-cyan)" fillOpacity={0.12} isAnimationActive={false} connectNulls={!isSparse} />

                {/* Individual day traces */}
                {showDayTraces && trendData.day_traces?.map((trace, dayIdx) => (
                  <Line
                    key={`day_${dayIdx}`}
                    type={isSparse ? 'linear' : 'monotone'}
                    dataKey={`day_${dayIdx}`}
                    stroke={DAY_COLORS[dayIdx % DAY_COLORS.length]}
                    strokeWidth={1}
                    strokeOpacity={0.3}
                    dot={false}
                    isAnimationActive={false}
                    connectNulls={!isSparse}
                    name={trace.date}
                  />
                ))}

                {/* Model prediction median (dashed amber) */}
                {showPredictions && (
                  <Line
                    type={isSparse ? 'linear' : 'monotone'}
                    dataKey="pred_p50"
                    stroke="#f59e0b"
                    strokeWidth={2.5}
                    strokeDasharray="6 3"
                    dot={false}
                    isAnimationActive={false}
                    connectNulls={!isSparse}
                    name="Model Prediction"
                  />
                )}

                {/* Median line (bold green) */}
                <Line
                  type={isSparse ? 'linear' : 'monotone'}
                  dataKey="p50"
                  stroke="#10b981"
                  strokeWidth={3}
                  dot={
                    isSparse
                      ? (props: MedianDotProps) =>
                          props?.payload?.observed_p50 ? (
                            <circle
                              key={`dot-${props.index}`}
                              cx={props.cx}
                              cy={props.cy}
                              r={3.5}
                              fill="#10b981"
                              stroke="var(--bg-surface)"
                              strokeWidth={1.5}
                            />
                          ) : (
                            <g key={`empty-${props.index}`} />
                          )
                      : false
                  }
                  isAnimationActive={false}
                  connectNulls={!isSparse}
                  name="Median (P50)"
                />
              </ComposedChart>
            </ResponsiveContainer>
          </div>

          {/* Legend */}
          <div style={{
            display: 'flex', gap: '1.5rem', justifyContent: 'center', padding: '0.5rem 0',
            fontSize: '0.75rem', color: 'var(--text-muted)', flexWrap: 'wrap',
          }}>
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
              <span style={{ width: 20, height: 3, background: '#10b981', display: 'inline-block', borderRadius: 2 }} /> Median (P50)
            </span>
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
              <span style={{ width: 20, height: 10, background: 'var(--accent-cyan)', opacity: 0.25, display: 'inline-block', borderRadius: 2 }} /> P25–P75
            </span>
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
              <span style={{ width: 20, height: 10, background: 'var(--accent-cyan)', opacity: 0.1, display: 'inline-block', borderRadius: 2 }} /> P10–P90
            </span>
            {showPredictions && (
              <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
                <span style={{ width: 20, height: 0, borderTop: '2px dashed #f59e0b', display: 'inline-block' }} /> Model Prediction
              </span>
            )}
            {showDayTraces && (
              <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
                <span style={{ width: 20, height: 1, background: '#94a3b8', opacity: 0.4, display: 'inline-block' }} /> Individual Days
              </span>
            )}
          </div>

          {/* Time-of-Day Event Summary Grid */}
          {trendData.event_summary && (
            <div style={{
              display: 'grid',
              gridTemplateColumns: 'repeat(4, 1fr)',
              gap: '0.75rem',
              marginTop: '0.5rem',
            }}>
              {trendData.event_summary.map((s, i) => (
                <div key={i} className="tabular-nums" style={{
                  background: 'var(--bg-inset)',
                  borderRadius: '10px',
                  padding: '0.7rem 0.9rem',
                  border: `1px solid ${s.tbr > 4 ? 'var(--status-crit-border)' : 'var(--border-subtle)'}`,
                }}>
                  <div style={{ fontWeight: 600, fontSize: '0.85rem', color: 'var(--text-main)', marginBottom: '0.4rem' }}>
                    {s.block}
                    <span style={{ fontWeight: 400, fontSize: '0.7rem', color: 'var(--text-muted)', marginLeft: '0.4rem' }}>
                      {s.start_hour}:00–{s.end_hour}:00
                    </span>
                  </div>
                  <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '0.25rem', fontSize: '0.75rem' }}>
                    <span style={{ color: 'var(--text-muted)' }}>
                      Carbs: <b style={{ color: 'var(--accent-cyan)' }}>{s.avg_carbs.toFixed(0)}g</b>/day
                    </span>
                    <span style={{ color: 'var(--text-muted)' }}>
                      Insulin: <b style={{ color: 'var(--accent-secondary)' }}>{s.avg_insulin.toFixed(1)}U</b>/day
                    </span>
                    <span style={{ color: '#10b981' }}>
                      TIR: <b>{s.tir.toFixed(0)}%</b>
                    </span>
                    <span style={{ color: s.tbr > 4 ? '#ef4444' : 'var(--text-muted)' }}>
                      TBR: <b>{s.tbr.toFixed(0)}%</b>
                    </span>
                  </div>
                </div>
              ))}
            </div>
          )}
        </>
      )}

      <FoodInsightsSection theme={theme} showNotification={showNotification} />
    </div>
  );
};

export default TrendsTab;
