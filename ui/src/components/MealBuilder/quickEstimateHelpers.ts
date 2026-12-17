import type {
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
