import React, { useState, useEffect, useCallback } from 'react';
import {
  Printer,
  Calendar,
  Activity,
  AlertTriangle,
  CheckCircle2,
  Info,
  Droplet,
  Utensils,
  Syringe,
  RefreshCw,
} from 'lucide-react';
import { fetchEndoReport, errorMessage } from '../../api';
import type { EndoAGPPoint, EndoHourlyAGP, EndoReportResponse } from '../../types';
import {
  AboutReportCallout,
  BestDayCard,
  DeltaBadgePill,
  EventSummaryStrip,
  TimeOfDayCard,
  WeekdayWeekendCard,
} from './EndoSummarySections';
import { formatMealDisplayName } from './endoReportHelpers';
import { formatClinicalNumber } from '../../utils/clinicalSettings';

const shiftDateISO = (isoDate: string, deltaDays: number): string => {
  const [y, m, d] = isoDate.split('-').map(Number);
  const dt = new Date(Date.UTC(y, m - 1, d + deltaDays));
  return dt.toISOString().slice(0, 10);
};

const formatModeLabel = (mode: string) => {
  switch (mode) {
    case 'cgm':
      return { text: 'CGM Stream', bg: 'rgba(16, 185, 129, 0.14)', color: '#10b981' };
    case 'hybrid':
      return { text: 'CGM + Fingerstick', bg: 'rgba(56, 189, 248, 0.14)', color: '#38bdf8' };
    case 'fingerstick':
      return { text: 'Fingerstick Tracking (CGM Gap)', bg: 'rgba(245, 158, 11, 0.16)', color: '#f59e0b' };
    default:
      return { text: 'No Readings in Window', bg: 'rgba(148, 163, 184, 0.14)', color: 'var(--text-muted)' };
  }
};

const formatHoursPerDay = (pct: number): string => {
  const totalMin = Math.round((pct / 100) * 1440);
  const h = Math.floor(totalMin / 60);
  const m = totalMin % 60;
  return `${h}h ${m}m/d`;
};

const formatHour12 = (hr: number): string => {
  const norm = ((hr % 24) + 24) % 24;
  if (norm === 0) return '12:00 AM';
  if (norm < 12) return `${norm}:00 AM`;
  if (norm === 12) return '12:00 PM';
  return `${norm - 12}:00 PM`;
};

const bgBadgeStyle = (val: number, source: string): React.CSSProperties => {
  if (source === 'fingerstick_hi' || val > 250) {
    return {
      background: 'rgba(239, 68, 68, 0.13)',
      color: '#ef4444',
      border: '1px solid rgba(239, 68, 68, 0.35)',
    };
  }
  if (val < 70) {
    return {
      background: 'rgba(239, 68, 68, 0.13)',
      color: '#dc2626',
      border: '1px solid rgba(239, 68, 68, 0.35)',
    };
  }
  if (val > 180) {
    return {
      background: 'rgba(245, 158, 11, 0.14)',
      color: '#d97706',
      border: '1px solid rgba(245, 158, 11, 0.35)',
    };
  }
  return {
    background: 'rgba(16, 185, 129, 0.14)',
    color: '#059669',
    border: '1px solid rgba(16, 185, 129, 0.35)',
  };
};

interface AgpChartProps {
  hourly: EndoHourlyAGP[];
  estimatedHourly?: EndoHourlyAGP[];
  fingersticks: EndoAGPPoint[];
  dataMode: string;
  theme: string;
}

