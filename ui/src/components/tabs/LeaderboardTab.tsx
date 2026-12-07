import React from 'react';
import { TrendingUp } from 'lucide-react';
import { ComposedChart, Line, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer } from 'recharts';
import type { LeaderboardScore } from '../../api';

interface LeaderboardTabProps {
  evalHours: number;
  sortBy: 'blended' | 'rmse' | 'correlation';
  onChangeSortBy: (sort: 'blended' | 'rmse' | 'correlation') => void;
  isLoading: boolean;
  scores: LeaderboardScore[] | null;
  actuals: (number | null)[];
  selectedModel: string | null;
  onSelectModel: (name: string | null) => void;
  onRefresh: () => void;
  theme: string;
}

const LeaderboardTab: React.FC<LeaderboardTabProps> = ({
  evalHours,
  sortBy,
  onChangeSortBy,
  isLoading,
  scores,
  actuals,
  selectedModel,
  onSelectModel,
  onRefresh,
  theme,
}) => (
  <div className="custom-scroll" style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, overflowY: 'auto', paddingRight: '4px' }}>
    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.15rem', gap: '0.75rem', flexWrap: 'wrap' }}>
      <div style={{ display: 'flex', flexDirection: 'column' }}>
        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.3rem', margin: 0 }}>Model Leaderboard</h2>
        <span className="tabular-nums" style={{ fontSize: '0.76rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
          Comparing prediction accuracy over the last {evalHours} hours
        </span>
      </div>
      <div style={{ display: 'flex', gap: '0.65rem', alignItems: 'center' }}>
        <div className="input-group" style={{ marginBottom: 0 }}>
          <select
            value={sortBy}
            onChange={(e) => onChangeSortBy(e.target.value as 'blended' | 'rmse' | 'correlation')}
            style={{ padding: '0.45rem 0.85rem', fontSize: '0.84rem' }}
          >
            <option value="blended">Sort by CG-EGA Score</option>
            <option value="correlation">Sort by Correlation</option>
            <option value="rmse">Sort by RMSE</option>
          </select>
        </div>
        <button className="primary" onClick={onRefresh} disabled={isLoading}>
          {isLoading ? 'Evaluating...' : 'Refresh Rankings'}
        </button>
      </div>
    </div>

    {isLoading ? (
      <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
        <div className="loader-spinner"></div>
        <p>Running simulations...</p>
      </div>
    ) : scores && scores.length > 0 ? (
      <div style={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }}>
        {scores.map((model, idx) => (
          <div
            key={model.name}
            onClick={() => onSelectModel(selectedModel === model.name ? null : model.name)}
            style={{
              padding: '1.1rem 1.25rem',
              borderRadius: 'var(--radius-md)',
              background: idx === 0 ? 'var(--accent-primary-soft)' : 'var(--bg-inset)',
              border: idx === 0 ? '1px solid var(--accent-primary-border)' : (selectedModel === model.name ? '1px solid var(--border-strong)' : '1px solid var(--border-subtle)'),
              cursor: 'pointer',
              transition: 'border-color 0.18s ease'
            }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.85rem' }}>
                <div className="tabular-nums" style={{
                  width: '34px', height: '34px', borderRadius: '50%',
                  background: idx === 0 ? 'var(--accent-primary)' : 'var(--bg-surface)',
                  border: idx === 0 ? 'none' : '1px solid var(--border-subtle)',
                  display: 'flex', alignItems: 'center', justifyContent: 'center',
                  color: idx === 0 ? '#ffffff' : 'var(--text-muted)',
                  fontWeight: 800, fontSize: '0.95rem'
                }}>
                  {idx + 1}
                </div>
                <div>
                  <h3 style={{ margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)', fontSize: '1.05rem' }}>{model.name}</h3>
                  <span style={{ fontSize: '0.78rem', color: 'var(--text-muted)' }}>{idx === 0 ? 'Current Best Predictor' : 'Alternative Model'}</span>
                </div>
              </div>
              <div style={{ textAlign: 'right' }}>
                <div className="tabular-nums" style={{ fontSize: '1.3rem', fontWeight: 800, color: 'var(--text-main)' }}>
                  {sortBy === 'blended' ? (
                    <>{model.blended_score.toFixed(1)} <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontWeight: 500 }}>(CG-EGA)</span></>
                  ) : sortBy === 'correlation' ? (
                    <>r = {model.correlation.toFixed(3)} <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontWeight: 500 }}>(Correlation)</span></>
                  ) : (
                    <>±{model.rmse.toFixed(1)} <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontWeight: 500 }}>mg/dL (RMSE)</span></>
                  )}
                </div>
                <span className="tabular-nums" style={{ fontSize: '0.74rem', color: 'var(--text-muted)' }}>
                  RMSE: ±{model.rmse.toFixed(1)} · Clarke A: {(model.clarke_zone_a || 0).toFixed(0)}% · Benign: {(model.cgega_benign || 0).toFixed(0)}%
                </span>
              </div>
            </div>

            {selectedModel === model.name && model.predictions && (() => {
              const lbChartData = model.predictions.map((p: number, i: number) => {
                const raw = actuals[i];
                const actual = raw != null && raw > 0 ? raw : null;
                return { time: i * 5, actual, predicted: p };
              });
              const obsCount = lbChartData.filter((d) => d.actual !== null).length;
              const isSparseActuals = obsCount > 0 && obsCount < model.predictions.length * 0.5;
              return (
                <div style={{ marginTop: '1rem', height: '200px', width: '100%' }}>
                  <ResponsiveContainer width="100%" height="100%">
                    <ComposedChart data={lbChartData} margin={{ top: 10, right: 10, left: -20, bottom: 0 }}>
                      <CartesianGrid strokeDasharray="3 3" stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(15,23,42,0.05)'} vertical={false} />
                      <XAxis dataKey="time" stroke="var(--text-muted)" tickFormatter={(val) => `${val}m`} fontSize={11} />
                      <YAxis domain={['dataMin - 10', 'dataMax + 10']} stroke="var(--text-muted)" tickFormatter={(val) => Math.round(val).toString()} fontSize={11} />
                      <Tooltip
                        contentStyle={{ background: 'var(--bg-elevated)', border: '1px solid var(--border-strong)', borderRadius: '8px', color: 'var(--text-main)' }}
                        formatter={(value: unknown, name: unknown) => [value != null ? `${Number(value).toFixed(1)} mg/dL` : '—', String(name)]}
                        labelFormatter={(label) => `T+${label} min`}
                      />
                      <Line
                        type="monotone"
                        dataKey="actual"
                        stroke={isSparseActuals ? 'transparent' : 'var(--text-muted)'}
                        strokeDasharray={isSparseActuals ? undefined : '5 5'}
                        strokeWidth={isSparseActuals ? 0 : 2}
                        dot={isSparseActuals ? { r: 4, fill: 'var(--status-info)', stroke: 'var(--bg-surface)', strokeWidth: 1.5 } : false}
                        activeDot={isSparseActuals ? { r: 6, fill: 'var(--status-info)' } : { r: 4 }}
                        connectNulls={false}
                        isAnimationActive={false}
                        name={isSparseActuals ? 'Fingerstick BG' : 'Actual BG'}
                      />
                      <Line type="monotone" dataKey="predicted" stroke={idx === 0 ? 'var(--accent-primary)' : 'var(--text-main)'} strokeWidth={2} dot={false} isAnimationActive={false} name="Predicted BG" />
                    </ComposedChart>
                  </ResponsiveContainer>
                </div>
              );
            })()}
          </div>
        ))}
      </div>
    ) : (
      <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
        <TrendingUp size={52} style={{ marginBottom: '1rem', opacity: 0.25 }} />
        <p>No leaderboard data available. Click Refresh Rankings to evaluate models.</p>
      </div>
    )}
  </div>
);

export default LeaderboardTab;
