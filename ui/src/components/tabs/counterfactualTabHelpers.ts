import type {
  CounterfactualComparisonMethod,
  CounterfactualMealRow,
  CounterfactualOutcome,
  CounterfactualScorecardResponse,
} from '../../types';

export type OutcomeFilter = 'all' | CounterfactualOutcome;

export interface ComparisonCellLabels {
  dosing: string;
  peak: string;
  nadir: string;
  tir: string;
}

export function getComparisonMethodBadge(meal: CounterfactualMealRow): string {
  if (meal.comparison_method === 'in_silico_ode') {
    return 'In-Silico Delivered vs. Clinical Upfront';
  }
  const n = meal.sample_count || meal.obs_count;
  return `Matched-Timestamp CGM (n=${n})`;
}

export function getComparisonCellLabels(method: CounterfactualComparisonMethod): ComparisonCellLabels {
  if (method === 'in_silico_ode') {
    return {
      dosing: 'Dosing (Delivered vs. Clinical Upfront)',
      peak: 'Peak BG (Delivered ODE vs. Clinical)',
      nadir: 'Nadir BG (Delivered ODE vs. Clinical)',
      tir: '0–4h TIR (Delivered ODE vs. Clinical)',
    };
  }
  return {
    dosing: 'Dosing (Delivered vs. Clinical Upfront)',
    peak: 'Peak BG (CGM vs. Matched Clinical)',
    nadir: 'Nadir BG (CGM vs. Matched Clinical)',
    tir: '0–4h TIR (CGM vs. Matched Clinical)',
  };
}

export function summarizeSkippedMeals(
  data: CounterfactualScorecardResponse
): { total: number; summaryText: string } {
  const overlapping = data.skipped_overlapping ?? 0;
  const sparse = data.skipped_insufficient_bg ?? 0;
  const smallSnack = data.skipped_small_snack ?? 0;
  const deviated = data.skipped_deviated ?? 0;
  const unoptimized = data.skipped_unoptimized ?? 0;
  const excluded = data.skipped_excluded ?? 0;
  const noState = data.skipped_no_state ?? 0;

  const deviatedUnopt = deviated + unoptimized;
  const total = overlapping + sparse + smallSnack + deviatedUnopt + excluded + noState;

  const parts = [
    `${overlapping} overlapping window`,
    `${sparse} sparse (<3 BG)`,
    `${smallSnack} small snack (<20g)`,
    `${deviatedUnopt} deviated/unoptimized`,
  ];
  if (excluded > 0) {
    parts.push(`${excluded} site leak/occlusion`);
  }
  if (noState > 0) {
    parts.push(`${noState} missing EnKF state`);
  }

  return {
    total,
    summaryText: `Excluded ${total} meals: ${parts.join(' · ')}.`,
  };
}

function round1(val: number): number {
  const r = (val < 0 ? -1 : 1) * (Math.round(Math.abs(val) * 10) / 10);
  return r === 0 ? 0 : r;
}

export function formatSignedDeltaMgdl(val: number | null | undefined): string {
  if (val == null || !Number.isFinite(val)) return '—';
  const clean = round1(val);
  if (clean === 0) return '0.0';
  return `${clean > 0 ? '+' : '−'}${Math.abs(clean).toFixed(1)}`;
}

export function formatSignedDeltaPct(val: number | null | undefined): string {
  if (val == null || !Number.isFinite(val)) return '—';
  const clean = round1(val);
  if (clean === 0) return '0.0%';
  return `${clean > 0 ? '+' : '−'}${Math.abs(clean).toFixed(1)}%`;
}

export function filterMealsByOutcome(
  meals: CounterfactualMealRow[] | null | undefined,
  filter: OutcomeFilter
): CounterfactualMealRow[] {
  if (!Array.isArray(meals)) return [];
  if (filter === 'all') return meals;
  return meals.filter((m) => m.outcome === filter);
}

export function formatMealTimestamp(iso: string): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  });
}

export function winLossBarSegments(
  wins: number,
  ties: number,
  losses: number
): { winPct: number; tiePct: number; lossPct: number; total: number } {
  const total = Math.max(0, wins) + Math.max(0, ties) + Math.max(0, losses);
  if (total === 0) {
    return { winPct: 0, tiePct: 0, lossPct: 0, total: 0 };
  }
  return {
    winPct: (Math.max(0, wins) / total) * 100,
    tiePct: (Math.max(0, ties) / total) * 100,
    lossPct: (Math.max(0, losses) / total) * 100,
    total,
  };
}
