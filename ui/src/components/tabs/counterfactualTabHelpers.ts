import type { CounterfactualMealRow, CounterfactualOutcome } from '../../types';

export type OutcomeFilter = 'all' | CounterfactualOutcome;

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
