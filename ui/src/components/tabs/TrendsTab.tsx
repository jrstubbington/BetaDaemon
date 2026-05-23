import React, { useState, useEffect, useMemo } from 'react';
import { ComposedChart, Area, Line, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine } from 'recharts';
import { Layers } from 'lucide-react';
import { fetchTrends } from '../../api';

interface TrendBucket {
  minute: number;
  label: string;
  p10: number;
  p25: number;
  p50: number;
  p75: number;
  p90: number;
  count: number;
}

interface DayTracePoint {
  minute: number;
  bg: number;
}

interface DayTrace {
  date: string;
  points: DayTracePoint[];
}

interface EventSummary {
  block: string;
  start_hour: number;
  end_hour: number;
  avg_carbs: number;
  avg_insulin: number;
  total_carbs: number;
  total_insulin: number;
  meal_count: number;
  insulin_count: number;
  day_count: number;
  tir: number;
  tbr: number;
  tar: number;
}

interface TrendOverlayData {
  days: number;
  bands: TrendBucket[];
  day_traces: DayTrace[];
  prediction_bands: TrendBucket[];
  event_summary: EventSummary[];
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

const TrendsTab: React.FC<TrendsTabProps> = ({ theme, showNotification }) => {
  const [trendData, setTrendData] = useState<TrendOverlayData | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [days, setDays] = useState(7);
  const [showDayTraces, setShowDayTraces] = useState(true);
  const [showPredictions, setShowPredictions] = useState(true);

  const loadTrends = async () => {
    setIsLoading(true);
    try {
      const data = await fetchTrends(days);
      setTrendData(data);
    } catch {
      showNotification('Failed to load trend data', 'error');
    } finally {
      setIsLoading(false);
    }
  };

  useEffect(() => { loadTrends(); }, [days]);

  // Build chart data from 288 five-minute buckets
  const chartData = useMemo(() => {
    if (!trendData?.bands) return [];

    return trendData.bands.map((bucket, i) => {
      const entry: any = {
        minute: bucket.minute,
        label: bucket.label,
        // Percentile values
        p10: bucket.count > 0 ? bucket.p10 : undefined,
        p25: bucket.count > 0 ? bucket.p25 : undefined,
        p50: bucket.count > 0 ? bucket.p50 : undefined,
        p75: bucket.count > 0 ? bucket.p75 : undefined,
        p90: bucket.count > 0 ? bucket.p90 : undefined,
      };

      // Model prediction median
      if (showPredictions && trendData.prediction_bands?.[i]?.count > 0) {
        entry.pred_p50 = trendData.prediction_bands[i].p50;
      }

      // Individual day BG values (snap to nearest 5-min bucket)
      if (showDayTraces) {
        trendData.day_traces?.forEach((trace, dayIdx) => {
          const point = trace.points.find(p => Math.floor(p.minute / 5) === i);
          if (point) {
            entry[`day_${dayIdx}`] = point.bg;
          }
        });
      }

      return entry;
    });
  }, [trendData, showDayTraces, showPredictions]);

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

  const CustomTooltip = ({ active, payload }: any) => {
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

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%' }}>
      {/* Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1rem' }}>
        <div style={{ display: 'flex', flexDirection: 'column' }}>
          <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>
            Ambulatory Glucose Profile
          </h2>
          <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
            {days}-day overlay — {trendData?.day_traces?.length ?? 0} days of data • Percentile bands with model prediction comparison
          </span>
        </div>
        <div style={{ display: 'flex', gap: '0.75rem', alignItems: 'center' }}>
          <select
            value={days}
            onChange={(e) => setDays(Number(e.target.value))}
            style={{
              padding: '0.4rem 0.8rem',
              background: 'rgba(255,255,255,0.05)',
              border: '1px solid var(--border-color)',
              borderRadius: '8px',
              color: 'var(--text-main)',
              fontSize: '0.85rem',
            }}
          >
            <option value={3}>3 Days</option>
            <option value={7}>7 Days</option>
            <option value={14}>14 Days</option>
            <option value={30}>30 Days</option>
          </select>
          <label style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)', cursor: 'pointer', whiteSpace: 'nowrap' }}>
            <input type="checkbox" checked={showDayTraces} onChange={(e) => setShowDayTraces(e.target.checked)} />
            Day traces
          </label>
          <label style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)', cursor: 'pointer', whiteSpace: 'nowrap' }}>
            <input type="checkbox" checked={showPredictions} onChange={(e) => setShowPredictions(e.target.checked)} />
            Model overlay
          </label>
          <button className="primary" onClick={loadTrends} disabled={isLoading} style={{ fontSize: '0.8rem', padding: '0.4rem 1rem' }}>
            {isLoading ? 'Loading...' : 'Refresh'}
          </button>
        </div>
      </div>

      {/* Overall TIR Metrics */}
      {overallStats && (
        <div className="result-cards" style={{ marginBottom: '1rem', gridTemplateColumns: 'repeat(3, 1fr)' }}>
          <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(16, 185, 129, 0.12), transparent)', borderColor: 'var(--accent-emerald)' }}>
            <span className="stat-label">Time In Range</span>
            <div className="stat-value" style={{ fontSize: '1.5rem' }}>{overallStats.tir.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
          </div>
          <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(239, 68, 68, 0.12), transparent)', borderColor: 'rgba(239, 68, 68, 0.4)' }}>
            <span className="stat-label">Time Below Range</span>
            <div className="stat-value" style={{ fontSize: '1.5rem', color: overallStats.tbr > 4 ? '#ef4444' : undefined }}>{overallStats.tbr.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
          </div>
          <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(245, 158, 11, 0.12), transparent)', borderColor: 'var(--accent-secondary)' }}>
            <span className="stat-label">Time Above Range</span>
            <div className="stat-value" style={{ fontSize: '1.5rem', color: overallStats.tar > 25 ? 'var(--accent-secondary)' : undefined }}>{overallStats.tar.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
          </div>
        </div>
      )}

      {!trendData || chartData.length === 0 ? (
        <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
          <Layers size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
          <p>{isLoading ? 'Loading trend data...' : 'No trend data available. Need at least 2 days of CGM data.'}</p>
        </div>
      ) : (
        <>
          {/* AGP Chart */}
          <div className="chart-container" style={{ flex: 1, minHeight: '350px', width: '100%' }}>
            <ResponsiveContainer width="100%" height="100%">
              <ComposedChart data={chartData} margin={{ top: 20, right: 20, left: -20, bottom: 0 }}>
                <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)'} />
                <XAxis
                  dataKey="label"
                  stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                  fontSize={11}
                  interval={23}
                  tickFormatter={(val) => val}
                />
                <YAxis
                  stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                  domain={[40, 300]}
                  fontSize={11}
                  ticks={[40, 70, 100, 130, 180, 250, 300]}
                />
                <Tooltip content={<CustomTooltip />} />

                {/* Target range */}
                <ReferenceLine y={180} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                <ReferenceLine y={70} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                <ReferenceLine y={120} stroke="var(--accent-emerald)" strokeOpacity={0.15} strokeDasharray="4 4" />

                {/* P10–P90 band (outer, lightest) */}
                <Area type="monotone" dataKey="p90" stroke="none" fill="none" isAnimationActive={false} connectNulls />
                <Area type="monotone" dataKey="p10" stroke="none" fill="var(--accent-cyan)" fillOpacity={0.06} isAnimationActive={false} connectNulls />

                {/* P25–P75 band (inner, medium) */}
                <Area type="monotone" dataKey="p75" stroke="none" fill="none" isAnimationActive={false} connectNulls />
                <Area type="monotone" dataKey="p25" stroke="none" fill="var(--accent-cyan)" fillOpacity={0.12} isAnimationActive={false} connectNulls />

                {/* Individual day traces */}
                {showDayTraces && trendData.day_traces?.map((trace, dayIdx) => (
                  <Line
                    key={`day_${dayIdx}`}
                    type="monotone"
                    dataKey={`day_${dayIdx}`}
                    stroke={DAY_COLORS[dayIdx % DAY_COLORS.length]}
                    strokeWidth={1}
                    strokeOpacity={0.3}
                    dot={false}
                    isAnimationActive={false}
                    connectNulls
                    name={trace.date}
                  />
                ))}

                {/* Model prediction median (dashed amber) */}
                {showPredictions && (
                  <Line
                    type="monotone"
                    dataKey="pred_p50"
                    stroke="#f59e0b"
                    strokeWidth={2.5}
                    strokeDasharray="6 3"
                    dot={false}
                    isAnimationActive={false}
                    connectNulls
                    name="Model Prediction"
                  />
                )}

                {/* Median line (bold green) */}
                <Line
                  type="monotone"
                  dataKey="p50"
                  stroke="#10b981"
                  strokeWidth={3}
                  dot={false}
                  isAnimationActive={false}
                  connectNulls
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
                <div key={i} style={{
                  background: 'var(--surface-secondary)',
                  borderRadius: '10px',
                  padding: '0.75rem 1rem',
                  border: `1px solid ${s.tbr > 4 ? 'rgba(239, 68, 68, 0.3)' : 'var(--border-color)'}`,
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
    </div>
  );
};

export default TrendsTab;
