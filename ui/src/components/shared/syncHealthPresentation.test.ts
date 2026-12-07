import { describe, expect, it } from 'vitest';
import {
  SCHEDULED_ONLY_UNVERIFIED_LABEL,
  presentSyncStream,
  syncToneColor,
  type SyncTone,
} from './syncHealthPresentation';
import type { SyncStreamStatus } from '../../types';

const basal: SyncStreamStatus = {
  id: 'glooko_basal',
  name: 'Omnipod Basal (derived schedule)',
  status: 'never',
  age_minutes: -1,
  age_label: 'Never',
  detail: '',
};

describe('presentSyncStream basal state model', () => {
  it('renders disabled as "Never attempted", not "Never"', () => {
    const p = presentSyncStream({ ...basal, state: 'disabled', collection_state: 'disabled' });
    expect(p.label).toBe('Never attempted');
    expect(p.tone).toBe('muted');
  });

  it('renders attempted_failed as failing with a crit tone', () => {
    const p = presentSyncStream({
      ...basal,
      state: 'attempted_failed',
      collection_state: 'attempted_failed',
      detail: 'No successful basal telemetry sync recorded yet (schedule-derived; delivered basal unverified)',
    });
    expect(p.label).toBe('Sync failing');
    expect(p.tone).toBe('crit');
  });

  it('renders successful_empty with a distinct "No events" label', () => {
    const p = presentSyncStream({ ...basal, state: 'successful_empty', collection_state: 'successful_empty' });
    expect(p.label).toBe('No events');
    expect(p.tone).toBe('warn');
  });

  it('renders successful_with_events from its age and never claims delivery verification', () => {
    const detail =
      'Schedule-derived basal buckets synced (285/288 today, committed through 2026-12-03T17:55:00Z) — not verified pump delivery';
    const p = presentSyncStream({
      ...basal,
      status: 'ok',
      age_minutes: 5,
      age_label: '5m ago',
      state: 'successful_with_events',
      collection_state: 'successful_with_events',
      delivery_verified: false,
      detail,
    });
    expect(p.label).toBe('5m ago');
    expect(p.tone).toBe('ok');
    // Schedule-derived coverage is healthy for coverage, but the presentation
    // must never claim verified delivered basal.
    expect(p.label).not.toMatch(/verified/i);
    expect(p.detail).not.toMatch(/delivery (is )?verified/i);
    expect(p.detail).not.toMatch(/verified delivery/i);
    expect(p.detail).toContain('not verified pump delivery');
  });

  it('renders successful_with_events as warn when the underlying status is not ok', () => {
    const p = presentSyncStream({
      ...basal,
      status: 'stale',
      age_label: '2.0h ago',
      state: 'successful_with_events',
      collection_state: 'successful_with_events',
      delivery_verified: false,
      detail: 'No successful basal fetch for 2.0h ago',
    });
    expect(p.tone).toBe('warn');
  });

  it.each([
    ['scheduled_only', 'scheduled_only'],
    ['disabled + legacy rows (defensive)', 'disabled'],
    ['attempted_failed + legacy rows (defensive)', 'attempted_failed'],
  ])('renders legacy scheduled-only (%s) with the exact unverified-delivery wording', (_name, state) => {
    const p = presentSyncStream({
      ...basal,
      state: state as SyncStreamStatus['state'],
      collection_state: state === 'scheduled_only' ? 'disabled' : (state as SyncStreamStatus['collection_state']),
      has_legacy_scheduled: true,
      delivery_verified: false,
      detail: 'Scheduled only — delivery unverified',
    });
    expect(p.label).toBe('Scheduled only — delivery unverified');
    expect(p.label).toBe(SCHEDULED_ONLY_UNVERIFIED_LABEL);
    expect(p.detail).toBe(SCHEDULED_ONLY_UNVERIFIED_LABEL);
    expect(p.tone).toBe('warn');
  });

  it('does not render scheduled-only when delivery is verified or telemetry succeeded', () => {
    const verified = presentSyncStream({
      ...basal,
      state: 'scheduled_only',
      has_legacy_scheduled: true,
      delivery_verified: true,
      detail: 'delivered',
    });
    expect(verified.label).not.toBe(SCHEDULED_ONLY_UNVERIFIED_LABEL);

    const withEvents = presentSyncStream({
      ...basal,
      status: 'ok',
      age_label: '5m ago',
      state: 'successful_with_events',
      has_legacy_scheduled: true,
      delivery_verified: false,
      detail: 'Schedule-derived basal buckets synced (285/288 today, committed through X) — not verified pump delivery',
    });
    expect(withEvents.label).toBe('5m ago');
  });
});

