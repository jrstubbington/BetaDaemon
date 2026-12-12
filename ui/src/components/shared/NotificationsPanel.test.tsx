// Colocated rendering tests for the Profile → Notifications panel (Web Push
// controls moved out of the header bell popover). Markup is verified with
// renderToStaticMarkup + React.createElement (project convention — see
// SimulationSettingsModal.test.ts). Effects (preference loading, subscription
// reflection) never run under server rendering, so the initial markup shows
// the DEFAULT_PUSH_PREFERENCES draft — deterministic for assertions.
// At 375–412px the panel is a single flex column with ≥44px toggle rows and
// full-width time inputs, so narrow viewports are safe.
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { DEFAULT_PUMP_PROFILE } from '../../api';
import type { PumpProfile } from '../../types';
import { mergePushPreferences } from '../../utils/pushPreferences';
import NotificationsPanel from './NotificationsPanel';

// isPushSupported returns false under Node.js; mock it so the "Send Test Alert"
// button and device-toggle row are rendered for markup assertions.
vi.mock('../../utils/pushSubscription', () => ({
  isPushSupported: () => true,
  urlBase64ToUint8Array: () => new Uint8Array(0),
}));

/** Mirror of pkg/delivery MDI() — site tracking off, so no Site Age Reminder. */
const MDI_PROFILE: PumpProfile = {
  ...DEFAULT_PUMP_PROFILE,
  name: 'mdi',
  modality: 'mdi',
  site_life_hours: 0,
  supports_extended: false,
};

function renderPanel(profile: PumpProfile = DEFAULT_PUMP_PROFILE): string {
  return renderToStaticMarkup(React.createElement(NotificationsPanel, { pumpProfile: profile }));
}

describe('NotificationsPanel sections', () => {
  it('renders the This Device, Alert Triggers, and Quiet Hours sections', () => {
    const html = renderPanel();
    expect(html).toContain('This Device');
    expect(html).toContain('Alert Triggers');
    expect(html).toContain('Quiet Hours');
    expect(html).toContain('Send Test Alert');
  });

  it('renders the save action with dirty/saved feedback affordances', () => {
    const html = renderPanel();
    expect(html).toContain('Save Preferences');
  });
});

describe('NotificationsPanel alert triggers', () => {
  it('shows all five alert triggers for a pump profile', () => {
    const html = renderPanel();
    expect(html).toContain('Bolus Reminders');
    expect(html).toContain('BG Check Due');
    expect(html).toContain('Hypo Risk');
    expect(html).toContain('Site Age Reminder');
    expect(html).toContain('High Uncertainty');
  });

  it('hides the Site Age Reminder for MDI profiles (site tracking disabled)', () => {
    const html = renderPanel(MDI_PROFILE);
    expect(html).not.toContain('Site Age Reminder');
    // The other triggers remain available.
    expect(html).toContain('Bolus Reminders');
    expect(html).toContain('BG Check Due');
    expect(html).toContain('Hypo Risk');
    expect(html).toContain('High Uncertainty');
  });
});

describe('NotificationsPanel quiet hours', () => {
  it('defaults the quiet window to 23:00–07:00', () => {
    const html = renderPanel();
    expect(html).toContain('value="23:00"');
    expect(html).toContain('value="07:00"');
  });

  it('offers the hypo bypass checkbox for the quiet window', () => {
    const html = renderPanel();
    expect(html).toContain('Allow hypo risk alerts during quiet hours');
  });
});

describe('mergePushPreferences', () => {
  it('fills unknown fields from the defaults so a partial server response never blanks a toggle', () => {
    const merged = mergePushPreferences({ quiet_hours_enabled: true, quiet_start: '22:00' });
    expect(merged.quiet_hours_enabled).toBe(true);
    expect(merged.quiet_start).toBe('22:00');
    expect(merged.quiet_end).toBe('07:00');
    expect(merged.bolus_due).toBe(true);
    expect(merged.hypo_bypass_quiet_hours).toBe(true);
  });

  it('returns pure defaults for null/undefined responses', () => {
    expect(mergePushPreferences(null)).toEqual({
      bolus_due: true,
      bg_check_due: true,
      hypo_risk: true,
      site_change_due: true,
      uncertainty_high: false,
      quiet_hours_enabled: false,
      quiet_start: '23:00',
      quiet_end: '07:00',
      hypo_bypass_quiet_hours: true,
    });
    expect(mergePushPreferences(undefined)).toEqual(mergePushPreferences(null));
  });
});
