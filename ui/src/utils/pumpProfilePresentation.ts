// Pump-profile presentation helpers (provider/pump abstraction plan, step 2.11).
//
// Pure functions only: given an active PumpProfile (ui/src/types.ts, mirrored
// from GET /api/pump/profile / pkg/delivery.PumpProfile) they derive the
// dosing-UI copy and visibility rules. The default profile reproduces the
// historical hardcoded UI behavior byte-for-byte:
//   - bolus <input step="0.1">
//   - extended-wave sections visible
//   - "Omnipod Automated Mode compatible — ..." split-bolus copy
//   - site-age / site-change UI visible
import type { PumpProfile } from '../types';
import { DEFAULT_PUMP_PROFILE } from '../api';

/** Whether infusion-site age tracking applies (SiteLifeHours > 0). MDI: false. */
export function siteTrackingEnabled(profile: PumpProfile): boolean {
  return profile.site_life_hours > 0;
}

/**
 * Whether extended (square-wave) bolus sections should render. Hidden only
 * when the profile has no extended support (MDI). auto_mode_disables_extended
 * (e.g. Omnipod 5 Automated Mode) is device metadata, not a UI veto: the app
 * cannot know the pump's current mode, and the user may switch to Manual
 * Mode for a heavy meal — the extended-wave caption tells them to switch.
 */
export function extendedBolusEnabled(profile: PumpProfile): boolean {
  return profile.supports_extended;
}

/**
 * The <input type="number" step> for bolus-unit fields: the profile's
 * deliverable increment (bolus_step_u), sanitized to a positive finite
 * number (falls back to the 0.1 default). Formatting trims float noise
 * (e.g. 0.05 → "0.05", never "0.05000000000001").
 */
export function bolusStepAttribute(profile: PumpProfile): string {
  const step = Number.isFinite(profile.bolus_step_u) && profile.bolus_step_u > 0
    ? profile.bolus_step_u
    : DEFAULT_PUMP_PROFILE.bolus_step_u;
  return String(step);
}

/**
 * Human-readable pump display name for the "Pump Delivery Mode" section.
 * The default profile maps to "Omnipod" — the legacy hardcoded copy named
 * Omnipod because the implicit default profile models this patch-pump
 * setup (see delivery.DefaultProfile), so the default-profile caption
 * reproduces the historical string byte-for-byte.
 */
export function pumpDisplayName(profile: PumpProfile): string {
  switch (profile.modality) {
    case 'patch_pump':
      if (profile.name === 'default') return 'Omnipod';
      if (profile.name === 'omnipod-5') return 'Omnipod 5';
      return 'Patch Pump';
    case 'tube_pump':
      return profile.name === 'tandem-t-slim' ? 'Tandem t:slim X2' : 'Tube Pump';
    case 'mdi':
      return 'Insulin Pen (MDI)';
    default:
      return 'Pump';
  }
}

/** The "what to inspect" hint phrase for occlusion/cannula copy. */
export function occlusionHint(profile: PumpProfile): string {
  if (!siteTrackingEnabled(profile)) return 'pen, needle and injection sites';
  switch (profile.modality) {
    case 'patch_pump':
      return 'pod';
    case 'tube_pump':
      return 'infusion set/cannula';
    default:
      return 'infusion site';
  }
}

/**
 * Delivery-mode caption for the Log & Optimize "Pump Delivery Mode" panel.
 * Split-bolus keeps the historical Omnipod Automated Mode copy for
 * automated-basal pumps (back-compat) and uses the profile display name
 * otherwise; extended-wave copy names the pump explicitly.
 */
export function deliveryModeCaption(
  profile: PumpProfile,
  deliveryMode: 'extended_wave' | 'split_bolus'
): string {
  if (deliveryMode === 'split_bolus') {
    if (!siteTrackingEnabled(profile)) {
      return 'Insulin pen dosing — 2-part discrete split bolus (no extended waves).';
    }
    if (profile.supports_auto_basal) {
      return `${pumpDisplayName(profile)} Automated Mode compatible — 2-part discrete split bolus (no extended waves).`;
    }
    return `${pumpDisplayName(profile)} — 2-part discrete split bolus (no extended waves).`;
  }
  const base = `${pumpDisplayName(profile)} Manual Mode — Immediate + Extended Square Wave + optional Follow-Up bolus.`;
  if (profile.auto_mode_disables_extended) {
    return `${base} Switch the pump out of Automated Mode before delivering this wave.`;
  }
  return base;
}