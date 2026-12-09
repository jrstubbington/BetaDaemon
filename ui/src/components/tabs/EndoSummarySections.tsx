import React from 'react';
import { Award, Clock, CalendarDays, AlertOctagon, Info } from 'lucide-react';
import type {
  EndoBestDay,
  EndoDayGroupStats,
  EndoEventSummary,
  EndoSparklinePoint,
  EndoTimeOfDayBlock,
  EndoWeekdayWeekend,
} from '../../types';
import {
  computeSparklineLayout,
  formatDeltaBadge,
  type DeltaPolarity,
} from './endoReportHelpers';

export const DeltaBadgePill: React.FC<{
  delta: number | null | undefined;
  unit: string;
  decimals: number;
  polarity: DeltaPolarity;
  label?: string;
}> = ({ delta, unit, decimals, polarity, label }) => {
  const badge = formatDeltaBadge(delta, { unit, decimals, polarity });
  if (!badge) return null;
  return (
    <span
      className={`endo-delta-badge endo-delta-${badge.tone}`}
      title={label ? `${label}: ${badge.text} vs prior window` : 'Change vs prior equal-length window'}
    >
      {label ? `${label} ` : ''}
      {badge.text}
    </span>
  );
};

export const BestDaySparkline: React.FC<{
  trajectory: EndoSparklinePoint[];
  theme: string;
}> = ({ trajectory, theme }) => {
  const width = 320;
  const height = 78;
  const layout = computeSparklineLayout(trajectory, width, height);
  const isDark = theme === 'dark';
  const strokeColor = isDark ? '#2dd4bf' : '#0f766e';
  const textColor = isDark ? '#94a3b8' : '#64748b';
  const bandHeight = Math.max(0, layout.y70 - layout.y180);
  const plotW = width - layout.pad.left - layout.pad.right;

  const ticks = [
    { min: 0, label: '12a', anchor: 'start' as const },
    { min: 360, label: '6a', anchor: 'middle' as const },
    { min: 720, label: '12p', anchor: 'middle' as const },
    { min: 1080, label: '6p', anchor: 'middle' as const },
    { min: 1440, label: '12a', anchor: 'end' as const },
  ];

  return (
    <svg
      viewBox={`0 0 ${width} ${height}`}
      style={{ width: '100%', height: 'auto', display: 'block' }}
      role="img"
      aria-label="Best Day 24-hour glucose sparkline"
    >
      <rect
        x={layout.pad.left}
        y={layout.y180}
        width={plotW}
        height={bandHeight}
        fill="#10b981"
        fillOpacity={0.12}
        rx={2}
      />
      <line
        x1={layout.pad.left}
        y1={layout.y180}
        x2={width - layout.pad.right}
        y2={layout.y180}
        stroke="#f59e0b"
        strokeWidth={0.9}
        strokeDasharray="3 3"
        strokeOpacity={0.65}
      />
      <line
        x1={layout.pad.left}
        y1={layout.y70}
        x2={width - layout.pad.right}
        y2={layout.y70}
        stroke="#ef4444"
        strokeWidth={0.9}
        strokeDasharray="3 3"
        strokeOpacity={0.65}
      />
      {layout.points.length >= 2 && (
        <polyline
          points={layout.polyline}
          fill="none"
          stroke={strokeColor}
          strokeWidth={2}
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      )}
      {(layout.points.length === 1 || layout.points.length < 8) &&
        layout.points.map((pt, idx) => (
          <circle
            key={idx}
            cx={pt.x}
            cy={pt.y}
            r={3.1}
            fill={pt.value < 70 || pt.value > 250 ? '#ef4444' : pt.value > 180 ? '#f59e0b' : strokeColor}
          />
        ))}
      {ticks.map((tk) => {
        const x = layout.pad.left + (tk.min / 1440) * plotW;
        return (
          <text
            key={tk.min}
            x={x}
            y={height - 3}
            textAnchor={tk.anchor}
            fontSize="9"
            fill={textColor}
          >
            {tk.label}
          </text>
        );
      })}
    </svg>
  );
};

