import React, { useState, useEffect, useCallback, useMemo, useRef } from 'react';
import { Area, Line, ComposedChart, XAxis, YAxis, CartesianGrid, ReferenceLine, ReferenceArea, ResponsiveContainer, Tooltip } from 'recharts';
import { TrendingUp, TrendingDown, Minus, Clock, Zap, Coffee, Sun, Syringe, Droplet, Radio, AlertTriangle, Utensils, Brain, Activity, Moon, Gauge, Flame, ChevronDown, ChevronRight, Pencil, Trash2, HeartPulse } from 'lucide-react';
import { fetchHistory, fetchLatestPrediction, fetchCurrentState, logBG, fetchExclusions, deleteExclusion, fetchLatestSiteChange, fetchLatestSensorChange, errorMessage, isAbortError } from '../../api';
import type { HistoricalData, CurrentStateResponse, EditableEvent, ExclusionWindow } from '../../types';
import { EventEditModal, EventDeleteConfirmModal } from '../modals/EventEditModal';
import { SiteChangeModal } from '../modals/SiteChangeModal';
import { useDocumentVisible } from '../../hooks/useDocumentVisible';
import ContextTagControl from '../shared/ContextTagControl';
import { SleepSummaryChip } from '../shared/SleepTelemetry';
import { BedtimeReadinessCard } from '../shared/BedtimeReadinessCard';
import { FluxTugOfWarChart } from '../shared/FluxTugOfWarChart';
import { DashboardChartHeader } from '../shared/DashboardChartHeader';
import { DEFAULT_DASHBOARD_CHART_VIEW, type DashboardChartView } from '../shared/dashboardChartPresentation';
import { presentNextCheckBanner } from './nextCheckPresentation';
import { formatObservedSlope, resolveDashboardTrend } from './dashboardTrend';
import { presentSensorWear } from '../../utils/sensorWearPresentation';
import { HEART_RATE_COLOR, HEART_RATE_DATA_KEY, HEART_RATE_SERIES_NAME, HEART_RATE_STROKE_WIDTH, HEART_RATE_Y_AXIS_ID, formatHeartRateBpm } from '../../heartRate';

/**
 * One merged row on the unified 12-hour dashboard trajectory chart. Each
 * series writes into the shared per-timestamp row; absent values stay
 * undefined so gaps render as gaps (never 0).
 */
interface DashboardChartPoint {
  timestampMs: number;
  time: string;
  fingerstick_bg?: number;
  cgm_bg?: number;
  hist_est_mean?: number;
  hist_est_band?: [number, number];
  pred_mean?: number;
  pred_low?: number;
  pred_high?: number;
  pred_band?: [number, number];
  ode_baseline?: number;
  heart_rate_bpm?: number | null;
}

/** An exclusion window annotated with numeric epoch endpoints for the chart axis. */
interface ExclusionOverlay extends ExclusionWindow {
  startMs: number;
  endMs: number;
  clampedStartMs: number;
  clampedEndMs: number;
}

/** The props Recharts injects into the custom trajectory tooltip content. */
interface TrajectoryTooltipInjectedProps {
  active?: boolean;
  payload?: ReadonlyArray<{ payload?: DashboardChartPoint }>;
  label?: string | number;
}

interface TrajectoryTooltipProps extends TrajectoryTooltipInjectedProps {
  chartData: DashboardChartPoint[];
  exclusions: ExclusionOverlay[];
  theme: string;
  showHeartRate?: boolean;
}

// localStorage key persisting the Live Metabolic Telemetry collapse preference.
const TELEMETRY_COLLAPSED_KEY = 'betadaemon.dashboard.telemetryCollapsed';

const formatExclusionReason = (reason: string) => {
  switch (reason) {
    case 'site_leak':
      return 'Site Leak';
    case 'occlusion':
      return 'Occlusion';
    case 'bad_sensor':
      return 'Bad Sensor';
    case 'illness':
      return 'Illness';
    default:
      return reason || 'Excluded';
  }
};

// Display-only formatter: collapses long fractional serving counts embedded in
// meal names (e.g. "0.3333333333333333x Oats") to a clean 2-dp form ("0.33x
// Oats"). Applied at render time only — stored event data is never modified.
const formatServingCount = (label: string): string =>
  label.replace(/\b\d+\.\d{3,}\b/g, (match) => {
    const n = Number(match);
    return Number.isFinite(n) ? String(Number(n.toFixed(2))) : match;
  });

