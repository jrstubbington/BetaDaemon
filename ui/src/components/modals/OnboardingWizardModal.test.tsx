import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { DEFAULT_PUMP_PROFILE } from '../../api';
import type { SyncStatusResponse } from '../../types';
import { DEFAULT_CLINICAL_SETTINGS } from '../../utils/clinicalSettings';
import OnboardingWizardModal from './OnboardingWizardModal';
import {
  ONBOARDING_STORAGE_KEY,
  ONBOARDING_TDI_STORAGE_KEY,
  evaluateReadiness,
  formatWeightForUnit,
  isOnboardingDone,
  kgToLb,
  lbToKg,
  loadSavedTdi,
  markOnboardingDone,
  resolveOnboardingKeyAction,
  saveTdi,
  validateQuickProfileDraft,
} from './onboardingHelpers';

const noop = () => {};
const noopSave = async () => DEFAULT_CLINICAL_SETTINGS;

function createMemoryStorage(initial: Record<string, string> = {}) {
  const map = new Map<string, string>(Object.entries(initial));
  return {
    getItem: (key: string) => map.get(key) ?? null,
    setItem: (key: string, value: string) => {
      map.set(key, value);
    },
    removeItem: (key: string) => {
      map.delete(key);
    },
  };
}

function renderStep(step: number, isFirstRun = true): string {
  return renderToStaticMarkup(
    React.createElement(OnboardingWizardModal, {
      isFirstRun,
      initialStep: step,
      clinicalSettings: DEFAULT_CLINICAL_SETTINGS,
      syncStatus: null,
      pumpProfile: DEFAULT_PUMP_PROFILE,
      onSaveProfile: noopSave,
      onOpenFieldManual: noop,
      onFinishSetup: noop,
      onClose: noop,
      onOpenProfileDevices: noop,
      onLogFirstReading: noop,
      onLogSiteChange: noop,
    }),
  );
}

