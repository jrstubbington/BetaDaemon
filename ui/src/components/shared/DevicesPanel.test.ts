// @vitest-environment jsdom
// Colocated tests for Profile → Devices. Markup checks use renderToStaticMarkup
// (project convention); the save flow uses react-dom/client + act under jsdom
// with the network layer mocked.
import React, { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PUMP_PROFILE } from '../../api';
import type { DeviceHistoryItem, DevicesProfile, PumpProfile } from '../../types';

const api = vi.hoisted(() => ({
  fetchDevicesProfile: vi.fn(),
  fetchDevicesHistory: vi.fn(),
  saveDevicesProfile: vi.fn(),
}));

vi.mock('../../api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api')>()),
  ...api,
}));

import DevicesPanel from './DevicesPanel';

const TANDEM: PumpProfile = {
  ...DEFAULT_PUMP_PROFILE,
  name: 'tandem-t-slim',
  bolus_step_u: 0.01,
  formulation: { name: 'novolog', peak_min: 75, dia_min: 300 },
};

const devices = (over: Partial<DevicesProfile> = {}): DevicesProfile => ({
  pump_preset: 'omnipod-5',
  pump: { ...DEFAULT_PUMP_PROFILE, name: 'omnipod-5', bolus_step_u: 0.05 },
  formulation: 'fiasp',
  formulation_params: { name: 'fiasp', peak_min: 60, dia_min: 300 },
  sensor_preset_id: 'libre_2',
  sensor: { kind: 'cgm', provider: 'libre', cadence_min: 15, life_hours: 336, warmup_min: 60, tau_min: 9 },
  ...over,
});

const seedHistory: DeviceHistoryItem[] = [
  { id: 1, effective_from: '', pump_preset: 'omnipod-5', modality: 'patch_pump', formulation: 'fiasp', sensor_preset_id: 'libre_2', is_seed: true, active: true },
];

