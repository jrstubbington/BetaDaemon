import React, { useState, useEffect, useCallback, useMemo, useRef } from 'react';
import { BarChart, Bar, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, Cell, ComposedChart, Line, ReferenceLine } from 'recharts';
import { useDocumentVisible } from '../../hooks/useDocumentVisible';
import { API_BASE } from '../../api';

interface AblationResult {
  id: number;
  studyId: string;
  configName: string;
  description: string;
  extRef: string;
  depth: number; // 0=reference, 1=single, 2=pair, 3=triple
  evalRmse: number;
  params: number[];
  divergence: Record<string, number>;
  predictions: number[];
  actuals: number[];
  cgegaOverall: number;
  cgegaBenign: number;
  cgegaHypo: number;
  cgegaEu: number;
  cgegaHyper: number;
}

interface AblationProgress {
  running: boolean;
  totalConfigs: number;
  completedNum: number;
  currentConfig: string;
  startedAt: string; // RFC3339 timestamp from server
  results: {
    configName: string;
    rmse: number;
    deltaRmse: number;
    deltaPct: number;
  }[];
}

/** One ΔRMSE ablation bar entry. */
interface RmseChartEntry {
  name: string;
  fullName: string;
  rmse: number;
  delta: number;
  deltaPct: number;
  description: string;
  extRef: string;
}

/** One CG-EGA ablation bar entry (delta is set on the delta view). */
interface CgegaChartEntry {
  name: string;
  fullName: string;
  overall: number;
  benign: number;
  hypo: number;
  eu: number;
  hyper: number;
  rmse: number;
  description: string;
  delta?: number;
}

const COLORS = {
  production: '#2dd4bf',
  improved: '#34d399',
  degraded: '#fbbf24',
  severe: '#ef4444',
  baseline: '#8b5cf6',
  reference: '#f97316', // Original Dalla Man 2014
  neutral: '#94a3b8',
};

function getBarColor(configName: string, delta: number): string {
  if (configName === 'All Features (Production)') return COLORS.production;
  if (configName === 'Baseline Dalla Man') return COLORS.baseline;
  if (configName === 'Original Dalla Man 2014') return COLORS.reference;
  if (delta < -1) return COLORS.improved;
  if (delta > 5) return COLORS.severe;
  if (delta > 1) return COLORS.degraded;
  return COLORS.neutral;
}

function getCGEGAColor(configName: string, pct: number): string {
  if (configName === 'All Features (Production)') return COLORS.production;
  if (configName === 'Baseline Dalla Man') return COLORS.baseline;
  if (configName === 'Original Dalla Man 2014') return COLORS.reference;
  if (pct >= 85) return '#34d399';
  if (pct >= 70) return '#a3e635';
  if (pct >= 55) return '#fbbf24';
  return '#ef4444';
}

function getCGEGADeltaColor(configName: string, delta: number): string {
  if (configName === 'All Features (Production)') return COLORS.production;
  if (configName === 'Baseline Dalla Man') return COLORS.baseline;
  if (configName === 'Original Dalla Man 2014') return COLORS.reference;
  // Positive delta = removing feature HURTS accuracy → feature is valuable
  // Negative delta = removing feature HELPS accuracy → feature may be overfitting
  if (delta > 3) return '#fbbf24';   // Big drop without feature → very valuable
  if (delta > 1) return '#fbbf24';   // Moderate drop → moderately valuable
  if (delta < -3) return '#34d399';  // Big improvement without → overfitting
  if (delta < -1) return '#a3e635';  // Slight improvement → marginally harmful
  return COLORS.neutral;
}

// Helper: take both tails from a sorted-descending array (most positive first, most negative last)
function bothTails<T>(arr: T[], tailSize: number, showingAll: boolean): { data: T[]; truncated: boolean; total: number } {
  if (showingAll || arr.length <= tailSize * 2) return { data: arr, truncated: false, total: arr.length };
  const top = arr.slice(0, tailSize);
  const bottom = arr.slice(-tailSize);
  return { data: [...top, ...bottom], truncated: true, total: arr.length };
}

