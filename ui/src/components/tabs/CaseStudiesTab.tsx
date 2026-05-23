import React, { useState, useEffect, useCallback } from 'react';
import {
  ComposedChart, Line, XAxis, YAxis, CartesianGrid, Tooltip,
  ResponsiveContainer, ReferenceLine, ReferenceArea, ReferenceDot
} from 'recharts';
import { RefreshCw, Utensils, Syringe, AlertTriangle } from 'lucide-react';
import { fetchCaseStudies } from '../../api';

interface MealEvent { stepIndex: number; carbsG: number; }
interface BolusEvent { stepIndex: number; units: number; }

interface CaseStudyWindow {
  windowIndex: number;
  label: string;
  contextBGs: number[];
  actualBGs: number[];
  predictions: number[];
  rmse: number;
  clarkeZoneA: number;
  cgegaAccurate: number;
  cgegaBenign: number;
  cgegaHypoAcc: number;
  cgegaEuAcc: number;
  cgegaHyperAcc: number;
  hasMeal: boolean;
  hasCorrection: boolean;
  mealEvents: MealEvent[];
  bolusEvents: BolusEvent[];
}

interface CaseStudyResponse {
  modelName: string;
  windows: CaseStudyWindow[];
}

const CaseStudiesTab: React.FC<{ theme: string }> = ({ theme }) => {
  const [data, setData] = useState<CaseStudyResponse | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const loadData = useCallback(async () => {
    setIsLoading(true);
    setError(null);
    try {
      const result = await fetchCaseStudies();
      setData(result);
    } catch (e: any) {
      setError(e.message || 'Failed to load case studies');
    } finally {
      setIsLoading(false);
    }
  }, []);

  useEffect(() => {
    loadData();
  }, [loadData]);

  if (isLoading) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', gap: '1.5rem' }}>
        <div className="loader-spinner" />
        <p style={{ color: 'var(--text-muted)', fontFamily: 'var(--font-title)' }}>
          Running model evaluation across case study windows...
        </p>
        <p style={{ color: 'var(--text-muted)', fontSize: '0.8rem', opacity: 0.6 }}>
          This may take a few seconds
        </p>
      </div>
    );
  }

  if (error) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', gap: '1rem' }}>
        <AlertTriangle size={40} style={{ color: 'var(--accent-secondary)' }} />
        <p style={{ color: 'var(--text-muted)' }}>{error}</p>
        <button className="quick-action-btn" onClick={loadData} style={{ width: 'auto', padding: '0.5rem 1.5rem' }}>
          <RefreshCw size={16} /> Retry
        </button>
      </div>
    );
  }

  if (!data || !data.windows || data.windows.length === 0) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', gap: '1rem' }}>
        <p style={{ color: 'var(--text-muted)' }}>No case study data available yet. Need at least 12 hours of history.</p>
      </div>
    );
  }

  // Aggregate stats
  const avgRMSE = data.windows.reduce((s, w) => s + w.rmse, 0) / data.windows.length;
  const avgClarke = data.windows.reduce((s, w) => s + w.clarkeZoneA, 0) / data.windows.length;
  const avgCGEGA = data.windows.reduce((s, w) => s + w.cgegaAccurate, 0) / data.windows.length;
  const mealWindows = data.windows.filter(w => w.hasMeal);
  const fastingWindows = data.windows.filter(w => !w.hasMeal && !w.hasCorrection);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem', height: '100%', overflow: 'auto' }} className="custom-scroll">
      {/* Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexShrink: 0 }}>
        <div>
          <h2 style={{ margin: 0, fontFamily: 'var(--font-title)', fontSize: '1.5rem' }}>
            Case Study Evaluation
          </h2>
          <p style={{ margin: '0.25rem 0 0', color: 'var(--text-muted)', fontSize: '0.85rem' }}>
            {data.modelName} — {data.windows.length} evaluation windows from last 48 hours
          </p>
        </div>
        <button
          className="quick-action-btn"
          onClick={loadData}
          style={{ width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem' }}
          disabled={isLoading}
        >
          <RefreshCw size={14} /> Re-evaluate
        </button>
      </div>

      {/* Aggregate Stats */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(140px, 1fr))', gap: '0.75rem', flexShrink: 0 }}>
        <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
          <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>Avg RMSE</div>
          <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: avgRMSE < 20 ? '#34d399' : avgRMSE < 35 ? '#f59e0b' : '#ef4444' }}>
            {avgRMSE.toFixed(1)}
          </div>
          <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)' }}>mg/dL</div>
        </div>
        <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
          <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>Clarke Zone A</div>
          <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: avgClarke > 85 ? '#34d399' : avgClarke > 70 ? '#f59e0b' : '#ef4444' }}>
            {avgClarke.toFixed(0)}%
          </div>
        </div>
        <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
          <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>CG-EGA Accurate</div>
          <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: avgCGEGA > 80 ? '#34d399' : avgCGEGA > 60 ? '#f59e0b' : '#ef4444' }}>
            {avgCGEGA.toFixed(0)}%
          </div>
        </div>
        <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
          <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>Meal Windows</div>
          <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)' }}>
            {mealWindows.length}
          </div>
        </div>
        <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
          <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>Fasting Windows</div>
          <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)' }}>
            {fastingWindows.length}
          </div>
        </div>
      </div>

      {/* Case Study Cards */}
      <div style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem' }}>
        {data.windows.map((win) => (
          <CaseStudyCard key={win.windowIndex} window={win} theme={theme} />
        ))}
      </div>
    </div>
  );
};

