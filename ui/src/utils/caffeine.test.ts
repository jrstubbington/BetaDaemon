import { describe, expect, it } from 'vitest';
import { inferCaffeineMg } from './caffeine';

describe('inferCaffeineMg', () => {
  it('returns standard mg estimates for common caffeinated drinks', () => {
    expect(inferCaffeineMg('Double Espresso')).toBe(130);
    expect(inferCaffeineMg('Morning Coffee')).toBe(130);
    expect(inferCaffeineMg('Iced Cold Brew')).toBe(130);
    expect(inferCaffeineMg('Single Espresso')).toBe(65);
    expect(inferCaffeineMg('Diet Coke 12oz')).toBe(46);
    expect(inferCaffeineMg('Coke Zero')).toBe(34);
    expect(inferCaffeineMg('Green Tea')).toBe(28);
  });

  it('respects decaf and caffeine-free modifiers', () => {
    expect(inferCaffeineMg('Decaf Espresso')).toBe(0);
    expect(inferCaffeineMg('Decaf Coffee')).toBe(0);
    expect(inferCaffeineMg('Caffeine-Free Diet Coke')).toBe(0);
    expect(inferCaffeineMg('Caffeine Free Soda')).toBe(0);
  });

  it('returns 0 for empty or non-caffeinated items', () => {
    expect(inferCaffeineMg('')).toBe(0);
    expect(inferCaffeineMg('Turkey Sandwich')).toBe(0);
    expect(inferCaffeineMg('Sparkling Water')).toBe(0);
  });
});
