/**
 * Central Meal Builder quantity math: unit choices, unit→multiplier
 * resolution, macro scaling, and numeric display formatting.
 *
 * Nutrition is always defined **per base serving**. Every available unit has a
 * positive finite "base servings per unit" factor:
 *
 * | Unit        | Availability                        | Factor                  | Multiplier            |
 * |-------------|-------------------------------------|-------------------------|-----------------------|
 * | servings    | always                              | 1                       | q                     |
 * | g           | serving_weight_g finite and > 0      | 1 / serving_weight_g    | q / serving_weight_g  |
 * | count unit  | serving_count > 0, label nonblank   | 1 / serving_count       | q / serving_count     |
 * | named portion | saved multiplier finite and > 0   | saved multiplier        | q × saved multiplier  |
 *
 * Pure module: no React, no DOM, no network. All functions are total and never
 * throw; invalid data resolves to null / an invalid discriminated result.
 */

import type { FoodItem, FoodPortion, MealBuilderRow, MealComponent } from '../types';
import { evaluateQuantityExpression } from './quantityExpression';
import { giTierToIndex } from '../components/FoodLibrary/giTiers';

/** One selectable unit in the Meal Builder quantity dropdown. */
export interface MealUnitOption {
  /** Stable internal key: 'servings' | 'g' | 'count' | 'portion:<id>'. */
  key: string;
  /** Display label; reserved words are disambiguated (e.g. "g — named portion"). */
  label: string;
  /** Base servings per one unit; finite and strictly positive. */
  factor: number;
}

/** Minimal food metadata needed for unit conversions (FoodItem satisfies it). */
export interface FoodQuantityMeta {
  serving_weight_g?: number | null;
  serving_count?: number | null;
  serving_unit?: string | null;
  portions?: FoodPortion[] | null;
}

/** Resolved quantity for one row: multiplier plus concise display text. */
export interface QuantityResolution {
  /** Base-serving multiplier, unrounded. */
  multiplier: number;
  /** Concise display snapshot, e.g. "16 rolls" or "1 Large". */
  display?: string;
}

/**
 * Disambiguates a custom label that would collide with a built-in unit key.
 * A portion called "g" shows as "g — named portion"; a count unit called
 * "servings" shows as "servings — count".
 */
function disambiguateLabel(label: string, kind: 'count' | 'named portion'): string {
  const trimmed = label.trim();
  const lower = trimmed.toLowerCase();
  if (lower === 'g' || lower === 'servings' || lower === 'serving' || lower === 'srv') {
    return `${trimmed} — ${kind}`;
  }
  return trimmed;
}

function isPositiveFinite(v: number | null | undefined): v is number {
  return typeof v === 'number' && Number.isFinite(v) && v > 0;
}

/**
 * Lists the unit choices for one food, in dropdown order. Guards live here as
 * well as in any consumer: unavailable units are simply absent.
 */
export function getMealUnitOptions(food: FoodQuantityMeta): MealUnitOption[] {
  const options: MealUnitOption[] = [{ key: 'servings', label: 'servings', factor: 1 }];
  if (isPositiveFinite(food.serving_weight_g)) {
    options.push({ key: 'g', label: 'g', factor: 1 / (food.serving_weight_g as number) });
  }
  const countLabel = (food.serving_unit ?? '').trim();
  if (isPositiveFinite(food.serving_count) && countLabel) {
    options.push({
      key: 'count',
      label: disambiguateLabel(countLabel, 'count'),
      factor: 1 / (food.serving_count as number),
    });
  }
  const portions = food.portions ?? [];
  for (const p of portions) {
    if (isPositiveFinite(p.multiplier)) {
      options.push({
        key: `portion:${p.id}`,
        label: disambiguateLabel(p.label, 'named portion'),
        factor: p.multiplier,
      });
    }
  }
  return options;
}

function findUnitOption(food: FoodQuantityMeta, unitKey: string): MealUnitOption | null {
  return getMealUnitOptions(food).find((o) => o.key === unitKey) ?? null;
}

function isPortionKey(unitKey: string): boolean {
  return unitKey.startsWith('portion:');
}

