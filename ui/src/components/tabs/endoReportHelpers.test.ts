import { describe, expect, it } from 'vitest';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import {
  computeSparklineLayout,
  formatDeltaBadge,
  formatMealDisplayName,
} from './endoReportHelpers';
import {
  AboutReportCallout,
  BestDayCard,
  DeltaBadgePill,
  EventSummaryStrip,
  TimeOfDayCard,
  WeekdayWeekendCard,
} from './EndoSummarySections';
import type {
  EndoBestDay,
  EndoEventSummary,
  EndoTimeOfDayBlock,
  EndoWeekdayWeekend,
} from '../../types';

describe('formatMealDisplayName', () => {
  it('cleans repeating decimals and trailing zeros in serving descriptions', () => {
    expect(formatMealDisplayName('Oatmeal (0.3333333333333333 servings)')).toBe(
      'Oatmeal (0.33 servings)',
    );
    expect(formatMealDisplayName('Greek Yogurt (1.5000000000000002 servings)')).toBe(
      'Greek Yogurt (1.5 servings)',
    );
    expect(formatMealDisplayName('Toast (2.00 servings)')).toBe('Toast (2 servings)');
    expect(formatMealDisplayName('Bagel (1.0000000000000002 servings)')).toBe(
      'Bagel (1 serving)',
    );
    expect(formatMealDisplayName('Spice (0.004 servings)')).toBe('Spice (0.004 servings)');
  });

  it('handles multi-component meals and Nx multipliers while leaving unrelated text intact', () => {
    expect(
      formatMealDisplayName('Pasta (0.6666666666666666 servings) + Sauce (1.00 servings)'),
    ).toBe('Pasta (0.67 servings) + Sauce (1 serving)');
    expect(formatMealDisplayName('0.3333333333333333x Pasta')).toBe('0.33x Pasta');
    expect(formatMealDisplayName('Sushi (16 rolls) + Chicken 250g')).toBe(
      'Sushi (16 rolls) + Chicken 250g',
    );
    expect(formatMealDisplayName('')).toBe('');
  });
});

describe('formatDeltaBadge', () => {
  it('formats signed values and polarity tones', () => {
    expect(
      formatDeltaBadge(4.24, { unit: '%', decimals: 1, polarity: 'higher_good' }),
    ).toEqual({ text: '+4.2%', tone: 'positive' });

    expect(
      formatDeltaBadge(-8.4, { unit: ' mg/dL', decimals: 0, polarity: 'lower_good' }),
    ).toEqual({ text: '-8 mg/dL', tone: 'positive' });

    expect(
      formatDeltaBadge(3.1, { unit: '%', decimals: 1, polarity: 'lower_good' }),
    ).toEqual({ text: '+3.1%', tone: 'negative' });

    expect(
      formatDeltaBadge(-1.2, { unit: 'U', decimals: 1, polarity: 'neutral' }),
    ).toEqual({ text: '-1.2U', tone: 'neutral' });
  });

  it('normalizes zero and handles nullish/non-finite deltas gracefully', () => {
    expect(
      formatDeltaBadge(-0.02, { unit: '%', decimals: 1, polarity: 'higher_good' }),
    ).toEqual({ text: '0.0%', tone: 'neutral' });

    expect(
      formatDeltaBadge(null, { unit: '%', decimals: 1, polarity: 'higher_good' }),
    ).toBeNull();
    expect(
      formatDeltaBadge(undefined, { unit: '%', decimals: 1, polarity: 'higher_good' }),
    ).toBeNull();
    expect(
      formatDeltaBadge(Number.NaN, { unit: '%', decimals: 1, polarity: 'higher_good' }),
    ).toBeNull();
  });
});

describe('computeSparklineLayout', () => {
  it('maps 24h trajectory points inside SVG bounds and orders 70-180 target band', () => {
    const layout = computeSparklineLayout([
      { hour: 2, minute_of_day: 120, value: 95, count: 12 },
      { hour: 12, minute_of_day: 720, value: 155, count: 12 },
      { hour: 20, minute_of_day: 1200, value: 118, count: 12 },
    ]);

    expect(layout.points).toHaveLength(3);
    expect(layout.points[0].x).toBeLessThan(layout.points[1].x);
    expect(layout.points[1].x).toBeLessThan(layout.points[2].x);
    expect(layout.y180).toBeLessThan(layout.y70);
    expect(layout.polyline.split(' ')).toHaveLength(3);
  });

  it('handles empty trajectory without throwing', () => {
    const layout = computeSparklineLayout([]);
    expect(layout.points).toEqual([]);
    expect(layout.polyline).toBe('');
  });
});