export const BestDayCard: React.FC<{
  bestDay: EndoBestDay;
  theme: string;
}> = ({ bestDay, theme }) => {
  const coverageLabel =
    bestDay.cgm_coverage_pct >= 50
      ? `${bestDay.cgm_coverage_pct.toFixed(0)}% CGM`
      : `${bestDay.reading_count} readings`;

  return (
    <div className="glass-panel endo-section endo-print-card">
      <div className="endo-panel-heading" style={{ marginBottom: '0.55rem' }}>
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.42rem' }}>
          <Award size={16} style={{ color: '#10b981' }} />
          Best Glycemic Day
        </span>
        <span className="endo-muted-small">
          {bestDay.day_label} ({bestDay.date}) &bull; {coverageLabel}
        </span>
      </div>

      <div className="endo-best-day-layout">
        <div className="endo-best-day-stats">
          <div className="endo-best-day-hero">
            <span className="endo-best-day-tir tabular-nums">{bestDay.tir_pct.toFixed(1)}%</span>
            <span className="endo-muted-small">Time in Range (70–180)</span>
          </div>

          <div className="endo-best-day-metrics">
            <div className="endo-mini-stat">
              <span className="endo-kpi-label">Mean BG</span>
              <strong className="tabular-nums">{bestDay.mean_bg.toFixed(0)} mg/dL</strong>
            </div>
            <div className="endo-mini-stat">
              <span className="endo-kpi-label">CV %</span>
              <strong className="tabular-nums">
                {bestDay.cv_pct > 0 ? `${bestDay.cv_pct.toFixed(1)}%` : '—'}
              </strong>
            </div>
            <div className="endo-mini-stat">
              <span className="endo-kpi-label">Carbs</span>
              <strong className="tabular-nums">
                {bestDay.total_carbs_g > 0 ? `${bestDay.total_carbs_g.toFixed(0)}g` : '0g'}
              </strong>
            </div>
            <div className="endo-mini-stat">
              <span className="endo-kpi-label">Total Insulin</span>
              <strong className="tabular-nums">
                {bestDay.total_insulin_u > 0 ? `${bestDay.total_insulin_u.toFixed(1)}U` : '0U'}
              </strong>
              {bestDay.total_basal_u > 0 && (
                <span className="endo-muted-small">
                  Bolus {bestDay.total_bolus_u.toFixed(1)}U + sched. basal {bestDay.total_basal_u.toFixed(1)}U
                </span>
              )}
            </div>
          </div>
        </div>

        <div className="endo-best-day-spark">
          <div className="endo-muted-small" style={{ marginBottom: '0.25rem' }}>
            24h Glucose Trajectory (70–180 shaded)
          </div>
          {bestDay.trajectory.length > 0 ? (
            <BestDaySparkline trajectory={bestDay.trajectory} theme={theme} />
          ) : (
            <div className="endo-muted-small">No numeric trajectory points</div>
          )}
        </div>
      </div>
    </div>
  );
};

export const EventSummaryStrip: React.FC<{
  events: EndoEventSummary;
}> = ({ events }) => {
  const items = [
    {
      key: 'low70',
      label: 'Low Events (<70)',
      value: events.low_70_count,
      sub: 'Distinct <70 mg/dL episodes',
      tone: events.low_70_count > 0 ? '#dc2626' : '#10b981',
    },
    {
      key: 'low54',
      label: 'Severe Lows (<54)',
      value: events.low_54_count,
      sub: 'Clinically significant <54',
      tone: events.low_54_count > 0 ? '#b91c1c' : '#10b981',
    },
    {
      key: 'high250',
      label: 'Severe Highs (>250)',
      value: events.high_250_count,
      sub: 'Distinct >250 mg/dL episodes',
      tone: events.high_250_count > 0 ? '#ea580c' : '#10b981',
    },
    {
      key: 'rebound',
      label: 'Rebound Highs',
      value: events.rebound_high_count,
      sub: '>180 mg/dL within 3h of low',
      tone: events.rebound_high_count > 0 ? '#d97706' : '#10b981',
    },
  ];

  return (
    <div className="glass-panel endo-section endo-print-card">
      <div className="endo-panel-heading" style={{ marginBottom: '0.55rem' }}>
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.42rem' }}>
          <AlertOctagon size={16} style={{ color: 'var(--accent-primary)' }} />
          Event &amp; Rebound Summary
        </span>
        <span className="endo-muted-small">Distinct glycemic episodes</span>
      </div>
      <div className="endo-event-strip">
        {items.map((item) => (
          <div key={item.key} className="endo-event-tile">
            <span className="endo-kpi-label">{item.label}</span>
            <span className="endo-event-val tabular-nums" style={{ color: item.tone }}>
              {item.value}
            </span>
            <span className="endo-kpi-sub">{item.sub}</span>
          </div>
        ))}
      </div>
    </div>
  );
};

export const TimeOfDayCard: React.FC<{
  blocks: EndoTimeOfDayBlock[];
}> = ({ blocks }) => (
  <div className="glass-panel endo-section endo-print-card">
    <div className="endo-panel-heading" style={{ marginBottom: '0.55rem' }}>
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.42rem' }}>
        <Clock size={16} style={{ color: 'var(--accent-primary)' }} />
        Time-of-Day Breakdown
      </span>
      <span className="endo-muted-small">6-hour local clock blocks</span>
    </div>
    <div className="endo-tod-grid">
      {blocks.map((blk) => (
        <div key={blk.key} className="endo-tod-card">
          <div className="endo-tod-head">
            <div>
              <div className="endo-tod-title">{blk.label}</div>
              <div className="endo-muted-small">{blk.time_range}</div>
            </div>
            <span className="endo-muted-small tabular-nums">n={blk.reading_count}</span>
          </div>

          {blk.reading_count > 0 ? (
            <>
              <div className="endo-tod-mean tabular-nums">
                {blk.mean_bg > 0 ? `${blk.mean_bg.toFixed(0)} mg/dL` : 'HI (>600)'}
              </div>
              <div className="endo-tod-bar" aria-label={`${blk.label} TIR breakdown`}>
                {blk.tbr_pct > 0 && (
                  <div style={{ width: `${blk.tbr_pct}%`, background: '#ef4444' }} />
                )}
                {blk.tir_pct > 0 && (
                  <div style={{ width: `${blk.tir_pct}%`, background: '#10b981' }} />
                )}
                {blk.tar_pct > 0 && (
                  <div style={{ width: `${blk.tar_pct}%`, background: '#f59e0b' }} />
                )}
              </div>
              <div className="endo-tod-pcts tabular-nums">
                <span style={{ color: '#059669' }}>TIR {blk.tir_pct.toFixed(0)}%</span>
                <span style={{ color: '#d97706' }}>TAR {blk.tar_pct.toFixed(0)}%</span>
                <span style={{ color: '#dc2626' }}>TBR {blk.tbr_pct.toFixed(0)}%</span>
              </div>
            </>
          ) : (
            <div className="endo-muted-small" style={{ paddingTop: '0.4rem' }}>
              No readings
            </div>
          )}
        </div>
      ))}
    </div>
  </div>
);

