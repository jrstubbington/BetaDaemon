import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { FluxPoint, FluxSummary } from '../../types';
import { FluxTugOfWarChart } from './FluxTugOfWarChart';
import {
  buildFluxCallout,
  buildFluxChartSeries,
  buildFluxTicks,
  computeFluxAxisDomain,
  findCrossoverOffset,
  formatFluxOffset,
  formatSignedFluxRate,
} from './fluxTugOfWarPresentation';

describe('fluxTugOfWarPresentation', () => {
  it('formats offsets and signed flux rates cleanly', () => {
    expect(formatFluxOffset(0)).toBe('NOW');
    expect(formatFluxOffset(-30)).toBe('-30m');
    expect(formatFluxOffset(15)).toBe('+15m');
    expect(formatFluxOffset(60)).toBe('+1h');
    expect(formatFluxOffset(90)).toBe('+1h 30m');

    expect(formatSignedFluxRate(0)).toBe('0.00');
    expect(formatSignedFluxRate(0.002)).toBe('0.00');
    expect(formatSignedFluxRate(1.25)).toBe('+1.25');
    expect(formatSignedFluxRate(-0.8)).toBe('-0.80');
  });

  it('maps timeline entries into mirrored chart rows sorted by offset_min', () => {
    const timeline: FluxPoint[] = [
      {
        timestamp: '2026-12-08T04:15:00Z',
        offset_min: 15,
        carb_pull_mg_dl_min: 1.4,
        insulin_pull_mg_dl_min: 0.6,
        net_flux_mg_dl_min: 0.8,
      },
      {
        timestamp: '2026-12-08T03:45:00Z',
        offset_min: -15,
        carb_pull_mg_dl_min: -0.2,
        insulin_pull_mg_dl_min: 0.9,
        net_flux_mg_dl_min: -0.9,
      },
    ];

    const rows = buildFluxChartSeries(timeline, 'America/Chicago');
    expect(rows).toHaveLength(2);
    expect(rows[0].offsetMin).toBe(-15);
    expect(rows[0].carbUp).toBe(0);
    expect(rows[0].insulinDown).toBe(-0.9);
    expect(rows[0].netFlux).toBe(-0.9);

    expect(rows[1].offsetMin).toBe(15);
    expect(rows[1].carbUp).toBe(1.4);
    expect(rows[1].insulinDown).toBe(-0.6);
    expect(rows[1].timeLabel).toBe('10:15 PM');
  });

  it('computes symmetric y-axis domain with 0.5 floor and clean ticks', () => {
    expect(computeFluxAxisDomain([])).toEqual([-0.5, 0.5]);

    const rows = buildFluxChartSeries([
      {
        timestamp: '2026-12-08T03:00:00Z',
        offset_min: -60,
        carb_pull_mg_dl_min: 0.1,
        insulin_pull_mg_dl_min: 0.1,
        net_flux_mg_dl_min: 0,
      },
      {
        timestamp: '2026-12-08T04:00:00Z',
        offset_min: 0,
        carb_pull_mg_dl_min: 1.6,
        insulin_pull_mg_dl_min: 0.5,
        net_flux_mg_dl_min: 1.1,
      },
      {
        timestamp: '2026-12-08T08:00:00Z',
        offset_min: 240,
        carb_pull_mg_dl_min: 0.2,
        insulin_pull_mg_dl_min: 0.2,
        net_flux_mg_dl_min: 0,
      },
    ]);

    expect(computeFluxAxisDomain(rows)).toEqual([-2, 2]);
    expect(buildFluxTicks(rows)).toEqual([-60, 0, 60, 120, 180, 240]);
  });

  it('builds accurate callouts for quiet, insulin-leading, carb-surge, and crossover states', () => {
    expect(buildFluxCallout(undefined, undefined, 'America/Chicago')).toEqual({
      text: 'Balanced — minimal active flux',
      leaderLabel: 'Balanced',
      toneClass: 'tone-balanced',
    });

    const insulinCrossover: FluxSummary = {
      leader: 'insulin',
      crossover_at: '2026-12-08T04:40:00Z', // 10:40 PM CST
    };
    expect(buildFluxCallout(insulinCrossover, undefined, 'America/Chicago')).toEqual({
      text: 'Insulin leading now · Carbs overtake at ~10:40 PM',
      leaderLabel: 'Insulin Lead',
      toneClass: 'tone-insulin',
    });

    const carbCrossover: FluxSummary = {
      leader: 'carbs',
      crossover_at: '2026-12-08T05:15:00Z', // 11:15 PM CST
    };
    expect(buildFluxCallout(carbCrossover, undefined, 'America/Chicago')).toEqual({
      text: 'Carbs leading now · Insulin overtakes at ~11:15 PM',
      leaderLabel: 'Carb Surge',
      toneClass: 'tone-carbs',
    });

    const insulinPeakOnly: FluxSummary = {
      leader: 'insulin',
      peak_insulin_at: '2026-12-08T04:25:00Z', // 10:25 PM CST
    };
    expect(buildFluxCallout(insulinPeakOnly, undefined, 'America/Chicago')).toEqual({
      text: 'Insulin leading now · Peaks ~10:25 PM',
      leaderLabel: 'Insulin Lead',
      toneClass: 'tone-insulin',
    });

    const balancedToCarbsTimeline: FluxPoint[] = [
      {
        timestamp: '2026-12-08T04:00:00Z',
        offset_min: 0,
        carb_pull_mg_dl_min: 0.05,
        insulin_pull_mg_dl_min: 0.04,
        net_flux_mg_dl_min: 0.01,
      },
      {
        timestamp: '2026-12-08T04:30:00Z',
        offset_min: 30,
        carb_pull_mg_dl_min: 0.9,
        insulin_pull_mg_dl_min: 0.2,
        net_flux_mg_dl_min: 0.7,
      },
    ];
    expect(
      buildFluxCallout(
        { leader: 'balanced', crossover_at: '2026-12-08T04:30:00Z' },
        balancedToCarbsTimeline,
        'America/Chicago'
      )
    ).toEqual({
      text: 'Balanced now · Carbs take lead at ~10:30 PM',
      leaderLabel: 'Balanced',
      toneClass: 'tone-balanced',
    });
  });

  it('locates crossover offset for future points only', () => {
    const rows = buildFluxChartSeries([
      {
        timestamp: '2026-12-08T04:00:00Z',
        offset_min: 0,
        carb_pull_mg_dl_min: 0.2,
        insulin_pull_mg_dl_min: 0.8,
        net_flux_mg_dl_min: -0.6,
      },
      {
        timestamp: '2026-12-08T04:40:00Z',
        offset_min: 40,
        carb_pull_mg_dl_min: 0.9,
        insulin_pull_mg_dl_min: 0.6,
        net_flux_mg_dl_min: 0.3,
      },
    ]);
    expect(findCrossoverOffset(rows, '2026-12-08T04:40:00Z')).toBe(40);
    expect(findCrossoverOffset(rows, '2026-12-08T04:00:00Z')).toBeNull();
  });
});

