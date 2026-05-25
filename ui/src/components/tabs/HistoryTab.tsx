import React, { useState, useEffect, useMemo } from 'react';
import { ComposedChart, Area, Bar, Line, Scatter, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine } from 'recharts';
import { TrendingUp } from 'lucide-react';
import { fetchHistory } from '../../api';
import type { HistoricalData } from '../../types';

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
}

const HistoryTab: React.FC<HistoryTabProps> = ({ theme, showNotification }) => {
  const [historyData, setHistoryData] = useState<HistoricalData | null>(null);
  const [isLoading, setIsLoading] = useState(false);

  const loadHistory = async () => {
    setIsLoading(true);
    try {
      const data = await fetchHistory(24);
      setHistoryData(data);
    } catch {
      showNotification('Failed to load historical data', 'error');
    } finally {
      setIsLoading(false);
    }
  };

  useEffect(() => { loadHistory(); }, []);

  const preparedData = useMemo(() => {
    if (!historyData) return [];
    const dataMap = new Map<number, any>();

    historyData.bg_readings?.forEach(bg => {
      const ts = new Date(bg.timestamp).getTime();
      if (!dataMap.has(ts)) dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(ts).bg = bg.value;
    });

    historyData.meals?.forEach(m => {
      const roundedTs = Math.round(new Date(m.timestamp).getTime() / 60000) * 60000;
      if (!dataMap.has(roundedTs)) dataMap.set(roundedTs, { timestampMs: roundedTs, time: new Date(roundedTs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(roundedTs).carbs = (dataMap.get(roundedTs).carbs || 0) + m.carbs_g;
    });

    historyData.insulin?.forEach(i => {
      const roundedTs = Math.round(new Date(i.timestamp).getTime() / 60000) * 60000;
      if (!dataMap.has(roundedTs)) dataMap.set(roundedTs, { timestampMs: roundedTs, time: new Date(roundedTs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(roundedTs).insulin = (dataMap.get(roundedTs).insulin || 0) + i.units;
    });

    // Merge activity (step counts)
    historyData.activity?.forEach(a => {
      const roundedTs = Math.round(new Date(a.timestamp).getTime() / 60000) * 60000;
      if (!dataMap.has(roundedTs)) dataMap.set(roundedTs, { timestampMs: roundedTs, time: new Date(roundedTs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(roundedTs).steps = (dataMap.get(roundedTs).steps || 0) + a.steps;
    });

    if (historyData.start_time && historyData.forecast_band) {
      const startMs = new Date(historyData.start_time).getTime();
      historyData.forecast_band.forEach((bucket, idx) => {
        if (bucket.mean > 0) {
          const ts = startMs + (idx * 5 * 60000);
          if (!dataMap.has(ts)) dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
          const entry = dataMap.get(ts);
          entry.pred_mean = bucket.mean;
          entry.pred_min = bucket.min > 0 ? bucket.min : bucket.mean;
          entry.pred_max = bucket.max > 0 ? bucket.max : bucket.mean;
        }
      });
    }

    return Array.from(dataMap.values()).sort((a, b) => a.timestampMs - b.timestampMs);
  }, [historyData]);

  return (
    <>
      {/* Sidebar content */}
      <div className="controls-form" data-slot="sidebar">
        <p style={{ color: 'var(--text-muted)' }}>Viewing the last 24 hours of autonomous activity, including all logged meals and insulin injections.</p>
        <button className="primary" onClick={loadHistory} disabled={isLoading}>
          {isLoading ? 'Loading...' : 'Refresh History'}
        </button>
      </div>

      {/* Main panel content */}
      <div style={{ display: 'flex', flexDirection: 'column', height: '100%' }} data-slot="main">
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
          <div style={{ display: 'flex', flexDirection: 'column' }}>
            <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Historical Data View</h2>
            <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
              24-hour retrospective of blood glucose, meals, and insulin dosing
            </span>
          </div>
        </div>

        {!historyData || preparedData.length === 0 ? (
          <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
            <TrendingUp size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
            <p>No historical data available for the last 24 hours.</p>
          </div>
        ) : (
          <>
            <HistoryMetrics data={historyData} />
            <div className="chart-container" style={{ flex: 1, minHeight: '400px', width: '100%' }}>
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
                  {/* Activity step bars — rendered first so they sit beneath everything */}
                  <Bar yAxisId="steps" dataKey="steps" fill="var(--accent-primary)" fillOpacity={0.15} name="Steps" barSize={4} isAnimationActive={false} />
                  <Area yAxisId="bg" type="monotone" dataKey={['pred_min', 'pred_max'] as any} stroke="none" fill="var(--accent-secondary)" fillOpacity={0.15} name="Historical Forecast Range" isAnimationActive={false} connectNulls={true} />
                  <Line yAxisId="bg" type="monotone" dataKey="pred_mean" stroke="var(--accent-secondary)" strokeWidth={2} dot={false} strokeDasharray="4 4" name="Historical Forecast Mean" isAnimationActive={false} connectNulls={true} />
                  <Line yAxisId="bg" type="monotone" dataKey="bg" stroke="#94a3b8" strokeWidth={3} dot={{ r: 2, fill: '#94a3b8' }} name="Actual Blood Glucose" isAnimationActive={false} connectNulls={true} />
                  <Scatter yAxisId="events" dataKey="carbs" fill="var(--accent-cyan)" name="Carbs (g)" shape="triangle" />
                  <Scatter yAxisId="events" dataKey="insulin" fill="var(--accent-secondary)" name="Insulin (U)" shape="circle" />
                </ComposedChart>
              </ResponsiveContainer>
            </div>
          </>
        )}
      </div>
    </>
  );
};

export default HistoryTab;
