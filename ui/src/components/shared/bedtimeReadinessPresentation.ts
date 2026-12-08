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