const CaseStudyCard: React.FC<{ window: CaseStudyWindow; theme: string }> = ({ window: win, theme }) => {
  // Build chart data: context BGs (negative time) + eval window (positive time)
  const chartData = React.useMemo(() => {
    const data: any[] = [];

    // Context phase (negative time indices)
    win.contextBGs.forEach((bg, i) => {
      const timeMin = (i - win.contextBGs.length) * 5;
      data.push({
        time: timeMin,
        timeLabel: `${timeMin}`,
        contextBG: bg > 0 ? bg : undefined,
      });
    });

    // Eval phase (positive time indices)
    const maxLen = Math.max(win.actualBGs.length, win.predictions.length);
    for (let i = 0; i < maxLen; i++) {
      const timeMin = i * 5;
      data.push({
        time: timeMin,
        timeLabel: `+${timeMin}`,
        actualBG: win.actualBGs[i] > 0 ? win.actualBGs[i] : undefined,
        predictedBG: win.predictions[i] > 0 ? win.predictions[i] : undefined,
      });
    }

    return data;
  }, [win]);

  // Compute meal and bolus marker positions for reference dots
  const mealMarkers = win.mealEvents?.map(e => ({
    time: e.stepIndex * 5,
    label: `${e.carbsG.toFixed(0)}g`,
    carbsG: e.carbsG,
  })) || [];

  const bolusMarkers = win.bolusEvents?.map(e => ({
    time: e.stepIndex * 5,
    label: `${e.units.toFixed(1)}U`,
    units: e.units,
  })) || [];

  const getLabelColor = () => {
    if (win.label.includes('Fasting')) return 'rgba(139, 92, 246, 0.8)';
    if (win.label.includes('Correction')) return 'rgba(245, 158, 11, 0.8)';
    if (win.label.includes('Postprandial')) return 'rgba(45, 212, 191, 0.8)';
    return 'rgba(14, 165, 233, 0.8)';
  };

  const getRMSEColor = (rmse: number) => {
    if (rmse < 20) return '#34d399';
    if (rmse < 35) return '#f59e0b';
    return '#ef4444';
  };

  return (
    <div className="glass-panel" style={{ padding: '1.25rem' }}>
      {/* Header row */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '1rem', flexWrap: 'wrap', gap: '0.5rem' }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
          <span style={{
            padding: '0.25rem 0.75rem',
            borderRadius: '20px',
            fontSize: '0.75rem',
            fontWeight: 700,
            background: getLabelColor(),
            color: '#fff',
          }}>
            {win.label}
          </span>
          {win.hasMeal && (
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)' }}>
              <Utensils size={12} /> {win.mealEvents?.reduce((s, e) => s + e.carbsG, 0).toFixed(0)}g carbs
            </span>
          )}
          {win.hasCorrection && (
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)' }}>
              <Syringe size={12} /> {win.bolusEvents?.reduce((s, e) => s + e.units, 0).toFixed(1)}U insulin
            </span>
          )}
        </div>
        <div style={{ display: 'flex', gap: '1rem', fontSize: '0.75rem', fontWeight: 700 }}>
          <span>
            RMSE: <span style={{ color: getRMSEColor(win.rmse), fontSize: '0.9rem' }}>{win.rmse.toFixed(1)}</span>
          </span>
          <span style={{ color: 'var(--text-muted)' }}>
            Clarke A: {win.clarkeZoneA.toFixed(0)}%
          </span>
          <span style={{ color: 'var(--text-muted)' }}>
            CG-EGA: {win.cgegaAccurate.toFixed(0)}%
          </span>
        </div>
      </div>

      {/* Chart */}
      <div style={{ height: 220, width: '100%' }}>
        <ResponsiveContainer width="100%" height="100%">
          <ComposedChart data={chartData} margin={{ top: 10, right: 10, left: -20, bottom: 0 }}>
            <CartesianGrid
              strokeDasharray="3 3"
              vertical={false}
              stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(0,0,0,0.04)'}
            />
            <XAxis
              dataKey="time"
              stroke="var(--text-muted)"
              fontSize={10}
              tickFormatter={(v: number) => v === 0 ? 'T₀' : v < 0 ? `${v}m` : `+${v}m`}
              minTickGap={30}
            />
            <YAxis
              domain={[40, 'dataMax + 30']}
              stroke="var(--text-muted)"
              fontSize={10}
            />
            <Tooltip
              contentStyle={{
                background: theme === 'dark' ? 'rgba(15, 23, 42, 0.95)' : 'rgba(255, 255, 255, 0.95)',
                borderRadius: '10px',
                border: '1px solid var(--border-color)',
                backdropFilter: 'blur(8px)',
                fontSize: '0.8rem',
              }}
              formatter={(value: any, name: string) => [
                `${Number(value).toFixed(0)} mg/dL`,
                name === 'contextBG' ? 'Context' : name === 'actualBG' ? 'Actual CGM' : 'Predicted'
              ]}
              labelFormatter={(v: number) => v === 0 ? 'Prediction Start (T₀)' : v < 0 ? `Context ${v} min` : `T₀ + ${v} min`}
            />

            {/* Reference bands */}
            <ReferenceArea y1={70} y2={180} fill={theme === 'dark' ? 'rgba(52,211,153,0.03)' : 'rgba(52,211,153,0.05)'} />
            <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="6 4" />
            <ReferenceLine y={70} stroke="rgba(239,68,68,0.3)" strokeDasharray="6 4" />
            <ReferenceLine x={0} stroke="rgba(255,255,255,0.15)" strokeDasharray="4 4" label="" />

            {/* Meal event markers */}
            {mealMarkers.map((m, i) => (
              <ReferenceDot key={`meal-${i}`} x={m.time} y={40} r={0}>
                <label position="top" />
              </ReferenceDot>
            ))}

            {/* Context BG (grey, dimmed) */}
            <Line
              type="monotone"
              dataKey="contextBG"
              stroke={theme === 'dark' ? 'rgba(148,163,184,0.4)' : 'rgba(100,116,139,0.4)'}
              strokeWidth={1.5}
              dot={false}
              connectNulls
              isAnimationActive={false}
              name="contextBG"
            />

            {/* Actual CGM (solid white) */}
            <Line
              type="monotone"
              dataKey="actualBG"
              stroke={theme === 'dark' ? 'rgba(255,255,255,0.85)' : 'rgba(15,23,42,0.85)'}
              strokeWidth={2}
              dot={{ r: 1, fill: theme === 'dark' ? 'rgba(255,255,255,0.6)' : 'rgba(15,23,42,0.6)' }}
              connectNulls
              isAnimationActive={false}
              name="actualBG"
            />

            {/* Predicted BG (cyan) */}
            <Line
              type="monotone"
              dataKey="predictedBG"
              stroke="var(--accent-cyan)"
              strokeWidth={2.5}
              dot={false}
              connectNulls
              isAnimationActive={false}
              name="predictedBG"
              filter="drop-shadow(0 0 4px var(--glow-cyan))"
            />

            {/* Meal markers as reference lines */}
            {mealMarkers.map((m, i) => (
              <ReferenceLine
                key={`meal-line-${i}`}
                x={m.time}
                stroke="rgba(45,212,191,0.5)"
                strokeDasharray="3 3"
                label={{ value: `🍽 ${m.label}`, position: 'top', fontSize: 9, fill: 'rgba(45,212,191,0.8)' }}
              />
            ))}

            {/* Bolus markers as reference lines */}
            {bolusMarkers.map((b, i) => (
              <ReferenceLine
                key={`bolus-line-${i}`}
                x={b.time}
                stroke="rgba(251,191,36,0.5)"
                strokeDasharray="3 3"
                label={{ value: `💉 ${b.label}`, position: 'insideTopRight', fontSize: 9, fill: 'rgba(251,191,36,0.8)' }}
              />
            ))}
          </ComposedChart>
        </ResponsiveContainer>
      </div>

      {/* Per-zone CG-EGA breakdown */}
      <div style={{ display: 'flex', gap: '1.5rem', marginTop: '0.75rem', fontSize: '0.72rem', color: 'var(--text-muted)', fontWeight: 600, flexWrap: 'wrap' }}>
        <span>Hypo Acc: <span style={{ color: win.cgegaHypoAcc > 70 ? '#34d399' : '#ef4444' }}>{win.cgegaHypoAcc > 0 ? `${win.cgegaHypoAcc.toFixed(0)}%` : 'N/A'}</span></span>
        <span>Euglycemic Acc: <span style={{ color: win.cgegaEuAcc > 70 ? '#34d399' : '#f59e0b' }}>{win.cgegaEuAcc > 0 ? `${win.cgegaEuAcc.toFixed(0)}%` : 'N/A'}</span></span>
        <span>Hyper Acc: <span style={{ color: win.cgegaHyperAcc > 70 ? '#34d399' : '#f59e0b' }}>{win.cgegaHyperAcc > 0 ? `${win.cgegaHyperAcc.toFixed(0)}%` : 'N/A'}</span></span>
        <span>Benign: <span style={{ color: 'var(--text-main)' }}>{win.cgegaBenign.toFixed(0)}%</span></span>
      </div>
    </div>
  );
};

export default CaseStudiesTab;
