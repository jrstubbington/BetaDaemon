import { describe, expect, it } from 'vitest';
import {
  DEFAULT_SENSOR_LIFE_HOURS,
  presentSensorWear,
  resolveSensorLifeHours,
  sensorTrackingEnabled,
} from './sensorWearPresentation';

describe('sensorWearPresentation', () => {
  it('reproduces legacy 240h thresholds when sensor life is unset or zero', () => {
    expect(resolveSensorLifeHours(undefined)).toBe(DEFAULT_SENSOR_LIFE_HOURS);
    expect(resolveSensorLifeHours(0)).toBe(240);
    expect(resolveSensorLifeHours(-10)).toBe(240);

    expect(presentSensorWear(null, 0)).toEqual({ tone: '', label: '—' });
    expect(presentSensorWear(168, 0)).toEqual({ tone: '', label: '7.0d' });
    expect(presentSensorWear(169, 0)).toEqual({ tone: 'warn', label: '7.0d' });
    expect(presentSensorWear(240, 0)).toEqual({ tone: 'warn', label: '10.0d' });
    expect(presentSensorWear(241, 0)).toEqual({ tone: 'crit', label: '10.0d' });
    expect(presentSensorWear(360, 0)).toEqual({ tone: 'crit', label: '15.0d' });
    expect(presentSensorWear(361, 0)).toEqual({ tone: 'warn', label: 'No CGM' });
  });

  it('uses 252h thresholds for Dexcom G7 10-day sensors', () => {
    expect(presentSensorWear(180, 252)).toEqual({ tone: '', label: '7.5d' });
    expect(presentSensorWear(181, 252)).toEqual({ tone: 'warn', label: '7.5d' });
    expect(presentSensorWear(252, 252)).toEqual({ tone: 'warn', label: '10.5d' });
    expect(presentSensorWear(253, 252)).toEqual({ tone: 'crit', label: '10.5d' });
    expect(presentSensorWear(378, 252)).toEqual({ tone: 'crit', label: '15.8d' });
    expect(presentSensorWear(379, 252)).toEqual({ tone: 'warn', label: 'No CGM' });
  });

  it('treats 12.1d as healthy and respects 15.5d wear + grace on Dexcom G7 15-day sensors', () => {
    expect(presentSensorWear(290.4, 372)).toEqual({ tone: '', label: '12.1d' });
    expect(presentSensorWear(300, 372)).toEqual({ tone: '', label: '12.5d' });
    expect(presentSensorWear(312, 372)).toEqual({ tone: 'warn', label: '13.0d' });
    expect(presentSensorWear(364.8, 372)).toEqual({ tone: 'warn', label: '15.2d' });
    expect(presentSensorWear(374.4, 372)).toEqual({ tone: 'crit', label: '15.6d' });
    expect(presentSensorWear(558, 372)).toEqual({ tone: 'crit', label: '23.3d' });
    expect(presentSensorWear(576, 372)).toEqual({ tone: 'warn', label: 'No CGM' });
  });

  it('handles Libre (336h) and Guardian (168h) lifetimes', () => {
    expect(presentSensorWear(264, 336)).toEqual({ tone: '', label: '11.0d' });
    expect(presentSensorWear(300, 336)).toEqual({ tone: 'warn', label: '12.5d' });
    expect(presentSensorWear(340, 336)).toEqual({ tone: 'crit', label: '14.2d' });

    expect(presentSensorWear(96, 168)).toEqual({ tone: '', label: '4.0d' });
    expect(presentSensorWear(120, 168)).toEqual({ tone: 'warn', label: '5.0d' });
    expect(presentSensorWear(170, 168)).toEqual({ tone: 'crit', label: '7.1d' });
  });

  it('disables sensor tracking only for fingerstick-only (bgm) sensors', () => {
    expect(sensorTrackingEnabled(null)).toBe(true);
    expect(sensorTrackingEnabled(undefined)).toBe(true);
    expect(
      sensorTrackingEnabled({ kind: 'cgm', provider: 'dexcom', cadence_min: 5, life_hours: 372, warmup_min: 30, tau_min: 6 }),
    ).toBe(true);
    expect(
      sensorTrackingEnabled({ kind: 'bgm', provider: '', cadence_min: 0, life_hours: 0, warmup_min: 0, tau_min: 0 }),
    ).toBe(false);
  });
});
