import { describe, expect, it } from 'vitest';
import {
  buildMealNameFromEstimate,
  buildPerUnitFoodPayload,
  computeEstimateTotals,
  formatEstimateMacro,
  normalizeEstimatePerUnit,
  sourceToolLabel,
} from './quickEstimateHelpers';
import type { MealEstimateComponent, MealEstimateResponse } from '../../types';

describe('quickEstimateHelpers', () => {
  it('computes totals across components and guards negative/NaN values', () => {
    const components: MealEstimateComponent[] = [
      {
        name: 'Jasmine Rice',
        portion_desc: '150g',
        carbs_g: 42.3,
        fat_g: 0.4,
        protein_g: 4.1,
        fiber_g: 0.6,
        source_tool: 'search_local_library',
      },
      {
        name: 'Grilled Chicken',
        portion_desc: '150g',
        carbs_g: 0,
        fat_g: 5.4,
        protein_g: 46.5,
        fiber_g: -2,
        source_tool: 'search_usda',
      },
    ];
    const totals = computeEstimateTotals(components);
    expect(totals.carbs_g).toBeCloseTo(42.3, 5);
    expect(totals.fat_g).toBeCloseTo(5.8, 5);
    expect(totals.protein_g).toBeCloseTo(50.6, 5);
    expect(totals.fiber_g).toBeCloseTo(0.6, 5);
  });

  it('formats macro numbers cleanly to 1 decimal place', () => {
    expect(formatEstimateMacro(42)).toBe('42');
    expect(formatEstimateMacro(42.34)).toBe('42.3');
    expect(formatEstimateMacro(42.36)).toBe('42.4');
    expect(formatEstimateMacro(-5)).toBe('0');
  });

  it('maps source tool names to compact pills', () => {
    expect(sourceToolLabel('search_local_library')).toBe('Library');
    expect(sourceToolLabel('search_usda')).toBe('USDA');
    expect(sourceToolLabel('search_open_food_facts')).toBe('OFF');
    expect(sourceToolLabel('other')).toBe('AI');
  });

  it('builds meal name from estimate, falling back to components or user text', () => {
    const base: MealEstimateResponse = {
      meal_name: 'Chicken Bowl',
      components: [],
      totals: { carbs_g: 0, fat_g: 0, protein_g: 0, fiber_g: 0 },
      confidence: 'high',
      source_confidence: 'ai_estimate',
      model: 'google/gemini-3.8-flash',
      tool_calls_made: 2,
    };
    expect(buildMealNameFromEstimate(base, [], 'fallback')).toBe('Chicken Bowl');
    expect(
      buildMealNameFromEstimate(
        { ...base, meal_name: '   ' },
        [
          {
            name: 'Rice',
            portion_desc: '1 cup',
            carbs_g: 45,
            fat_g: 0,
            protein_g: 4,
            fiber_g: 1,
            source_tool: 'search_usda',
          },
          {
            name: 'Salmon',
            portion_desc: '150g',
            carbs_g: 0,
            fat_g: 14,
            protein_g: 32,
            fiber_g: 0,
            source_tool: 'search_usda',
          },
        ],
        'fallback',
      ),
    ).toBe('Rice + Salmon');
    expect(buildMealNameFromEstimate({ ...base, meal_name: '' }, [], 'tacos')).toBe('tacos');
  });

  it('normalizes macros per unit and falls back to divisor=1 for invalid counts', () => {
    const totals = { carbs_g: 46, fat_g: 22, protein_g: 6, fiber_g: 2.4 };
    expect(normalizeEstimatePerUnit(totals, 2)).toEqual({
      carbs_g: 23,
      fat_g: 11,
      protein_g: 3,
      fiber_g: 1.2,
    });
    expect(normalizeEstimatePerUnit(totals, 0)).toEqual(totals);
    expect(normalizeEstimatePerUnit(totals, Number.NaN)).toEqual(totals);
  });

  it('builds a per-unit FoodUpsertPayload from normalized totals', () => {
    const payload = buildPerUnitFoodPayload(
      '  Chocolate Chip Cookie ',
      { carbs_g: 46, fat_g: 22, protein_g: 6, fiber_g: 2 },
      2,
      ' cookie ',
    );
    expect(payload).toMatchObject({
      name: 'Chocolate Chip Cookie',
      category: 'Quick Estimate',
      serving_desc: '1 cookie',
      serving_count: 1,
      serving_unit: 'cookie',
      carbs_g: 23,
      fat_g: 11,
      protein_g: 3,
      sugar_g: 0,
      fiber_g: 1,
      gi_tier: 'medium',
      glycemic_index: 55,
      source: 'vlm_scan',
    });
  });
});