describe('FluxTugOfWarChart', () => {
  it('renders a clean empty state when timeline is omitted or empty', () => {
    const html = renderToStaticMarkup(
      React.createElement(FluxTugOfWarChart, {
        timeline: [],
        summary: { leader: 'balanced' },
      })
    );
    expect(html).toContain('Flux Tug-of-War');
    expect(html).toContain('Balanced — minimal active flux');
    expect(html).toContain('No active flux projection yet');
  });

  it('renders balanced state with legend and chart container', () => {
    const html = renderToStaticMarkup(
      React.createElement(FluxTugOfWarChart, {
        timeline: [
          {
            timestamp: '2026-12-08T04:00:00Z',
            offset_min: 0,
            carb_pull_mg_dl_min: 0,
            insulin_pull_mg_dl_min: 0.02,
            net_flux_mg_dl_min: -0.02,
          },
        ],
        summary: { leader: 'balanced' },
        timeZone: 'America/Chicago',
      })
    );
    expect(html).toContain('tone-balanced');
    expect(html).toContain('Balanced — minimal active flux');
    expect(html).toContain('+Carb');
    expect(html).toContain('-Insulin');
    expect(html).toContain('Net');
  });

  it('renders insulin-leading tug-of-war with crossover callout and peak chips', () => {
    const html = renderToStaticMarkup(
      React.createElement(FluxTugOfWarChart, {
        timeline: [
          {
            timestamp: '2026-12-08T04:00:00Z',
            offset_min: 0,
            carb_pull_mg_dl_min: 0.2,
            insulin_pull_mg_dl_min: 1.1,
            net_flux_mg_dl_min: -0.9,
          },
          {
            timestamp: '2026-12-08T04:40:00Z',
            offset_min: 40,
            carb_pull_mg_dl_min: 1.2,
            insulin_pull_mg_dl_min: 0.8,
            net_flux_mg_dl_min: 0.4,
          },
        ],
        summary: {
          leader: 'insulin',
          crossover_at: '2026-12-08T04:40:00Z',
          peak_carb_at: '2026-12-08T05:10:00Z',
          peak_insulin_at: '2026-12-08T04:15:00Z',
        },
        timeZone: 'America/Chicago',
      })
    );

    expect(html).toContain('tone-insulin');
    expect(html).toContain('Insulin leading now · Carbs overtake at ~10:40 PM');
    expect(html).toContain('Peak Carbs ~11:10 PM');
    expect(html).toContain('Peak Insulin ~10:15 PM');
  });

  it('renders embedded mode without outer glass-panel card chrome or duplicate heading', () => {
    const html = renderToStaticMarkup(
      React.createElement(FluxTugOfWarChart, {
        embedded: true,
        timeline: [
          {
            timestamp: '2026-12-08T04:00:00Z',
            offset_min: 0,
            carb_pull_mg_dl_min: 1.5,
            insulin_pull_mg_dl_min: 0.4,
            net_flux_mg_dl_min: 1.1,
          },
        ],
        summary: {
          leader: 'carbs',
          crossover_at: '2026-12-08T05:15:00Z',
          peak_carb_at: '2026-12-08T04:20:00Z',
        },
        timeZone: 'America/Chicago',
      })
    );

    expect(html).toContain('flux-tug-embedded');
    expect(html).not.toContain('flux-tug-card glass-panel');
    expect(html).not.toContain('<h3>Flux Tug-of-War</h3>');
    expect(html).toContain('Carb Surge');
    expect(html).toContain('+Carb');
    expect(html).toContain('-Insulin');
    expect(html).toContain('Peak Carbs ~10:20 PM');
  });
});
