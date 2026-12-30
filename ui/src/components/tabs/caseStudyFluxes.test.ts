import { describe, expect, it } from 'vitest';
import { computeFluxYDomain, DEFAULT_FLUX_UNITS, formatFluxValue } from './caseStudyFluxes';

describe('caseStudyFluxes helpers', () => {
  it('formats finite flux values with units and optional sign', () => {
    expect(formatFluxValue(2.456)).toBe(`2.46 ${DEFAULT_FLUX_UNITS}`);
    expect(formatFluxValue(0.624, DEFAULT_FLUX_UNITS, true)).toBe(`+0.62 ${DEFAULT_FLUX_UNITS}`);
    expect(formatFluxValue(-0.241, DEFAULT_FLUX_UNITS, true)).toBe(`-0.24 ${DEFAULT_FLUX_UNITS}`);
    expect(formatFluxValue(-0.001, DEFAULT_FLUX_UNITS, true)).toBe(`0.00 ${DEFAULT_FLUX_UNITS}`);
    expect(formatFluxValue(12.34)).toBe(`12.3 ${DEFAULT_FLUX_UNITS}`);
  });

  it('renders em dash for null, undefined, or non-finite values', () => {
    expect(formatFluxValue(null)).toBe('—');
    expect(formatFluxValue(undefined)).toBe('—');
    expect(formatFluxValue(Number.NaN)).toBe('—');
    expect(formatFluxValue(Number.POSITIVE_INFINITY)).toBe('—');
  });

  it('keeps zero inside the Y domain for positive-only and negative net_egp series', () => {
    const posDomain = computeFluxYDomain([
      { flux_ra: 0.1, flux_disposal: 1.2, flux_net_egp: 0.5 },
      { flux_ra: 3.1, flux_disposal: 2.8, flux_net_egp: 0.2 },
    ]);
    expect(posDomain[0]).toBe(0);
    expect(posDomain[1]).toBeGreaterThan(3.1);

    const negDomain = computeFluxYDomain([
      { flux_ra: 4.0, flux_disposal: 3.2, flux_net_egp: -0.65 },
    ]);
    expect(negDomain[0]).toBeLessThan(-0.65);
    expect(negDomain[1]).toBeGreaterThan(4.0);
  });

  it('falls back cleanly for empty or missing flux series', () => {
    expect(computeFluxYDomain([])).toEqual([-0.5, 2.0]);
    expect(computeFluxYDomain([{}])).toEqual([-0.5, 2.0]);
  });
});
