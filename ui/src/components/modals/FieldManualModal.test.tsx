import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import FieldManualModal from './FieldManualModal';
import {
  CHART_BG_MAX,
  CHART_BG_MIN,
  ENGINE_LOOPS,
  FIELD_MANUAL_CHAPTERS,
  GLUCOSE_CHART_GEO,
  SANDBOX_MEALS,
  SANDBOX_MEAL_ORDER,
  buildAreaPath,
  buildLinePath,
  type FieldManualChapterId,
} from './fieldManualData';

const noop = () => {};

function renderChapter(chapter: FieldManualChapterId, initialShowFluxes = false): string {
  return renderToStaticMarkup(
    React.createElement(FieldManualModal, {
      initialChapter: chapter,
      initialShowFluxes,
      onClose: noop,
      onOpenQuickSetup: noop,
      onOpenFoodLibrary: noop,
      onLogSiteChange: noop,
      onOpenProfile: noop,
    }),
  );
}

describe('fieldManualData', () => {
  it('defines 4 visual chapters and 4 engine loops', () => {
    expect(FIELD_MANUAL_CHAPTERS.map((c) => c.id)).toEqual([
      'sandbox',
      'engine',
      'forecast',
      'logging',
    ]);
    expect(ENGINE_LOOPS.map((l) => l.id)).toEqual(['gut', 'liver', 'insulin', 'enkf']);
  });

  it('maintains valid glucose band and flux invariants across all 3 preset meals', () => {
    for (const id of SANDBOX_MEAL_ORDER) {
      const meal = SANDBOX_MEALS[id];
      for (const mode of ['standard', 'betadaemon'] as const) {
        const sc = meal.modes[mode];
        expect(sc.points.length).toBeGreaterThan(20);
        for (const pt of sc.points) {
          expect(pt.p10).toBeLessThanOrEqual(pt.p50);
          expect(pt.p50).toBeLessThanOrEqual(pt.p90);
          expect(pt.ra).toBeGreaterThanOrEqual(0);
          expect(pt.xAction).toBeGreaterThanOrEqual(0);
        }
      }
    }

    // Pizza demonstrates the classic early crash under flat upfront bolus vs smooth BetaDaemon wave.
    expect(SANDBOX_MEALS.pizza.modes.standard.nadirBg).toBeLessThan(70);
    expect(SANDBOX_MEALS.pizza.modes.betadaemon.minP10).toBeGreaterThanOrEqual(70);
    expect(SANDBOX_MEALS.cereal.modes.betadaemon.peakBg).toBeLessThan(
      SANDBOX_MEALS.cereal.modes.standard.peakBg,
    );
    expect(SANDBOX_MEALS.steak.modes.betadaemon.peakBg).toBeLessThan(
      SANDBOX_MEALS.steak.modes.standard.peakBg,
    );
  });

  it('generates valid SVG line and area paths with finite coordinates', () => {
    const pts = SANDBOX_MEALS.pizza.modes.betadaemon.points;
    const line = buildLinePath(pts, (p) => p.p50, CHART_BG_MIN, CHART_BG_MAX, GLUCOSE_CHART_GEO);
    const area = buildAreaPath(pts, (p) => p.p10, (p) => p.p90, CHART_BG_MIN, CHART_BG_MAX, GLUCOSE_CHART_GEO);
    expect(line.startsWith('M')).toBe(true);
    expect(area.endsWith('Z')).toBe(true);
    expect(line).not.toContain('NaN');
    expect(area).not.toContain('NaN');
  });
});

describe('FieldManualModal rendering', () => {
  it('renders Chapter 1 Interactive Meal Sandbox with presets, toggle, and optional fluxes', () => {
    const html = renderChapter('sandbox', true);
    expect(html).toContain('High-Fat Pizza');
    expect(html).toContain('Sugary Cereal / Smoothie');
    expect(html).toContain('Steak &amp; Potatoes');
    expect(html).toContain('Standard Carb Ratio (Upfront)');
    expect(html).toContain('BetaDaemon Optimizer (Split / Wave)');
    expect(html).toContain('Show Underlying Fluxes');
    expect(html).toContain('Nutrient Absorption (Ra)');
    expect(html).toContain('Active Insulin Action (X)');
    expect(html).not.toContain('preserveAspectRatio="none"');
  });

  it('renders Chapter 2 Interactive Visual Engine Map with Under the Hood disclosure', () => {
    const html = renderChapter('engine');
    expect(html).toContain('Gut &amp; Food Matrix');
    expect(html).toContain('Liver');
    expect(html).toContain('Insulin');
    expect(html).toContain('Live Filter');
    expect(html).toContain('Under the Hood (Technical Specs)');
    expect(html).not.toContain('preserveAspectRatio="none"');
  });

  it('renders Chapter 3 Forecast Anatomy, schedules, and Live ISM Drift scale', () => {
    const html = renderChapter('forecast');
    expect(html).toContain('Teal Line (P50)');
    expect(html).toContain('Shaded Floor (P10 ≥ 70 mg/dL)');
    expect(html).toContain('Pre-Bolus');
    expect(html).toContain('Split Bolus');
    expect(html).toContain('Extended Wave');
    expect(html).toContain('Live ISM Drift');
    expect(html).not.toContain('preserveAspectRatio="none"');
  });

  it('renders Chapter 4 Field Logging priority matrix and jump buttons', () => {
    const html = renderChapter('logging');
    expect(html).toContain('High-Impact Inputs');
    expect(html).toContain('Automatic / Optional Signals');
    expect(html).toContain('Open Food Library');
    expect(html).toContain('Log Site Change');
    expect(html).toContain('Open Profile');
  });
});
