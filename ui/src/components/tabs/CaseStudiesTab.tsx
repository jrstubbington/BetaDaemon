import React, { useState, useEffect, useCallback, useMemo, useRef } from 'react';
import {
  ComposedChart, Line, XAxis, YAxis, CartesianGrid, Tooltip,
  ResponsiveContainer, ReferenceLine, ReferenceArea
} from 'recharts';
import { RefreshCw, Utensils, Syringe, AlertTriangle, Star, Trash2, Search, StickyNote, HeartPulse, Activity } from 'lucide-react';
import {
  fetchCaseStudies,
  autoDetectCaseStudies,
  toggleCaseStudyStar,
  updateCaseStudyNotes,
  updateCaseStudyQuality,
  deleteCaseStudy,
  errorMessage,
  isAbortError,
  type CaseStudiesResponse,
  type CaseStudyQualityOverride,
  type CaseStudyWindow,
} from '../../api';
import { HEART_RATE_COLOR, HEART_RATE_DATA_KEY, HEART_RATE_SERIES_NAME, HEART_RATE_Y_AXIS_ID, formatHeartRateBpm } from '../../heartRate';
import { CGM_SENSOR_CEILING_MG_DL, formatCgmCapBadge, splitPredictionOverflow } from './caseStudyCensoring';
import {
  DEFAULT_FLUX_UNITS,
  FLUX_COLORS,
  FLUX_SERIES_NAMES,
  computeFluxYDomain,
  formatFluxValue,
} from './caseStudyFluxes';
import {
  computeCaseStudyKPIs,
  filterCaseStudiesByQuality,
  formatDataQualityBadge,
  isCaseStudyVerified,
  type CaseStudyQualityView,
} from './caseStudyQuality';

/** One row of a case-study trajectory chart (5-minute steps from chartOrigin). */
interface CaseStudyChartRow {
  time: number;
  timeLabel: string;
  contextBG?: number;
  actualBG?: number;
  predictedBG?: number;
  predictedOverflowBG?: number;
  heart_rate_bpm?: number | null;
  flux_ra?: number;
  flux_disposal?: number;
  flux_net_egp?: number;
}

const CHART_HEIGHT = 220;
const FLUX_CHART_HEIGHT = 128;
const FLUX_PANEL_HEIGHT = FLUX_CHART_HEIGHT + 34; // legend strip + spacing + mini-chart
const SHARED_Y_AXIS_WIDTH = 56;
const EMPTY_WINDOWS: CaseStudyWindow[] = [];

// Module-level pure helpers keep chart configuration references (tick
// formatters, domain functions, tooltip formatter) stable across renders.
const typeColor = (eventType: string) => {
  switch (eventType) {
    case 'meal': return 'var(--accent-primary)';
    case 'correction': return 'var(--status-warn)';
    case 'hypo': return 'var(--status-crit)';
    default: return 'var(--status-info)';
  }
};

const rmseColor = (rmse: number) => {
  if (rmse < 20) return '#34d399';
  if (rmse < 35) return '#f59e0b';
  return '#ef4444';
};

const formatTimestamp = (ts: string) => {
  try {
    const d = new Date(ts);
    return d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' +
           d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  } catch { return ts; }
};

const formatAxisMin = (v: number) => {
  if (v === 0) return 'T₀';
  const sign = v > 0 ? '+' : '-';
  const abs = Math.abs(v);
  if (abs >= 60) {
    if (abs % 60 === 0) return `${sign}${abs / 60}h`;
    return `${sign}${(abs / 60).toFixed(1).replace(/\.0$/, '')}h`;
  }
  return `${sign}${abs}m`;
};

const formatTooltipMin = (label: unknown) => {
  const v = typeof label === 'number' ? label : Number(label);
  if (!Number.isFinite(v)) return String(label);
  if (v === 0) return 'T₀ (0m)';
  const sign = v > 0 ? '+' : '-';
  const abs = Math.abs(v);
  const hrs = Math.floor(abs / 60);
  const mins = abs % 60;
  const hm = hrs > 0 ? (mins > 0 ? `${hrs}h ${mins}m` : `${hrs}h`) : `${mins}m`;
  return `T${sign}${hm} (${sign}${abs}m)`;
};

const yDomainMax = (dataMax: number) => Math.max(300, Math.ceil((dataMax + 20) / 50) * 50);

const tooltipFormatter = (value: unknown, name: unknown) => {
  const labelMap: Record<string, string> = {
    actualBG: 'Actual BG',
    predictedBG: 'Predicted BG',
    predictedOverflowBG: 'Predicted BG (>400 cap)',
    contextBG: 'Warmup BG',
  };
  // Unit-aware: the observational heart-rate trace reports bpm, not mg/dL.
  // Null/absent samples render as an em dash — never 0.
  if (String(name) === HEART_RATE_SERIES_NAME) {
    return [formatHeartRateBpm(typeof value === 'number' ? value : null), HEART_RATE_SERIES_NAME];
  }
  const num = typeof value === 'number' ? value : Number(value);
  const formatted = value != null && Number.isFinite(num) ? `${Math.round(num)} mg/dL` : String(value ?? '—');
  return [formatted, labelMap[String(name)] || String(name)];
};

const CHART_MARGIN = { top: 10, right: 10, left: -20, bottom: 0 };
const FLUX_CHART_MARGIN = { top: 6, right: 10, left: -20, bottom: 0 };

