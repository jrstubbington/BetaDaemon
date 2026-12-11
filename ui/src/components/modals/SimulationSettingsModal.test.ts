// Colocated rendering/step tests for the profile-driven bolus inputs
// (provider/pump abstraction plan, step 2.11). The manual-bolus input's step
// attribute must reflect the active pump profile's bolus_step_u
// (0.1 default / 0.05 Omnipod 5 / 0.01 Tandem / 0.5 MDI pen) so thumb-friendly
// steppers land on deliverable doses. Markup is verified with
// renderToStaticMarkup + React.createElement (project convention — see
// DashboardChartHeader.test.ts); at 375–412px the modal is width-capped
// (maxWidth: 480px + responsive CSS) and the step values are short numeric
// strings, so narrow viewports are safe.
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import SimulationSettingsModal from './SimulationSettingsModal';

const noop = () => {};
const noopChange: React.ChangeEventHandler<HTMLInputElement | HTMLSelectElement> = () => {};

function renderManualBolusMarkup(bolusStep?: string): string {
  return renderToStaticMarkup(
    React.createElement(SimulationSettingsModal, {
      infusionSite: 'Abdomen',
      modelType: 'stubbington',
      simulateOnly: true,
      manualBolus: 2,
      enableLstm: true,
      onChange: noopChange,
      onClose: noop,
      ...(bolusStep !== undefined ? { bolusStep } : {}),
    })
  );
}

describe('SimulationSettingsModal manual bolus step attribute', () => {
  it('defaults to the historical 0.1 U step when no profile step is passed', () => {
    const html = renderManualBolusMarkup();
    expect(html).toContain('name="manual_bolus"');
    expect(html).toContain('step="0.1"');
  });

  it('renders the pump-profile increment per device class', () => {
    // default profile
    expect(renderManualBolusMarkup('0.1')).toContain('step="0.1"');
    // Omnipod 5 (pkg/delivery Omnipod5: 0.05 U)
    expect(renderManualBolusMarkup('0.05')).toContain('step="0.05"');
    // Tandem t:slim (pkg/delivery TandemTSlim: 0.01 U)
    expect(renderManualBolusMarkup('0.01')).toContain('step="0.01"');
    // MDI pen (pkg/delivery MDI: 0.5 U)
    expect(renderManualBolusMarkup('0.5')).toContain('step="0.5"');
  });

  it('keeps exactly one manual-bolus input per render', () => {
    const html = renderManualBolusMarkup('0.05');
    expect(html.split('name="manual_bolus"').length - 1).toBe(1);
  });
});
