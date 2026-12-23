export const CGM_SENSOR_CEILING_MG_DL = 400;

/**
 * Splits a raw predicted BG array into a solid in-range series (<= 400 mg/dL)
 * and a dashed overflow series (> 400 mg/dL), overlapping the transition point
 * so the rendered curve stays continuous across the CGM sensor ceiling.
 */
export function splitPredictionOverflow(predictions: number[]): {
  inRange: (number | undefined)[];
  overflow: (number | undefined)[];
  hasOverflow: boolean;
} {
  const n = predictions.length;
  const inRange: (number | undefined)[] = new Array(n).fill(undefined);
  const overflow: (number | undefined)[] = new Array(n).fill(undefined);
  let hasOverflow = false;

  for (let i = 0; i < n; i++) {
    const p = predictions[i];
    if (!(p > 0)) continue;
    if (p > CGM_SENSOR_CEILING_MG_DL) {
      hasOverflow = true;
      overflow[i] = p;
      // Bridge seamlessly from the preceding in-range sample (or into the next).
      if (i > 0 && predictions[i - 1] > 0 && predictions[i - 1] <= CGM_SENSOR_CEILING_MG_DL) {
        overflow[i - 1] = predictions[i - 1];
      }
      if (i + 1 < n && predictions[i + 1] > 0 && predictions[i + 1] <= CGM_SENSOR_CEILING_MG_DL) {
        overflow[i + 1] = predictions[i + 1];
      }
    } else {
      inRange[i] = p;
    }
  }

  return { inRange, overflow, hasOverflow };
}

/** Formats the compact Case Study sensor-saturation pill label, or null when unclipped. */
export function formatCgmCapBadge(clippedPct?: number, clippedStart?: boolean): string | null {
  const pct = typeof clippedPct === 'number' && Number.isFinite(clippedPct) && clippedPct > 0 ? clippedPct : 0;
  if (pct > 0 && clippedStart) {
    return `CGM Cap ${Math.round(pct)}% · T₀`;
  }
  if (pct > 0) {
    return `CGM Cap ${Math.round(pct)}%`;
  }
  if (clippedStart) {
    return 'CGM Cap @T₀';
  }
  return null;
}
