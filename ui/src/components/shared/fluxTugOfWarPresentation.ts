import type { FluxLeader, FluxPoint, FluxSummary } from '../../types';

export interface FluxChartRow {
  timestamp: string;
  offsetMin: number;
  carbUp: number;
  insulinDown: number;
  carbPull: number;
  insulinPull: number;
  netFlux: number;
  timeLabel: string;
}

export interface FluxCalloutPresentation {
  text: string;
  leaderLabel: string;
  toneClass: 'tone-carbs' | 'tone-insulin' | 'tone-balanced';
}

const FLUX_MINIMAL_ACTIVE_THRESHOLD = 0.15;
const CANDIDATE_FLUX_TICKS = [-60, 0, 60, 120, 180, 240];

export function formatFluxClock(iso: string | undefined, timeZone?: string): string | null {
  if (!iso) return null;
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return null;
  try {
    return date.toLocaleTimeString([], {
      hour: 'numeric',
      minute: '2-digit',
      ...(timeZone ? { timeZone } : {}),
    });
  } catch {
    return date.toLocaleTimeString([], {
      hour: 'numeric',
      minute: '2-digit',
    });
  }
}

export function formatFluxOffset(offsetMin: number): string {
  if (offsetMin === 0) return 'NOW';
  const sign = offsetMin < 0 ? '-' : '+';
  const abs = Math.abs(Math.round(offsetMin));
  if (abs < 60) {
    return `${sign}${abs}m`;
  }
  const hours = Math.floor(abs / 60);
  const mins = abs % 60;
  return mins === 0 ? `${sign}${hours}h` : `${sign}${hours}h ${mins}m`;
}

export function formatSignedFluxRate(rate: number): string {
  if (!Number.isFinite(rate) || Math.abs(rate) < 0.005) {
    return '0.00';
  }
  const sign = rate > 0 ? '+' : '-';
  return `${sign}${Math.abs(rate).toFixed(2)}`;
}

export function buildFluxChartSeries(
  timeline: FluxPoint[] | undefined,
  timeZone?: string
): FluxChartRow[] {
  if (!Array.isArray(timeline) || timeline.length === 0) {
    return [];
  }

  const rows: FluxChartRow[] = [];
  for (const pt of timeline) {
    if (
      !pt ||
      typeof pt.offset_min !== 'number' ||
      !Number.isFinite(pt.offset_min) ||
      !Number.isFinite(pt.carb_pull_mg_dl_min) ||
      !Number.isFinite(pt.insulin_pull_mg_dl_min) ||
      !Number.isFinite(pt.net_flux_mg_dl_min)
    ) {
      continue;
    }
    const carbPull = Math.max(0, pt.carb_pull_mg_dl_min);
    const insulinPull = Math.max(0, pt.insulin_pull_mg_dl_min);
    rows.push({
      timestamp: pt.timestamp,
      offsetMin: pt.offset_min,
      carbUp: carbPull,
      insulinDown: -insulinPull,
      carbPull,
      insulinPull,
      netFlux: pt.net_flux_mg_dl_min,
      timeLabel: formatFluxClock(pt.timestamp, timeZone) ?? formatFluxOffset(pt.offset_min),
    });
  }

  rows.sort((a, b) => a.offsetMin - b.offsetMin);
  return rows;
}

export function computeFluxAxisDomain(rows: FluxChartRow[]): [number, number] {
  let maxMag = 0;
  for (const r of rows) {
    if (r.carbPull > maxMag) maxMag = r.carbPull;
    if (r.insulinPull > maxMag) maxMag = r.insulinPull;
    const netAbs = Math.abs(r.netFlux);
    if (netAbs > maxMag) maxMag = netAbs;
  }
  const padded = Math.max(0.5, maxMag * 1.15);
  const rounded = Math.ceil(padded * 4) / 4;
  return [-rounded, rounded];
}

export function buildFluxTicks(rows: FluxChartRow[]): number[] {
  if (rows.length === 0) return [0];
  const minOffset = rows[0].offsetMin;
  const maxOffset = rows[rows.length - 1].offsetMin;
  const ticks = CANDIDATE_FLUX_TICKS.filter((t) => t >= minOffset && t <= maxOffset);
  if (ticks.length === 0) {
    return minOffset === maxOffset ? [minOffset] : [minOffset, maxOffset];
  }
  return ticks;
}

