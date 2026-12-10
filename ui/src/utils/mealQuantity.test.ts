import { describe, expect, it } from 'vitest';
import type { FoodItem, MealBuilderRow } from '../types';
import { giTierToIndex } from '../components/FoodLibrary/giTiers';
import {
  convertQuantityForUnitSwitch,
  createMealBuilderRow,
  formatMultiplierHint,
  formatQuantityNumber,
  getMealUnitOptions,
  resolveMealComponents,
  resolveQuantityToMultiplier,
  resolveServingMultiplier,
  scaleMealComponents,
} from './mealQuantity';

/**
 * Acceptance fixture from the upgrade plan: one base serving of Dinner rolls
 * is 6 rolls, weighs 90 g, and has 30 g carb, 3 g fat, 6 g protein, 2 g
 * sugar, 1 g fiber, GI 55. Large is 1.5 base servings (135 g), Small 0.5 (45 g).
 */
function rollsFood(): FoodItem {
  return {
    id: 42,
    name: 'Dinner rolls',
    category: 'Bread',
    serving_desc: '6 rolls (90g)',
    carbs_g: 30,
    fat_g: 3,
    protein_g: 6,
    sugar_g: 2,
    fiber_g: 1,
    gi_tier: 'medium',
    glycemic_index: 55,
    serving_weight_g: 90,
    serving_count: 6,
    serving_unit: 'rolls',
    portions: [
      { id: 101, food_id: 42, label: 'Small', multiplier: 0.5, weight_g: 45, sort_order: 0 },
      { id: 102, food_id: 42, label: 'Large', multiplier: 1.5, weight_g: 135, sort_order: 1 },
    ],
  };
}

function row(foodId: number, quantity: string, unit: string): MealBuilderRow {
  return { id: `r-${foodId}-${quantity}-${unit}`, foodId, quantity, unit };
}

describe('getMealUnitOptions', () => {
  it('always offers servings and adds g/count/portions when available', () => {
    const options = getMealUnitOptions(rollsFood());
    expect(options.map((o) => o.key)).toEqual(['servings', 'g', 'count', 'portion:101', 'portion:102']);
    expect(options[1]).toEqual({ key: 'g', label: 'g', factor: 1 / 90 });
    expect(options[2]).toEqual({ key: 'count', label: 'rolls', factor: 1 / 6 });
    expect(options[3]).toEqual({ key: 'portion:101', label: 'Small', factor: 0.5 });
  });

  it('hides g when serving weight is missing or nonpositive', () => {
    const food = rollsFood();
    expect(getMealUnitOptions({ ...food, serving_weight_g: null }).map((o) => o.key))
      .toEqual(['servings', 'count', 'portion:101', 'portion:102']);
    expect(getMealUnitOptions({ ...food, serving_weight_g: 0 }).map((o) => o.key))
      .toEqual(['servings', 'count', 'portion:101', 'portion:102']);
  });

  it('hides the count unit without a positive count or a nonblank label', () => {
    const food = rollsFood();
    expect(getMealUnitOptions({ ...food, serving_count: null }).map((o) => o.key))
      .toEqual(['servings', 'g', 'portion:101', 'portion:102']);
    expect(getMealUnitOptions({ ...food, serving_unit: '  ' }).map((o) => o.key))
      .toEqual(['servings', 'g', 'portion:101', 'portion:102']);
  });

  it('tolerates older-server foods with no new fields', () => {
    const options = getMealUnitOptions({ serving_weight_g: 40 });
    expect(options.map((o) => o.key)).toEqual(['servings', 'g']);
  });

  it('disambiguates labels colliding with built-in keys', () => {
    const food = rollsFood();
    food.serving_unit = 'servings';
    food.portions = [{ id: 7, food_id: 42, label: 'g', multiplier: 2, weight_g: null, sort_order: 0 }];
    const options = getMealUnitOptions(food);
    expect(options.find((o) => o.key === 'count')?.label).toBe('servings — count');
    expect(options.find((o) => o.key === 'portion:7')?.label).toBe('g — named portion');
  });

  it('skips portions with invalid multipliers', () => {
    const food = rollsFood();
    food.portions = [
      { id: 1, food_id: 42, label: 'Bad', multiplier: 0, weight_g: null, sort_order: 0 },
      { id: 2, food_id: 42, label: 'Good', multiplier: 2, weight_g: null, sort_order: 1 },
    ];
    expect(getMealUnitOptions(food).map((o) => o.key)).toEqual(['servings', 'g', 'count', 'portion:2']);
  });
});

