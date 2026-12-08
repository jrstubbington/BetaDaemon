import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { BedtimeReadiness } from '../../types';
import { BedtimeReadinessCard } from './BedtimeReadinessCard';
import {
  formatBedtimeTimestamp,
  isBedtimeReadinessWindow,
  presentBedtimeReadinessStatus,
} from './bedtimeReadinessPresentation';

describe('bedtimeReadinessPresentation', () => {
  it('maps green, amber, and red statuses to clinical labels and tone classes', () => {
    expect(presentBedtimeReadinessStatus('green')).toEqual({
      label: 'Safe to Sleep',
      shortLabel: 'Safe',
      toneClass: 'tone-green',
    });
    expect(presentBedtimeReadinessStatus('amber')).toEqual({
      label: 'Caution — Wait / Recheck',
      shortLabel: 'Caution',
      toneClass: 'tone-amber',
    });
    expect(presentBedtimeReadinessStatus('red')).toEqual({
      label: 'Hold Off — High Overnight Risk',
      shortLabel: 'Hold Off',
      toneClass: 'tone-red',
    });
  });

  it('formats valid ISO timestamps and safely returns null on empty or invalid strings', () => {
    expect(formatBedtimeTimestamp(undefined, 'America/Chicago')).toBeNull();
    expect(formatBedtimeTimestamp('', 'America/Chicago')).toBeNull();
    expect(formatBedtimeTimestamp('not-a-date', 'America/Chicago')).toBeNull();
    // 2026-12-08T04:17:00Z is 10:17 PM CST (UTC-6)
    expect(formatBedtimeTimestamp('2026-12-08T04:17:00Z', 'America/Chicago')).toBe('10:17 PM');
  });

  it('shows bedtime readiness strictly between 20:00 and 05:00 local time', () => {
    // America/Chicago in December is CST (UTC-6):
    // 10:30 AM CST = 16:30Z -> hidden
    expect(isBedtimeReadinessWindow(new Date('2026-12-08T16:30:00Z'), 'America/Chicago')).toBe(false);
    // 7:59 PM CST = 01:59Z next UTC day -> hidden
    expect(isBedtimeReadinessWindow(new Date('2026-12-09T01:59:00Z'), 'America/Chicago')).toBe(false);
    // 8:00 PM CST = 02:00Z next UTC day -> visible
    expect(isBedtimeReadinessWindow(new Date('2026-12-09T02:00:00Z'), 'America/Chicago')).toBe(true);
    // 11:30 PM CST = 05:30Z next UTC day -> visible
    expect(isBedtimeReadinessWindow(new Date('2026-12-09T05:30:00Z'), 'America/Chicago')).toBe(true);
    // 12:00 AM CST = 06:00Z -> visible
    expect(isBedtimeReadinessWindow(new Date('2026-12-08T06:00:00Z'), 'America/Chicago')).toBe(true);
    // 4:59 AM CST = 10:59Z -> visible
    expect(isBedtimeReadinessWindow(new Date('2026-12-08T10:59:00Z'), 'America/Chicago')).toBe(true);
    // 5:00 AM CST = 11:00Z -> hidden
    expect(isBedtimeReadinessWindow(new Date('2026-12-08T11:00:00Z'), 'America/Chicago')).toBe(false);
  });
});