const CaseStudiesTab: React.FC<{ theme: string }> = ({ theme }) => {
  const [data, setData] = useState<CaseStudiesResponse | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [isDetecting, setIsDetecting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [detectNote, setDetectNote] = useState<string | null>(null);
  const [showStarredOnly, setShowStarredOnly] = useState(false);
  const [qualityView, setQualityView] = useState<CaseStudyQualityView>('verified');
  const [autoBasalSim, setAutoBasalSim] = useState(true);
  const [causalIsm, setCausalIsm] = useState(false);
  const [windowMode, setWindowMode] = useState<'dynamic' | 'fixed'>('dynamic');

  // Aborts the in-flight evaluation on unmount, option changes, refresh, and
  // Strict Mode effect replay; guards against stale responses racing.
  const abortRef = useRef<AbortController | null>(null);
  const aliveRef = useRef(true);

  const loadData = useCallback(async () => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    setIsLoading(true);
    setError(null);
    try {
      const result = await fetchCaseStudies(autoBasalSim, windowMode, controller.signal, causalIsm);
      if (!aliveRef.current || controller.signal.aborted) return;
      setData(result);
    } catch (e: unknown) {
      if (!aliveRef.current || controller.signal.aborted || isAbortError(e)) return;
      setError(errorMessage(e, 'Failed to load case studies'));
    } finally {
      if (aliveRef.current && !controller.signal.aborted) setIsLoading(false);
    }
  }, [autoBasalSim, windowMode, causalIsm]);

  useEffect(() => {
    aliveRef.current = true;
    const run = async () => {
      await loadData();
    };
    void run();
    return () => {
      aliveRef.current = false;
      abortRef.current?.abort();
    };
  }, [loadData]);

  const handleAutoDetect = async () => {
    setIsDetecting(true);
    setDetectNote(null);
    try {
      const result = await autoDetectCaseStudies(168);
      if (!aliveRef.current) return;
      if (result.skipped > 0) {
        const firstReason = result.skipped_reasons?.[0] ? ` (${result.skipped_reasons[0]})` : '';
        setDetectNote(`Pinned ${result.pinned} coherent case(s); skipped ${result.skipped} with incomplete sync/bolus data${firstReason}.`);
      } else if (result.pinned > 0) {
        setDetectNote(`Pinned ${result.pinned} coherent case(s).`);
      } else {
        setDetectNote('No new coherent case studies found in the last 7 days.');
      }
      if (result.pinned > 0) {
        await loadData();
      }
    } catch (e: unknown) {
      if (!aliveRef.current) return;
      setError(errorMessage(e, 'Auto-detect failed'));
    } finally {
      if (aliveRef.current) setIsDetecting(false);
    }
  };

  // Stable identities so React.memo'd cards skip re-render on unrelated
  // parent updates (e.g. App-level sync polling).
  const handleStar = useCallback(async (id: number) => {
    await toggleCaseStudyStar(id);
    setData(prev => {
      if (!prev) return prev;
      return {
        ...prev,
        windows: prev.windows.map(w =>
          w.caseStudyId === id ? { ...w, starred: !w.starred } : w
        ),
      };
    });
  }, []);

  const handleDelete = useCallback(async (id: number) => {
    await deleteCaseStudy(id);
    setData(prev => {
      if (!prev) return prev;
      return { ...prev, windows: prev.windows.filter(w => w.caseStudyId !== id) };
    });
  }, []);

  const handleQualityChange = useCallback(async (id: number, override: CaseStudyQualityOverride) => {
    await updateCaseStudyQuality(id, override);
    await loadData();
  }, [loadData]);

  // Derived aggregates: memoized before the early returns below so hook order
  // is unconditional and reference churn does not revisit every card.
  const windows = data?.windows ?? EMPTY_WINDOWS;
  const displayWindows = useMemo(() => {
    const byQuality = filterCaseStudiesByQuality(windows, qualityView);
    return showStarredOnly ? byQuality.filter(w => w.starred) : byQuality;
  }, [windows, qualityView, showStarredOnly]);
  const starredCount = useMemo(
    () => windows.reduce((s, w) => s + (w.starred ? 1 : 0), 0),
    [windows]
  );
  const kpis = useMemo(
    () => computeCaseStudyKPIs(windows, qualityView === 'all'),
    [windows, qualityView]
  );
  const { avgRMSE, avgClarkeA: avgClarke, avgCGEGA, scoredCount, verifiedCount, excludedCount } = kpis;
  // Shared bpm domain across ALL cards so heart-rate traces are directly
  // comparable between case studies (never normalized per card).
  const heartRateDomain = useMemo<[number, number]>(() => {
    let min = Infinity;
    let max = -Infinity;
    windows.forEach((w) => {
      (w.heartRate || []).forEach((p) => {
        if (typeof p.bpm === 'number' && Number.isFinite(p.bpm)) {
          if (p.bpm < min) min = p.bpm;
          if (p.bpm > max) max = p.bpm;
        }
      });
    });
    if (!Number.isFinite(min) || !Number.isFinite(max)) return [40, 180];
    return [
      Math.max(30, Math.floor((min - 10) / 10) * 10),
      Math.min(220, Math.ceil((max + 10) / 10) * 10),
    ];
  }, [windows]);

  if (isLoading) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', gap: '1.5rem' }}>
        <div className="loader-spinner" />
        <p style={{ color: 'var(--text-muted)', fontFamily: 'var(--font-title)' }}>
          Evaluating pinned case studies with current model...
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

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem', height: '100%', overflow: 'auto', minWidth: 0 }} className="custom-scroll">
      {/* Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexShrink: 0, flexWrap: 'wrap', gap: '0.75rem' }}>
        <div>
          <h2 style={{ margin: 0, fontFamily: 'var(--font-title)', fontSize: '1.5rem' }}>
            Pinned Case Studies
          </h2>
          <p style={{ margin: '0.25rem 0 0', color: 'var(--text-muted)', fontSize: '0.85rem' }}>
            {data?.modelName || 'Stubbington-Padova'} — {windows.length} pinned events ({starredCount} starred)
          </p>
        </div>
        <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
          <button
            className="quick-action-btn"
            onClick={handleAutoDetect}
            style={{ width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem' }}
            disabled={isDetecting}
          >
            <Search size={14} /> {isDetecting ? 'Scanning...' : 'Auto-Detect Cases'}
          </button>
          <div style={{ display: 'inline-flex', borderRadius: '8px', border: '1px solid var(--border-color)', overflow: 'hidden' }} role="group" aria-label="Case study quality filter">
            {([
              { id: 'verified', label: `Verified (${verifiedCount})` },
              { id: 'all', label: `All (${windows.length})` },
              { id: 'excluded', label: `Excluded (${excludedCount})` },
            ] as const).map((opt) => {
              const active = qualityView === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setQualityView(opt.id)}
                  style={{
                    border: 'none',
                    padding: '0.45rem 0.7rem',
                    fontSize: '0.76rem',
                    fontWeight: 600,
                    cursor: 'pointer',
                    background: active ? 'rgba(20,184,166,0.18)' : 'transparent',
                    color: active ? 'var(--accent-primary)' : 'var(--text-muted)',
                  }}
                >
                  {opt.label}
                </button>
              );
            })}
          </div>
          <button
            className="quick-action-btn"
            onClick={() => setShowStarredOnly(!showStarredOnly)}
            style={{
              width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem',
              borderColor: showStarredOnly ? 'rgba(250,204,21,0.6)' : undefined,
              background: showStarredOnly ? 'rgba(250,204,21,0.08)' : undefined,
            }}
          >
            <Star size={14} fill={showStarredOnly ? 'rgba(250,204,21,0.8)' : 'none'} /> {showStarredOnly ? 'Show All' : 'Starred Only'}
          </button>
          <button
            className="quick-action-btn"
            onClick={() => setAutoBasalSim(!autoBasalSim)}
            title="Toggle simulated closed-loop virtual auto-basal modulation vs. pure open-loop physics"
            style={{
              width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem',
              borderColor: autoBasalSim ? 'rgba(56,189,248,0.65)' : undefined,
              background: autoBasalSim ? 'rgba(56,189,248,0.12)' : undefined,
              color: autoBasalSim ? '#38bdf8' : undefined,
            }}
          >
            Auto-Basal Sim: {autoBasalSim ? 'ON' : 'OFF'}
          </button>
          <button
            className="quick-action-btn"
            aria-pressed={causalIsm}
            onClick={() => setCausalIsm(!causalIsm)}
            title="Seed each pinned case study with causal live EnKF Rolling ISM up to t₀⁻ (zero future leakage) instead of static champion ISM"
            style={{
              width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem',
              borderColor: causalIsm ? 'rgba(167,139,250,0.65)' : undefined,
              background: causalIsm ? 'rgba(167,139,250,0.12)' : undefined,
              color: causalIsm ? '#a78bfa' : undefined,
            }}
          >
            Causal ISM: {causalIsm ? 'ON' : 'OFF'}
          </button>
          <button
            className="quick-action-btn"
            onClick={() => setWindowMode(windowMode === 'dynamic' ? 'fixed' : 'dynamic')}
            title="Dynamic adapts warmup (4-8h on prior meals/boluses) and tail (6-12h on fat/protein >= 30g or COB/FFA decay) with exclusion truncation; Fixed uses legacy 6h/6h"
            style={{
              width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem',
              borderColor: windowMode === 'dynamic' ? 'rgba(20,184,166,0.65)' : undefined,
              background: windowMode === 'dynamic' ? 'rgba(20,184,166,0.12)' : undefined,
              color: windowMode === 'dynamic' ? 'var(--accent-primary)' : undefined,
            }}
          >
            Window: {windowMode === 'dynamic' ? 'Dynamic' : 'Fixed 6h'}
          </button>
          <button
            className="quick-action-btn"
            onClick={loadData}
            style={{ width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem' }}
            disabled={isLoading}
          >
            <RefreshCw size={14} /> Re-evaluate
          </button>
        </div>
      </div>

      {/* Auto-detect coherence summary note */}
      {detectNote && (
        <div
          className="glass-panel"
          style={{
            padding: '0.65rem 1rem',
            fontSize: '0.82rem',
            color: 'var(--text-main)',
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            gap: '0.75rem',
            borderColor: 'rgba(20, 184, 166, 0.35)',
          }}
        >
          <span>{detectNote}</span>
          <button
            onClick={() => setDetectNote(null)}
            style={{ background: 'transparent', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', fontSize: '0.8rem' }}
          >
            Dismiss
          </button>
        </div>
      )}

      {/* Aggregate Stats */}
      {windows.length > 0 && (
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(140px, 1fr))', gap: '0.75rem', flexShrink: 0 }}>
          <div className="stat-card" style={{ padding: '0.85rem', textAlign: 'center' }}>
            <div className="stat-label" style={{ marginBottom: '0.25rem' }}>Avg RMSE</div>
            <div className="tabular-nums" style={{ fontSize: '1.5rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: scoredCount === 0 ? 'var(--text-muted)' : avgRMSE < 20 ? 'var(--status-ok)' : avgRMSE < 35 ? 'var(--status-warn)' : 'var(--status-crit)' }}>
              {scoredCount > 0 ? avgRMSE.toFixed(1) : '—'}
            </div>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)' }}>
              {qualityView === 'all' ? 'mg/dL · all cases' : 'mg/dL · verified only'}
            </div>
          </div>
          <div className="stat-card" style={{ padding: '0.85rem', textAlign: 'center' }}>
            <div className="stat-label" style={{ marginBottom: '0.25rem' }}>Clarke Zone A</div>
            <div className="tabular-nums" style={{ fontSize: '1.5rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: scoredCount === 0 ? 'var(--text-muted)' : avgClarke > 85 ? 'var(--status-ok)' : avgClarke > 70 ? 'var(--status-warn)' : 'var(--status-crit)' }}>
              {scoredCount > 0 ? `${avgClarke.toFixed(0)}%` : '—'}
            </div>
          </div>
          <div className="stat-card" style={{ padding: '0.85rem', textAlign: 'center' }}>
            <div className="stat-label" style={{ marginBottom: '0.25rem' }}>CG-EGA Accurate</div>
            <div className="tabular-nums" style={{ fontSize: '1.5rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: scoredCount === 0 ? 'var(--text-muted)' : avgCGEGA > 80 ? 'var(--status-ok)' : avgCGEGA > 60 ? 'var(--status-warn)' : 'var(--status-crit)' }}>
              {scoredCount > 0 ? `${avgCGEGA.toFixed(0)}%` : '—'}
            </div>
          </div>
          <div className="stat-card" style={{ padding: '0.85rem', textAlign: 'center' }}>
            <div className="stat-label" style={{ marginBottom: '0.25rem' }}>Pinned Cases</div>
            <div className="tabular-nums" style={{ fontSize: '1.5rem', fontWeight: 800, fontFamily: 'var(--font-title)' }}>
              {windows.length}
            </div>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', marginTop: '0.15rem' }}>
              ({verifiedCount} verified · {excludedCount} excluded)
            </div>
          </div>
          <div className="stat-card" style={{ padding: '0.85rem', textAlign: 'center' }}>
            <div className="stat-label" style={{ marginBottom: '0.25rem' }}>Starred</div>
            <div className="tabular-nums" style={{ fontSize: '1.5rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: 'var(--status-warn)' }}>
              {starredCount}
            </div>
          </div>
        </div>
      )}

      {/* Empty state */}
      {windows.length === 0 && (
        <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', flex: 1, gap: '1rem' }}>
          <p style={{ color: 'var(--text-muted)', fontSize: '1rem' }}>No pinned case studies yet.</p>
          <p style={{ color: 'var(--text-muted)', fontSize: '0.85rem', maxWidth: 400, textAlign: 'center' }}>
            Click "Auto-Detect Cases" to scan your history for meals, corrections, and hypo episodes.
          </p>
          <button className="quick-action-btn" onClick={handleAutoDetect} style={{ width: 'auto', padding: '0.75rem 1.5rem' }} disabled={isDetecting}>
            <Search size={16} /> {isDetecting ? 'Scanning...' : 'Auto-Detect Cases'}
          </button>
        </div>
      )}

      {/* Case Study Cards */}
      <div style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem', minWidth: 0 }}>
        {displayWindows.map((win) => (
          <CaseStudyCard
            key={win.caseStudyId}
            window={win}
            theme={theme}
            causalIsm={Boolean(data?.causalIsm)}
            heartRateDomain={heartRateDomain}
            onStar={handleStar}
            onDelete={handleDelete}
            onQualityChange={handleQualityChange}
          />
        ))}
        {windows.length > 0 && displayWindows.length === 0 && (
          <div className="glass-panel" style={{ padding: '1.5rem', textAlign: 'center', color: 'var(--text-muted)', fontSize: '0.85rem' }}>
            No case studies match this filter. Switch to <strong>All ({windows.length})</strong> to inspect excluded cards.
          </div>
        )}
      </div>
    </div>
  );
};

interface CaseStudyChartProps {
  window: CaseStudyWindow;
  theme: string;
  showHeartRate?: boolean;
  showFluxes?: boolean;
  heartRateDomain?: [number, number];
}

// Chart-only child: owns all expensive chart data derivation so unmounting an
// off-screen chart also releases its derived data, and notes/editor state in
// the parent card never re-renders a mounted chart.
const CaseStudyChart = React.memo<CaseStudyChartProps>(({ window: win, theme, showHeartRate, showFluxes, heartRateDomain }) => {
  // Narrow dependencies: starring replaces the window object but keeps the
  // trajectory array identities, so points are not rebuilt on star toggles.
  const chartData = useMemo(() => {
    // Sparse heart-rate join: stepIndex maps 1:1 onto the existing
    // five-minute rows (stepIndex * 5 minutes relative to chartOrigin, where
    // stepIndex 0 is chartOrigin and the pinned event sits at +5 min). Nulls
    // and steps with no sample stay gaps — the HR Line renders with
    // connectNulls={false}; bpm is never summed or interpolated.
    const hrByStep = new Map<number, number | null>();
    (win.heartRate || []).forEach((p) => {
      if (Number.isFinite(p.stepIndex)) hrByStep.set(p.stepIndex, p.bpm);
    });
    const fluxByStep = new Map<number, { ra: number; disposal: number; net_egp: number }>();
    (win.fluxes || []).forEach((f) => {
      if (Number.isFinite(f.stepIndex)) fluxByStep.set(f.stepIndex, f);
    });
    const data: CaseStudyChartRow[] = [];
    win.contextBGs.forEach((bg, i) => {
      const stepIndex = i - win.contextBGs.length;
      const timeMin = stepIndex * 5;
      const row: CaseStudyChartRow = { time: timeMin, timeLabel: `${timeMin}`, contextBG: bg > 0 ? bg : undefined };
      if (hrByStep.has(stepIndex)) row.heart_rate_bpm = hrByStep.get(stepIndex) ?? null;
      const fx = fluxByStep.get(stepIndex);
      if (fx) {
        row.flux_ra = fx.ra;
        row.flux_disposal = fx.disposal;
        row.flux_net_egp = fx.net_egp;
      }
      data.push(row);
    });
    const { inRange, overflow, hasOverflow } = splitPredictionOverflow(win.predictions);
    const maxLen = Math.max(win.actualBGs.length, win.predictions.length);
    for (let i = 0; i < maxLen; i++) {
      const timeMin = i * 5;
      const row: CaseStudyChartRow = {
        time: timeMin, timeLabel: `+${timeMin}`,
        actualBG: win.actualBGs[i] > 0 ? win.actualBGs[i] : undefined,
        predictedBG: inRange[i],
        predictedOverflowBG: overflow[i],
      };
      if (hrByStep.has(i)) row.heart_rate_bpm = hrByStep.get(i) ?? null;
      const fx = fluxByStep.get(i);
      if (fx) {
        row.flux_ra = fx.ra;
        row.flux_disposal = fx.disposal;
        row.flux_net_egp = fx.net_egp;
      }
      data.push(row);
    }
    return { data, hasOverflow };
  }, [win.contextBGs, win.actualBGs, win.predictions, win.heartRate, win.fluxes]);

  const mealMarkers = useMemo(() => [
    ...(win.contextMealEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.carbsG.toFixed(0)}g`, carbsG: e.carbsG })),
    ...(win.mealEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.carbsG.toFixed(0)}g`, carbsG: e.carbsG })),
  ], [win.contextMealEvents, win.mealEvents]);

  const bolusMarkers = useMemo(() => [
    ...(win.contextBolusEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.units.toFixed(1)}U`, units: e.units })),
    ...(win.bolusEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.units.toFixed(1)}U`, units: e.units })),
  ], [win.contextBolusEvents, win.bolusEvents]);

  // One-pass grouping by time (Map preserves the original Set insertion
  // order) instead of repeated per-time filters over the marker arrays.
  const eventMarkers = useMemo(() => {
    const byTime = new Map<number, { carbs: number; units: number; meals: number; boluses: number }>();
    for (const m of mealMarkers) {
      const g = byTime.get(m.time) ?? { carbs: 0, units: 0, meals: 0, boluses: 0 };
      g.carbs += m.carbsG;
      g.meals += 1;
      byTime.set(m.time, g);
    }
    for (const b of bolusMarkers) {
      const g = byTime.get(b.time) ?? { carbs: 0, units: 0, meals: 0, boluses: 0 };
      g.units += b.units;
      g.boluses += 1;
      byTime.set(b.time, g);
    }
    return Array.from(byTime.entries()).map(([time, g], i) => {
      let text = '';
      if (g.meals > 0) text += `🍽 ${g.carbs.toFixed(0)}g `;
      if (g.boluses > 0) text += `💉 ${g.units.toFixed(1)}U`;

      // Determine color based on what's present
      const color = g.meals > 0 && g.boluses > 0 ? 'rgba(255, 255, 255, 0.8)' :
                    g.meals > 0 ? 'rgba(45,212,191,0.8)' : 'rgba(251,191,36,0.8)';

      // Alternate vertical positions to reduce crowding for adjacent events
      const position: 'top' | 'insideTop' | 'insideTopLeft' =
        i % 3 === 0 ? 'top' : i % 3 === 1 ? 'insideTop' : 'insideTopLeft';

      return { time, text: text.trim(), color, position };
    });
  }, [mealMarkers, bolusMarkers]);

  const tailH = win.tailHours ?? (Math.max(win.actualBGs.length, win.predictions.length) * 5) / 60;
  const eventColor = typeColor(win.eventType);

  const tooltipContentStyle = useMemo(() => ({
    background: theme === 'dark' ? 'rgba(15, 23, 42, 0.95)' : 'rgba(255, 255, 255, 0.95)',
    borderRadius: '10px', border: '1px solid var(--border-color)',
    backdropFilter: 'blur(8px)', fontSize: '0.8rem',
  }), [theme]);

  const showCeilingLine = chartData.hasOverflow || (win.clipped_pct ?? 0) > 0 || Boolean(win.clipped_start);
  const fluxUnits = win.fluxUnits || DEFAULT_FLUX_UNITS;
  const hasFluxes = (win.fluxes?.length ?? 0) > 0;
  const syncId = `case-study-${win.caseStudyId}`;
  const fluxDomain = useMemo(() => computeFluxYDomain(chartData.data), [chartData.data]);
  const fluxTooltipFormatter = useCallback((value: unknown, name: unknown) => {
    const label = String(name);
    const num = typeof value === 'number' ? value : Number(value);
    const isSigned = label === FLUX_SERIES_NAMES.netEgp;
    return [formatFluxValue(Number.isFinite(num) ? num : null, fluxUnits, isSigned), label];
  }, [fluxUnits]);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: showFluxes && hasFluxes ? '0.4rem' : 0 }}>
      <ResponsiveContainer width="100%" height={CHART_HEIGHT} minWidth={0}>
        <ComposedChart syncId={syncId} data={chartData.data} margin={CHART_MARGIN}>
          <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(0,0,0,0.04)'} />
          <XAxis dataKey="time" stroke="var(--text-muted)" fontSize={10}
            tickFormatter={formatAxisMin} minTickGap={30} />
          <YAxis width={SHARED_Y_AXIS_WIDTH} domain={[40, yDomainMax]} stroke="var(--text-muted)" fontSize={10} />
          {showHeartRate && (
            // Hidden independent bpm axis on a domain shared across all cards.
            <YAxis yAxisId={HEART_RATE_Y_AXIS_ID} hide domain={heartRateDomain} />
          )}
          <Tooltip
            labelFormatter={formatTooltipMin}
            formatter={tooltipFormatter}
            contentStyle={tooltipContentStyle}
          />
          <ReferenceArea y1={70} y2={180} fill={theme === 'dark' ? 'rgba(52,211,153,0.03)' : 'rgba(52,211,153,0.05)'} />
          <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="6 4" />
          <ReferenceLine y={70} stroke="rgba(239,68,68,0.3)" strokeDasharray="6 4" />
          {showCeilingLine && (
            <ReferenceLine y={CGM_SENSOR_CEILING_MG_DL} stroke="rgba(148,163,184,0.45)" strokeDasharray="4 4"
              label={{ value: 'CGM 400 cap', position: 'insideTopRight', fontSize: 9, fill: 'var(--text-muted)' }} />
          )}
          <ReferenceLine x={0} stroke="rgba(255,255,255,0.15)" strokeDasharray="4 4" />
          {tailH > 6.05 && (
            <ReferenceLine x={360} stroke="rgba(148,163,184,0.28)" strokeDasharray="3 3"
              label={{ value: '+6h', position: 'insideTopRight', fontSize: 9, fill: 'var(--text-muted)' }} />
          )}
          <ReferenceLine x={5} stroke={eventColor} strokeDasharray="2 2"
            label={{ value: '▼ EVENT', position: 'top', fontSize: 9, fill: eventColor }} />

          {/* Observational heart-rate trace: subtle background line behind the
              glucose curves; connectNulls={false} keeps null/absent steps as
              visible gaps — never 0, never bridged, never projected. */}
          {showHeartRate && (
            <Line
              yAxisId={HEART_RATE_Y_AXIS_ID}
              type="monotone"
              dataKey={HEART_RATE_DATA_KEY}
              stroke={HEART_RATE_COLOR}
              strokeWidth={1}
              strokeOpacity={0.55}
              dot={false}
              connectNulls={false}
              isAnimationActive={false}
              name={HEART_RATE_SERIES_NAME}
            />
          )}
          <Line type="monotone" dataKey="contextBG"
            stroke={theme === 'dark' ? 'rgba(148,163,184,0.4)' : 'rgba(100,116,139,0.4)'}
            strokeWidth={1.5} dot={false} connectNulls isAnimationActive={false} name="contextBG" />
          <Line type="monotone" dataKey="actualBG"
            stroke={theme === 'dark' ? 'rgba(255,255,255,0.85)' : 'rgba(15,23,42,0.85)'}
            strokeWidth={2} dot={{ r: 1, fill: theme === 'dark' ? 'rgba(255,255,255,0.6)' : 'rgba(15,23,42,0.6)' }}
            connectNulls isAnimationActive={false} name="actualBG" />
          <Line type="monotone" dataKey="predictedBG" stroke="var(--accent-primary)" strokeWidth={2.5}
            dot={false} connectNulls isAnimationActive={false} name="predictedBG" />
          {chartData.hasOverflow && (
            <Line type="monotone" dataKey="predictedOverflowBG" stroke="var(--accent-primary)" strokeWidth={2}
              strokeDasharray="5 3" strokeOpacity={0.85} dot={false} connectNulls={false}
              isAnimationActive={false} name="predictedOverflowBG" />
          )}

          {eventMarkers.map((marker, i) => (
            <ReferenceLine
              key={`event-line-${i}`}
              x={marker.time}
              stroke={marker.color}
              strokeOpacity={0.4}
              strokeDasharray="3 3"
              label={{ value: marker.text, position: marker.position, fontSize: 9, fill: marker.color }}
            />
          ))}
        </ComposedChart>
      </ResponsiveContainer>
      {showFluxes && hasFluxes && (
        <div style={{ borderTop: '1px solid var(--border-subtle)', paddingTop: '0.35rem' }}>
          <div style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            flexWrap: 'wrap',
            gap: '0.4rem 0.75rem',
            fontSize: '0.68rem',
            color: 'var(--text-muted)',
            paddingLeft: '0.5rem',
            paddingRight: '0.5rem',
            marginBottom: '0.15rem',
          }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', fontWeight: 600 }}>
                <span style={{ width: '10px', height: '2px', borderRadius: '2px', background: FLUX_COLORS.ra }} />
                {FLUX_SERIES_NAMES.ra}
              </span>
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', fontWeight: 600 }}>
                <span style={{ width: '10px', height: '2px', borderRadius: '2px', background: FLUX_COLORS.disposal }} />
                {FLUX_SERIES_NAMES.disposal}
              </span>
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', fontWeight: 600 }}>
                <span style={{ width: '10px', height: '2px', borderRadius: '2px', background: FLUX_COLORS.netEgp }} />
                {FLUX_SERIES_NAMES.netEgp}
              </span>
            </div>
            <span style={{ fontVariantNumeric: 'tabular-nums', opacity: 0.85 }}>{fluxUnits}</span>
          </div>
          <ResponsiveContainer width="100%" height={FLUX_CHART_HEIGHT} minWidth={0}>
            <ComposedChart syncId={syncId} data={chartData.data} margin={FLUX_CHART_MARGIN}>
              <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(0,0,0,0.04)'} />
              <XAxis dataKey="time" stroke="var(--text-muted)" fontSize={9}
                tickFormatter={formatAxisMin} minTickGap={30} />
              <YAxis width={SHARED_Y_AXIS_WIDTH} domain={fluxDomain} stroke="var(--text-muted)" fontSize={9}
                tickFormatter={(v: number) => Number.isFinite(v) ? v.toFixed(1) : ''} />
              <Tooltip
                labelFormatter={formatTooltipMin}
                formatter={fluxTooltipFormatter}
                contentStyle={tooltipContentStyle}
              />
              <ReferenceLine y={0} stroke={theme === 'dark' ? 'rgba(148,163,184,0.35)' : 'rgba(100,116,139,0.4)'} strokeDasharray="4 4" />
              <ReferenceLine x={0} stroke="rgba(255,255,255,0.15)" strokeDasharray="4 4" />
              {tailH > 6.05 && (
                <ReferenceLine x={360} stroke="rgba(148,163,184,0.28)" strokeDasharray="3 3" />
              )}
              <ReferenceLine x={5} stroke={eventColor} strokeDasharray="2 2" strokeOpacity={0.7} />
              <Line type="monotone" dataKey="flux_ra" stroke={FLUX_COLORS.ra} strokeWidth={1.75}
                dot={false} connectNulls={false} isAnimationActive={false} name={FLUX_SERIES_NAMES.ra} />
              <Line type="monotone" dataKey="flux_disposal" stroke={FLUX_COLORS.disposal} strokeWidth={1.75}
                dot={false} connectNulls={false} isAnimationActive={false} name={FLUX_SERIES_NAMES.disposal} />
              <Line type="monotone" dataKey="flux_net_egp" stroke={FLUX_COLORS.netEgp} strokeWidth={1.75}
                dot={false} connectNulls={false} isAnimationActive={false} name={FLUX_SERIES_NAMES.netEgp} />
            </ComposedChart>
          </ResponsiveContainer>
        </div>
      )}
    </div>
  );
});

