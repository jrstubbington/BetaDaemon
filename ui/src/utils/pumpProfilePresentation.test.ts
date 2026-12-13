// Colocated Vitest tests for the pump-profile presentation helpers
// (provider/pump abstraction plan, step 2.11). Fixtures mirror the server-side
// presets in pkg/delivery (presets.go) so UI behavior stays in lockstep with
// the core service: default (patch pump), Omnipod 5, Tandem t:slim X2, MDI.
import { describe, expect, it } from 'vitest';
import type { PumpProfile } from '../types';
import { DEFAULT_PUMP_PROFILE } from '../api';
import {
  bolusStepAttribute,
  deliveryModeCaption,
  extendedBolusEnabled,
  occlusionHint,
  pumpDisplayName,
  siteTrackingEnabled,
} from './pumpProfilePresentation';

/** Mirror of pkg/delivery Omnipod5() (design defaults). */
const OMNIPOD_5: PumpProfile = {
  ...DEFAULT_PUMP_PROFILE,
  name: 'omnipod-5',
  bolus_step_u: 0.05,
  extended_step_min: 30,
  allow_rapid_during_extended: false,
  auto_mode_disables_extended: true,
  site_life_hours: 72,
};

/** Mirror of pkg/delivery TandemTSlim() (design defaults). */
const TANDEM_T_SLIM: PumpProfile = {
  ...DEFAULT_PUMP_PROFILE,
  name: 'tandem-t-slim',
  modality: 'tube_pump',
  bolus_step_u: 0.01,
  site_life_hours: 72,
};

/** Mirror of pkg/delivery MDI() (design defaults). */
const MDI_PROFILE: PumpProfile = {
  ...DEFAULT_PUMP_PROFILE,
  name: 'mdi',
  modality: 'mdi',
  bolus_step_u: 0.5,
  supports_extended: false,
  extended_dur_min: 0,
  extended_dur_max: 0,
  extended_step_min: 0,
  start_delay_max: 0,
  start_delay_step_min: 0,
  supports_auto_basal: false,
  site_life_hours: 0,
};

describe('bolusStepAttribute (bolus input step from bolus_step_u)', () => {
  it('renders the profile increment for each device class', () => {
    expect(bolusStepAttribute(DEFAULT_PUMP_PROFILE)).toBe('0.1');
    expect(bolusStepAttribute(OMNIPOD_5)).toBe('0.05');
    expect(bolusStepAttribute(TANDEM_T_SLIM)).toBe('0.01');
    expect(bolusStepAttribute(MDI_PROFILE)).toBe('0.5');
  });

  it('falls back to the 0.1 default for invalid increments', () => {
    expect(bolusStepAttribute({ ...DEFAULT_PUMP_PROFILE, bolus_step_u: 0 })).toBe('0.1');
    expect(bolusStepAttribute({ ...DEFAULT_PUMP_PROFILE, bolus_step_u: Number.NaN })).toBe('0.1');
    expect(bolusStepAttribute({ ...DEFAULT_PUMP_PROFILE, bolus_step_u: -1 })).toBe('0.1');
  });
});

describe('extendedBolusEnabled (extended-bolus section visibility)', () => {
  it('keeps extended waves for the default profile (historical behavior)', () => {
    expect(extendedBolusEnabled(DEFAULT_PUMP_PROFILE)).toBe(true);
  });

  it('keeps extended waves for Omnipod 5 (user may switch the pod to Manual Mode)', () => {
    // Regression: the UI must not assume Automated Mode is always active —
    // auto_mode_disables_extended is device metadata, never a UI veto.
    expect(extendedBolusEnabled(OMNIPOD_5)).toBe(true);
  });

  it('keeps extended waves for Tandem (Control-IQ does not disable them)', () => {
    expect(extendedBolusEnabled(TANDEM_T_SLIM)).toBe(true);
  });

  it('hides extended waves entirely for MDI', () => {
    expect(extendedBolusEnabled(MDI_PROFILE)).toBe(false);
  });

  it('hides extended waves when the profile lacks support, regardless of auto-basal flags', () => {
    expect(extendedBolusEnabled({ ...DEFAULT_PUMP_PROFILE, supports_extended: false })).toBe(false);
    // auto_mode_disables_extended never gates the UI on its own.
    expect(
      extendedBolusEnabled({ ...DEFAULT_PUMP_PROFILE, auto_mode_disables_extended: true, supports_auto_basal: false })
    ).toBe(true);
    expect(
      extendedBolusEnabled({ ...DEFAULT_PUMP_PROFILE, auto_mode_disables_extended: true, supports_auto_basal: true })
    ).toBe(true);
  });
});

