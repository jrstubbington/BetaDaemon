import type {
  FoodPhysicalForm,
  FoodUpsertPayload,
  MealEstimateComponent,
  MealEstimateResponse,
  MealEstimateTotals,
} from '../../types';
import { giTierToIndex } from '../FoodLibrary/giTiers';

export interface QuickEstimateFoodMeta {
  gi_tier: string;
  glycemic_index: number;
  physical_form: FoodPhysicalForm;
  solid_lag_min: number | null;
  matrix_coupling: number | null;
  viscosity: number | null;
  matrix_source?: string;
  matrix_rationale?: string;
}

function nonNegFinite(value: number | undefined | null): number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : 0;
}

function finiteOrNull(value: number | undefined | null): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function tierFromGI(gi: number): string {
  if (gi >= 85) return 'rapid';
  if (gi >= 65) return 'fast';
  if (gi >= 45) return 'medium';
  if (gi >= 30) return 'slow';
  if (gi > 0) return 'very_slow';
  return 'medium';
}

export function computeEstimateTotals(
  components: MealEstimateComponent[],
): MealEstimateTotals {
  let carbs_g = 0;
  let sugar_g = 0;
  let fat_g = 0;
  let protein_g = 0;
  let fiber_g = 0;
  let caffeine_mg = 0;
  let alcohol_grams = 0;

  for (const item of components) {
    const c = nonNegFinite(item.carbs_g);
    const s = Math.min(nonNegFinite(item.sugar_g), c);
    carbs_g += c;
    sugar_g += s;
    fat_g += nonNegFinite(item.fat_g);
    protein_g += nonNegFinite(item.protein_g);
    fiber_g += Math.min(nonNegFinite(item.fiber_g), c);
    caffeine_mg += nonNegFinite(item.caffeine_mg);
    alcohol_grams += nonNegFinite(item.alcohol_grams);
  }

  return { carbs_g, sugar_g, fat_g, protein_g, fiber_g, caffeine_mg, alcohol_grams };
}

export function normalizeEstimatePerUnit(
  totals: MealEstimateTotals,
  divisor: number,
): MealEstimateTotals {
  const safeDivisor = Number.isFinite(divisor) && divisor > 0 ? divisor : 1;
  return {
    carbs_g: nonNegFinite(totals.carbs_g) / safeDivisor,
    sugar_g: nonNegFinite(totals.sugar_g) / safeDivisor,
    fat_g: nonNegFinite(totals.fat_g) / safeDivisor,
    protein_g: nonNegFinite(totals.protein_g) / safeDivisor,
    fiber_g: nonNegFinite(totals.fiber_g) / safeDivisor,
    caffeine_mg: nonNegFinite(totals.caffeine_mg) / safeDivisor,
    alcohol_grams: nonNegFinite(totals.alcohol_grams) / safeDivisor,
  };
}

