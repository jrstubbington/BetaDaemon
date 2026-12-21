// @vitest-environment jsdom
// Safety guard: "Discover Physiology Now" must require an explicit confirmation
// before onCalibrate (CMA-ES, may replace champion multipliers) is invoked.
import React, { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PUMP_PROFILE } from '../../api';
import { DEFAULT_CLINICAL_SETTINGS, clinicalSettingsToDraft } from '../../utils/clinicalSettings';
import DiscoverConfirmDialog from '../shared/DiscoverConfirmDialog';
import PhysiologyTab from './PhysiologyTab';

const noop = () => {};

describe('Discover Physiology confirmation guard', () => {
  let container: HTMLDivElement;
  let root: Root;
  const onCalibrate = vi.fn();
  const onResetBaseline = vi.fn();

  const render = (overrides?: { isCalibrated?: boolean; withReset?: boolean }) =>
    act(async () => {
      const withReset = overrides?.withReset ?? true;
      root.render(
        React.createElement(PhysiologyTab, {
          physiologyData: overrides?.isCalibrated === undefined
            ? null
            : {
                is_calibrated: overrides.isCalibrated,
                insulin_sensitivity_multiplier: overrides.isCalibrated ? 0.75 : 1.0,
                gastric_emptying_multiplier: overrides.isCalibrated ? 0.5 : 1.0,
                egp_multiplier: overrides.isCalibrated ? 1.23 : 1.0,
                insulin_action_speed_multiplier: 1.0,
                carb_bioavailability_multiplier: 1.0,
                km0_multiplier: 1.0,
                ktr_multiplier: overrides.isCalibrated ? 1.12 : 1.0,
                discovered_cf: 32,
                discovered_icr: 7.5,
                peak_action_min: 52,
                coherence: { score: 96, rating: 'Excellent', flags: null, totalDivergence: 0 },
              },
          isLoading: false,
          isCalibrating: false,
          calibrationStatus: null,
          onCalibrate,
          onResetBaseline: withReset ? onResetBaseline : undefined,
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
        }),
      );
    });

  const button = (text: string) =>
    Array.from(container.querySelectorAll('button')).find((b) => b.textContent === text);

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    onCalibrate.mockReset();
    onResetBaseline.mockReset();
    container = document.createElement('div');
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
  });

  it('does not run discovery on the first click; it opens the confirmation instead', async () => {
    await render();
    expect(container.querySelector('[role="alertdialog"]')).toBeNull();
    await act(async () => { button('Discover Physiology Now')!.click(); });
    expect(onCalibrate).not.toHaveBeenCalled();
    const dialog = container.querySelector('[role="alertdialog"]');
    expect(dialog).not.toBeNull();
    expect(dialog!.textContent).toContain('CMA-ES');
    expect(dialog!.textContent).toContain('champion multipliers');
  });

  it('Cancel closes the dialog without calibrating', async () => {
    await render();
    await act(async () => { button('Discover Physiology Now')!.click(); });
    await act(async () => { button('Cancel')!.click(); });
    expect(onCalibrate).not.toHaveBeenCalled();
    expect(container.querySelector('[role="alertdialog"]')).toBeNull();
  });

  it('Run Discovery calls onCalibrate exactly once and closes the dialog', async () => {
    await render();
    await act(async () => { button('Discover Physiology Now')!.click(); });
    await act(async () => { button('Run Discovery')!.click(); });
    expect(onCalibrate).toHaveBeenCalledTimes(1);
    expect(container.querySelector('[role="alertdialog"]')).toBeNull();
  });

  it('adds a Devices sub-tab alongside Physiology and Notifications (>=44px targets)', async () => {
    await render();
    const tabs = Array.from(container.querySelectorAll('[role="tab"]')).map((t) => t.textContent);
    expect(tabs).toEqual(['Physiology', 'Devices', 'Notifications']);
    await act(async () => { (container.querySelectorAll('[role="tab"]')[1] as HTMLButtonElement).click(); });
    expect(container.querySelector('[data-testid="devices-panel"]')).not.toBeNull();
  });

  it('dialog renders nothing when closed and has ≥44px actions when open', () => {
    expect(renderToStaticMarkup(React.createElement(DiscoverConfirmDialog, { open: false, onConfirm: noop, onCancel: noop }))).toBe('');
    const html = renderToStaticMarkup(React.createElement(DiscoverConfirmDialog, { open: true, onConfirm: noop, onCancel: noop }));
    expect(html.match(/min-height:44px/g)).toHaveLength(2);
  });

  it('requires confirmation before Reset to Baseline invokes onResetBaseline', async () => {
    await render({ isCalibrated: true });
    const resetBtn = button('Reset to Baseline');
    expect(resetBtn).toBeDefined();
    expect(resetBtn!.disabled).toBe(false);

    await act(async () => { resetBtn!.click(); });
    expect(onResetBaseline).not.toHaveBeenCalled();
    expect(container.querySelector('[role="alertdialog"]')).not.toBeNull();

    await act(async () => { button('Cancel')!.click(); });
    expect(onResetBaseline).not.toHaveBeenCalled();
    expect(container.querySelector('[role="alertdialog"]')).toBeNull();

    await act(async () => { resetBtn!.click(); });
    await act(async () => { button('Confirm Reset')!.click(); });
    expect(onResetBaseline).toHaveBeenCalledTimes(1);
    expect(container.querySelector('[role="alertdialog"]')).toBeNull();
  });

  it('disables Reset to Baseline when already at population baseline', async () => {
    await render({ isCalibrated: false });
    const resetBtn = button('Reset to Baseline');
    expect(resetBtn).toBeDefined();
    expect(resetBtn!.disabled).toBe(true);
  });
});
