// Colocated tests for the coherence hard-lock and post-hypo guard banner.
// Markup verified via renderToStaticMarkup + React.createElement (project convention).
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import OptimizeResultsPanel, { type OptimizeResultsData } from './OptimizeResultsPanel';
import { CoherenceLockNotice, PostHypoBanner } from './postHypoGuard';
import { isCoherenceBlocked, type PostHypoGuardInfo } from './postHypoGuardHelpers';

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

  it('disables Execute & Log and explains the lock when blocked', () => {
    const html = renderPanel(baseResults({ is_coherent: false, coherence_reason: 'Last BG check was 90 min ago' }));
    expect(executeButton(html)).toMatch(/disabled=""/);
    expect(html).toContain('data-locked="true"');
    expect(html).toContain('fresh BG reading');
    expect(html).toContain('data-testid="coherence-lock-notice"');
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