const DayGroupColumn: React.FC<{
  title: string;
  subtitle: string;
  stats: EndoDayGroupStats;
}> = ({ title, subtitle, stats }) => {
  const hasReadings = stats.reading_count > 0;
  const hasMeals = stats.meal_count > 0;
  const hasActivity = stats.active_days > 0;

  return (
    <div className="endo-wknd-col">
      <div className="endo-wknd-head">
        <div>
          <div className="endo-tod-title">{title}</div>
          <div className="endo-muted-small">{subtitle}</div>
        </div>
        <span className="endo-muted-small tabular-nums">
          {stats.active_days}/{stats.window_days}d &bull; {stats.reading_count} BG
        </span>
      </div>

      <div className="endo-wknd-stats">
        <div className="endo-mini-stat">
          <span className="endo-kpi-label">TIR (70–180)</span>
          <strong
            className="tabular-nums"
            style={{ color: hasReadings ? (stats.tir_pct >= 70 ? '#059669' : '#d97706') : 'var(--text-muted)' }}
          >
            {hasReadings ? `${stats.tir_pct.toFixed(1)}%` : '—'}
          </strong>
        </div>
        <div className="endo-mini-stat">
          <span className="endo-kpi-label">Mean BG</span>
          <strong className="tabular-nums">
            {hasReadings && stats.mean_bg > 0 ? `${stats.mean_bg.toFixed(0)} mg/dL` : '—'}
          </strong>
        </div>
        <div className="endo-mini-stat">
          <span className="endo-kpi-label">Avg Daily Carbs</span>
          <strong className="tabular-nums">
            {hasMeals ? `${stats.avg_daily_carbs_g.toFixed(0)}g` : '—'}
          </strong>
        </div>
        <div className="endo-mini-stat">
          <span className="endo-kpi-label">Avg Daily Insulin</span>
          <strong className="tabular-nums">
            {hasActivity && stats.avg_daily_insulin_u > 0 ? `${stats.avg_daily_insulin_u.toFixed(1)}U` : '—'}
          </strong>
        </div>
      </div>
    </div>
  );
};

export const WeekdayWeekendCard: React.FC<{
  data: EndoWeekdayWeekend;
}> = ({ data }) => (
  <div className="glass-panel endo-section endo-print-card">
    <div className="endo-panel-heading" style={{ marginBottom: '0.55rem' }}>
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.42rem' }}>
        <CalendarDays size={16} style={{ color: 'var(--accent-primary)' }} />
        Weekday vs. Weekend Comparison
      </span>
      <span className="endo-muted-small">Mon–Fri vs. Sat–Sun patterns</span>
    </div>
    <div className="endo-wknd-grid">
      <DayGroupColumn title="Weekdays" subtitle="Mon–Fri" stats={data.weekday} />
      <DayGroupColumn title="Weekends" subtitle="Sat–Sun" stats={data.weekend} />
    </div>
  </div>
);

export const AboutReportCallout: React.FC = () => (
  <section
    className="glass-panel endo-section endo-print-card endo-about-callout"
    aria-label="About This Report (BetaDaemon)"
  >
    <h3 className="endo-about-title">
      <Info size={14} style={{ color: 'var(--text-muted)', flexShrink: 0 }} aria-hidden="true" />
      <span>About This Report (BetaDaemon)</span>
    </h3>
    <p className="endo-about-body">
      Custom physiological digital twin built by the patient (a software engineer) to simulate personal glucose–insulin dynamics, macronutrient absorption delays (fat/protein/fiber), and extended-bolus timing—created because standard fixed ICR and 15-minute pre-bolus rules consistently caused early lows or delayed highs. Because meals and capillary fingersticks are logged here for real-time simulation rather than in the Omnipod PDM, this report supplements the standard pump download. All raw fingerstick readings, meal macros, and insulin doses are actual patient-recorded events; continuous TIR and trajectory curves are model-based estimates (calibrated ODE + EnKF) for personal pattern analysis and are not FDA-cleared CGM data.
    </p>
  </section>
);
