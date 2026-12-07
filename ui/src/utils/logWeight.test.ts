import { describe, it, expect } from 'vitest';
import { PROFILE_WEIGHT_KG, resolveLogWeight } from './logWeight';

describe('resolveLogWeight', () => {
  it('passes finite positive weights through at full precision', () => {
    expect(resolveLogWeight(81.87)).toBe(81.87);
    expect(resolveLogWeight(70.123456)).toBe(70.123456);
    expect(resolveLogWeight(0.1)).toBe(0.1);
  });

  it('falls back to the profile weight for non-positive values', () => {
    // The shared input handler coerces a cleared field to 0.
    expect(resolveLogWeight(0)).toBe(PROFILE_WEIGHT_KG);
    expect(resolveLogWeight(-5)).toBe(PROFILE_WEIGHT_KG);
  });

  it('falls back to the profile weight for non-finite values', () => {
    expect(resolveLogWeight(Number.NaN)).toBe(PROFILE_WEIGHT_KG);
    expect(resolveLogWeight(Number.POSITIVE_INFINITY)).toBe(PROFILE_WEIGHT_KG);
    expect(resolveLogWeight(Number.NEGATIVE_INFINITY)).toBe(PROFILE_WEIGHT_KG);
  });

  it('keeps the profile default positive so it can round-trip through itself', () => {
    expect(PROFILE_WEIGHT_KG).toBeGreaterThan(0);
    expect(resolveLogWeight(PROFILE_WEIGHT_KG)).toBe(PROFILE_WEIGHT_KG);
  });
});