/** Formats a number as plain decimal text without grouping or exponents. */
export function formatQuantityNumber(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '';
  let s = String(n);
  if (/e/i.test(s)) {
    // Expand exponent notation to a plain decimal string, preserving enough
    // significant digits to round-trip through the evaluator.
    const match = s.match(/^(-?)(\d+)(?:\.(\d+))?e(-?\d+)$/i);
    if (match) {
      const [, sign, int, frac = '', exp] = match;
      const digits = int + frac;
      const e = parseInt(exp, 10);
      let plain: string;
      if (e >= 0) {
        if (e >= frac.length) {
          plain = digits + '0'.repeat(e - frac.length);
        } else {
          plain = digits.slice(0, int.length + e) + '.' + digits.slice(int.length + e);
        }
      } else {
        const zeros = -e - int.length;
        plain = zeros >= 0
          ? `0.${'0'.repeat(zeros)}${digits}`
          : digits.slice(0, int.length + e) + '.' + digits.slice(int.length + e);
      }
      s = sign + plain;
    } else {
      // Fallback for unexpected shapes: fixed decimals, trailing zeros trimmed.
      s = n.toFixed(20).replace(/(\.\d*?)0+$/, '$1').replace(/\.$/, '');
    }
  }
  return s;
}

/** Resolved-quantity hint like "= 2.67x" (presentation only, never submitted). */
export function formatMultiplierHint(multiplier: number): string {
  if (!Number.isFinite(multiplier) || multiplier <= 0) return '';
  const rounded = multiplier.toFixed(2).replace(/\.?0+$/, '');
  return `= ${rounded === '' ? '0' : rounded}x`;
}

/**
 * Resolves one row's entered quantity against a selected unit.
 *
 * The entered quantity may be any expression accepted by the safe evaluator
 * (e.g. `16/6`, `(10+6)/2`). For named portions an empty quantity defaults to
 * 1 item. Returns null when the expression is invalid, the selected unit is
 * unavailable (e.g. the portion was deleted), or the resulting multiplier is
 * not finite and strictly positive.
 */
export function resolveQuantityToMultiplier(
  meta: FoodQuantityMeta,
  quantityText: string,
  unitKey: string,
): QuantityResolution | null {
  const option = findUnitOption(meta, unitKey);
  if (!option) return null;
  const isPortion = isPortionKey(unitKey);
  let q: number | null;
  if (isPortion && quantityText.trim() === '') {
    q = 1; // named portion: entered quantity defaults to 1
  } else {
    q = evaluateQuantityExpression(quantityText);
  }
  if (q === null) return null;
  const multiplier = q * option.factor;
  if (!Number.isFinite(multiplier) || multiplier <= 0) return null;
  const qtyText = formatQuantityNumber(q);
  const display = isPortion
    ? qtyText ? `${qtyText} ${option.label}` : ''
    : unitKey === 'count'
      ? `${qtyText} ${option.label}`
      : unitKey === 'g'
        ? `${qtyText} g`
        : `${qtyText} ${qtyText === '1' ? 'serving' : 'servings'}`;
  return { multiplier, display };
}

/** Convenience wrapper resolving directly from a FoodItem. */
export function resolveServingMultiplier(
  food: FoodItem,
  quantityText: string,
  unitKey: string,
): number | null {
  return resolveQuantityToMultiplier(food, quantityText, unitKey)?.multiplier ?? null;
}

/**
 * Converts a row's quantity text for a unit switch while preserving the
 * physical amount: newQuantity = (oldFactor × oldQuantity) / newFactor.
 * Returns null when the old text is invalid or the new unit is unavailable;
 * callers then keep the old text and leave the row invalid.
 */
export function convertQuantityForUnitSwitch(
  meta: FoodQuantityMeta,
  quantityText: string,
  fromUnitKey: string,
  toUnitKey: string,
): { quantity: string } | null {
  if (fromUnitKey === toUnitKey) return { quantity: quantityText };
  const from = findUnitOption(meta, fromUnitKey);
  const to = findUnitOption(meta, toUnitKey);
  if (!from || !to) return null;
  const q = evaluateQuantityExpression(quantityText);
  if (q === null) return null;
  const multiplier = q * from.factor;
  if (!Number.isFinite(multiplier) || multiplier <= 0) return null;
  const newQuantity = multiplier / to.factor;
  if (!Number.isFinite(newQuantity) || newQuantity <= 0) return null;
  const text = formatQuantityNumber(newQuantity);
  if (text === '' || text.length > 256) return null;
  // Round-trip check with floating tolerance, not exact string equality.
  const back = evaluateQuantityExpression(text);
  if (back === null || Math.abs(back - newQuantity) > Math.abs(newQuantity) * 1e-12) return null;
  return { quantity: text };
}

/** Result of resolving every editable row against the food list. */
export type MealComponentResolution =
  | { valid: true; components: MealComponent[] }
  | { valid: false; errors: Record<string, string>; components: MealComponent[] };

