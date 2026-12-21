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
    expect(formatClinicalNumber(81.87, 2)).toBe('81.87');
    expect(clinicalSettingsToDraft({ icr: 8.5, cf: 35, target_bg: 105 })).toEqual({
      icr: '8.5',
      cf: '35',
      target_bg: '105',
      max_auto_basal_rate: '6',
      body_weight_kg: '81.87',
    });
    expect(
      clinicalSettingsToDraft({ icr: 8.5, cf: 35, target_bg: 105, max_auto_basal_rate: 4.5, body_weight_kg: 76.25 }),
    ).toEqual({
      icr: '8.5',
      cf: '35',
      target_bg: '105',
      max_auto_basal_rate: '4.5',
      body_weight_kg: '76.25',
    });
  });

  it('validates ranges and rejects empty or out-of-bounds entries', () => {
    expect(
      validateClinicalSettingsDraft({
        icr: '8.5',
        cf: '32',
        target_bg: '105',
        max_auto_basal_rate: '6',
        body_weight_kg: '81.87',
      }),
    ).toEqual({
      valid: true,
      value: { icr: 8.5, cf: 32, target_bg: 105, max_auto_basal_rate: 6, body_weight_kg: 81.87 },
    });

    expect(
      validateClinicalSettingsDraft({ icr: '', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '81.87' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '0.5', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '81.87' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '0', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '81.87' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '40', target_bg: '220', max_auto_basal_rate: '6', body_weight_kg: '81.87' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '40', target_bg: '110', max_auto_basal_rate: '0.2', body_weight_kg: '81.87' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '40', target_bg: '110', max_auto_basal_rate: '20', body_weight_kg: '81.87' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '29.9' }).valid,
    ).toBe(false);
    expect(
      validateClinicalSettingsDraft({ icr: '10', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '250.1' }).valid,
    ).toBe(false);
  });

  it('detects dirty state accurately including while clearing a field', () => {
    const saved = { icr: 10, cf: 40, target_bg: 110, max_auto_basal_rate: 6, body_weight_kg: 81.87 };
    expect(
      hasClinicalSettingsChanges(
        { icr: '10', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '81.87' },
        saved,
      ),
    ).toBe(false);
    expect(
      hasClinicalSettingsChanges(
        { icr: '8.5', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '81.87' },
        saved,
      ),
    ).toBe(true);
    expect(
      hasClinicalSettingsChanges(
        { icr: '', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '81.87' },
        saved,
      ),
    ).toBe(true);
    expect(
      hasClinicalSettingsChanges(
        { icr: '10', cf: '40', target_bg: '110', max_auto_basal_rate: '5.5', body_weight_kg: '81.87' },
        saved,
      ),
    ).toBe(true);
    expect(
      hasClinicalSettingsChanges(
        { icr: '10', cf: '40', target_bg: '110', max_auto_basal_rate: '6', body_weight_kg: '75.5' },
        saved,
      ),
    ).toBe(true);
  });
});
