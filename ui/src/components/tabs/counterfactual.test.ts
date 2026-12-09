import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { CounterfactualMealRow, CounterfactualScorecardResponse, OptimizeChartPoint } from '../../types';
import {
  attachClinicalCurveToPoints,
  formatCounterfactualDelta,
  summarizeLiveCounterfactual,
} from '../optimize/counterfactualHelpers';
import { CounterfactualScorecardContent } from './CounterfactualTab';
import {
  filterMealsByOutcome,
  formatSignedDeltaMgdl,
  formatSignedDeltaPct,
  getComparisonCellLabels,
  getComparisonMethodBadge,
  summarizeSkippedMeals,
  winLossBarSegments,
} from './counterfactualTabHelpers';

const makeMealRow = (overrides: Partial<CounterfactualMealRow> = {}): CounterfactualMealRow => ({
  id: 1,
  meal_time: '2026-12-06T18:15:00Z',
  decision_time: '2026-12-06T18:00:00Z',
  meal_name: 'Chicken Bowl',
  carbs_g: 75,
  fat_g: 12,
  protein_g: 35,
  starting_bg: 135,
  starting_iob: 0.4,
  mode: 'cgm',
  actual_bolus_u: 7.8,
  recommended_bolus_u: 7.8,
  recommended_prebolus_min: 15,
  recommended_delayed_u: 2.3,
  clinical_bolus_u: 7.7,
  obs_count: 24,
  sample_count: 24,
  sparse_obs: false,
  comparison_method: 'cgm_matched',
  adherence_status: 'followed',
  actual_peak_bg: 154,
  clinical_peak_bg: 186,
  peak_delta_mg_dl: -32,
  actual_min_bg: 92,
  clinical_min_bg: 82,
  min_delta_mg_dl: 10,
  actual_tir_pct: 100,
  clinical_tir_pct: 79,
  tir_delta_pct: 21,
  hypo_avoided: false,
  hypo_incurred: false,
  outcome: 'win',
  outcome_reason: '+21.0% higher TIR',
  ...overrides,
});

const makeScorecard = (
  overrides: Partial<CounterfactualScorecardResponse> = {}
): CounterfactualScorecardResponse => ({
  days: 14,
  window_start: '2026-11-23T12:00:00Z',
  window_end: '2026-12-07T12:00:00Z',
  baseline_label: 'Model-Estimated Clinical Counterfactual',
  include_deviated: false,
  icr: 10,
  cf: 40,
  target_bg: 110,
  meals_evaluated: 3,
  avg_peak_delta_mg_dl: -18.5,
  avg_tir_delta_pct: 8.3,
  hypos_avoided: 1,
  wins: 1,
  ties: 1,
  losses: 1,
  skipped_excluded: 1,
  skipped_insufficient_bg: 2,
  skipped_no_state: 0,
  skipped_overlapping: 3,
  skipped_small_snack: 4,
  skipped_deviated: 2,
  skipped_unoptimized: 5,
  meals: [
    makeMealRow({ id: 1, meal_name: 'Chicken Bowl', outcome: 'win', hypo_avoided: true, clinical_min_bg: 64 }),
    makeMealRow({
      id: 2,
      meal_name: 'Oatmeal',
      outcome: 'tie',
      peak_delta_mg_dl: -4,
      tir_delta_pct: 0,
      outcome_reason: 'Equivalent glycemic outcome',
    }),
    makeMealRow({
      id: 3,
      meal_name: 'Bagel Snack',
      outcome: 'loss',
      actual_peak_bg: 214,
      clinical_peak_bg: 176,
      peak_delta_mg_dl: 38,
      actual_min_bg: 62,
      clinical_min_bg: 88,
      actual_tir_pct: 60,
      clinical_tir_pct: 88,
      tir_delta_pct: -28,
      hypo_incurred: true,
      outcome_reason: 'Actual hypo (<70 mg/dL); clinical stayed >=70',
    }),
  ],
  ...overrides,
});