const AblationTab: React.FC = () => {
  const [results, setResults] = useState<AblationResult[]>([]);
  const [progress, setProgress] = useState<AblationProgress | null>(null);
  const [isRunning, setIsRunning] = useState(false);
  const [isStarting, setIsStarting] = useState(false);
  const [selectedConfig, setSelectedConfig] = useState<string | null>(null);
  const [view, setView] = useState<'chart' | 'table' | 'heatmap' | 'scorecard'>('chart');
  const [chartMetric, setChartMetric] = useState<'rmse' | 'cgega' | 'deltaCgega'>('deltaCgega');
  const [depthFilter, setDepthFilter] = useState<'singles' | 'pairs' | 'triples' | 'all'>('singles');
  const [elapsedSec, setElapsedSec] = useState(0);
  const isDocumentVisible = useDocumentVisible();
  const mountedRef = useRef(true);
  const startRequestDoneRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  // Compute elapsed time from server's startedAt timestamp (survives tab navigation)
  useEffect(() => {
    if (!isDocumentVisible || !progress?.startedAt || (!isRunning && !isStarting)) {
      return;
    }
    const startTime = new Date(progress.startedAt).getTime();
    const tick = () => {
      const now = Date.now();
      setElapsedSec(Math.max(0, Math.floor((now - startTime) / 1000)));
    };
    tick(); // immediate update
    const t = setInterval(tick, 1000);
    return () => clearInterval(t);
  }, [progress?.startedAt, isRunning, isStarting, isDocumentVisible]);

  const loadResults = useCallback(async (signal?: AbortSignal) => {
    try {
      const res = await fetch(`${API_BASE}/api/ablation/results`, { signal });
      if (signal?.aborted || !mountedRef.current) return;
      if (res.ok) {
        const data = await res.json();
        if (!signal?.aborted && mountedRef.current) {
          setResults(data || []);
        }
      }
    } catch { /* silent */ }
  }, []);

  const pollProgress = useCallback(async (signal?: AbortSignal) => {
    try {
      const res = await fetch(`${API_BASE}/api/ablation/progress`, { signal });
      if (signal?.aborted || !mountedRef.current) return false;
      if (res.ok) {
        const data: AblationProgress = await res.json();
        if (signal?.aborted || !mountedRef.current) return false;
        setProgress(data);
        setIsRunning(data.running);
        return data.running;
      }
    } catch { /* silent */ }
    return false;
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    const run = async () => {
      // Both requests fire concurrently, exactly as before.
      await Promise.all([loadResults(controller.signal), pollProgress(controller.signal)]);
    };
    void run();
    return () => controller.abort();
  }, [loadResults, pollProgress]);

  // Poll while running — sequential 1.5s setTimeout chain (no overlapping fetches or infinite loops)
  useEffect(() => {
    if ((!isRunning && !isStarting) || !isDocumentVisible) return;
    let cancelled = false;
    let timerId: ReturnType<typeof setTimeout> | null = null;
    const controller = new AbortController();

    const step = async () => {
      const stillRunning = await pollProgress(controller.signal);
      if (cancelled || controller.signal.aborted || !mountedRef.current) return;
      if (stillRunning) {
        setIsStarting(false); // backend confirmed it's running
        timerId = setTimeout(step, 1500);
      } else if (startRequestDoneRef.current) {
        setIsStarting(false);
        setIsRunning(false);
        loadResults(controller.signal);
      } else {
        // Initial POST /api/ablation/run is still in flight
        timerId = setTimeout(step, 1500);
      }
    };

    timerId = setTimeout(step, 1500);
    return () => {
      cancelled = true;
      if (timerId !== null) clearTimeout(timerId);
      controller.abort();
    };
  }, [isRunning, isStarting, isDocumentVisible, pollProgress, loadResults]);

  const startStudy = async (fresh = false) => {
    startRequestDoneRef.current = false;
    setIsStarting(true);
    setIsRunning(true);
    setElapsedSec(0);
    // Show synthetic "starting" progress immediately
    setProgress({
      running: true,
      totalConfigs: 24,
      completedNum: 0,
      currentConfig: 'Initializing optimizer...',
      startedAt: new Date().toISOString(),
      results: [],
    });
    try {
      const url = fresh ? `${API_BASE}/api/ablation/run?fresh=true` : `${API_BASE}/api/ablation/run`;
      const res = await fetch(url, { method: 'POST' });
      startRequestDoneRef.current = true;
      if (!res.ok) {
        if (mountedRef.current) {
          setIsStarting(false);
          setIsRunning(false);
        }
        return;
      }
      // Immediately poll to get real data
      const stillRunning = await pollProgress();
      if (!stillRunning && mountedRef.current) {
        setIsStarting(false);
        setIsRunning(false);
        loadResults();
      }
    } catch {
      startRequestDoneRef.current = true;
      if (mountedRef.current) {
        setIsStarting(false);
        setIsRunning(false);
      }
    }
  };

  // Derive depth from config name if not set (for DB-loaded results without depth field)
  const inferDepth = useCallback((r: AblationResult): number => {
    if (r.depth && r.depth > 0) return r.depth;
    const name = r.configName;
    if (name === 'All Features (Production)' || name === 'Baseline Dalla Man' || name === 'Original Dalla Man 2014') return 0;
    if (!name.startsWith('No ')) return 0;
    const plusCount = (name.match(/ \+ /g) || []).length;
    return plusCount + 1; // "No A" = 1, "No A + B" = 2, "No A + B + C" = 3
  }, []);

  // Filter results by selected depth (always include reference configs at depth 0)
  const filteredResults = useMemo(() => results.filter(r => {
    const d = inferDepth(r);
    if (d === 0) return true; // Always show reference configs
    if (depthFilter === 'all') return true;
    if (depthFilter === 'singles') return d === 1;
    if (depthFilter === 'pairs') return d === 2;
    if (depthFilter === 'triples') return d === 3;
    return true;
  }), [results, depthFilter, inferDepth]);

  const depthCounts = useMemo(() => ({
    singles: results.filter(r => inferDepth(r) === 1).length,
    pairs: results.filter(r => inferDepth(r) === 2).length,
    triples: results.filter(r => inferDepth(r) === 3).length,
  }), [results, inferDepth]);

  // Top-N limiting: for pairs/triples, only show the most impactful configs (both tails)
  const showingAll = depthFilter === 'singles' || (depthFilter === 'all' && depthCounts.pairs === 0);
  const TAIL_SIZE = 15; // show top 15 + bottom 15 = 30 bars max
  const yAxisWidth = depthFilter === 'triples' ? 260 : depthFilter === 'pairs' ? 220 : 160;
  const yAxisMaxChars = depthFilter === 'triples' ? 36 : depthFilter === 'pairs' ? 30 : 24;
  const truncLabel = (label: string) => label.length > yAxisMaxChars ? label.slice(0, yAxisMaxChars - 1) + '…' : label;

  // Derived data (memoized so 1s elapsedSec timer doesn't trigger Recharts re-renders)
  const productionRMSE = useMemo(
    () => results.find(r => r.configName === 'All Features (Production)')?.evalRmse || 0,
    [results]
  );
  const { chartDataFull, chartData, chartDataTruncated } = useMemo(() => {
    const full = filteredResults
      .map(r => ({
        name: r.configName.replace('w/o ', '').replace('All Features (Production)', 'Production').replace('Baseline Dalla Man', 'Baseline').replace('Original Dalla Man 2014', 'Dalla Man 2014'),
        fullName: r.configName,
        rmse: r.evalRmse,
        delta: r.evalRmse - productionRMSE,
        deltaPct: productionRMSE > 0 ? ((r.evalRmse - productionRMSE) / productionRMSE * 100) : 0,
        description: r.description,
        extRef: r.extRef,
      }))
      .sort((a, b) => b.delta - a.delta);
    const slice = bothTails(full, TAIL_SIZE, showingAll);
    return { chartDataFull: full, chartData: slice.data, chartDataTruncated: slice.truncated };
  }, [filteredResults, productionRMSE, showingAll]);

  // CG-EGA chart data: sorted by overall clinical accuracy
  const { cgegaChartDataFull, cgegaChartData } = useMemo(() => {
    const full = filteredResults
      .filter(r => r.cgegaOverall > 0)
      .map(r => ({
        name: r.configName.replace('w/o ', '').replace('All Features (Production)', 'Production').replace('Baseline Dalla Man', 'Baseline').replace('Original Dalla Man 2014', 'Dalla Man 2014'),
        fullName: r.configName,
        overall: r.cgegaOverall,
        benign: r.cgegaBenign,
        hypo: r.cgegaHypo,
        eu: r.cgegaEu,
        hyper: r.cgegaHyper,
        rmse: r.evalRmse,
        description: r.description,
      }))
      .sort((a, b) => a.overall - b.overall);
    return { cgegaChartDataFull: full, cgegaChartData: bothTails(full, TAIL_SIZE, showingAll).data };
  }, [filteredResults, showingAll]);

  // ΔCG-EGA chart data: delta from production CG-EGA (spread/impact view)
  const productionCGEGA = useMemo(
    () => results.find(r => r.configName === 'All Features (Production)')?.cgegaOverall ?? 0,
    [results]
  );
  const { deltaCgegaChartDataFull, deltaCgegaChartData } = useMemo(() => {
    const full = filteredResults
      .filter(r => r.cgegaOverall > 0)
      .map(r => ({
        name: r.configName.replace('w/o ', '').replace('All Features (Production)', 'Production').replace('Baseline Dalla Man', 'Baseline').replace('Original Dalla Man 2014', 'Dalla Man 2014'),
        fullName: r.configName,
        overall: r.cgegaOverall,
        delta: productionCGEGA - r.cgegaOverall, // positive = removing feature hurts (matches ΔRMSE direction)
        benign: r.cgegaBenign,
        hypo: r.cgegaHypo,
        eu: r.cgegaEu,
        hyper: r.cgegaHyper,
        rmse: r.evalRmse,
        description: r.description,
      }))
      .sort((a, b) => b.delta - a.delta); // most impactful first
    return { deltaCgegaChartDataFull: full, deltaCgegaChartData: bothTails(full, TAIL_SIZE, showingAll).data };
  }, [filteredResults, productionCGEGA, showingAll]);

  // Heatmap data: divergence for each config
  const heatmapConfigs = useMemo(
    () => filteredResults.filter(r => r.divergence && Object.keys(r.divergence).length > 0),
    [filteredResults]
  );
  const paramNames = useMemo(
    () => (heatmapConfigs.length > 0 ? Object.keys(heatmapConfigs[0].divergence) : []),
    [heatmapConfigs]
  );
  const sortedTableResults = useMemo(
    () => [...filteredResults].sort((a, b) => a.evalRmse - b.evalRmse),
    [filteredResults]
  );

  // Feature Scorecard: aggregate per-feature stats across ALL depths
  interface FeatureScore {
    name: string;
    appearances: number;          // total configs involving this feature
    avgDeltaRmse: number;         // mean ΔRMSE across all configs
    avgDeltaCgega: number;        // mean ΔCG-EGA across all configs
    stdDeltaRmse: number;         // stddev of ΔRMSE (consistency measure)
    topHarmful: number;           // times in top-15 most harmful (removing hurts)
    topBeneficial: number;        // times in bottom-15 most beneficial (removing helps)
    singleDelta: number | null;   // ΔRMSE from the single leave-one-out (if exists)
    verdict: 'valuable' | 'harmful' | 'mixed' | 'neutral';
  }

  const featureScorecard: FeatureScore[] = React.useMemo(() => {
    if (results.length === 0) return [];

    // Extract individual feature names from config name: "No X + Y + Z" → ["X", "Y", "Z"]
    const parseFeatures = (name: string): string[] => {
      if (!name.startsWith('w/o ') && !name.startsWith('No ')) return [];
      const stripped = name.replace(/^(w\/o |No )/, '');
      return stripped.split(' + ').map(s => s.trim()).filter(Boolean);
    };

    // Get all unique feature names from singles
    const singleConfigs = results.filter(r => r.configName.startsWith('w/o ') || r.configName.startsWith('No '));
    const allFeatureNames = new Set<string>();
    singleConfigs.forEach(r => parseFeatures(r.configName).forEach(f => allFeatureNames.add(f)));

    // For top/bottom tails: use the full sorted arrays (sorted by ΔRMSE descending)
    const allAblationResults = results.filter(r =>
      r.configName.startsWith('w/o ') || r.configName.startsWith('No ')
    );
    const sortedByDelta = [...allAblationResults].sort((a, b) =>
      (b.evalRmse - productionRMSE) - (a.evalRmse - productionRMSE)
    );
    const tailN = Math.min(25, Math.floor(sortedByDelta.length * 0.1) || 15);
    const topHarmfulSet = new Set(sortedByDelta.slice(0, tailN).map(r => r.configName));
    const topBeneficialSet = new Set(sortedByDelta.slice(-tailN).map(r => r.configName));

    const scores: FeatureScore[] = [];
    allFeatureNames.forEach(featureName => {
      // Find all configs that involve removing this feature
      const involving = allAblationResults.filter(r => parseFeatures(r.configName).includes(featureName));
      if (involving.length === 0) return;

      const deltas = involving.map(r => r.evalRmse - productionRMSE);
      const cgegaDeltas = involving.filter(r => r.cgegaOverall > 0).map(r => productionCGEGA - r.cgegaOverall);
      const avg = deltas.reduce((s, d) => s + d, 0) / deltas.length;
      const avgCgega = cgegaDeltas.length > 0 ? cgegaDeltas.reduce((s, d) => s + d, 0) / cgegaDeltas.length : 0;
      const variance = deltas.reduce((s, d) => s + (d - avg) ** 2, 0) / deltas.length;
      const std = Math.sqrt(variance);

      // Count appearances in top/bottom tails
      const harmful = involving.filter(r => topHarmfulSet.has(r.configName)).length;
      const beneficial = involving.filter(r => topBeneficialSet.has(r.configName)).length;

      // Single leave-one-out delta (check both naming conventions)
      const singleResult = results.find(r =>
        r.configName === `No ${featureName}` || r.configName === `w/o ${featureName}`
      );
      const singleDelta = singleResult ? singleResult.evalRmse - productionRMSE : null;

      // Verdict
      let verdict: FeatureScore['verdict'] = 'neutral';
      if (avg > 0.3 && beneficial <= harmful * 0.3) verdict = 'valuable';
      else if (avg < -0.3 && harmful <= beneficial * 0.3) verdict = 'harmful';
      else if (harmful > 0 && beneficial > 0) verdict = 'mixed';

      scores.push({
        name: featureName, appearances: involving.length,
        avgDeltaRmse: avg, avgDeltaCgega: avgCgega, stdDeltaRmse: std,
        topHarmful: harmful, topBeneficial: beneficial,
        singleDelta, verdict,
      });
    });

    // Sort by average delta descending (most valuable features first)
    return scores.sort((a, b) => b.avgDeltaRmse - a.avgDeltaRmse);
  }, [results, productionRMSE, productionCGEGA]);

  const selectedResult = useMemo(
    () => results.find(r => r.configName === selectedConfig),
    [results, selectedConfig]
  );

  const selectedOverlay = useMemo(() => {
    if (!selectedResult?.predictions?.length) return null;
    const hasActuals = Boolean(selectedResult.actuals && selectedResult.actuals.length > 0);
    const data = selectedResult.predictions.map((bg, i) => ({
      time: i * 5,
      predicted: bg,
      actual: hasActuals && selectedResult.actuals[i] > 0 ? selectedResult.actuals[i] : undefined,
    }));
    return { hasActuals, data };
  }, [selectedResult]);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem', height: '100%', overflow: 'auto' }} className="custom-scroll">
      {/* Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: '1rem' }}>
        <div>
          <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.5rem', margin: 0 }}>
            Ablation Study
          </h2>
          <p style={{ color: 'var(--text-muted)', fontSize: '0.85rem', marginTop: '0.25rem' }}>
            Feature ablation study • {results.length} configurations evaluated{depthCounts.pairs > 0 ? ` (${depthCounts.singles}×1 + ${depthCounts.pairs}×2 + ${depthCounts.triples}×3)` : ''}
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
        <div className="segmented-control" style={{ alignSelf: 'flex-start' }}>
          {(['chart', 'table', 'scorecard', 'heatmap'] as const).map(v => (
            <button key={v} type="button" onClick={() => setView(v)} className={`segmented-btn ${view === v ? 'active' : ''}`}>
              {v === 'chart' ? 'Charts' : v === 'table' ? 'Results Table' : v === 'scorecard' ? 'Feature Scorecard' : 'Divergence'}
            </button>
          ))}
        </div>
      )}

      {/* Depth Filter — visible in all views */}
      {results.length > 0 && (depthCounts.pairs > 0 || depthCounts.triples > 0) && (
        <div style={{ display: 'flex', gap: '4px', background: 'rgba(0,0,0,0.2)', padding: '3px', borderRadius: '10px', alignSelf: 'flex-start' }}>
          {([
            ['singles', `Singles (${depthCounts.singles})`],
            ['pairs', `Pairs (${depthCounts.pairs})`],
            ['triples', `Triples (${depthCounts.triples})`],
            ['all', 'All'],
          ] as const).map(([key, label]) => (
            <button key={key} onClick={() => setDepthFilter(key)} style={{
              padding: '0.4rem 0.7rem', borderRadius: '7px', border: 'none',
              background: depthFilter === key ? 'rgba(251, 191, 36, 0.2)' : 'transparent',
              color: depthFilter === key ? '#fbbf24' : 'var(--text-muted)',
              fontWeight: 700, fontSize: '0.7rem', cursor: 'pointer',
              transition: 'all 0.2s',
            }}>
              {label}
            </button>
          ))}
        </div>
      )}

      {/* Main Chart View */}
      {view === 'chart' && chartData.length > 0 && (
        <div style={{ flex: 1, minHeight: '400px', display: 'flex', flexDirection: 'column' }}>
          {/* Metric sub-toggle */}
          <div style={{ display: 'flex', gap: '4px', background: 'rgba(0,0,0,0.2)', padding: '3px', borderRadius: '10px', alignSelf: 'flex-start', marginBottom: '0.75rem' }}>
            {([['deltaCgega', '📊 ΔCG-EGA Impact'], ['cgega', '🏥 CG-EGA Absolute'], ['rmse', '📏 ΔRMSE']] as const).map(([key, label]) => (
              <button key={key} onClick={() => setChartMetric(key)} style={{
                padding: '0.4rem 0.85rem', borderRadius: '7px', border: 'none',
                background: chartMetric === key ? 'rgba(45, 212, 191, 0.2)' : 'transparent',
                color: chartMetric === key ? '#2dd4bf' : 'var(--text-muted)',
                fontWeight: 700, fontSize: '0.75rem', cursor: 'pointer',
                transition: 'all 0.2s',
              }}>
                {label}
              </button>
            ))}
          </div>

          {/* ΔCG-EGA Impact Chart */}
          {chartMetric === 'deltaCgega' && deltaCgegaChartData.length > 0 && (
            <>
              {chartDataTruncated && (
                <div style={{ fontSize: '0.75rem', color: '#fbbf24', marginBottom: '0.5rem', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                  ⚡ Showing top {TAIL_SIZE} most valuable + bottom {TAIL_SIZE} least impactful of {deltaCgegaChartDataFull.length} configs — use Results Table for all
                </div>
              )}
              <div style={{ height: Math.max(400, deltaCgegaChartData.length * 28 + 60), minHeight: 400 }}>
                <ResponsiveContainer width="100%" height="100%">
                  <BarChart data={deltaCgegaChartData} layout="vertical" margin={{ top: 5, right: 30, left: 10, bottom: 5 }}>
                    <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" horizontal={false} />
                    <XAxis type="number" stroke="var(--text-muted)" tick={{ fontSize: 11 }}
                      label={{ value: 'ΔCG-EGA from Production (%)', position: 'insideBottom', offset: -5, fill: 'var(--text-muted)', fontSize: 11 }}
                      tickFormatter={(v: number) => `${v >= 0 ? '+' : ''}${v.toFixed(1)}%`} />
                    <YAxis type="category" dataKey="name" width={yAxisWidth} stroke="var(--text-muted)"
                      tickFormatter={truncLabel} tick={{ fontSize: depthFilter === 'triples' ? 8 : 10, fill: 'var(--text-muted)' }} />
                    <Tooltip
                      contentStyle={{
                        background: 'rgba(15, 23, 42, 0.95)', backdropFilter: 'blur(12px)',
                        border: '1px solid rgba(255,255,255,0.1)', borderRadius: '12px', fontSize: '0.8rem',
                        color: '#f8fafc',
                      }}
                      itemStyle={{ color: '#f8fafc' }}
                      labelStyle={{ color: '#f8fafc', fontWeight: 700, marginBottom: '4px' }}
                      cursor={{ fill: 'rgba(255,255,255,0.05)' }}
                      formatter={(_value: unknown, _name: unknown, props: { payload?: CgegaChartEntry }) => {
                        const d = props.payload;
                        if (!d || d.delta == null) return '';
                        return [
                          `ΔCG-EGA: ${d.delta >= 0 ? '+' : ''}${d.delta.toFixed(1)}%  |  Absolute: ${d.overall.toFixed(1)}%\nBenign: ${d.benign.toFixed(1)}%  Hypo: ${d.hypo.toFixed(0)}%  Eu: ${d.eu.toFixed(0)}%  Hyper: ${d.hyper.toFixed(0)}%`,
                          'Impact'
                        ];
                      }}
                      labelFormatter={(label) => label}
                    />
                    <ReferenceLine x={0} stroke="var(--accent-cyan)" strokeWidth={2} strokeDasharray="4 4" />
                    <Bar dataKey="delta" radius={[0, 4, 4, 0]} cursor="pointer" isAnimationActive={false}
                      onClick={(data) => setSelectedConfig((data as unknown as { fullName?: string }).fullName ?? null)}>
                      {deltaCgegaChartData.map((entry, index) => (
                        <Cell key={index} fill={getCGEGADeltaColor(entry.fullName, entry.delta)} fillOpacity={0.85} />
                      ))}
                    </Bar>
                  </BarChart>
                </ResponsiveContainer>
              </div>
              <div style={{
                display: 'flex', gap: '1.5rem', justifyContent: 'center', flexWrap: 'wrap',
                padding: '0.75rem 1rem', borderRadius: '12px', marginTop: '0.5rem',
                background: 'rgba(0,0,0,0.1)', border: '1px solid var(--border-color)',
                fontSize: '0.75rem', color: 'var(--text-muted)',
              }}>
                <span>← <strong style={{ color: '#34d399' }}>Negative</strong> = removing feature helps accuracy (feature may be <em>overfitting</em>)</span>
                <span style={{ opacity: 0.3 }}>|</span>
                <span><strong style={{ color: '#fbbf24' }}>Positive</strong> → = removing feature hurts accuracy (feature is <em>valuable</em>)</span>
              </div>
            </>
          )}

          {chartMetric === 'deltaCgega' && deltaCgegaChartData.length === 0 && (
            <div style={{ flex: 1, display: 'flex', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)', flexDirection: 'column', gap: '0.75rem' }}>
              <span style={{ fontSize: '2rem' }}>📊</span>
              <p style={{ margin: 0, textAlign: 'center', maxWidth: '350px', lineHeight: 1.5 }}>
                ΔCG-EGA data not available yet. Run a <strong>Fresh Start</strong> to compute clinical accuracy deltas.
              </p>
            </div>
          )}

          {/* CG-EGA Absolute Chart */}
          {chartMetric === 'cgega' && cgegaChartData.length > 0 && (
            <>
              {chartDataTruncated && (
                <div style={{ fontSize: '0.75rem', color: '#fbbf24', marginBottom: '0.5rem', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                  ⚡ Showing top + bottom {TAIL_SIZE} of {cgegaChartDataFull.length} configs
                </div>
              )}
              <div style={{ height: Math.max(400, cgegaChartData.length * 28 + 60), minHeight: 400 }}>
                <ResponsiveContainer width="100%" height="100%">
                  <BarChart data={cgegaChartData} layout="vertical" margin={{ top: 5, right: 30, left: 10, bottom: 5 }}>
                    <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" horizontal={false} />
                    <XAxis type="number" stroke="var(--text-muted)" tick={{ fontSize: 11 }} domain={[0, 100]}
                      label={{ value: 'Clinical Accuracy %', position: 'insideBottom', offset: -5, fill: 'var(--text-muted)', fontSize: 11 }}
                      tickFormatter={(v: number) => `${v}%`} />
                    <YAxis type="category" dataKey="name" width={yAxisWidth} stroke="var(--text-muted)"
                      tickFormatter={truncLabel} tick={{ fontSize: depthFilter === 'triples' ? 8 : 10, fill: 'var(--text-muted)' }} />
                    <Tooltip
                      contentStyle={{
                        background: 'rgba(15, 23, 42, 0.95)', backdropFilter: 'blur(12px)',
                        border: '1px solid rgba(255,255,255,0.1)', borderRadius: '12px', fontSize: '0.8rem',
                        color: '#f8fafc',
                      }}
                      itemStyle={{ color: '#f8fafc' }}
                      labelStyle={{ color: '#f8fafc', fontWeight: 700, marginBottom: '4px' }}
                      cursor={{ fill: 'rgba(255,255,255,0.05)' }}
                      formatter={(_value: unknown, _name: unknown, props: { payload?: CgegaChartEntry }) => {
                        const d = props.payload;
                        if (!d) return '';
                        return [
                          `Overall: ${d.overall.toFixed(1)}%  |  Benign: ${d.benign.toFixed(1)}%\nHypo: ${d.hypo.toFixed(0)}%  Eu: ${d.eu.toFixed(0)}%  Hyper: ${d.hyper.toFixed(0)}%  |  RMSE: ${d.rmse.toFixed(1)}`,
                          'CG-EGA'
                        ];
                      }}
                      labelFormatter={(label) => label}
                    />
                    <ReferenceLine x={80} stroke="rgba(52, 211, 153, 0.4)" strokeWidth={2} strokeDasharray="6 3" label={{ value: '80%', fill: 'rgba(52,211,153,0.6)', fontSize: 10, position: 'top' }} />
                    <Bar dataKey="overall" radius={[0, 4, 4, 0]} cursor="pointer" isAnimationActive={false}
                      onClick={(data) => setSelectedConfig((data as unknown as { fullName?: string }).fullName ?? null)}>
                      {cgegaChartData.map((entry, index) => (
                        <Cell key={index} fill={getCGEGAColor(entry.fullName, entry.overall)} fillOpacity={0.85} />
                      ))}
                    </Bar>
                  </BarChart>
                </ResponsiveContainer>
              </div>
              <div style={{
                display: 'flex', gap: '1.5rem', justifyContent: 'center', flexWrap: 'wrap',
                padding: '0.75rem 1rem', borderRadius: '12px', marginTop: '0.5rem',
                background: 'rgba(0,0,0,0.1)', border: '1px solid var(--border-color)',
                fontSize: '0.75rem', color: 'var(--text-muted)',
              }}>
                <span><strong style={{ color: '#34d399' }}>≥80%</strong> = clinically accurate (Kovatchev A+B zone)</span>
                <span style={{ opacity: 0.3 }}>|</span>
                <span><strong style={{ color: '#fbbf24' }}>55–80%</strong> = marginal clinical utility</span>
                <span style={{ opacity: 0.3 }}>|</span>
                <span><strong style={{ color: '#ef4444' }}>&lt;55%</strong> = clinically unreliable</span>
              </div>
            </>
          )}

          {/* CG-EGA not available fallback */}
          {chartMetric === 'cgega' && cgegaChartData.length === 0 && (
            <div style={{ flex: 1, display: 'flex', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)', flexDirection: 'column', gap: '0.75rem' }}>
              <span style={{ fontSize: '2rem' }}>🏥</span>
              <p style={{ margin: 0, textAlign: 'center', maxWidth: '350px', lineHeight: 1.5 }}>
                CG-EGA data not available yet. Run a <strong>Fresh Start</strong> to compute clinical accuracy scores.
              </p>
            </div>
          )}

          {/* ΔRMSE Chart */}
          {chartMetric === 'rmse' && (
            <>
              {chartDataTruncated && (
                <div style={{ fontSize: '0.75rem', color: '#fbbf24', marginBottom: '0.5rem', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                  ⚡ Showing top {TAIL_SIZE} most harmful + bottom {TAIL_SIZE} most beneficial of {chartDataFull.length} configs
                </div>
              )}
              <div style={{ height: Math.max(400, chartData.length * 28 + 60), minHeight: 400 }}>
                <ResponsiveContainer width="100%" height="100%">
                  <BarChart data={chartData} layout="vertical" margin={{ top: 5, right: 30, left: 10, bottom: 5 }}>
                    <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" horizontal={false} />
                    <XAxis type="number" stroke="var(--text-muted)" tick={{ fontSize: 11 }}
                      label={{ value: 'ΔRMSE (mg/dL)', position: 'insideBottom', offset: -5, fill: 'var(--text-muted)', fontSize: 11 }} />
                    <YAxis type="category" dataKey="name" width={yAxisWidth} stroke="var(--text-muted)"
                      tickFormatter={truncLabel} tick={{ fontSize: depthFilter === 'triples' ? 8 : 10, fill: 'var(--text-muted)' }} />
                    <Tooltip
                      contentStyle={{
                        background: 'rgba(15, 23, 42, 0.95)', backdropFilter: 'blur(12px)',
                        border: '1px solid rgba(255,255,255,0.1)', borderRadius: '12px', fontSize: '0.8rem',
                        color: '#f8fafc',
                      }}
                      itemStyle={{ color: '#f8fafc' }}
                      labelStyle={{ color: '#f8fafc', fontWeight: 700, marginBottom: '4px' }}
                      cursor={{ fill: 'rgba(255,255,255,0.05)' }}
                      formatter={(value: unknown, _name: unknown, props: { payload?: RmseChartEntry }) => {
                        const item = props.payload;
                        const num = typeof value === 'number' ? value : Number(value);
                        if (!item || !Number.isFinite(num)) return '';
                        return [`ΔRMSE: ${num >= 0 ? '+' : ''}${num.toFixed(2)} mg/dL (${item.deltaPct >= 0 ? '+' : ''}${item.deltaPct.toFixed(1)}%)`, item.description];
                      }}
                      labelFormatter={(label) => label}
                    />
                    <ReferenceLine x={0} stroke="var(--accent-cyan)" strokeWidth={2} strokeDasharray="4 4" />
                    <Bar dataKey="delta" radius={[0, 4, 4, 0]} cursor="pointer" isAnimationActive={false}
                      onClick={(data) => setSelectedConfig((data as unknown as { fullName?: string }).fullName ?? null)}>
                      {chartData.map((entry, index) => (
                        <Cell key={index} fill={getBarColor(entry.fullName, entry.delta)} fillOpacity={0.85} />
                      ))}
                    </Bar>
                  </BarChart>
                </ResponsiveContainer>
              </div>
              <div style={{
                display: 'flex', gap: '1.5rem', justifyContent: 'center', flexWrap: 'wrap',
                padding: '0.75rem 1rem', borderRadius: '12px', marginTop: '0.5rem',
                background: 'rgba(0,0,0,0.1)', border: '1px solid var(--border-color)',
                fontSize: '0.75rem', color: 'var(--text-muted)',
              }}>
                <span>← <strong style={{ color: '#34d399' }}>Negative</strong> = model improves without feature (may be overfitting)</span>
                <span style={{ opacity: 0.3 }}>|</span>
                <span><strong style={{ color: '#fbbf24' }}>Positive</strong> → = model degrades without feature (feature is valuable)</span>
              </div>
            </>
          )}
        </div>
      )}

      {/* Results Table */}
      {view === 'table' && results.length > 0 && (
        <div style={{ flex: 1, overflow: 'auto' }} className="custom-scroll">
          <table style={{ width: '100%', borderCollapse: 'separate', borderSpacing: '0 4px', fontSize: '0.8rem' }}>
            <thead>
              <tr>
                {['Configuration', 'Ext', 'RMSE', 'ΔRMSE', 'CG-EGA%', 'Δ%', 'Description'].map(h => (
                  <th key={h} style={{
                    textAlign: 'left', padding: '0.6rem 0.75rem', color: 'var(--text-muted)',
                    fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.05em', fontSize: '0.7rem',
                    borderBottom: '1px solid var(--border-subtle)', position: 'sticky', top: 0,
                    background: 'var(--bg-surface)', zIndex: 1,
                  }}>{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {sortedTableResults.map((r, i) => {
                const delta = r.evalRmse - productionRMSE;
                const deltaPct = productionRMSE > 0 ? (delta / productionRMSE * 100) : 0;
                const isProduction = r.configName === 'All Features (Production)';
                const isBaseline = r.configName === 'Baseline Dalla Man';

                const hasCGEGA = r.cgegaOverall > 0;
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
                      padding: '0.6rem 0.75rem', fontVariantNumeric: 'tabular-nums', fontWeight: 700,
                      color: !hasCGEGA ? 'var(--text-muted)' : r.cgegaOverall >= 80 ? '#34d399' : r.cgegaOverall >= 60 ? '#fbbf24' : '#ef4444',
                    }}>
                      {hasCGEGA ? `${r.cgegaOverall.toFixed(1)}%` : '—'}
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

      {/* Feature Scorecard View */}
      {view === 'scorecard' && featureScorecard.length > 0 && (
        <div style={{ flex: 1, overflow: 'auto' }} className="custom-scroll">
          <p style={{ color: 'var(--text-muted)', fontSize: '0.8rem', marginBottom: '0.75rem' }}>
            Aggregate feature importance across <strong style={{ color: 'var(--text-main)' }}>{results.filter(r => r.configName.startsWith('w/o ') || r.configName.startsWith('No ')).length}</strong> configs
            (singles + pairs + triples). Features that consistently degrade accuracy when removed are
            <span style={{ color: '#34d399', fontWeight: 700 }}> valuable</span>;
            features where removal consistently <em>improves</em> accuracy may be
            <span style={{ color: '#ef4444', fontWeight: 700 }}> overfitting</span>.
          </p>
          <table style={{ width: '100%', borderCollapse: 'collapse', fontSize: '0.8rem' }}>
            <thead>
              <tr style={{ borderBottom: '2px solid rgba(255,255,255,0.1)', position: 'sticky', top: 0, background: 'var(--panel-bg)', zIndex: 2 }}>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'left', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }}>Feature</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'center', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }}>Verdict</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'right', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }} title="ΔRMSE from single leave-one-out">Solo Δ</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'right', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }} title="Average ΔRMSE across all configs involving this feature">Avg Δ</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'right', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }} title="Standard deviation of ΔRMSE — low = consistent effect">σ</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'right', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }} title="Average ΔCG-EGA when this feature is removed">Avg ΔCG-EGA</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'center', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }} title="Times this feature appears in the top-N most harmful configs (removing hurts)">🔺 Harmful</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'center', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }} title="Times this feature appears in the bottom-N most beneficial configs (removing helps)">🟢 Beneficial</th>
                <th style={{ padding: '0.6rem 0.75rem', textAlign: 'right', color: 'var(--text-muted)', fontWeight: 700, fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em' }}>Configs</th>
              </tr>
            </thead>
            <tbody>
              {featureScorecard.map((f, i) => {
                const verdictConfig = {
                  valuable: { bg: 'rgba(52, 211, 153, 0.15)', color: '#34d399', icon: '✅', label: 'Valuable' },
                  harmful:  { bg: 'rgba(239, 68, 68, 0.15)', color: '#ef4444', icon: '⚠️', label: 'Overfitting' },
                  mixed:    { bg: 'rgba(251, 191, 36, 0.15)', color: '#fbbf24', icon: '🔀', label: 'Mixed' },
                  neutral:  { bg: 'rgba(148, 163, 184, 0.1)', color: '#94a3b8', icon: '➖', label: 'Neutral' },
                }[f.verdict];
                return (
                  <tr key={f.name} style={{
                    borderBottom: '1px solid rgba(255,255,255,0.04)',
                    background: i % 2 === 0 ? 'transparent' : 'rgba(255,255,255,0.015)',
                    transition: 'background 0.15s',
                  }}
                  onMouseEnter={e => (e.currentTarget.style.background = 'rgba(45, 212, 191, 0.05)')}
                  onMouseLeave={e => (e.currentTarget.style.background = i % 2 === 0 ? 'transparent' : 'rgba(255,255,255,0.015)')}
                  >
                    <td style={{ padding: '0.6rem 0.75rem', fontWeight: 600, color: 'var(--text-main)' }}>
                      {f.name}
                    </td>
                    <td style={{ padding: '0.6rem 0.75rem', textAlign: 'center' }}>
                      <span style={{
                        display: 'inline-flex', alignItems: 'center', gap: '4px',
                        padding: '2px 10px', borderRadius: '999px', fontSize: '0.7rem', fontWeight: 700,
                        background: verdictConfig.bg, color: verdictConfig.color,
                      }}>
                        {verdictConfig.icon} {verdictConfig.label}
                      </span>
                    </td>
                    <td style={{
                      padding: '0.6rem 0.75rem', textAlign: 'right', fontFamily: 'var(--font-mono, monospace)', fontSize: '0.75rem',
                      color: f.singleDelta === null ? 'var(--text-muted)' : f.singleDelta > 0.5 ? '#fbbf24' : f.singleDelta < -0.5 ? '#34d399' : 'var(--text-muted)',
                    }}>
                      {f.singleDelta !== null ? `${f.singleDelta >= 0 ? '+' : ''}${f.singleDelta.toFixed(2)}` : '—'}
                    </td>
                    <td style={{
                      padding: '0.6rem 0.75rem', textAlign: 'right', fontFamily: 'var(--font-mono, monospace)', fontSize: '0.75rem', fontWeight: 700,
                      color: f.avgDeltaRmse > 0.5 ? '#fbbf24' : f.avgDeltaRmse < -0.5 ? '#34d399' : 'var(--text-muted)',
                    }}>
                      {f.avgDeltaRmse >= 0 ? '+' : ''}{f.avgDeltaRmse.toFixed(2)}
                    </td>
                    <td style={{
                      padding: '0.6rem 0.75rem', textAlign: 'right', fontFamily: 'var(--font-mono, monospace)', fontSize: '0.75rem',
                      color: f.stdDeltaRmse > 1.5 ? '#fbbf24' : 'var(--text-muted)',
                    }}>
                      {f.stdDeltaRmse.toFixed(2)}
                    </td>
                    <td style={{
                      padding: '0.6rem 0.75rem', textAlign: 'right', fontFamily: 'var(--font-mono, monospace)', fontSize: '0.75rem',
                      color: f.avgDeltaCgega > 0.5 ? '#fbbf24' : f.avgDeltaCgega < -0.5 ? '#34d399' : 'var(--text-muted)',
                    }}>
                      {f.avgDeltaCgega >= 0 ? '+' : ''}{f.avgDeltaCgega.toFixed(2)}%
                    </td>
                    <td style={{ padding: '0.6rem 0.75rem', textAlign: 'center' }}>
                      {f.topHarmful > 0 ? (
                        <span style={{
                          display: 'inline-block', minWidth: '28px', padding: '2px 8px', borderRadius: '999px',
                          background: 'rgba(251, 191, 36, 0.15)', color: '#fbbf24', fontWeight: 700, fontSize: '0.75rem',
                        }}>
                          {f.topHarmful}
                        </span>
                      ) : <span style={{ color: 'rgba(255,255,255,0.15)' }}>—</span>}
                    </td>
                    <td style={{ padding: '0.6rem 0.75rem', textAlign: 'center' }}>
                      {f.topBeneficial > 0 ? (
                        <span style={{
                          display: 'inline-block', minWidth: '28px', padding: '2px 8px', borderRadius: '999px',
                          background: 'rgba(52, 211, 153, 0.15)', color: '#34d399', fontWeight: 700, fontSize: '0.75rem',
                        }}>
                          {f.topBeneficial}
                        </span>
                      ) : <span style={{ color: 'rgba(255,255,255,0.15)' }}>—</span>}
                    </td>
                    <td style={{ padding: '0.6rem 0.75rem', textAlign: 'right', color: 'var(--text-muted)', fontSize: '0.75rem' }}>
                      {f.appearances}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {/* Parameter Divergence Heatmap */}
      {view === 'heatmap' && (
        heatmapConfigs.length > 0 && heatmapConfigs.some(r => Object.values(r.divergence).some(v => Math.abs(v) > 0.01)) ? (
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
                      color: r.configName === 'Baseline Dalla Man' ? '#8b5cf6' : r.configName === 'Original Dalla Man 2014' ? '#f97316' : 'var(--text-main)',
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
        ) : (
        <div style={{
          flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center',
          justifyContent: 'center', color: 'var(--text-muted)', gap: '1rem', padding: '3rem',
        }}>
          <div style={{ fontSize: '2.5rem' }}>🔒</div>
          <h3 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', margin: 0, fontSize: '1rem' }}>
            Divergence Not Available
          </h3>
          <p style={{ maxWidth: '500px', textAlign: 'center', lineHeight: 1.6, fontSize: '0.85rem' }}>
            The ablation study uses <strong style={{ color: 'var(--accent-cyan)' }}>Direct Impact Mode</strong> — production champion
            parameters are held fixed for all configurations. Since parameters aren't re-tuned per config,
            divergence is always 0%.
          </p>
          <p style={{ maxWidth: '500px', textAlign: 'center', lineHeight: 1.6, fontSize: '0.8rem', opacity: 0.7 }}>
            This is by design: re-tuning allows the optimizer to absorb feature removals by shifting other parameters,
            masking the real impact. Fixed-param mode reveals each feature's <em>true direct contribution</em>.
          </p>
          <p style={{ maxWidth: '500px', textAlign: 'center', lineHeight: 1.6, fontSize: '0.8rem', opacity: 0.7 }}>
            Use the <strong>🧬 Feature Scorecard</strong> tab instead for aggregate feature importance analysis.
          </p>
        </div>
        )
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
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4, 1fr)', gap: '0.75rem', marginBottom: '1rem' }}>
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
              <span className="stat-label" style={{ fontSize: '0.65rem' }}>CG-EGA Accurate</span>
              <div style={{
                fontFamily: 'var(--font-title)', fontSize: '1.5rem', fontWeight: 800,
                color: selectedResult.cgegaOverall >= 80 ? '#34d399' : selectedResult.cgegaOverall >= 60 ? '#fbbf24' : selectedResult.cgegaOverall > 0 ? '#ef4444' : 'var(--text-muted)',
              }}>
                {selectedResult.cgegaOverall > 0 ? `${selectedResult.cgegaOverall.toFixed(1)}%` : '—'}
              </div>
              {selectedResult.cgegaBenign > 0 && (
                <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', marginTop: '0.25rem' }}>
                  {selectedResult.cgegaBenign.toFixed(0)}% clinically acceptable
                </div>
              )}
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

          {/* CG-EGA per-region breakdown */}
          {selectedResult.cgegaOverall > 0 && (
            <div style={{ display: 'flex', gap: '0.5rem', marginBottom: '1rem', flexWrap: 'wrap' }}>
              {[
                { label: 'Hypo (≤70)', val: selectedResult.cgegaHypo, color: '#ef4444' },
                { label: 'Euglycemia', val: selectedResult.cgegaEu, color: '#34d399' },
                { label: 'Hyper (>180)', val: selectedResult.cgegaHyper, color: '#fbbf24' },
              ].map(r => (
                <span key={r.label} style={{
                  padding: '0.3rem 0.75rem', borderRadius: '8px', fontSize: '0.7rem', fontWeight: 600,
                  background: 'rgba(255,255,255,0.04)', border: '1px solid var(--border-color)',
                  color: r.val >= 80 ? '#34d399' : r.val >= 60 ? '#fbbf24' : r.val > 0 ? '#ef4444' : 'var(--text-muted)',
                }}>
                  {r.label}: {r.val > 0 ? `${r.val.toFixed(0)}%` : '—'}
                </span>
              ))}
            </div>
          )}

          {/* Prediction overlay with actual CGM */}
          {selectedOverlay && (
              <div style={{ height: '220px' }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.5rem' }}>
                  <p style={{ color: 'var(--text-muted)', fontSize: '0.75rem', fontWeight: 600, margin: 0 }}>
                    Prediction vs Actual CGM (First Case Study)
                  </p>
                  <div style={{ display: 'flex', gap: '1rem', fontSize: '0.7rem' }}>
                    <span style={{ color: 'var(--accent-cyan)' }}>— Predicted</span>
                    {selectedOverlay.hasActuals && <span style={{ color: 'rgba(255,255,255,0.6)' }}>╌╌ Actual CGM</span>}
                  </div>
                </div>
                <ResponsiveContainer width="100%" height="100%">
                  <ComposedChart data={selectedOverlay.data} margin={{ top: 5, right: 5, left: -25, bottom: 0 }}>
                    <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" vertical={false} />
                    <XAxis dataKey="time" stroke="var(--text-muted)" tick={{ fontSize: 10 }} tickFormatter={(v: number) => `${v}m`} />
                    <YAxis domain={['dataMin - 10', 'dataMax + 10']} stroke="var(--text-muted)" tick={{ fontSize: 10 }} />
                    <Tooltip
                      contentStyle={{ background: 'rgba(15, 23, 42, 0.95)', border: '1px solid rgba(255,255,255,0.1)', borderRadius: '8px', fontSize: '0.75rem', color: '#f8fafc' }}
                      itemStyle={{ color: '#f8fafc' }}
                      labelStyle={{ color: '#f8fafc', fontWeight: 700 }}
                      labelFormatter={(label) => `T+${label} min`}
                      formatter={(value: unknown, name: unknown) => [`${Number(value).toFixed(0)} mg/dL`, name === 'predicted' ? 'Predicted' : 'Actual CGM']}
                    />
                    <ReferenceLine y={70} stroke="rgba(239,68,68,0.3)" strokeDasharray="3 3" />
                    <ReferenceLine y={180} stroke="rgba(250,204,21,0.2)" strokeDasharray="3 3" />
                    {selectedOverlay.hasActuals && <Line type="monotone" dataKey="actual" stroke="rgba(255,255,255,0.5)" strokeWidth={1.5} strokeDasharray="6 3" dot={false} isAnimationActive={false} connectNulls />}
                    <Line type="monotone" dataKey="predicted" stroke="var(--accent-cyan)" strokeWidth={2} dot={false} isAnimationActive={false} />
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
