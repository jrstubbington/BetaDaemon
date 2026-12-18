import { describe, expect, it } from 'vitest';
import { formatObservedSlope, resolveDashboardTrend, trendFromObservedSlope } from './dashboardTrend';

describe('dashboardTrend', () => {
  it('maps observed CGM slopes using clinical thresholds', () => {
    expect(trendFromObservedSlope(2.4)).toBe('rising_fast');
    expect(trendFromObservedSlope(0.9)).toBe('rising');
    expect(trendFromObservedSlope(0.2)).toBe('flat');
    expect(trendFromObservedSlope(-0.5)).toBe('flat');
    expect(trendFromObservedSlope(-1.0)).toBe('falling');
    expect(trendFromObservedSlope(-2.8)).toBe('falling_fast');
  });

  it('prefers negative observed CGM slope over rising forecast trend when CGM is active', () => {
    expect(
      resolveDashboardTrend({
        cgm_active: true,
        observed_slope_mg_dl_min: -2.8,
        trend: 'rising_fast',
      }),
    ).toBe('falling_fast');

    expect(
      resolveDashboardTrend({
        cgm_active: true,
        observed_slope_mg_dl_min: -1.0,
        trend: 'rising',
      }),
    ).toBe('falling');
  });

  it('falls back to backend trend when CGM is inactive or slope is absent', () => {
    expect(
      resolveDashboardTrend({
        cgm_active: false,
        observed_slope_mg_dl_min: -2.8,
        trend: 'rising',
      }),
    ).toBe('rising');

    expect(
      resolveDashboardTrend({
        cgm_active: true,
        trend: 'falling',
      }),
    ).toBe('falling');

    expect(
      resolveDashboardTrend({
        cgm_active: false,
        trend: 'unknown',
      }),
    ).toBeNull();
  });

  it('formats finite observed slopes cleanly with 1 decimal and sign', () => {
    expect(formatObservedSlope(-1.84)).toBe('-1.8 mg/dL/min');
    expect(formatObservedSlope(0.42)).toBe('+0.4 mg/dL/min');
    expect(formatObservedSlope(0)).toBe('0.0 mg/dL/min');
    expect(formatObservedSlope(-0.04)).toBe('0.0 mg/dL/min');
    expect(formatObservedSlope(undefined)).toBeNull();
    expect(formatObservedSlope(Number.NaN)).toBeNull();
  });
});