describe('live pre-bolus counterfactual helpers', () => {
  it('computes summary deltas and exact Clinical Baseline label', () => {
    const optCurve = [140, 152, 160, 148, 125, 110];
    const cf = {
      bolus_u: 6.4,
      trajectory: [140, 175, 195, 170, 95, 65],
      peak_bg: 195,
      min_bg: 65,
      tir_pct: 50,
    };

    const summary = summarizeLiveCounterfactual(optCurve, cf);
    expect(summary).not.toBeNull();
    expect(summary!.bolusLabel).toBe('Clinical Baseline (6.4U upfront)');
    expect(summary!.optPeak).toBe(160);
    expect(summary!.optMin).toBe(110);
    expect(summary!.optTirPct).toBe(100);
    expect(summary!.peakDelta).toBe(-35);
    expect(summary!.nadirDelta).toBe(45);
    expect(summary!.tirDelta).toBe(50);
    expect(summary!.hypoAvoided).toBe(true);
    expect(summary!.hypoIncurred).toBe(false);
  });

  it('normalizes -0 deltas and returns null when counterfactual is missing', () => {
    expect(formatCounterfactualDelta(-0, ' mg/dL')).toBe('0.0 mg/dL');
    expect(formatCounterfactualDelta(12.34, '%')).toBe('+12.3%');
    expect(formatCounterfactualDelta(-8.45, ' mg/dL')).toBe('−8.5 mg/dL');
    expect(summarizeLiveCounterfactual([120, 130], null)).toBeNull();
    expect(summarizeLiveCounterfactual([], { bolus_u: 3, trajectory: [120], peak_bg: 120, min_bg: 120, tir_pct: 100 })).toBeNull();
  });

  it('attaches clinical_bg only at t >= 0 chart points', () => {
    const points: OptimizeChartPoint[] = [
      { time: -10, history_bg: 130 },
      { time: -5, history_bg: 135 },
      { time: 0, history_bg: 140, predicted_bg: 140 },
      { time: 5, predicted_bg: 148 },
      { time: 10, predicted_bg: 155 },
    ];
    const attached = attachClinicalCurveToPoints(points, [140, 152, 168]);
    expect(attached[0].clinical_bg).toBeUndefined();
    expect(attached[1].clinical_bg).toBeUndefined();
    expect(attached[2].clinical_bg).toBe(140);
    expect(attached[3].clinical_bg).toBe(152);
    expect(attached[4].clinical_bg).toBe(168);
  });
});

describe('retrospective counterfactual helpers', () => {
  it('formats signed deltas and normalizes negative zero', () => {
    expect(formatSignedDeltaMgdl(-0)).toBe('0.0');
    expect(formatSignedDeltaMgdl(-18.5)).toBe('−18.5');
    expect(formatSignedDeltaMgdl(12.2)).toBe('+12.2');
    expect(formatSignedDeltaMgdl(null)).toBe('—');
    expect(formatSignedDeltaPct(null)).toBe('—');
    expect(formatSignedDeltaPct(8.3)).toBe('+8.3%');
  });

  it('filters meals by outcome and computes win/tie/loss bar segments', () => {
    const meals = makeScorecard().meals;
    expect(filterMealsByOutcome(meals, 'all')).toHaveLength(3);
    expect(filterMealsByOutcome(meals, 'win').map((m) => m.meal_name)).toEqual(['Chicken Bowl']);
    expect(filterMealsByOutcome(meals, 'loss').map((m) => m.meal_name)).toEqual(['Bagel Snack']);
    const segs = winLossBarSegments(2, 1, 1);
    expect(segs.winPct).toBe(50);
    expect(segs.tiePct).toBe(25);
    expect(segs.lossPct).toBe(25);
  });

  it('builds method badges, cell labels, and skipped meal breakdown', () => {
    const cgmRow = makeMealRow({ comparison_method: 'cgm_matched', sample_count: 18, obs_count: 18 });
    expect(getComparisonMethodBadge(cgmRow)).toBe('Matched-Timestamp CGM (n=18)');
    expect(getComparisonCellLabels('cgm_matched').tir).toBe('0–4h TIR (CGM vs. Matched Clinical)');

    const odeRow = makeMealRow({ comparison_method: 'in_silico_ode', sample_count: 49, obs_count: 3, mode: 'fingerstick' });
    expect(getComparisonMethodBadge(odeRow)).toBe('In-Silico Delivered vs. Clinical Upfront');
    expect(getComparisonCellLabels('in_silico_ode').peak).toBe('Peak BG (Delivered ODE vs. Clinical)');

    const skipped = summarizeSkippedMeals(makeScorecard());
    expect(skipped.total).toBe(17);
    expect(skipped.summaryText).toContain('3 overlapping window');
    expect(skipped.summaryText).toContain('2 sparse (<3 BG)');
    expect(skipped.summaryText).toContain('4 small snack (<20g)');
    expect(skipped.summaryText).toContain('7 deviated/unoptimized');
    expect(skipped.summaryText).toContain('1 site leak/occlusion');
  });
});

