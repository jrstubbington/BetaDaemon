import type {
  FoodUpsertPayload,
  MealEstimateComponent,
  MealEstimateResponse,
  MealEstimateTotals,
} from '../../types';

function nonNegFinite(value: number): number {
  return Number.isFinite(value) && value >= 0 ? value : 0;
}

export function computeEstimateTotals(
  components: MealEstimateComponent[],
): MealEstimateTotals {
  let carbs_g = 0;
  let fat_g = 0;
  let protein_g = 0;
  let fiber_g = 0;

  for (const item of components) {
    carbs_g += nonNegFinite(item.carbs_g);
    fat_g += nonNegFinite(item.fat_g);
    protein_g += nonNegFinite(item.protein_g);
    fiber_g += nonNegFinite(item.fiber_g);
  }

  return { carbs_g, fat_g, protein_g, fiber_g };
}

export function normalizeEstimatePerUnit(
  totals: MealEstimateTotals,
  divisor: number,
): MealEstimateTotals {
  const safeDivisor = Number.isFinite(divisor) && divisor > 0 ? divisor : 1;
  return {
    carbs_g: nonNegFinite(totals.carbs_g) / safeDivisor,
    fat_g: nonNegFinite(totals.fat_g) / safeDivisor,
    protein_g: nonNegFinite(totals.protein_g) / safeDivisor,
    fiber_g: nonNegFinite(totals.fiber_g) / safeDivisor,
  };
}

export function buildPerUnitFoodPayload(
  name: string,
  totals: MealEstimateTotals,
  divisor: number,
  unitLabel: string,
): FoodUpsertPayload {
  const perUnit = normalizeEstimatePerUnit(totals, divisor);
  const unit = unitLabel.trim() || 'serving';
  return {
    name: name.trim(),
    category: 'Quick Estimate',
    serving_desc: `1 ${unit}`,
    serving_count: 1,
    serving_unit: unit,
    carbs_g: perUnit.carbs_g,
    fat_g: perUnit.fat_g,
    protein_g: perUnit.protein_g,
    sugar_g: 0,
    fiber_g: perUnit.fiber_g,
    gi_tier: 'medium',
    glycemic_index: 55,
    source: 'vlm_scan',
  };
}

export function formatEstimateMacro(value: number): string {
  const safe = nonNegFinite(value);
  const rounded = Math.round(safe * 10) / 10;
  return Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(1);
}

export function sourceToolLabel(tool: string): string {
  switch (tool.trim().toLowerCase()) {
    case 'search_local_library':
      return 'Library';
    case 'search_usda':
      return 'USDA';
    case 'search_open_food_facts':
      return 'OFF';
    default:
      return 'AI';
  }
}

export function buildMealNameFromEstimate(
  estimate: MealEstimateResponse,
  components: MealEstimateComponent[],
  fallbackText: string,
): string {
  const trimmedName = (estimate.meal_name || '').trim();
  if (trimmedName) {
    return trimmedName;
  }
  const parts = components
    .map((c) => c.name.trim())
    .filter(Boolean);
  if (parts.length > 0) {
    return parts.join(' + ');
  }
  return fallbackText.trim() || 'Quick Estimate Meal';
}
