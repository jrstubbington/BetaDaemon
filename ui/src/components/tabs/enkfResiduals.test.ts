import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { EnKFResidualBreakdownResponse, MLStatusResponse } from '../../types';
import {
  EnKFResidualBreakdownContent,
  ResidualLSTMStatusCard,
} from './EnKFResidualsTab';
import {
  formatMetricMgdl,
  formatSignedResidual,
  mlSidecarBadge,
  residualColorFor,
  residualToneFor,
  sparseNoticeText,
} from './enkfResidualsHelpers';

const makeResiduals = (
  overrides: Partial<EnKFResidualBreakdownResponse> = {}
): EnKFResidualBreakdownResponse => ({
  days: 14,
  window_start: '2026-11-23T12:00:00Z',
  window_end: '2026-12-07T12:00:00Z',
  total_observations: 120,
  cgm_observations: 120,
  fingerstick_observations: 0,
  excluded_count: 2,
  cgm_coverage_pct: 92.4,
  data_mode: 'cgm',
  sparse_data: false,
  overall: {
    key: 'overall',
    label: 'All Observations',
    n: 120,
    mean_residual_mgdl: 4.2,
    rmse_mgdl: 15.8,
    mae_mgdl: 11.3,
    low_sample: false,
  },
  by_bolus_size_timing: [
    {
      size_key: 'small',
      size_label: 'Small (<4U)',
      early: {
        key: 'small_early',
        label: 'Small (<4U) · Early',
        sublabel: '0–90m',
        n: 14,
        mean_residual_mgdl: 9.5,
        rmse_mgdl: 14.1,
        mae_mgdl: 10.2,
        low_sample: false,
      },
      mid_late: {
        key: 'small_mid_late',
        label: 'Small (<4U) · Mid-to-Late',
        sublabel: '90–240m',
        n: 18,
        mean_residual_mgdl: -3.2,
        rmse_mgdl: 12.0,
        mae_mgdl: 9.1,
        low_sample: false,
      },
    },
    {
      size_key: 'medium',
      size_label: 'Medium (4–8U)',
      early: {
        key: 'medium_early',
        label: 'Medium (4–8U) · Early',
        sublabel: '0–90m',
        n: 22,
        mean_residual_mgdl: 21.4,
        rmse_mgdl: 24.5,
        mae_mgdl: 19.0,
        low_sample: false,
      },
      mid_late: {
        key: 'medium_mid_late',
        label: 'Medium (4–8U) · Mid-to-Late',
        sublabel: '90–240m',
        n: 20,
        mean_residual_mgdl: -12.6,
        rmse_mgdl: 17.8,
        mae_mgdl: 14.0,
        low_sample: false,
      },
    },
    {
      size_key: 'large',
      size_label: 'Large (>8U)',
      early: {
        key: 'large_early',
        label: 'Large (>8U) · Early',
        sublabel: '0–90m',
        n: 3,
        mean_residual_mgdl: 25.0,
        rmse_mgdl: 28.4,
        mae_mgdl: 22.1,
        low_sample: true,
      },
      mid_late: {
        key: 'large_mid_late',
        label: 'Large (>8U) · Mid-to-Late',
        sublabel: '90–240m',
        n: 0,
        mean_residual_mgdl: null,
        rmse_mgdl: null,
        mae_mgdl: null,
        low_sample: true,
      },
    },
  ],
  by_time_of_day: [
    {
      key: 'overnight',
      label: 'Overnight',
      sublabel: '00:00–06:00',
      n: 30,
      mean_residual_mgdl: -2.1,
      rmse_mgdl: 10.4,
      mae_mgdl: 8.2,
      low_sample: false,
    },
    {
      key: 'morning',
      label: 'Morning',
      sublabel: '06:00–12:00',
      n: 32,
      mean_residual_mgdl: 11.2,
      rmse_mgdl: 18.6,
      mae_mgdl: 14.1,
      low_sample: false,
    },
    {
      key: 'afternoon',
      label: 'Afternoon',
      sublabel: '12:00–18:00',
      n: 28,
      mean_residual_mgdl: 3.0,
      rmse_mgdl: 13.5,
      mae_mgdl: 9.8,
      low_sample: false,
    },
    {
      key: 'evening',
      label: 'Evening',
      sublabel: '18:00–24:00',
      n: 30,
      mean_residual_mgdl: -8.4,
      rmse_mgdl: 15.2,
      mae_mgdl: 11.9,
      low_sample: false,
    },
  ],
  by_pod_site_age: [
    {
      key: '0_24h',
      label: '0–24h',
      sublabel: 'Fresh site',
      n: 40,
      mean_residual_mgdl: -1.5,
      rmse_mgdl: 12.1,
      mae_mgdl: 9.0,
      low_sample: false,
    },
    {
      key: '24_48h',
      label: '24–48h',
      sublabel: 'Mid wear',
      n: 45,
      mean_residual_mgdl: 3.4,
      rmse_mgdl: 14.3,
      mae_mgdl: 10.7,
      low_sample: false,
    },
    {
      key: 'gt_48h',
      label: '>48h',
      sublabel: 'Aging site',
      n: 35,
      mean_residual_mgdl: 14.8,
      rmse_mgdl: 20.1,
      mae_mgdl: 16.2,
      low_sample: false,
    },
  ],
  unattributed_pod_age: 0,
  ...overrides,
});