describe('CounterfactualScorecardContent render', () => {
  it('labels Model-Estimated Clinical Counterfactual and renders wins, ties, and losses', () => {
    const html = renderToStaticMarkup(
      React.createElement(CounterfactualScorecardContent, {
        data: makeScorecard(),
        outcomeFilter: 'all',
        onOutcomeFilterChange: () => {},
      })
    );

    expect(html).toContain('Model-Estimated Clinical Counterfactual');
    expect(html).toContain('Matched-Timestamp');
    expect(html).toContain('In-Silico Delivered vs. Clinical Upfront');
    expect(html).toContain('1 Wins');
    expect(html).toContain('1 Ties');
    expect(html).toContain('1 Losses');
    expect(html).toContain('−18.5 mg/dL');
    expect(html).toContain('+8.3%');
    expect(html).toContain('Chicken Bowl');
    expect(html).toContain('Bagel Snack');
    expect(html).toContain('Clinical Beat BetaDaemon');
    expect(html).toContain('Actual hypo (&lt;70 mg/dL); clinical stayed &gt;=70');
    expect(html).toContain('3 overlapping window');
    expect(html).toContain('2 sparse (&lt;3 BG)');
    expect(html).toContain('4 small snack (&lt;20g)');
    expect(html).toContain('7 deviated/unoptimized');
  });

  it('renders In-Silico Delivered card labels and Deviated pill when present', () => {
    const html = renderToStaticMarkup(
      React.createElement(CounterfactualScorecardContent, {
        data: makeScorecard({
          include_deviated: true,
          meals_evaluated: 1,
          wins: 0,
          ties: 1,
          losses: 0,
          meals: [
            makeMealRow({
              id: 9,
              meal_name: 'Fingerstick Chili',
              mode: 'fingerstick',
              comparison_method: 'in_silico_ode',
              adherence_status: 'deviated',
              obs_count: 3,
              sample_count: 49,
              outcome: 'tie',
              outcome_reason: 'Equivalent glycemic outcome',
            }),
          ],
        }),
        outcomeFilter: 'all',
        onOutcomeFilterChange: () => {},
      })
    );

    expect(html).toContain('In-Silico Delivered vs. Clinical Upfront');
    expect(html).toContain('Peak BG (Delivered ODE vs. Clinical)');
    expect(html).toContain('0–4h TIR (Delivered ODE vs. Clinical)');
    expect(html).toContain('Deviated');
    expect(html).toContain('n=3 BG');
  });

  it('renders em-dash placeholders when no meals were evaluated', () => {
    const emptyHtml = renderToStaticMarkup(
      React.createElement(CounterfactualScorecardContent, {
        data: makeScorecard({
          meals_evaluated: 0,
          avg_peak_delta_mg_dl: null,
          avg_tir_delta_pct: null,
          hypos_avoided: 0,
          wins: 0,
          ties: 0,
          losses: 0,
          skipped_excluded: 0,
          skipped_insufficient_bg: 0,
          skipped_overlapping: 0,
          skipped_small_snack: 0,
          skipped_deviated: 0,
          skipped_unoptimized: 0,
          meals: [],
        }),
        outcomeFilter: 'all',
        onOutcomeFilterChange: () => {},
      })
    );

    expect(emptyHtml).toContain('No evaluated meals in the last 14 days');
    expect(emptyHtml).toContain('—');
  });
});