describe('resolveQuantityToMultiplier — unit→multiplier rules', () => {
  it('servings: multiplier equals the entered expression result', () => {
    expect(resolveServingMultiplier(rollsFood(), '2', 'servings')).toBe(2);
    expect(resolveServingMultiplier(rollsFood(), '1/2', 'servings')).toBe(0.5);
    expect(resolveServingMultiplier(rollsFood(), '16/6', 'servings')).toBeCloseTo(2.6666666666666665, 12);
  });

  it('g: divides grams by the base serving weight', () => {
    expect(resolveServingMultiplier(rollsFood(), '90', 'g')).toBe(1);
    expect(resolveServingMultiplier(rollsFood(), '45', 'g')).toBe(0.5);
    expect(resolveServingMultiplier(rollsFood(), '90 + 45', 'g')).toBe(1.5);
  });

  it('count unit: divides the entered count by the serving count', () => {
    expect(resolveServingMultiplier(rollsFood(), '6', 'count')).toBe(1);
    expect(resolveServingMultiplier(rollsFood(), '16', 'count')).toBeCloseTo(16 / 6, 12);
    expect(resolveServingMultiplier(rollsFood(), '(10+6)/2', 'count')).toBeCloseTo(8 / 6, 12);
  });

  it('named portion: multiplies by the saved portion multiplier', () => {
    expect(resolveServingMultiplier(rollsFood(), '2', 'portion:102')).toBe(3);
    expect(resolveServingMultiplier(rollsFood(), '1', 'portion:101')).toBe(0.5);
  });

  it('named portion: an empty quantity defaults to 1', () => {
    expect(resolveServingMultiplier(rollsFood(), '', 'portion:102')).toBe(1.5);
  });

  it('returns null for invalid expressions and unavailable units', () => {
    expect(resolveServingMultiplier(rollsFood(), '1/0', 'servings')).toBeNull();
    expect(resolveServingMultiplier(rollsFood(), 'abc', 'servings')).toBeNull();
    expect(resolveServingMultiplier(rollsFood(), '', 'servings')).toBeNull();
    expect(resolveServingMultiplier(rollsFood(), '1', 'portion:999')).toBeNull();
    // 1 g is 1/90 of a base serving, not one serving.
    expect(resolveServingMultiplier(rollsFood(), '1', 'g')).toBeCloseTo(1 / 90, 12);
    expect(resolveServingMultiplier({ ...rollsFood(), serving_weight_g: null }, '1', 'g')).toBeNull();
  });

  it('produces a concise display string', () => {
    expect(resolveQuantityToMultiplier(rollsFood(), '16', 'count')?.display).toBe('16 rolls');
    expect(resolveQuantityToMultiplier(rollsFood(), '1', 'portion:102')?.display).toBe('1 Large');
    expect(resolveQuantityToMultiplier(rollsFood(), '90', 'g')?.display).toBe('90 g');
    expect(resolveQuantityToMultiplier(rollsFood(), '1.5', 'servings')?.display).toBe('1.5 servings');
    expect(resolveQuantityToMultiplier(rollsFood(), '1', 'servings')?.display).toBe('1 serving');
  });
});

