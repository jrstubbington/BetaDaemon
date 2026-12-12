// Colocated rendering test for the Profile view's sub-tab navigation: the
// Web Push notification controls (moved out of the header bell popover) live
// behind the Notifications sub-tab alongside the physiology/clinical content.
// Markup is verified with renderToStaticMarkup + React.createElement
// (project convention — see SimulationSettingsModal.test.ts).
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { DEFAULT_PUMP_PROFILE } from '../../api';
import {
  DEFAULT_CLINICAL_SETTINGS,
  clinicalSettingsToDraft,
} from '../../utils/clinicalSettings';
import PhysiologyTab from './PhysiologyTab';

const noop = () => {};

function renderProfileTab(): string {
  return renderToStaticMarkup(
    React.createElement(PhysiologyTab, {
      physiologyData: null,
      isLoading: true,
      isCalibrating: false,
      calibrationStatus: null,
      onCalibrate: noop,
      onRefresh: noop,
      clinicalSettings: DEFAULT_CLINICAL_SETTINGS,
      clinicalDraft: clinicalSettingsToDraft(DEFAULT_CLINICAL_SETTINGS),
      isSavingClinicalSettings: false,
      clinicalSaveError: null,
      clinicalSavedNotice: false,
      onClinicalFieldChange: noop,
      onSaveClinicalSettings: noop,
      onResetClinicalSettings: noop,
      pumpProfile: DEFAULT_PUMP_PROFILE,
    })
  );
}

describe('PhysiologyTab profile sub-tab navigation', () => {
  it('offers Physiology and Notifications sub-tabs inside the Profile view', () => {
    const html = renderProfileTab();
    expect(html).toContain('role="tablist"');
    expect(html).toContain('Physiology');
    expect(html).toContain('Notifications');
    // The physiology sub-tab is active by default.
    expect(html).toContain('aria-selected="true"');
  });

  it('adds a Devices sub-tab alongside Physiology and Notifications (≥44px targets)', () => {
    const html = renderProfileTab();
    expect(html).toContain('Devices');
    expect(html.match(/role="tab"/g)).toHaveLength(3);
    expect(html.match(/min-height:44px/g)!.length).toBeGreaterThanOrEqual(3);
  });

  it('keeps the header bell popover out of the Profile view markup', () => {
    const html = renderProfileTab();
    expect(html).not.toContain('Bolus alerts');
  });
});
