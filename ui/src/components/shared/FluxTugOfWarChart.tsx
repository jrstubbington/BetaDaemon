import React from 'react';
import {
  Area,
  CartesianGrid,
  ComposedChart,
  Line,
  ReferenceLine,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import { Flame } from 'lucide-react';
import type { FluxPoint, FluxSummary } from '../../types';
import {
  buildFluxCallout,
  buildFluxChartSeries,
  buildFluxTicks,
  computeFluxAxisDomain,
  findCrossoverOffset,
  formatFluxClock,
  formatFluxOffset,
  formatSignedFluxRate,
  type FluxChartRow,
} from './fluxTugOfWarPresentation';

export interface FluxTugOfWarChartProps {
  timeline?: FluxPoint[] | null;
  summary?: FluxSummary | null;
  timeZone?: string;
  embedded?: boolean;
}

interface FluxTooltipInjectedProps {
  active?: boolean;
  payload?: ReadonlyArray<{ payload?: FluxChartRow }>;
}

const FluxTooltip: React.FC<FluxTooltipInjectedProps> = ({ active, payload }) => {
  if (!active || !payload || payload.length === 0) return null;
  const row = payload[0]?.payload;
  if (!row) return null;

  const netTone =
    row.netFlux >= 0.1
      ? 'var(--status-warn)'
      : row.netFlux <= -0.1
        ? 'var(--status-info)'
        : 'var(--text-main)';

  return (
    <div className="flux-tug-tooltip">
      <div className="flux-tug-tooltip-header tabular-nums">
        <span>{row.timeLabel}</span>
        <span className="flux-tug-tooltip-offset">{formatFluxOffset(row.offsetMin)}</span>
      </div>
      <div className="flux-tug-tooltip-row tabular-nums">
        <span className="flux-tug-tooltip-label">
          <span className="flux-dot carb" aria-hidden="true" />
          Carb pull
        </span>
        <span className="flux-tug-tooltip-val carb">+{row.carbPull.toFixed(2)}</span>
      </div>
      <div className="flux-tug-tooltip-row tabular-nums">
        <span className="flux-tug-tooltip-label">
          <span className="flux-dot insulin" aria-hidden="true" />
          Insulin pull
        </span>
        <span className="flux-tug-tooltip-val insulin">-{row.insulinPull.toFixed(2)}</span>
      </div>
      <div className="flux-tug-tooltip-row net tabular-nums">
        <span className="flux-tug-tooltip-label">
          <span className="flux-dot net" aria-hidden="true" />
          Net flux
        </span>
        <span className="flux-tug-tooltip-val" style={{ color: netTone }}>
          {formatSignedFluxRate(row.netFlux)} mg/dL/min
        </span>
      </div>
    </div>
  );
};

/**
 * Mirrored area chart comparing upward Carb Absorption Pull against downward
 * Insulin Action Pull (-60m to +240m) with a Net Flux overlay and NOW marker.
 */
export const FluxTugOfWarChart: React.FC<FluxTugOfWarChartProps> = ({
  timeline,
  summary,
  timeZone,
  embedded = false,
}) => {
  const safeTimeline = timeline ?? undefined;
  const safeSummary = summary ?? undefined;
  const rows = buildFluxChartSeries(safeTimeline, timeZone);
  const callout = buildFluxCallout(safeSummary, safeTimeline, timeZone);
  const yDomain = computeFluxAxisDomain(rows);
  const ticks = buildFluxTicks(rows);
  const crossoverOffset = findCrossoverOffset(rows, safeSummary?.crossover_at);
  const peakCarbClock = formatFluxClock(safeSummary?.peak_carb_at, timeZone);
  const peakInsulinClock = formatFluxClock(safeSummary?.peak_insulin_at, timeZone);

  const legend = (
    <div className="flux-tug-legend" aria-label="Flux chart legend">
      <span className="flux-tug-legend-item">
        <span className="flux-dot carb" aria-hidden="true" />
        +Carb
      </span>
      <span className="flux-tug-legend-item">
        <span className="flux-dot insulin" aria-hidden="true" />
        -Insulin
      </span>
      <span className="flux-tug-legend-item">
        <span className="flux-line-swatch" aria-hidden="true" />
        Net
      </span>
    </div>
  );

  const body = (
    <>
      {embedded ? (
        <div className="flux-tug-embedded-meta">
          <span className="flux-tug-unit">mg/dL/min</span>
          {legend}
        </div>
      ) : (
        <div className="flux-tug-header">
          <div className="flux-tug-title-group">
            <Flame size={15} className="flux-tug-icon" aria-hidden="true" />
            <h3>Flux Tug-of-War</h3>
            <span className="flux-tug-unit">mg/dL/min</span>
          </div>

          {legend}
        </div>
      )}

      <div className={`flux-tug-callout ${callout.toneClass}`}>
        <span className="flux-tug-callout-pill">{callout.leaderLabel}</span>
        <span className="flux-tug-callout-text">{callout.text}</span>
      </div>

      {rows.length === 0 ? (
        <div className="flux-tug-empty">
          No active flux projection yet — log a BG reading to start.
        </div>
      ) : (
        <div className="flux-tug-chart-wrap">
          <ResponsiveContainer width="100%" height="100%">
            <ComposedChart data={rows} margin={{ top: 10, right: 12, left: -12, bottom: 2 }}>
              <defs>
                <linearGradient id="fluxCarbGrad" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="5%" stopColor="#f59e0b" stopOpacity={0.5} />
                  <stop offset="95%" stopColor="#f59e0b" stopOpacity={0.08} />
                </linearGradient>
                <linearGradient id="fluxInsulinGrad" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="5%" stopColor="#38bdf8" stopOpacity={0.08} />
                  <stop offset="95%" stopColor="#38bdf8" stopOpacity={0.5} />
                </linearGradient>
              </defs>
              <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" vertical={false} />
              <XAxis
                dataKey="offsetMin"
                type="number"
                domain={['dataMin', 'dataMax']}
                ticks={ticks}
                tickFormatter={formatFluxOffset}
                stroke="var(--text-muted)"
                tick={{ fontSize: 10, fill: 'var(--text-muted)' }}
                tickLine={false}
              />
              <YAxis
                domain={yDomain}
                tickFormatter={(v: number) =>
                  Math.abs(v) < 0.005 ? '0' : v > 0 ? `+${v.toFixed(1)}` : v.toFixed(1)
                }
                stroke="var(--text-muted)"
                tick={{ fontSize: 10, fill: 'var(--text-muted)' }}
                tickLine={false}
                width={44}
              />
              <ReferenceLine y={0} stroke="var(--border-strong)" strokeWidth={1.25} />
              <ReferenceLine
                x={0}
                stroke="var(--accent-primary)"
                strokeDasharray="3 3"
                strokeWidth={1.5}
                label={{
                  value: 'NOW',
                  position: 'insideTopRight',
                  fill: 'var(--accent-primary)',
                  fontSize: 10,
                  fontWeight: 700,
                }}
              />
              {crossoverOffset !== null && (
                <ReferenceLine
                  x={crossoverOffset}
                  stroke="var(--text-muted)"
                  strokeDasharray="2 3"
                  strokeWidth={1.1}
                />
              )}
              <Area
                type="monotone"
                dataKey="carbUp"
                baseValue={0}
                stroke="#f59e0b"
                strokeWidth={1.75}
                fill="url(#fluxCarbGrad)"
                isAnimationActive={false}
                name="Carb Absorption"
              />
              <Area
                type="monotone"
                dataKey="insulinDown"
                baseValue={0}
                stroke="#38bdf8"
                strokeWidth={1.75}
                fill="url(#fluxInsulinGrad)"
                isAnimationActive={false}
                name="Insulin Action"
              />
              <Line
                type="monotone"
                dataKey="netFlux"
                stroke="var(--text-main)"
                strokeWidth={2}
                dot={false}
                isAnimationActive={false}
                name="Net Flux"
              />
              <Tooltip content={<FluxTooltip />} />
            </ComposedChart>
          </ResponsiveContainer>
        </div>
      )}

      {(peakCarbClock || peakInsulinClock) && (
        <div className="flux-tug-peaks tabular-nums">
          {peakCarbClock && (
            <span className="flux-tug-peak-chip carb">Peak Carbs ~{peakCarbClock}</span>
          )}
          {peakInsulinClock && (
            <span className="flux-tug-peak-chip insulin">Peak Insulin ~{peakInsulinClock}</span>
          )}
        </div>
      )}
    </>
  );

  if (embedded) {
    return (
      <div className="flux-tug-embedded" aria-label="Live Flux Tug-of-War">
        {body}
      </div>
    );
  }

  return (
    <section className="flux-tug-card glass-panel" aria-label="Live Flux Tug-of-War">
      {body}
    </section>
  );
};

export default FluxTugOfWarChart;
