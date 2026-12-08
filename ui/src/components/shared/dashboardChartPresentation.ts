import type { FluxPoint, FluxSummary } from '../../types';
import { buildFluxCallout, type FluxCalloutPresentation } from './fluxTugOfWarPresentation';

export type DashboardChartView = 'trajectory' | 'flux';

export const DEFAULT_DASHBOARD_CHART_VIEW: DashboardChartView = 'trajectory';

/** Returns the subtitle displayed under the unified Glucose Trajectory card title. */
export function getDashboardChartSubtitle(view: DashboardChartView): string {
  return view === 'flux'
    ? 'Carb absorption vs. insulin pull (-60m to +4h)'
    : 'Last 6 hours with projected trajectory';
}

/** Derives the compact status badge summary shown next to the chart switcher. */
export function buildCompactFluxStatus(
  summary?: FluxSummary | null,
  timeline?: FluxPoint[] | null,
  timeZone?: string
): FluxCalloutPresentation {
  return buildFluxCallout(summary ?? undefined, timeline ?? undefined, timeZone);
}
