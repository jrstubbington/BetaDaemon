import { describe, expect, it } from 'vitest';
import type { DeviceHistoryItem } from '../types';
import {
  FORMULATION_OPTIONS,
  PUMP_OPTIONS,
  SENSOR_OPTIONS,
  actionCurvePoints,
  buildDeviceTimeline,
  effectiveFromToIso,
  isDexcomG7Sensor,
  sensorLabel,
  toFormulationId,
  toPumpPresetId,
  toSensorPresetId,
} from './devicesCatalog';

const item = (over: Partial<DeviceHistoryItem>): DeviceHistoryItem => ({
  id: 1,
  effective_from: '',
  pump_preset: 'omnipod-5',
  modality: 'patch_pump',
  formulation: 'fiasp',
  sensor_preset_id: 'libre_2',
  is_seed: false,
  active: false,
  ...over,
});

describe('devices catalog', () => {
  it('offers every required pump, formulation and sensor', () => {
    expect(PUMP_OPTIONS.map((o) => o.id)).toEqual(['omnipod-5', 'tandem-t-slim', 'mdi', 'default']);
    expect(FORMULATION_OPTIONS.map((o) => o.id)).toEqual(['fiasp', 'novolog', 'humalog']);
    expect(SENSOR_OPTIONS.map((o) => o.id)).toEqual([
      'dexcom_g6', 'dexcom_g7', 'dexcom_g7_15d', 'libre_2', 'libre_3', 'medtronic_guardian', 'none',
    ]);
  });

  it('narrows unknown server ids to safe defaults', () => {
    expect(toPumpPresetId('custom-thing')).toBe('default');
    expect(toFormulationId(undefined)).toBe('fiasp');
    expect(toSensorPresetId('')).toBe('');
    expect(toSensorPresetId('bogus')).toBe('');
    expect(toSensorPresetId('libre_3')).toBe('libre_3');
    expect(toSensorPresetId('dexcom_g7_15d')).toBe('dexcom_g7_15d');
    expect(isDexcomG7Sensor('dexcom_g7')).toBe(true);
    expect(isDexcomG7Sensor('dexcom_g7_15d')).toBe(true);
    expect(isDexcomG7Sensor('dexcom_g6')).toBe(false);
    expect(sensorLabel('dexcom_g7_15d')).toBe('Dexcom G7 (15-day)');
  });

  it('converts Effective From: empty = Now (undefined), local value = ISO UTC', () => {
    expect(effectiveFromToIso('')).toBeUndefined();
    expect(effectiveFromToIso('not a date')).toBeUndefined();
    const iso = effectiveFromToIso('2026-06-01T08:00');
    expect(iso).toBe(new Date('2026-06-01T08:00').toISOString());
  });

  it('action curve peaks at the formulation peak time', () => {
    const pts = actionCurvePoints(60, 300, 300);
    const best = pts.reduce((a, b) => (b[1] > a[1] ? b : a));
    expect(best[0] * 300).toBeCloseTo(60, 0);
    expect(best[1]).toBeCloseTo(1, 2);
  });
});

describe('buildDeviceTimeline', () => {
  const items: DeviceHistoryItem[] = [
    item({ id: 1, is_seed: true, effective_from: '1970-01-01T00:00:00Z' }),
    item({ id: 2, effective_from: '2026-06-01T08:00:00Z', pump_preset: 'tandem-t-slim', formulation: 'novolog', sensor_preset_id: 'dexcom_g7', notes: 'switch' }),
    item({ id: 3, effective_from: '2026-06-10T08:00:00Z', pump_preset: 'tandem-t-slim', formulation: 'novolog', sensor_preset_id: 'libre_3', active: true }),
  ];

  it('is newest-first and labels what changed versus the previous entry', () => {
    const v = buildDeviceTimeline(items, new Date('2026-07-01T00:00:00Z'));
    expect(v.map((e) => e.id)).toEqual([3, 2, 1]);
    expect(v[0].changes).toEqual(['Sensor']);
    expect(v[1].changes).toEqual(['Pump', 'Insulin', 'Sensor']);
    expect(v[2].changes).toEqual([]);
    expect(v[2].when).toBe('Initial configuration');
    expect(v[1].pump).toBe('Tandem t:slim X2');
    expect(v[0].active).toBe(true);
  });

  it('flags future-dated switches as scheduled', () => {
    const v = buildDeviceTimeline(items, new Date('2026-06-05T00:00:00Z'));
    expect(v[0].isFuture).toBe(true);
    expect(v[1].isFuture).toBe(false);
  });
});
