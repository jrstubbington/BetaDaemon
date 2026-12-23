import { describe, expect, it } from 'vitest';
import { formatCgmCapBadge, splitPredictionOverflow } from './caseStudyCensoring';

describe('splitPredictionOverflow', () => {
  it('keeps curves strictly <= 400 in inRange with no overflow', () => {
    const res = splitPredictionOverflow([180, 320, 400, 380]);
    expect(res.hasOverflow).toBe(false);
    expect(res.inRange).toEqual([180, 320, 400, 380]);
    expect(res.overflow).toEqual([undefined, undefined, undefined, undefined]);
  });

  it('splits > 400 points into overflow and bridges adjacent boundary points', () => {
    const res = splitPredictionOverflow([350, 420, 510, 390, 280]);
    expect(res.hasOverflow).toBe(true);
    expect(res.inRange).toEqual([350, undefined, undefined, 390, 280]);
    expect(res.overflow).toEqual([350, 420, 510, 390, undefined]);
  });

  it('handles missing/zero points cleanly without bridging zeros', () => {
    const res = splitPredictionOverflow([0, 450, 0, 300]);
    expect(res.hasOverflow).toBe(true);
    expect(res.inRange).toEqual([undefined, undefined, undefined, 300]);
    expect(res.overflow).toEqual([undefined, 450, undefined, undefined]);
  });
});

describe('formatCgmCapBadge', () => {
  it('returns null when unclipped or omitted', () => {
    expect(formatCgmCapBadge(undefined, undefined)).toBeNull();
    expect(formatCgmCapBadge(0, false)).toBeNull();
  });

  it('formats clipped_pct and clipped_start combinations', () => {
    expect(formatCgmCapBadge(24.4, false)).toBe('CGM Cap 24%');
    expect(formatCgmCapBadge(0, true)).toBe('CGM Cap @T₀');
    expect(formatCgmCapBadge(42.6, true)).toBe('CGM Cap 43% · T₀');
  });
});
