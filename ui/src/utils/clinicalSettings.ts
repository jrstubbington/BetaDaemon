import type { ClinicalSettings } from '../types';

export interface ClinicalSettingsDraft {
  icr: string;
  cf: string;
  target_bg: string;
  max_auto_basal_rate: string;
}

export const DEFAULT_CLINICAL_SETTINGS: ClinicalSettings = {
  icr: 10,
  cf: 40,
  target_bg: 110,
  max_auto_basal_rate: 6,
};

export function clinicalSettingsToDraft(settings: ClinicalSettings): ClinicalSettingsDraft {
  return {
    icr: formatClinicalNumber(settings.icr),
    cf: formatClinicalNumber(settings.cf),
    target_bg: formatClinicalNumber(settings.target_bg),
    max_auto_basal_rate: formatClinicalNumber(settings.max_auto_basal_rate ?? 6),
  };
}

export function formatClinicalNumber(val: number): string {
  if (!Number.isFinite(val)) return '';
  return Number(val.toFixed(1)).toString();
}

export function parsePositiveClinicalDraftField(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const parsed = Number(trimmed);
  if (!Number.isFinite(parsed) || parsed <= 0) return null;
  return parsed;
}

export type ClinicalSettingsValidation =
  | { valid: true; value: ClinicalSettings }
  | { valid: false; error: string };

export function validateClinicalSettingsDraft(
  draft: ClinicalSettingsDraft,
): ClinicalSettingsValidation {
  const icr = parsePositiveClinicalDraftField(draft.icr);
  if (icr === null || icr < 1 || icr > 100) {
    return { valid: false, error: 'Insulin-to-Carb Ratio (ICR) must be between 1 and 100 g/U.' };
  }
  const cf = parsePositiveClinicalDraftField(draft.cf);
  if (cf === null || cf < 1 || cf > 400) {
    return { valid: false, error: 'Correction Factor (ISF) must be between 1 and 400 mg/dL/U.' };
  }
  const targetBg = parsePositiveClinicalDraftField(draft.target_bg);
  if (targetBg === null || targetBg < 70 || targetBg > 180) {
    return { valid: false, error: 'Target Glucose must be between 70 and 180 mg/dL.' };
  }
  const maxAutoBasal = parsePositiveClinicalDraftField(draft.max_auto_basal_rate);
  if (maxAutoBasal === null || maxAutoBasal < 0.5 || maxAutoBasal > 15) {
    return { valid: false, error: 'Max Auto-Basal Rate must be between 0.5 and 15 U/hr.' };
  }
  return {
    valid: true,
    value: {
      icr,
      cf,
      target_bg: targetBg,
      max_auto_basal_rate: maxAutoBasal,
    },
  };
}

export function hasClinicalSettingsChanges(
  draft: ClinicalSettingsDraft,
  saved: ClinicalSettings,
): boolean {
  const savedMaxAutoBasal = saved.max_auto_basal_rate ?? 6;
  const parsed = validateClinicalSettingsDraft(draft);
  if (!parsed.valid) {
    return (
      draft.icr.trim() !== formatClinicalNumber(saved.icr) ||
      draft.cf.trim() !== formatClinicalNumber(saved.cf) ||
      draft.target_bg.trim() !== formatClinicalNumber(saved.target_bg) ||
      draft.max_auto_basal_rate.trim() !== formatClinicalNumber(savedMaxAutoBasal)
    );
  }
  return (
    Math.abs(parsed.value.icr - saved.icr) > 1e-6 ||
    Math.abs(parsed.value.cf - saved.cf) > 1e-6 ||
    Math.abs(parsed.value.target_bg - saved.target_bg) > 1e-6 ||
    Math.abs((parsed.value.max_auto_basal_rate ?? 6) - savedMaxAutoBasal) > 1e-6
  );
}
