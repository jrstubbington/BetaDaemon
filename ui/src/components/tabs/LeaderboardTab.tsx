import React, { useState, useEffect, useCallback, useRef } from 'react';
import { fetchLeaderboard, type LeaderboardEntry } from '../../api';

interface LeaderboardTabProps {
  theme: string;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const LeaderboardTab: React.FC<LeaderboardTabProps> = ({ showNotification }) => {
  const [evalHours, setEvalHours] = useState(3);
  const [isLoading, setIsLoading] = useState(false);
  const [entries, setEntries] = useState<LeaderboardEntry[]>([]);

  // Latest-value ref keeps load() stable across evalHours changes so the
  // mount effect does not refetch when the window selector changes — the
  // selection only takes effect on the next explicit refresh click.
  const evalHoursRef = useRef(evalHours);
  useEffect(() => {
    evalHoursRef.current = evalHours;
  }, [evalHours]);

  const load = useCallback(async () => {
    setIsLoading(true);
    try {
      const data = await fetchLeaderboard(evalHoursRef.current);
      setEntries(data.rankings || []);
    } catch {
      showNotification('Failed to load leaderboard', 'error');
    } finally {
      setIsLoading(false);
    }
  }, [showNotification]);

  useEffect(() => {
    const run = async () => {
      await load();
    };
    void run();
  }, [load]);

  const getMedal = (idx: number) => {
    if (idx === 0) return '🥇';
    if (idx === 1) return '🥈';
    if (idx === 2) return '🥉';
    return `#${idx + 1}`;
  };

  return (
    <>
      {/* Sidebar */}
      <div className="controls-form" data-slot="sidebar">
        <p style={{ color: 'var(--text-muted)' }}>The Model Leaderboard dynamically evaluates all physiological models against your actual continuous glucose monitor data.</p>
        <div className="input-group" style={{ marginTop: '1.5rem', marginBottom: '1.5rem' }}>
          <label>Evaluation Window</label>
          <select value={evalHours} onChange={(e) => setEvalHours(Number(e.target.value))}>
            <option value={3}>3 Hours (Short-term)</option>
            <option value={6}>6 Hours (Standard)</option>
            <option value={12}>12 Hours (Overnight/Extended)</option>
            <option value={24}>24 Hours (Full Day)</option>
          </select>
        </div>
        <p style={{ color: 'var(--text-muted)' }}>It replays the past {evalHours} hours of meals and insulin to see which model's open-loop predictions were the most accurate.</p>
        <button className="primary" onClick={load} disabled={isLoading} style={{ marginTop: '1rem' }}>
          {isLoading ? 'Evaluating...' : 'Refresh Rankings'}
        </button>
      </div>

      {/* Main Panel */}
      <div style={{ display: 'flex', flexDirection: 'column', height: '100%' }} data-slot="main">
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
          <div style={{ display: 'flex', flexDirection: 'column' }}>
            <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Model Leaderboard</h2>
            <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
              Ranked by CG-EGA overall performance over {evalHours}h window
            </span>
          </div>
        </div>

        {entries.length === 0 ? (
          <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
            <p>No leaderboard data. Click "Refresh Rankings" to evaluate.</p>
          </div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
            {entries.map((entry, idx) => (
              <div key={entry.model_name} className="glass-panel" style={{
                padding: '1.25rem',
                border: idx === 0 ? '1px solid var(--accent-primary)' : undefined,
                background: idx === 0 ? 'linear-gradient(180deg, rgba(20, 184, 166, 0.08), transparent)' : undefined,
              }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.75rem' }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                    <span style={{ fontSize: '1.5rem' }}>{getMedal(idx)}</span>
                    <span style={{ fontWeight: 700, fontSize: '1.1rem', color: 'var(--text-main)' }}>{entry.model_name}</span>
                  </div>
                  <span style={{ fontSize: '0.85rem', color: 'var(--accent-primary)', fontWeight: 700 }}>
                    CG-EGA: {entry.cgega_overall?.toFixed(1) ?? 'N/A'}%
                  </span>
                </div>
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4, 1fr)', gap: '0.75rem' }}>
                  <div style={{ textAlign: 'center' }}>
                    <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>RMSE</div>
                    <div style={{ fontSize: '1.1rem', fontWeight: 700, color: 'var(--text-main)' }}>{entry.rmse?.toFixed(1) ?? 'N/A'}</div>
                  </div>
                  <div style={{ textAlign: 'center' }}>
                    <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>MAE</div>
                    <div style={{ fontSize: '1.1rem', fontWeight: 700, color: 'var(--text-main)' }}>{entry.mae?.toFixed(1) ?? 'N/A'}</div>
                  </div>
                  <div style={{ textAlign: 'center' }}>
                    <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>TIR</div>
                    <div style={{ fontSize: '1.1rem', fontWeight: 700, color: (entry.time_in_range_pct ?? 0) >= 70 ? '#34d399' : 'var(--text-main)' }}>{entry.time_in_range_pct?.toFixed(0) ?? 'N/A'}%</div>
                  </div>
                  <div style={{ textAlign: 'center' }}>
                    <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>Hypos</div>
                    <div style={{ fontSize: '1.1rem', fontWeight: 700, color: (entry.hypo_events ?? 0) > 0 ? '#ef4444' : 'var(--text-main)' }}>{entry.hypo_events ?? 0}</div>
                  </div>
                </div>
              </div>
            ))}
          </div>
        )}
      </div>
    </>
  );
};

export default LeaderboardTab;
