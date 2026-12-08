import type { BedtimeReadinessStatus } from '../../types';

export interface BedtimeReadinessPresentation {
  label: string;
  shortLabel: string;
  toneClass: 'tone-green' | 'tone-amber' | 'tone-red';
}

/** Maps a bedtime readiness tier to its display label and CSS tone class. */
export function presentBedtimeReadinessStatus(
  status: BedtimeReadinessStatus
): BedtimeReadinessPresentation {
  switch (status) {
    case 'green':
      return {
        label: 'Safe to Sleep',
        shortLabel: 'Safe',
        toneClass: 'tone-green',
      };
    case 'amber':
      return {
        label: 'Caution — Wait / Recheck',
        shortLabel: 'Caution',
        toneClass: 'tone-amber',
      };
    case 'red':
    default:
      return {
        label: 'Hold Off — High Overnight Risk',
        shortLabel: 'Hold Off',
        toneClass: 'tone-red',
      };
  }
}

export const BEDTIME_WINDOW_START_HOUR = 20;
export const BEDTIME_WINDOW_END_HOUR = 5;

/** Resolves the 24-hour local hour (0-23) for a timestamp in the optional IANA timeZone. */
export function getLocalHour(date: Date = new Date(), timeZone?: string): number {
  if (timeZone) {
    try {
      const hourStr = new Intl.DateTimeFormat('en-US', {
        hour: 'numeric',
        hourCycle: 'h23',
        timeZone,
      }).format(date);
      const parsed = Number.parseInt(hourStr, 10);
      if (Number.isFinite(parsed)) {
        return parsed === 24 ? 0 : parsed;
      }
    } catch {
      // Fall back to system local hour below on invalid timeZone strings.
    }
  }
  return date.getHours();
}

/**
 * Returns true during the evening/overnight window (20:00 inclusive through 05:00 exclusive)
 * so the Safe to Sleep card stays out of daytime dashboard clutter.
 */
export function isBedtimeReadinessWindow(date: Date = new Date(), timeZone?: string): boolean {
  const hour = getLocalHour(date, timeZone);
  return hour >= BEDTIME_WINDOW_START_HOUR || hour < BEDTIME_WINDOW_END_HOUR;
}

/** Formats an optional ISO timestamp to compact local clock time, or returns null when absent/invalid. */
export function formatBedtimeTimestamp(iso?: string, timeZone?: string): string | null {
  if (!iso) return null;
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return null;
  const dt = new Date(ms);
  try {
    return dt.toLocaleTimeString('en-US', {
      hour: 'numeric',
      minute: '2-digit',
      ...(timeZone ? { timeZone } : {}),
    });
  } catch {
    return dt.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  }
}
