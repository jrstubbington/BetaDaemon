import { describe, it, expect } from 'vitest';
import type { CurrentStateResponse } from '../../types';
import {
  isCGMActiveForNextCheck,
  presentNextCheckBanner,
} from './nextCheckPresentation';

function makeBaseState(
  overrides: Partial<CurrentStateResponse> = {},
): CurrentStateResponse {
  return {
    mode: 'cgm',
    last_bg: 145,
    last_bg_timestamp: '2026-12-16T13:54:00Z',
    last_bg_source: 'cgm',
    minutes_since_last_bg: 6,
    estimated_bg: 146,
    estimated_bg_low: 132,
    estimated_bg_high: 160,
    uncertainty_pm: 14,
    iob: 1.2,
    cob: 0,
    trend: 'flat',
    needs_fingerstick: false,
    fingerstick_reason: '',
    forecast: [],
    next_check: {
      minutes_from_now: 175,
      suggested_time: '2026-12-16T16:55:00Z',
      reason: 'Stable trajectory — coasting',
      urgency: 'low',
      trigger_kind: 'coasting',
    },
    ...overrides,
  };
}

describe('nextCheckPresentation', () => {
  it('renders passive CGM Active pill when cgm_active is true (< 20m)', () => {
    const state = makeBaseState({
      cgm_active: true,
      minutes_since_last_cgm: 6,
      next_check: {
        minutes_from_now: 0,
        suggested_time: '',
        reason: 'Continuous CGM active',
        urgency: 'low',
        trigger_kind: 'cgm_active',
      },
    });

    expect(isCGMActiveForNextCheck(state)).toBe(true);
    expect(presentNextCheckBanner(state)).toEqual({
      kind: 'cgm_active',
      title: 'CGM Active',
      detail: 'Live sensor · 6 min ago',
    });
  });

  it('falls back to mode/age gating when cgm_active field is omitted (< 20m)', () => {
    const state = makeBaseState({
      mode: 'cgm',
      minutes_since_last_bg: 0.4,
    });

    expect(isCGMActiveForNextCheck(state)).toBe(true);
    expect(presentNextCheckBanner(state)).toEqual({
      kind: 'cgm_active',
      title: 'CGM Active',
      detail: 'Live sensor · just now',
    });
  });

  it('falls back to Next Check countdown when CGM is >= 20m old', () => {
    const at20 = makeBaseState({
      mode: 'fingerstick',
      cgm_active: false,
      minutes_since_last_bg: 20,
      minutes_since_last_cgm: 20,
      next_check: {
        minutes_from_now: 160,
        suggested_time: '2026-12-16T16:40:00Z',
        reason: 'Stable trajectory — coasting',
        urgency: 'low',
        trigger_kind: 'coasting',
      },
    });
    const stale30 = makeBaseState({
      mode: 'fingerstick',
      cgm_active: false,
      minutes_since_last_bg: 30,
      minutes_since_last_cgm: 30,
      next_check: {
        minutes_from_now: 150,
        suggested_time: '2026-12-16T16:30:00Z',
        reason: 'Stable trajectory — coasting',
        urgency: 'low',
        trigger_kind: 'coasting',
      },
    });

    expect(isCGMActiveForNextCheck(at20)).toBe(false);
    const banner20 = presentNextCheckBanner(at20);
    expect(banner20?.kind).toBe('next_check');
    if (banner20?.kind === 'next_check') {
      expect(banner20.countdown).toBe('in 2h 40m');
      expect(banner20.reason).toBe('Stable trajectory — coasting');
    }

    expect(isCGMActiveForNextCheck(stale30)).toBe(false);
    const banner30 = presentNextCheckBanner(stale30);
    expect(banner30?.kind).toBe('next_check');
    if (banner30?.kind === 'next_check') {
      expect(banner30.countdown).toBe('in 2h 30m');
    }
  });

  it('preserves manual Next Check prompt when CGM is absent (fingerstick-only)', () => {
    const fsOnly = makeBaseState({
      mode: 'fingerstick',
      last_bg_source: 'fingerstick',
      cgm_active: false,
      minutes_since_last_bg: 5,
      needs_fingerstick: true,
      iob: 3.2,
      next_check: {
        minutes_from_now: 0,
        suggested_time: '2026-12-16T14:00:00Z',
        reason: 'Check now',
        urgency: 'high',
        trigger_kind: 'hypo_floor',
      },
    });

    expect(isCGMActiveForNextCheck(fsOnly)).toBe(false);
    const banner = presentNextCheckBanner(fsOnly);
    expect(banner?.kind).toBe('next_check');
    if (banner?.kind === 'next_check') {
      expect(banner.countdown).toBe('Check now');
      expect(banner.urgency).toBe('high');
      expect(banner.showIOB).toBe(true);
      expect(banner.iob).toBe(3.2);
    }
  });
});