describe('scaleMealComponents — acceptance examples', () => {
  const food = rollsFood();
  const foods = [food];

  it('1/2 servings → 15 g carbohydrate', () => {
    const t = scaleMealComponents(resolveMealComponents([row(42, '1/2', 'servings')], foods).components, foods);
    expect(t.carbs_g).toBeCloseTo(15, 10);
  });

  it('16 rolls → 16/6 unrounded multiplier and 80 g carbohydrate', () => {
    const resolution = resolveMealComponents([row(42, '16', 'count')], foods);
    expect(resolution.valid).toBe(true);
    if (!resolution.valid) return;
    expect(resolution.components[0].servings).toBeCloseTo(16 / 6, 12);
    expect(resolution.components[0].displayQuantity).toBe('16 rolls');
    const t = scaleMealComponents(resolution.components, foods);
    expect(t.carbs_g).toBeCloseTo(80, 10);
    // Full precision is kept behind the rounded hint.
    expect(t.sugar_g).toBeCloseTo((2 * 16) / 6, 12);
    expect(t.fiber_g).toBeCloseTo(16 / 6, 12);
    expect(t.fat_g).toBeCloseTo(8, 10);
    expect(t.protein_g).toBeCloseTo(16, 10);
  });

  it('90 + 45 g → 1.5 multiplier and 45 g carbohydrate', () => {
    const t = scaleMealComponents(resolveMealComponents([row(42, '90 + 45', 'g')], foods).components, foods);
    expect(t.carbs_g).toBeCloseTo(45, 10);
  });

  it('2 × Large (1.5 base servings) → 90 g carbohydrate', () => {
    const t = scaleMealComponents(resolveMealComponents([row(42, '2', 'portion:102')], foods).components, foods);
    expect(t.carbs_g).toBeCloseTo(90, 10);
  });

  it('(10 + 6) / 2 rolls → 8/6 unrounded multiplier and 40 g carbohydrate', () => {
    const t = scaleMealComponents(resolveMealComponents([row(42, '(10+6)/2', 'count')], foods).components, foods);
    expect(t.carbs_g).toBeCloseTo(40, 10);
  });

  it('scales all five macros and computes the carb-weighted GI', () => {
    const t = scaleMealComponents(resolveMealComponents([row(42, '1', 'servings')], foods).components, foods);
    expect(t).toMatchObject({ carbs_g: 30, fat_g: 3, protein_g: 6, sugar_g: 2, fiber_g: 1, effectiveGI: 55 });
  });

  it('excludes zero-carb foods from the weighted GI but keeps their macros', () => {
    const egg: FoodItem = {
      ...food, id: 43, name: 'Eggs', carbs_g: 0, fat_g: 10, protein_g: 12, sugar_g: 0, fiber_g: 0,
      glycemic_index: 0, gi_tier: '', portions: [], serving_count: null, serving_unit: null,
    };
    const all = [food, egg];
    const resolution = resolveMealComponents([row(42, '1', 'servings'), row(43, '2', 'servings')], all);
    const t = scaleMealComponents(resolution.components, all);
    expect(t.carbs_g).toBe(30);
    expect(t.fat_g).toBeCloseTo(3 + 20, 10);
    expect(t.protein_g).toBeCloseTo(6 + 24, 10);
    expect(t.carbsForGI).toBe(30);
    expect(t.effectiveGI).toBe(55);
  });

  it('falls back to the GI tier when the numeric GI is zero', () => {
    const tiered: FoodItem = { ...food, glycemic_index: 0, gi_tier: 'medium' };
    const t = scaleMealComponents([{ foodId: 42, servings: 1 }], [tiered]);
    expect(t.effectiveGI).toBe(giTierToIndex('medium'));
    expect(t.effectiveGI).toBeGreaterThan(0);
  });

  it('returns zeros for an empty component list (manual-only mode)', () => {
    expect(scaleMealComponents([], foods)).toEqual({
      carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0, caffeine_mg: 0, alcohol_grams: 0,
      giWeightedSum: 0, carbsForGI: 0, effectiveGI: 0,
    });
  });
});

describe('resolveMealComponents — validity gating', () => {
  const foods = [rollsFood()];

  it('marks a row invalid when the food is unknown', () => {
    const r = resolveMealComponents([row(999, '1', 'servings')], foods);
    expect(r.valid).toBe(false);
    if (r.valid) return;
    expect(r.components).toEqual([]);
    expect(Object.keys(r.errors)).toEqual([`r-999-1-servings`]);
  });

  it('marks a row invalid when the selected portion disappears', () => {
    const stale = resolveMealComponents([row(42, '2', 'portion:999')], foods);
    expect(stale.valid).toBe(false);
  });

  it('marks a row invalid for an invalid expression and never falls back', () => {
    const r = resolveMealComponents([row(42, '16/', 'count')], foods);
    expect(r.valid).toBe(false);
    if (r.valid) return;
    expect(r.components).toEqual([]);
    expect(r.errors[`r-42-16/-count`]).toBeTruthy();
  });

  it('supports duplicate food rows with independent units', () => {
    const r = resolveMealComponents(
      [row(42, '1', 'servings'), row(42, '16', 'count'), row(42, '2', 'portion:102')],
      foods,
    );
    expect(r.valid).toBe(true);
    if (!r.valid) return;
    expect(r.components.map((c) => c.servings)).toEqual([1, 16 / 6, 3]);
  });

  it('one invalid row invalidates the whole collection', () => {
    const r = resolveMealComponents([row(42, '1', 'servings'), row(42, 'oops', 'servings')], foods);
    expect(r.valid).toBe(false);
    if (r.valid) return;
    expect(r.components).toEqual([]);
    expect(Object.keys(r.errors)).toHaveLength(1);
  });
});

