export const DEFAULT_FLUX_UNITS = 'mg/dL/min';

export const FLUX_COLORS = {
  ra: '#f59e0b',
  disposal: '#38bdf8',
  netEgp: '#34d399',
} as const;

export const FLUX_SERIES_NAMES = {
  ra: 'Ra',
  disposal: 'Disposal',
  netEgp: 'Net EGP',
} as const;

export interface FluxChartPoint {
  flux_ra?: number;
  flux_disposal?: number;
  flux_net_egp?: number;
}

export function formatFluxValue(
  value: number | null | undefined,
  units: string = DEFAULT_FLUX_UNITS,
  signed: boolean = false,
): string {
  if (value == null || !Number.isFinite(value)) {
    return '—';
  }
  const abs = Math.abs(value);
  const rounded = Math.round(value * 100) / 100;
  const displayNum = Object.is(rounded, -0) ? 0 : rounded;
  const prefix = signed && displayNum > 0 ? '+' : '';
  const decimals = abs >= 10 ? 1 : 2;
  return `${prefix}${displayNum.toFixed(decimals)} ${units}`;
}

export function computeFluxYDomain(rows: FluxChartPoint[]): [number, number] {
  let minVal = 0;
  let maxVal = 0;
  let hasPoint = false;

  for (const row of rows) {
    for (const v of [row.flux_ra, row.flux_disposal, row.flux_net_egp]) {
      if (v != null && Number.isFinite(v)) {
        hasPoint = true;
        if (v < minVal) minVal = v;
        if (v > maxVal) maxVal = v;
      }
    }
  }

  if (!hasPoint) {
    return [-0.5, 2.0];
  }

  const span = Math.max(0.5, maxVal - minVal);
  const pad = span * 0.1;
  const lo = minVal < 0 ? Math.floor((minVal - pad) * 10) / 10 : 0;
  const hi = Math.max(0.5, Math.ceil((maxVal + pad) * 10) / 10);
  return [lo, hi];
}