describe('Endo summary section rendering', () => {
  it('renders DeltaBadgePill, BestDayCard, EventSummaryStrip, TimeOfDayCard, and WeekdayWeekendCard', () => {
    const bestDay: EndoBestDay = {
      date: '2026-11-28',
      day_label: 'Sat, Nov 28',
      reading_count: 280,
      cgm_coverage_pct: 97.2,
      tir_pct: 91.4,
      mean_bg: 118,
      cv_pct: 19.8,
      total_carbs_g: 145,
      total_bolus_u: 14.5,
      total_basal_u: 24.0,
      total_insulin_u: 38.5,
      trajectory: [
        { hour: 0, minute_of_day: 30, value: 112, count: 12 },
        { hour: 12, minute_of_day: 750, value: 134, count: 12 },
        { hour: 22, minute_of_day: 1350, value: 109, count: 12 },
      ],
    };

    const events: EndoEventSummary = {
      low_70_count: 2,
      low_54_count: 1,
      high_250_count: 3,
      rebound_high_count: 1,
    };

    const tod: EndoTimeOfDayBlock[] = [
      { key: 'overnight', label: 'Overnight', time_range: '00:00–06:00', reading_count: 72, mean_bg: 112, tir_pct: 90, tar_pct: 6, tbr_pct: 4 },
      { key: 'morning', label: 'Morning', time_range: '06:00–12:00', reading_count: 0, mean_bg: 0, tir_pct: 0, tar_pct: 0, tbr_pct: 0 },
      { key: 'afternoon', label: 'Afternoon', time_range: '12:00–18:00', reading_count: 48, mean_bg: 148, tir_pct: 75, tar_pct: 25, tbr_pct: 0 },
      { key: 'evening', label: 'Evening', time_range: '18:00–24:00', reading_count: 48, mean_bg: 135, tir_pct: 80, tar_pct: 18, tbr_pct: 2 },
    ];

    const wknd: EndoWeekdayWeekend = {
      weekday: {
        window_days: 10,
        active_days: 10,
        reading_count: 2000,
        meal_count: 25,
        bolus_count: 30,
        tir_pct: 78.5,
        mean_bg: 138,
        avg_daily_carbs_g: 165,
        avg_daily_bolus_u: 15.2,
        avg_daily_basal_u: 24.0,
        avg_daily_insulin_u: 39.2,
      },
      weekend: {
        window_days: 4,
        active_days: 0,
        reading_count: 0,
        meal_count: 0,
        bolus_count: 0,
        tir_pct: 0,
        mean_bg: 0,
        avg_daily_carbs_g: 0,
        avg_daily_bolus_u: 0,
        avg_daily_basal_u: 0,
        avg_daily_insulin_u: 0,
      },
    };

    const html = renderToStaticMarkup(
      React.createElement(
        'div',
        null,
        React.createElement(DeltaBadgePill, {
          delta: 4.2,
          unit: '%',
          decimals: 1,
          polarity: 'higher_good',
        }),
        React.createElement(BestDayCard, { bestDay, theme: 'light' }),
        React.createElement(EventSummaryStrip, { events }),
        React.createElement(TimeOfDayCard, { blocks: tod }),
        React.createElement(WeekdayWeekendCard, { data: wknd }),
      ),
    );

    expect(html).toContain('+4.2%');
    expect(html).toContain('Best Glycemic Day');
    expect(html).toContain('91.4%');
    expect(html).toContain('Best Day 24-hour glucose sparkline');
    expect(html).toContain('Event &amp; Rebound Summary');
    expect(html).toContain('Rebound Highs');
    expect(html).toContain('Time-of-Day Breakdown');
    expect(html).toContain('No readings');
    expect(html).toContain('Weekday vs. Weekend Comparison');
    expect(html).toContain('78.5%');
    expect(html).toContain('—');
  });

  it('renders AboutReportCallout with exact clinician context copy and print card classes', () => {
    const html = renderToStaticMarkup(React.createElement(AboutReportCallout));
    expect(html).toContain('endo-print-card endo-about-callout');
    expect(html).toContain('About This Report (BetaDaemon)');
    expect(html).toContain(
      'Custom physiological digital twin built by the patient (a software engineer) to simulate personal glucose–insulin dynamics, macronutrient absorption delays (fat/protein/fiber), and extended-bolus timing—created because standard fixed ICR and 15-minute pre-bolus rules consistently caused early lows or delayed highs. Because meals and capillary fingersticks are logged here for real-time simulation rather than in the Omnipod PDM, this report supplements the standard pump download. All raw fingerstick readings, meal macros, and insulin doses are actual patient-recorded events; continuous TIR and trajectory curves are model-based estimates (calibrated ODE + EnKF) for personal pattern analysis and are not FDA-cleared CGM data.',
    );
  });
});
