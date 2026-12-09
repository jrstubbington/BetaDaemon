import { describe, expect, it } from 'vitest';
import type { LogbookEntry } from '../../api';
import {
  buildLogbookChartSeries,
  computeLogbookXTicks,
  computeLogbookYAxis,
  formatAccuracyPill,
  formatActualDosePlan,
  formatRecommendedPlan,
  resolveEffectiveStatus,
} from './logbookHelpers';

const baseEntry = (overrides: Partial<LogbookEntry> = {}): LogbookEntry => ({
  id: 1,
  created_at: '2026-12-08 18:36:00',
  model_name: 'Stubbington-Padova',
  starting_bg: 78.32038095349924,
  recommended_immediate: 0,
  recommended_delayed: 0,
  recommended_delay_min: 0,
  meal_carbs_g: 161,
  meal_fat_g: 71,
  meal_protein_g: 45,
  p_is: 1.01,
  p_ia: 1.0,
  p_abg: 1.0,
  ...overrides,
});

describe('formatRecommendedPlan', () => {
  it('renders structured immediate + extended wave + follow-up without collapsing', () => {
    const res = formatRecommendedPlan(
      baseEntry({
        recommended_immediate: 0,
        recommended_extended: 15.9,
        recommended_extended_duration_min: 105,
        recommended_extended_start_min: 20,
        recommended_followup: 5.0,
        recommended_followup_min: 225,
        recommended_delayed: 20.9,
        recommended_delay_min: 20,
      })
    );
    expect(res.totalU).toBe(20.9);
    expect(res.isMultiPart).toBe(true);
    expect(res.lines).toEqual([
      '0U upfront',
      '15.9U ext / 105m @ +20m',
      '5.0U @ +225m',
    ]);
  });

  it('supports legacy split entries with delayed units', () => {
    const res = formatRecommendedPlan(
      baseEntry({
        recommended_immediate: 7.8,
        recommended_delayed: 19.2,
        recommended_delay_min: 40,
      })
    );
    expect(res.totalU).toBe(27.0);
    expect(res.lines).toEqual(['7.8U now', '19.2U @ +40m']);
  });
});

describe('formatActualDosePlan', () => {
  it('auto-populates breakdown from matched boluses when no manual override exists', () => {
    const res = formatActualDosePlan(
      baseEntry({
        auto_actual_dose: 20.9,
        matched_boluses: [
          {
            id: 10,
            timestamp: '2026-12-08T19:10:00Z',
            offset_min: 34,
            units: 15.9,
            type: 'extended',
            duration_min: 120,
            is_future: false,
          },
          {
            id: 11,
            timestamp: '2026-12-08T22:35:00Z',
            offset_min: 239,
            units: 5.0,
            type: 'rapid',
            duration_min: 0,
            is_future: true,
          },
        ],
      })
    );
    expect(res.isManual).toBe(false);
    expect(res.totalU).toBe(20.9);
    expect(res.hasFuture).toBe(true);
    expect(res.lines).toEqual([
      '15.9U ext / 120m @ +34m',
      '5.0U rapid @ +239m (sched)',
    ]);
  });

  it('prefers manual actual_dose total while retaining matched bolus lines', () => {
    const res = formatActualDosePlan(
      baseEntry({
        actual_dose: 18.5,
        auto_actual_dose: 20.9,
        matched_boluses: [
          {
            id: 10,
            timestamp: '2026-12-08T19:10:00Z',
            offset_min: 34,
            units: 15.9,
            type: 'extended',
            duration_min: 120,
            is_future: false,
          },
        ],
      })
    );
    expect(res.isManual).toBe(true);
    expect(res.totalU).toBe(18.5);
    expect(res.lines).toEqual(['15.9U ext / 120m @ +34m']);
  });
});

describe('resolveEffectiveStatus & formatAccuracyPill', () => {
  it('lets manual user_action override auto_user_action', () => {
    expect(
      resolveEffectiveStatus(baseEntry({ auto_user_action: 'followed' }))
    ).toEqual({ status: 'followed', isAuto: true });

    expect(
      resolveEffectiveStatus(
        baseEntry({ auto_user_action: 'followed', user_action: 'deviated' })
      )
    ).toEqual({ status: 'deviated', isAuto: false });
  });

  it('formats accuracy pill without negative zero', () => {
    expect(
      formatAccuracyPill({ count: 3, fingerstick_count: 3, cgm_count: 0, mae: 14.2, bias: -6.1 })
    ).toBe('n=3 · MAE: 14 mg/dL · Bias: -6 mg/dL');

    expect(
      formatAccuracyPill({ count: 2, fingerstick_count: 2, cgm_count: 0, mae: 5.0, bias: -0.2 })
    ).toBe('n=2 · MAE: 5 mg/dL · Bias: 0 mg/dL');

    expect(formatAccuracyPill(null)).toBeNull();
  });
});

describe('chart axis and overlay builders', () => {
  it('rounds float bounds into clean integer Y-axis ticks', () => {
    const cfg = computeLogbookYAxis([78.32038095349924, 198.7123456]);
    expect(cfg.domain).toEqual([50, 250]);
    expect(cfg.ticks).toEqual([50, 100, 150, 200, 250]);
  });

  it('inserts off-grid fingersticks with interpolated prediction alongside CGM', () => {
    const series = buildLogbookChartSeries([100, 110, 120], [
      { min: 5, value: 112, source: 'cgm' },
      { min: 7, value: 118, source: 'fingerstick' },
      { min: 15, value: 130, source: 'fingerstick' },
    ]);

    const at5 = series.find((r) => r.time === 5);
    const at7 = series.find((r) => r.time === 7);
    expect(at5?.cgm).toBe(112);
    expect(at7?.fingerstick).toBe(118);
    expect(at7?.predicted).toBeCloseTo(114, 5);
    expect(series.find((r) => r.time === 15)).toBeUndefined();
  });

  it('generates clean X ticks for 600-minute horizons', () => {
    expect(computeLogbookXTicks(600)).toEqual([0, 120, 240, 360, 480, 600]);
  });
});