const makeMLStatus = (overrides: Partial<MLStatusResponse> = {}): MLStatusResponse => ({
  sidecar_reachable: true,
  sidecar_status: 'healthy',
  model_loaded: true,
  checkpoint_exists: true,
  checkpoint_path: '/data/models/model.pt',
  model_dir: '/data/models',
  checkpoint_updated_at: '2026-12-06T21:08:00Z',
  last_trained_at: '2026-12-06T21:08:00Z',
  eligible_training_windows: 24,
  min_windows_to_train: 2,
  lookback_days: 28,
  longest_continuous_hours: 14.5,
  training_ready: true,
  ...overrides,
});

describe('enkfResidualsHelpers', () => {
  it('formats signed residuals and normalizes -0.0 and null', () => {
    expect(formatSignedResidual(12.36)).toBe('+12.4');
    expect(formatSignedResidual(-0.04)).toBe('0.0');
    expect(formatSignedResidual(-8.12)).toBe('-8.1');
    expect(formatSignedResidual(null)).toBe('—');
    expect(formatMetricMgdl(null)).toBe('—');
    expect(formatMetricMgdl(18.24)).toBe('18.2');
  });

  it('assigns semantic residual tones and colors', () => {
    expect(residualToneFor(null, 0)).toBe('empty');
    expect(residualToneFor(5.5, 10)).toBe('neutral');
    expect(residualToneFor(12.0, 10)).toBe('positive-mild');
    expect(residualToneFor(22.0, 10)).toBe('positive-high');
    expect(residualToneFor(-10.0, 10)).toBe('negative-mild');
    expect(residualToneFor(-25.0, 10)).toBe('negative-high');
    expect(residualColorFor('positive-high')).toBe('#ef4444');
    expect(residualColorFor('neutral')).toBe('#10b981');
  });

  it('produces sparse notice only when sparse_data is true', () => {
    expect(sparseNoticeText(makeResiduals({ sparse_data: false }))).toBeNull();
    expect(
      sparseNoticeText(
        makeResiduals({
          sparse_data: true,
          data_mode: 'fingerstick',
          fingerstick_observations: 6,
          cgm_coverage_pct: 0,
        })
      )
    ).toContain('Sparse fingerstick data');
    expect(
      sparseNoticeText(
        makeResiduals({
          sparse_data: true,
          data_mode: 'empty',
          total_observations: 0,
        })
      )
    ).toContain('No paired EnKF observations');
  });

  it('derives ML sidecar badges cleanly', () => {
    expect(mlSidecarBadge(makeMLStatus())).toEqual({ label: 'Online · Trained', tone: 'ok' });
    expect(
      mlSidecarBadge(makeMLStatus({ model_loaded: false, checkpoint_exists: false }))
    ).toEqual({ label: 'Online · Awaiting Data', tone: 'warn' });
    expect(mlSidecarBadge(makeMLStatus({ sidecar_reachable: false }))).toEqual({
      label: 'Offline',
      tone: 'offline',
    });
  });
});

describe('EnKFResidualsTab rendering', () => {
  it('renders ResidualLSTMStatusCard across trained, awaiting-data, and offline states', () => {
    const trainedHtml = renderToStaticMarkup(
      React.createElement(ResidualLSTMStatusCard, { status: makeMLStatus() })
    );
    expect(trainedHtml).toContain('Residual LSTM Status');
    expect(trainedHtml).toContain('Online · Trained');
    expect(trainedHtml).toContain('/data/models');
    expect(trainedHtml).toContain('24');
    expect(trainedHtml).toContain('min 2');

    const offlineHtml = renderToStaticMarkup(
      React.createElement(ResidualLSTMStatusCard, {
        status: makeMLStatus({
          sidecar_reachable: false,
          sidecar_status: 'offline',
          sidecar_error: 'dial tcp 127.0.0.1:8000: connection refused',
          model_loaded: false,
          checkpoint_exists: false,
          eligible_training_windows: 0,
          longest_continuous_hours: 0.5,
          last_trained_at: null,
          checkpoint_updated_at: null,
        }),
      })
    );
    expect(offlineHtml).toContain('Offline');
    expect(offlineHtml).toContain('Unreachable');
    expect(offlineHtml).toContain('Longest streak: 0.5h');
    expect(offlineHtml).toContain('Never');
  });

  it('renders sparse fingerstick breakdown with low-n badges and em-dash empty buckets', () => {
    const html = renderToStaticMarkup(
      React.createElement(EnKFResidualBreakdownContent, {
        data: makeResiduals({
          sparse_data: true,
          data_mode: 'fingerstick',
          total_observations: 4,
          cgm_observations: 0,
          fingerstick_observations: 4,
          cgm_coverage_pct: 0,
          overall: {
            key: 'overall',
            label: 'All Observations',
            n: 4,
            mean_residual_mgdl: 11.5,
            rmse_mgdl: 16.0,
            mae_mgdl: 12.0,
            low_sample: true,
          },
        }),
      })
    );
    expect(html).toContain('Sparse fingerstick data');
    expect(html).toContain('low n');
    expect(html).toContain('No observations');
    expect(html).toContain('Small (&lt;4U)');
    expect(html).toContain('Overnight');
    expect(html).toContain('24–48h');
  });

  it('omits sparse notice when continuous CGM coverage is high', () => {
    const html = renderToStaticMarkup(
      React.createElement(EnKFResidualBreakdownContent, {
        data: makeResiduals({ sparse_data: false }),
      })
    );
    expect(html).not.toContain('Sparse fingerstick data');
    expect(html).toContain('+21.4');
    expect(html).toContain('-12.6');
    expect(html).toContain('92.4%');
  });
});
