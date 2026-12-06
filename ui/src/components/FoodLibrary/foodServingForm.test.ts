import { describe, expect, it } from 'vitest';
import type { FoodItem } from '../../types';
import {
  applyAutoMultipliers,
  buildServingCountPayload,
  buildServingUnitPayload,
  createPortionDraft,
  portionDraftsFromFood,
  serializePortionDrafts,
  validatePortionDrafts,
  validateServingCountDraft,
} from './foodServingForm';

function foodWithPortions(): FoodItem {
  return {
    id: 7,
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
      { id: 101, food_id: 7, label: 'Small', multiplier: 0.5, weight_g: 45, sort_order: 0 },
      { id: 102, food_id: 7, label: 'Large', multiplier: 1.5, weight_g: 135, sort_order: 1 },
    ],
  };
}

describe('portion drafts', () => {
  it('creates new rows in auto mode with empty fields', () => {
    const d = createPortionDraft();
    expect(d.multiplierMode).toBe('auto');
    expect(d.label).toBe('');
    expect(d.id).toBeUndefined();
    expect(createPortionDraft().key).not.toBe(d.key);
  });

  it('loads saved portions as manual-mode deep copies preserving IDs', () => {
    const food = foodWithPortions();
    const drafts = portionDraftsFromFood(food);
    expect(drafts.map((d) => d.id)).toEqual([101, 102]);
    expect(drafts.every((d) => d.multiplierMode === 'manual')).toBe(true);
    expect(drafts[0].multiplierText).toBe('0.5');
    expect(drafts[0].weightText).toBe('45');
    // Deep copy: mutating a draft never touches the supplied food object.
    drafts[0].label = 'Mutated';
    expect(food.portions?.[0].label).toBe('Small');
  });

  it('auto-fills auto-mode multipliers as portion weight ÷ base weight', () => {
    const drafts = [createPortionDraft()];
    drafts[0].weightText = '45';
    const next = applyAutoMultipliers(drafts, '90');
    expect(next[0].multiplierText).toBe('0.5');
  });

  it('supports expressions in weights and keeps full precision', () => {
    const drafts = [createPortionDraft()];
    drafts[0].weightText = '90/2 + 15'; // 60
    const next = applyAutoMultipliers(drafts, '80');
    expect(Number(next[0].multiplierText)).toBeCloseTo(0.75, 12);
  });

  it('never overwrites manual rows on weight changes', () => {
    const drafts = [createPortionDraft()];
    drafts[0].weightText = '45';
    drafts[0].multiplierText = '2';
    drafts[0].multiplierMode = 'manual';
    const next = applyAutoMultipliers(drafts, '90');
    expect(next[0].multiplierText).toBe('2');
  });

  it('clears a stale auto ratio when a denominator disappears', () => {
    const drafts = [createPortionDraft()];
    drafts[0].weightText = '45';
    const withRatio = applyAutoMultipliers(drafts, '90');
    expect(withRatio[0].multiplierText).toBe('0.5');
    const cleared = applyAutoMultipliers(withRatio, '');
    expect(cleared[0].multiplierText).toBe('');
  });

  it('validates labels, multipliers, weights, and duplicates', () => {
    const blank = createPortionDraft();
    expect(validatePortionDrafts([blank])).toMatch(/label/);
    const noMultiplier = createPortionDraft();
    noMultiplier.label = 'Large';
    expect(validatePortionDrafts([noMultiplier])).toMatch(/multiplier/);
    const badWeight = createPortionDraft();
    badWeight.label = 'Large';
    badWeight.weightText = 'abc';
    badWeight.multiplierText = '1.5';
    expect(validatePortionDrafts([badWeight])).toMatch(/weight/);
    const a = createPortionDraft();
    a.label = 'Large';
    a.multiplierText = '1.5';
    const b = createPortionDraft();
    b.label = 'LARGE';
    b.multiplierText = '1.5';
    expect(validatePortionDrafts([a, b])).toMatch(/Duplicate/i);
    expect(validatePortionDrafts([a])).toBeNull();
  });

  it('serializes drafts into a replacement document with visual sort order', () => {
    const food = foodWithPortions();
    const drafts = portionDraftsFromFood(food);
    drafts.reverse();
    const payload = serializePortionDrafts(drafts);
    expect(payload).toEqual([
      { id: 102, label: 'Large', multiplier: 1.5, weight_g: 135, sort_order: 0 },
      { id: 101, label: 'Small', multiplier: 0.5, weight_g: 45, sort_order: 1 },
    ]);
  });

  it('serializes an empty weight as null and omits new-row IDs', () => {
    const d = createPortionDraft();
    d.label = 'Mini';
    d.weightText = '';
    d.multiplierText = '1/4';
    expect(serializePortionDrafts([d])).toEqual([
      { label: 'Mini', multiplier: 0.25, weight_g: null, sort_order: 0 },
    ]);
  });
});

describe('serving metadata payload rules', () => {
  it('omits untouched scalars, clears emptied ones, and sends valid values', () => {
    expect(buildServingCountPayload('6', false)).toEqual({});
    expect(buildServingCountPayload('', true)).toEqual({ serving_count: null });
    expect(buildServingCountPayload('16/2', true)).toEqual({ serving_count: 8 });
    expect(buildServingUnitPayload('rolls', false)).toEqual({});
    expect(buildServingUnitPayload('', true)).toEqual({ serving_unit: null });
    expect(buildServingUnitPayload('  rolls ', true)).toEqual({ serving_unit: 'rolls' });
  });

  it('rejects invalid nonempty serving counts', () => {
    expect(validateServingCountDraft('6', true)).toBeNull();
    expect(validateServingCountDraft('', true)).toBeNull();
    expect(validateServingCountDraft('', false)).toBeNull();
    expect(validateServingCountDraft('abc', true)).toMatch(/positive number/);
    expect(validateServingCountDraft('0', true)).toMatch(/positive number/);
  });
});
