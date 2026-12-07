import { describe, expect, it } from 'vitest';
import type { FoodSurpriseEntry } from '../../types';
import { formatSignedMgdl, surpriseColorFor, surpriseRowViewModel } from './surpriseLeaderboard';

const entry = (overrides: Partial<FoodSurpriseEntry> = {}): FoodSurpriseEntry => ({
  food_id: 42,
  food_name: 'Frozen Pizza',
  brand: 'Brand Co',
  sample_count: 12,
  observation_count: 45,
  mean_surprise_mgdl: 14.25,
  rmse_mgdl: 18.34,
  direction: 'harder',
  low_sample: false,
  nova_group: 4,
  nutriscore_grade: 'd',
  saturated_fat_g: 3.24,
  fat_g: 9.5,
  additives_count: 2,
  ...overrides,
});

describe('formatSignedMgdl', () => {
  it('prefixes positives and keeps negatives signed', () => {
    expect(formatSignedMgdl(14.25)).toBe('+14.3');
    expect(formatSignedMgdl(0)).toBe('0.0');
    expect(formatSignedMgdl(-2.04)).toBe('-2.0');
  });
});

describe('surpriseColorFor', () => {
  it('colors by surprise thresholds', () => {
    expect(surpriseColorFor(10)).toBe('#ef4444');
    expect(surpriseColorFor(9.9)).toBe('#10b981');
    expect(surpriseColorFor(-10)).toBe('#0ea5e9');
    expect(surpriseColorFor(-9.9)).toBe('#10b981');
  });
});

describe('surpriseRowViewModel', () => {
  it('formats a fully populated row', () => {
    const vm = surpriseRowViewModel(entry());

    expect(vm.foodId).toBe(42);
    expect(vm.foodName).toBe('Frozen Pizza');
    expect(vm.brand).toBe('Brand Co');
    expect(vm.logsLabel).toBe('12');
    expect(vm.lowSample).toBe(false);
    expect(vm.surpriseLabel).toBe('+14.3 mg/dL');
    expect(vm.surpriseColor).toBe('#ef4444');
    expect(vm.rmseLabel).toBe('RMSE 18.3 · 45 pts');
    expect(vm.satFatLabel).toBe('3.2g');
    expect(vm.novaPill?.short).toBe('NOVA 4');
    expect(vm.nutriscorePill?.short).toBe('NS D');
  });

  it('flags low samples and keeps unknown saturated fat as an em dash, not zero', () => {
    const vm = surpriseRowViewModel(
      entry({ low_sample: true, sample_count: 2, saturated_fat_g: null })
    );

    expect(vm.logsLabel).toBe('2 (low n)');
    expect(vm.lowSample).toBe(true);
    expect(vm.sampleCount).toBe(2);
    expect(vm.satFatLabel).toBe('—');
  });

  it('drops badges and brand when the row has none', () => {
    const vm = surpriseRowViewModel(
      entry({ brand: undefined, nova_group: null, nutriscore_grade: undefined })
    );

    expect(vm.brand).toBeUndefined();
    expect(vm.novaPill).toBeNull();
    expect(vm.nutriscorePill).toBeNull();
  });
});