describe('siteTrackingEnabled (site-age / site-change UI visibility)', () => {
  it('tracks infusion sites for every pump profile', () => {
    expect(siteTrackingEnabled(DEFAULT_PUMP_PROFILE)).toBe(true);
    expect(siteTrackingEnabled(OMNIPOD_5)).toBe(true);
    expect(siteTrackingEnabled(TANDEM_T_SLIM)).toBe(true);
  });

  it('disables site tracking for MDI (site_life_hours === 0)', () => {
    expect(siteTrackingEnabled(MDI_PROFILE)).toBe(false);
  });
});

describe('pumpDisplayName + deliveryModeCaption (pump-specific copy)', () => {
  it('reproduces the legacy Omnipod split copy for the default profile byte-for-byte', () => {
    expect(pumpDisplayName(DEFAULT_PUMP_PROFILE)).toBe('Omnipod');
    expect(deliveryModeCaption(DEFAULT_PUMP_PROFILE, 'split_bolus')).toBe(
      'Omnipod Automated Mode compatible — 2-part discrete split bolus (no extended waves).'
    );
  });

  it('names the pump explicitly in the extended-wave copy', () => {
    expect(deliveryModeCaption(DEFAULT_PUMP_PROFILE, 'extended_wave')).toBe(
      'Omnipod Manual Mode — Immediate + Extended Square Wave + optional Follow-Up bolus.'
    );
    expect(deliveryModeCaption(TANDEM_T_SLIM, 'extended_wave')).toContain('Tandem t:slim X2 Manual Mode');
    expect(deliveryModeCaption(TANDEM_T_SLIM, 'extended_wave')).toContain('Extended Square Wave');
  });

  it('reminds Omnipod 5 users to switch out of Automated Mode for extended waves', () => {
    const copy = deliveryModeCaption(OMNIPOD_5, 'extended_wave');
    expect(copy).toContain('Omnipod 5 Manual Mode');
    expect(copy).toContain('Extended Square Wave');
    expect(copy).toContain('Switch the pump out of Automated Mode');
    // Profiles whose automated mode keeps extended support get no reminder.
    expect(deliveryModeCaption(TANDEM_T_SLIM, 'extended_wave')).not.toContain('Automated Mode');
  });

  it('uses device-specific names for the named presets', () => {
    expect(pumpDisplayName(OMNIPOD_5)).toBe('Omnipod 5');
    expect(pumpDisplayName(TANDEM_T_SLIM)).toBe('Tandem t:slim X2');
    expect(pumpDisplayName(MDI_PROFILE)).toBe('Insulin Pen (MDI)');
  });

  it('writes pen-injection copy for MDI with no pump or automated-mode references', () => {
    const splitCopy = deliveryModeCaption(MDI_PROFILE, 'split_bolus');
    expect(splitCopy).toContain('Insulin pen dosing');
    expect(splitCopy).not.toContain('Automated Mode');
    expect(splitCopy).not.toContain('Pump');
    expect(splitCopy.toLowerCase()).not.toContain('omnipod');
  });

  it('writes automated-mode copy for auto-basal pumps', () => {
    expect(deliveryModeCaption(OMNIPOD_5, 'split_bolus')).toBe(
      'Omnipod 5 Automated Mode compatible — 2-part discrete split bolus (no extended waves).'
    );
    expect(deliveryModeCaption(TANDEM_T_SLIM, 'split_bolus')).toContain(
      'Tandem t:slim X2 Automated Mode compatible'
    );
  });
});

describe('occlusionHint (SiteKind-driven "what to inspect" copy)', () => {
  it('distinguishes pod vs infusion set/cannula vs pen per modality', () => {
    expect(occlusionHint(DEFAULT_PUMP_PROFILE)).toBe('pod');
    expect(occlusionHint(OMNIPOD_5)).toBe('pod');
    expect(occlusionHint(TANDEM_T_SLIM)).toBe('infusion set/cannula');
    expect(occlusionHint(MDI_PROFILE)).toBe('pen, needle and injection sites');
  });
});
