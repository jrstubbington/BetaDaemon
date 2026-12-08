import React from 'react';
import { Flame } from 'lucide-react';
import type { FluxPoint, FluxSummary } from '../../types';
import {
  buildCompactFluxStatus,
  getDashboardChartSubtitle,
  type DashboardChartView,
} from './dashboardChartPresentation';

export interface DashboardChartHeaderProps {
  view: DashboardChartView;
  onChangeView: (next: DashboardChartView) => void;
  hasFlux: boolean;
  fluxSummary?: FluxSummary | null;
  fluxTimeline?: FluxPoint[] | null;
  timeZone?: string;
  children?: React.ReactNode;
}

/**
 * Unified header for the primary dashboard chart card, combining the
 * `Trajectory` | `Flux Tug-of-War` segmented toggle, a compact Flux status pill,
 * and secondary trajectory overlay controls.
 */
export const DashboardChartHeader: React.FC<DashboardChartHeaderProps> = ({
  view,
  onChangeView,
  hasFlux,
  fluxSummary,
  fluxTimeline,
  timeZone,
  children,
}) => {
  const effectiveView: DashboardChartView = hasFlux ? view : 'trajectory';
  const fluxStatus = hasFlux ? buildCompactFluxStatus(fluxSummary, fluxTimeline, timeZone) : null;
  const hasChildren = React.Children.toArray(children).some(Boolean);

  return (
    <div className="dashboard-chart-header">
      <div className="dashboard-chart-header-top">
        <div className="dashboard-chart-title-block">
          <h2>Glucose Trajectory</h2>
          <span className="text-muted">{getDashboardChartSubtitle(effectiveView)}</span>
        </div>

        {hasFlux && (
          <div className="dashboard-chart-switcher-group">
            {effectiveView === 'trajectory' && fluxStatus && (
              <button
                type="button"
                className={`flux-status-mini-pill ${fluxStatus.toneClass}`}
                onClick={() => onChangeView('flux')}
                title={`${fluxStatus.text} — click to inspect Flux Tug-of-War`}
                aria-label={`Flux status: ${fluxStatus.leaderLabel}. Switch to Flux Tug-of-War view`}
              >
                <Flame size={11} aria-hidden="true" />
                <span>{fluxStatus.leaderLabel}</span>
              </button>
            )}

            <div className="chart-view-toggle" role="tablist" aria-label="Dashboard chart view">
              <button
                type="button"
                role="tab"
                aria-selected={effectiveView === 'trajectory'}
                className={`chart-view-toggle-btn ${effectiveView === 'trajectory' ? 'active' : ''}`}
                onClick={() => onChangeView('trajectory')}
              >
                Trajectory
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={effectiveView === 'flux'}
                className={`chart-view-toggle-btn ${effectiveView === 'flux' ? 'active' : ''}`}
                onClick={() => onChangeView('flux')}
              >
                Flux Tug-of-War
              </button>
            </div>
          </div>
        )}
      </div>

      {effectiveView === 'trajectory' && hasChildren && (
        <div className="dashboard-chart-controls-row">
          {children}
        </div>
      )}
    </div>
  );
};

export default DashboardChartHeader;