describe('presentSyncStream pump feed observation', () => {
  const pump: SyncStreamStatus = {
    id: 'glooko_pump',
    name: 'Omnipod Boluses',
    status: 'never',
    age_minutes: 30,
    age_label: '30m ago',
    detail: 'Glooko feed observed a bolus 30m ago (deduped against an existing entry — no separate dose stored)',
    state: 'observed',
    observed_at: '2026-12-03T17:30:00Z',
    observed_state: 'observed_recent',
  };

  it('surfaces the observed marker instead of a bare "Never"', () => {
    const p = presentSyncStream(pump);
    expect(p.label).toBe('30m ago');
    expect(p.tone).toBe('warn');
    expect(p.detail).toContain('deduped');
  });

  it('renders a legacy "Never" observed payload with the Observed label', () => {
    const p = presentSyncStream({ ...pump, age_minutes: -1, age_label: 'Never' });
    expect(p.label).toBe('Observed');
    expect(p.tone).toBe('warn');
  });

  it('renders a recent marker-driven refresh with an ok tone and the dedupe detail', () => {
    const p = presentSyncStream({
      ...pump,
      status: 'ok',
      detail: 'Glooko observed a bolus 30m ago that was deduped against an existing entry (no separate dose stored)',
      delivery_verified: true,
    });
    expect(p.label).toBe('30m ago');
    expect(p.tone).toBe('ok');
    expect(p.detail).toContain('deduped');
    expect(p.detail).toContain('no separate dose stored');
  });

  it('keeps normal rendering for observed streams with stored boluses', () => {
    const p = presentSyncStream({
      ...pump,
      status: 'ok',
      detail: 'Pump boluses synced',
      delivery_verified: true,
    });
    expect(p.label).toBe('30m ago');
    expect(p.tone).toBe('ok');
  });

  it('renders an observed_stale marker with a warn tone', () => {
    const p = presentSyncStream({
      ...pump,
      status: 'stale',
      age_minutes: 2880,
      age_label: '2d ago',
      observed_state: 'observed_stale',
      detail: 'No pump bolus sync for 2d ago',
    });
    expect(p.label).toBe('2d ago');
    expect(p.tone).toBe('warn');
  });

  it('renders a stale observed stream without observed_state as warn (defensive)', () => {
    const p = presentSyncStream({
      id: 'glooko_pump',
      name: 'Omnipod Boluses',
      status: 'stale',
      age_minutes: 2880,
      age_label: '2d ago',
      detail: 'No pump bolus sync for 2d ago',
      state: 'observed',
      observed_at: '2026-12-01T18:00:00Z',
    });
    expect(p.label).toBe('2d ago');
    expect(p.tone).toBe('warn');
  });
});

describe('presentSyncStream legacy fallback', () => {
  it('falls back to status-based presentation for streams without a state', () => {
    const cgm: SyncStreamStatus = {
      id: 'dexcom_cgm',
      name: 'Dexcom CGM',
      status: 'ok',
      age_minutes: 4,
      age_label: '4m ago',
      detail: 'Live CGM stream active',
    };
    expect(presentSyncStream(cgm)).toEqual({ label: '4m ago', tone: 'ok', detail: 'Live CGM stream active' });

    const gh: SyncStreamStatus = {
      id: 'google_health',
      name: 'Google Health',
      status: 'stale',
      age_minutes: 90,
      age_label: '1.5h ago',
      detail: 'No activity data for 1.5h ago',
    };
    expect(presentSyncStream(gh).tone).toBe('warn');
  });
});

describe('syncToneColor', () => {
  it.each([
    ['ok', 'var(--status-ok)'],
    ['warn', 'var(--status-warn)'],
    ['crit', 'var(--status-crit-text)'],
    ['muted', 'var(--text-muted)'],
  ] as [SyncTone, string][])('maps %s to its theme color variable', (tone, color) => {
    expect(syncToneColor(tone)).toBe(color);
  });
});
