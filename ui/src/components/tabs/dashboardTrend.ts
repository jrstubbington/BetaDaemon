import type { CurrentStateResponse } from '../../types';

/** Map an observed CGM rate of change (mg/dL/min) to dashboard trend state. */
export function trendFromObservedSlope(slopeMgDlMin: number): string {
  if (!Number.isFinite(slopeMgDlMin)) {
    return 'flat';
  }
  if (slopeMgDlMin > 2.0) return 'rising_fast';
  if (slopeMgDlMin > 0.5) return 'rising';
  if (slopeMgDlMin < -2.0) return 'falling_fast';
  if (slopeMgDlMin < -0.5) return 'falling';
  return 'flat';
}

/**
 * Resolve the live dashboard trend indicator.
 * When CGM is active and an observed CGM slope is available, prefer the observed
 * slope over forward-forecast delta so an active drop is never labeled Rising.
 */
export function resolveDashboardTrend(
  stateResp: Pick<CurrentStateResponse, 'cgm_active' | 'observed_slope_mg_dl_min' | 'trend'>,
): string | null {
  if (stateResp.cgm_active && typeof stateResp.observed_slope_mg_dl_min === 'number' && Number.isFinite(stateResp.observed_slope_mg_dl_min)) {
    return trendFromObservedSlope(stateResp.observed_slope_mg_dl_min);
  }
  if (stateResp.trend && stateResp.trend !== 'unknown') {
    return stateResp.trend;
  }
  return null;
}
