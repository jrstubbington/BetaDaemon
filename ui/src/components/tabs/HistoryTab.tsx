import React, { useState, useEffect, useMemo, useCallback } from 'react';
import { ComposedChart, Area, Bar, Line, Scatter, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine, ReferenceArea } from 'recharts';
import { TrendingUp, AlertTriangle } from 'lucide-react';
import { fetchHistory, deleteExclusion } from '../../api';

/**
 * One merged row of the history chart. Each series (glucose, carbs, insulin,
 * steps, forecast band) writes into the shared per-timestamp row; absent
 * values stay undefined so gaps render as gaps (never 0).
 */
interface HistoryChartPoint {
  timestampMs: number;
  time: string;
  bg?: number;
  carbs?: number;
  insulin?: number;
  steps?: number;
  pred_mean?: number;
  pred_min?: number;
  pred_max?: number;
}
import type { EditableEvent, HistoricalData } from '../../types';
import { EventLogTable } from '../shared/EventLogTable';
import { EventEditModal, EventDeleteConfirmModal } from '../modals/EventEditModal';

// ── History Metrics ─────────────────────────────────────
const HistoryMetrics: React.FC<{ data: HistoricalData }> = ({ data }) => {
  if (!data || !data.bg_readings || data.bg_readings.length === 0) return null;

  const readings = data.bg_readings.map(r => r.value);
  const total = readings.length;

  let inRange = 0, belowRange = 0, aboveRange = 0, sum = 0;
  readings.forEach(bg => {
    if (bg < 70) belowRange++;
    else if (bg > 180) aboveRange++;
    else inRange++;
    sum += bg;
  });

  const tir = (inRange / total) * 100;
  const tbr = (belowRange / total) * 100;
  const tar = (aboveRange / total) * 100;
  const avgBg = sum / total;
  const gmi = 3.31 + (0.02392 * avgBg);
  const meanSqDiff = readings.reduce((acc, val) => acc + Math.pow(val - avgBg, 2), 0) / total;
  const stdDev = Math.sqrt(meanSqDiff);
  const cv = (stdDev / avgBg) * 100;

  return (
    <div className="top-row" style={{ marginBottom: '1.5rem' }}>
      <div className="result-cards" style={{ flex: 1, marginBottom: 0, gridTemplateColumns: 'repeat(auto-fit, minmax(130px, 1fr))' }}>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(16, 185, 129, 0.12), transparent)', borderColor: 'var(--accent-emerald)' }} title="Time In Range (70-180 mg/dL). Goal: >70%">
          <span className="stat-label">Time In Range</span>
          <div className="stat-value">{tir.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(239, 68, 68, 0.12), transparent)', borderColor: 'rgba(239, 68, 68, 0.4)' }} title="Time Below Range (<70 mg/dL). Goal: <4%">
          <span className="stat-label">Time Below</span>
          <div className="stat-value" style={{ color: tbr > 4 ? '#ef4444' : undefined }}>{tbr.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(245, 158, 11, 0.12), transparent)', borderColor: 'var(--accent-secondary)' }} title="Time Above Range (>180 mg/dL). Goal: <25%">
          <span className="stat-label">Time Above</span>
          <div className="stat-value" style={{ color: tar > 25 ? 'var(--accent-secondary)' : undefined }}>{tar.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card highlight" title="Average Glucose">
          <span className="stat-label">Average BG</span>
          <div className="stat-value">{avgBg.toFixed(0)} <span style={{ fontSize: '1rem' }}>mg/dL</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(14, 165, 233, 0.1), transparent)', borderColor: 'var(--accent-tertiary)' }} title="Glucose Management Indicator (eA1C)">
          <span className="stat-label">GMI (eA1C)</span>
          <div className="stat-value">{gmi.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(139, 92, 246, 0.1), transparent)', borderColor: 'rgba(139, 92, 246, 0.4)' }} title="Coefficient of Variation (Glycemic Variability). Goal: <36%">
          <span className="stat-label">Variability (CV)</span>
          <div className="stat-value" style={{ color: cv > 36 ? '#8b5cf6' : undefined }}>{cv.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
      </div>
    </div>
  );
};

// ── Main HistoryTab ─────────────────────────────────────
interface HistoryTabProps {
  theme: string;
  showNotification: (msg: string, type: 'success' | 'error') => void;
  onEventsMutated?: () => void;
}

