/** Structured post-hypoglycemia guard returned by /api/optimize (additive). */
export interface PostHypoGuardInfo {
  active: boolean;
  nadir_mg_dl: number;
  rescue_carbs_deducted_g: number;
  attenuation_factor: number;
  held?: boolean;
  reason: string;
}

/** Structured plan feasibility / model mismatch warning returned by /api/optimize. */
export interface PlanFeasibilityInfo {
  infeasible: boolean;
  model_mismatch: boolean;
  code?: string;
  recommended_total_u: number;
  clinical_ref_u: number;
  reduction_frac: number;
  reason?: string;
}

/** True when the optimizer reported the model-coherence safety block. */
export function isCoherenceBlocked(results: { is_coherent?: boolean }): boolean {
  return results.is_coherent === false;
}

/**
 * Explains the MODEL COHERENCE BLOCKED state. Logging is never removed: the
 * user must always be able to record insulin they actually took, so the block
 * requires an explicit acknowledgment instead of disabling the Log button.
 */
export const COHERENCE_LOCK_MESSAGE =
  'Model coherence is blocked. Log a fresh fingerstick to restore full MPC dosing — manual logging always stays available below so insulin you actually take is still recorded.';

/** Label for the explicit override toggle shown while coherence is blocked. */
export const COHERENCE_ACK_LABEL = 'Acknowledge low model coherence & log anyway';

/**
 * Execute & Log is gated by the coherence block only until the user explicitly
 * acknowledges it. Manual logging must never be hard-disabled by the block.
 */
export function executeDisabledByCoherence(coherenceLocked: boolean, acknowledged: boolean): boolean {
  return coherenceLocked && !acknowledged;
}
