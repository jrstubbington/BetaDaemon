import React, { useState, useEffect, useCallback } from 'react';
import { BarChart, Bar, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, Cell, ComposedChart, Line, ReferenceLine } from 'recharts';

interface AblationResult {
  id: number;
  studyId: string;
  configName: string;
  description: string;
  extRef: string;
  evalRmse: number;
  params: number[];
  divergence: Record<string, number>;
  predictions: number[];
}

interface AblationProgress {
  running: boolean;
  totalConfigs: number;
  completedNum: number;
  currentConfig: string;
  results: {
    configName: string;
    rmse: number;
    deltaRmse: number;
    deltaPct: number;
  }[];
}

const API = 'http://localhost:8080';

const COLORS = {
  production: '#2dd4bf',
  improved: '#34d399',
  degraded: '#fbbf24',
  severe: '#ef4444',
  baseline: '#8b5cf6',
  neutral: '#94a3b8',
};

function getBarColor(configName: string, delta: number): string {
  if (configName === 'All Features (Production)') return COLORS.production;
  if (configName === 'Baseline Dalla Man') return COLORS.baseline;
  if (delta < -1) return COLORS.improved;
  if (delta > 5) return COLORS.severe;
  if (delta > 1) return COLORS.degraded;
  return COLORS.neutral;
}

