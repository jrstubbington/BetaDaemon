import React, { useState, useEffect, useCallback } from 'react';
import { Line, ComposedChart, XAxis, YAxis, CartesianGrid, ReferenceLine, ResponsiveContainer, Tooltip } from 'recharts';
import { TrendingUp, TrendingDown, Minus, Zap, Coffee, Syringe } from 'lucide-react';
import { fetchHistory, fetchLatestPrediction } from '../../api';
import type { HistoricalData } from '../../types';

const DashboardTab: React.FC<{ theme: string; onNavigate: (tab: 'optimize' | 'log') => void }> = ({ theme, onNavigate }) => {
  const [currentBG, setCurrentBG] = useState<number | null>(null);
  const [bgTimestamp, setBgTimestamp] = useState<string | null>(null);
  const [bgTrend, setBgTrend] = useState<string>('flat');
  const [predictedBG, setPredictedBG] = useState<number | null>(null);
  const [historyData, setHistoryData] = useState<HistoricalData | null>(null);
  const [chartData, setChartData] = useState<any[]>([]);
  const [tir, setTir] = useState<number>(0);
  const [avgBG, setAvgBG] = useState<number>(0);
  const [siteAgeHours, setSiteAgeHours] = useState<number | null>(null);
  const [sensorAgeHours, setSensorAgeHours] = useState<number | null>(null);

  const loadDashboard = useCallback(async () => {
    try {
      // Load history
      const hist = await fetchHistory(6);
      if (hist) {
        setHistoryData(hist);

        // Calculate stats
        if (hist.bg_readings && hist.bg_readings.length > 0) {
          const readings = hist.bg_readings.map((r: any) => r.value);
          const latest = hist.bg_readings[hist.bg_readings.length - 1];
          setCurrentBG(latest.value);
          setBgTimestamp(latest.timestamp);

          const inRange = readings.filter((bg: number) => bg >= 70 && bg <= 180).length;
          setTir((inRange / readings.length) * 100);
          setAvgBG(readings.reduce((a: number, b: number) => a + b, 0) / readings.length);
        }

        // Build chart data
        const dataMap = new Map<number, any>();
        hist.bg_readings?.forEach((bg: any) => {
          const ts = new Date(bg.timestamp).getTime();
          if (!dataMap.has(ts)) dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
          dataMap.get(ts).bg = bg.value;
        });

        const latestPred = await fetchLatestPrediction();
        if (latestPred && latestPred.curve) {
          const startMs = new Date(latestPred.start_time).getTime();
          latestPred.curve.forEach((val: number, idx: number) => {
            if (val > 0) {
              const ts = startMs + (idx * 5 * 60000);
              if (!dataMap.has(ts)) dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
              const entry = dataMap.get(ts);
              entry.pred_mean = val;
            }
          });

          // Calculate trend and latest prediction from forecast
          const nowMs = Date.now();
          const futureData = Array.from(dataMap.values())
            .filter(d => d.timestampMs >= nowMs && d.pred_mean)
            .sort((a, b) => a.timestampMs - b.timestampMs);

          if (futureData.length >= 1) {
            const predNow = futureData[0].pred_mean;
            // Get prediction ~30 mins out (6 buckets of 5 mins)
            const targetIdx = Math.min(5, futureData.length - 1);
            const pred30m = futureData[targetIdx].pred_mean;
            
            setPredictedBG(Math.round(pred30m));

            const delta = pred30m - predNow;
            if (delta > 15) setBgTrend('rising_fast');
            else if (delta > 5) setBgTrend('rising');
            else if (delta < -15) setBgTrend('falling_fast');
            else if (delta < -5) setBgTrend('falling');
            else setBgTrend('flat');
          }
        }

        setChartData(Array.from(dataMap.values()).sort((a, b) => a.timestampMs - b.timestampMs));
      }

      try {
        const siteRes = await fetch('http://localhost:8080/api/site_change/latest');
        if (siteRes.ok) {
          const siteData = await siteRes.json();
          if (siteData && siteData.timestamp) {
            const ageMs = Date.now() - new Date(siteData.timestamp).getTime();
            setSiteAgeHours(ageMs / (1000 * 60 * 60));
          } else {
            setSiteAgeHours(null);
          }
        }
      } catch (e) {
        console.error('[Dashboard] Failed to fetch site age:', e);
      }

      try {
        const sensorRes = await fetch('http://localhost:8080/api/sensor_change/latest');
        if (sensorRes.ok) {
          const sensorData = await sensorRes.json();
          if (sensorData && sensorData.timestamp) {
            const ageMs = Date.now() - new Date(sensorData.timestamp).getTime();
            setSensorAgeHours(ageMs / (1000 * 60 * 60));
          } else {
            setSensorAgeHours(null);
          }
        }
      } catch (e) {
        console.error('[Dashboard] Failed to fetch sensor age:', e);
      }
    } catch (e) {
      console.error('[Dashboard] Failed to load:', e);
    }
  }, []);

  useEffect(() => {
    loadDashboard();
    const interval = setInterval(loadDashboard, 60000); // Refresh every 60s
    return () => clearInterval(interval);
  }, [loadDashboard]);

  const getBGColor = (bg: number | null) => {
    if (!bg) return 'var(--text-muted)';
    if (bg < 70) return '#ef4444';
    if (bg > 250) return '#ef4444';
    if (bg > 180) return '#f59e0b';
    return '#34d399';
  };

  const getTrendIcon = () => {
    switch (bgTrend) {
      case 'rising_fast': return <TrendingUp size={28} style={{ transform: 'rotate(-15deg)' }} />;
      case 'rising': return <TrendingUp size={28} />;
      case 'falling_fast': return <TrendingDown size={28} style={{ transform: 'rotate(15deg)' }} />;
      case 'falling': return <TrendingDown size={28} />;
      default: return <Minus size={28} />;
    }
  };

  const getTrendLabel = () => {
    switch (bgTrend) {
      case 'rising_fast': return 'Rising Fast';
      case 'rising': return 'Rising';
      case 'falling_fast': return 'Falling Fast';
      case 'falling': return 'Falling';
      default: return 'Steady';
    }
  };

  const getTimeSince = (ts: string | null) => {
    if (!ts) return '';
    const diff = Math.floor((Date.now() - new Date(ts).getTime()) / 60000);
    if (diff < 1) return 'Just now';
    if (diff === 1) return '1 min ago';
    return `${diff} min ago`;
  };

  const recentMeals = historyData?.meals?.slice(-3) || [];
  const recentInsulin = historyData?.insulin?.slice(-3) || [];

  return (
    <div className="dashboard-split-layout">
      {/* Left Column: Current State & Actions */}
      <div className="dashboard-left-col">
        {/* Hero BG Display */}
        <div className="bg-hero-card glass-panel">
          <div className="bg-hero-inner">
            <div className="bg-hero-value" style={{ color: getBGColor(currentBG) }}>
              {currentBG ?? '---'}
            </div>
            <div className="bg-hero-unit">mg/dL</div>
          </div>
          <div className="bg-hero-trend" style={{ color: getBGColor(currentBG) }}>
            {getTrendIcon()}
            <span>{getTrendLabel()}</span>
          </div>
          {predictedBG !== null && (
            <div className="bg-hero-prediction">
              Predicted (30m): <span style={{ color: getBGColor(predictedBG) }}>{predictedBG} mg/dL</span>
            </div>
          )}
          <div className="bg-hero-timestamp">{getTimeSince(bgTimestamp)}</div>
        </div>

        {/* Quick Actions */}
        <div className="dashboard-quick-actions glass-panel">
          <h3>Quick Actions</h3>
          <button className="quick-action-btn" onClick={() => onNavigate('optimize')}>
            <Zap size={20} />
            <span>Optimize Bolus</span>
          </button>
          <button className="quick-action-btn" onClick={() => onNavigate('log')}>
            <Coffee size={20} />
            <span>Log Meal</span>
          </button>
          <button className="quick-action-btn" onClick={() => onNavigate('log')}>
            <Syringe size={20} />
            <span>Log Insulin</span>
          </button>
        </div>

        {/* Recent Activity */}
        <div className="dashboard-recent glass-panel" style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column' }}>
          <h3>Recent Activity</h3>
          <div className="recent-list custom-scroll" style={{ overflowY: 'auto', flex: 1 }}>
            {recentMeals.map((meal: any, i: number) => (
              <div key={`m-${i}`} className="recent-item">
                <Coffee size={14} className="recent-icon meal" />
                <div className="recent-info">
                  <span className="recent-name">{meal.name || `${meal.carbs_g}g carbs`}</span>
                  <span className="recent-time">{new Date(meal.timestamp).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}</span>
                </div>
              </div>
            ))}
            {recentInsulin.map((ins: any, i: number) => (
              <div key={`i-${i}`} className="recent-item">
                <Syringe size={14} className="recent-icon insulin" />
                <div className="recent-info">
                  <span className="recent-name">{ins.units}U {ins.type}</span>
                  <span className="recent-time">{new Date(ins.timestamp).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}</span>
                </div>
              </div>
            ))}
            {recentMeals.length === 0 && recentInsulin.length === 0 && (
              <p className="text-muted" style={{ fontSize: '0.85rem', textAlign: 'center', padding: '1rem 0' }}>No recent activity</p>
            )}
          </div>
        </div>
      </div>

      {/* Right Column: Analysis & Trends */}
      <div className="dashboard-right-col">
        {/* Quick Stats Row */}
        <div className="dashboard-stats-row">
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Time in Range</span>
            <span className="dash-stat-value" style={{ color: tir >= 70 ? '#34d399' : '#f59e0b' }}>
              {tir.toFixed(0)}%
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Average BG</span>
            <span className="dash-stat-value">
              {avgBG > 0 ? avgBG.toFixed(0) : '---'}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Readings</span>
            <span className="dash-stat-value">
              {historyData?.bg_readings?.length ?? 0}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Site Age</span>
            <span className="dash-stat-value" style={{ color: siteAgeHours && siteAgeHours > 72 ? '#ef4444' : siteAgeHours && siteAgeHours > 48 ? '#f59e0b' : '#34d399' }}>
              {siteAgeHours !== null ? `${siteAgeHours.toFixed(1)}h` : '---'}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Sensor Age</span>
            <span className="dash-stat-value" style={{ color: sensorAgeHours && sensorAgeHours > 240 ? '#ef4444' : sensorAgeHours && sensorAgeHours > 168 ? '#f59e0b' : '#ec4899' }}>
              {sensorAgeHours !== null ? `${(sensorAgeHours / 24).toFixed(1)}d` : '---'}
            </span>
          </div>
        </div>

        {/* Prediction Chart */}
        <div className="dashboard-chart glass-panel" style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column' }}>
          <div className="dashboard-chart-header">
            <h2>Glucose Trajectory</h2>
            <span className="text-muted">Last 6 hours with projected trajectory</span>
          </div>
          <div style={{ flex: 1, minHeight: 0, width: '100%', marginTop: '1rem' }}>
            {chartData.length > 0 ? (
              <ResponsiveContainer width="100%" height="100%">
                <ComposedChart data={chartData} margin={{ top: 10, right: 10, left: -20, bottom: 0 }}>
                  <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)'} />
                  <XAxis dataKey="time" stroke="var(--text-muted)" fontSize={11} minTickGap={40} />
                  <YAxis domain={[40, 300]} stroke="var(--text-muted)" fontSize={11} />
                  <Tooltip
                    contentStyle={{
                      background: theme === 'dark' ? 'rgba(15, 23, 42, 0.95)' : 'rgba(255, 255, 255, 0.95)',
                      borderRadius: '12px',
                      border: '1px solid var(--border-color)',
                      backdropFilter: 'blur(8px)',
                    }}
                  />
                  <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="6 4" />
                  <ReferenceLine y={70} stroke="rgba(239,68,68,0.4)" strokeDasharray="6 4" />
                  <ReferenceLine y={120} stroke="rgba(239,68,68,0.2)" strokeDasharray="3 6" />

                  <Line
                    type="monotone"
                    dataKey="pred_mean"
                    stroke="var(--accent-secondary)"
                    strokeWidth={2}
                    dot={false}
                    strokeDasharray="4 4"
                    isAnimationActive={false}
                    connectNulls={true}
                    name="Forecast"
                  />
                  <Line
                    type="monotone"
                    dataKey="bg"
                    stroke="var(--accent-cyan)"
                    strokeWidth={3}
                    dot={{ r: 1.5, fill: 'var(--accent-cyan)' }}
                    isAnimationActive={false}
                    connectNulls={true}
                    name="Blood Glucose"
                    filter="drop-shadow(0 0 6px var(--glow-cyan))"
                  />
                </ComposedChart>
              </ResponsiveContainer>
            ) : (
              <div className="loading-screen" style={{ height: '100%' }}>
                <div className="loader-spinner" />
                <p className="text-muted">Loading glucose data...</p>
              </div>
            )}
          </div>
        </div>
      </div>
    </div>
  );
};

export default DashboardTab;
