// Colocated tests for the coherence hard-lock and post-hypo guard banner.
// Markup verified via renderToStaticMarkup + React.createElement (project convention).
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import OptimizeResultsPanel, { type OptimizeResultsData } from './OptimizeResultsPanel';
import { CoherenceLockNotice, CoherenceSoftWarningBanner, PostHypoBanner } from './postHypoGuard';
import {
  executeDisabledByCoherence,
  isCoherenceBlocked,
  type PostHypoGuardInfo,
} from './postHypoGuardHelpers';

const noop = () => {};

function baseResults(over: Partial<OptimizeResultsData> = {}): OptimizeResultsData {
  return {
    bolus_plan: { ImmediateUnits: 2, DelayedUnits: 1, DelayMin: 30, PreBolusMin: 10 },
    bg_curve: [120, 125, 130, 128, 120, 110],
    states: [],
    is_coherent: true,
    ...over,
  } as unknown as OptimizeResultsData;
}

function renderPanel(results: OptimizeResultsData): string {
  return renderToStaticMarkup(
    React.createElement(OptimizeResultsPanel, {
      results,
      parsedSchedule: null,
      executeOverride: {
        immediate: 2, preBolusMin: 10, delayed: 1, delayMin: 30,
        extendedUnits: 0, extendedStartMin: 0, extendedDurationMin: 0,
        followUpUnits: 0, followUpMin: 0,
      },
      setExecuteOverride: noop,
      formData: {
        name: 'Meal', carbs_g: 50, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0,
        glycemic_index: 50, infusion_site: 'Abdomen', model_type: 'stubbington',
        delivery_mode: 'split_bolus', enable_lstm: false,
      },
      optimizeMealComponents: [],
      foods: [],
      syncStatus: null,
      logbookSaving: false,
      setLogbookSaving: noop,
      chartData: [],
      currentState: undefined,
      currentTimeIndex: 0,
      setCurrentTimeIndex: noop,
      isPlaying: false,
      togglePlayback: noop,
      setIsPlaying: noop,
      playbackSpeed: 1,
      setPlaybackSpeed: noop,
      layoutView: 'split',
      setLayoutView: noop,
      diagramMode: 'anatomical',
      setDiagramMode: noop,
      theme: 'dark',
      renderDiagram: () => null,
      showNotification: noop,
    } as never)
  );
}

function executeButton(html: string): string {
  const m = html.match(/<button[^>]*>(?:(?!<\/button>).)*Execute &amp; Log<\/button>/s);
  expect(m).not.toBeNull();
  return m![0];
}

// The override label's ampersand is HTML-escaped in static markup, so the
// assertions below check ampersand-free fragments of it.
const ACK_LABEL_HEAD = 'Acknowledge low model coherence';
const ACK_LABEL_TAIL = 'log anyway';

const guard: PostHypoGuardInfo = {
  active: true,
  nadir_mg_dl: 35,
  rescue_carbs_deducted_g: 30,
  attenuation_factor: 0.5,
  reason: 'Rescue carbs excluded; coverage reduced.',
};

