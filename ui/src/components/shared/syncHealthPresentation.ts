import type { SyncStreamStatus } from '../../types';

/**
 * Pure presentation mapping for the Data Sync Health panel: backend sync
 * state -> label/tone/detail. Kept free of React/rendering so the distinct
 * basal telemetry states (disabled, attempted_failed, successful_empty,
 * successful_with_events) and the legacy scheduled-only case are testable
 * without mounting the App.
 */

/** Visual tone for a sync-health row; callers map tones to theme colors. */
export type SyncTone = 'ok' | 'warn' | 'crit' | 'muted';

export interface SyncStreamPresentation {
  /** Compact right-side label (replaces the raw age_label). */
  label: string;
  tone: SyncTone;
  /** Detail line under the stream name. */
  detail: string;
}

/** Exact backend wording for legacy scheduled-only basal coverage. */
export const SCHEDULED_ONLY_UNVERIFIED_LABEL = 'Scheduled only — delivery unverified';

/** Maps a tone to an existing theme color variable (no new colors introduced). */
export function syncToneColor(tone: SyncTone): string {
  switch (tone) {
    case 'ok':
      return 'var(--status-ok)';
    case 'warn':
      return 'var(--status-warn)';
    case 'crit':
      return 'var(--status-crit-text)';
    default:
      return 'var(--text-muted)';
  }
}

function presentByStatus(stream: SyncStreamStatus): SyncStreamPresentation {
  switch (stream.status) {
    case 'ok':
      return { label: stream.age_label, tone: 'ok', detail: stream.detail };
    case 'stale':
      return { label: stream.age_label, tone: 'warn', detail: stream.detail };
    case 'disconnected':
      return { label: stream.age_label, tone: 'muted', detail: stream.detail };
    default:
      return { label: stream.age_label || 'Never', tone: 'muted', detail: stream.detail };
  }
}

/**
 * Maps one sync stream to its presentation. Distinct states render
 * distinctly — they must never collapse into a shared "Never":
 *  - disabled: telemetry never attempted (feature off / fresh install);
 *  - attempted_failed: attempts recorded but no success (failing);
 *  - successful_empty: sync succeeded but stored no events;
 *  - successful_with_events: sync succeeded with stored coverage
 *    (schedule-derived; still never claims verified delivery);
 *  - scheduled_only: legacy programmed-schedule rows exist without any
 *    telemetry success -> the exact unverified-delivery wording;
 *  - observed: the collector's Glooko bolus feed-observation marker.
 */
export function presentSyncStream(stream: SyncStreamStatus): SyncStreamPresentation {
  // Legacy scheduled rows without telemetry success: exact wording, and
  // never a delivered-basal claim (delivery_verified is false by contract).
  // Defensive: also match older payloads that only set has_legacy_scheduled
  // with a raw disabled/attempted_failed state.
  const scheduledOnly =
    stream.has_legacy_scheduled === true &&
    stream.delivery_verified !== true &&
    (stream.state === 'scheduled_only' ||
      stream.state === 'disabled' ||
      stream.state === 'attempted_failed');
  if (scheduledOnly) {
    return {
      label: SCHEDULED_ONLY_UNVERIFIED_LABEL,
      tone: 'warn',
      detail: SCHEDULED_ONLY_UNVERIFIED_LABEL,
    };
  }

  switch (stream.state) {
    case 'disabled':
      return { label: 'Never attempted', tone: 'muted', detail: stream.detail };
    case 'attempted_failed':
      return { label: 'Sync failing', tone: 'crit', detail: stream.detail };
    case 'successful_empty':
      return { label: 'No events', tone: 'warn', detail: stream.detail };
    case 'successful_with_events':
      return {
        label: stream.age_label !== 'Never' ? stream.age_label : 'Synced',
        tone: stream.status === 'ok' ? 'ok' : 'warn',
        detail: stream.detail,
      };
    case 'observed': {
      // The marker proves feed observation only (dedupe suppressed the stored
      // row); it is not a stored or verified dose. The label stays the
      // effective age (or 'Observed' for legacy "Never" payloads) and the
      // tone follows the observation state, never conflating
      // observed_recent/observed_stale with the status enum.
      const label = stream.age_label === 'Never' ? 'Observed' : stream.age_label;
      if (stream.status === 'never') {
        // Legacy marker-only payloads: surface the observation instead of a
        // bare "Never", with the cautionary tone.
        return { label, tone: 'warn', detail: stream.detail };
      }
      if (stream.observed_state === 'observed_stale' || (stream.observed_state === undefined && stream.status === 'stale')) {
        // Stale feed observation (or a stale status without the qualifier)
        // keeps the cautionary tone.
        return { label, tone: 'warn', detail: stream.detail };
      }
      if (stream.observed_state === 'observed_recent') {
        // Recent feed observation: the Go detail already explains the dedupe.
        return { label, tone: 'ok', detail: stream.detail };
      }
      break;
    }
  }

  return presentByStatus(stream);
}
