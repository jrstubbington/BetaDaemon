/** Structured post-hypoglycemia guard returned by /api/optimize (additive). */
export interface PostHypoGuardInfo {
  active: boolean;
  nadir_mg_dl: number;
  rescue_carbs_deducted_g: number;
  attenuation_factor: number;
  held?: boolean;
  reason: string;
}

/** True when the optimizer reported the model-coherence safety block. */
export function isCoherenceBlocked(results: { is_coherent?: boolean }): boolean {
  return results.is_coherent === false;
}

export const COHERENCE_LOCK_MESSAGE =
  'Dosing is locked until a fresh BG reading restores model coherence. Log a new fingerstick or wait for CGM data.';

