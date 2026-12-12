import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { DeviceHistoryItem } from '../../types';
import DeviceHistoryTimeline from './DeviceHistoryTimeline';

const base = {
  modality: 'patch_pump',
  is_seed: false,
  active: false,
} as const;

const items: DeviceHistoryItem[] = [
  { ...base, id: 1, is_seed: true, effective_from: '1970-01-01T00:00:00Z', pump_preset: 'omnipod-5', formulation: 'fiasp', sensor_preset_id: 'libre_2' },
  { ...base, id: 2, active: true, effective_from: '2026-06-01T08:00:00Z', pump_preset: 'tandem-t-slim', formulation: 'novolog', sensor_preset_id: 'dexcom_g7', notes: 'Moved to Tandem' },
];

const render = (list: DeviceHistoryItem[]) =>
  renderToStaticMarkup(React.createElement(DeviceHistoryTimeline, { items: list, now: new Date('2026-07-01T00:00:00Z') }));

describe('DeviceHistoryTimeline', () => {
  it('shows an empty state with no history', () => {
    const html = render([]);
    expect(html).toContain('Device History');
    expect(html).toContain('No device changes recorded yet.');
  });

  it('lists configurations newest first with switch notes and what changed', () => {
    const html = render(items);
    expect(html.indexOf('Tandem t:slim X2')).toBeLessThan(html.indexOf('Omnipod 5'));
    expect(html).toContain('NovoLog');
    expect(html).toContain('Dexcom G7');
    expect(html).toContain('Moved to Tandem');
    expect(html).toContain('Changed: Pump, Insulin, Sensor');
    expect(html).toContain('Initial configuration');
    expect(html).toContain('Active');
    expect(html).toContain('data-active="true"');
  });
});