export function aggregateEstimateMetadata(
  components: MealEstimateComponent[],
  estimate?: MealEstimateResponse | null,
): QuickEstimateFoodMeta {
  let giWeightedSum = 0;
  let carbsForGI = 0;

  let lagSum = 0;
  let lagW = 0;
  let coupSum = 0;
  let coupW = 0;
  let viscSum = 0;
  let viscW = 0;

  let hasAnySolid = false;
  let hasAnySemiSolid = false;
  let hasAnyLiquid = false;

  for (const c of components) {
    const carbs = nonNegFinite(c.carbs_g);
    const fat = nonNegFinite(c.fat_g);
    const protein = nonNegFinite(c.protein_g);
    const w = Math.max(1, carbs + fat + protein);

    const compGI =
      typeof c.glycemic_index === 'number' && c.glycemic_index > 0
        ? c.glycemic_index
        : c.gi_tier
          ? giTierToIndex(c.gi_tier)
          : 0;
    if (carbs > 0 && compGI > 0) {
      giWeightedSum += compGI * carbs;
      carbsForGI += carbs;
    }

    const lag = finiteOrNull(c.solid_lag_min);
    const coup = finiteOrNull(c.matrix_coupling);
    const visc = finiteOrNull(c.viscosity);
    if (lag !== null) {
      lagSum += lag * w;
      lagW += w;
    }
    if (coup !== null) {
      coupSum += coup * w;
      coupW += w;
    }
    if (visc !== null) {
      viscSum += visc * w;
      viscW += w;
    }

    if (c.physical_form === 'liquid') hasAnyLiquid = true;
    else if (c.physical_form === 'semi_solid') hasAnySemiSolid = true;
    else if (c.physical_form === 'solid') hasAnySolid = true;
  }

  let glycemic_index =
    carbsForGI > 0
      ? Math.round(giWeightedSum / carbsForGI)
      : typeof estimate?.glycemic_index === 'number' && estimate.glycemic_index > 0
        ? Math.round(estimate.glycemic_index)
        : estimate?.gi_tier
          ? giTierToIndex(estimate.gi_tier)
          : 55;
  if (!Number.isFinite(glycemic_index) || glycemic_index <= 0) {
    glycemic_index = 55;
  }
  const gi_tier =
    carbsForGI > 0
      ? tierFromGI(glycemic_index)
      : estimate?.gi_tier?.trim() || tierFromGI(glycemic_index);

  let physical_form: FoodPhysicalForm = estimate?.physical_form || 'solid';
  if (hasAnySolid || hasAnySemiSolid || hasAnyLiquid) {
    if (hasAnyLiquid && !hasAnySolid && !hasAnySemiSolid) {
      physical_form = 'liquid';
    } else if (!hasAnySolid && hasAnySemiSolid) {
      physical_form = 'semi_solid';
    } else {
      physical_form = 'solid';
    }
  }

  const solid_lag_min =
    lagW > 0
      ? Math.round((lagSum / lagW) * 10) / 10
      : finiteOrNull(estimate?.solid_lag_min);
  const matrix_coupling =
    coupW > 0
      ? Math.round((coupSum / coupW) * 100) / 100
      : finiteOrNull(estimate?.matrix_coupling);
  const viscosity =
    viscW > 0
      ? Math.round((viscSum / viscW) * 100) / 100
      : finiteOrNull(estimate?.viscosity);

  const hasMatrix =
    solid_lag_min !== null && matrix_coupling !== null && viscosity !== null;
  const matrix_source = hasMatrix
    ? (estimate?.matrix_source || '').trim() || 'llm_name_only'
    : undefined;
  const matrix_rationale = (estimate?.matrix_rationale || '').trim() || undefined;

  return {
    gi_tier,
    glycemic_index,
    physical_form,
    solid_lag_min,
    matrix_coupling,
    viscosity,
    ...(matrix_source ? { matrix_source } : {}),
    ...(matrix_rationale ? { matrix_rationale } : {}),
  };
}

export function buildPerUnitFoodPayload(
  name: string,
  totals: MealEstimateTotals,
  divisor: number,
  unitLabel: string,
  meta?: QuickEstimateFoodMeta,
): FoodUpsertPayload {
  const perUnit = normalizeEstimatePerUnit(totals, divisor);
  const unit = unitLabel.trim() || 'serving';
  const giTier = meta?.gi_tier || 'medium';
  const gi = meta?.glycemic_index || giTierToIndex(giTier) || 55;
  const hasMatrix =
    meta != null &&
    typeof meta.solid_lag_min === 'number' &&
    Number.isFinite(meta.solid_lag_min) &&
    typeof meta.matrix_coupling === 'number' &&
    Number.isFinite(meta.matrix_coupling) &&
    typeof meta.viscosity === 'number' &&
    Number.isFinite(meta.viscosity);

  return {
    name: name.trim(),
    category: 'Quick Estimate',
    serving_desc: `1 ${unit}`,
    serving_count: 1,
    serving_unit: unit,
    carbs_g: perUnit.carbs_g,
    sugar_g: perUnit.sugar_g,
    fat_g: perUnit.fat_g,
    protein_g: perUnit.protein_g,
    fiber_g: perUnit.fiber_g,
    ...(nonNegFinite(perUnit.caffeine_mg) > 0 ? { caffeine_mg: perUnit.caffeine_mg } : {}),
    ...(nonNegFinite(perUnit.alcohol_grams) > 0 ? { alcohol_grams: perUnit.alcohol_grams } : {}),
    gi_tier: giTier,
    glycemic_index: gi,
    physical_form: meta?.physical_form || 'solid',
    ...(hasMatrix
      ? {
          solid_lag_min: meta.solid_lag_min,
          matrix_coupling: meta.matrix_coupling,
          viscosity: meta.viscosity,
          matrix_source: meta.matrix_source || 'llm_name_only',
          ...(meta.matrix_rationale ? { matrix_rationale: meta.matrix_rationale } : {}),
        }
      : {}),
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
