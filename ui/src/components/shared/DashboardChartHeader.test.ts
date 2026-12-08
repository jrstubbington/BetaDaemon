import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { DashboardChartHeader } from './DashboardChartHeader';
import {
  DEFAULT_DASHBOARD_CHART_VIEW,
  getDashboardChartSubtitle,
} from './dashboardChartPresentation';

describe('dashboardChartPresentation', () => {
  it('defaults to trajectory view and exposes distinct view subtitles', () => {
    expect(DEFAULT_DASHBOARD_CHART_VIEW).toBe('trajectory');
    expect(getDashboardChartSubtitle('trajectory')).toBe('Last 6 hours with projected trajectory');
    expect(getDashboardChartSubtitle('flux')).toBe('Carb absorption vs. insulin pull (-60m to +4h)');
  });
});

describe('DashboardChartHeader', () => {
  it('renders segmented toggle, compact Flux pill, and trajectory controls in default Trajectory view', () => {
    const html = renderToStaticMarkup(
      React.createElement(
        DashboardChartHeader,
        {
          view: DEFAULT_DASHBOARD_CHART_VIEW,
          onChangeView: () => {},
          hasFlux: true,
          fluxSummary: { leader: 'carbs' },
          timeZone: 'America/Chicago',
        },
        React.createElement('button', { type: 'button' }, 'Pure ODE')
      )
    );

    expect(html).toContain('Glucose Trajectory');
    expect(html).toContain('Last 6 hours with projected trajectory');
    expect(html).toContain('role="tablist"');
    expect(html).toContain('aria-selected="true" class="chart-view-toggle-btn active">Trajectory</button>');
    expect(html).toContain('aria-selected="false" class="chart-view-toggle-btn ">Flux Tug-of-War</button>');
    expect(html).toContain('flux-status-mini-pill tone-carbs');
    expect(html).toContain('Carb Surge');
    expect(html).toContain('Pure ODE');
  });

  it('selects Flux Tug-of-War tab, hides trajectory controls, and omits duplicate mini pill in flux view', () => {
    const html = renderToStaticMarkup(
      React.createElement(
        DashboardChartHeader,
        {
          view: 'flux',
          onChangeView: () => {},
          hasFlux: true,
          fluxSummary: { leader: 'insulin' },
          timeZone: 'America/Chicago',
        },
        React.createElement('button', { type: 'button' }, 'Show HR')
      )
    );

    expect(html).toContain('Carb absorption vs. insulin pull (-60m to +4h)');
    expect(html).toContain('aria-selected="false" class="chart-view-toggle-btn ">Trajectory</button>');
    expect(html).toContain('aria-selected="true" class="chart-view-toggle-btn active">Flux Tug-of-War</button>');
    expect(html).not.toContain('flux-status-mini-pill');
    expect(html).not.toContain('Show HR');
  });

  it('omits chart toggle and Flux pill when flux telemetry is unavailable', () => {
    const html = renderToStaticMarkup(
      React.createElement(DashboardChartHeader, {
        view: 'trajectory',
        onChangeView: () => {},
        hasFlux: false,
      })
    );

    expect(html).toContain('Glucose Trajectory');
    expect(html).not.toContain('role="tablist"');
    expect(html).not.toContain('Flux Tug-of-War');
  });
});