const HistoryTab: React.FC<HistoryTabProps> = ({ theme, showNotification, onEventsMutated }) => {
  const [historyData, setHistoryData] = useState<HistoricalData | null>(null);
  const [historyHours, setHistoryHours] = useState<number>(24);
  const [isLoading, setIsLoading] = useState(false);
  const [editingEvent, setEditingEvent] = useState<EditableEvent | null>(null);
  const [deletingEvent, setDeletingEvent] = useState<EditableEvent | null>(null);

  const loadHistory = useCallback(async (hours = historyHours) => {
    setIsLoading(true);
    try {
      const data = await fetchHistory(hours);
      setHistoryData(data);
    } catch {
      showNotification('Failed to load historical data', 'error');
    } finally {
      setIsLoading(false);
    }
  }, [historyHours, showNotification]);

  useEffect(() => {
    const run = async () => {
      await loadHistory(historyHours);
    };
    void run();
  }, [loadHistory, historyHours]);

  const handleMutated = async () => {
    await loadHistory(historyHours);
    onEventsMutated?.();
  };

  const preparedData = useMemo(() => {
    if (!historyData) return [];
    const dataMap = new Map<number, HistoryChartPoint>();
    // Shared get-or-create keeps every series merged into one row per
    // timestamp (5-minute-snapped for events/activity).
    const pointAt = (ts: number): HistoryChartPoint => {
      let entry = dataMap.get(ts);
      if (!entry) {
        entry = { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) };
        dataMap.set(ts, entry);
      }
      return entry;
    };

    historyData.bg_readings?.forEach(bg => {
      const ts = new Date(bg.timestamp).getTime();
      pointAt(ts).bg = bg.value;
    });

    historyData.meals?.forEach(m => {
      const roundedTs = Math.round(new Date(m.timestamp).getTime() / 60000) * 60000;
      const entry = pointAt(roundedTs);
      entry.carbs = (entry.carbs || 0) + m.carbs_g;
    });

    historyData.insulin?.forEach(i => {
      const roundedTs = Math.round(new Date(i.timestamp).getTime() / 60000) * 60000;
      const entry = pointAt(roundedTs);
      entry.insulin = (entry.insulin || 0) + i.units;
    });

    // Merge activity (step counts)
    historyData.activity?.forEach(a => {
      const roundedTs = Math.round(new Date(a.timestamp).getTime() / 60000) * 60000;
      const entry = pointAt(roundedTs);
      entry.steps = (entry.steps || 0) + a.steps;
    });

    if (historyData.start_time && historyData.forecast_band) {
      const startMs = new Date(historyData.start_time).getTime();
      historyData.forecast_band.forEach((bucket, idx) => {
        if (bucket.mean > 0) {
          const ts = startMs + (idx * 5 * 60000);
          const entry = pointAt(ts);
          entry.pred_mean = bucket.mean;
          entry.pred_min = bucket.min > 0 ? bucket.min : bucket.mean;
          entry.pred_max = bucket.max > 0 ? bucket.max : bucket.mean;
        }
      });
    }

    return Array.from(dataMap.values()).sort((a, b) => a.timestampMs - b.timestampMs);
  }, [historyData]);

  const exclusionOverlays = useMemo(() => {
    const wins = historyData?.exclusion_windows || [];
    if (wins.length === 0 || preparedData.length === 0) return [];
    const firstMs = preparedData[0].timestampMs;
    const lastMs = preparedData[preparedData.length - 1].timestampMs;
    return wins
      .map((w) => {
        const startMs = new Date(w.start_ts).getTime();
        const endMs = new Date(w.end_ts).getTime();
        if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) return null;
        if (endMs < firstMs || startMs > lastMs) return null;
        const startRow = preparedData.find((d) => d.timestampMs >= startMs) || preparedData[0];
        let endRow = preparedData[preparedData.length - 1];
        for (let i = preparedData.length - 1; i >= 0; i--) {
          if (preparedData[i].timestampMs <= endMs) {
            endRow = preparedData[i];
            break;
          }
        }
        return { ...w, x1: startRow.time, x2: endRow.time };
      })
      .filter((x): x is NonNullable<typeof x> => x !== null);
  }, [historyData, preparedData]);

  return (
    <>
      {/* Sidebar content */}
      <div className="controls-form" data-slot="sidebar">
        <p style={{ color: 'var(--text-muted)' }}>Viewing the last {historyHours} hours of autonomous activity, including all logged meals, boluses, and fingerstick checks.</p>
        <div className="input-group">
          <label>Time Window</label>
          <select value={historyHours} onChange={(e) => setHistoryHours(Number(e.target.value))}>
            <option value={24}>24 Hours</option>
            <option value={48}>48 Hours</option>
            <option value={168}>7 Days</option>
          </select>
        </div>
        <button className="primary" onClick={() => loadHistory(historyHours)} disabled={isLoading}>
          {isLoading ? 'Loading...' : 'Refresh History'}
        </button>
      </div>

      {/* Main panel content */}
      <div className="history-main-column custom-scroll" data-slot="main">
        <section className="glass-panel history-chart-card">
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
            <div style={{ display: 'flex', flexDirection: 'column' }}>
              <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Historical Data View</h2>
              <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                {historyHours}-hour retrospective of blood glucose, meals, and insulin dosing
              </span>
              {exclusionOverlays.length > 0 && (
                <div style={{ display: 'flex', gap: '0.4rem', flexWrap: 'wrap', marginTop: '0.45rem' }}>
                  {exclusionOverlays.map((w) => (
                    <span
                      key={`histtab-excl-badge-${w.id}`}
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: '0.3rem',
                        padding: '0.2rem 0.5rem',
                        borderRadius: '999px',
                        border: '1px solid rgba(245, 158, 11, 0.45)',
                        background: 'rgba(245, 158, 11, 0.12)',
                        color: '#fbbf24',
                        fontSize: '0.7rem',
                        fontWeight: 600,
                      }}
                    >
                      <AlertTriangle size={11} />
                      <span>Excluded: {w.reason.replace('_', ' ')}</span>
                      <button
                        type="button"
                        onClick={async () => {
                          await deleteExclusion(w.id);
                          showNotification('Exclusion window removed', 'success');
                          await handleMutated();
                        }}
                        title="Remove exclusion window"
                        aria-label="Remove exclusion window"
                        style={{ background: 'transparent', border: 'none', color: 'inherit', cursor: 'pointer', padding: 0, lineHeight: 1 }}
                      >
                        ×
                      </button>
                    </span>
                  ))}
                </div>
              )}
            </div>
          </div>

          {!historyData || preparedData.length === 0 ? (
            <div style={{ minHeight: '260px', display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
              <TrendingUp size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
              <p>No historical data available for the last {historyHours} hours.</p>
            </div>
          ) : (
            <>
              <HistoryMetrics data={historyData} />
              <div className="chart-container" style={{ height: '340px', flexShrink: 0, width: '100%' }}>
                <ResponsiveContainer width="100%" height="100%">
                  <ComposedChart data={preparedData} margin={{ top: 20, right: 20, left: -20, bottom: 0 }}>
                    <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)'} />
                    <XAxis dataKey="time" stroke={theme === 'dark' ? '#475569' : '#94a3b8'} fontSize={11} minTickGap={30} />
                    <YAxis yAxisId="bg" stroke={theme === 'dark' ? '#475569' : '#94a3b8'} domain={[0, 'dataMax + 50']} fontSize={11} />
                    <YAxis yAxisId="events" orientation="right" stroke={theme === 'dark' ? '#475569' : '#94a3b8'} domain={[0, 'dataMax + 10']} fontSize={11} hide={true} />
                    <YAxis yAxisId="steps" orientation="right" stroke={theme === 'dark' ? '#475569' : '#94a3b8'} domain={[0, 'dataMax + 100']} fontSize={11} hide={true} />
                    <Tooltip contentStyle={{ backgroundColor: theme === 'dark' ? 'rgba(15, 23, 42, 0.9)' : 'rgba(255, 255, 255, 0.9)', borderRadius: '12px', border: '1px solid var(--border-color)' }} />
                    <ReferenceLine yAxisId="bg" y={120} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                    <ReferenceLine yAxisId="bg" y={90} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                    {exclusionOverlays.map((w) => (
                      <ReferenceArea
                        key={`histtab-excl-${w.id}`}
                        yAxisId="bg"
                        x1={w.x1}
                        x2={w.x2}
                        fill="rgba(245, 158, 11, 0.11)"
                        stroke="rgba(245, 158, 11, 0.35)"
                        strokeDasharray="3 3"
                      />
                    ))}
                    {/* Activity step bars — rendered first so they sit beneath everything */}
                    <Bar yAxisId="steps" dataKey="steps" fill="var(--accent-primary)" fillOpacity={0.15} name="Steps" barSize={4} isAnimationActive={false} />
                    <Area yAxisId="bg" type="monotone" dataKey={['pred_min', 'pred_max'] as unknown as (row: HistoryChartPoint) => [number | undefined, number | undefined]} stroke="none" fill="var(--accent-secondary)" fillOpacity={0.15} name="Historical Forecast Range" isAnimationActive={false} connectNulls={true} />
                    <Line yAxisId="bg" type="monotone" dataKey="pred_mean" stroke="var(--accent-secondary)" strokeWidth={2} dot={false} strokeDasharray="4 4" name="Historical Forecast Mean" isAnimationActive={false} connectNulls={true} />
                    <Line yAxisId="bg" type="monotone" dataKey="bg" stroke="#94a3b8" strokeWidth={3} dot={{ r: 2, fill: '#94a3b8' }} name="Actual Blood Glucose" isAnimationActive={false} connectNulls={true} />
                    <Scatter yAxisId="events" dataKey="carbs" fill="var(--accent-cyan)" name="Carbs (g)" shape="triangle" isAnimationActive={false} />
                    <Scatter yAxisId="events" dataKey="insulin" fill="var(--accent-secondary)" name="Insulin (U)" shape="circle" isAnimationActive={false} />
                  </ComposedChart>
                </ResponsiveContainer>
              </div>
            </>
          )}
        </section>

        {historyData && (
          <EventLogTable data={historyData} onEdit={setEditingEvent} onDelete={setDeletingEvent} />
        )}
      </div>

      {editingEvent && (
        <EventEditModal
          event={editingEvent}
          onClose={() => setEditingEvent(null)}
          onSaved={handleMutated}
          showNotification={showNotification}
        />
      )}
      {deletingEvent && (
        <EventDeleteConfirmModal
          event={deletingEvent}
          onClose={() => setDeletingEvent(null)}
          onDeleted={handleMutated}
          showNotification={showNotification}
        />
      )}
    </>
  );
};

export default HistoryTab;