describe('BedtimeReadinessCard', () => {
  it('renders the green state cleanly without recheck or clear times', () => {
    const readiness: BedtimeReadiness = {
      status: 'green',
      headline: 'Steady & clear — safe to sleep',
      reasons: ['BG 118 mg/dL · Steady', 'IOB 0.6U · COB 5g', '4h nadir 104 mg/dL'],
    };

    const html = renderToStaticMarkup(
      React.createElement(BedtimeReadinessCard, {
        readiness,
        timeZone: 'America/Chicago',
      })
    );

    expect(html).toContain('Safe to Sleep?');
    expect(html).toContain('Safe to Sleep');
    expect(html).toContain('tone-green');
    expect(html).toContain('Steady &amp; clear — safe to sleep');
    expect(html).toContain('IOB 0.6U · COB 5g');
    expect(html).not.toContain('Recheck');
    expect(html).not.toContain('Est. clear');
  });

  it('renders the amber state with reason chips, recheck, and estimated clear time', () => {
    const readiness: BedtimeReadiness = {
      status: 'amber',
      headline: 'Caution — 35g carbs still absorbing; recheck at 10:30 PM',
      reasons: ['COB 35g', 'Uncertainty ±34 mg/dL'],
      suggested_recheck_at: '2026-12-08T04:30:00Z', // 10:30 PM CST
      estimated_clear_at: '2026-12-08T05:00:00Z',   // 11:00 PM CST
    };

    const html = renderToStaticMarkup(
      React.createElement(BedtimeReadinessCard, {
        readiness,
        timeZone: 'America/Chicago',
      })
    );

    expect(html).toContain('Caution — Wait / Recheck');
    expect(html).toContain('tone-amber');
    expect(html).toContain('COB 35g');
    expect(html).toContain('Uncertainty ±34 mg/dL');
    expect(html).toContain('Recheck');
    expect(html).toContain('10:30 PM');
    expect(html).toContain('Est. clear');
    expect(html).toContain('11:00 PM');
  });

  it('renders the red state for extended bolus + high IOB/COB during CGM gap', () => {
    const readiness: BedtimeReadiness = {
      status: 'red',
      headline: 'Hold off — extended bolus finishes at 10:55 PM; recheck at 10:17 PM',
      reasons: ['Extended 19.2U · ends 10:55 PM', 'IOB 10.0U', 'COB 138g', 'CGM gap (no alarms)'],
      suggested_recheck_at: '2026-12-08T04:17:00Z', // 10:17 PM CST
      estimated_clear_at: '2026-12-08T07:55:00Z',   // 1:55 AM CST
    };

    const html = renderToStaticMarkup(
      React.createElement(BedtimeReadinessCard, {
        readiness,
        timeZone: 'America/Chicago',
      })
    );

    expect(html).toContain('Hold Off — High Overnight Risk');
    expect(html).toContain('tone-red');
    expect(html).toContain('10:55 PM');
    expect(html).toContain('10:17 PM');
    expect(html).toContain('IOB 10.0U');
    expect(html).toContain('COB 138g');
    expect(html).toContain('CGM gap (no alarms)');
    expect(html).toContain('Est. clear');
    expect(html).toContain('1:55 AM');
  });

  it('renders nothing when readiness is null or undefined and omits invalid timestamps', () => {
    expect(
      renderToStaticMarkup(React.createElement(BedtimeReadinessCard, { readiness: null }))
    ).toBe('');

    const html = renderToStaticMarkup(
      React.createElement(BedtimeReadinessCard, {
        readiness: {
          status: 'amber',
          headline: 'Caution — BG 88 mg/dL is near low threshold',
          reasons: ['BG 88 mg/dL (<95)'],
          suggested_recheck_at: 'invalid-ts',
          estimated_clear_at: 'also-invalid',
        },
      })
    );
    expect(html).toContain('tone-amber');
    expect(html).not.toContain('bedtime-timing-row');
    expect(html).not.toContain('Est. clear');
  });

  it('hides eveningOnly card during daytime/evening-before-20:00 and shows during 20:00-05:00', () => {
    const readiness: BedtimeReadiness = {
      status: 'green',
      headline: 'Steady & clear — safe to sleep',
      reasons: ['BG 118 mg/dL · Steady'],
    };

    // 10:30 AM CST -> hidden
    expect(
      renderToStaticMarkup(
        React.createElement(BedtimeReadinessCard, {
          readiness,
          eveningOnly: true,
          now: new Date('2026-12-08T16:30:00Z'),
          timeZone: 'America/Chicago',
        })
      )
    ).toBe('');

    // 7:59 PM CST -> hidden
    expect(
      renderToStaticMarkup(
        React.createElement(BedtimeReadinessCard, {
          readiness,
          eveningOnly: true,
          now: new Date('2026-12-09T01:59:00Z'),
          timeZone: 'America/Chicago',
        })
      )
    ).toBe('');

    // 5:00 AM CST -> hidden
    expect(
      renderToStaticMarkup(
        React.createElement(BedtimeReadinessCard, {
          readiness,
          eveningOnly: true,
          now: new Date('2026-12-08T11:00:00Z'),
          timeZone: 'America/Chicago',
        })
      )
    ).toBe('');

    // 8:00 PM CST -> visible
    const htmlAt8Pm = renderToStaticMarkup(
      React.createElement(BedtimeReadinessCard, {
        readiness,
        eveningOnly: true,
        now: new Date('2026-12-09T02:00:00Z'),
        timeZone: 'America/Chicago',
      })
    );
    expect(htmlAt8Pm).toContain('Safe to Sleep?');

    // 1:15 AM CST -> visible
    const htmlAt1Am = renderToStaticMarkup(
      React.createElement(BedtimeReadinessCard, {
        readiness,
        eveningOnly: true,
        now: new Date('2026-12-08T07:15:00Z'),
        timeZone: 'America/Chicago',
      })
    );
    expect(htmlAt1Am).toContain('Safe to Sleep?');
  });
});
