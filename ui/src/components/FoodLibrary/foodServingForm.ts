/**
 * Pure serving/portion draft helpers shared by both food editors
 * (ScanAddFoodModal and FoodLibraryModal). No React, no DOM, no network.
 *
 * Invariants (see docs/meal_builder_upgrade_plan.md §8):
 * - Macros/weight/count describe ONE base serving; setting "6" never divides
 *   the macro fields.
 * - New portion rows start in auto mode: if both portion weight and base
 *   serving weight evaluate positive, multiplier auto-fills as their ratio at
 *   full precision. Only auto rows recompute on weight changes.
 * - Typing a multiplier switches the row to manual mode, permanently until
 *   "use weight ratio" is pressed. Saved portions load in manual mode.
 * - A manual multiplier may disagree with weight / base weight — it is never
 *   silently corrected.
 * - Scalar metadata: omitted preserves the stored value on PUT, an explicit
 *   clear sends null, and only actually-touched fields are serialized so
 *   opening/saving an unrelated edit never materializes inferred defaults.
 */

import type { FoodItem, FoodPortionUpsertRequest } from '../../types';
import { evaluateQuantityExpression } from '../../utils/quantityExpression';
import { formatQuantityNumber } from '../../utils/mealQuantity';

export type PortionMultiplierMode = 'auto' | 'manual';

export interface PortionDraft {
  /** Stable client key for list rendering; independent of persisted ID. */
  key: string;
  /** Persisted ID when the row edits an existing saved portion. */
  id?: number;
  label: string;
  /** Raw text — accepts safe arithmetic like 45 or 90/2. */
  weightText: string;
  /** Raw text — accepts safe arithmetic; auto-filled in auto mode. */
  multiplierText: string;
  multiplierMode: PortionMultiplierMode;
}

let portionSeq = 0;

/** A fresh, empty portion row in auto mode. */
export function createPortionDraft(): PortionDraft {
  portionSeq += 1;
  return {
    key: `portion-${Date.now().toString(36)}-${portionSeq}`,
    label: '',
    weightText: '',
    multiplierText: '',
    multiplierMode: 'auto',
  };
}

/**
 * Deep-copies a saved food's portions into editable drafts. Saved rows load
 * in manual mode: the schema has no persisted auto/manual provenance flag and
 * floating-point comparison must never guess.
 */
export function portionDraftsFromFood(food: FoodItem): PortionDraft[] {
  return (food.portions ?? []).map((p) => ({
    key: `saved-${p.id}`,
    id: p.id,
    label: p.label,
    weightText: p.weight_g != null && p.weight_g > 0 ? formatQuantityNumber(p.weight_g) : '',
    multiplierText: formatQuantityNumber(p.multiplier),
    multiplierMode: 'manual',
  }));
}

/**
 * Recomputes auto-mode multipliers after a weight change. Auto rows with both
 * weights valid get the full-precision ratio; auto rows that lose either
 * denominator have their stale hidden ratio cleared, never retained.
 */
export function applyAutoMultipliers(portions: PortionDraft[], baseWeightText: string): PortionDraft[] {
  const base = evaluateQuantityExpression(baseWeightText);
  return portions.map((p) => {
    if (p.multiplierMode !== 'auto') return p;
    const weight = p.weightText.trim() === '' ? null : evaluateQuantityExpression(p.weightText);
    if (base !== null && weight !== null) {
      return { ...p, multiplierText: formatQuantityNumber(weight / base) };
    }
    return p.multiplierText === '' ? p : { ...p, multiplierText: '' };
  });
}

/** Validates every portion row (also while collapsed). Null means valid. */
export function validatePortionDrafts(portions: PortionDraft[]): string | null {
  const seen = new Set<string>();
  for (const p of portions) {
    const label = p.label.trim();
    if (!label) return 'Every named portion needs a label.';
    const folded = label.toLowerCase();
    if (seen.has(folded)) return `Duplicate portion label "${label}".`;
    seen.add(folded);
    if (evaluateQuantityExpression(p.multiplierText) === null) {
      return `Portion "${label}" needs a valid multiplier greater than zero.`;
    }
    if (p.weightText.trim() !== '' && evaluateQuantityExpression(p.weightText) === null) {
      return `Portion "${label}" has an invalid weight.`;
    }
  }
  return null;
}

/**
 * Serializes drafts into the replacement portions document. Sort order is
 * derived from visual row order; retained rows keep their IDs. Call
 * validatePortionDrafts first — invalid rows block Save instead of being
 * silently discarded.
 */
export function serializePortionDrafts(portions: PortionDraft[]): FoodPortionUpsertRequest[] {
  return portions.map((p, index) => {
    const weight = p.weightText.trim() === '' ? null : evaluateQuantityExpression(p.weightText);
    const req: FoodPortionUpsertRequest = {
      label: p.label.trim(),
      multiplier: evaluateQuantityExpression(p.multiplierText) as number,
      weight_g: weight,
      sort_order: index,
    };
    if (p.id) req.id = p.id;
    return req;
  });
}

/** Validity check for an optional serving-count field. Null means valid. */
export function validateServingCountDraft(text: string, touched: boolean): string | null {
  if (!touched || text.trim() === '') return null;
  if (evaluateQuantityExpression(text) === null) {
    return 'Serving count must be a positive number (fractions like 3/2 work).';
  }
  return null;
}

/**
 * Payload fragment for serving_count. Untouched fields are omitted (preserve
 * on PUT, NULL on POST); an explicitly cleared field sends null; a valid
 * value sends the evaluated number.
 */
export function buildServingCountPayload(text: string, touched: boolean): { serving_count?: number | null } {
  if (!touched) return {};
  const trimmed = text.trim();
  if (trimmed === '') return { serving_count: null };
  const value = evaluateQuantityExpression(trimmed);
  return value === null ? {} : { serving_count: value };
}

/** Payload fragment for serving_unit with the same omit/clear/send rules. */
export function buildServingUnitPayload(text: string, touched: boolean): { serving_unit?: string | null } {
  if (!touched) return {};
  const trimmed = text.trim();
  return { serving_unit: trimmed === '' ? null : trimmed };
}