const AgpVectorChart: React.FC<AgpChartProps> = ({ hourly, estimatedHourly, fingersticks, dataMode, theme }) => {
  const [hoverHour, setHoverHour] = useState<number | null>(null);

  const width = 880;
  const height = 224;
  const padLeft = 48;
  const padRight = 44;
  const padTop = 14;
  const padBottom = 26;
  const plotW = width - padLeft - padRight;
  const plotH = height - padTop - padBottom;

  let observedMax = 250;
  let hasHI = false;
  hourly.forEach((h) => {
    if (h.count > 0) {
      observedMax = Math.max(observedMax, h.p90, h.median);
    }
  });
  fingersticks.forEach((pt) => {
    if (pt.source === 'fingerstick_hi') {
      hasHI = true;
      observedMax = Math.max(observedMax, 600);
    } else {
      observedMax = Math.max(observedMax, pt.value);
    }
  });

  const yMin = 40;
  const yMax = hasHI
    ? 620
    : Math.max(300, Math.min(450, Math.ceil((observedMax + 25) / 50) * 50));

  const xForMin = (minOfDay: number) =>
    padLeft + (Math.max(0, Math.min(1440, minOfDay)) / 1440) * plotW;

  const yForVal = (val: number) => {
    const clamped = Math.max(yMin, Math.min(yMax, val));
    return padTop + ((yMax - clamped) / (yMax - yMin)) * plotH;
  };

  // Group non-empty hourly AGP buckets into contiguous segments so gaps don't bridge linearly
  const runs: EndoHourlyAGP[][] = [];
  let current: EndoHourlyAGP[] = [];
  hourly.forEach((h) => {
    if (h.count > 0) {
      current.push(h);
    } else if (current.length > 0) {
      runs.push(current);
      current = [];
    }
  });
  if (current.length > 0) runs.push(current);

  const estRuns: EndoHourlyAGP[][] = [];
  if (estimatedHourly && estimatedHourly.length > 0 && dataMode === 'fingerstick') {
    let curEst: EndoHourlyAGP[] = [];
    estimatedHourly.forEach((h) => {
      if (h.count > 0) {
        curEst.push(h);
      } else if (curEst.length > 0) {
        estRuns.push(curEst);
        curEst = [];
      }
    });
    if (curEst.length > 0) estRuns.push(curEst);
  }

  const buildBandPath = (pts: EndoHourlyAGP[], lowKey: 'p10' | 'p25', highKey: 'p90' | 'p75') => {
    if (pts.length < 2) return '';
    const topPts = pts.map((p) => `${xForMin(p.hour * 60 + 30).toFixed(1)},${yForVal(p[highKey]).toFixed(1)}`);
    const botPts = [...pts]
      .reverse()
      .map((p) => `${xForMin(p.hour * 60 + 30).toFixed(1)},${yForVal(p[lowKey]).toFixed(1)}`);
    return `M ${topPts.join(' L ')} L ${botPts.join(' L ')} Z`;
  };

  const buildMedianLine = (pts: EndoHourlyAGP[]) =>
    pts.map((p) => `${xForMin(p.hour * 60 + 30).toFixed(1)},${yForVal(p.median).toFixed(1)}`).join(' ');

  const yTicks = [40, 70, 180, 250, 350, 450, 600].filter((v) => v <= yMax && v >= yMin);
  if (yMax !== 450 && yMax !== 620 && yTicks[yTicks.length - 1] < yMax - 25) {
    yTicks.push(yMax);
  }

  const xTicks = [
    { min: 0, label: '12a' },
    { min: 180, label: '3a' },
    { min: 360, label: '6a' },
    { min: 540, label: '9a' },
    { min: 720, label: '12p' },
    { min: 900, label: '3p' },
    { min: 1080, label: '6p' },
    { min: 1260, label: '9p' },
    { min: 1440, label: '12a' },
  ];

  const isDark = theme === 'dark';
  const axisStroke = isDark ? 'rgba(148, 163, 184, 0.25)' : 'rgba(15, 23, 42, 0.16)';
  const gridStroke = isDark ? 'rgba(255, 255, 255, 0.06)' : 'rgba(15, 23, 42, 0.08)';
  const textFill = isDark ? '#94a3b8' : '#475569';
  const medianStroke = isDark ? '#2dd4bf' : '#0f766e';

  const activeHover = hoverHour !== null ? hourly[hoverHour] : null;

  return (
    <div style={{ position: 'relative', width: '100%' }}>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        style={{ width: '100%', height: 'auto', display: 'block' }}
        role="img"
        aria-label="24-Hour Ambulatory Glucose Profile"
      >
        {/* Target Range Band (70 - 180 mg/dL) */}
        <rect
          x={padLeft}
          y={yForVal(180)}
          width={plotW}
          height={Math.max(0, yForVal(70) - yForVal(180))}
          fill="#10b981"
          fillOpacity={0.08}
        />

        {/* Horizontal gridlines */}
        {yTicks.map((tick) => {
          const y = yForVal(tick);
          const isTargetHigh = tick === 180;
          const isTargetLow = tick === 70;
          return (
            <g key={tick}>
              <line
                x1={padLeft}
                y1={y}
                x2={padLeft + plotW}
                y2={y}
                stroke={isTargetHigh ? '#f59e0b' : isTargetLow ? '#ef4444' : gridStroke}
                strokeWidth={isTargetHigh || isTargetLow ? 1.2 : 1}
                strokeDasharray={isTargetHigh || isTargetLow ? '5 4' : undefined}
                strokeOpacity={isTargetHigh || isTargetLow ? 0.65 : 1}
              />
              <text
                x={padLeft - 8}
                y={y + 3.5}
                textAnchor="end"
                fontSize="10.5"
                fill={textFill}
                fontWeight={isTargetHigh || isTargetLow ? 700 : 500}
              >
                {tick}
              </text>
              {(isTargetHigh || isTargetLow) && (
                <text
                  x={padLeft + plotW + 6}
                  y={y + 3.5}
                  textAnchor="start"
                  fontSize="9.5"
                  fontWeight={700}
                  fill={isTargetHigh ? '#d97706' : '#dc2626'}
                >
                  {isTargetHigh ? '180' : '70'}
                </text>
              )}
            </g>
          );
        })}

        {/* Vertical X ticks + outer axis lines */}
        {xTicks.map((xt) => {
          const x = xForMin(xt.min);
          return (
            <g key={xt.min}>
              <line x1={x} y1={padTop} x2={x} y2={padTop + plotH} stroke={gridStroke} strokeWidth={1} />
              <text x={x} y={padTop + plotH + 16} textAnchor="middle" fontSize="10.5" fill={textFill}>
                {xt.label}
              </text>
            </g>
          );
        })}
        <line
          x1={padLeft}
          y1={padTop + plotH}
          x2={padLeft + plotW}
          y2={padTop + plotH}
          stroke={axisStroke}
          strokeWidth={1.2}
        />

        {/* AGP Percentile Bands + Median Curve per contiguous run */}
        {runs.map((run, idx) => {
          if (run.length >= 2) {
            return (
              <g key={`run-${idx}`}>
                <path d={buildBandPath(run, 'p10', 'p90')} fill="#38bdf8" fillOpacity={0.16} />
                <path d={buildBandPath(run, 'p25', 'p75')} fill="#14b8a6" fillOpacity={0.28} />
                <polyline
                  points={buildMedianLine(run)}
                  fill="none"
                  stroke={medianStroke}
                  strokeWidth={2.5}
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
                {runs.length > 1 || run.length < 12 ? (
                  run.map((p) => (
                    <circle
                      key={`dot-${p.hour}`}
                      cx={xForMin(p.hour * 60 + 30)}
                      cy={yForVal(p.median)}
                      r={3.2}
                      fill={medianStroke}
                    />
                  ))
                ) : null}
              </g>
            );
          }
          // Single isolated hour: show vertical 10-90 whisker + median dot
          const h = run[0];
          const cx = xForMin(h.hour * 60 + 30);
          return (
            <g key={`single-${idx}`}>
              <line
                x1={cx}
                y1={yForVal(h.p90)}
                x2={cx}
                y2={yForVal(h.p10)}
                stroke="#38bdf8"
                strokeWidth={4}
                strokeOpacity={0.35}
                strokeLinecap="round"
              />
              <circle cx={cx} cy={yForVal(h.median)} r={4} fill={medianStroke} />
            </g>
          );
        })}

        {/* EnKF Continuous Trajectory runs (fingerstick CGM-gap reconstruction) */}
        {estRuns.map((run, idx) =>
          run.length >= 2 ? (
            <g key={`est-${idx}`}>
              <path d={buildBandPath(run, 'p25', 'p75')} fill="#38bdf8" fillOpacity={0.14} />
              <polyline
                points={buildMedianLine(run)}
                fill="none"
                stroke="#38bdf8"
                strokeWidth={2.2}
                strokeDasharray="6 4"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </g>
          ) : null
        )}

        {/* Exact-minute Fingerstick Scatter Points */}
        {fingersticks.map((pt, i) => {
          const cx = xForMin(pt.minute_of_day);
          const cy = yForVal(pt.value);
          const color =
            pt.source === 'fingerstick_hi' || pt.value > 250 || pt.value < 70
              ? '#ef4444'
              : pt.value > 180
              ? '#f59e0b'
              : '#10b981';
          const showLabel = fingersticks.length <= 20;
          const labelY = cy - 9 < padTop + 10 ? cy + 15 : cy - 9;
          return (
            <g key={`fs-${i}`}>
              <circle
                cx={cx}
                cy={cy}
                r={5.2}
                fill={color}
                stroke={isDark ? '#0f172a' : '#ffffff'}
                strokeWidth={1.6}
              />
              {showLabel && (
                <text
                  x={cx}
                  y={labelY}
                  textAnchor="middle"
                  fontSize="10"
                  fontWeight={700}
                  fill={color}
                >
                  {pt.source === 'fingerstick_hi' ? 'HI' : Math.round(pt.value)}
                </text>
              )}
            </g>
          );
        })}

        {/* Invisible hourly hit zones for screen hover tooltip */}
        {hourly.map((h) => (
          <rect
            key={`hit-${h.hour}`}
            x={xForMin(h.hour * 60)}
            y={padTop}
            width={plotW / 24}
            height={plotH}
            fill="transparent"
            onMouseEnter={() => setHoverHour(h.hour)}
            onMouseLeave={() => setHoverHour(null)}
          />
        ))}
      </svg>

      {activeHover && activeHover.count > 0 && (
        <div
          className="no-print"
          style={{
            position: 'absolute',
            top: '6px',
            right: '52px',
            padding: '0.4rem 0.65rem',
            borderRadius: '8px',
            fontSize: '0.75rem',
            background: isDark ? 'rgba(15, 23, 42, 0.94)' : 'rgba(255, 255, 255, 0.96)',
            border: '1px solid var(--border-color)',
            color: 'var(--text-main)',
            pointerEvents: 'none',
            boxShadow: '0 4px 12px rgba(0,0,0,0.15)',
          }}
        >
          <strong>{formatHour12(activeHover.hour)}</strong> &bull; Median{' '}
          <strong>{Math.round(activeHover.median)}</strong> &bull; IQR{' '}
          {Math.round(activeHover.p25)}–{Math.round(activeHover.p75)} &bull; 10–90%{' '}
          {Math.round(activeHover.p10)}–{Math.round(activeHover.p90)} (n={activeHover.count})
        </div>
      )}
    </div>
  );
};