describe('MODEL COHERENCE BLOCKED hard-lock', () => {
  it('detects the blocked state only for is_coherent === false', () => {
    expect(isCoherenceBlocked({ is_coherent: false })).toBe(true);
    expect(isCoherenceBlocked({ is_coherent: true })).toBe(false);
    expect(isCoherenceBlocked({})).toBe(false);
  });

  it('gates Execute & Log behind an explicit acknowledgment instead of removing it when blocked', () => {
    const html = renderPanel(baseResults({ is_coherent: false, coherence_reason: 'Last BG check was 90 min ago' }));
    // Unacknowledged block: the button waits for the override toggle...
    expect(executeButton(html)).toMatch(/disabled=""/);
    expect(html).toContain('data-locked="true"');
    expect(html).toContain('data-testid="coherence-lock-notice"');
    // ...but the override toggle is rendered right in the notice, so logging
    // is always reachable (never hard-removed).
    expect(html).toContain('data-testid="coherence-ack-toggle"');
    expect(html).toContain(ACK_LABEL_HEAD);
    expect(html).toContain(ACK_LABEL_TAIL);
    expect(html).toContain('fresh fingerstick');
  });

  it('re-enables Execute & Log once the coherence block is acknowledged', () => {
    // Regression: a user with 6h RMSE > 35 mg/dL must still be able to log a
    // bolus via the explicit override — the block may gate, never disable.
    expect(executeDisabledByCoherence(true, false)).toBe(true);
    expect(executeDisabledByCoherence(true, true)).toBe(false);
    expect(executeDisabledByCoherence(false, false)).toBe(false);
    expect(executeDisabledByCoherence(false, true)).toBe(false);

    const acked = renderToStaticMarkup(
      React.createElement(CoherenceLockNotice, {
        reason: 'Model RMSE over the past 6 hours (48.2 mg/dL) exceeds the safety threshold of 35.0 mg/dL.',
        acknowledged: true,
        onAcknowledge: () => {},
      })
    );
    expect(acked).toContain('checked=""');
    expect(acked).toContain(ACK_LABEL_HEAD);
    expect(acked).toContain(ACK_LABEL_TAIL);
  });

  it('keeps Execute & Log enabled when coherent', () => {
    const html = renderPanel(baseResults());
    expect(executeButton(html)).not.toMatch(/disabled=""/);
    expect(html).not.toContain('data-locked="true"');
    expect(html).not.toContain('coherence-lock-notice');
  });

  it('lock notice includes the server reason', () => {
    const html = renderToStaticMarkup(React.createElement(CoherenceLockNotice, { reason: 'BG stale' }));
    expect(html).toContain('BG stale');
  });

  it('downgrades to a non-blocking soft warning when a fresh BG re-anchors the model', () => {
    // Regression: logging a fresh BG reading must resolve the deadlock — the
    // server reports is_coherent=true plus coherence_soft_warning, and the
    // panel keeps Execute & Log fully usable with only an amber advisory.
    const html = renderPanel(
      baseResults({
        is_coherent: true,
        coherence_soft_warning:
          'Model RMSE over the past 6 hours (48.2 mg/dL) exceeds the safety threshold of 35.0 mg/dL, but a fresh fingerstick within the last 30 minutes re-anchors the model.',
      })
    );
    expect(executeButton(html)).not.toMatch(/disabled=""/);
    expect(html).not.toContain('data-locked="true"');
    expect(html).not.toContain('coherence-lock-notice');
    expect(html).toContain('data-testid="coherence-soft-warning"');
    expect(html).toContain('re-anchors the model');
  });

  it('soft warning banner renders nothing without a warning', () => {
    expect(
      renderToStaticMarkup(React.createElement(CoherenceSoftWarningBanner, { warning: undefined }))
    ).toBe('');
    expect(renderToStaticMarkup(React.createElement(CoherenceSoftWarningBanner, { warning: '' }))).toBe('');
  });
});

describe('Post-hypo guard banner', () => {
  it('shows nadir, rescue carbs excluded and reason when active', () => {
    const html = renderToStaticMarkup(React.createElement(PostHypoBanner, { guard }));
    expect(html).toContain('data-testid="post-hypo-banner"');
    expect(html).toContain('35 mg/dL');
    expect(html).toContain('30 g');
    expect(html).toContain('50%');
    expect(html).toContain('Rescue carbs excluded; coverage reduced.');
  });

  it('shows the hold message when the floor forces 0 U', () => {
    const html = renderToStaticMarkup(
      React.createElement(PostHypoBanner, {
        guard: { ...guard, attenuation_factor: 0, rescue_carbs_deducted_g: 0, held: true },
      })
    );
    expect(html).toContain('held at 0 U');
  });

  it('renders nothing when inactive or absent', () => {
    expect(renderToStaticMarkup(React.createElement(PostHypoBanner, { guard: { ...guard, active: false } }))).toBe('');
    expect(renderToStaticMarkup(React.createElement(PostHypoBanner, { guard: undefined }))).toBe('');
  });

  it('is rendered in the results panel above the plan', () => {
    const html = renderPanel(baseResults({ post_hypo_guard: guard }));
    expect(html.indexOf('post-hypo-banner')).toBeGreaterThan(-1);
    expect(html.indexOf('post-hypo-banner')).toBeLessThan(html.indexOf('opt-plan-card'));
  });
});
