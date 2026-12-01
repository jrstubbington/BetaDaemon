import React, { useState, useEffect, useCallback, useMemo } from 'react';
import { Area, Line, ComposedChart, XAxis, YAxis, CartesianGrid, ReferenceLine, ResponsiveContainer, Tooltip } from 'recharts';
import { TrendingUp, TrendingDown, Minus, Clock, Zap, Coffee, Syringe, Droplet, AlertTriangle, Utensils, Brain, Activity, Moon, Gauge, Flame, ChevronDown, ChevronRight, Pencil, Trash2 } from 'lucide-react';
import { fetchHistory, fetchLatestPrediction, fetchCurrentState, logBG, logSiteChange } from '../../api';
import type { HistoricalData, CurrentStateResponse, EditableEvent } from '../../types';
import { EventEditModal, EventDeleteConfirmModal } from '../modals/EventEditModal';

// localStorage key persisting the Live Metabolic Telemetry collapse preference.
const TELEMETRY_COLLAPSED_KEY = 'betadaemon.dashboard.telemetryCollapsed';

const DashboardTab: React.FC<{
  theme: string;
  onNavigate: (tab: 'optimize' | 'log') => void;
  refreshKey?: number;
  onEventsMutated?: () => void;
  showNotification?: (msg: string, type: 'success' | 'error') => void;
  // Pure-ODE (pre-LSTM-residual) glucose baseline from the latest optimize run.
  odeBaseline?: number[];
  // Max |hybrid − ODE| deviation (mg/dL) across the horizon (0 when no LSTM merge).
  lstmMaxAbsDelta?: number;
  // Wall-clock ms anchor for the start of the ODE baseline curve.
  odeBaselineStartMs?: number;
}> = ({ theme, onNavigate, refreshKey, onEventsMutated, showNotification, odeBaseline, lstmMaxAbsDelta, odeBaselineStartMs }) => {
  const [currentBG, setCurrentBG] = useState<number | null>(null);
  const [bgTimestamp, setBgTimestamp] = useState<string | null>(null);
  const [bgTrend, setBgTrend] = useState<string>('flat');
  const [predictedBG, setPredictedBG] = useState<number | null>(null);
  const [currentState, setCurrentState] = useState<CurrentStateResponse | null>(null);
  const [fingerstickInput, setFingerstickInput] = useState<string>('');
  const [loggingBG, setLoggingBG] = useState<boolean>(false);
  const [logBGError, setLogBGError] = useState<string | null>(null);
  const [historyData, setHistoryData] = useState<HistoricalData | null>(null);
  const [baseChartData, setBaseChartData] = useState<any[]>([]);
  const [tir, setTir] = useState<number>(0);
  const [avgBG, setAvgBG] = useState<number>(0);
  const [siteAgeHours, setSiteAgeHours] = useState<number | null>(null);
  const [sensorAgeHours, setSensorAgeHours] = useState<number | null>(null);
  const [nowMarkerMs, setNowMarkerMs] = useState<number>(() => Date.now());
  const [chartDomain, setChartDomain] = useState<[number, number]>(() => {
    const n = Date.now();
    return [n - 6 * 3600000, n + 6 * 3600000];
  });
  const [showOdeBaseline, setShowOdeBaseline] = useState<boolean>(true);
  const [editingEvent, setEditingEvent] = useState<EditableEvent | null>(null);
  const [deletingEvent, setDeletingEvent] = useState<EditableEvent | null>(null);

  const notify = useCallback(
    (msg: string, type: 'success' | 'error') => {
      if (showNotification) showNotification(msg, type);
    },
    [showNotification]
  );

  // Collapsed-by-default on mobile widths (< 768px) unless a persisted preference exists.
  const [telemetryCollapsed, setTelemetryCollapsed] = useState<boolean>(() => {
    try {
      const stored = window.localStorage.getItem(TELEMETRY_COLLAPSED_KEY);
      if (stored === 'true') return true;
      if (stored === 'false') return false;
    } catch { /* localStorage unavailable — fall through to width default */ }
    try {
      return window.innerWidth < 768;
    } catch { return false; }
  });
  const toggleTelemetryCollapsed = useCallback(() => {
    setTelemetryCollapsed((prev) => {
      const next = !prev;
      try {
        window.localStorage.setItem(TELEMETRY_COLLAPSED_KEY, String(next));
      } catch { /* ignore persistence failures */ }
      return next;
    });
  }, []);

  const loadDashboard = useCallback(async () => {
    try {
      const [hist, stateResp] = await Promise.all([
        fetchHistory(6),
        fetchCurrentState(),
      ]);

      if (stateResp) {
        setCurrentState(stateResp);
      }

      if (hist) {
        setHistoryData(hist);

        // Calculate stats from real readings in window
        if (hist.bg_readings && hist.bg_readings.length > 0) {
          const readings = hist.bg_readings.map((r: any) => r.value);
          const latest = hist.bg_readings[hist.bg_readings.length - 1];
          setCurrentBG(latest.value);
          setBgTimestamp(latest.timestamp);

          const inRange = readings.filter((bg: number) => bg >= 70 && bg <= 180).length;
          setTir((inRange / readings.length) * 100);
          setAvgBG(readings.reduce((a: number, b: number) => a + b, 0) / readings.length);
        } else {
          setCurrentBG(null);
          setBgTimestamp(null);
          setTir(0);
          setAvgBG(0);
        }

        // Build chart data on a unified 12h time axis (now - 6h .. now + 6h)
        const nowAnchorMs =
          stateResp && stateResp.forecast && stateResp.forecast.length > 0
            ? new Date(stateResp.forecast[0].timestamp).getTime()
            : Date.now();
        setNowMarkerMs(nowAnchorMs);
        setChartDomain([nowAnchorMs - 6 * 3600000, nowAnchorMs + 6 * 3600000]);

        const dataMap = new Map<number, any>();
        hist.bg_readings?.forEach((bg: any) => {
          const ts = new Date(bg.timestamp).getTime();
          if (!dataMap.has(ts)) {
            dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
          }
          const entry = dataMap.get(ts);
          if (bg.source === 'fingerstick' || bg.source === 'fingerstick_hi') {
            entry.fingerstick_bg = bg.value;
          } else {
            entry.cgm_bg = bg.value;
          }
        });

        if (stateResp && stateResp.history_trajectory && stateResp.history_trajectory.length > 0) {
          stateResp.history_trajectory.forEach((pt) => {
            const ts = new Date(pt.timestamp).getTime();
            if (!dataMap.has(ts)) {
              dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
            }
            const entry = dataMap.get(ts);
            entry.hist_est_mean = pt.mean;
            entry.hist_est_band = [pt.low, pt.high];
          });
        }

        if (stateResp && stateResp.forecast && stateResp.forecast.length > 0) {
          if (stateResp.estimated_bg != null) {
            setCurrentBG(Math.round(stateResp.estimated_bg));
          }
          if (stateResp.last_bg_timestamp) {
            setBgTimestamp(stateResp.last_bg_timestamp);
          }
          if (stateResp.trend && stateResp.trend !== 'unknown') {
            setBgTrend(stateResp.trend);
          }
          const pred30Idx = Math.min(6, stateResp.forecast.length - 1);
          setPredictedBG(Math.round(stateResp.forecast[pred30Idx].mean));

          stateResp.forecast.forEach((pt) => {
            const ts = new Date(pt.timestamp).getTime();
            if (!dataMap.has(ts)) {
              dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
            }
            const entry = dataMap.get(ts);
            entry.pred_mean = pt.mean;
            entry.pred_low = pt.low;
            entry.pred_high = pt.high;
            entry.pred_band = [pt.low, pt.high];
          });
        } else {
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

            const nowMs = Date.now();
            const futureData = Array.from(dataMap.values())
              .filter(d => d.timestampMs >= nowMs && d.pred_mean)
              .sort((a, b) => a.timestampMs - b.timestampMs);

            if (futureData.length >= 1) {
              const predNow = futureData[0].pred_mean;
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
        }

        setBaseChartData(Array.from(dataMap.values()).sort((a, b) => a.timestampMs - b.timestampMs));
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
}, [loadDashboard, refreshKey]);

const handleEventMutated = useCallback(async (updatedState?: CurrentStateResponse) => {
  if (updatedState) {
    setCurrentState(updatedState);
  }
  await loadDashboard();
  onEventsMutated?.();
}, [loadDashboard, onEventsMutated]);

// Merge the pure-ODE baseline (from the latest optimize run, passed down via
// props) onto the unified 12h time axis so it overlays behind the hybrid forecast.
const chartData = useMemo(() => {
  if (!odeBaseline || odeBaseline.length === 0 || odeBaselineStartMs == null || !showOdeBaseline) {
    return baseChartData;
  }
  const merged = new Map<number, any>();
  baseChartData.forEach((d) => merged.set(d.timestampMs, { ...d }));
  odeBaseline.forEach((val: number, idx: number) => {
    if (val <= 0) return;
    const ts = odeBaselineStartMs + idx * 5 * 60000;
    if (!merged.has(ts)) {
      merged.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
    }
    merged.get(ts).ode_baseline = val;
  });
  return Array.from(merged.values()).sort((a, b) => a.timestampMs - b.timestampMs);
}, [baseChartData, odeBaseline, odeBaselineStartMs, showOdeBaseline]);

// Unified trajectory tooltip: ONE shared-timestamp popover covering the model
// curve, the EnKF uncertainty band, CGM, forecast, pure-ODE baseline and any
// fingerstick near that timestamp (with live Δ = Actual − Model).
const renderTrajectoryTooltip = (props: any) => {
  const { active, payload, label } = props ?? {};
  if (!active || !payload || payload.length === 0) return null;
  const hoveredRow = payload[0]?.payload;
  const ts = Number(hoveredRow?.timestampMs ?? label);
  if (!Number.isFinite(ts)) return null;

  // Model/EnKF/forecast rows live on a 5-min grid; only match within half a step.
  const HALF_STEP_MS = 2.5 * 60000;
  const nearestRow = (rows: any[]): any => {
    let best: any = null;
    let bestGap = Infinity;
    rows.forEach((d) => {
      const gap = Math.abs(d.timestampMs - ts);
      if (gap < bestGap) { bestGap = gap; best = d; }
    });
    return bestGap <= HALF_STEP_MS ? best : null;
  };

  const modelRow = nearestRow(chartData.filter((d) => d.hist_est_mean != null));
  const cgmRow = nearestRow(chartData.filter((d) => d.cgm_bg != null));
  const predRow = nearestRow(chartData.filter((d) => d.pred_mean != null));
  const odeRow = nearestRow(chartData.filter((d) => d.ode_baseline != null));
  const actualRow = nearestRow(chartData.filter((d) => d.fingerstick_bg != null));

  const fmt = (v: any) => (typeof v === 'number' && Number.isFinite(v) ? `${Math.round(v)}` : '—');

  const rows: { label: string; value: string; color?: string }[] = [
    {
      label: 'Model',
      value: modelRow ? `${fmt(modelRow.hist_est_mean)} mg/dL` : '—',
      color: 'var(--accent-cyan)',
    },
    {
      label: 'EnKF Range',
      value: modelRow && Array.isArray(modelRow.hist_est_band)
        ? `${fmt(modelRow.hist_est_band[0])}–${fmt(modelRow.hist_est_band[1])} mg/dL`
        : '—',
      color: 'var(--accent-cyan)',
    },
  ];
  if (cgmRow) rows.push({ label: 'CGM', value: `${fmt(cgmRow.cgm_bg)} mg/dL`, color: 'var(--accent-cyan)' });
  if (predRow) {
    rows.push({
      label: 'Forecast',
      value: Array.isArray(predRow.pred_band)
        ? `${fmt(predRow.pred_mean)} mg/dL (${fmt(predRow.pred_band[0])}–${fmt(predRow.pred_band[1])})`
        : `${fmt(predRow.pred_mean)} mg/dL`,
      color: 'var(--accent-secondary)',
    });
  }
  if (odeRow) rows.push({ label: 'Pure ODE', value: `${fmt(odeRow.ode_baseline)} mg/dL`, color: 'var(--accent-primary)' });
  if (actualRow) {
    rows.push({ label: 'Actual', value: `${fmt(actualRow.fingerstick_bg)} mg/dL`, color: '#f472b6' });
    const delta = modelRow ? actualRow.fingerstick_bg - modelRow.hist_est_mean : null;
    if (delta != null && Number.isFinite(delta)) {
      rows.push({
        label: 'Δ (Actual − Model)',
        value: `${delta >= 0 ? '+' : ''}${Math.round(delta)} mg/dL`,
        color: delta > 0 ? '#f59e0b' : delta < 0 ? '#34d399' : 'var(--text-muted)',
      });
    }
  }

  return (
    <div style={{
      background: theme === 'dark' ? 'rgba(15, 23, 42, 0.95)' : 'rgba(255, 255, 255, 0.95)',
      borderRadius: '12px',
      border: '1px solid var(--border-color)',
      backdropFilter: 'blur(8px)',
      padding: '0.55rem 0.75rem',
      fontSize: '0.75rem',
      color: 'var(--text-main)',
    }}>
      <div style={{ fontWeight: 700, marginBottom: '0.3rem' }}>
        {new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}
      </div>
      {rows.map((r) => (
        <div key={r.label} style={{ display: 'flex', justifyContent: 'space-between', gap: '0.9rem', padding: '0.12rem 0' }}>
          <span style={{ color: 'var(--text-muted)' }}>{r.label}</span>
          <span style={{ color: r.color, fontWeight: 600 }}>{r.value}</span>
        </div>
      ))}
    </div>
  );
};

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

  const handleLogFingerstick = async (e: React.FormEvent) => {
    e.preventDefault();
    const val = parseFloat(fingerstickInput);
    if (isNaN(val) || val < 20 || val > 600) {
      setLogBGError('Enter a valid BG between 20 and 600 mg/dL');
      return;
    }
    setLogBGError(null);
    setLoggingBG(true);
    try {
      await logBG(val, 'fingerstick');
      setFingerstickInput('');
      await loadDashboard();
    } catch (err: any) {
      setLogBGError(err?.message || 'Failed to log BG reading');
    } finally {
      setLoggingBG(false);
    }
  };

  const handleLogHighCensored = async () => {
    setLogBGError(null);
    setLoggingBG(true);
    try {
      await logBG(600, 'fingerstick_hi', true);
      setFingerstickInput('');
      await loadDashboard();
    } catch (err: any) {
      setLogBGError(err?.message || 'Failed to log meter HI');
    } finally {
      setLoggingBG(false);
    }
  };

  const handleQuickSiteChange = async () => {
    setLogBGError(null);
    setLoggingBG(true);
    try {
      await logSiteChange('Abdomen', 'Logged from dashboard');
      await loadDashboard();
    } catch (err: any) {
      setLogBGError(err?.message || 'Failed to log site change');
    } finally {
      setLoggingBG(false);
    }
  };

  const recentEvents = useMemo(() => {
    const items: { tsMs: number; label: string; event: EditableEvent }[] = [];
    (historyData?.meals || []).forEach((m) => {
      if (!m.id) return;
      items.push({
        tsMs: new Date(m.timestamp).getTime(),
        label: m.name || `${m.carbs_g}g carbs`,
        event: {
          kind: 'meal',
          id: m.id,
          timestamp: m.timestamp,
          name: m.name || '',
          carbs_g: m.carbs_g ?? 0,
          fat_g: m.fat_g ?? 0,
          protein_g: m.protein_g ?? 0,
          sugar_g: m.sugar_g ?? 0,
          fiber_g: m.fiber_g ?? 0,
          glycemic_index: m.glycemic_index ?? 0,
        },
      });
    });
    (historyData?.insulin || []).forEach((ins) => {
      if (!ins.id) return;
      items.push({
        tsMs: new Date(ins.timestamp).getTime(),
        label: `${ins.units}U ${ins.type}${ins.duration_min && ins.duration_min > 0 ? ` / ${ins.duration_min}m` : ''}`,
        event: {
          kind: 'bolus',
          id: ins.id,
          timestamp: ins.timestamp,
          units: ins.units,
          type: ins.type || 'rapid',
          duration_min: ins.duration_min ?? 0,
        },
      });
    });
    (historyData?.bg_readings || []).forEach((bg) => {
      if (!bg.id) return;
      if (bg.source !== 'fingerstick' && bg.source !== 'fingerstick_hi') return;
      items.push({
        tsMs: new Date(bg.timestamp).getTime(),
        label: bg.source === 'fingerstick_hi' ? 'Meter HI (>600)' : `${Math.round(bg.value)} mg/dL`,
        event: {
          kind: 'fingerstick',
          id: bg.id,
          timestamp: bg.timestamp,
          value_mgdl: bg.value,
          source: bg.source,
          trend: bg.trend || '',
        },
      });
    });
    return items.sort((a, b) => b.tsMs - a.tsMs).slice(0, 8);
  }, [historyData]);

  return (
    <div className="dashboard-split-layout">
      {/* Left Column: Current State & Actions */}
      <div className="dashboard-left-col">
        {/* Hero BG Display */}
        <div className="bg-hero-card glass-panel">
          {currentState?.mode === 'fingerstick' && (
            <div style={{ fontSize: '0.7rem', fontWeight: 700, letterSpacing: '0.06em', color: '#f59e0b', marginBottom: '0.25rem' }}>
              ESTIMATED (FINGERSTICK)
            </div>
          )}
          <div className="bg-hero-inner">
            <div className="bg-hero-value" style={{ color: getBGColor(currentBG) }}>
              {currentBG ?? '---'}
            </div>
            <div className="bg-hero-unit">mg/dL</div>
          </div>
          {currentState?.mode === 'fingerstick' && currentState.estimated_bg_low != null && currentState.estimated_bg_high != null && (
            <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', marginTop: '0.15rem' }}>
              ±{Math.round(currentState.uncertainty_pm)} mg/dL · Range {Math.round(currentState.estimated_bg_low)}–{Math.round(currentState.estimated_bg_high)}
            </div>
          )}
          <div className="bg-hero-trend" style={{ color: getBGColor(currentBG) }}>
            {getTrendIcon()}
            <span>{currentState?.mode === 'no_data' ? 'No recent BG' : getTrendLabel()}</span>
          </div>
          {predictedBG !== null && (
            <div className="bg-hero-prediction">
              Predicted (30m): <span style={{ color: getBGColor(predictedBG) }}>{predictedBG} mg/dL</span>
            </div>
          )}
          <div className="bg-hero-timestamp">
            {currentState?.last_bg != null
              ? `Last check: ${Math.round(currentState.last_bg)} mg/dL (${Math.round(currentState.minutes_since_last_bg)} min ago)`
              : currentState?.mode === 'no_data'
                ? 'No recent BG — log a fingerstick below'
                : getTimeSince(bgTimestamp)}
          </div>
          {currentState?.site_occlusion_suspected && (
            <div style={{
              marginTop: '0.6rem',
              padding: '0.5rem 0.65rem',
              borderRadius: '8px',
              background: 'rgba(239, 68, 68, 0.16)',
              border: '1px solid rgba(239, 68, 68, 0.5)',
              color: '#fca5a5',
              fontSize: '0.75rem',
              display: 'flex',
              alignItems: 'center',
              gap: '0.4rem',
              textAlign: 'left',
            }}>
              <AlertTriangle size={15} color="#ef4444" style={{ flexShrink: 0 }} />
              <span><strong>Possible Infusion Site Occlusion:</strong> {currentState.occlusion_reason}</span>
            </div>
          )}
          {currentState?.needs_fingerstick && currentState?.next_check?.urgency !== 'high' && (
            <div style={{
              marginTop: '0.6rem',
              padding: '0.45rem 0.65rem',
              borderRadius: '8px',
              background: 'rgba(245, 158, 11, 0.14)',
              border: '1px solid rgba(245, 158, 11, 0.4)',
              color: '#fbbf24',
              fontSize: '0.75rem',
              display: 'flex',
              alignItems: 'center',
              gap: '0.4rem',
              textAlign: 'left',
            }}>
              <AlertTriangle size={15} style={{ flexShrink: 0 }} />
              <span>{currentState.fingerstick_reason}</span>
            </div>
          )}
          {currentState?.next_check && (() => {
            const nc = currentState.next_check;
            const urgencyColor =
              nc.urgency === 'high' ? '#ef4444' : nc.urgency === 'medium' ? '#f59e0b' : '#34d399';
            const urgencyBg =
              nc.urgency === 'high' ? 'rgba(239, 68, 68, 0.14)' : nc.urgency === 'medium' ? 'rgba(245, 158, 11, 0.14)' : 'rgba(52, 211, 153, 0.14)';
            const urgencyBorder =
              nc.urgency === 'high' ? 'rgba(239, 68, 68, 0.45)' : nc.urgency === 'medium' ? 'rgba(245, 158, 11, 0.4)' : 'rgba(52, 211, 153, 0.4)';
            const countdown =
              nc.minutes_from_now === 0
                ? 'Check now'
                : nc.minutes_from_now < 60
                  ? `in ${nc.minutes_from_now} min`
                  : `in ${Math.floor(nc.minutes_from_now / 60)}h ${nc.minutes_from_now % 60}m`;
            const clockTime = new Date(nc.suggested_time).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
            return (
              <div style={{
                marginTop: '0.6rem',
                padding: '0.45rem 0.65rem',
                borderRadius: '8px',
                background: urgencyBg,
                border: `1px solid ${urgencyBorder}`,
                fontSize: '0.75rem',
                display: 'flex',
                alignItems: 'center',
                gap: '0.4rem',
                textAlign: 'left',
              }}>
                <Clock size={15} color={urgencyColor} style={{ flexShrink: 0 }} />
                <span>
                  <strong style={{ color: urgencyColor }}>Next Check {countdown}</strong>
                  <span style={{ color: 'var(--text-muted)' }}> · {clockTime}</span>
                  <span style={{ color: 'var(--text-muted)' }}> — {nc.reason}</span>
                  {nc.urgency === 'high' && currentState?.needs_fingerstick && currentState.iob > 0 && (
                    <span style={{ color: 'var(--text-muted)' }}> · IOB {currentState.iob.toFixed(1)}U on board</span>
                  )}
                </span>
              </div>
            );
          })()}
        </div>

        {/* Inline Fingerstick BG Logger */}
        <div className="glass-panel" style={{ padding: '0.85rem 1rem' }}>
          <h3 style={{ margin: '0 0 0.5rem 0', fontSize: '0.85rem', display: 'flex', alignItems: 'center', gap: '0.4rem' }}>
            <Droplet size={15} color="#ec4899" />
            <span>Log Fingerstick BG</span>
          </h3>
          <form onSubmit={handleLogFingerstick} style={{ display: 'flex', gap: '0.5rem' }}>
            <input
              type="number"
              min={20}
              max={600}
              step="1"
              placeholder="e.g. 142"
              value={fingerstickInput}
              onChange={(e) => setFingerstickInput(e.target.value)}
              style={{
                flex: 1,
                minWidth: 0,
                padding: '0.45rem 0.6rem',
                borderRadius: '8px',
                border: '1px solid var(--border-color)',
                background: 'rgba(15, 23, 42, 0.35)',
                color: 'var(--text-main)',
                fontSize: '0.9rem',
              }}
            />
            <button
              type="submit"
              disabled={loggingBG}
              className="quick-action-btn"
              style={{ width: 'auto', padding: '0.45rem 0.85rem', margin: 0 }}
            >
              {loggingBG ? 'Saving...' : 'Log BG'}
            </button>
          </form>
          <div style={{ display: 'flex', gap: '0.5rem', marginTop: '0.5rem' }}>
            <button
              type="button"
              disabled={loggingBG}
              onClick={handleLogHighCensored}
              style={{
                flex: 1,
                padding: '0.35rem 0.5rem',
                borderRadius: '6px',
                border: '1px solid rgba(239, 68, 68, 0.45)',
                background: 'rgba(239, 68, 68, 0.12)',
                color: '#fca5a5',
                fontSize: '0.75rem',
                cursor: 'pointer',
              }}
            >
              Log HI (&gt;600)
            </button>
            <button
              type="button"
              disabled={loggingBG}
              onClick={handleQuickSiteChange}
              style={{
                flex: 1,
                padding: '0.35rem 0.5rem',
                borderRadius: '6px',
                border: '1px solid var(--border-color)',
                background: 'rgba(15, 23, 42, 0.35)',
                color: 'var(--text-main)',
                fontSize: '0.75rem',
                cursor: 'pointer',
              }}
            >
              Log Site Change
            </button>
          </div>
          {logBGError && (
            <div style={{ color: '#ef4444', fontSize: '0.75rem', marginTop: '0.35rem' }}>{logBGError}</div>
          )}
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
            {recentEvents.map((item) => {
              const ev = item.event;
              return (
                <div key={`${ev.kind}-${ev.id}`} className="recent-item">
                  {ev.kind === 'meal' ? (
                    <Coffee size={14} className="recent-icon meal" />
                  ) : ev.kind === 'bolus' ? (
                    <Syringe size={14} className="recent-icon insulin" />
                  ) : (
                    <Droplet size={14} className="recent-icon fingerstick" />
                  )}
                  <div className="recent-info" style={{ minWidth: 0 }}>
                    <span className="recent-name" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{item.label}</span>
                    <span className="recent-time" style={{ flexShrink: 0, marginLeft: '0.4rem' }}>
                      {new Date(ev.timestamp).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}
                    </span>
                  </div>
                  <div className="recent-item-actions">
                    <button
                      type="button"
                      className="event-action-btn icon-only edit"
                      title="Edit event"
                      aria-label={`Edit ${item.label}`}
                      onClick={() => setEditingEvent(ev)}
                    >
                      <Pencil size={12} />
                    </button>
                    <button
                      type="button"
                      className="event-action-btn icon-only delete"
                      title="Delete event"
                      aria-label={`Delete ${item.label}`}
                      onClick={() => setDeletingEvent(ev)}
                    >
                      <Trash2 size={12} />
                    </button>
                  </div>
                </div>
              );
            })}
            {recentEvents.length === 0 && (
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
            <span className="dash-stat-label">IOB</span>
            <span className="dash-stat-value" style={{ color: '#f59e0b' }}>
              {currentState ? `${currentState.iob.toFixed(2)}U` : '---'}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">COB</span>
            <span className="dash-stat-value" style={{ color: '#14b8a6' }}>
              {currentState ? `${currentState.cob.toFixed(0)}g` : '---'}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Time in Range</span>
            <span className="dash-stat-value" style={{ color: tir >= 70 ? '#34d399' : '#f59e0b' }}>
              {historyData?.bg_readings?.length ? `${tir.toFixed(0)}%` : '---'}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Average BG</span>
            <span className="dash-stat-value">
              {avgBG > 0 ? avgBG.toFixed(0) : '---'}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Site Age</span>
            <span
              className="dash-stat-value"
              style={{
                color:
                  siteAgeHours !== null && siteAgeHours > 168
                    ? 'var(--text-muted)'
                    : siteAgeHours && siteAgeHours > 72
                    ? '#ef4444'
                    : siteAgeHours && siteAgeHours > 48
                    ? '#f59e0b'
                    : '#34d399',
              }}
            >
              {siteAgeHours === null ? '---' : siteAgeHours > 168 ? 'Stale (>7d)' : `${siteAgeHours.toFixed(1)}h`}
            </span>
          </div>
          <div className="dash-stat glass-panel">
            <span className="dash-stat-label">Sensor Age</span>
            <span
              className="dash-stat-value"
              style={{
                color:
                  sensorAgeHours !== null && sensorAgeHours > 360
                    ? 'var(--text-muted)'
                    : sensorAgeHours && sensorAgeHours > 240
                    ? '#ef4444'
                    : sensorAgeHours && sensorAgeHours > 168
                    ? '#f59e0b'
                    : '#ec4899',
              }}
            >
              {sensorAgeHours === null ? '---' : sensorAgeHours > 360 ? 'No CGM' : `${(sensorAgeHours / 24).toFixed(1)}d`}
            </span>
          </div>
        </div>

        {/* Prediction Chart */}
        <div className="dashboard-chart glass-panel">
          <div className="dashboard-chart-header">
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.75rem', flexWrap: 'wrap' }}>
              <div>
                <h2>Glucose Trajectory</h2>
                <span className="text-muted">Last 6 hours with projected trajectory</span>
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                {odeBaseline && odeBaseline.length > 0 && (
                  <button
                    type="button"
                    onClick={() => setShowOdeBaseline((v) => !v)}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '0.3rem',
                      padding: '0.3rem 0.6rem',
                      borderRadius: '999px',
                      border: `1px solid ${showOdeBaseline ? 'var(--accent-primary)' : 'var(--border-color)'}`,
                      background: showOdeBaseline ? 'rgba(99, 102, 241, 0.16)' : 'rgba(15, 23, 42, 0.35)',
                      color: showOdeBaseline ? 'var(--accent-primary)' : 'var(--text-muted)',
                      fontSize: '0.72rem',
                      fontWeight: 600,
                      letterSpacing: '0.03em',
                      cursor: 'pointer',
                    }}
                  >
                    <span style={{
                      width: '10px',
                      height: 0,
                      borderTop: '2px dashed currentColor',
                      display: 'inline-block',
                    }} />
                    Pure ODE
                  </button>
                )}
                {lstmMaxAbsDelta != null && lstmMaxAbsDelta > 0 ? (
                  <span
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '0.3rem',
                      padding: '0.3rem 0.6rem',
                      borderRadius: '999px',
                      border: '1px solid var(--border-color)',
                      background: 'rgba(15, 23, 42, 0.35)',
                      color: 'var(--text-main)',
                      fontSize: '0.72rem',
                      fontWeight: 600,
                      letterSpacing: '0.03em',
                    }}
                    title="Maximum |hybrid − pure ODE| deviation across the horizon"
                  >
                    {`LSTM Δ: ±${lstmMaxAbsDelta.toFixed(1)} mg/dL`}
                  </span>
                ) : (
                  <span
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '0.3rem',
                      padding: '0.3rem 0.6rem',
                      borderRadius: '999px',
                      border: '1px solid var(--border-color)',
                      background: 'rgba(15, 23, 42, 0.35)',
                      color: 'var(--text-muted)',
                      fontSize: '0.72rem',
                      fontWeight: 600,
                      letterSpacing: '0.03em',
                    }}
                    title="LSTM residual merge not active in the latest optimize run"
                  >
                    LSTM: Idle
                  </span>
                )}
              </div>
            </div>
          </div>
          <div style={{ flex: 1, minHeight: 0, width: '100%', marginTop: '0.5rem' }}>
            {chartData.length > 0 ? (
              <ResponsiveContainer width="100%" height="100%">
                <ComposedChart data={chartData} margin={{ top: 10, right: 14, left: -20, bottom: 0 }}>
                  <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)'} />
                  <XAxis
                    dataKey="timestampMs"
                    type="number"
                    scale="time"
                    domain={chartDomain}
                    tickFormatter={(ms) => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}
                    stroke="var(--text-muted)"
                    fontSize={11}
                    minTickGap={45}
                  />
                  <YAxis domain={[40, (dataMax: number) => Math.max(300, Math.ceil((dataMax + 20) / 50) * 50)]} stroke="var(--text-muted)" fontSize={11} />
                  <Tooltip content={(props: any) => renderTrajectoryTooltip(props)} />
                  <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="6 4" />
                  <ReferenceLine y={70} stroke="rgba(239,68,68,0.4)" strokeDasharray="6 4" />
                  <ReferenceLine y={120} stroke="rgba(239,68,68,0.2)" strokeDasharray="3 6" />
                  <ReferenceLine
                    x={nowMarkerMs}
                    stroke="rgba(148,163,184,0.45)"
                    strokeDasharray="3 3"
                    label={{ value: 'NOW', position: 'insideTopRight', fill: '#94a3b8', fontSize: 10 }}
                  />

                  {/* Pure-ODE baseline: subtle dashed line behind the hybrid forecast */}
                  {showOdeBaseline && (
                    <Line
                      type="monotone"
                      dataKey="ode_baseline"
                      stroke="var(--accent-primary)"
                      strokeWidth={1.5}
                      strokeOpacity={0.55}
                      strokeDasharray="5 5"
                      dot={false}
                      isAnimationActive={false}
                      connectNulls={true}
                      name="Pure ODE"
                    />
                  )}
                  <Area
                    type="monotone"
                    dataKey="hist_est_band"
                    stroke="none"
                    fill="var(--accent-cyan)"
                    fillOpacity={0.10}
                    isAnimationActive={false}
                    connectNulls={true}
                    name="EnKF Uncertainty"
                  />
                  <Line
                    type="monotone"
                    dataKey="hist_est_mean"
                    stroke="var(--accent-cyan)"
                    strokeWidth={2}
                    strokeOpacity={0.85}
                    dot={false}
                    isAnimationActive={false}
                    connectNulls={true}
                    name="Model Estimate"
                  />
                  <Area
                    type="monotone"
                    dataKey="pred_band"
                    stroke="none"
                    fill="var(--accent-secondary)"
                    fillOpacity={0.18}
                    isAnimationActive={false}
                    connectNulls={true}
                    name="Forecast Range"
                  />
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
                    dataKey="cgm_bg"
                    stroke="var(--accent-cyan)"
                    strokeWidth={2.5}
                    dot={{ r: 2, fill: 'var(--accent-cyan)' }}
                    isAnimationActive={false}
                    connectNulls={true}
                    name="CGM Glucose"
                    filter="drop-shadow(0 0 6px var(--glow-cyan))"
                  />
                  <Line
                    type="monotone"
                    dataKey="fingerstick_bg"
                    stroke="none"
                    dot={{ r: 5.5, fill: '#f472b6', stroke: '#ffffff', strokeWidth: 1.5 }}
                    isAnimationActive={false}
                    connectNulls={false}
                    name="Fingerstick"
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

        {/* Live Metabolic Telemetry Stat Bars */}
        {currentState?.bio_stats?.stats && currentState.bio_stats.stats.length > 0 && (
          <div className="bio-stats-panel glass-panel">
            <div
              className="bio-stats-header"
              onClick={toggleTelemetryCollapsed}
              role="button"
              tabIndex={0}
              aria-expanded={!telemetryCollapsed}
              title={telemetryCollapsed ? 'Expand Live Metabolic Telemetry' : 'Collapse Live Metabolic Telemetry'}
              style={{ cursor: 'pointer', userSelect: 'none' }}
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                <h3>Live Metabolic Telemetry</h3>
                <span className="bio-stats-badge">47-State ODE · 15-Member EnKF</span>
              </div>
              {telemetryCollapsed
                ? <ChevronRight size={16} color="var(--text-muted)" style={{ flexShrink: 0 }} />
                : <ChevronDown size={16} color="var(--text-muted)" style={{ flexShrink: 0 }} />}
            </div>
            {!telemetryCollapsed && (
            <div className="bio-stats-grid">
              {currentState.bio_stats.stats.map((stat) => {
                const toneColor =
                  stat.tone === 'rose'
                    ? '#ef4444'
                    : stat.tone === 'amber'
                      ? '#f59e0b'
                      : stat.tone === 'cyan'
                        ? '#22d3ee'
                        : '#34d399';
                const toneBg =
                  stat.tone === 'rose'
                    ? 'rgba(239, 68, 68, 0.16)'
                    : stat.tone === 'amber'
                      ? 'rgba(245, 158, 11, 0.16)'
                      : stat.tone === 'cyan'
                        ? 'rgba(34, 211, 238, 0.14)'
                        : 'rgba(52, 211, 153, 0.14)';

                const renderIcon = () => {
                  switch (stat.id) {
                    case 'food_coma':
                      return <Utensils size={16} color={toneColor} />;
                    case 'cognitive_clarity':
                      return <Brain size={16} color={toneColor} />;
                    case 'bonk_risk':
                      return <Activity size={16} color={toneColor} />;
                    case 'sleep_sabotage':
                      return <Moon size={16} color={toneColor} />;
                    case 'pod_fatigue':
                      return <Gauge size={16} color={toneColor} />;
                    default:
                      return <Flame size={16} color={toneColor} />;
                  }
                };

                return (
                  <div key={stat.id} className="bio-stat-card">
                    <div className="bio-stat-top">
                      <div className="bio-stat-title-group">
                        {renderIcon()}
                        <div>
                          <div className="bio-stat-name">{stat.name}</div>
                          <div className="bio-stat-subtitle">{stat.subtitle}</div>
                        </div>
                      </div>
                      <div className="bio-stat-score-group">
                        <span className="bio-stat-score" style={{ color: toneColor }}>
                          {stat.score}
                        </span>
                        <span className="bio-stat-status" style={{ color: toneColor, background: toneBg }}>
                          {stat.status}
                        </span>
                      </div>
                    </div>
                    <div className="bio-stat-track">
                      <div
                        className="bio-stat-fill"
                        style={{
                          width: `${stat.score}%`,
                          background: toneColor,
                          boxShadow: `0 0 10px ${toneBg}`,
                        }}
                      />
                    </div>
                    <p className="bio-stat-summary">{stat.summary}</p>
                    <div className="bio-stat-drivers">
                      {stat.drivers.map((drv, idx) => (
                        <span key={idx} className="bio-driver-chip">
                          {drv}
                        </span>
                      ))}
                    </div>
                  </div>
                );
              })}
            </div>
            )}
          </div>
        )}
      </div>

      {editingEvent && (
        <EventEditModal
          event={editingEvent}
          onClose={() => setEditingEvent(null)}
          onSaved={handleEventMutated}
          showNotification={notify}
        />
      )}
      {deletingEvent && (
        <EventDeleteConfirmModal
          event={deletingEvent}
          onClose={() => setDeletingEvent(null)}
          onDeleted={handleEventMutated}
          showNotification={notify}
        />
      )}
    </div>
  );
};

export default DashboardTab;
