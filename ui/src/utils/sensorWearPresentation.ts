// Pure presentation helpers for the Dashboard CGM sensor wear status chip.
// Derives warning/overdue/stale thresholds from the active sensor's wear life
// (pkg/glucose.SensorMetadata.LifeHours), keeping the legacy 10-day (240 h)
// thresholds exact when unset.
import type { DeviceSensorMeta } from '../types';

export const DEFAULT_SENSOR_LIFE_HOURS = 240;
export const SENSOR_WARN_LEAD_HOURS = 72;
export const SENSOR_STALE_MULTIPLIER = 1.5;

/** Whether CGM sensor-wear tracking applies (fingerstick-only / BGM: false). */
export function sensorTrackingEnabled(sensor?: DeviceSensorMeta | null): boolean {
  return sensor?.kind !== 'bgm';
}

/** Resolve active sensor life in hours, falling back to legacy 240 h (10 d). */
export function resolveSensorLifeHours(lifeHours?: number): number {
  return typeof lifeHours === 'number' && Number.isFinite(lifeHours) && lifeHours > 0
    ? lifeHours
    : DEFAULT_SENSOR_LIFE_HOURS;
}

/** Format sensor wear age and status tone against the active sensor lifetime. */
export function presentSensorWear(
  sensorAgeHours: number | null,
  sensorLifeHours?: number,
): { tone: '' | 'warn' | 'crit'; label: string } {
  if (sensorAgeHours === null || !Number.isFinite(sensorAgeHours)) {
    return { tone: '', label: '—' };
  }
  const life = resolveSensorLifeHours(sensorLifeHours);
  const warnAt = Math.max(0, life - SENSOR_WARN_LEAD_HOURS);
  const staleAt = life * SENSOR_STALE_MULTIPLIER;

  if (sensorAgeHours > staleAt) {
    return { tone: 'warn', label: 'No CGM' };
  }
  const label = `${(sensorAgeHours / 24).toFixed(1)}d`;
  if (sensorAgeHours > life) {
    return { tone: 'crit', label };
  }
  if (sensorAgeHours > warnAt) {
    return { tone: 'warn', label };
  }
  return { tone: '', label };
}