export function findCrossoverOffset(rows: FluxChartRow[], crossoverAt?: string): number | null {
  if (!crossoverAt || rows.length === 0) return null;
  const exact = rows.find((r) => r.timestamp === crossoverAt);
  if (exact && exact.offsetMin > 0) return exact.offsetMin;

  const targetMs = Date.parse(crossoverAt);
  if (Number.isNaN(targetMs)) return null;
  for (const r of rows) {
    if (r.offsetMin > 0 && Math.abs(Date.parse(r.timestamp) - targetMs) <= 60_000) {
      return r.offsetMin;
    }
  }
  return null;
}

function overtakingSideAtCrossover(
  leader: FluxLeader,
  timeline: FluxPoint[] | undefined,
  crossoverAt: string
): 'carbs' | 'insulin' | null {
  if (leader === 'insulin') return 'carbs';
  if (leader === 'carbs') return 'insulin';
  if (!Array.isArray(timeline)) return null;

  const idx = timeline.findIndex((pt) => pt.timestamp === crossoverAt);
  if (idx === -1) return null;
  for (let i = idx; i < timeline.length; i++) {
    if (timeline[i].net_flux_mg_dl_min >= 0.1) return 'carbs';
    if (timeline[i].net_flux_mg_dl_min <= -0.1) return 'insulin';
  }
  return timeline[idx].net_flux_mg_dl_min >= 0 ? 'carbs' : 'insulin';
}

export function buildFluxCallout(
  summary: FluxSummary | undefined,
  timeline: FluxPoint[] | undefined,
  timeZone?: string
): FluxCalloutPresentation {
  const leader: FluxLeader = summary?.leader ?? 'balanced';
  const hasActiveFlux =
    Array.isArray(timeline) &&
    timeline.some(
      (pt) =>
        pt.offset_min >= 0 &&
        (pt.carb_pull_mg_dl_min >= FLUX_MINIMAL_ACTIVE_THRESHOLD ||
          pt.insulin_pull_mg_dl_min >= FLUX_MINIMAL_ACTIVE_THRESHOLD)
    );

  const crossoverClock = formatFluxClock(summary?.crossover_at, timeZone);

  if (leader === 'insulin') {
    if (crossoverClock) {
      return {
        text: `Insulin leading now · Carbs overtake at ~${crossoverClock}`,
        leaderLabel: 'Insulin Lead',
        toneClass: 'tone-insulin',
      };
    }
    const peakClock = formatFluxClock(summary?.peak_insulin_at, timeZone);
    return {
      text: peakClock
        ? `Insulin leading now · Peaks ~${peakClock}`
        : 'Insulin leading now · Net downward pull',
      leaderLabel: 'Insulin Lead',
      toneClass: 'tone-insulin',
    };
  }

  if (leader === 'carbs') {
    if (crossoverClock) {
      return {
        text: `Carbs leading now · Insulin overtakes at ~${crossoverClock}`,
        leaderLabel: 'Carb Surge',
        toneClass: 'tone-carbs',
      };
    }
    const peakClock = formatFluxClock(summary?.peak_carb_at, timeZone);
    return {
      text: peakClock
        ? `Carbs leading now · Peaks ~${peakClock}`
        : 'Carbs leading now · Net upward absorption',
      leaderLabel: 'Carb Surge',
      toneClass: 'tone-carbs',
    };
  }

  if (!hasActiveFlux && !crossoverClock) {
    return {
      text: 'Balanced — minimal active flux',
      leaderLabel: 'Balanced',
      toneClass: 'tone-balanced',
    };
  }

  if (crossoverClock && summary?.crossover_at) {
    const side = overtakingSideAtCrossover(leader, timeline, summary.crossover_at);
    if (side === 'carbs') {
      return {
        text: `Balanced now · Carbs take lead at ~${crossoverClock}`,
        leaderLabel: 'Balanced',
        toneClass: 'tone-balanced',
      };
    }
    if (side === 'insulin') {
      return {
        text: `Balanced now · Insulin takes lead at ~${crossoverClock}`,
        leaderLabel: 'Balanced',
        toneClass: 'tone-balanced',
      };
    }
  }

  return {
    text: 'Balanced now · Carb absorption and insulin matched',
    leaderLabel: 'Balanced',
    toneClass: 'tone-balanced',
  };
}