const EndoReportTab: React.FC<{ theme: string }> = ({ theme }) => {
  const [presetDays, setPresetDays] = useState<number>(14);
  const [customStart, setCustomStart] = useState<string>('');
  const [customEnd, setCustomEnd] = useState<string>('');
  const [report, setReport] = useState<EndoReportResponse | null>(null);
  const [loading, setLoading] = useState<boolean>(true);
  const [error, setError] = useState<string | null>(null);

  const loadReport = useCallback(async (opts: { days?: number; start?: string; end?: string }) => {
    setLoading(true);
    setError(null);
    try {
      const data = await fetchEndoReport(opts);
      setReport(data);
      setCustomStart(data.period.start_date);
      setCustomEnd(data.period.end_date);
    } catch (e: unknown) {
      setError(errorMessage(e, 'Failed to load Endocrinologist Report'));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    const run = async () => {
      await loadReport({ days: 14 });
    };
    void run();
  }, [loadReport]);

  const handlePreset = (d: number) => {
    setPresetDays(d);
    loadReport({ days: d });
  };

  const handleApplyCustom = (e: React.FormEvent) => {
    e.preventDefault();
    if (!customStart || !customEnd) return;
    setPresetDays(0);
    loadReport({ start: customStart, end: customEnd });
  };

  const handleJumpLatestCGM = () => {
    const cgmEnd = report?.period.latest_cgm_date;
    if (!cgmEnd) return;
    const cgmStart = shiftDateISO(cgmEnd, -13);
    setPresetDays(0);
    loadReport({ start: cgmStart, end: cgmEnd });
  };

  const k = report?.kpis;
  const prior = report?.prior_comparison;
  const estTir = report?.estimated_tir;
  const useEstimatedTir = Boolean(
    estTir?.available &&
      (report?.period.data_mode === 'fingerstick' ||
        (report?.period.data_mode === 'hybrid' && (k?.cgm_active_pct || 0) < 50))
  );
  const modeMeta = formatModeLabel(report?.period.data_mode || 'empty');
  const isCGMOrHybrid =
    report?.period.data_mode === 'cgm' || report?.period.data_mode === 'hybrid';
  const showFingerstickCol =
    (k?.fingerstick_readings || 0) > 0 ||
    report?.period.data_mode === 'fingerstick' ||
    report?.period.data_mode === 'hybrid';
  const showMealsCol = (k?.total_meals_logged || 0) > 0;

  const tirRows = k
    ? [
        {
          key: 'very_high',
          label: 'Very High (>250)',
          target: '<5%',
          pct: useEstimatedTir && estTir ? estTir.tar_very_high_pct : k.tar_very_high_pct,
          color: '#ea580c',
        },
        {
          key: 'high',
          label: 'High (181–250)',
          target: '<25% total',
          pct: useEstimatedTir && estTir ? estTir.tar_high_pct : k.tar_high_pct,
          color: '#f59e0b',
        },
        {
          key: 'in_range',
          label: 'Target Range (70–180)',
          target: '>=70%',
          pct: useEstimatedTir && estTir ? estTir.tir_pct : k.tir_pct,
          color: '#10b981',
        },
        {
          key: 'low',
          label: 'Low (54–69)',
          target: '<4% total',
          pct: useEstimatedTir && estTir ? estTir.tbr_low_pct : k.tbr_low_pct,
          color: '#f87171',
        },
        {
          key: 'very_low',
          label: 'Very Low (<54)',
          target: '<1%',
          pct: useEstimatedTir && estTir ? estTir.tbr_very_low_pct : k.tbr_very_low_pct,
          color: '#dc2626',
        },
      ]
    : [];

  return (
    <div className="endo-report-root custom-scroll">
      <div className="endo-report-sheet">
        {/* Controls Toolbar (hidden when printing) */}
        <div
          className="glass-panel endo-section no-print"
          style={{
            padding: '0.8rem 1.15rem',
            display: 'flex',
            flexWrap: 'wrap',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: '0.75rem',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
            <Calendar size={16} style={{ color: 'var(--accent-primary)' }} />
            {[7, 14, 30].map((d) => (
              <button
                key={d}
                type="button"
                onClick={() => handlePreset(d)}
                style={{
                  padding: '0.38rem 0.8rem',
                  borderRadius: '8px',
                  border:
                    presetDays === d
                      ? '1px solid var(--accent-primary)'
                      : '1px solid var(--border-color)',
                  background: presetDays === d ? 'rgba(20, 184, 166, 0.16)' : 'transparent',
                  color: presetDays === d ? 'var(--accent-primary)' : 'var(--text-main)',
                  fontWeight: 600,
                  fontSize: '0.82rem',
                  cursor: 'pointer',
                }}
              >
                {d} Days
              </button>
            ))}

            {report?.period.latest_cgm_date &&
              report.period.latest_cgm_date !== report.period.end_date && (
                <button
                  type="button"
                  onClick={handleJumpLatestCGM}
                  style={{
                    padding: '0.38rem 0.8rem',
                    borderRadius: '8px',
                    border: '1px solid rgba(56, 189, 248, 0.4)',
                    background: 'rgba(56, 189, 248, 0.12)',
                    color: '#38bdf8',
                    fontWeight: 600,
                    fontSize: '0.82rem',
                    cursor: 'pointer',
                  }}
                >
                  Latest CGM (14d to {report.period.latest_cgm_date})
                </button>
              )}
          </div>

          <form
            onSubmit={handleApplyCustom}
            style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}
          >
            <input
              type="date"
              value={customStart}
              onChange={(e) => setCustomStart(e.target.value)}
              style={{
                padding: '0.34rem 0.55rem',
                borderRadius: '8px',
                border: '1px solid var(--border-color)',
                background: 'var(--panel-bg)',
                color: 'var(--text-main)',
                fontSize: '0.82rem',
              }}
            />
            <span style={{ color: 'var(--text-muted)', fontSize: '0.82rem' }}>to</span>
            <input
              type="date"
              value={customEnd}
              onChange={(e) => setCustomEnd(e.target.value)}
              style={{
                padding: '0.34rem 0.55rem',
                borderRadius: '8px',
                border: '1px solid var(--border-color)',
                background: 'var(--panel-bg)',
                color: 'var(--text-main)',
                fontSize: '0.82rem',
              }}
            />
            <button
              type="submit"
              disabled={loading}
              style={{
                padding: '0.38rem 0.8rem',
                borderRadius: '8px',
                border: '1px solid var(--border-color)',
                background: 'var(--panel-bg)',
                color: 'var(--text-main)',
                fontWeight: 600,
                fontSize: '0.82rem',
                cursor: 'pointer',
                display: 'flex',
                alignItems: 'center',
                gap: '0.35rem',
              }}
            >
              <RefreshCw size={14} /> Apply
            </button>
            <button
              type="button"
              onClick={() => window.print()}
              style={{
                padding: '0.4rem 0.9rem',
                borderRadius: '8px',
                border: 'none',
                background: 'var(--accent-primary)',
                color: '#061214',
                fontWeight: 700,
                fontSize: '0.82rem',
                cursor: 'pointer',
                display: 'flex',
                alignItems: 'center',
                gap: '0.4rem',
              }}
            >
              <Printer size={15} /> Print / Save PDF
            </button>
          </form>
        </div>

        {error && (
          <div
            className="glass-panel endo-section"
            style={{
              padding: '0.9rem 1.15rem',
              borderColor: 'rgba(239, 68, 68, 0.45)',
              color: '#ef4444',
            }}
          >
            {error}
          </div>
        )}

        {loading && !report ? (
          <div
            className="glass-panel endo-section"
            style={{ padding: '2.5rem', textAlign: 'center', color: 'var(--text-muted)' }}
          >
            Generating clinical glycemic report...
          </div>
        ) : report && k ? (
          <>
            {/* Clinical Header */}
            <div className="glass-panel endo-section endo-print-card endo-header">
              <div>
                <h2 className="endo-title">Clinical Glycemic Summary — BetaDaemon</h2>
                <p className="endo-subtitle">
                  <strong>{report.period.start_date}</strong> to{' '}
                  <strong>{report.period.end_date}</strong> ({report.period.days} days) &bull;{' '}
                  {k.total_readings} BG readings across {k.active_days} active day(s)
                </p>
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.65rem', flexWrap: 'wrap' }}>
                <span
                  style={{
                    padding: '0.3rem 0.7rem',
                    borderRadius: '999px',
                    fontSize: '0.76rem',
                    fontWeight: 700,
                    background: modeMeta.bg,
                    color: modeMeta.color,
                  }}
                >
                  {modeMeta.text}
                </span>
                <span style={{ fontSize: '0.74rem', color: 'var(--text-muted)' }}>
                  Generated {new Date(report.period.generated_at).toLocaleString()}
                </span>
              </div>
            </div>

            {/* Profile: Clinical Ratios */}
            {report.profile && (
              <div className="glass-panel endo-section endo-print-card">
                <div className="endo-panel-heading" style={{ marginBottom: '0.5rem' }}>
                  <span>Profile — Clinical Ratios</span>
                  <span className="endo-muted-small">
                    {report.profile.is_calibrated
                      ? 'Calibrated to this patient (stubbington_map_v4)'
                      : 'Population baseline — model not yet calibrated'}
                  </span>
                </div>
                <div className="endo-kpi-grid">
                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Insulin-to-Carb Ratio (ICR)</span>
                    <span className="endo-kpi-value">1:{formatClinicalNumber(report.profile.icr)}g</span>
                    <span className="endo-kpi-sub">User clinical setting</span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Correction Factor (CF)</span>
                    <span className="endo-kpi-value">{formatClinicalNumber(report.profile.cf)} mg/dL/U</span>
                    <span className="endo-kpi-sub">User clinical setting</span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Target BG</span>
                    <span className="endo-kpi-value">{formatClinicalNumber(report.profile.target_bg)} mg/dL</span>
                    <span className="endo-kpi-sub">User clinical setting</span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Model-Discovered ICR</span>
                    <span
                      className="endo-kpi-value"
                      style={{
                        color:
                          report.profile.is_calibrated && report.profile.discovered_icr > 0
                            ? 'var(--accent-primary)'
                            : 'var(--text-muted)',
                      }}
                    >
                      {report.profile.is_calibrated && report.profile.discovered_icr > 0
                        ? `1:${report.profile.discovered_icr.toFixed(0)}g`
                        : 'Population baseline'}
                    </span>
                    <span className="endo-kpi-sub">
                      {report.profile.is_calibrated ? 'From calibrated ODE rollout' : 'Awaiting calibration'}
                    </span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Model-Discovered CF</span>
                    <span
                      className="endo-kpi-value"
                      style={{
                        color:
                          report.profile.is_calibrated && report.profile.discovered_cf > 0
                            ? 'var(--accent-primary)'
                            : 'var(--text-muted)',
                      }}
                    >
                      {report.profile.is_calibrated && report.profile.discovered_cf > 0
                        ? `${report.profile.discovered_cf.toFixed(0)} mg/dL/U`
                        : 'Population baseline'}
                    </span>
                    <span className="endo-kpi-sub">
                      {report.profile.is_calibrated ? 'From calibrated ODE rollout' : 'Awaiting calibration'}
                    </span>
                  </div>
                </div>

              </div>
            )}

            {/* Section 1: Executive 2-Column Hero Grid (TIR Stack Left + 2x3 KPIs Right) */}
            <div className="glass-panel endo-section endo-print-card">
              <div className="endo-hero-grid">
                {/* Left Column: ATTD Vertical TIR Stack + Breakdown */}
                <div className="endo-tir-panel">
                  <div className="endo-panel-heading">
                    <span>
                      {useEstimatedTir
                        ? 'Model-Estimated Continuous TIR (EnKF)'
                        : 'Time in Ranges (ADA / ATTD)'}
                    </span>
                    <span className="endo-muted-small">Goal &ge;70% in 70–180</span>
                  </div>
                  {useEstimatedTir && estTir && (
                    <div
                      style={{
                        display: 'flex',
                        flexWrap: 'wrap',
                        alignItems: 'center',
                        gap: '0.4rem',
                        marginBottom: '0.55rem',
                        fontSize: '0.72rem',
                      }}
                    >
                      <span
                        style={{
                          padding: '0.16rem 0.5rem',
                          borderRadius: '999px',
                          background: 'rgba(56, 189, 248, 0.14)',
                          color: '#38bdf8',
                          fontWeight: 700,
                        }}
                      >
                        Model-Estimated (Not CGM)
                      </span>
                      <span className="endo-muted-small">
                        {estTir.covered_hours.toFixed(1)}h covered across {estTir.span_count}{' '}
                        span(s) (&le;{estTir.max_gap_hours}h gap cap)
                      </span>
                    </div>
                  )}

                  {k.total_readings > 0 ? (
                    <>
                      <div className="endo-tir-layout">
                        <div className="endo-tir-vbar" aria-label="Time in Range stacked bar">
                          {tirRows.map((row) =>
                            row.pct > 0 ? (
                              <div
                                key={row.key}
                                title={`${row.label}: ${row.pct.toFixed(1)}%`}
                                style={{
                                  height: `${row.pct}%`,
                                  background: row.color,
                                  width: '100%',
                                }}
                              />
                            ) : null
                          )}
                        </div>

                        <div className="endo-tir-rows">
                          {tirRows.map((row) => (
                            <div key={row.key} className="endo-tir-row">
                              <span className="endo-tir-dot" style={{ background: row.color }} />
                              <div className="endo-tir-row-label">
                                <span className="endo-tir-name">{row.label}</span>
                                <span className="endo-tir-target">Target {row.target}</span>
                              </div>
                              <div className="endo-tir-row-val">
                                <div className="endo-tir-val-top">
                                  <strong>{row.pct.toFixed(1)}%</strong>
                                  {!useEstimatedTir && row.key === 'in_range' && prior && (
                                    <DeltaBadgePill
                                      delta={prior.tir_pct_delta}
                                      unit="%"
                                      decimals={1}
                                      polarity="higher_good"
                                    />
                                  )}
                                </div>
                                {useEstimatedTir && estTir && row.key === 'in_range' ? (
                                  <span className="endo-tir-hours">
                                    p10–90: {estTir.tir_low_pct.toFixed(0)}–{estTir.tir_high_pct.toFixed(0)}%
                                  </span>
                                ) : isCGMOrHybrid ? (
                                  <span className="endo-tir-hours">{formatHoursPerDay(row.pct)}</span>
                                ) : null}
                              </div>
                            </div>
                          ))}
                        </div>
                      </div>

                      {!useEstimatedTir && prior && (prior.tar_total_pct_delta != null || prior.tbr_total_pct_delta != null) && (
                        <div className="endo-prior-tir-row">
                          <span className="endo-muted-small">
                            vs. prior {report.period.days}d ({prior.prior_start_date} to {prior.prior_end_date}):
                          </span>
                          <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.3rem' }}>
                            <DeltaBadgePill
                              delta={prior.tar_total_pct_delta}
                              unit="%"
                              decimals={1}
                              polarity="lower_good"
                              label="TAR"
                            />
                            <DeltaBadgePill
                              delta={prior.tbr_total_pct_delta}
                              unit="%"
                              decimals={1}
                              polarity="lower_good"
                              label="TBR"
                            />
                          </div>
                        </div>
                      )}

                      {useEstimatedTir && estTir && (
                        <div
                          style={{
                            marginTop: '0.65rem',
                            padding: '0.5rem 0.65rem',
                            borderRadius: '8px',
                            border: '1px solid var(--border-color)',
                            background: 'rgba(148, 163, 184, 0.06)',
                            fontSize: '0.73rem',
                            lineHeight: 1.4,
                          }}
                        >
                          <div style={{ display: 'flex', justifyContent: 'space-between', flexWrap: 'wrap', gap: '0.35rem', fontWeight: 600 }}>
                            <span>Raw Fingerstick Checks (n={k.total_readings})</span>
                            <span>
                              TIR {k.tir_pct.toFixed(1)}% &bull; TAR {k.tar_total_pct.toFixed(1)}% &bull; TBR {k.tbr_total_pct.toFixed(1)}%
                            </span>
                          </div>
                          <div className="endo-muted-small" style={{ marginTop: '0.2rem' }}>
                            EnKF integrates the continuous 5-min trajectory between checks (Mean {estTir.mean_bg.toFixed(0)} mg/dL) to avoid symptomatic check-time sampling bias; raw check counts shown for auditability.
                          </div>
                        </div>
                      )}
                    </>
                  ) : (
                    <p className="endo-muted-small">No readings in this window.</p>
                  )}
                </div>

                {/* Right Column: 2x3 Clinical Metrics Grid */}
                <div className="endo-kpi-grid">
                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Mean Glucose</span>
                    <div className="endo-kpi-val-row">
                      <span className="endo-kpi-value">
                        {k.mean_bg > 0 ? `${k.mean_bg.toFixed(0)} mg/dL` : '—'}
                      </span>
                      {k.mean_bg > 0 && prior && (
                        <DeltaBadgePill
                          delta={prior.mean_bg_delta}
                          unit=" mg/dL"
                          decimals={0}
                          polarity="lower_good"
                        />
                      )}
                    </div>
                    <span className="endo-kpi-sub">
                      {k.sd_bg > 0 ? `SD ±${k.sd_bg.toFixed(0)} mg/dL` : 'Insufficient points'}
                      {k.hi_count > 0 ? ` • ${k.hi_count} HI` : ''}
                    </span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">GMI (Est. A1C)</span>
                    <div className="endo-kpi-val-row">
                      <span
                        className="endo-kpi-value"
                        style={{
                          color: k.gmi_reliable ? 'var(--accent-primary)' : 'var(--text-muted)',
                        }}
                      >
                        {k.gmi_reliable && k.gmi > 0 ? `${k.gmi.toFixed(1)}%` : '—'}
                      </span>
                      {k.gmi_reliable && k.gmi > 0 && prior && (
                        <DeltaBadgePill
                          delta={prior.gmi_delta}
                          unit="%"
                          decimals={2}
                          polarity="lower_good"
                        />
                      )}
                    </div>
                    <span className="endo-kpi-sub">
                      {k.gmi_reliable ? 'Sufficient data (>=3d)' : 'Needs >=14 checks & >=3d'}
                    </span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Variability (CV%)</span>
                    <div className="endo-kpi-val-row">
                      <span
                        className="endo-kpi-value"
                        style={{
                          color: !k.cv_reliable
                            ? 'var(--text-muted)'
                            : k.cv_pct <= 36
                            ? '#10b981'
                            : '#f59e0b',
                        }}
                      >
                        {k.cv_reliable && k.cv_pct > 0 ? `${k.cv_pct.toFixed(1)}%` : '—'}
                      </span>
                      {k.cv_reliable && k.cv_pct > 0 && prior && (
                        <DeltaBadgePill
                          delta={prior.cv_pct_delta}
                          unit="%"
                          decimals={1}
                          polarity="lower_good"
                        />
                      )}
                    </div>
                    <span className="endo-kpi-sub">
                      {k.cv_reliable ? 'Target <=36% stable' : 'Needs >=10 checks & >=2d'}
                    </span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Total Daily Insulin</span>
                    <div className="endo-kpi-val-row">
                      <span className="endo-kpi-value" style={{ color: '#0284c7' }}>
                        {k.avg_daily_tdd_u > 0 ? `${k.avg_daily_tdd_u.toFixed(1)}U` : '—'}
                      </span>
                      {k.avg_daily_tdd_u > 0 && prior && (
                        <DeltaBadgePill
                          delta={prior.avg_daily_tdd_u_delta}
                          unit="U"
                          decimals={1}
                          polarity="neutral"
                        />
                      )}
                    </div>
                    <span className="endo-kpi-sub">
                      Basal {k.avg_daily_basal_u.toFixed(1)}U ({k.basal_pct.toFixed(0)}%) • Bolus{' '}
                      {k.avg_daily_bolus_u.toFixed(1)}U
                    </span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">Avg Daily Carbs</span>
                    <div className="endo-kpi-val-row">
                      <span
                        className="endo-kpi-value"
                        style={{
                          color: k.total_meals_logged > 0 ? '#d97706' : 'var(--text-muted)',
                        }}
                      >
                        {k.total_meals_logged > 0 ? `${k.avg_daily_carbs_g.toFixed(0)}g` : 'Not logged'}
                      </span>
                      {k.total_meals_logged > 0 && prior && (
                        <DeltaBadgePill
                          delta={prior.avg_daily_carbs_g_delta}
                          unit="g"
                          decimals={0}
                          polarity="neutral"
                        />
                      )}
                    </div>
                    <span className="endo-kpi-sub">
                      {k.total_meals_logged} meals • {k.total_boluses_logged} boluses
                    </span>
                  </div>

                  <div className="endo-kpi-box">
                    <span className="endo-kpi-label">
                      {isCGMOrHybrid ? 'CGM Active Time' : 'Self-Monitoring'}
                    </span>
                    <span className="endo-kpi-value">
                      {isCGMOrHybrid
                        ? `${k.cgm_active_pct.toFixed(0)}%`
                        : `${k.checks_per_active_day.toFixed(1)}/d`}
                    </span>
                    <span className="endo-kpi-sub">
                      {isCGMOrHybrid
                        ? `${k.cgm_readings} CGM${k.fingerstick_readings > 0 ? ` + ${k.fingerstick_readings} BGM` : ''}`
                        : `${k.fingerstick_readings} checks across ${k.active_days}d`}
                    </span>
                  </div>
                </div>
              </div>
            </div>

            {k.total_readings > 0 && report.event_summary && (
              <EventSummaryStrip events={report.event_summary} />
            )}

            <AboutReportCallout />

            {report.best_day && (
              <BestDayCard bestDay={report.best_day} theme={theme} />
            )}

            {/* Section 2: Full-Width Vector SVG 24-Hour AGP Chart */}
            <div className="glass-panel endo-section endo-print-card">
              <div className="endo-panel-heading" style={{ marginBottom: '0.5rem' }}>
                <span>24-Hour Ambulatory Glucose Profile (AGP)</span>
                <div className="endo-agp-legend">
                  <span>
                    <i style={{ background: '#14b8a6' }} /> Median
                  </span>
                  <span>
                    <i style={{ background: 'rgba(20, 184, 166, 0.35)' }} /> 25–75% IQR
                  </span>
                  <span>
                    <i style={{ background: 'rgba(56, 189, 248, 0.25)' }} /> 10–90%
                  </span>
                  {(report.estimated_agp_hourly?.some((h) => h.count > 0) && report.period.data_mode === 'fingerstick') && (
                    <span>
                      <i style={{ background: '#38bdf8' }} /> EnKF Trajectory
                    </span>
                  )}
                  {(report.fingerstick_points?.length || 0) > 0 && (
                    <span>
                      <i style={{ background: '#ef4444', borderRadius: '50%' }} /> Fingerstick BGM
                    </span>
                  )}
                </div>
              </div>

              {k.total_readings > 0 ? (
                <AgpVectorChart
                  hourly={report.agp_hourly}
                  estimatedHourly={report.estimated_agp_hourly}
                  fingersticks={report.fingerstick_points || []}
                  dataMode={report.period.data_mode}
                  theme={theme}
                />
              ) : (
                <div style={{ padding: '2rem', textAlign: 'center', color: 'var(--text-muted)' }}>
                  No glucose readings recorded inside this date window.
                </div>
              )}
            </div>

            {/* Section 3: Model Insights & Clinical Pattern Callouts */}
            <div className="glass-panel endo-section endo-print-card">
              <div
                className="endo-panel-heading"
                style={{ marginBottom: '0.65rem', justifyContent: 'flex-start', gap: '0.45rem' }}
              >
                <Activity size={16} style={{ color: 'var(--accent-primary)' }} />
                <span>Clinical Insights &amp; Model Observations</span>
              </div>
              <div className="endo-insights-grid">
                {report.insights.map((ins) => {
                  const accent =
                    ins.severity === 'warning'
                      ? { color: '#d97706', icon: <AlertTriangle size={15} color="#d97706" /> }
                      : ins.severity === 'positive'
                      ? { color: '#059669', icon: <CheckCircle2 size={15} color="#059669" /> }
                      : { color: '#0284c7', icon: <Info size={15} color="#0284c7" /> };

                  return (
                    <div
                      key={ins.id}
                      className="endo-insight-card"
                      style={{ borderLeft: `3px solid ${accent.color}` }}
                    >
                      <div className="endo-insight-top">
                        <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem' }}>
                          {accent.icon}
                          <span className="endo-insight-title">
                            {ins.print_title ? (
                              <>
                                <span className="screen-only">{ins.title}</span>
                                <span className="print-only">{ins.print_title}</span>
                              </>
                            ) : (
                              ins.title
                            )}
                          </span>
                        </div>
                        <span className="endo-insight-metric">{ins.metric}</span>
                      </div>
                      <p className="endo-insight-body">
                        {ins.print_summary ? (
                          <>
                            <span className="screen-only">{ins.summary}</span>
                            <span className="print-only">{ins.print_summary}</span>
                          </>
                        ) : (
                          ins.summary
                        )}
                      </p>
                    </div>
                  );
                })}
              </div>
            </div>

            {k.total_readings > 0 && report.time_of_day && report.time_of_day.length > 0 && (
              <TimeOfDayCard blocks={report.time_of_day} />
            )}

            {report.weekday_weekend && (
              <WeekdayWeekendCard data={report.weekday_weekend} />
            )}

            {/* Section 4: Adaptive Daily Log (starts Page 2 in print when >3 days) */}
            <div
              className={`glass-panel endo-section endo-print-card ${
                report.daily_log.length > 3 ? 'endo-page-break' : ''
              }`}
            >
              <div className="endo-panel-heading" style={{ marginBottom: '0.65rem' }}>
                <span>Daily Glucose, Insulin &amp; Event Log</span>
                <span className="endo-muted-small">
                  {report.daily_log.length} day(s)
                  {!showMealsCol ? ' • No meals logged in window' : ''}
                </span>
              </div>

              {report.daily_log.length === 0 ? (
                <div style={{ padding: '1.25rem', textAlign: 'center', color: 'var(--text-muted)' }}>
                  <p style={{ margin: '0 0 0.75rem' }}>
                    No daily fingerstick, CGM, meal, or bolus events in this range.
                  </p>
                  {report.period.latest_cgm_date && (
                    <button
                      type="button"
                      className="no-print"
                      onClick={handleJumpLatestCGM}
                      style={{
                        padding: '0.45rem 0.9rem',
                        borderRadius: '8px',
                        border: '1px solid var(--accent-primary)',
                        background: 'rgba(20, 184, 166, 0.14)',
                        color: 'var(--accent-primary)',
                        fontWeight: 600,
                        cursor: 'pointer',
                      }}
                    >
                      Jump to Latest CGM Window ({report.period.latest_cgm_date})
                    </button>
                  )}
                </div>
              ) : (
                <div style={{ overflowX: 'auto' }}>
                  <table className="endo-table">
                    <thead>
                      <tr>
                        <th>Date</th>
                        <th>Mean / Range / TIR</th>
                        {showFingerstickCol && <th>Fingersticks (Capillary)</th>}
                        {showMealsCol && <th>Meals &amp; Carbs</th>}
                        <th>Insulin Boluses</th>
                      </tr>
                    </thead>
                    <tbody>
                      {report.daily_log.map((day) => (
                        <tr key={day.date}>
                          <td style={{ whiteSpace: 'nowrap' }}>
                            <div style={{ fontWeight: 700, color: 'var(--text-main)' }}>
                              {day.day_label}
                            </div>
                            <div className="endo-muted-small">{day.date}</div>
                            {day.site_change_note && (
                              <div
                                style={{
                                  marginTop: '0.2rem',
                                  fontSize: '0.72rem',
                                  color: '#0284c7',
                                  maxWidth: '170px',
                                  whiteSpace: 'normal',
                                }}
                              >
                                {day.site_change_note}
                              </div>
                            )}
                          </td>

                          <td style={{ whiteSpace: 'nowrap' }}>
                            <div style={{ fontWeight: 700, color: 'var(--text-main)' }}>
                              {day.mean_bg > 0
                                ? `${day.mean_bg.toFixed(0)} mg/dL`
                                : day.hi_count > 0
                                ? 'HI (>600)'
                                : '—'}
                            </div>
                            {day.max_bg > 0 && (
                              <div className="endo-muted-small">
                                {day.min_bg.toFixed(0)}–{day.max_bg.toFixed(0)} mg/dL
                              </div>
                            )}
                            <div
                              style={{
                                display: 'flex',
                                alignItems: 'center',
                                gap: '0.4rem',
                                marginTop: '0.2rem',
                              }}
                            >
                              <div
                                style={{
                                  width: '48px',
                                  height: '6px',
                                  borderRadius: '99px',
                                  background: 'rgba(148, 163, 184, 0.25)',
                                  overflow: 'hidden',
                                }}
                              >
                                <div
                                  style={{
                                    width: `${day.tir_pct}%`,
                                    height: '100%',
                                    background: day.tir_pct >= 70 ? '#10b981' : '#f59e0b',
                                  }}
                                />
                              </div>
                              <span className="endo-muted-small">
                                {day.tir_pct.toFixed(0)}%
                                {day.cgm_count > 0 ? ` • ${day.cgm_count}` : ''}
                              </span>
                            </div>
                          </td>

                          {showFingerstickCol && (
                            <td>
                              {day.fingersticks.length === 0 ? (
                                <span className="endo-muted-small">
                                  {day.cgm_count > 0 ? 'CGM only' : 'None'}
                                </span>
                              ) : (
                                <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.3rem' }}>
                                  {day.fingersticks.map((fs, idx) => (
                                    <span
                                      key={idx}
                                      className="endo-pill"
                                      style={bgBadgeStyle(fs.value, fs.source)}
                                    >
                                      <Droplet size={10} />
                                      {fs.time}:{' '}
                                      {fs.source === 'fingerstick_hi'
                                        ? 'HI (>600)'
                                        : `${fs.value.toFixed(0)}`}
                                    </span>
                                  ))}
                                </div>
                              )}
                            </td>
                          )}

                          {showMealsCol && (
                            <td>
                              {day.meals.length === 0 ? (
                                <span className="endo-muted-small">—</span>
                              ) : (
                                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem' }}>
                                  <div style={{ fontWeight: 700, color: '#d97706', fontSize: '0.76rem' }}>
                                    Total: {day.total_carbs_g.toFixed(0)}g ({day.meal_count})
                                  </div>
                                  {day.meals.map((m, idx) => (
                                    <div
                                      key={idx}
                                      style={{
                                        fontSize: '0.75rem',
                                        color: 'var(--text-main)',
                                        display: 'flex',
                                        alignItems: 'center',
                                        gap: '0.28rem',
                                      }}
                                    >
                                      <Utensils size={10} style={{ color: 'var(--text-muted)' }} />
                                      <span>
                                        {m.time} &bull; <strong>{m.carbs_g.toFixed(0)}g</strong> ({formatMealDisplayName(m.name)})
                                      </span>
                                    </div>
                                  ))}
                                </div>
                              )}
                            </td>
                          )}

                          <td>
                            {day.boluses.length === 0 ? (
                              <span className="endo-muted-small">—</span>
                            ) : (
                              <div style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                                <div style={{ fontWeight: 700, color: '#0284c7', fontSize: '0.76rem' }}>
                                  Total: {day.total_bolus_u.toFixed(2)}U ({day.bolus_count})
                                </div>
                                <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.28rem' }}>
                                  {day.boluses.map((b, idx) => (
                                    <span
                                      key={idx}
                                      className="endo-pill"
                                      style={{
                                        background: 'rgba(56, 189, 248, 0.12)',
                                        border: '1px solid rgba(56, 189, 248, 0.3)',
                                        color: '#0284c7',
                                      }}
                                    >
                                      <Syringe size={10} />
                                      {b.time}: {b.units.toFixed(2)}U
                                    </span>
                                  ))}
                                </div>
                              </div>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </>
        ) : null}
      </div>
    </div>
  );
};

export default EndoReportTab;