interface CaseStudyCardProps {
  window: CaseStudyWindow;
  theme: string;
  causalIsm?: boolean;
  onStar: (id: number) => void;
  onDelete: (id: number) => void;
  onQualityChange: (id: number, override: CaseStudyQualityOverride) => Promise<void>;
  heartRateDomain?: [number, number];
}

const CaseStudyCard = React.memo<CaseStudyCardProps>(({ window: win, theme, causalIsm, heartRateDomain, onStar, onDelete, onQualityChange }) => {
  const [showNotes, setShowNotes] = useState(false);
  // Per-card, off-by-default heart-rate and metabolic-flux overlay toggles.
  const [showHeartRate, setShowHeartRate] = useState(false);
  const [showFluxes, setShowFluxes] = useState(false);
  const hasFluxes = (win.fluxes?.length ?? 0) > 0;
  const [notes, setNotes] = useState(win.notes || '');
  const [saving, setSaving] = useState(false);
  const [savingQuality, setSavingQuality] = useState(false);
  // Environments without IntersectionObserver (e.g. old browsers/tests)
  // simply keep charts mounted.
  const [chartVisible, setChartVisible] = useState(() => typeof IntersectionObserver === 'undefined');
  const chartSlotRef = useRef<HTMLDivElement | null>(null);

  // Lazy chart mounting: mount the SVG chart as the card approaches the
  // viewport, unmount it once the card is far off-screen. Two observers give
  // hysteresis so slow scrolling near a boundary does not thrash. Both are
  // disconnected on unmount; visibility state is local per card, so deleted
  // or filtered-out cards leave no bookkeeping behind.
  useEffect(() => {
    const el = chartSlotRef.current;
    if (!el) return;
    if (typeof IntersectionObserver === 'undefined') return;
    const mountObserver = new IntersectionObserver((entries) => {
      if (entries.some(e => e.isIntersecting)) setChartVisible(true);
    }, { root: null, rootMargin: '600px 0px' });
    const unmountObserver = new IntersectionObserver((entries) => {
      if (entries.every(e => !e.isIntersecting)) setChartVisible(false);
    }, { root: null, rootMargin: '1600px 0px' });
    mountObserver.observe(el);
    unmountObserver.observe(el);
    return () => {
      mountObserver.disconnect();
      unmountObserver.disconnect();
    };
  }, []);

  const handleSaveNotes = async () => {
    setSaving(true);
    await updateCaseStudyNotes(win.caseStudyId, notes);
    setSaving(false);
    setShowNotes(false);
  };

  const warmupH = win.warmupHours ?? (win.contextBGs.length * 5) / 60;
  const tailH = win.tailHours ?? (Math.max(win.actualBGs.length, win.predictions.length) * 5) / 60;
  const fmtHours = (h: number) => `${h.toFixed(1).replace(/\.0$/, '')}h`;
  const isExtended = Boolean(win.dynamicBounds && (warmupH > 4.05 || tailH > 6.05));
  const cgmCapBadge = formatCgmCapBadge(win.clipped_pct, win.clipped_start);
  const qualityBadge = formatDataQualityBadge(win);
  const verified = isCaseStudyVerified(win);
  const qualityBadgeStyle = qualityBadge?.tone === 'red'
    ? { background: 'rgba(239,68,68,0.12)', border: '1px solid rgba(239,68,68,0.4)', color: '#ef4444' }
    : qualityBadge?.tone === 'amber'
      ? { background: 'rgba(245,158,11,0.12)', border: '1px solid rgba(245,158,11,0.4)', color: '#f59e0b' }
      : { background: 'rgba(148,163,184,0.12)', border: '1px solid rgba(148,163,184,0.4)', color: 'var(--text-muted)' };

  return (
    <div className="glass-panel" style={{ padding: '1.25rem', borderColor: win.starred ? 'rgba(250,204,21,0.3)' : undefined, opacity: verified ? 1 : 0.78 }}>
      {/* Header row */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '0.75rem', flexWrap: 'wrap', gap: '0.5rem' }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.6rem', flexWrap: 'wrap' }}>
          <span style={{
            padding: '0.25rem 0.75rem', borderRadius: '20px', fontSize: '0.75rem',
            fontWeight: 700, background: typeColor(win.eventType), color: '#fff',
          }}>
            {win.eventType?.toUpperCase() || 'EVENT'}
          </span>
          <span style={{ fontSize: '0.85rem', fontWeight: 700, color: 'var(--text-main)' }}>
            {win.label}
          </span>
          <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>
            {formatTimestamp(win.eventTimestamp)}
          </span>
          <span
            title={`Pre-meal warmup ${fmtHours(warmupH)} (${win.contextBGs.length} steps) -> Post-meal tail ${fmtHours(tailH)} (${Math.max(win.actualBGs.length, win.predictions.length)} steps)`}
            style={{
              padding: '0.15rem 0.5rem',
              borderRadius: '12px',
              fontSize: '0.7rem',
              fontWeight: 600,
              border: `1px solid ${isExtended ? 'rgba(20,184,166,0.45)' : 'var(--border-color)'}`,
              background: isExtended ? 'rgba(20,184,166,0.1)' : 'rgba(148,163,184,0.08)',
              color: isExtended ? 'var(--accent-primary)' : 'var(--text-muted)',
            }}
          >
            {fmtHours(warmupH)} → {fmtHours(tailH)}
          </span>
          {causalIsm && typeof win.appliedIsm === 'number' && Number.isFinite(win.appliedIsm) && win.appliedIsm > 0 && (
            <span
              className="tabular-nums"
              title="Causal live EnKF Rolling ISM estimated up to t₀⁻ (strictly prior to this event)"
              style={{
                padding: '0.15rem 0.5rem',
                borderRadius: '12px',
                fontSize: '0.68rem',
                fontWeight: 600,
                background: 'rgba(167,139,250,0.12)',
                border: '1px solid rgba(167,139,250,0.4)',
                color: '#a78bfa',
              }}
            >
              ISM {win.appliedIsm.toFixed(2)}×
            </span>
          )}
          {win.priorContamination && (
            <span
              title={win.priorEventDetail || 'Prior meal/bolus in 4-8h lookback extended warmup'}
              style={{
                padding: '0.15rem 0.5rem',
                borderRadius: '12px',
                fontSize: '0.68rem',
                fontWeight: 600,
                background: 'rgba(56,189,248,0.12)',
                border: '1px solid rgba(56,189,248,0.35)',
                color: '#38bdf8',
              }}
            >
              Warmup +
            </span>
          )}
          {win.truncatedByExclusion && (
            <span
              title="Tail capped early before an exclusion window"
              style={{
                padding: '0.15rem 0.5rem',
                borderRadius: '12px',
                fontSize: '0.68rem',
                fontWeight: 600,
                background: 'rgba(245,158,11,0.12)',
                border: '1px solid rgba(245,158,11,0.4)',
                color: '#f59e0b',
              }}
            >
              Exclusion Cap
            </span>
          )}
          {qualityBadge && (
            <span
              title={qualityBadge.title}
              style={{
                padding: '0.15rem 0.5rem',
                borderRadius: '12px',
                fontSize: '0.68rem',
                fontWeight: 600,
                ...qualityBadgeStyle,
              }}
            >
              {qualityBadge.label}
            </span>
          )}
          {cgmCapBadge && (
            <span
              title="CGM saturates at [40, 401] mg/dL; scoring is censored in sensor space while dashed curve shows uncapped ODE trajectory"
              style={{
                padding: '0.15rem 0.5rem',
                borderRadius: '12px',
                fontSize: '0.68rem',
                fontWeight: 600,
                background: 'rgba(148,163,184,0.12)',
                border: '1px solid rgba(148,163,184,0.4)',
                color: 'var(--text-muted)',
              }}
            >
              {cgmCapBadge}
            </span>
          )}
          {win.hasMeal && (
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)' }}>
              <Utensils size={12} /> {win.mealEvents?.reduce((s, e) => s + e.carbsG, 0).toFixed(0)}g
            </span>
          )}
          {win.hasCorrection && (
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)' }}>
              <Syringe size={12} /> {win.bolusEvents?.reduce((s, e) => s + e.units, 0).toFixed(1)}U
            </span>
          )}
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
          {(win.heartRate?.length ?? 0) > 0 && (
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
          {hasFluxes && (
            <button
              type="button"
              onClick={() => setShowFluxes((v) => !v)}
              aria-pressed={showFluxes}
              aria-label="Toggle metabolic flux mini-chart"
              title="Toggle modeled Ra / Disposal / Net EGP flux mini-chart"
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: '0.3rem',
                padding: '0.28rem 0.6rem',
                borderRadius: '999px',
                border: `1px solid ${showFluxes ? 'rgba(245,158,11,0.5)' : 'var(--border-subtle)'}`,
                background: showFluxes ? 'rgba(245,158,11,0.12)' : 'var(--bg-inset)',
                color: showFluxes ? FLUX_COLORS.ra : 'var(--text-muted)',
                fontSize: '0.72rem',
                fontWeight: 600,
                letterSpacing: '0.03em',
                cursor: 'pointer',
              }}
            >
              <Activity size={12} />
              Show Fluxes
            </button>
          )}
          <div style={{ display: 'flex', gap: '1rem', fontSize: '0.75rem', fontWeight: 700 }}>
            <span>RMSE: <span style={{ color: rmseColor(win.rmse), fontSize: '0.9rem' }}>{win.rmse.toFixed(1)}</span></span>
            <span style={{ color: 'var(--text-muted)' }}>Clarke A: {win.clarkeZoneA.toFixed(0)}%</span>
            <span style={{ color: 'var(--text-muted)' }}>CG-EGA: {win.cgegaAccurate.toFixed(0)}%</span>
          </div>
          <button onClick={() => setShowNotes(!showNotes)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: notes ? 'var(--accent-primary)' : 'var(--text-muted)', padding: '4px' }} title="Notes">
            <StickyNote size={16} />
          </button>
          <button onClick={() => onStar(win.caseStudyId)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: win.starred ? 'rgba(250,204,21,0.9)' : 'var(--text-muted)', padding: '4px' }} title={win.starred ? 'Unstar' : 'Star for paper'}>
            <Star size={16} fill={win.starred ? 'rgba(250,204,21,0.9)' : 'none'} />
          </button>
          <button onClick={() => onDelete(win.caseStudyId)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: 'var(--text-muted)', padding: '4px', opacity: 0.5 }} title="Delete">
            <Trash2 size={14} />
          </button>
        </div>
      </div>

      {/* Notes & Quality Gate editor */}
      {showNotes && (
        <div style={{ marginBottom: '0.75rem', display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap', fontSize: '0.78rem' }}>
            <label htmlFor={`quality-${win.caseStudyId}`} style={{ color: 'var(--text-muted)', fontWeight: 600 }}>
              Quality Gate:
            </label>
            <select
              id={`quality-${win.caseStudyId}`}
              value={win.data_quality_override || ''}
              disabled={savingQuality}
              onChange={async (e) => {
                setSavingQuality(true);
                try {
                  await onQualityChange(win.caseStudyId, e.target.value as CaseStudyQualityOverride);
                } finally {
                  setSavingQuality(false);
                }
              }}
              style={{
                padding: '0.3rem 0.5rem', borderRadius: '6px', fontSize: '0.78rem',
                border: '1px solid var(--border-color)', background: 'rgba(0,0,0,0.2)',
                color: 'var(--text-main)', fontFamily: 'inherit',
              }}
            >
              <option value="">Auto (OP5 / AI / Ethanol)</option>
              <option value="incomplete_log">Incomplete Log</option>
              <option value="data_anomaly">Data Anomaly</option>
            </select>
            {win.data_quality_reason && (
              <span style={{ color: 'var(--text-muted)', fontSize: '0.72rem' }}>
                {win.data_quality_reason}
              </span>
            )}
          </div>
          <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'flex-start' }}>
            <textarea
              value={notes}
              onChange={e => setNotes(e.target.value)}
              placeholder="Add notes about this case study..."
              style={{
                flex: 1, padding: '0.5rem 0.75rem', borderRadius: '8px', fontSize: '0.8rem',
                border: '1px solid var(--border-color)', background: 'rgba(0,0,0,0.15)',
                color: 'var(--text-main)', resize: 'vertical', minHeight: '2.5rem', fontFamily: 'inherit',
              }}
            />
            <button onClick={handleSaveNotes} disabled={saving} style={{
              padding: '0.5rem 1rem', borderRadius: '8px', border: '1px solid var(--accent-primary)',
              background: 'rgba(20,184,166,0.1)', color: 'var(--accent-primary)', fontSize: '0.8rem',
              fontWeight: 600, cursor: 'pointer',
            }}>
              {saving ? '...' : 'Save'}
            </button>
          </div>
        </div>
      )}

      {/* Chart slot: fixed deterministic height reserves layout space; the
          heavy SVG chart mounts only when scrolled near the viewport. */}
      <div ref={chartSlotRef} style={{ minHeight: showFluxes && hasFluxes ? CHART_HEIGHT + FLUX_PANEL_HEIGHT : CHART_HEIGHT, width: '100%', minWidth: 0 }}>
        {chartVisible ? (
          <CaseStudyChart window={win} theme={theme} showHeartRate={showHeartRate} showFluxes={showFluxes} heartRateDomain={heartRateDomain} />
        ) : (
          <div style={{
            height: '100%', width: '100%', display: 'flex', alignItems: 'center', justifyContent: 'center',
            fontSize: '0.75rem', color: 'var(--text-muted)', opacity: 0.6,
            border: '1px dashed var(--border-color)', borderRadius: '8px',
          }}>
            Chart renders when scrolled into view
          </div>
        )}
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
});

export default CaseStudiesTab;