describe('onboardingHelpers (v2)', () => {
  it('persists completion under betadaemon_onboarding_v2_done and TDI safely', () => {
    const storage = createMemoryStorage();
    expect(ONBOARDING_STORAGE_KEY).toBe('betadaemon_onboarding_v2_done');
    expect(isOnboardingDone(storage)).toBe(false);

    markOnboardingDone(storage);
    expect(storage.getItem('betadaemon_onboarding_v2_done')).toBe('true');
    expect(isOnboardingDone(storage)).toBe(true);

    saveTdi(48.5, storage);
    expect(storage.getItem(ONBOARDING_TDI_STORAGE_KEY)).toBe('48.5');
    expect(loadSavedTdi(storage)).toBe(48.5);
  });

  it('converts weight between kg and lb accurately', () => {
    expect(kgToLb(80)).toBeCloseTo(176.37, 1);
    expect(lbToKg(kgToLb(81.87))).toBeCloseTo(81.87, 3);
    expect(formatWeightForUnit(80, 'lb')).toBe('176.4');
    expect(formatWeightForUnit(81.87, 'kg')).toBe('81.9');
  });

  it('validates Quick Profile form in kg and lb', () => {
    const okLb = validateQuickProfileDraft(
      { weight: '180', weightUnit: 'lb', tdi: '48', icr: '8', cf: '32' },
      DEFAULT_CLINICAL_SETTINGS,
    );
    expect(okLb.valid).toBe(true);
    if (okLb.valid) {
      expect(okLb.settings.body_weight_kg).toBeCloseTo(81.65, 2);
      expect(okLb.settings.icr).toBe(8);
      expect(okLb.settings.cf).toBe(32);
      expect(okLb.tdi).toBe(48);
    }

    const badWeight = validateQuickProfileDraft(
      { weight: '20', weightUnit: 'kg', tdi: '', icr: '', cf: '' },
      DEFAULT_CLINICAL_SETTINGS,
    );
    expect(badWeight.valid).toBe(false);

    const badTdi = validateQuickProfileDraft(
      { weight: '80', weightUnit: 'kg', tdi: '500', icr: '8', cf: '32' },
      DEFAULT_CLINICAL_SETTINGS,
    );
    expect(badTdi.valid).toBe(false);
  });

  it('maps keyboard navigation across 3 Phase-1 steps', () => {
    expect(resolveOnboardingKeyAction('Escape', 0, false)).toBe('close');
    expect(resolveOnboardingKeyAction('ArrowRight', 0, false)).toBeNull();
    expect(resolveOnboardingKeyAction('ArrowRight', 0, true)).toBe('next');
    expect(resolveOnboardingKeyAction('ArrowLeft', 1, true)).toBe('prev');
    expect(resolveOnboardingKeyAction('ArrowRight', 2, true)).toBeNull();
  });

  it('evaluates 3 plain-English connection cards with zero jargon', () => {
    const items = evaluateReadiness({
      clinicalSettings: DEFAULT_CLINICAL_SETTINGS,
      syncStatus: null,
      pumpProfile: DEFAULT_PUMP_PROFILE,
    });
    expect(items.map((i) => i.id)).toEqual(['cgm_stream', 'heart_rate', 'site_changes']);
    expect(items[0].status).toBe('warn');
    expect(items[1].status).toBe('optional');
    expect(items[2].status).toBe('optional');

    const text = JSON.stringify(items);
    expect(text).not.toContain('HR2_Moderate');
    expect(text).not.toContain('deadband');
    expect(text).not.toContain('EnKF');
  });

  it('marks live streams connected when telemetry is healthy', () => {
    const nowMs = Date.parse('2026-12-29T18:00:00Z');
    const syncStatus: SyncStatusResponse = {
      overall_status: 'healthy',
      fingerstick_mode: false,
      streams: [
        { id: 'dexcom_cgm', name: 'Dexcom CGM', status: 'ok', age_minutes: 3, age_label: '3m ago', detail: 'Active' },
        { id: 'google_health', name: 'Google Health', status: 'ok', age_minutes: 5, age_label: '5m ago', detail: 'Active' },
      ],
      alerts: [],
      carbs_24h: 180,
      bolus_24h: 28.4,
      checked_at: '2026-12-29T18:00:00Z',
    };
    const items = evaluateReadiness({
      syncStatus,
      pumpProfile: DEFAULT_PUMP_PROFILE,
      latestSiteChangeTs: '2026-12-29T06:00:00Z',
      nowMs,
    });
    expect(items.map((i) => i.status)).toEqual(['ready', 'ready', 'ready']);
    expect(items[2].badge).toBe('Changed 12h ago');
  });
});

describe('Phase 1 OnboardingWizardModal (plain-English)', () => {
  it('renders Step 1 before/after comparison, disclaimer, and zero ODE/EnKF jargon', () => {
    const html = renderStep(0, true);
    expect(html).toContain('Standard Carb Ratio');
    expect(html).toContain('BetaDaemon');
    expect(html).toContain('not an FDA-cleared medical device');
    expect(html).toContain('I understand');
    expect(html).toContain('disabled=""');
    expect(html).not.toContain('53-state');
    expect(html).not.toContain('CVaR-MPC');
    expect(html).not.toContain('EnKF');
    expect(html).not.toContain('preserveAspectRatio="none"');
  });

  it('renders Step 2 inline editable inputs with kg/lb toggle and TDI helper', () => {
    const html = renderStep(1, false);
    expect(html).toContain('id="onb-weight"');
    expect(html).toContain('id="onb-tdi"');
    expect(html).toContain('Used to set your Day-0 sensitivity baseline.');
    expect(html).toContain('id="onb-icr"');
    expect(html).toContain('id="onb-cf"');
    expect(html).toContain('>kg<');
    expect(html).toContain('>lb<');
  });

  it('renders Step 3 plain-English connection cards and Open Field Manual CTA', () => {
    const html = renderStep(2, false);
    expect(html).toContain('CGM / Fingersticks');
    expect(html).toContain('Wearable Heart Rate');
    expect(html).toContain('Site Change Tracking');
    expect(html).toContain('Open Field Manual →');
    expect(html).toContain('Done');
    expect(html).not.toContain('Launch 30-Second Tour');
    expect(html).not.toContain('HR2_Moderate');
    expect(html).not.toContain('k_liq');
  });
});