// Unified trajectory tooltip: ONE shared-timestamp popover covering the model
// curve, the EnKF uncertainty band, CGM, forecast, pure-ODE baseline and any
// fingerstick near that timestamp (with live Δ = Actual − Model).
const TrajectoryTooltip: React.FC<TrajectoryTooltipProps> = ({ active, payload, label, chartData, exclusions, theme, showHeartRate }) => {
  if (!active || !payload || payload.length === 0) return null;
  const hoveredRow = payload[0]?.payload;
  const ts = Number(hoveredRow?.timestampMs ?? label);
  if (!Number.isFinite(ts)) return null;

  // Model/EnKF/forecast rows live on a 5-min grid; only match within half a step.
  const HALF_STEP_MS = 2.5 * 60000;
  let modelRow: DashboardChartPoint | null = null;
  let modelGap = Infinity;
  let cgmRow: DashboardChartPoint | null = null;
  let cgmGap = Infinity;
  let predRow: DashboardChartPoint | null = null;
  let predGap = Infinity;
  let odeRow: DashboardChartPoint | null = null;
  let odeGap = Infinity;
  let actualRow: DashboardChartPoint | null = null;
  let actualGap = Infinity;
  let hrRow: DashboardChartPoint | null = null;
  let hrGap = Infinity;

  for (let i = 0; i < chartData.length; i++) {
    const d = chartData[i];
    const gap = Math.abs(d.timestampMs - ts);
    if (gap > HALF_STEP_MS) continue;
    if (d.hist_est_mean != null && gap < modelGap) { modelGap = gap; modelRow = d; }
    if (d.cgm_bg != null && gap < cgmGap) { cgmGap = gap; cgmRow = d; }
    if (d.pred_mean != null && gap < predGap) { predGap = gap; predRow = d; }
    if (d.ode_baseline != null && gap < odeGap) { odeGap = gap; odeRow = d; }
    if (d.fingerstick_bg != null && gap < actualGap) { actualGap = gap; actualRow = d; }
    if (showHeartRate && d.heart_rate_bpm != null && gap < hrGap) { hrGap = gap; hrRow = d; }
  }

  const fmt = (v: number | null | undefined) => (typeof v === 'number' && Number.isFinite(v) ? `${Math.round(v)}` : '—');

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
  if (showHeartRate && hrRow) rows.push({ label: 'Heart Rate', value: formatHeartRateBpm(hrRow.heart_rate_bpm), color: HEART_RATE_COLOR });
  if (actualRow) {
    rows.push({ label: 'Actual', value: `${fmt(actualRow.fingerstick_bg)} mg/dL`, color: '#f472b6' });
    // Rows are only selected into modelRow/actualRow when their values are
    // non-null; the explicit guards keep the arithmetic render-pure-safe.
    const delta =
      modelRow && actualRow.fingerstick_bg != null && modelRow.hist_est_mean != null
        ? actualRow.fingerstick_bg - modelRow.hist_est_mean
        : null;
    if (delta != null && Number.isFinite(delta)) {
      rows.push({
        label: 'Δ (Actual − Model)',
        value: `${delta >= 0 ? '+' : ''}${Math.round(delta)} mg/dL`,
        color: delta > 0 ? '#f59e0b' : delta < 0 ? '#34d399' : 'var(--text-muted)',
      });
    }
  }
  const activeExcl = Array.isArray(exclusions)
    ? exclusions.find((w) => ts >= w.startMs && ts <= w.endMs)
    : null;
  if (activeExcl) {
    rows.push({
      label: 'Exclusion',
      value: `${formatExclusionReason(activeExcl.reason)} (ignored)`,
      color: '#fbbf24',
    });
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

const DashboardTab: React.FC<{
  theme: string;
  onNavigate: (tab: 'optimize' | 'log', subMode?: 'meal' | 'insulin') => void;
  refreshKey?: number;
  onEventsMutated?: () => void;
  showNotification?: (msg: string, type: 'success' | 'error') => void;
  // Pure-ODE (pre-LSTM-residual) glucose baseline from the latest optimize run.
  odeBaseline?: number[];
  // Max |hybrid − ODE| deviation (mg/dL) across the horizon (0 when no LSTM merge).
  lstmMaxAbsDelta?: number;
  // Wall-clock ms anchor for the start of the ODE baseline curve.
  odeBaselineStartMs?: number;
  // Pump-profile site tracking (provider/pump plan step 2.11): false (MDI,
  // site_life_hours == 0) hides the site-age chip and Site Change quick log
  // and skips the site-age fetch.
  siteTrackingEnabled?: boolean;
  // Active CGM sensor wear lifetime in hours (0/undefined = legacy 240h).
  sensorLifeHours?: number;
  // False for fingerstick-only (BGM) presets; hides the Sensor chip and skips fetch.
  sensorTrackingEnabled?: boolean;
}> = ({
  theme,
  onNavigate,
  refreshKey,
  onEventsMutated,
  showNotification,
  odeBaseline,
  lstmMaxAbsDelta,
  odeBaselineStartMs,
  siteTrackingEnabled = true,
  sensorLifeHours,
  sensorTrackingEnabled = true,
}) => {
  const [currentBG, setCurrentBG] = useState<number | null>(null);
  const [bgTimestamp, setBgTimestamp] = useState<string | null>(null);
  const [bgTrend, setBgTrend] = useState<string>('flat');
  const [predictedBG, setPredictedBG] = useState<number | null>(null);
  const [currentState, setCurrentState] = useState<CurrentStateResponse | null>(null);
  const [fingerstickInput, setFingerstickInput] = useState<string>('');
  const [loggingBG, setLoggingBG] = useState<boolean>(false);
  const [logBGError, setLogBGError] = useState<string | null>(null);
  const [historyData, setHistoryData] = useState<HistoricalData | null>(null);
  const [baseChartData, setBaseChartData] = useState<DashboardChartPoint[]>([]);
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
  // Off-by-default observational heart-rate overlay toggle.
  const [showHeartRate, setShowHeartRate] = useState<boolean>(false);
  // Unified Glucose Trajectory / Flux Tug-of-War card tab, defaulting to Trajectory.
  const [chartView, setChartView] = useState<DashboardChartView>(DEFAULT_DASHBOARD_CHART_VIEW);
  const [clockNow, setClockNow] = useState<Date>(() => new Date());
  const [editingEvent, setEditingEvent] = useState<EditableEvent | null>(null);
  const [deletingEvent, setDeletingEvent] = useState<EditableEvent | null>(null);
  const [siteChangeModalOpen, setSiteChangeModalOpen] = useState<boolean>(false);
  const [exclusions, setExclusions] = useState<ExclusionWindow[]>([]);
  const [expandedTiles, setExpandedTiles] = useState<Record<string, boolean>>({});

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

  const isDocumentVisible = useDocumentVisible();
  const mountedRef = useRef(true);
  const lastLoadRef = useRef<{ time: number; refreshKey: number | undefined }>({ time: 0, refreshKey: undefined });

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadDashboard = useCallback(async (signal?: AbortSignal) => {
    const isStale = () => Boolean(signal?.aborted || !mountedRef.current);
    try {
      const [hist, stateResp, exclList] = await Promise.all([
        fetchHistory(6, signal),
        fetchCurrentState(signal),
        fetchExclusions(24, signal),
      ]);
      if (isStale()) return;

      setExclusions(Array.isArray(exclList) ? exclList : []);
      if (stateResp) {
        setCurrentState(stateResp);
      }

      if (hist) {
        setHistoryData(hist);

        // Calculate stats from real readings in window
        if (hist.bg_readings && hist.bg_readings.length > 0) {
          const readings = hist.bg_readings.map((r) => r.value);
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

        const dataMap = new Map<number, DashboardChartPoint>();
        // Shared get-or-create keeps every series merged into one row per
        // timestamp on the unified 12h axis.
        const pointAt = (ts: number): DashboardChartPoint => {
          let entry = dataMap.get(ts);
          if (!entry) {
            entry = { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) };
            dataMap.set(ts, entry);
          }
          return entry;
        };
        hist.bg_readings?.forEach((bg) => {
          const ts = new Date(bg.timestamp).getTime();
          const entry = pointAt(ts);
          if (bg.source === 'fingerstick' || bg.source === 'fingerstick_hi') {
            entry.fingerstick_bg = bg.value;
          } else {
            entry.cgm_bg = bg.value;
          }
        });

        if (stateResp && stateResp.history_trajectory && stateResp.history_trajectory.length > 0) {
          stateResp.history_trajectory.forEach((pt) => {
            const ts = new Date(pt.timestamp).getTime();
            const entry = pointAt(ts);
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
          const resolvedTrend = resolveDashboardTrend(stateResp);
          if (resolvedTrend) {
            setBgTrend(resolvedTrend);
          }
          const pred30Idx = Math.min(6, stateResp.forecast.length - 1);
          setPredictedBG(Math.round(stateResp.forecast[pred30Idx].mean));

          stateResp.forecast.forEach((pt) => {
            const ts = new Date(pt.timestamp).getTime();
            const entry = pointAt(ts);
            entry.pred_mean = pt.mean;
            entry.pred_low = pt.low;
            entry.pred_high = pt.high;
            entry.pred_band = [pt.low, pt.high];
          });
        } else {
          const latestPred = await fetchLatestPrediction(signal);
          if (isStale()) return;
          if (latestPred && latestPred.curve) {
            const startMs = new Date(latestPred.start_time).getTime();
            latestPred.curve.forEach((val: number, idx: number) => {
              if (val > 0) {
                const ts = startMs + (idx * 5 * 60000);
                pointAt(ts).pred_mean = val;
              }
            });

            const nowMs = Date.now();
            const futureData = Array.from(dataMap.values())
              .filter(d => d.timestampMs >= nowMs && d.pred_mean)
              .sort((a, b) => a.timestampMs - b.timestampMs);

            // futureData rows were filtered to pred_mean != null; the explicit
            // guards keep the arithmetic null-safe.
            if (futureData.length >= 1) {
              const predNow = futureData[0].pred_mean;
              const targetIdx = Math.min(5, futureData.length - 1);
              const pred30m = futureData[targetIdx].pred_mean;
              if (predNow != null && pred30m != null) {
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
        }

        // Observational heart-rate overlay: merged from /api/history activity
        // buckets into the timestamp union BEFORE setBaseChartData. Historical
        // actuals only — HR is never projected into the forecast/prediction
        // half. Null/absent samples stay gaps (connectNulls={false}); bpm is
        // an instantaneous measurement and is never summed or interpolated.
        // HR is clipped to the historical glucose window [minGlucoseEpoch,
        // nowEpoch] so it never extends the Dashboard X-axis earlier than the
        // glucose trajectory (which keeps its normal width).
        const minGlucoseEpoch = Array.from(dataMap.values())
          .filter((d) => d.cgm_bg != null || d.fingerstick_bg != null || d.hist_est_mean != null)
          .reduce<number | null>((min, d) => (min == null || d.timestampMs < min ? d.timestampMs : min), null);
        hist.activity?.forEach((a: { timestamp: string; heart_rate_bpm?: number | null }) => {
          const bpm = a?.heart_rate_bpm;
          if (typeof bpm !== 'number' || !Number.isFinite(bpm)) return;
          const ts = new Date(a.timestamp).getTime();
          if (!Number.isFinite(ts) || ts > nowAnchorMs) return;
          if (minGlucoseEpoch != null && ts < minGlucoseEpoch) return;
          pointAt(ts).heart_rate_bpm = bpm;
        });

        setBaseChartData(Array.from(dataMap.values()).sort((a, b) => a.timestampMs - b.timestampMs));
      }

      // MDI (site_life_hours == 0) has no infusion site: skip the fetch and
      // leave siteAgeHours null so the Site Age chip stays hidden.
      if (siteTrackingEnabled) {
        try {
          const siteData = await fetchLatestSiteChange(signal);
          if (isStale()) return;
          if (siteData && siteData.timestamp) {
            const ageMs = Date.now() - new Date(siteData.timestamp).getTime();
            setSiteAgeHours(ageMs / (1000 * 60 * 60));
          } else {
            setSiteAgeHours(null);
          }
        } catch (e: unknown) {
          if (!isAbortError(e)) {
            console.error('[Dashboard] Failed to fetch site age:', e);
          }
        }
      }

      if (isStale()) return;

      if (sensorTrackingEnabled) {
        try {
          const sensorData = await fetchLatestSensorChange(signal);
          if (isStale()) return;
          if (sensorData && sensorData.timestamp) {
            const ageMs = Date.now() - new Date(sensorData.timestamp).getTime();
            setSensorAgeHours(ageMs / (1000 * 60 * 60));
          } else {
            setSensorAgeHours(null);
          }
        } catch (e: unknown) {
          if (!isAbortError(e)) {
            console.error('[Dashboard] Failed to fetch sensor age:', e);
          }
        }
      } else {
        setSensorAgeHours(null);
      }
    } catch (e: unknown) {
      if (!isAbortError(e)) {
        console.error('[Dashboard] Failed to load:', e);
      }
    }
  }, [siteTrackingEnabled, sensorTrackingEnabled]);

useEffect(() => {
  if (!isDocumentVisible) return;
  const controller = new AbortController();
  let inFlight = false;
  const runPoll = async () => {
    if (inFlight || controller.signal.aborted) return;
    inFlight = true;
    try {
      await loadDashboard(controller.signal);
      if (!controller.signal.aborted && mountedRef.current) {
        lastLoadRef.current = { time: Date.now(), refreshKey };
      }
    } finally {
      inFlight = false;
    }
  };

  if (
    lastLoadRef.current.time === 0 ||
    lastLoadRef.current.refreshKey !== refreshKey ||
    Date.now() - lastLoadRef.current.time >= 60000
  ) {
    runPoll();
  }

  const interval = setInterval(runPoll, 60000); // Refresh every 60s while visible
  return () => {
    clearInterval(interval);
    controller.abort();
  };
}, [loadDashboard, refreshKey, isDocumentVisible]);

useEffect(() => {
  const timer = setInterval(() => setClockNow(new Date()), 60000);
  return () => clearInterval(timer);
}, []);

const handleEventMutated = useCallback(async (updatedState?: CurrentStateResponse) => {
  if (updatedState) {
    setCurrentState(updatedState);
  }
  await loadDashboard();
  onEventsMutated?.();
}, [loadDashboard, onEventsMutated]);

// Merge the live Pure-ODE forecast from /api/state/current (or fallback to latest
// optimize run baseline) onto the unified 12h time axis so Pure ODE and EnKF forecast
// stay synchronized across every tick.
const liveOdeCurve = useMemo(() => {
  const pureOdeForecast = currentState?.pure_ode_forecast;
  if (pureOdeForecast && pureOdeForecast.length > 0) {
    return { curve: pureOdeForecast, startMs: nowMarkerMs };
  }
  if (odeBaseline && odeBaseline.length > 0 && odeBaselineStartMs != null) {
    return { curve: odeBaseline, startMs: odeBaselineStartMs };
  }
  return null;
}, [currentState, nowMarkerMs, odeBaseline, odeBaselineStartMs]);

const chartData = useMemo(() => {
  if (!liveOdeCurve || !showOdeBaseline) {
    return baseChartData;
  }
  const merged = new Map<number, DashboardChartPoint>();
  baseChartData.forEach((d) => merged.set(d.timestampMs, { ...d }));
  const odePointAt = (ts: number): DashboardChartPoint => {
    let entry = merged.get(ts);
    if (!entry) {
      entry = { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) };
      merged.set(ts, entry);
    }
    return entry;
  };
  liveOdeCurve.curve.forEach((val: number, idx: number) => {
    if (val <= 0) return;
    const ts = liveOdeCurve.startMs + idx * 5 * 60000;
    odePointAt(ts).ode_baseline = val;
  });
  return Array.from(merged.values()).sort((a, b) => a.timestampMs - b.timestampMs);
}, [baseChartData, liveOdeCurve, showOdeBaseline]);

const visibleExclusions = useMemo(() => {
  const [domStart, domEnd] = chartDomain;
  return exclusions
    .map((w) => {
      const startMs = new Date(w.start_ts).getTime();
      const endMs = new Date(w.end_ts).getTime();
      if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) return null;
      if (endMs < domStart || startMs > domEnd) return null;
      return {
        ...w,
        startMs,
        endMs,
        clampedStartMs: Math.max(startMs, domStart),
        clampedEndMs: Math.min(endMs, domEnd),
      };
    })
    .filter((x): x is NonNullable<typeof x> => x !== null && x.clampedEndMs > x.clampedStartMs);
}, [exclusions, chartDomain]);

const hasHeartRateData = useMemo(
  () => baseChartData.some((d) => typeof d.heart_rate_bpm === 'number'),
  [baseChartData]
);

const renderTrajectoryTooltip = useCallback(
  (props: TrajectoryTooltipInjectedProps) => <TrajectoryTooltip {...props} chartData={chartData} exclusions={visibleExclusions} theme={theme} showHeartRate={showHeartRate} />,
  [chartData, visibleExclusions, theme, showHeartRate]
);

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

  // Render-pure "minutes ago" formatter: uses the state-driven now-anchor
  // (refreshed by each dashboard poll) instead of calling Date.now() during
  // render.
  const getTimeSince = (ts: string | null) => {
    if (!ts) return '';
    const diff = Math.floor((nowMarkerMs - new Date(ts).getTime()) / 60000);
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
    } catch (err: unknown) {
      setLogBGError(errorMessage(err, 'Failed to log BG reading'));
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
    } catch (err: unknown) {
      setLogBGError(errorMessage(err, 'Failed to log meter HI'));
    } finally {
      setLoggingBG(false);
    }
  };

  const handleDeleteExclusion = async (id: number) => {
    try {
      await deleteExclusion(id);
      notify('Exclusion window removed', 'success');
      await handleEventMutated();
    } catch (err: unknown) {
      notify(errorMessage(err, 'Failed to delete exclusion window'), 'error');
    }
  };

  const recentEvents = useMemo(() => {
    const items: { tsMs: number; label: string; event: EditableEvent }[] = [];
    (historyData?.meals || []).forEach((m) => {
      if (!m.id) return;
      items.push({
        tsMs: new Date(m.timestamp).getTime(),
        label: formatServingCount(m.name || `${m.carbs_g}g carbs`),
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
          caffeine_mg: m.caffeine_mg ?? 0,
          alcohol_grams: m.alcohol_grams ?? 0,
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
    (historyData?.site_changes || []).forEach((sc) => {
      if (!sc.id) return;
      items.push({
        tsMs: new Date(sc.timestamp).getTime(),
        label: `Site Change · ${sc.location || 'Abdomen'}`,
        event: {
          kind: 'site_change',
          id: sc.id,
          timestamp: sc.timestamp,
          location: sc.location || 'Abdomen',
          notes: sc.notes || '',
          previous_site_failed: sc.previous_site_failed,
          failure_lookback_hours: sc.failure_lookback_hours,
        },
      });
    });
    (historyData?.sensor_changes || []).forEach((sc) => {
      if (!sc.id) return;
      items.push({
        tsMs: new Date(sc.timestamp).getTime(),
        label: `Sensor Change · ${sc.location || 'Abdomen'}`,
        event: {
          kind: 'sensor_change',
          id: sc.id,
          timestamp: sc.timestamp,
          location: sc.location || 'Abdomen',
          notes: sc.notes || '',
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
            <span>
              {currentState?.mode === 'no_data'
                ? 'No recent BG'
                : (() => {
                    const slopeLabel = currentState?.cgm_active
                      ? formatObservedSlope(currentState.observed_slope_mg_dl_min)
                      : null;
                    return slopeLabel ? `${getTrendLabel()} (${slopeLabel})` : getTrendLabel();
                  })()}
            </span>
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
          {(() => {
            const banner = presentNextCheckBanner(currentState);
            if (!banner) return null;
            if (banner.kind === 'cgm_active') {
              return (
                <div style={{
                  marginTop: '0.6rem',
                  padding: '0.45rem 0.65rem',
                  borderRadius: '8px',
                  background: 'rgba(52, 211, 153, 0.12)',
                  border: '1px solid rgba(52, 211, 153, 0.35)',
                  fontSize: '0.75rem',
                  display: 'flex',
                  alignItems: 'center',
                  flexWrap: 'wrap',
                  gap: '0.4rem',
                  textAlign: 'left',
                }}>
                  <Radio size={15} color="#34d399" style={{ flexShrink: 0 }} />
                  <span style={{ minWidth: 0, wordBreak: 'break-word' }}>
                    <strong style={{ color: '#34d399' }}>{banner.title}</strong>
                    <span style={{ color: 'var(--text-muted)' }}> · {banner.detail}</span>
                  </span>
                </div>
              );
            }
            const urgencyColor =
              banner.urgency === 'high' ? '#ef4444' : banner.urgency === 'medium' ? '#f59e0b' : '#34d399';
            const urgencyBg =
              banner.urgency === 'high' ? 'rgba(239, 68, 68, 0.14)' : banner.urgency === 'medium' ? 'rgba(245, 158, 11, 0.14)' : 'rgba(52, 211, 153, 0.14)';
            const urgencyBorder =
              banner.urgency === 'high' ? 'rgba(239, 68, 68, 0.45)' : banner.urgency === 'medium' ? 'rgba(245, 158, 11, 0.4)' : 'rgba(52, 211, 153, 0.4)';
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
                flexWrap: 'wrap',
                gap: '0.4rem',
                textAlign: 'left',
              }}>
                <Clock size={15} color={urgencyColor} style={{ flexShrink: 0 }} />
                <span style={{ minWidth: 0, wordBreak: 'break-word' }}>
                  <strong style={{ color: urgencyColor }}>Next Check {banner.countdown}</strong>
                  {banner.clockTime && (
                    <span style={{ color: 'var(--text-muted)' }}> · {banner.clockTime}</span>
                  )}
                  <span style={{ color: 'var(--text-muted)' }}> — {banner.reason}</span>
                  {banner.showIOB && (
                    <span style={{ color: 'var(--text-muted)' }}> · IOB {banner.iob.toFixed(1)}U on board</span>
                  )}
                </span>
              </div>
            );
          })()}
        </div>

        {/* Inline Fingerstick BG Logger */}
        <div className="glass-panel dashboard-fingerstick-log" style={{ padding: '0.8rem 0.95rem' }}>
          <h3 style={{ margin: '0 0 0.5rem 0', fontSize: '0.82rem', display: 'flex', alignItems: 'center', gap: '0.4rem', fontFamily: 'var(--font-title)', color: 'var(--text-main)' }}>
            <Droplet size={14} color="var(--status-info)" />
            <span>Log Fingerstick BG</span>
          </h3>
          <form onSubmit={handleLogFingerstick} style={{ display: 'flex', gap: '0.45rem' }}>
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
                padding: '0.42rem 0.65rem',
                borderRadius: '8px',
                border: '1px solid var(--border-subtle)',
                background: 'var(--bg-inset)',
                color: 'var(--text-main)',
                fontSize: '0.88rem',
              }}
            />
            <button
              type="submit"
              disabled={loggingBG}
              className="btn-primary"
              style={{ padding: '0.42rem 0.8rem', fontSize: '0.8rem', borderRadius: '8px', flexShrink: 0 }}
            >
              {loggingBG ? 'Saving...' : 'Log BG'}
            </button>
          </form>
          <div style={{ display: 'grid', gridTemplateColumns: siteTrackingEnabled ? '1fr 1fr' : '1fr', gap: '0.45rem', marginTop: '0.45rem' }}>
            <button
              type="button"
              disabled={loggingBG}
              onClick={handleLogHighCensored}
              className="btn-danger-subtle"
              style={{ minWidth: 0, padding: '0.32rem 0.5rem', fontSize: '0.73rem' }}
            >
              Log HI (&gt;600)
            </button>
            {siteTrackingEnabled && (
              <button
                type="button"
                disabled={loggingBG}
                onClick={() => setSiteChangeModalOpen(true)}
                className="btn-secondary"
                style={{ minWidth: 0, padding: '0.32rem 0.5rem', fontSize: '0.73rem', borderRadius: '8px' }}
              >
                Site Change
              </button>
            )}
          </div>
          {logBGError && (
            <div style={{ color: 'var(--status-crit-text)', fontSize: '0.74rem', marginTop: '0.35rem' }}>{logBGError}</div>
          )}
        </div>

        {/* Compact Quick Actions Strip */}
        <div className="dashboard-quick-actions-strip">
          <button type="button" className="quick-strip-btn" onClick={() => onNavigate('optimize', 'meal')}>
            <Zap size={16} />
            <span>Optimize</span>
          </button>
          <button type="button" className="quick-strip-btn" onClick={() => onNavigate('log', 'meal')}>
            <Coffee size={16} />
            <span>Log Meal</span>
          </button>
          <button type="button" className="quick-strip-btn" onClick={() => onNavigate('log', 'insulin')}>
            <Syringe size={16} />
            <span>Log Insulin</span>
          </button>
        </div>

        {/* Observational daily-context quick tags (additive; never affects model/replay).
            Collapsible on mobile (<640px, collapsed by default) so the trajectory
            chart stays reachable without scrolling past observability controls. */}
        <ContextTagControl showNotification={notify} collapsible />

        {/* Recent Activity */}
        <div className="dashboard-recent glass-panel">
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
                  ) : ev.kind === 'site_change' ? (
                    <Activity size={14} className="recent-icon site" />
                  ) : ev.kind === 'sensor_change' ? (
                    <Radio size={14} className="recent-icon sensor" />
                  ) : (
                    <Droplet size={14} className="recent-icon fingerstick" />
                  )}
                  <div className="recent-info" style={{ minWidth: 0 }}>
                    <span className="recent-name" style={{ minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{item.label}</span>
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

      {/* Right Column: Live Triad + Status Strip + Chart First + Progressive Telemetry */}
      <div className="dashboard-right-col">
        <div className="dashboard-top-bar">
          {/* Live Control Triad completion: IOB + COB alongside Hero BG */}
          <div className="dashboard-triad-stats">
            <div className="dash-stat-compact glass-panel">
              <span className="dash-stat-label">IOB</span>
              <span className="dash-stat-value" style={{ color: 'var(--status-warn)' }}>
                {currentState ? `${currentState.iob.toFixed(2)}U` : '—'}
              </span>
              {(currentState?.upcoming_bolus_u ?? 0) > 0 && (
                <span
                  className="tabular-nums"
                  style={{ fontSize: '0.7rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}
                >
                  +{currentState!.upcoming_bolus_u!.toFixed(1)}U
                  {currentState!.next_bolus_in_min ? ` in ${currentState!.next_bolus_in_min}m` : ' remaining'}
                </span>
              )}
            </div>
            <div className="dash-stat-compact glass-panel">
              <span className="dash-stat-label">COB</span>
              <span className="dash-stat-value" style={{ color: 'var(--accent-primary)' }}>
                {currentState ? `${currentState.cob.toFixed(0)}g` : '—'}
              </span>
              {(currentState?.upcoming_carbs_g ?? 0) > 0 && (
                <span
                  className="tabular-nums"
                  style={{ fontSize: '0.7rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}
                >
                  +{Math.round(currentState!.upcoming_carbs_g!)}g
                  {currentState!.next_meal_in_min ? ` in ${currentState!.next_meal_in_min}m` : ' upcoming'}
                </span>
              )}
            </div>
          </div>

          {/* Demoted Secondary / Slow-Changing Status Strip */}
          <div className="dashboard-status-strip glass-panel">
            <div className="status-chip">
              <span className="status-chip-label">Avg BG (6h)</span>
              <span className="status-chip-val">{avgBG > 0 ? `${avgBG.toFixed(0)} mg/dL` : '—'}</span>
            </div>
            <div className={`status-chip ${historyData?.bg_readings?.length ? (tir >= 70 ? 'ok' : 'warn') : ''}`}>
              <span className="status-chip-label">TIR (6h)</span>
              <span className="status-chip-val">{historyData?.bg_readings?.length ? `${tir.toFixed(0)}%` : '—'}</span>
            </div>
            {siteTrackingEnabled && (
            <div
              className={`status-chip ${
                siteAgeHours === null
                  ? ''
                  : siteAgeHours > 168 || siteAgeHours > 48
                    ? (siteAgeHours > 72 && siteAgeHours <= 168 ? 'crit' : 'warn')
                    : 'ok'
              }`}
            >
              <span className="status-chip-label">Site Age</span>
              <span className="status-chip-val">
                {siteAgeHours === null ? '—' : siteAgeHours > 168 ? 'Stale (>7d)' : `${siteAgeHours.toFixed(1)}h`}
              </span>
            </div>
            )}
            {sensorTrackingEnabled && (() => {
              const sensorWear = presentSensorWear(sensorAgeHours, sensorLifeHours);
              return (
                <div className={`status-chip ${sensorWear.tone}`}>
                  <span className="status-chip-label">Sensor</span>
                  <span className="status-chip-val">{sensorWear.label}</span>
                </div>
              );
            })()}
            {/* Observational trailing-24h sleep union (additive; never a model input) */}
            <SleepSummaryChip />
          </div>
        </div>

        {currentState?.bedtime_readiness && (
          <BedtimeReadinessCard
            readiness={currentState.bedtime_readiness}
            eveningOnly
            now={clockNow}
          />
        )}

        {/* Unified Prediction & Flux Chart Card */}
        {(() => {
          const hasFluxPanel = Boolean(currentState && currentState.mode !== 'no_data');
          const effectiveChartView: DashboardChartView = hasFluxPanel ? chartView : 'trajectory';
          return (
            <div className="dashboard-chart glass-panel">
              <DashboardChartHeader
                view={effectiveChartView}
                onChangeView={setChartView}
                hasFlux={hasFluxPanel}
                fluxSummary={currentState?.flux_summary}
                fluxTimeline={currentState?.flux_timeline}
              >
                {visibleExclusions.map((w) => (
                  <span
                    key={`excl-badge-${w.id}`}
                    className="tabular-nums"
                    title={`${formatExclusionReason(w.reason)}: ${new Date(w.start_ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}–${new Date(w.end_ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}${w.notes ? ` · ${w.notes}` : ''}`}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '0.35rem',
                      padding: '0.26rem 0.55rem',
                      borderRadius: '999px',
                      border: '1px solid rgba(245, 158, 11, 0.45)',
                      background: 'rgba(245, 158, 11, 0.12)',
                      color: '#fbbf24',
                      fontSize: '0.71rem',
                      fontWeight: 600,
                    }}
                  >
                    <AlertTriangle size={12} />
                    <span>Excluded: {formatExclusionReason(w.reason)}</span>
                    <button
                      type="button"
                      onClick={() => handleDeleteExclusion(w.id)}
                      title="Remove exclusion window"
                      aria-label="Remove exclusion window"
                      style={{
                        background: 'transparent',
                        border: 'none',
                        color: 'inherit',
                        cursor: 'pointer',
                        padding: 0,
                        lineHeight: 1,
                        fontSize: '0.82rem',
                        opacity: 0.85,
                      }}
                    >
                      ×
                    </button>
                  </span>
                ))}
                {hasHeartRateData && (
                  <button
                    type="button"
                    onClick={() => setShowHeartRate((v) => !v)}
                    aria-pressed={showHeartRate}
                    aria-label="Toggle heart-rate overlay"
                    title="Toggle heart-rate overlay (missing samples render as gaps, never 0)"
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '0.3rem',
                      padding: '0.28rem 0.6rem',
                      borderRadius: '999px',
                      border: `1px solid ${showHeartRate ? 'rgba(251,113,133,0.5)' : 'var(--border-subtle)'}`,
                      background: showHeartRate ? 'rgba(251,113,133,0.12)' : 'var(--bg-inset)',
                      color: showHeartRate ? HEART_RATE_COLOR : 'var(--text-muted)',
                      fontSize: '0.72rem',
                      fontWeight: 600,
                      letterSpacing: '0.03em',
                      cursor: 'pointer',
                    }}
                  >
                    <HeartPulse size={12} />
                    Show HR
                  </button>
                )}
                {liveOdeCurve && liveOdeCurve.curve.length > 0 && (
                  <button
                    type="button"
                    onClick={() => setShowOdeBaseline((v) => !v)}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '0.3rem',
                      padding: '0.28rem 0.6rem',
                      borderRadius: '999px',
                      border: `1px solid ${showOdeBaseline ? 'var(--accent-primary-border)' : 'var(--border-subtle)'}`,
                      background: showOdeBaseline ? 'var(--accent-primary-soft)' : 'var(--bg-inset)',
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
                    className="tabular-nums"
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '0.3rem',
                      padding: '0.28rem 0.6rem',
                      borderRadius: '999px',
                      border: '1px solid var(--border-subtle)',
                      background: 'var(--bg-inset)',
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
                      padding: '0.28rem 0.6rem',
                      borderRadius: '999px',
                      border: '1px solid var(--border-subtle)',
                      background: 'var(--bg-inset)',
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
              </DashboardChartHeader>
              {effectiveChartView === 'flux' ? (
                <div style={{ flex: 1, minHeight: 0, width: '100%', marginTop: '0.35rem' }}>
                  <FluxTugOfWarChart
                    embedded
                    timeline={currentState?.flux_timeline}
                    summary={currentState?.flux_summary}
                  />
                </div>
              ) : (
                <div style={{ flex: 1, minHeight: 0, width: '100%', marginTop: '0.35rem' }}>
                  {chartData.length > 0 ? (
                    <ResponsiveContainer width="100%" height="100%">
                      <ComposedChart data={chartData} margin={{ top: 10, right: 14, left: -20, bottom: 0 }}>
                        <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(15,23,42,0.05)'} />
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
                        {showHeartRate && (
                          <YAxis
                            yAxisId={HEART_RATE_Y_AXIS_ID}
                            orientation="right"
                            domain={[40, 200]}
                            stroke="var(--text-muted)"
                            fontSize={11}
                            width={34}
                            tickFormatter={(v: number) => `${Math.round(v)}`}
                          />
                        )}
                        <Tooltip content={renderTrajectoryTooltip} />
                        <ReferenceLine y={180} stroke="rgba(245, 158, 11, 0.35)" strokeDasharray="6 4" />
                        <ReferenceLine y={70} stroke="rgba(239, 68, 68, 0.4)" strokeDasharray="6 4" />
                        <ReferenceLine y={120} stroke="rgba(16, 185, 129, 0.22)" strokeDasharray="3 6" />
                        <ReferenceLine
                          x={nowMarkerMs}
                          stroke="rgba(148,163,184,0.45)"
                          strokeDasharray="3 3"
                          label={{ value: 'NOW', position: 'insideTopRight', fill: '#94a3b8', fontSize: 10 }}
                        />
                        {visibleExclusions.map((w) => (
                          <ReferenceArea
                            key={`excl-area-${w.id}`}
                            x1={w.clampedStartMs}
                            x2={w.clampedEndMs}
                            fill="rgba(245, 158, 11, 0.11)"
                            stroke="rgba(245, 158, 11, 0.35)"
                            strokeDasharray="3 3"
                            ifOverflow="extendDomain"
                          />
                        ))}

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
                        />
                        <Line
                          type="monotone"
                          dataKey="fingerstick_bg"
                          stroke="none"
                          dot={{ r: 5.5, fill: '#38bdf8', stroke: '#ffffff', strokeWidth: 1.5 }}
                          isAnimationActive={false}
                          connectNulls={false}
                          name="Fingerstick"
                        />
                        {/* Observational heart-rate overlay: thin line on an
                            independent right-hand bpm axis. connectNulls={false}
                            keeps null/absent samples as visible gaps — never 0,
                            never bridged, never forecast. */}
                        {showHeartRate && (
                          <Line
                            type="monotone"
                            yAxisId={HEART_RATE_Y_AXIS_ID}
                            dataKey={HEART_RATE_DATA_KEY}
                            stroke={HEART_RATE_COLOR}
                            strokeWidth={HEART_RATE_STROKE_WIDTH}
                            strokeOpacity={0.35}
                            dot={false}
                            isAnimationActive={false}
                            connectNulls={false}
                            name={HEART_RATE_SERIES_NAME}
                          />
                        )}
                      </ComposedChart>
                    </ResponsiveContainer>
                  ) : (
                    <div className="loading-screen" style={{ height: '100%' }}>
                      <div className="loader-spinner" />
                      <p className="text-muted">Loading glucose data...</p>
                    </div>
                  )}
                </div>
              )}
            </div>
          );
        })()}

        {/* Live Metabolic Telemetry Stat Bars (Progressive Disclosure) */}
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
            <>
            <div className="bio-stats-grid">
              {currentState.bio_stats.stats.map((stat) => {
                const isAlert =
                  stat.tone === 'rose' ||
                  stat.status.toUpperCase() === 'HIGH' ||
                  stat.status.toUpperCase() === 'IMPAIRED';
                const isExpanded = expandedTiles[stat.id] ?? isAlert;

                const toneColor =
                  stat.tone === 'rose'
                    ? 'var(--status-crit)'
                    : stat.tone === 'amber'
                      ? 'var(--status-warn)'
                      : stat.tone === 'cyan'
                        ? 'var(--status-info)'
                        : 'var(--status-ok)';
                const toneBg =
                  stat.tone === 'rose'
                    ? 'var(--status-crit-soft)'
                    : stat.tone === 'amber'
                      ? 'var(--status-warn-soft)'
                      : stat.tone === 'cyan'
                        ? 'var(--status-info-soft)'
                        : 'var(--status-ok-soft)';

                const renderIcon = () => {
                  switch (stat.id) {
                    case 'food_coma':
                      return <Utensils size={15} color={toneColor} />;
                    case 'cognitive_clarity':
                      return <Brain size={15} color={toneColor} />;
                    case 'bonk_risk':
                      return <Activity size={15} color={toneColor} />;
                    case 'sleep_sabotage':
                      return <Moon size={15} color={toneColor} />;
                    case 'pod_fatigue':
                      return <Gauge size={15} color={toneColor} />;
                    default:
                      return <Flame size={15} color={toneColor} />;
                  }
                };

                return (
                  <button
                    key={stat.id}
                    type="button"
                    className={`bio-stat-card ${isAlert ? 'is-alert' : ''} ${isExpanded ? 'is-expanded' : ''}`}
                    aria-expanded={isExpanded}
                    onClick={() =>
                      setExpandedTiles((prev) => ({ ...prev, [stat.id]: !isExpanded }))
                    }
                  >
                    <div className="bio-stat-top">
                      <div className="bio-stat-title-group">
                        {renderIcon()}
                        <div className="bio-stat-name">{stat.name}</div>
                      </div>
                      <div className="bio-stat-score-group">
                        <span className="bio-stat-score" style={{ color: toneColor }}>
                          {stat.score}
                        </span>
                        <span className="bio-stat-status" style={{ color: toneColor, background: toneBg }}>
                          {stat.status}
                        </span>
                        {isExpanded
                          ? <ChevronDown size={13} color="var(--text-muted)" />
                          : <ChevronRight size={13} color="var(--text-muted)" />}
                      </div>
                    </div>
                    <div className="bio-stat-track">
                      <div
                        className="bio-stat-fill"
                        style={{
                          width: `${stat.score}%`,
                          background: toneColor,
                        }}
                      />
                    </div>
                    {isExpanded && (
                      <div className="bio-stat-details">
                        <div className="bio-stat-subtitle">{stat.subtitle}</div>
                        <p className="bio-stat-summary">{stat.summary}</p>
                        <div className="bio-stat-drivers">
                          {stat.drivers.map((drv, idx) => (
                            <span key={idx} className="bio-driver-chip">
                              {drv}
                            </span>
                          ))}
                        </div>
                      </div>
                    )}
                  </button>
                );
              })}
            </div>
            {currentState.morning_forcing && (() => {
              const mf = currentState.morning_forcing;
              const wakeLabel = mf.wake_time_utc
                ? `Wake ${new Date(mf.wake_time_utc).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`
                : 'No wake data';
              return (
                <div
                  className="inset-panel tabular-nums"
                  style={{
                    marginTop: '0.75rem',
                    padding: '0.65rem 0.8rem',
                    display: 'grid',
                    gridTemplateColumns: 'repeat(auto-fit, minmax(150px, 1fr))',
                    gap: '0.55rem 0.9rem',
                    fontSize: '0.76rem',
                  }}
                >
                  <div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', color: 'var(--text-muted)', fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.04em' }}>
                      <Sun size={12} color="var(--status-warn)" />
                      <span>Dawn (A_dawn +{Math.round(mf.a_dawn * 100)}%)</span>
                    </div>
                    <div style={{ color: 'var(--text-main)', fontWeight: 700, marginTop: '0.15rem' }}>
                      EGP {mf.dawn_mult.toFixed(2)}x
                    </div>
                  </div>
                  <div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', color: 'var(--text-muted)', fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.04em' }}>
                      <Activity size={12} color="var(--accent-primary)" />
                      <span>FOTF (A_fotf +{Math.round(mf.a_fotf * 100)}%)</span>
                    </div>
                    <div style={{ color: 'var(--text-main)', fontWeight: 700, marginTop: '0.15rem' }}>
                      EGP {mf.fotf_mult.toFixed(2)}x · <span style={{ color: 'var(--text-muted)', fontWeight: 500 }}>{wakeLabel}</span>
                    </div>
                  </div>
                  <div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', color: 'var(--text-muted)', fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.04em' }}>
                      <Coffee size={12} color="var(--status-info)" />
                      <span>Caffeine Load</span>
                    </div>
                    <div style={{ color: 'var(--text-main)', fontWeight: 700, marginTop: '0.15rem' }}>
                      {mf.active_caffeine_mg.toFixed(0)} mg
                      {mf.active_caffeine_mg > 0 && (
                        <span style={{ color: 'var(--text-muted)', fontWeight: 500 }}>
                          {' '}· U_mus {(mf.caffeine_is_factor * 100).toFixed(0)}% · EGP {mf.caffeine_egp_mult.toFixed(2)}x
                        </span>
                      )}
                    </div>
                  </div>
                  <div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', color: 'var(--text-muted)', fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.04em' }}>
                      <Droplet size={12} color="var(--status-warn)" />
                      <span>Alcohol EGP</span>
                    </div>
                    <div style={{ color: 'var(--text-main)', fontWeight: 700, marginTop: '0.15rem' }}>
                      {(mf.active_alcohol_grams ?? 0).toFixed(1)} g
                      {(mf.active_alcohol_grams ?? 0) > 1.0 ? (
                        <span style={{ color: 'var(--text-muted)', fontWeight: 500 }}>
                          {' '}· EGP {(mf.alcohol_egp_factor ?? 1).toFixed(2)}x (-{Math.round((1 - (mf.alcohol_egp_factor ?? 1)) * 100)}%)
                        </span>
                      ) : (
                        <span style={{ color: 'var(--text-muted)', fontWeight: 500 }}>
                          {' '}· EGP 1.00x
                        </span>
                      )}
                    </div>
                  </div>
                </div>
              );
            })()}
            </>
            )}
          </div>
        )}
      </div>

      {siteChangeModalOpen && (
        <SiteChangeModal
          onClose={() => setSiteChangeModalOpen(false)}
          onSaved={handleEventMutated}
          showNotification={notify}
        />
      )}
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
