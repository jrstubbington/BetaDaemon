import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  AlertTriangle,
  Award,
  CheckCircle2,
  GitCompareArrows,
  Info,
  RefreshCw,
  ShieldCheck,
  TrendingDown,
  TrendingUp,
} from 'lucide-react';
import { fetchCounterfactualScorecard, isAbortError } from '../../api';
import type { CounterfactualMealRow, CounterfactualScorecardResponse } from '../../types';
import {
  filterMealsByOutcome,
  formatMealTimestamp,
  formatSignedDeltaMgdl,
  formatSignedDeltaPct,
  getComparisonCellLabels,
  getComparisonMethodBadge,
  summarizeSkippedMeals,
  winLossBarSegments,
  type OutcomeFilter,
} from './counterfactualTabHelpers';

interface CounterfactualTabProps {
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const OUTCOME_LABEL: Record<CounterfactualMealRow['outcome'], string> = {
  win: 'BetaDaemon Win',
  tie: 'Tie',
  loss: 'Clinical Beat BetaDaemon',
};

const CounterfactualMealCard: React.FC<{ meal: CounterfactualMealRow }> = ({ meal }) => {
  const peakTone = meal.peak_delta_mg_dl <= -10 ? 'good' : meal.peak_delta_mg_dl >= 10 ? 'bad' : 'neutral';
  const tirTone = meal.tir_delta_pct >= 5 ? 'good' : meal.tir_delta_pct <= -5 ? 'bad' : 'neutral';
  const cellLabels = getComparisonCellLabels(meal.comparison_method);
  const methodBadge = getComparisonMethodBadge(meal);

  return (
    <article className={`cf-meal-card outcome-${meal.outcome}`} aria-label={`${meal.meal_name} comparison`}>
      <div className="cf-meal-head">
        <div className="cf-meal-title-block">
          <div className="cf-meal-title-row">
            <h4 className="cf-meal-name">{meal.meal_name || 'Optimized Meal'}</h4>
            <span className="cf-method-pill">{methodBadge}</span>
            {meal.adherence_status === 'deviated' && (
              <span className="cf-adherence-pill deviated" title="Actual dosing differed from the recommended plan">
                Deviated
              </span>
            )}
            {meal.sparse_obs && (
              <span className="research-low-n-pill" title={`Only ${meal.obs_count} BG readings in 0–4h`}>
                sparse (n={meal.obs_count})
              </span>
            )}
            {meal.hypo_avoided && (
              <span className="cf-hypo-pill good">Hypo avoided</span>
            )}
            {meal.hypo_incurred && (
              <span className="cf-hypo-pill bad">Actual &lt;70</span>
            )}
          </div>
          <div className="cf-meal-meta tabular-nums">
            <span>{formatMealTimestamp(meal.meal_time)}</span>
            <span>·</span>
            <span>{meal.carbs_g.toFixed(0)}g C</span>
            {(meal.fat_g > 0 || meal.protein_g > 0) && (
              <span>
                / {meal.fat_g.toFixed(0)}g F / {meal.protein_g.toFixed(0)}g P
              </span>
            )}
            <span>·</span>
            <span>BG₀ {meal.starting_bg.toFixed(0)}</span>
            <span>·</span>
            <span>IOB₀ {meal.starting_iob.toFixed(1)}U</span>
            {meal.comparison_method === 'in_silico_ode' && (
              <>
                <span>·</span>
                <span>n={meal.obs_count} BG</span>
              </>
            )}
          </div>
        </div>

        <div className="cf-meal-outcome-wrap">
          <span className={`cf-outcome-badge outcome-${meal.outcome}`}>
            {OUTCOME_LABEL[meal.outcome]}
          </span>
          <span className="cf-outcome-reason">{meal.outcome_reason}</span>
        </div>
      </div>

      <div className="cf-meal-metrics tabular-nums">
        <div className="cf-meal-cell">
          <span className="cf-cell-label">{cellLabels.dosing}</span>
          <div className="cf-cell-values">
            <strong>{meal.actual_bolus_u.toFixed(1)}U</strong>
            <span className="cf-cell-vs">vs {meal.clinical_bolus_u.toFixed(1)}U upfront</span>
          </div>
          <span className="cf-cell-sub">
            {meal.recommended_prebolus_min > 0
              ? `Pre-bolus ${meal.recommended_prebolus_min}m`
              : 'At meal'}
            {meal.recommended_delayed_u > 0
              ? ` · +${meal.recommended_delayed_u.toFixed(1)}U delayed`
              : ''}
          </span>
        </div>

        <div className="cf-meal-cell">
          <span className="cf-cell-label">{cellLabels.peak}</span>
          <div className="cf-cell-values">
            <strong>{meal.actual_peak_bg.toFixed(0)}</strong>
            <span className="cf-cell-vs">vs {meal.clinical_peak_bg.toFixed(0)} mg/dL</span>
          </div>
          <span className={`cf-cell-delta tone-${peakTone}`}>
            Δ {formatSignedDeltaMgdl(meal.peak_delta_mg_dl)} mg/dL
          </span>
        </div>

        <div className="cf-meal-cell">
          <span className="cf-cell-label">{cellLabels.nadir}</span>
          <div className="cf-cell-values">
            <strong>{meal.actual_min_bg.toFixed(0)}</strong>
            <span className="cf-cell-vs">vs {meal.clinical_min_bg.toFixed(0)} mg/dL</span>
          </div>
          <span className="cf-cell-sub">
            Δ {formatSignedDeltaMgdl(meal.min_delta_mg_dl)} mg/dL
          </span>
        </div>

        <div className="cf-meal-cell">
          <span className="cf-cell-label">{cellLabels.tir}</span>
          <div className="cf-cell-values">
            <strong>{meal.actual_tir_pct.toFixed(0)}%</strong>
            <span className="cf-cell-vs">vs {meal.clinical_tir_pct.toFixed(0)}%</span>
          </div>
          <span className={`cf-cell-delta tone-${tirTone}`}>
            Δ {formatSignedDeltaPct(meal.tir_delta_pct)}
          </span>
        </div>
      </div>
    </article>
  );
};

export const CounterfactualScorecardContent: React.FC<{
  data: CounterfactualScorecardResponse;
  outcomeFilter: OutcomeFilter;
  onOutcomeFilterChange: (next: OutcomeFilter) => void;
}> = ({ data, outcomeFilter, onOutcomeFilterChange }) => {
  const baselineLabel = data.baseline_label || 'Model-Estimated Clinical Counterfactual';
  const filteredMeals = filterMealsByOutcome(data.meals, outcomeFilter);
  const segs = winLossBarSegments(data.wins, data.ties, data.losses);
  const skipped = summarizeSkippedMeals(data);

  const avgPeakTone =
    data.avg_peak_delta_mg_dl == null
      ? 'neutral'
      : data.avg_peak_delta_mg_dl <= -5
        ? 'good'
        : data.avg_peak_delta_mg_dl >= 5
          ? 'bad'
          : 'neutral';
  const avgTirTone =
    data.avg_tir_delta_pct == null
      ? 'neutral'
      : data.avg_tir_delta_pct >= 2
        ? 'good'
        : data.avg_tir_delta_pct <= -2
          ? 'bad'
          : 'neutral';

  return (
    <div className="cf-sections">
      {/* Methodology / Honest Framing Banner */}
      <div className="cf-baseline-note" role="note">
        <Info size={16} style={{ flexShrink: 0, marginTop: '1px' }} />
        <div>
          <strong>{baselineLabel}:</strong>{' '}
          {data.include_deviated
            ? 'Evaluates isolated meals (≥20g carbs, clean 0–4h window, ≥3 post-meal BG readings), including deviated decisions, '
            : 'Evaluates isolated FOLLOWED meals (≥20g carbs, clean 0–4h window, ≥3 post-meal BG readings) '}
          against a causal 100%-upfront clinical bolus (
          <code>Carbs/{data.icr.toFixed(0)} + (BG₀−{data.target_bg.toFixed(0)})/{data.cf.toFixed(0)} − IOB₀</code>
          ). CGM windows use <strong>Matched-Timestamp</strong> sampling at the exact CGM timestamps;
          fingerstick-only windows use <strong>In-Silico Delivered vs. Clinical Upfront</strong> ODE rollouts
          from the identical pre-meal EnKF state on the same 5-minute grid.
        </div>
      </div>

      {/* Aggregate KPI Grid */}
      <section className="cf-kpi-grid" aria-label="Counterfactual aggregate metrics">
        <div className="glass-panel cf-kpi-card">
          <span className="cf-kpi-label">Meals Evaluated</span>
          <strong className="cf-kpi-value tabular-nums">{data.meals_evaluated}</strong>
          <span className="cf-kpi-sub">
            Last {data.days}d
            {skipped.total > 0 ? ` · ${skipped.total} skipped` : ''}
          </span>
        </div>

        <div className="glass-panel cf-kpi-card">
          <span className="cf-kpi-label">Avg Peak Delta</span>
          <strong className={`cf-kpi-value tabular-nums tone-${avgPeakTone}`}>
            {data.avg_peak_delta_mg_dl == null
              ? '—'
              : `${formatSignedDeltaMgdl(data.avg_peak_delta_mg_dl)} mg/dL`}
          </strong>
          <span className="cf-kpi-sub">
            <TrendingDown size={12} /> Negative = lower peak than clinical
          </span>
        </div>

        <div className="glass-panel cf-kpi-card">
          <span className="cf-kpi-label">Avg 0–4h TIR Delta</span>
          <strong className={`cf-kpi-value tabular-nums tone-${avgTirTone}`}>
            {formatSignedDeltaPct(data.avg_tir_delta_pct)}
          </strong>
          <span className="cf-kpi-sub">
            <TrendingUp size={12} /> Positive = higher 70–180% TIR
          </span>
        </div>

        <div className="glass-panel cf-kpi-card">
          <span className="cf-kpi-label">Hypos Avoided</span>
          <strong className="cf-kpi-value tabular-nums tone-good">
            {data.hypos_avoided}
          </strong>
          <span className="cf-kpi-sub">
            <ShieldCheck size={12} /> Clinical &lt;70 while actual ≥70
          </span>
        </div>
      </section>

      {/* Win / Tie / Loss Scorecard & Outcome Filter */}
      <section className="glass-panel endo-section cf-wtl-card" aria-label="Win Tie Loss record">
        <div className="cf-wtl-header">
          <div className="cf-wtl-title-wrap">
            <Award size={16} color="var(--accent-primary)" />
            <h3 className="ml-status-title">Scorecard vs. {baselineLabel}</h3>
          </div>
          <div className="cf-wtl-counts tabular-nums">
            <span className="cf-wtl-stat win">{data.wins} Wins</span>
            <span className="cf-wtl-stat tie">{data.ties} Ties</span>
            <span className="cf-wtl-stat loss">{data.losses} Losses</span>
          </div>
        </div>

        {segs.total > 0 && (
          <div className="cf-wtl-bar" role="img" aria-label={`${data.wins} wins, ${data.ties} ties, ${data.losses} losses`}>
            {segs.winPct > 0 && (
              <div className="cf-wtl-seg win" style={{ width: `${segs.winPct}%` }} />
            )}
            {segs.tiePct > 0 && (
              <div className="cf-wtl-seg tie" style={{ width: `${segs.tiePct}%` }} />
            )}
            {segs.lossPct > 0 && (
              <div className="cf-wtl-seg loss" style={{ width: `${segs.lossPct}%` }} />
            )}
          </div>
        )}

        <div className="cf-filter-row" role="group" aria-label="Filter meals by outcome">
          {(
            [
              { id: 'all', label: `All (${data.meals_evaluated})` },
              { id: 'win', label: `Wins (${data.wins})` },
              { id: 'tie', label: `Ties (${data.ties})` },
              { id: 'loss', label: `Losses (${data.losses})` },
            ] as const
          ).map((btn) => (
            <button
              key={btn.id}
              type="button"
              className={`cf-filter-pill ${outcomeFilter === btn.id ? 'active' : ''} tone-${btn.id}`}
              onClick={() => onOutcomeFilterChange(btn.id)}
            >
              {btn.label}
            </button>
          ))}
        </div>

        {skipped.total > 0 && (
          <div className="cf-skip-summary">
            {skipped.summaryText}
          </div>
        )}
      </section>

      {/* Per-Meal Breakdown */}
      <section className="cf-meals-section" aria-label="Per-meal counterfactual evaluations">
        {data.meals_evaluated === 0 ? (
          <div className="glass-panel endo-section cf-empty-state">
            <AlertTriangle size={18} color="var(--status-warn)" />
            <div>
              <strong>No evaluated meals in the last {data.days} days</strong>
              <p className="endo-muted-small" style={{ margin: '0.25rem 0 0' }}>
                Meals executed or saved from Log &amp; Optimize with 0–4h post-meal BG readings will
                appear here automatically.
              </p>
            </div>
          </div>
        ) : filteredMeals.length === 0 ? (
          <div className="glass-panel endo-section cf-empty-state">
            <CheckCircle2 size={18} color="var(--accent-primary)" />
            <span>No meals match the selected outcome filter.</span>
          </div>
        ) : (
          <div className="cf-meal-list">
            {filteredMeals.map((meal) => (
              <CounterfactualMealCard key={`${meal.id}-${meal.meal_time}`} meal={meal} />
            ))}
          </div>
        )}
      </section>
    </div>
  );
};

const CounterfactualTab: React.FC<CounterfactualTabProps> = ({ showNotification }) => {
  const [days, setDays] = useState<number>(14);
  const [includeDeviated, setIncludeDeviated] = useState<boolean>(false);
  const [data, setData] = useState<CounterfactualScorecardResponse | null>(null);
  const [outcomeFilter, setOutcomeFilter] = useState<OutcomeFilter>('all');
  const [loading, setLoading] = useState<boolean>(false);
  const abortRef = useRef<AbortController | null>(null);

  const loadScorecard = useCallback(
    async (signal?: AbortSignal) => {
      const controller = signal ? null : new AbortController();
      if (controller) {
        abortRef.current?.abort();
        abortRef.current = controller;
      }
      const activeSignal = signal ?? controller!.signal;
      setLoading(true);
      try {
        const resp = await fetchCounterfactualScorecard(days, includeDeviated, activeSignal);
        if (!activeSignal.aborted) {
          setData(resp);
        }
      } catch (err: unknown) {
        if (!isAbortError(err) && !activeSignal.aborted) {
          showNotification('Failed to load counterfactual scorecard', 'error');
        }
      } finally {
        if (!activeSignal.aborted) {
          setLoading(false);
        }
      }
    },
    [days, includeDeviated, showNotification]
  );

  useEffect(() => {
    const controller = new AbortController();
    const run = async () => {
      await loadScorecard(controller.signal);
    };
    void run();
    return () => {
      controller.abort();
      abortRef.current?.abort();
    };
  }, [loadScorecard]);

  return (
    <div className="custom-scroll research-residuals-page cf-page">
      <div className="endo-header">
        <div>
          <h2 className="endo-title" style={{ display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
            <GitCompareArrows size={20} color="var(--accent-primary)" />
            <span>In Silico Counterfactual Scorecard</span>
          </h2>
          <p className="endo-subtitle">
            Retrospective audit vs. <strong>Model-Estimated Clinical Counterfactual</strong> (100% upfront ICR/CF bolus)
          </p>
        </div>

        <div className="research-residuals-controls">
          <label className="cf-deviated-toggle">
            <input
              type="checkbox"
              checked={includeDeviated}
              onChange={(e) => setIncludeDeviated(e.target.checked)}
            />
            <span>Include Deviated Meals</span>
          </label>
          <select
            value={days}
            onChange={(e) => setDays(Number(e.target.value))}
            aria-label="Counterfactual lookback days"
            className="research-days-select"
          >
            <option value={7}>7 Days</option>
            <option value={14}>14 Days</option>
            <option value={30}>30 Days</option>
            <option value={60}>60 Days</option>
            <option value={90}>90 Days</option>
          </select>
          <button
            type="button"
            className="btn-secondary research-refresh-btn"
            onClick={() => loadScorecard()}
            disabled={loading}
          >
            <RefreshCw size={13} />
            <span>{loading ? 'Evaluating…' : 'Refresh'}</span>
          </button>
        </div>
      </div>

      {data ? (
        <CounterfactualScorecardContent
          data={data}
          outcomeFilter={outcomeFilter}
          onOutcomeFilterChange={setOutcomeFilter}
        />
      ) : (
        <div className="glass-panel endo-section">
          <p className="endo-muted-small" style={{ margin: 0 }}>
            {loading
              ? 'Replaying causal EnKF states and simulating clinical counterfactuals…'
              : 'No counterfactual scorecard loaded yet.'}
          </p>
        </div>
      )}
    </div>
  );
};

export default CounterfactualTab;
