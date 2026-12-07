import React from 'react';
import type { HistoricalData } from '../../types';

const HistoryMetrics: React.FC<{ data: HistoricalData }> = ({ data }) => {
  if (!data || !data.bg_readings || data.bg_readings.length === 0) return null;

  const readings = data.bg_readings.map(r => r.value);
  const total = readings.length;

  let inRange = 0;
  let belowRange = 0;
  let aboveRange = 0;
  let sum = 0;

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

  // GMI Formula: 3.31 + (0.02392 * mean_BG)
  const gmi = 3.31 + (0.02392 * avgBg);

  // Coefficient of Variation (CV)
  const meanSqDiff = readings.reduce((acc, val) => acc + Math.pow(val - avgBg, 2), 0) / total;
  const stdDev = Math.sqrt(meanSqDiff);
  const cv = (stdDev / avgBg) * 100;

  return (
    <div className="top-row" style={{ marginBottom: '1rem' }}>
      <div className="result-cards" style={{ flex: 1, marginBottom: 0, gridTemplateColumns: 'repeat(auto-fit, minmax(130px, 1fr))' }}>
        <div className="stat-card" title="Time In Range (70-180 mg/dL). Goal: >70%">
          <span className="stat-label">Time In Range</span>
          <div className="stat-value" style={{ color: tir >= 70 ? 'var(--status-ok)' : 'var(--status-warn)' }}>{tir.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card" title="Time Below Range (<70 mg/dL). Goal: <4%">
          <span className="stat-label">Time Below</span>
          <div className="stat-value" style={{ color: tbr > 4 ? 'var(--status-crit)' : undefined }}>{tbr.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card" title="Time Above Range (>180 mg/dL). Goal: <25%">
          <span className="stat-label">Time Above</span>
          <div className="stat-value" style={{ color: tar > 25 ? 'var(--status-warn)' : undefined }}>{tar.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card highlight" title="Average Glucose">
          <span className="stat-label">Average BG</span>
          <div className="stat-value">{avgBg.toFixed(0)} <span style={{ fontSize: '0.9rem' }}>mg/dL</span></div>
        </div>
        <div className="stat-card" title="Glucose Management Indicator (eA1C)">
          <span className="stat-label">GMI (eA1C)</span>
          <div className="stat-value">{gmi.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card" title="Coefficient of Variation (Glycemic Variability). Goal: <36%">
          <span className="stat-label">Variability (CV)</span>
          <div className="stat-value" style={{ color: cv > 36 ? 'var(--status-warn)' : undefined }}>{cv.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
      </div>
    </div>
  );
};

export default HistoryMetrics;