describe('DevicesPanel markup', () => {
  const html = renderToStaticMarkup(React.createElement(DevicesPanel, { pumpProfile: DEFAULT_PUMP_PROFILE }));

  it('renders every pump, formulation and sensor card', () => {
    for (const label of [
      'Omnipod 5', 'Tandem t:slim X2', 'MDI Pens', 'Default / Generic',
      'Fiasp', 'NovoLog', 'Humalog',
      'Dexcom G6', 'Dexcom G7', 'FreeStyle Libre 2', 'FreeStyle Libre 3', 'Medtronic Guardian', 'No CGM / Fingerstick',
    ]) {
      expect(html).toContain(label);
    }
    expect(html.match(/role="radiogroup"/g)).toHaveLength(3);
    expect(html.match(/role="radio"/g)).toHaveLength(4 + 3 + 6);
  });

  it('shows cadence, wear-life and onset/peak cue badges', () => {
    expect(html).toContain('Reads 15 min');
    expect(html).toContain('14 d wear');
    expect(html).toContain('10.5 / 15.5 d wear');
    expect(html).toContain('Peak ~60 min');
    expect(html).toContain('Peak ~75 min');
  });

  it('uses only inline SVG art (no external image URLs)', () => {
    expect(html).toContain('<svg');
    expect(html).not.toMatch(/<img\b/i);
    expect(html.replace(/xmlns="http:\/\/www\.w3\.org\/2000\/svg"/g, '')).not.toMatch(/https?:\/\//);
    expect(html).not.toMatch(/url\(/);
  });

  it('has an Effective From control defaulting to Now and keeps 44px touch targets', () => {
    expect(html).toContain('type="datetime-local"');
    expect(html).toContain('Effective from');
    expect(html).toContain('>Now<');
    expect(html).toContain('Save Device Change');
    expect(html).toContain('Device History');
    expect(html.match(/min-height:44px/g)!.length).toBeGreaterThanOrEqual(13 + 3);
  });
});

describe('DevicesPanel save flow', () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    api.fetchDevicesProfile.mockResolvedValue(devices());
    api.fetchDevicesHistory.mockResolvedValue(seedHistory);
    api.saveDevicesProfile.mockReset();
    container = document.createElement('div');
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
  });

  const flush = () => act(async () => { await Promise.resolve(); await Promise.resolve(); });
  const card = (label: string) =>
    Array.from(container.querySelectorAll<HTMLButtonElement>('[role="radio"]')).find((b) => b.textContent?.includes(label))!;

  it('saves a dated switch and pushes the new pump profile to the app', async () => {
    const onChange = vi.fn();
    api.saveDevicesProfile.mockResolvedValue(
      devices({
        pump_preset: 'tandem-t-slim', pump: TANDEM, formulation: 'novolog', sensor_preset_id: 'dexcom_g7',
      }),
    );
    await act(async () => { root.render(React.createElement(DevicesPanel, { pumpProfile: DEFAULT_PUMP_PROFILE, onPumpProfileChange: onChange })); });
    await flush();

    // Loaded selection reflects the server's active devices; nothing to save yet.
    expect(card('Omnipod 5').getAttribute('aria-checked')).toBe('true');
    const save = () => Array.from(container.querySelectorAll('button')).find((b) => b.textContent === 'Save Device Change')!;
    expect(save().disabled).toBe(true);

    await act(async () => { card('Tandem t:slim X2').click(); card('NovoLog').click(); card('Dexcom G7').click(); });
    expect(save().disabled).toBe(false);
    await act(async () => { save().click(); });
    await flush();

    expect(api.saveDevicesProfile).toHaveBeenCalledTimes(1);
    expect(api.saveDevicesProfile).toHaveBeenCalledWith({
      pump_preset: 'tandem-t-slim',
      formulation: 'novolog',
      sensor_preset_id: 'dexcom_g7',
      effective_from: undefined,
      notes: undefined,
    });
    expect(onChange).toHaveBeenCalledWith(TANDEM);
    expect(container.textContent).toContain('Saved');
    // History is re-fetched after the save.
    expect(api.fetchDevicesHistory.mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it('surfaces save errors without touching the app pump profile', async () => {
    const onChange = vi.fn();
    api.saveDevicesProfile.mockRejectedValue(new Error('boom'));
    await act(async () => { root.render(React.createElement(DevicesPanel, { pumpProfile: DEFAULT_PUMP_PROFILE, onPumpProfileChange: onChange })); });
    await flush();
    await act(async () => { card('MDI Pens').click(); });
    await act(async () => {
      Array.from(container.querySelectorAll('button')).find((b) => b.textContent === 'Save Device Change')!.click();
    });
    await flush();
    expect(onChange).not.toHaveBeenCalled();
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('boom');
  });

  it('lets the user switch Dexcom G7 between 10-day and 15-day wear and emits sensor metadata', async () => {
    const onSensorChange = vi.fn();
    const g715Meta = { kind: 'cgm', provider: 'dexcom', cadence_min: 5, life_hours: 372, warmup_min: 30, tau_min: 6 };
    api.saveDevicesProfile.mockResolvedValue(
      devices({ sensor_preset_id: 'dexcom_g7_15d', sensor: g715Meta }),
    );
    await act(async () => {
      root.render(React.createElement(DevicesPanel, { pumpProfile: DEFAULT_PUMP_PROFILE, onSensorMetaChange: onSensorChange }));
    });
    await flush();

    expect(container.querySelector('[data-testid="dexcom-g7-wear-selector"]')).toBeNull();
    await act(async () => { card('Dexcom G7').click(); });
    expect(container.querySelector('[data-testid="dexcom-g7-wear-selector"]')).not.toBeNull();
    expect(card('10-day sensor').getAttribute('aria-checked')).toBe('true');

    await act(async () => { card('15-day sensor').click(); });
    expect(card('15-day sensor').getAttribute('aria-checked')).toBe('true');
    expect(card('Dexcom G7').textContent).toContain('15.5 d wear');

    await act(async () => {
      Array.from(container.querySelectorAll('button')).find((b) => b.textContent === 'Save Device Change')!.click();
    });
    await flush();

    expect(api.saveDevicesProfile).toHaveBeenCalledWith({
      pump_preset: 'omnipod-5',
      formulation: 'fiasp',
      sensor_preset_id: 'dexcom_g7_15d',
      effective_from: undefined,
      notes: undefined,
    });
    expect(onSensorChange).toHaveBeenCalledWith(g715Meta);
  });

  it('restores saved dexcom_g7_15d with both card and 15-day selector checked and Save disabled', async () => {
    const g715Meta = { kind: 'cgm', provider: 'dexcom', cadence_min: 5, life_hours: 372, warmup_min: 30, tau_min: 6 };
    api.fetchDevicesProfile.mockResolvedValue(
      devices({ sensor_preset_id: 'dexcom_g7_15d', sensor: g715Meta }),
    );
    await act(async () => {
      root.render(React.createElement(DevicesPanel, { pumpProfile: DEFAULT_PUMP_PROFILE }));
    });
    await flush();

    expect(card('Dexcom G7').getAttribute('aria-checked')).toBe('true');
    expect(card('Dexcom G7').textContent).toContain('15.5 d wear');
    expect(card('15-day sensor').getAttribute('aria-checked')).toBe('true');
    const save = Array.from(container.querySelectorAll('button')).find((b) => b.textContent === 'Save Device Change')!;
    expect(save.disabled).toBe(true);
  });
});
