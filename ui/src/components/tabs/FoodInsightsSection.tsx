import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  ComposedChart,
  Line,
  ReferenceLine,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import { AlertCircle, RefreshCw, Sparkles, Utensils } from 'lucide-react';
import { fetchFoodCorrelations, isAbortError } from '../../api';
import type { FoodCorrelationsResponse } from '../../types';
import useMediaQuery from '../../hooks/useMediaQuery';
import { getNutriscoreMeta } from '../FoodLibrary/giTiers';
import { formatSignedMgdl, surpriseRowViewModel } from './surpriseLeaderboard';

interface FoodInsightsSectionProps {
  theme: string;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const FoodInsightsSection: React.FC<FoodInsightsSectionProps> = ({ theme, showNotification }) => {
  const [insightDays, setInsightDays] = useState<number>(90);
  const [data, setData] = useState<FoodCorrelationsResponse | null>(null);
  const [loading, setLoading] = useState<boolean>(false);
  const abortRef = useRef<AbortController | null>(null);
  // App-wide mobile breakpoint (< 640px): the surprise leaderboard stacks
  // into cards instead of a 5-column table so nothing overflows at 375px.
  const isMobileViewport = useMediaQuery('(max-width: 639px)');

  const loadInsights = useCallback(
    async (signal?: AbortSignal) => {
      const controller = signal ? null : new AbortController();
      if (controller) {
        abortRef.current?.abort();
        abortRef.current = controller;
      }
      const activeSignal = signal ?? controller!.signal;
      setLoading(true);
      try {
        const res = await fetchFoodCorrelations(insightDays, activeSignal);
        if (!activeSignal.aborted) {
          setData(res);
        }
      } catch (err: unknown) {
        if (!isAbortError(err) && !activeSignal.aborted) {
          showNotification('Failed to load food & metabolic insights', 'error');
        }
      } finally {
        if (!activeSignal.aborted) {
          setLoading(false);
        }
      }
    },
    [insightDays, showNotification]
  );

  useEffect(() => {
    const controller = new AbortController();
    const run = async () => {
      await loadInsights(controller.signal);
    };
    void run();
    return () => {
      controller.abort();
      abortRef.current?.abort();
    };
  }, [loadInsights]);

  const cardStyle: React.CSSProperties = {
    background: 'var(--bg-inset)',
    border: '1px solid var(--border-subtle)',
    borderRadius: '12px',
    padding: '1rem',
  };

  const tooltipStyle: React.CSSProperties = {
    background: theme === 'dark' ? 'rgba(15, 23, 42, 0.95)' : 'rgba(255, 255, 255, 0.95)',
    border: '1px solid var(--border-color)',
    borderRadius: '8px',
    fontSize: '0.78rem',
  };

  return (
    <section
      aria-label="Food and Metabolic Insights"
      style={{
        marginTop: '1.35rem',
        paddingTop: '1.15rem',
        borderTop: '1px solid var(--border-subtle)',
        display: 'flex',
        flexDirection: 'column',
        gap: '1rem',
        paddingBottom: '1rem',
      }}
    >
      {/* Section Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
        <div>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
            <Sparkles size={18} color="var(--accent-primary)" />
            <h3 style={{ margin: 0, fontFamily: 'var(--font-title)', fontSize: '1.12rem', color: 'var(--text-main)' }}>
              Food &amp; Metabolic Insights
            </h3>
            {data && (
              <span className="foodlib-count-pill tabular-nums">
                {data.evaluated_meals_count} evaluated · {data.excluded_meals_count} excluded
              </span>
            )}
          </div>
          <p style={{ margin: '0.15rem 0 0', fontSize: '0.77rem', color: 'var(--text-muted)' }}>
            Cross-correlates Food Library quality metadata (NOVA, Nutri-Score, saturated fat, additives) against post-meal prediction residuals while excluding failed-site &amp; anomaly windows.
          </p>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: '0.55rem' }}>
          <select
            value={insightDays}
            onChange={(e) => setInsightDays(Number(e.target.value))}
            aria-label="Insights lookback window"
            style={{
              padding: '0.38rem 0.7rem',
              background: 'var(--bg-inset)',
              border: '1px solid var(--border-subtle)',
              borderRadius: '8px',
              color: 'var(--text-main)',
              fontSize: '0.8rem',
              fontWeight: 600,
            }}
          >
            <option value={30}>30 Days</option>
            <option value={60}>60 Days</option>
            <option value={90}>90 Days</option>
            <option value={180}>180 Days</option>
          </select>
          <button
            type="button"
            className="btn-secondary"
            onClick={() => loadInsights()}
            disabled={loading}
            style={{ fontSize: '0.78rem', padding: '0.4rem 0.8rem', display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}
          >
            <RefreshCw size={13} />
            {loading ? 'Refreshing...' : 'Refresh'}
          </button>
        </div>
      </div>

      {/* Sparse data notice */}
      {data && data.sparse_data && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: '0.55rem',
            padding: '0.65rem 0.9rem',
            borderRadius: '10px',
            background: 'var(--bg-inset)',
            border: '1px solid var(--border-subtle)',
            fontSize: '0.79rem',
            color: 'var(--text-muted)',
          }}
        >
          <AlertCircle size={15} color="var(--accent-cyan)" style={{ flexShrink: 0 }} />
          <span>
            Early signal / sparse sample ({data.evaluated_meals_count} evaluated meals, {data.diet_quality_drift.total_tagged_meals} tagged meals in last {data.days}d). Log meals via Food Library components and scan barcodes to enrich correlations.
          </span>
        </div>
      )}

      {/* 1. Model Surprise Leaderboard */}
      <div style={cardStyle}>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', marginBottom: '0.65rem', gap: '0.5rem', flexWrap: 'wrap' }}>
          <div>
            <h4 style={{ margin: 0, fontSize: '0.95rem', color: 'var(--text-main)' }}>Model Surprise Leaderboard (0–4h)</h4>
            <span style={{ fontSize: '0.73rem', color: 'var(--text-muted)' }}>
              Signed residual (actual − predicted BG). Positive = hits harder than ODE expects; negative = slower/lighter.
            </span>
          </div>
        </div>

        {!data || data.surprise_leaderboard.length === 0 ? (
          <div style={{ padding: '1.25rem 0.5rem', textAlign: 'center', color: 'var(--text-muted)', fontSize: '0.82rem' }}>
            <Utensils size={26} style={{ opacity: 0.25, marginBottom: '0.4rem' }} />
            <div>No linked meals with 0–4h post-meal BG readings in this window yet.</div>
          </div>
        ) : isMobileViewport ? (
          <div className="tabular-nums" style={{ display: 'flex', flexDirection: 'column', gap: '0.6rem' }}>
            {data.surprise_leaderboard.slice(0, 12).map((row) => {
              const vm = surpriseRowViewModel(row);
              return (
                <div
                  key={vm.foodId}
                  style={{
                    background: 'var(--bg-surface)',
                    border: '1px solid var(--border-subtle)',
                    borderRadius: '10px',
                    padding: '0.7rem 0.8rem',
                    display: 'flex',
                    flexDirection: 'column',
                    gap: '0.4rem',
                  }}
                >
                  <div>
                    <div style={{ fontWeight: 600, color: 'var(--text-main)' }}>{vm.foodName}</div>
                    {vm.brand && <div style={{ fontSize: '0.72rem', color: 'var(--text-muted)' }}>{vm.brand}</div>}
                  </div>
                  <div style={{ display: 'flex', alignItems: 'baseline', gap: '0.45rem', flexWrap: 'wrap' }}>
                    <strong style={{ color: vm.surpriseColor }}>{vm.surpriseLabel}</strong>
                    <span style={{ fontSize: '0.7rem', color: 'var(--text-muted)' }}>{vm.rmseLabel}</span>
                  </div>
                  <div style={{ display: 'flex', gap: '0.9rem', flexWrap: 'wrap', fontSize: '0.76rem', color: 'var(--text-secondary)' }}>
                    <span>
                      Logs: <b style={{ color: 'var(--text-main)' }}>{vm.logsLabel}</b>
                    </span>
                    <span>
                      Sat Fat: <b style={{ color: 'var(--text-main)' }}>{vm.satFatLabel}</b>
                    </span>
                  </div>
                  <div style={{ display: 'flex', gap: '0.3rem', flexWrap: 'wrap', alignItems: 'center' }}>
                    {vm.novaPill ? (
                      <span
                        className="quality-pill"
                        title={vm.novaPill.label}
                        style={{ color: vm.novaPill.color, background: vm.novaPill.bg, borderColor: vm.novaPill.border }}
                      >
                        {vm.novaPill.short}
                      </span>
                    ) : (
                      <span style={{ color: 'var(--text-muted)', fontSize: '0.74rem' }}>—</span>
                    )}
                    {vm.nutriscorePill && (
                      <span
                        className="quality-pill"
                        title={vm.nutriscorePill.label}
                        style={{ color: vm.nutriscorePill.color, background: vm.nutriscorePill.bg, borderColor: vm.nutriscorePill.border }}
                      >
                        {vm.nutriscorePill.short}
                      </span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        ) : (
          <div style={{ overflowX: 'auto' }}>
            <table className="tabular-nums" style={{ width: '100%', borderCollapse: 'collapse', fontSize: '0.8rem' }}>
              <thead>
                <tr style={{ borderBottom: '1px solid var(--border-subtle)', color: 'var(--text-muted)', textAlign: 'left' }}>
                  <th style={{ padding: '0.45rem 0.5rem' }}>Food</th>
                  <th style={{ padding: '0.45rem 0.5rem' }}>Logs</th>
                  <th style={{ padding: '0.45rem 0.5rem' }}>Mean Surprise</th>
                  <th style={{ padding: '0.45rem 0.5rem' }}>Sat Fat</th>
                  <th style={{ padding: '0.45rem 0.5rem' }}>NOVA / Nutri-Score</th>
                </tr>
              </thead>
              <tbody>
                {data.surprise_leaderboard.slice(0, 12).map((row) => {
                  const vm = surpriseRowViewModel(row);
                  return (
                    <tr key={vm.foodId} style={{ borderBottom: '1px solid var(--border-subtle)' }}>
                      <td style={{ padding: '0.5rem' }}>
                        <div style={{ fontWeight: 600, color: 'var(--text-main)' }}>{vm.foodName}</div>
                        {vm.brand && <div style={{ fontSize: '0.72rem', color: 'var(--text-muted)' }}>{vm.brand}</div>}
                      </td>
                      <td style={{ padding: '0.5rem' }}>
                        <span>{vm.sampleCount}</span>
                        {vm.lowSample && (
                          <span style={{ marginLeft: '0.35rem', fontSize: '0.68rem', color: 'var(--text-muted)' }}>
                            (low n)
                          </span>
                        )}
                      </td>
                      <td style={{ padding: '0.5rem' }}>
                        <strong style={{ color: vm.surpriseColor }}>{vm.surpriseLabel}</strong>
                        <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)' }}>{vm.rmseLabel}</div>
                      </td>
                      <td style={{ padding: '0.5rem', color: 'var(--text-secondary)' }}>{vm.satFatLabel}</td>
                      <td style={{ padding: '0.5rem' }}>
                        <div style={{ display: 'flex', gap: '0.3rem', flexWrap: 'wrap' }}>
                          {vm.novaPill ? (
                            <span
                              className="quality-pill"
                              title={vm.novaPill.label}
                              style={{ color: vm.novaPill.color, background: vm.novaPill.bg, borderColor: vm.novaPill.border }}
                            >
                              {vm.novaPill.short}
                            </span>
                          ) : (
                            <span style={{ color: 'var(--text-muted)', fontSize: '0.74rem' }}>—</span>
                          )}
                          {vm.nutriscorePill && (
                            <span
                              className="quality-pill"
                              title={vm.nutriscorePill.label}
                              style={{ color: vm.nutriscorePill.color, background: vm.nutriscorePill.bg, borderColor: vm.nutriscorePill.border }}
                            >
                              {vm.nutriscorePill.short}
                            </span>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {/* 2 & 3. NOVA Matrix Effect + Saturated Fat vs. Late Resistance */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(300px, 1fr))', gap: '0.9rem' }}>
        {/* NOVA Matrix Effect */}
        <div style={cardStyle}>
          <div style={{ marginBottom: '0.6rem' }}>
            <h4 style={{ margin: 0, fontSize: '0.95rem', color: 'var(--text-main)' }}>NOVA Processing Matrix (0–4h)</h4>
            <span style={{ fontSize: '0.73rem', color: 'var(--text-muted)' }}>
              Mean residual &amp; MAE grouped by NOVA 1–4 ultra-processing tier.
            </span>
          </div>

          <div style={{ height: 180, width: '100%' }}>
            <ResponsiveContainer width="100%" height="100%">
              <BarChart
                data={(data?.nova_matrix ?? []).map((b) => ({
                  ...b,
                  name: `NOVA ${b.nova_group}`,
                }))}
                margin={{ top: 8, right: 10, left: -18, bottom: 0 }}
              >
                <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.05)' : 'rgba(0,0,0,0.05)'} />
                <XAxis dataKey="name" fontSize={11} stroke="var(--text-muted)" />
                <YAxis fontSize={11} stroke="var(--text-muted)" />
                <ReferenceLine y={0} stroke="var(--border-strong)" />
                <Tooltip
                  contentStyle={tooltipStyle}
                  formatter={(value: unknown, name: unknown) => [
                    `${Number(value).toFixed(1)} mg/dL`,
                    name === 'mean_residual_mgdl' ? 'Mean Residual' : String(name ?? ''),
                  ]}
                />
                <Bar dataKey="mean_residual_mgdl" isAnimationActive={false} radius={[4, 4, 0, 0]}>
                  {(data?.nova_matrix ?? []).map((b) => (
                    <Cell
                      key={b.nova_group}
                      fill={b.meal_count === 0 ? 'var(--border-subtle)' : b.nova_group === 4 ? '#ef4444' : b.nova_group === 3 ? '#f59e0b' : '#10b981'}
                    />
                  ))}
                </Bar>
              </BarChart>
            </ResponsiveContainer>
          </div>

          <div className="tabular-nums" style={{ display: 'grid', gridTemplateColumns: 'repeat(2, 1fr)', gap: '0.45rem', marginTop: '0.55rem' }}>
            {(data?.nova_matrix ?? []).map((b) => (
              <div
                key={b.nova_group}
                style={{
                  background: 'var(--bg-surface)',
                  border: '1px solid var(--border-subtle)',
                  borderRadius: '8px',
                  padding: '0.45rem 0.6rem',
                  fontSize: '0.75rem',
                }}
              >
                <div style={{ display: 'flex', justifyContent: 'space-between', fontWeight: 600 }}>
                  <span>NOVA {b.nova_group}</span>
                  <span style={{ color: 'var(--text-muted)' }}>n={b.meal_count}</span>
                </div>
                <div style={{ color: 'var(--text-muted)', marginTop: '0.15rem' }}>
                  {b.meal_count > 0
                    ? `${formatSignedMgdl(b.mean_residual_mgdl)} mg/dL · MAE ${b.mae_mgdl.toFixed(1)}`
                    : 'No samples yet'}
                </div>
              </div>
            ))}
          </div>
        </div>

        {/* Saturated Fat vs. Late Resistance */}
        <div style={cardStyle}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: '0.5rem', marginBottom: '0.6rem', flexWrap: 'wrap' }}>
            <div>
              <h4 style={{ margin: 0, fontSize: '0.95rem', color: 'var(--text-main)' }}>Saturated Fat vs. Late Resistance (3–6h)</h4>
              <span style={{ fontSize: '0.73rem', color: 'var(--text-muted)' }}>
                Late post-prandial drift by saturated fat load.
              </span>
            </div>
            {data && (
              <div className="tabular-nums" style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap' }}>
                <span className="gi-pill">
                  r (g): {data.saturated_fat_impact.sat_fat_grams_r != null ? data.saturated_fat_impact.sat_fat_grams_r.toFixed(2) : 'n/a'}
                </span>
                <span className="gi-pill">
                  r (ratio): {data.saturated_fat_impact.sat_fat_ratio_r != null ? data.saturated_fat_impact.sat_fat_ratio_r.toFixed(2) : 'n/a'}
                </span>
              </div>
            )}
          </div>

          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.55rem' }}>
            {(data?.saturated_fat_impact.buckets ?? []).map((b) => {
              const barColor = b.mean_late_residual_mgdl >= 15 ? '#ef4444' : b.mean_late_residual_mgdl >= 5 ? '#f59e0b' : '#10b981';
              const pctWidth = Math.min(100, Math.max(4, Math.abs(b.mean_late_residual_mgdl) * 1.5));
              return (
                <div
                  key={b.bucket}
                  className="tabular-nums"
                  style={{
                    background: 'var(--bg-surface)',
                    border: '1px solid var(--border-subtle)',
                    borderRadius: '8px',
                    padding: '0.55rem 0.7rem',
                  }}
                >
                  <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: '0.79rem', fontWeight: 600 }}>
                    <span>{b.label}</span>
                    <span style={{ color: b.meal_count > 0 ? barColor : 'var(--text-muted)' }}>
                      {b.meal_count > 0 ? `${formatSignedMgdl(b.mean_late_residual_mgdl)} mg/dL` : 'No data'}
                    </span>
                  </div>
                  <div
                    style={{
                      height: '6px',
                      borderRadius: '999px',
                      background: 'var(--bg-inset)',
                      margin: '0.4rem 0',
                      overflow: 'hidden',
                    }}
                  >
                    <div
                      style={{
                        width: b.meal_count > 0 ? `${pctWidth}%` : '0%',
                        height: '100%',
                        background: barColor,
                        borderRadius: '999px',
                      }}
                    />
                  </div>
                  <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: '0.71rem', color: 'var(--text-muted)' }}>
                    <span>
                      {b.meal_count} meals ({b.observation_count} pts){b.low_sample && b.meal_count > 0 ? ' · low n' : ''}
                    </span>
                    <span>
                      {b.meal_count > 0
                        ? `Avg ${b.avg_sat_fat_g.toFixed(1)}g (${Math.round(b.avg_sat_fat_ratio * 100)}% of fat) · MAE ${b.mae_late_mgdl.toFixed(1)}`
                        : '—'}
                    </span>
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      </div>

      {/* 4. Passive Diet-Quality Drift */}
      <div style={cardStyle}>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap', marginBottom: '0.75rem' }}>
          <div>
            <h4 style={{ margin: 0, fontSize: '0.95rem', color: 'var(--text-main)' }}>Passive Diet-Quality Drift</h4>
            <span style={{ fontSize: '0.73rem', color: 'var(--text-muted)' }}>
              Weekly share of NOVA 4 ultra-processed meals/calories, Nutri-Score distribution, and additive density.
            </span>
          </div>
          {data && (
            <div className="tabular-nums" style={{ display: 'flex', gap: '0.45rem', flexWrap: 'wrap' }}>
              <span className="gi-pill">
                NOVA 4 Meals: <strong>{data.diet_quality_drift.overall_nova_4_meal_pct.toFixed(0)}%</strong>
              </span>
              <span className="gi-pill">
                NOVA 4 kcal: <strong>{data.diet_quality_drift.overall_nova_4_kcal_pct.toFixed(0)}%</strong>
              </span>
              <span className="gi-pill">
                Avg Additives: <strong>{data.diet_quality_drift.avg_additives_per_meal != null ? data.diet_quality_drift.avg_additives_per_meal.toFixed(1) : '—'}</strong>
              </span>
            </div>
          )}
        </div>

        {/* Nutri-Score Distribution Pills */}
        {data && (
          <div className="tabular-nums" style={{ display: 'flex', gap: '0.45rem', flexWrap: 'wrap', marginBottom: '0.75rem' }}>
            {data.diet_quality_drift.nutriscore_distribution.map((ns) => {
              const meta = getNutriscoreMeta(ns.grade);
              return (
                <div
                  key={ns.grade}
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: '0.35rem',
                    padding: '0.28rem 0.55rem',
                    borderRadius: '8px',
                    background: 'var(--bg-surface)',
                    border: '1px solid var(--border-subtle)',
                    fontSize: '0.75rem',
                  }}
                >
                  <span
                    className="quality-pill"
                    style={meta ? { color: meta.color, background: meta.bg, borderColor: meta.border } : undefined}
                  >
                    {ns.grade.toUpperCase()}
                  </span>
                  <span style={{ color: 'var(--text-main)', fontWeight: 600 }}>{ns.count}</span>
                  <span style={{ color: 'var(--text-muted)' }}>({ns.pct.toFixed(0)}%)</span>
                </div>
              );
            })}
          </div>
        )}

        {!data || data.diet_quality_drift.weekly.length === 0 ? (
          <div style={{ padding: '1rem 0.5rem', textAlign: 'center', color: 'var(--text-muted)', fontSize: '0.8rem' }}>
            No NOVA-tagged meals logged in this window yet.
          </div>
        ) : (
          <div style={{ height: 190, width: '100%' }}>
            <ResponsiveContainer width="100%" height="100%">
              <ComposedChart data={data.diet_quality_drift.weekly} margin={{ top: 8, right: 12, left: -16, bottom: 0 }}>
                <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.05)' : 'rgba(0,0,0,0.05)'} />
                <XAxis dataKey="week_start" fontSize={11} stroke="var(--text-muted)" />
                <YAxis domain={[0, 100]} fontSize={11} stroke="var(--text-muted)" tickFormatter={(v) => `${v}%`} />
                <Tooltip
                  contentStyle={tooltipStyle}
                  formatter={(value: unknown, name: unknown) => [
                    `${Number(value).toFixed(1)}%`,
                    name === 'nova_4_meal_pct' ? 'NOVA 4 Meals %' : 'NOVA 4 kcal %',
                  ]}
                />
                <Bar dataKey="nova_4_meal_pct" fill="#f97316" fillOpacity={0.75} isAnimationActive={false} radius={[4, 4, 0, 0]} name="nova_4_meal_pct" />
                <Line type="monotone" dataKey="nova_4_kcal_pct" stroke="#ef4444" strokeWidth={2} dot={{ r: 3 }} isAnimationActive={false} name="nova_4_kcal_pct" />
              </ComposedChart>
            </ResponsiveContainer>
          </div>
        )}
      </div>
    </section>
  );
};

export default FoodInsightsSection;
