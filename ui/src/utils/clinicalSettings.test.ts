import { describe, expect, it } from 'vitest';
import {
  clinicalSettingsToDraft,
  formatClinicalNumber,
  hasClinicalSettingsChanges,
  validateClinicalSettingsDraft,
} from './clinicalSettings';

describe('clinicalSettings helpers', () => {
  it('converts saved settings to clean string drafts and formats fractional values', () => {
    expect(formatClinicalNumber(10)).toBe('10');
    expect(formatClinicalNumber(8.5)).toBe('8.5');
    expect(formatClinicalNumber(110.0)).toBe('110');
    expect(clinicalSettingsToDraft({ icr: 8.5, cf: 35, target_bg: 105 })).toEqual({
      icr: '8.5',
      cf: '35',
      target_bg: '105',
    });
  });

  it('validates ranges and rejects empty or out-of-bounds entries', () => {
    expect(
      validateClinicalSettingsDraft({ icr: '8.5', cf: '32', target_bg: '105' }),
    ).toEqual({
      valid: true,
      value: { icr: 8.5, cf: 32, target_bg: 105 },
    });

    expect(
      validateClinicalSettingsDraft({ icr: '', cf: '40', target_bg: '110' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '0.5', cf: '40', target_bg: '110' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '0', target_bg: '110' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '40', target_bg: '220' }).valid,
    ).toBe(false);
  });

  it('detects dirty state accurately including while clearing a field', () => {
    const saved = { icr: 10, cf: 40, target_bg: 110 };
    expect(hasClinicalSettingsChanges({ icr: '10', cf: '40', target_bg: '110' }, saved)).toBe(false);
    expect(hasClinicalSettingsChanges({ icr: '8.5', cf: '40', target_bg: '110' }, saved)).toBe(true);
    expect(hasClinicalSettingsChanges({ icr: '', cf: '40', target_bg: '110' }, saved)).toBe(true);
  });
});
