import { describe, expect, it } from 'vitest';
import { resolveDashboardTrend, trendFromObservedSlope } from './dashboardTrend';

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
});
