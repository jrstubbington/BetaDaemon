import type { ClinicalCounterfactual, OptimizeChartPoint } from '../../types';

export interface LiveCounterfactualSummary {
  bolusU: number;
  bolusLabel: string;
  optPeak: number;
  optMin: number;
  optTirPct: number;
  cfPeak: number;
  cfMin: number;
  cfTirPct: number;
  peakDelta: number;
  nadirDelta: number;
  tirDelta: number;
  hypoAvoided: boolean;
  hypoIncurred: boolean;
}

function round1(val: number): number {
  const r = (val < 0 ? -1 : 1) * (Math.round(Math.abs(val) * 10) / 10);
  return r === 0 ? 0 : r;
}

export function formatCounterfactualDelta(val: number, unit: string): string {
  if (!Number.isFinite(val)) return '—';
  const clean = round1(val);
  if (clean === 0) return `0.0${unit}`;
  const sign = clean > 0 ? '+' : '−';
  return `${sign}${Math.abs(clean).toFixed(1)}${unit}`;
}

export function summarizeLiveCounterfactual(
  bgCurve: number[] | null | undefined,
  cf: ClinicalCounterfactual | null | undefined
): LiveCounterfactualSummary | null {
  if (!cf || !Array.isArray(bgCurve) || bgCurve.length === 0 || !Array.isArray(cf.trajectory) || cf.trajectory.length === 0) {
    return null;
  }
  const finiteVals = bgCurve
    .filter((v) => typeof v === 'number' && Number.isFinite(v))
    .map((v) => (v < 0 ? 0 : v));
  if (finiteVals.length === 0) {
    return null;
  }

  let optPeak = finiteVals[0];
  let optMin = finiteVals[0];
  let inRange = 0;
  for (const v of finiteVals) {
    if (v > optPeak) optPeak = v;
    if (v < optMin) optMin = v;
    if (v >= 70 && v <= 180) inRange++;
  }
  const optTirPct = round1((inRange / finiteVals.length) * 100);
  const optPeakR = round1(optPeak);
  const optMinR = round1(optMin);

  const cfPeak = round1(cf.peak_bg);
  const cfMin = round1(cf.min_bg);
  const cfTirPct = round1(cf.tir_pct);

  return {
    bolusU: cf.bolus_u,
    bolusLabel: `Clinical Baseline (${cf.bolus_u.toFixed(1)}U upfront)`,
    optPeak: optPeakR,
    optMin: optMinR,
    optTirPct,
    cfPeak,
    cfMin,
    cfTirPct,
    peakDelta: round1(optPeakR - cfPeak),
    nadirDelta: round1(optMinR - cfMin),
    tirDelta: round1(optTirPct - cfTirPct),
    hypoAvoided: cfMin < 70 && optMinR >= 70,
    hypoIncurred: optMinR < 70 && cfMin >= 70,
  };
}

export function attachClinicalCurveToPoints(
  points: OptimizeChartPoint[],
  cfTrajectory?: number[] | null
): OptimizeChartPoint[] {
  if (!Array.isArray(cfTrajectory) || cfTrajectory.length === 0) {
    return points;
  }
  return points.map((pt) => {
    if (pt.time < 0 || pt.time % 5 !== 0) {
      return pt;
    }
    const idx = pt.time / 5;
    if (idx < 0 || idx >= cfTrajectory.length) {
      return pt;
    }
    const raw = cfTrajectory[idx];
    if (typeof raw !== 'number' || !Number.isFinite(raw)) {
      return pt;
    }
    return {
      ...pt,
      clinical_bg: raw < 0 ? 0 : raw,
    };
  });
}
