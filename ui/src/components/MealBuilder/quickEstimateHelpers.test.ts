import { describe, expect, it } from 'vitest';
import {
  aggregateEstimateMetadata,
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
        sugar_g: 1.2,
        fat_g: 0.4,
        protein_g: 4.1,
        fiber_g: 0.6,
        caffeine_mg: 0,
        alcohol_grams: 0,
        source_tool: 'search_local_library',
      },
      {
        name: 'Grilled Chicken',
        portion_desc: '150g',
        carbs_g: 0,
        sugar_g: 5,
        fat_g: 5.4,
        protein_g: 46.5,
        fiber_g: -2,
        caffeine_mg: 40,
        alcohol_grams: 0,
        source_tool: 'search_usda',
      },
    ];
    const totals = computeEstimateTotals(components);
    expect(totals.carbs_g).toBeCloseTo(42.3, 5);
    expect(totals.sugar_g).toBeCloseTo(1.2, 5);
    expect(totals.fat_g).toBeCloseTo(5.8, 5);
    expect(totals.protein_g).toBeCloseTo(50.6, 5);
    expect(totals.fiber_g).toBeCloseTo(0.6, 5);
    expect(totals.caffeine_mg).toBeCloseTo(40, 5);
    expect(totals.alcohol_grams).toBeCloseTo(0, 5);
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
      totals: { carbs_g: 0, sugar_g: 0, fat_g: 0, protein_g: 0, fiber_g: 0 },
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
    const totals = { carbs_g: 46, sugar_g: 22, fat_g: 22, protein_g: 6, fiber_g: 2.4, caffeine_mg: 100, alcohol_grams: 0 };
    expect(normalizeEstimatePerUnit(totals, 2)).toEqual({
      carbs_g: 23,
      sugar_g: 11,
      fat_g: 11,
      protein_g: 3,
      fiber_g: 1.2,
      caffeine_mg: 50,
      alcohol_grams: 0,
    });
    expect(normalizeEstimatePerUnit(totals, 0)).toEqual(totals);
    expect(normalizeEstimatePerUnit(totals, Number.NaN)).toEqual(totals);
  });

  it('aggregates carb-weighted GI, physical form, and macro-weighted food matrix metadata', () => {
    const components: MealEstimateComponent[] = [
      {
        name: 'Oatmeal Raisin Cookie',
        portion_desc: '3 cookies',
        carbs_g: 72,
        sugar_g: 36,
        fat_g: 15,
        protein_g: 6,
        fiber_g: 3.6,
        gi_tier: 'fast',
        glycemic_index: 68,
        physical_form: 'solid',
        solid_lag_min: 14,
        matrix_coupling: 0.42,
        viscosity: 0.52,
        source_tool: 'search_usda',
      },
      {
        name: 'Coffee',
        portion_desc: '1 cup',
        carbs_g: 4,
        sugar_g: 4,
        fat_g: 0,
        protein_g: 0,
        fiber_g: 0,
        gi_tier: 'medium',
        glycemic_index: 55,
        physical_form: 'liquid',
        solid_lag_min: 0,
        matrix_coupling: 0.05,
        viscosity: 0.05,
        source_tool: 'search_local_library',
      },
    ];
    const meta = aggregateEstimateMetadata(components, {
      meal_name: 'Cookies + Coffee',
      components,
      totals: { carbs_g: 76, sugar_g: 40, fat_g: 15, protein_g: 6, fiber_g: 3.6 },
      matrix_source: 'llm_scan',
      matrix_rationale: 'Baked cookie matrix.',
      confidence: 'high',
      source_confidence: 'ai_estimate',
      model: 'google/gemini-3.8-flash',
      tool_calls_made: 2,
    });
    expect(meta.glycemic_index).toBe(67);
    expect(meta.gi_tier).toBe('fast');
    expect(meta.physical_form).toBe('solid');
    expect(meta.solid_lag_min).toBeCloseTo(13.4, 1);
    expect(meta.matrix_coupling).toBeCloseTo(0.4, 2);
    expect(meta.viscosity).toBeCloseTo(0.5, 2);
    expect(meta.matrix_source).toBe('llm_scan');
    expect(meta.matrix_rationale).toBe('Baked cookie matrix.');
  });

  it('builds a per-unit FoodUpsertPayload carrying sugar, GI, physical_form, and food matrix', () => {
    const payload = buildPerUnitFoodPayload(
      '  Chocolate Chip Cookie ',
      { carbs_g: 46, sugar_g: 24, fat_g: 22, protein_g: 6, fiber_g: 2, caffeine_mg: 20, alcohol_grams: 0 },
      2,
      ' cookie ',
      {
        gi_tier: 'fast',
        glycemic_index: 66,
        physical_form: 'solid',
        solid_lag_min: 14,
        matrix_coupling: 0.45,
        viscosity: 0.52,
        matrix_source: 'llm_name_only',
        matrix_rationale: 'Baked cookie matrix.',
      },
    );
    expect(payload).toMatchObject({
      name: 'Chocolate Chip Cookie',
      category: 'Quick Estimate',
      serving_desc: '1 cookie',
      serving_count: 1,
      serving_unit: 'cookie',
      carbs_g: 23,
      sugar_g: 12,
      fat_g: 11,
      protein_g: 3,
      fiber_g: 1,
      caffeine_mg: 10,
      gi_tier: 'fast',
      glycemic_index: 66,
      physical_form: 'solid',
      solid_lag_min: 14,
      matrix_coupling: 0.45,
      viscosity: 0.52,
      matrix_source: 'llm_name_only',
      matrix_rationale: 'Baked cookie matrix.',
      source: 'vlm_scan',
    });
  });
});
