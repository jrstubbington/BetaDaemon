import { describe, expect, it } from 'vitest';
import type { OFFSanityIssue } from '../../types';
import { describeSanityIssue, sanityIssuesSummary } from './offSanity';

describe('describeSanityIssue', () => {
  it.each([
    ['barcode_not_found', 'Barcode not found in Open Food Facts or USDA FDC.'],
    ['missing_serving_size', 'Serving size is missing or invalid.'],
    ['sugars_exceed_carbs', 'Sugars exceed total carbohydrates.'],
    ['fiber_exceeds_carbs', 'Fiber exceeds total carbohydrates.'],
    ['saturated_fat_exceeds_fat', 'Saturated fat exceeds total fat.'],
    ['suspicious_zero_macros', 'Calories reported with zero carbs, protein, and fat.'],
    ['atwater_drift', 'Calories do not match the macronutrient totals (Atwater check).'],
  ])('maps %s to a human-readable description', (code, expected) => {
    expect(describeSanityIssue({ code, detail: 'raw server detail' })).toBe(expected);
  });

  it('falls back to the server detail for unknown codes', () => {
    expect(
      describeSanityIssue({ code: 'future_check', detail: 'Custom server explanation.' })
    ).toBe('Custom server explanation.');
  });

  it('falls back to the raw code when the detail is blank', () => {
    expect(describeSanityIssue({ code: 'future_check', detail: '   ' })).toBe('future_check');
  });
});

describe('sanityIssuesSummary', () => {
  it('joins multiple issue descriptions in order', () => {
    const issues: OFFSanityIssue[] = [
      { code: 'sugars_exceed_carbs', detail: 'sugars 14g > carbs 12g' },
      { code: 'missing_serving_size', detail: 'serving_size missing' },
    ];
    expect(sanityIssuesSummary(issues)).toBe(
      'Sugars exceed total carbohydrates. Serving size is missing or invalid.'
    );
  });

  it('returns an empty string when there are no issues', () => {
    expect(sanityIssuesSummary([])).toBe('');
  });
});