const AblationTab: React.FC = () => {
  const [results, setResults] = useState<AblationResult[]>([]);
  const [progress, setProgress] = useState<AblationProgress | null>(null);
  const [isRunning, setIsRunning] = useState(false);
  const [isStarting, setIsStarting] = useState(false);
  const [selectedConfig, setSelectedConfig] = useState<string | null>(null);
  const [view, setView] = useState<'chart' | 'table' | 'heatmap'>('chart');
  const [elapsedSec, setElapsedSec] = useState(0);

  const loadResults = useCallback(async () => {
    try {
      const res = await fetch(`${API}/api/ablation/results`);
      if (res.ok) {
        const data = await res.json();
        setResults(data || []);
      }
    } catch { /* silent */ }
  }, []);

  const pollProgress = useCallback(async () => {
    try {
      const res = await fetch(`${API}/api/ablation/progress`);
      if (res.ok) {
        const data: AblationProgress = await res.json();
        setProgress(data);
        setIsRunning(data.running);
        return data.running;
      }
    } catch { /* silent */ }
    return false;
  }, []);

  useEffect(() => {
    loadResults();
    pollProgress();
  }, []);

  // Poll while running — 1.5s for fast feedback
  useEffect(() => {
    if (!isRunning && !isStarting) return;
    const interval = setInterval(async () => {
      const stillRunning = await pollProgress();
      if (stillRunning) {
        setIsStarting(false); // backend confirmed it's running
      }
      if (!stillRunning && !isStarting) {
        clearInterval(interval);
        loadResults();
      }
    }, 1500);
    return () => clearInterval(interval);
  }, [isRunning, isStarting, pollProgress, loadResults]);

  // Elapsed time counter while running
  useEffect(() => {
    if (!isRunning && !isStarting) { setElapsedSec(0); return; }
    const t = setInterval(() => setElapsedSec(s => s + 1), 1000);
    return () => clearInterval(t);
  }, [isRunning, isStarting]);

  const startStudy = async (fresh = false) => {
    setIsStarting(true);
    setIsRunning(true);
    setElapsedSec(0);
    // Show synthetic "starting" progress immediately
    setProgress({
      running: true,
      totalConfigs: 24,
      completedNum: 0,
      currentConfig: 'Initializing optimizer...',
      results: [],
    });
    try {
      const url = fresh ? `${API}/api/ablation/run?fresh=true` : `${API}/api/ablation/run`;
      await fetch(url, { method: 'POST' });
      // Immediately poll to get real data
      pollProgress();
    } catch {
      setIsStarting(false);
      setIsRunning(false);
    }
  };

  // Derived data
  const productionRMSE = results.find(r => r.configName === 'All Features (Production)')?.evalRmse || 0;
  const chartData = results
    .map(r => ({
      name: r.configName.replace('w/o ', '').replace('All Features (Production)', 'Production').replace('Baseline Dalla Man', 'Baseline'),
      fullName: r.configName,
      rmse: r.evalRmse,
      delta: r.evalRmse - productionRMSE,
      deltaPct: productionRMSE > 0 ? ((r.evalRmse - productionRMSE) / productionRMSE * 100) : 0,
      description: r.description,
      extRef: r.extRef,
    }))
    .sort((a, b) => b.delta - a.delta);

  // Heatmap data: divergence for each config
  const heatmapConfigs = results.filter(r => r.divergence && Object.keys(r.divergence).length > 0);
  const paramNames = heatmapConfigs.length > 0 ? Object.keys(heatmapConfigs[0].divergence) : [];

  const selectedResult = results.find(r => r.configName === selectedConfig);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem', height: '100%', overflow: 'auto' }} className="custom-scroll">
      {/* Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: '1rem' }}>
        <div>
          <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.5rem', margin: 0 }}>
            Ablation Study
          </h2>
          <p style={{ color: 'var(--text-muted)', fontSize: '0.85rem', marginTop: '0.25rem' }}>
            Leave-one-out feature validation • {results.length} configurations evaluated
          </p>
        </div>
        <div style={{ display: 'flex', gap: '0.5rem' }}>
          <button
            onClick={() => startStudy(false)}
            disabled={isRunning}
            style={{
              padding: '0.6rem 1.25rem', borderRadius: '12px', border: 'none',
              background: isRunning ? 'rgba(255,255,255,0.05)' : 'var(--gradient-brand)',
              color: isRunning ? 'var(--text-muted)' : '#fff', fontWeight: 700,
              cursor: isRunning ? 'not-allowed' : 'pointer', fontSize: '0.85rem',
              transition: 'all 0.3s',
            }}
          >
            {isRunning ? '⏳ Running...' : results.length > 0 ? '▶ Resume Study' : '▶ Run Study'}
          </button>
          {results.length > 0 && !isRunning && (
            <button
              onClick={() => startStudy(true)}
              style={{
                padding: '0.6rem 1rem', borderRadius: '12px',
                border: '1px solid var(--border-color)', background: 'transparent',
                color: 'var(--text-muted)', fontWeight: 600, cursor: 'pointer', fontSize: '0.85rem',
              }}
            >
              🔄 Fresh Start
            </button>
          )}
        </div>
      </div>

      {/* Progress Bar — shows immediately on click */}
      {(isRunning || isStarting) && progress && (
        <div style={{
          padding: '1rem 1.25rem', borderRadius: '16px',
          background: 'linear-gradient(180deg, rgba(45, 212, 191, 0.08), transparent)',
          border: '1px solid rgba(45, 212, 191, 0.2)',
        }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: '0.5rem' }}>
            <span style={{ color: 'var(--text-main)', fontWeight: 700, fontSize: '0.85rem' }}>
              {progress.currentConfig}
            </span>
            <span style={{ color: 'var(--text-muted)', fontSize: '0.85rem', fontVariantNumeric: 'tabular-nums' }}>
              {progress.completedNum} / {progress.totalConfigs} • {Math.floor(elapsedSec / 60)}:{(elapsedSec % 60).toString().padStart(2, '0')}
            </span>
          </div>
          <div style={{
            height: '6px', borderRadius: '3px', background: 'rgba(255,255,255,0.06)', overflow: 'hidden',
          }}>
            <div style={{
              height: '100%', borderRadius: '3px',
              background: 'var(--gradient-brand)',
              width: `${progress.totalConfigs > 0 ? (progress.completedNum / progress.totalConfigs * 100) : 0}%`,
              transition: 'width 0.5s ease',
            }} />
          </div>
          {/* Live results ticker */}
          {progress.results && progress.results.length > 0 && (
            <div style={{ marginTop: '0.75rem', display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
              {progress.results.slice(-5).map((r, i) => (
                <span key={i} style={{
                  padding: '0.25rem 0.6rem', borderRadius: '8px', fontSize: '0.7rem', fontWeight: 600,
                  background: r.deltaRmse > 1 ? 'rgba(251, 191, 36, 0.15)' : 'rgba(52, 211, 153, 0.15)',
                  color: r.deltaRmse > 1 ? '#fbbf24' : '#34d399',
                  border: `1px solid ${r.deltaRmse > 1 ? 'rgba(251, 191, 36, 0.3)' : 'rgba(52, 211, 153, 0.3)'}`,
                }}>
                  {r.configName.replace('w/o ', '')} {r.deltaRmse >= 0 ? '+' : ''}{r.deltaRmse.toFixed(1)}
                </span>
              ))}
            </div>
          )}
        </div>
      )}

      {/* View Toggle */}
      {results.length > 0 && (
        <div style={{ display: 'flex', gap: '4px', background: 'rgba(0,0,0,0.15)', padding: '4px', borderRadius: '12px', alignSelf: 'flex-start' }}>
          {(['chart', 'table', 'heatmap'] as const).map(v => (
            <button key={v} onClick={() => setView(v)} style={{
              padding: '0.5rem 1rem', borderRadius: '8px', border: 'none',
              background: view === v ? 'var(--panel-bg)' : 'transparent',
              color: view === v ? 'var(--text-main)' : 'var(--text-muted)',
              fontWeight: 700, fontSize: '0.8rem', cursor: 'pointer',
              boxShadow: view === v ? '0 2px 8px rgba(0,0,0,0.2)' : 'none',
              textTransform: 'capitalize',
            }}>
              {v === 'chart' ? '📊 ΔRMSE Chart' : v === 'table' ? '📋 Results Table' : '🔥 Divergence'}
            </button>
          ))}
        </div>
      )}

      {/* ΔRMSE Bar Chart */}
      {view === 'chart' && chartData.length > 0 && (
        <div style={{ flex: 1, minHeight: '400px' }}>
          <ResponsiveContainer width="100%" height="100%">
            <BarChart data={chartData} layout="vertical" margin={{ top: 5, right: 30, left: 10, bottom: 5 }}>
              <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" horizontal={false} />
              <XAxis type="number" stroke="var(--text-muted)" tick={{ fontSize: 11 }}
                label={{ value: 'ΔRMSE (mg/dL)', position: 'insideBottom', offset: -5, fill: 'var(--text-muted)', fontSize: 11 }} />
              <YAxis type="category" dataKey="name" width={140} stroke="var(--text-muted)"
                tick={{ fontSize: 10, fill: 'var(--text-muted)' }} />
              <Tooltip
                contentStyle={{
                  background: 'rgba(15, 23, 42, 0.95)', backdropFilter: 'blur(12px)',
                  border: '1px solid rgba(255,255,255,0.1)', borderRadius: '12px', fontSize: '0.8rem',
                  color: '#f8fafc',
                }}
                itemStyle={{ color: '#f8fafc' }}
                labelStyle={{ color: '#f8fafc', fontWeight: 700, marginBottom: '4px' }}
                cursor={{ fill: 'rgba(255,255,255,0.05)' }}
                formatter={(value: any, _name: any, props: any) => {
                  const item = props.payload;
                  return [`ΔRMSE: ${value >= 0 ? '+' : ''}${value.toFixed(2)} mg/dL (${item.deltaPct >= 0 ? '+' : ''}${item.deltaPct.toFixed(1)}%)`, item.description];
                }}
                labelFormatter={(label) => label}
              />
              <ReferenceLine x={0} stroke="var(--accent-cyan)" strokeWidth={2} strokeDasharray="4 4" />
              <Bar dataKey="delta" radius={[0, 4, 4, 0]} cursor="pointer"
                onClick={(data: any) => setSelectedConfig(data.fullName)}>
                {chartData.map((entry, index) => (
                  <Cell key={index} fill={getBarColor(entry.fullName, entry.delta)} fillOpacity={0.85} />
                ))}
              </Bar>
            </BarChart>
          </ResponsiveContainer>
        </div>
      )}

      {/* Results Table */}
      {view === 'table' && results.length > 0 && (
        <div style={{ flex: 1, overflow: 'auto' }} className="custom-scroll">
          <table style={{ width: '100%', borderCollapse: 'separate', borderSpacing: '0 4px', fontSize: '0.8rem' }}>
            <thead>
              <tr>
                {['Configuration', 'Ext', 'RMSE', 'ΔRMSE', 'Δ%', 'Description'].map(h => (
                  <th key={h} style={{
                    textAlign: 'left', padding: '0.6rem 0.75rem', color: 'var(--text-muted)',
                    fontWeight: 800, textTransform: 'uppercase', letterSpacing: '0.05em', fontSize: '0.7rem',
                    borderBottom: '1px solid var(--border-color)', position: 'sticky', top: 0,
                    background: 'var(--bg-color)', zIndex: 1,
                  }}>{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {results.sort((a, b) => a.evalRmse - b.evalRmse).map((r, i) => {
                const delta = r.evalRmse - productionRMSE;
                const deltaPct = productionRMSE > 0 ? (delta / productionRMSE * 100) : 0;
                const isProduction = r.configName === 'All Features (Production)';
                const isBaseline = r.configName === 'Baseline Dalla Man';
                return (
                  <tr key={i} onClick={() => setSelectedConfig(r.configName)}
                    style={{
                      cursor: 'pointer',
                      background: selectedConfig === r.configName ? 'rgba(45, 212, 191, 0.08)' : 'transparent',
                      transition: 'background 0.2s',
                    }}
                    onMouseEnter={e => (e.currentTarget.style.background = 'rgba(255,255,255,0.03)')}
                    onMouseLeave={e => (e.currentTarget.style.background = selectedConfig === r.configName ? 'rgba(45, 212, 191, 0.08)' : 'transparent')}
                  >
                    <td style={{ padding: '0.6rem 0.75rem', fontWeight: isProduction ? 800 : 600, color: isProduction ? 'var(--accent-cyan)' : isBaseline ? '#8b5cf6' : 'var(--text-main)' }}>
                      {r.configName}
                    </td>
                    <td style={{ padding: '0.6rem 0.75rem', color: 'var(--text-muted)', fontFamily: 'monospace', fontSize: '0.7rem' }}>
                      {r.extRef || '—'}
                    </td>
                    <td style={{ padding: '0.6rem 0.75rem', fontVariantNumeric: 'tabular-nums', fontWeight: 700 }}>
                      {r.evalRmse.toFixed(2)}
                    </td>
                    <td style={{
                      padding: '0.6rem 0.75rem', fontVariantNumeric: 'tabular-nums', fontWeight: 700,
                      color: isProduction ? 'var(--text-muted)' : delta > 1 ? '#fbbf24' : delta < -1 ? '#34d399' : 'var(--text-muted)',
                    }}>
                      {isProduction ? '—' : `${delta >= 0 ? '+' : ''}${delta.toFixed(2)}`}
                    </td>
                    <td style={{
                      padding: '0.6rem 0.75rem', fontVariantNumeric: 'tabular-nums',
                      color: isProduction ? 'var(--text-muted)' : delta > 1 ? '#fbbf24' : delta < -1 ? '#34d399' : 'var(--text-muted)',
                    }}>
                      {isProduction ? '—' : `${deltaPct >= 0 ? '+' : ''}${deltaPct.toFixed(1)}%`}
                    </td>
                    <td style={{ padding: '0.6rem 0.75rem', color: 'var(--text-muted)', maxWidth: '300px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {r.description}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {/* Parameter Divergence Heatmap */}
      {view === 'heatmap' && heatmapConfigs.length > 0 && (
        <div style={{ flex: 1, overflow: 'auto' }} className="custom-scroll">
          <p style={{ color: 'var(--text-muted)', fontSize: '0.8rem', marginBottom: '0.75rem' }}>
            How much each learned parameter shifts when a feature is disabled. Large shifts indicate the optimizer is compensating for missing physics.
          </p>
          <div style={{ overflowX: 'auto' }}>
            <table style={{ borderCollapse: 'collapse', fontSize: '0.7rem', minWidth: '100%' }}>
              <thead>
                <tr>
                  <th style={{ padding: '0.4rem 0.6rem', textAlign: 'left', color: 'var(--text-muted)', fontWeight: 800, fontSize: '0.65rem', position: 'sticky', left: 0, background: 'var(--bg-color)', zIndex: 2 }}>Config</th>
                  {paramNames.map(p => (
                    <th key={p} style={{
                      padding: '0.4rem 0.5rem', textAlign: 'center', color: 'var(--text-muted)',
                      fontWeight: 700, fontSize: '0.6rem', writingMode: 'vertical-rl', transform: 'rotate(180deg)',
                      maxWidth: '30px', whiteSpace: 'nowrap',
                    }}>{p.split(' (')[0]}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {heatmapConfigs.filter(r => r.configName !== 'All Features (Production)').map((r, i) => (
                  <tr key={i}>
                    <td style={{
                      padding: '0.4rem 0.6rem', fontWeight: 600, whiteSpace: 'nowrap',
                      color: r.configName === 'Baseline Dalla Man' ? '#8b5cf6' : 'var(--text-main)',
                      position: 'sticky', left: 0, background: 'var(--bg-color)', zIndex: 1,
                      fontSize: '0.7rem',
                    }}>
                      {r.configName.replace('w/o ', '')}
                    </td>
                    {paramNames.map(p => {
                      const val = r.divergence[p] || 0;
                      const abs = Math.abs(val);
                      const intensity = Math.min(abs / 50, 1);
                      const bg = val > 0
                        ? `rgba(251, 191, 36, ${intensity * 0.6})`
                        : val < 0
                          ? `rgba(56, 189, 248, ${intensity * 0.6})`
                          : 'transparent';
                      return (
                        <td key={p} title={`${p}: ${val >= 0 ? '+' : ''}${val.toFixed(1)}%`} style={{
                          padding: '0.3rem', textAlign: 'center', background: bg,
                          color: abs > 20 ? '#fff' : 'var(--text-muted)',
                          fontWeight: abs > 20 ? 700 : 400, fontVariantNumeric: 'tabular-nums',
                          borderRadius: '2px', fontSize: '0.65rem', minWidth: '36px',
                        }}>
                          {abs > 0.5 ? `${val > 0 ? '+' : ''}${val.toFixed(0)}` : '·'}
                        </td>
                      );
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Selected Config Detail Panel */}
      {selectedResult && (
        <div style={{
          padding: '1.25rem', borderRadius: '16px',
          border: '1px solid var(--border-color)', background: 'rgba(0,0,0,0.1)',
        }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '1rem' }}>
            <div>
              <h3 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.1rem', margin: 0 }}>
                {selectedResult.configName}
              </h3>
              <p style={{ color: 'var(--text-muted)', fontSize: '0.8rem', marginTop: '0.25rem' }}>
                {selectedResult.description} {selectedResult.extRef && `• ${selectedResult.extRef}`}
              </p>
            </div>
            <button onClick={() => setSelectedConfig(null)} style={{
              background: 'transparent', border: 'none', color: 'var(--text-muted)',
              cursor: 'pointer', fontSize: '1.2rem', padding: '0.25rem',
            }}>✕</button>
          </div>

          {/* Stats row */}
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(3, 1fr)', gap: '0.75rem', marginBottom: '1rem' }}>
            <div className="stat-card" style={{ padding: '1rem' }}>
              <span className="stat-label" style={{ fontSize: '0.65rem' }}>RMSE</span>
              <div style={{ fontFamily: 'var(--font-title)', fontSize: '1.5rem', fontWeight: 800, color: 'var(--text-main)' }}>
                {selectedResult.evalRmse.toFixed(2)}
              </div>
            </div>
            <div className="stat-card" style={{ padding: '1rem' }}>
              <span className="stat-label" style={{ fontSize: '0.65rem' }}>ΔRMSE</span>
              <div style={{
                fontFamily: 'var(--font-title)', fontSize: '1.5rem', fontWeight: 800,
                color: (selectedResult.evalRmse - productionRMSE) > 1 ? '#fbbf24' : (selectedResult.evalRmse - productionRMSE) < -1 ? '#34d399' : 'var(--text-main)',
              }}>
                {(selectedResult.evalRmse - productionRMSE) >= 0 ? '+' : ''}{(selectedResult.evalRmse - productionRMSE).toFixed(2)}
              </div>
            </div>
            <div className="stat-card" style={{ padding: '1rem' }}>
              <span className="stat-label" style={{ fontSize: '0.65rem' }}>Top Divergence</span>
              <div style={{ fontFamily: 'var(--font-title)', fontSize: '0.85rem', fontWeight: 700, color: 'var(--text-main)' }}>
                {selectedResult.divergence && Object.entries(selectedResult.divergence)
                  .sort((a, b) => Math.abs(b[1]) - Math.abs(a[1]))
                  .slice(0, 1)
                  .map(([k, v]) => `${k.split(' (')[0]} ${v >= 0 ? '+' : ''}${v.toFixed(0)}%`)[0] || '—'}
              </div>
            </div>
          </div>

          {/* Prediction overlay */}
          {selectedResult.predictions && selectedResult.predictions.length > 0 && (
            <div style={{ height: '200px' }}>
              <p style={{ color: 'var(--text-muted)', fontSize: '0.75rem', marginBottom: '0.5rem', fontWeight: 600 }}>
                Prediction Overlay (First Case Study)
              </p>
              <ResponsiveContainer width="100%" height="100%">
                <ComposedChart data={selectedResult.predictions.map((bg, i) => ({ time: i * 5, bg }))} margin={{ top: 5, right: 5, left: -25, bottom: 0 }}>
                  <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" vertical={false} />
                  <XAxis dataKey="time" stroke="var(--text-muted)" tick={{ fontSize: 10 }} tickFormatter={(v: number) => `${v}m`} />
                  <YAxis domain={['dataMin - 10', 'dataMax + 10']} stroke="var(--text-muted)" tick={{ fontSize: 10 }} />
                  <Tooltip
                    contentStyle={{ background: 'rgba(15, 23, 42, 0.95)', border: '1px solid rgba(255,255,255,0.1)', borderRadius: '8px', fontSize: '0.75rem', color: '#f8fafc' }}
                    itemStyle={{ color: '#f8fafc' }}
                    labelStyle={{ color: '#f8fafc', fontWeight: 700 }}
                    formatter={(value: any) => [`${Number(value).toFixed(0)} mg/dL`, 'Predicted BG']}
                    labelFormatter={(label) => `T+${label} min`}
                  />
                  <ReferenceLine y={70} stroke="rgba(239,68,68,0.3)" strokeDasharray="3 3" />
                  <ReferenceLine y={180} stroke="rgba(250,204,21,0.2)" strokeDasharray="3 3" />
                  <Line type="monotone" dataKey="bg" stroke="var(--accent-cyan)" strokeWidth={2} dot={false} />
                </ComposedChart>
              </ResponsiveContainer>
            </div>
          )}
        </div>
      )}

      {/* Empty state */}
      {results.length === 0 && !isRunning && (
        <div style={{
          flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center',
          justifyContent: 'center', color: 'var(--text-muted)', gap: '1rem',
        }}>
          <div style={{ fontSize: '3rem' }}>🧪</div>
          <h3 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', margin: 0 }}>
            No Ablation Data Yet
          </h3>
          <p style={{ maxWidth: '400px', textAlign: 'center', lineHeight: 1.5, fontSize: '0.9rem' }}>
            Run a leave-one-out ablation study to evaluate how much each physiological extension
            contributes to your model's predictive accuracy.
          </p>
          <button onClick={() => startStudy(true)} style={{
            padding: '0.75rem 2rem', borderRadius: '14px', border: 'none',
            background: 'var(--gradient-brand)', color: '#fff', fontWeight: 800,
            fontSize: '1rem', cursor: 'pointer',
          }}>
            ▶ Run Ablation Study
          </button>
        </div>
      )}
    </div>
  );
};

export default AblationTab;
