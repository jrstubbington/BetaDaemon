/**
 * Weight handling for the Log tab's meal optimizer form.
 *
 * The body weight (kg) drives the optimizer's pharmacokinetic scaling. The
 * form's default is the user's profile weight; on mobile the weight input is
 * collapsed behind a compact chip (responsive subtask 3), so submissions must
 * never silently degrade to a non-positive weight when the field is hidden or
 * was cleared (the shared input handler coerces empty input to 0).
 */

/** Profile weight default (kg) used by the Log tab meal form. */
export const PROFILE_WEIGHT_KG = 81.87;

/**
 * Resolves the weight to submit/display: a finite, positive value passes
 * through at full precision; anything else (0, negative, NaN, Infinity)
 * falls back to the profile weight default.
 */
export const resolveLogWeight = (weight: number): number =>
  Number.isFinite(weight) && weight > 0 ? weight : PROFILE_WEIGHT_KG;
