import type { CurrentStateResponse, NextCheck } from '../../types';

export const CGM_ACTIVE_FRESHNESS_MIN = 20;

export type NextCheckBannerPresentation =
  | {
      kind: 'cgm_active';
      title: string;
      detail: string;
    }
  | {
      kind: 'next_check';
      countdown: string;
      clockTime: string | null;
      urgency: NextCheck['urgency'];
      reason: string;
      showIOB: boolean;
      iob: number;
    };

/**
 * Reports whether the dashboard should suppress the manual fingerstick
 * `Next Check` countdown in favor of a passive `CGM Active` status pill.
 */
export function isCGMActiveForNextCheck(
  state: CurrentStateResponse | null | undefined,
): boolean {
  if (!state) {
    return false;
  }
  if (state.cgm_active !== undefined) {
    return state.cgm_active;
  }
  if (state.next_check?.trigger_kind === 'cgm_active') {
    return true;
  }
  return (
    state.mode === 'cgm' &&
    state.minutes_since_last_bg < CGM_ACTIVE_FRESHNESS_MIN &&
    state.last_bg_source !== 'fingerstick' &&
    state.last_bg_source !== 'fingerstick_hi'
  );
}

/**
 * Resolves the `Next Check` banner below the hero BG card: a passive
 * `CGM Active` status pill when a valid CGM reading is fresh (< 20 min), or
 * the existing manual VOI check-in banner when CGM is stale or absent.
 */
export function presentNextCheckBanner(
  state: CurrentStateResponse | null | undefined,
): NextCheckBannerPresentation | null {
  if (!state) {
    return null;
  }
  if (isCGMActiveForNextCheck(state)) {
    const rawAge = state.minutes_since_last_cgm ?? state.minutes_since_last_bg;
    const ageMin = Number.isFinite(rawAge) ? Math.max(0, rawAge) : 0;
    const ageText = ageMin < 1 ? 'just now' : `${Math.round(ageMin)} min ago`;
    return {
      kind: 'cgm_active',
      title: 'CGM Active',
      detail: `Live sensor · ${ageText}`,
    };
  }

  const nc = state.next_check;
  if (!nc) {
    return null;
  }

  const countdown =
    nc.minutes_from_now === 0
      ? 'Check now'
      : nc.minutes_from_now < 60
        ? `in ${nc.minutes_from_now} min`
        : `in ${Math.floor(nc.minutes_from_now / 60)}h ${nc.minutes_from_now % 60}m`;

  let clockTime: string | null = null;
  if (nc.suggested_time) {
    const parsed = new Date(nc.suggested_time);
    if (!Number.isNaN(parsed.getTime())) {
      clockTime = parsed.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    }
  }

  return {
    kind: 'next_check',
    countdown,
    clockTime,
    urgency: nc.urgency,
    reason: nc.reason,
    showIOB: nc.urgency === 'high' && Boolean(state.needs_fingerstick) && state.iob > 0,
    iob: state.iob,
  };
}