/**
 * Resolves all Meal Builder rows into validated numeric components. A single
 * invalid row (bad expression, missing food, deleted portion) invalidates the
 * whole collection — rows are never silently dropped from a meal.
 */
export function resolveMealComponents(
  rows: MealBuilderRow[],
  foods: FoodItem[],
): MealComponentResolution {
  const components: MealComponent[] = [];
  const errors: Record<string, string> = {};
  let valid = true;
  for (const row of rows) {
    const food = foods.find((f) => f.id === row.foodId);
    if (!food) {
      valid = false;
      errors[row.id] = 'Food is no longer available — remove this row.';
      continue;
    }
    const option = findUnitOption(food, row.unit);
    if (!option) {
      valid = false;
      errors[row.id] = `The selected unit is unavailable for ${food.name} — pick another unit.`;
      continue;
    }
    const resolution = resolveQuantityToMultiplier(food, row.quantity, row.unit);
    if (!resolution) {
      valid = false;
      errors[row.id] = 'Enter a valid quantity, e.g. 1/2, 0.75, or (2+1)/3.';
      continue;
    }
    components.push({
      foodId: row.foodId,
      servings: resolution.multiplier,
      displayQuantity: resolution.display,
    });
  }
  if (!valid) {
    return { valid: false, errors, components: [] };
  }
  return { valid: true, components };
}

/** Aggregate scaled macros for a set of resolved components. */
export interface ScaledMealTotals {
  carbs_g: number;
  fat_g: number;
  protein_g: number;
  sugar_g: number;
  fiber_g: number;
  caffeine_mg: number;
  alcohol_grams: number;
  /** Carb-weighted GI sum (only foods with positive GI and carbs contribute). */
  giWeightedSum: number;
  /** Carb grams eligible for the weighted-GI average. */
  carbsForGI: number;
  /**
   * Carb-weighted average GI rounded to an integer, or 0 when no eligible
   * foods. Identical to the UI's existing GI formula; GI itself is never
   * multiplied by quantity.
   */
  effectiveGI: number;
}

const ZERO_TOTALS: ScaledMealTotals = {
  carbs_g: 0,
  fat_g: 0,
  protein_g: 0,
  sugar_g: 0,
  fiber_g: 0,
  caffeine_mg: 0,
  alcohol_grams: 0,
  giWeightedSum: 0,
  carbsForGI: 0,
  effectiveGI: 0,
};

/**
 * Scales each food's base-serving macros by its resolved multiplier and sums.
 * Full precision is kept — callers round only for display. Zero macros are
 * valid (e.g. zero-carb foods); missing foods are skipped without inventing
 * values (callers gate on resolveMealComponents validity first).
 */
export function scaleMealComponents(
  components: MealComponent[],
  foods: FoodItem[],
): ScaledMealTotals {
  if (components.length === 0) return { ...ZERO_TOTALS };
  const totals: ScaledMealTotals = { ...ZERO_TOTALS };
  for (const mc of components) {
    if (!Number.isFinite(mc.servings) || mc.servings <= 0) continue;
    const f = foods.find((x) => x.id === mc.foodId);
    if (!f) continue;
    totals.carbs_g += f.carbs_g * mc.servings;
    totals.fat_g += f.fat_g * mc.servings;
    totals.protein_g += f.protein_g * mc.servings;
    totals.sugar_g += f.sugar_g * mc.servings;
    totals.fiber_g += f.fiber_g * mc.servings;
    totals.caffeine_mg += (f.caffeine_mg ?? 0) * mc.servings;
    totals.alcohol_grams += (f.alcohol_grams ?? 0) * mc.servings;
    const foodGI = f.glycemic_index || giTierToIndex(f.gi_tier || '');
    if (foodGI > 0 && f.carbs_g > 0) {
      totals.giWeightedSum += foodGI * f.carbs_g * mc.servings;
      totals.carbsForGI += f.carbs_g * mc.servings;
    }
  }
  if (totals.carbsForGI > 0) {
    totals.effectiveGI = Math.round(totals.giWeightedSum / totals.carbsForGI);
  }
  return totals;
}

let rowSeq = 0;

/** Creates a Meal Builder row initialized to "1" base serving. */
export function createMealBuilderRow(foodId: number): MealBuilderRow {
  rowSeq += 1;
  return {
    id: `row-${Date.now().toString(36)}-${rowSeq}`,
    foodId,
    quantity: '1',
    unit: 'servings',
  };
}