describe('unit switching preserves the physical amount', () => {
  const food = rollsFood();

  it('converts 1 serving → 90 g → 6 rolls with unchanged macros', () => {
    const toG = convertQuantityForUnitSwitch(food, '1', 'servings', 'g');
    expect(toG?.quantity).toBe('90');
    const toCount = convertQuantityForUnitSwitch(food, toG?.quantity ?? '', 'g', 'count');
    expect(toCount?.quantity).toBe('6');
    const m1 = resolveServingMultiplier(food, '1', 'servings');
    const m3 = resolveServingMultiplier(food, toCount?.quantity ?? '6', 'count');
    expect(m3).toBeCloseTo(m1 ?? -1, 12);
  });

  it('converts expressions only on an intentional switch', () => {
    const r = convertQuantityForUnitSwitch(food, '16/6', 'servings', 'g');
    // 2.6667 base servings × 90 g; floating-point safe within tolerance.
    expect(r?.quantity).toBeTruthy();
    expect(Number(r?.quantity)).toBeCloseTo(240, 10);
  });

  it('retains invalid text instead of inventing a value', () => {
    expect(convertQuantityForUnitSwitch(food, '16/', 'servings', 'g')).toBeNull();
  });

  it('returns null when the target unit is unavailable', () => {
    const noWeight = { ...food, serving_weight_g: null };
    expect(convertQuantityForUnitSwitch(noWeight, '1', 'servings', 'g')).toBeNull();
  });
});

describe('formatting helpers', () => {
  it('formatMultiplierHint rounds to two decimals for display only', () => {
    expect(formatMultiplierHint(16 / 6)).toBe('= 2.67x');
    expect(formatMultiplierHint(3)).toBe('= 3x');
    expect(formatMultiplierHint(0.5)).toBe('= 0.5x');
  });

  it('formatQuantityNumber emits plain decimals that round-trip', () => {
    expect(formatQuantityNumber(90)).toBe('90');
    expect(formatQuantityNumber(0.5)).toBe('0.5');
    expect(formatQuantityNumber(2.6666666666666665)).toBe('2.6666666666666665');
    // Exponent forms are expanded, never left scientific.
    expect(formatQuantityNumber(1e-7)).toBe('0.0000001');
    expect(formatQuantityNumber(1.5e3)).toBe('1500');
  });

  it('createMealBuilderRow initializes to one base serving', () => {
    const r = createMealBuilderRow(42);
    expect(r.foodId).toBe(42);
    expect(r.quantity).toBe('1');
    expect(r.unit).toBe('servings');
    expect(createMealBuilderRow(42).id).not.toBe(r.id);
  });

  it('scaleMealComponents scales caffeine_mg at full precision and defaults omitted caffeine to 0', () => {
    const espresso: FoodItem = {
      ...rollsFood(),
      id: 99,
      name: 'Espresso',
      carbs_g: 2,
      fat_g: 0,
      protein_g: 0,
      sugar_g: 0,
      fiber_g: 0,
      caffeine_mg: 130,
    };
    const t = scaleMealComponents(
      [
        { foodId: 99, servings: 1.5 },
        { foodId: 42, servings: 2 },
      ],
      [espresso, rollsFood()],
    );
    expect(t.caffeine_mg).toBeCloseTo(195, 10);
    expect(t.carbs_g).toBeCloseTo(63, 10);
    expect(t.alcohol_grams).toBe(0);
  });

  it('scaleMealComponents scales alcohol_grams at full precision and defaults omitted alcohol to 0', () => {
    const cocktail: FoodItem = {
      ...rollsFood(),
      id: 100,
      name: 'Old Fashioned',
      carbs_g: 10,
      fat_g: 0,
      protein_g: 0,
      sugar_g: 10,
      fiber_g: 0,
      alcohol_grams: 21,
    };
    const t = scaleMealComponents(
      [
        { foodId: 100, servings: 1.25 },
        { foodId: 42, servings: 1 },
      ],
      [cocktail, rollsFood()],
    );
    expect(t.alcohol_grams).toBeCloseTo(26.25, 10);
    expect(t.caffeine_mg).toBe(0);
  });
});
