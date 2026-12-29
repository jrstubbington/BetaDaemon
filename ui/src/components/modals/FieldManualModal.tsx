import React, { useEffect, useState } from 'react';
import {
  Activity,
  BookOpen,
  Camera,
  CheckCircle2,
  Droplet,
  HeartPulse,
  Settings,
  Syringe,
  Tag,
  UtensilsCrossed,
  X,
} from 'lucide-react';
import {
  CHART_BG_MAX,
  CHART_BG_MIN,
  ENGINE_LOOPS,
  FIELD_MANUAL_CHAPTERS,
  FLUX_CHART_GEO,
  GLUCOSE_CHART_GEO,
  SANDBOX_MEALS,
  SANDBOX_MEAL_ORDER,
  buildAreaPath,
  buildLinePath,
  mapChartX,
  mapChartY,
  type EngineLoopId,
  type FieldManualChapterId,
  type SandboxMealId,
  type SandboxMode,
} from './fieldManualData';

export interface FieldManualModalProps {
  initialChapter?: FieldManualChapterId;
  initialShowFluxes?: boolean;
  onClose: () => void;
  onOpenQuickSetup: () => void;
  onOpenFoodLibrary: () => void;
  onLogSiteChange: () => void;
  onOpenProfile: () => void;
}

const TIME_TICKS = [0, 60, 120, 180, 240, 300, 360] as const;
const BG_TICKS = [70, 120, 180, 240] as const;

function formatTickLabel(tMin: number): string {
  if (tMin === 0) return 'Meal';
  return `+${tMin / 60}h`;
}

const ACCENT_HEX: Record<string, string> = {
  teal: '#14b8a6',
  amber: '#f59e0b',
  violet: '#a78bfa',
  emerald: '#10b981',
};

const FieldManualModal: React.FC<FieldManualModalProps> = ({
  initialChapter = 'sandbox',
  initialShowFluxes = false,
  onClose,
  onOpenQuickSetup,
  onOpenFoodLibrary,
  onLogSiteChange,
  onOpenProfile,
}) => {
  const [chapter, setChapter] = useState<FieldManualChapterId>(initialChapter);
  const [mealId, setMealId] = useState<SandboxMealId>('pizza');
  const [sandboxMode, setSandboxMode] = useState<SandboxMode>('betadaemon');
  const [showFluxes, setShowFluxes] = useState<boolean>(initialShowFluxes);
  const [activeLoopId, setActiveLoopId] = useState<EngineLoopId>('gut');

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose]);

  const activeMeal = SANDBOX_MEALS[mealId];
  const scenario = activeMeal.modes[sandboxMode];
  const activeLoop = ENGINE_LOOPS.find((l) => l.id === activeLoopId) ?? ENGINE_LOOPS[0];

  const isBetaDaemon = sandboxMode === 'betadaemon';
  const strokeColor = isBetaDaemon ? '#2dd4bf' : '#f59e0b';
  const bandFill = isBetaDaemon ? 'rgba(45, 212, 191, 0.16)' : 'rgba(245, 158, 11, 0.15)';

  const glucoseLine = buildLinePath(
    scenario.points,
    (p) => p.p50,
    CHART_BG_MIN,
    CHART_BG_MAX,
    GLUCOSE_CHART_GEO,
  );
  const glucoseBand = buildAreaPath(
    scenario.points,
    (p) => p.p10,
    (p) => p.p90,
    CHART_BG_MIN,
    CHART_BG_MAX,
    GLUCOSE_CHART_GEO,
  );
  const raLine = buildLinePath(scenario.points, (p) => p.ra, 0, 105, FLUX_CHART_GEO);
  const xLine = buildLinePath(scenario.points, (p) => p.xAction, 0, 105, FLUX_CHART_GEO);

  const baselineY = GLUCOSE_CHART_GEO.height - GLUCOSE_CHART_GEO.padBottom;
  const floor70Y = mapChartY(70, CHART_BG_MIN, CHART_BG_MAX, GLUCOSE_CHART_GEO);
  const guide180Y = mapChartY(180, CHART_BG_MIN, CHART_BG_MAX, GLUCOSE_CHART_GEO);
  const meal0X = mapChartX(0, GLUCOSE_CHART_GEO);

  return (
    <div
      className="modal-backdrop manual-backdrop"
      role="dialog"
      aria-modal="true"
      aria-labelledby="field-manual-title"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="manual-modal">
        {/* Header */}
        <div className="manual-header">
          <div className="manual-header-brand">
            <div className="manual-header-icon" aria-hidden="true">
              <BookOpen size={18} />
            </div>
            <div>
              <h2 id="field-manual-title">BetaDaemon Field Manual</h2>
              <span className="manual-header-sub">
                Visual Guide &amp; Interactive Meal Sandbox
              </span>
            </div>
          </div>

          <div className="manual-header-actions">
            <button
              type="button"
              className="onboarding-shortcut-btn is-secondary"
              onClick={onOpenQuickSetup}
            >
              <Settings size={14} />
              <span>Quick Setup</span>
            </button>
            <button
              type="button"
              className="onboarding-close-btn"
              onClick={onClose}
              aria-label="Close Field Manual"
            >
              <X size={18} />
            </button>
          </div>
        </div>

        {/* Shell: Left sidebar (desktop) / Top pill tabs (mobile) + Main canvas */}
        <div className="manual-shell">
          <nav className="manual-sidebar" aria-label="Field Manual chapters">
            {FIELD_MANUAL_CHAPTERS.map((meta, idx) => {
              const isActive = meta.id === chapter;
              return (
                <button
                  key={meta.id}
                  type="button"
                  className={`manual-chapter-btn ${isActive ? 'is-active' : ''}`}
                  aria-current={isActive ? 'page' : undefined}
                  onClick={() => setChapter(meta.id)}
                >
                  <span className="manual-chapter-num">{idx + 1}</span>
                  <span className="manual-chapter-copy">
                    <span className="manual-chapter-title">{meta.title}</span>
                    <span className="manual-chapter-sub">{meta.subtitle}</span>
                  </span>
                </button>
              );
            })}
          </nav>

          <div className="manual-content">
            {/* ── Chapter 1: Interactive Meal Sandbox ──────────────── */}
            {chapter === 'sandbox' && (
              <>
                <div className="manual-section-head">
                  <h3>Try a Sample Meal</h3>
                  <p>
                    Pick a real-world meal and toggle between a flat upfront carb-ratio bolus and a timed BetaDaemon schedule. These preset curves run even on Day&nbsp;0 with no personal data yet.
                  </p>
                </div>

                <div className="sandbox-meals-grid" role="group" aria-label="Preset meals">
                  {SANDBOX_MEAL_ORDER.map((id) => {
                    const preset = SANDBOX_MEALS[id];
                    const isActive = id === mealId;
                    return (
                      <button
                        key={id}
                        type="button"
                        className={`sandbox-meal-card ${isActive ? 'is-active' : ''}`}
                        aria-pressed={isActive}
                        onClick={() => setMealId(id)}
                      >
                        <span className="sandbox-meal-name">{preset.name}</span>
                        <span className="sandbox-meal-macros">{preset.macrosLabel}</span>
                      </button>
                    );
                  })}
                </div>

                <div className="sandbox-controls-row">
                  <div className="sandbox-mode-toggle" role="group" aria-label="Dosing strategy">
                    <button
                      type="button"
                      className={`sandbox-mode-btn is-standard ${sandboxMode === 'standard' ? 'is-active' : ''}`}
                      aria-pressed={sandboxMode === 'standard'}
                      onClick={() => setSandboxMode('standard')}
                    >
                      Standard Carb Ratio (Upfront)
                    </button>
                    <button
                      type="button"
                      className={`sandbox-mode-btn is-betadaemon ${sandboxMode === 'betadaemon' ? 'is-active' : ''}`}
                      aria-pressed={sandboxMode === 'betadaemon'}
                      onClick={() => setSandboxMode('betadaemon')}
                    >
                      BetaDaemon Optimizer (Split / Wave)
                    </button>
                  </div>

                  <label className="sandbox-flux-toggle">
                    <input
                      type="checkbox"
                      checked={showFluxes}
                      onChange={(e) => setShowFluxes(e.target.checked)}
                    />
                    <span>Show Underlying Fluxes</span>
                  </label>
                </div>

                <div className="sandbox-stats-strip">
                  <div className="sandbox-stat">
                    <span className="sandbox-stat-label">Schedule</span>
                    <span className="sandbox-stat-val" style={{ fontSize: '0.78rem' }}>
                      {scenario.scheduleSummary}
                    </span>
                  </div>
                  <div className="sandbox-stat">
                    <span className="sandbox-stat-label">Predicted Peak</span>
                    <span className={`sandbox-stat-val ${scenario.peakBg > 180 ? 'is-warn' : 'is-ok'}`}>
                      {scenario.peakBg} mg/dL
                    </span>
                  </div>
                  <div className="sandbox-stat">
                    <span className="sandbox-stat-label">Lowest Point (P50)</span>
                    <span className={`sandbox-stat-val ${scenario.nadirBg < 70 ? 'is-crit' : 'is-ok'}`}>
                      {scenario.nadirBg} mg/dL
                    </span>
                  </div>
                  <div className="sandbox-stat">
                    <span className="sandbox-stat-label">Time in Range</span>
                    <span className={`sandbox-stat-val ${scenario.timeInRangePct >= 85 ? 'is-ok' : 'is-warn'}`}>
                      {scenario.timeInRangePct}%
                    </span>
                  </div>
                </div>

                {/* Primary glucose + bolus SVG */}
                <div className="sandbox-chart-card">
                  <div className="sandbox-chart-head">
                    <span className="sandbox-chart-title">
                      {activeMeal.name} — {scenario.modeLabel}
                    </span>
                    <div className="sandbox-chart-legend">
                      <span className="sandbox-legend-dot">
                        <span className="sandbox-swatch-line" style={{ background: strokeColor }} />
                        P50 median
                      </span>
                      <span className="sandbox-legend-dot">
                        <span
                          className="sandbox-swatch-line"
                          style={{ height: 8, background: bandFill, border: `1px solid ${strokeColor}` }}
                        />
                        P10–P90 band
                      </span>
                      <span className="sandbox-legend-dot">
                        <span className="sandbox-swatch-line" style={{ background: '#ef4444' }} />
                        70 floor
                      </span>
                    </div>
                  </div>

                  <svg
                    className="sandbox-svg"
                    viewBox={`0 0 ${GLUCOSE_CHART_GEO.width} ${GLUCOSE_CHART_GEO.height}`}
                    preserveAspectRatio="xMidYMid meet"
                    role="img"
                    aria-label={`${activeMeal.name} predicted glucose under ${scenario.modeLabel}`}
                  >
                    {/* In-range gentle highlight */}
                    <rect
                      x={GLUCOSE_CHART_GEO.padLeft}
                      y={guide180Y}
                      width={GLUCOSE_CHART_GEO.width - GLUCOSE_CHART_GEO.padLeft - GLUCOSE_CHART_GEO.padRight}
                      height={floor70Y - guide180Y}
                      fill="rgba(16, 185, 129, 0.05)"
                    />

                    {/* Horizontal BG guides */}
                    {BG_TICKS.map((bg) => {
                      const y = mapChartY(bg, CHART_BG_MIN, CHART_BG_MAX, GLUCOSE_CHART_GEO);
                      const is70 = bg === 70;
                      const is180 = bg === 180;
                      return (
                        <g key={bg}>
                          <line
                            x1={GLUCOSE_CHART_GEO.padLeft}
                            y1={y}
                            x2={GLUCOSE_CHART_GEO.width - GLUCOSE_CHART_GEO.padRight}
                            y2={y}
                            stroke={is70 ? '#ef4444' : is180 ? '#f59e0b' : 'rgba(148,163,184,0.22)'}
                            strokeWidth={is70 ? 1.4 : 1}
                            strokeDasharray={is70 || is180 ? '5 4' : '2 4'}
                            opacity={is70 ? 0.85 : is180 ? 0.55 : 0.45}
                          />
                          <text
                            x={GLUCOSE_CHART_GEO.padLeft - 8}
                            y={y + 3.5}
                            textAnchor="end"
                            fill={is70 ? '#fca5a5' : is180 ? '#fbbf24' : '#94a3b8'}
                            fontSize="10.5"
                            fontFamily="monospace"
                          >
                            {bg}
                          </text>
                        </g>
                      );
                    })}

                    {/* Meal start vertical marker */}
                    <line
                      x1={meal0X}
                      y1={GLUCOSE_CHART_GEO.padTop}
                      x2={meal0X}
                      y2={baselineY}
                      stroke="rgba(148,163,184,0.45)"
                      strokeWidth="1"
                      strokeDasharray="3 3"
                    />

                    {/* P10-P90 Uncertainty Band */}
                    <path d={glucoseBand} fill={bandFill} stroke="none" />

                    {/* Bolus delivery bars along bottom */}
                    {scenario.bolusBars.map((bar, idx) => {
                      const xStart = mapChartX(bar.tMin, GLUCOSE_CHART_GEO);
                      const xEnd = mapChartX(bar.tMin + bar.durationMin, GLUCOSE_CHART_GEO);
                      const barW = Math.max(10, xEnd - xStart);
                      const isWave = bar.durationMin > 30;
                      const barH = isWave
                        ? Math.max(10, Math.min(22, (bar.units / 10) * 24))
                        : Math.max(16, Math.min(40, (bar.units / 11) * 40));
                      const barY = baselineY - barH;
                      const labelX = Math.min(
                        GLUCOSE_CHART_GEO.width - GLUCOSE_CHART_GEO.padRight - 36,
                        xStart + barW / 2,
                      );
                      return (
                        <g key={`${bar.label}-${idx}`}>
                          <rect
                            x={xStart}
                            y={barY}
                            width={barW}
                            height={barH}
                            rx="3"
                            fill={isBetaDaemon ? '#14b8a6' : '#f59e0b'}
                            opacity={isWave ? 0.55 : 0.92}
                          />
                          <text
                            x={labelX}
                            y={baselineY + 14}
                            textAnchor="middle"
                            fill={isBetaDaemon ? '#5eead4' : '#fbbf24'}
                            fontSize="9.5"
                            fontFamily="monospace"
                          >
                            {bar.label}
                          </text>
                        </g>
                      );
                    })}

                    {/* P50 median curve */}
                    <path
                      d={glucoseLine}
                      fill="none"
                      stroke={strokeColor}
                      strokeWidth="3"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                    />

                    {/* Time axis ticks */}
                    {TIME_TICKS.map((tMin) => {
                      const x = mapChartX(tMin, GLUCOSE_CHART_GEO);
                      return (
                        <text
                          key={tMin}
                          x={x}
                          y={GLUCOSE_CHART_GEO.height - 8}
                          textAnchor="middle"
                          fill="#94a3b8"
                          fontSize="10.5"
                          fontFamily="monospace"
                        >
                          {formatTickLabel(tMin)}
                        </text>
                      );
                    })}
                  </svg>
                </div>

                {/* Synchronized Ra vs X flux mini-panel */}
                {showFluxes && (
                  <div className="sandbox-chart-card">
                    <div className="sandbox-chart-head">
                      <span className="sandbox-chart-title">
                        Underlying Fluxes — Nutrient Absorption (Ra) vs. Insulin Action (X)
                      </span>
                      <div className="sandbox-chart-legend">
                        <span className="sandbox-legend-dot">
                          <span className="sandbox-swatch-line" style={{ background: '#f59e0b' }} />
                          Nutrient Absorption (Ra)
                        </span>
                        <span className="sandbox-legend-dot">
                          <span className="sandbox-swatch-line" style={{ background: '#2dd4bf' }} />
                          Active Insulin Action (X)
                        </span>
                      </div>
                    </div>

                    <svg
                      className="sandbox-svg"
                      viewBox={`0 0 ${FLUX_CHART_GEO.width} ${FLUX_CHART_GEO.height}`}
                      preserveAspectRatio="xMidYMid meet"
                      role="img"
                      aria-label="Synchronized nutrient absorption Ra versus active insulin action X"
                    >
                      <line
                        x1={FLUX_CHART_GEO.padLeft}
                        y1={FLUX_CHART_GEO.height - FLUX_CHART_GEO.padBottom}
                        x2={FLUX_CHART_GEO.width - FLUX_CHART_GEO.padRight}
                        y2={FLUX_CHART_GEO.height - FLUX_CHART_GEO.padBottom}
                        stroke="rgba(148,163,184,0.3)"
                        strokeWidth="1"
                      />
                      <line
                        x1={mapChartX(0, FLUX_CHART_GEO)}
                        y1={FLUX_CHART_GEO.padTop}
                        x2={mapChartX(0, FLUX_CHART_GEO)}
                        y2={FLUX_CHART_GEO.height - FLUX_CHART_GEO.padBottom}
                        stroke="rgba(148,163,184,0.4)"
                        strokeWidth="1"
                        strokeDasharray="3 3"
                      />
                      <text
                        x={FLUX_CHART_GEO.padLeft - 8}
                        y={FLUX_CHART_GEO.padTop + 10}
                        textAnchor="end"
                        fill="#94a3b8"
                        fontSize="10"
                        fontFamily="monospace"
                      >
                        Peak
                      </text>
                      <text
                        x={FLUX_CHART_GEO.padLeft - 8}
                        y={FLUX_CHART_GEO.height - FLUX_CHART_GEO.padBottom + 3}
                        textAnchor="end"
                        fill="#94a3b8"
                        fontSize="10"
                        fontFamily="monospace"
                      >
                        0
                      </text>

                      <path
                        d={raLine}
                        fill="none"
                        stroke="#f59e0b"
                        strokeWidth="2.4"
                        strokeLinecap="round"
                      />
                      <path
                        d={xLine}
                        fill="none"
                        stroke="#2dd4bf"
                        strokeWidth="2.4"
                        strokeLinecap="round"
                        strokeDasharray="6 3"
                      />

                      {TIME_TICKS.map((tMin) => (
                        <text
                          key={tMin}
                          x={mapChartX(tMin, FLUX_CHART_GEO)}
                          y={FLUX_CHART_GEO.height - 8}
                          textAnchor="middle"
                          fill="#94a3b8"
                          fontSize="10"
                          fontFamily="monospace"
                        >
                          {formatTickLabel(tMin)}
                        </text>
                      ))}
                    </svg>
                    <p style={{ margin: 0, fontSize: '0.76rem', color: 'var(--text-secondary)' }}>
                      {scenario.fluxNote}
                    </p>
                  </div>
                )}

                <div className={`sandbox-takeaway ${isBetaDaemon ? '' : 'is-standard'}`}>
                  <strong>Takeaway:</strong> {scenario.takeaway}
                </div>
              </>
            )}

            {/* ── Chapter 2: How the Engine Thinks ───────────────── */}
            {chapter === 'engine' && (
              <>
                <div className="manual-section-head">
                  <h3>How the Engine Thinks</h3>
                  <p>
                    Tap any of the four core loops below to see how meals, background liver glucose, insulin, and live sensor readings combine into one forecast.
                  </p>
                </div>

                <div className="engine-map-layout">
                  <div className="engine-map-card">
                    <svg
                      className="sandbox-svg"
                      viewBox="0 0 420 270"
                      preserveAspectRatio="xMidYMid meet"
                      role="img"
                      aria-label="Interactive diagram of BetaDaemon's four core loops"
                    >
                      {/* Connecting flow lines */}
                      <path d="M180,68 L240,68" stroke="rgba(148,163,184,0.45)" strokeWidth="2" strokeDasharray="4 4" />
                      <path d="M100,104 L100,162" stroke="rgba(148,163,184,0.45)" strokeWidth="2" strokeDasharray="4 4" />
                      <path d="M320,104 L320,162" stroke="rgba(148,163,184,0.45)" strokeWidth="2" strokeDasharray="4 4" />
                      <path d="M180,200 L240,200" stroke="rgba(148,163,184,0.45)" strokeWidth="2" strokeDasharray="4 4" />

                      {/* Central glucose hub */}
                      <circle cx="210" cy="134" r="30" fill="#172033" stroke="#2dd4bf" strokeWidth="1.8" />
                      <text x="210" y="131" textAnchor="middle" fill="#f1f5f9" fontSize="10.5" fontWeight="700" fontFamily="sans-serif">
                        Blood
                      </text>
                      <text x="210" y="144" textAnchor="middle" fill="#2dd4bf" fontSize="10.5" fontWeight="700" fontFamily="sans-serif">
                        Glucose
                      </text>

                      {/* 4 clickable loop nodes */}
                      {ENGINE_LOOPS.map((loop, idx) => {
                        const pos = [
                          { x: 20, y: 28 },
                          { x: 240, y: 28 },
                          { x: 20, y: 162 },
                          { x: 240, y: 162 },
                        ][idx];
                        const active = loop.id === activeLoopId;
                        const accent = ACCENT_HEX[loop.accent];
                        return (
                          <g
                            key={loop.id}
                            className="engine-svg-node"
                            role="button"
                            tabIndex={0}
                            aria-label={`Inspect ${loop.title}`}
                            aria-pressed={active}
                            onClick={() => setActiveLoopId(loop.id)}
                            onKeyDown={(e) => {
                              if (e.key === 'Enter' || e.key === ' ') {
                                e.preventDefault();
                                setActiveLoopId(loop.id);
                              }
                            }}
                          >
                            <rect
                              x={pos.x}
                              y={pos.y}
                              width="160"
                              height="76"
                              rx="12"
                              fill={active ? accent : '#111826'}
                              fillOpacity={active ? 0.16 : 1}
                              stroke={active ? accent : 'rgba(148,163,184,0.35)'}
                              strokeWidth={active ? 2.4 : 1.2}
                            />
                            <text
                              x={pos.x + 80}
                              y={pos.y + 34}
                              textAnchor="middle"
                              fill="#f1f5f9"
                              fontSize="12.5"
                              fontWeight="700"
                              fontFamily="sans-serif"
                            >
                              {loop.shortTitle}
                            </text>
                            <text
                              x={pos.x + 80}
                              y={pos.y + 53}
                              textAnchor="middle"
                              fill={active ? accent : '#94a3b8'}
                              fontSize="9.8"
                              fontWeight="600"
                              fontFamily="monospace"
                            >
                              {active ? 'Selected' : 'Tap to inspect'}
                            </text>
                          </g>
                        );
                      })}
                    </svg>
                  </div>

                  <div className="engine-detail-card">
                    <span
                      className="engine-detail-pill"
                      style={{
                        color: ACCENT_HEX[activeLoop.accent],
                        borderColor: ACCENT_HEX[activeLoop.accent],
                        background: 'rgba(15, 23, 42, 0.35)',
                      }}
                    >
                      Loop Detail
                    </span>
                    <h4>{activeLoop.title}</h4>
                    <p>{activeLoop.summary}</p>
                    <ul className="engine-bullet-list">
                      {activeLoop.highlights.map((h) => (
                        <li key={h}>{h}</li>
                      ))}
                    </ul>

                    <details className="engine-tech-details">
                      <summary>Under the Hood (Technical Specs)</summary>
                      <ul>
                        {activeLoop.techSpecs.map((spec) => (
                          <li key={spec}>{spec}</li>
                        ))}
                      </ul>
                    </details>
                  </div>
                </div>
              </>
            )}

            {/* ── Chapter 3: Reading Your Forecast & Guardrails ──── */}
            {chapter === 'forecast' && (
              <>
                <div className="manual-section-head">
                  <h3>Reading Your Forecast &amp; Guardrails</h3>
                  <p>
                    Every curve balances target glucose against downside protection so a single surprise reading doesn&rsquo;t trigger an aggressive crash.
                  </p>
                </div>

                {/* Annotated Anatomy SVG */}
                <div className="sandbox-chart-card">
                  <svg
                    className="sandbox-svg"
                    viewBox="0 0 640 165"
                    preserveAspectRatio="xMidYMid meet"
                    role="img"
                    aria-label="Annotated forecast anatomy showing P50 line, P10 safety floor, bolus wave, and ISM adaptation"
                  >
                    <line x1="42" y1="126" x2="622" y2="126" stroke="#ef4444" strokeWidth="1.5" strokeDasharray="6 4" opacity="0.85" />
                    <text x="36" y="130" textAnchor="end" fill="#fca5a5" fontSize="10" fontFamily="monospace">70</text>
                    <line x1="42" y1="42" x2="622" y2="42" stroke="#f59e0b" strokeWidth="1" strokeDasharray="4 4" opacity="0.55" />
                    <text x="36" y="46" textAnchor="end" fill="#fbbf24" fontSize="10" fontFamily="monospace">180</text>

                    {/* Uncertainty cone */}
                    <path
                      d="M42,84 C140,68 240,56 360,54 C460,52 540,58 622,56 L622,116 C540,118 460,120 360,118 C240,114 140,104 42,92 Z"
                      fill="rgba(45, 212, 191, 0.16)"
                    />
                    {/* Bolus wave */}
                    <rect x="86" y="102" width="14" height="32" rx="3" fill="#f59e0b" opacity="0.9" />
                    <rect x="130" y="120" width="148" height="14" rx="3" fill="#f59e0b" opacity="0.52" />
                    {/* P50 line */}
                    <path
                      d="M42,88 C140,86 240,80 360,84 C460,88 540,85 622,86"
                      fill="none"
                      stroke="#2dd4bf"
                      strokeWidth="3"
                      strokeLinecap="round"
                    />

                    {/* Numbered pin badges */}
                    <g>
                      <circle cx="330" cy="84" r="11" fill="#14b8a6" />
                      <text x="330" y="88" textAnchor="middle" fill="#ffffff" fontSize="11" fontWeight="800" fontFamily="monospace">1</text>
                    </g>
                    <g>
                      <circle cx="472" cy="118" r="11" fill="#ef4444" />
                      <text x="472" y="122" textAnchor="middle" fill="#ffffff" fontSize="11" fontWeight="800" fontFamily="monospace">2</text>
                    </g>
                    <g>
                      <circle cx="204" cy="144" r="11" fill="#f59e0b" />
                      <text x="204" y="148" textAnchor="middle" fill="#ffffff" fontSize="11" fontWeight="800" fontFamily="monospace">3</text>
                    </g>
                    <g>
                      <circle cx="566" cy="56" r="11" fill="#10b981" />
                      <text x="566" y="60" textAnchor="middle" fill="#ffffff" fontSize="11" fontWeight="800" fontFamily="monospace">4</text>
                    </g>
                  </svg>
                </div>

                <div className="anatomy-grid">
                  <div className="anatomy-item">
                    <span className="anatomy-pin">1</span>
                    <div>
                      <h4>Teal Line (P50)</h4>
                      <p>Your median expected glucose trajectory across the next several hours.</p>
                    </div>
                  </div>
                  <div className="anatomy-item">
                    <span className="anatomy-pin is-crit">2</span>
                    <div>
                      <h4>Shaded Floor (P10 ≥ 70 mg/dL)</h4>
                      <p>When the lower uncertainty edge dips near 70, the optimizer automatically trims or delays insulin.</p>
                    </div>
                  </div>
                  <div className="anatomy-item">
                    <span className="anatomy-pin is-warn">3</span>
                    <div>
                      <h4>Delivery Schedule Bars</h4>
                      <p>Shows immediate upfront dosing plus any delayed or extended square-wave follow-up.</p>
                    </div>
                  </div>
                  <div className="anatomy-item">
                    <span className="anatomy-pin is-ok">4</span>
                    <div>
                      <h4>Uncertainty Cone</h4>
                      <p>Tightens during calm steady hours and widens when meals, carbs, or sensor gaps add uncertainty.</p>
                    </div>
                  </div>
                </div>

                <div className="schedule-cards-grid">
                  <div className="schedule-card">
                    <h4>Pre-Bolus</h4>
                    <p>Best for fast, low-fat carbs (juice, cereal, fruit) when glucose is safe to give insulin a head start.</p>
                  </div>
                  <div className="schedule-card">
                    <h4>Split Bolus</h4>
                    <p>Two separate doses — handy for AID users whose pump disables extended waves in automated mode.</p>
                  </div>
                  <div className="schedule-card">
                    <h4>Extended Wave</h4>
                    <p>A steady trickle over 1–4 hours matched to slow fat digestion and late protein glucose rises.</p>
                  </div>
                </div>

                <div className="ism-scale-card">
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.5rem' }}>
                    <strong style={{ fontSize: '0.86rem', color: 'var(--text-main)' }}>
                      Live ISM Drift (Sensitivity Multiplier)
                    </strong>
                    <span style={{ fontFamily: 'var(--font-mono)', fontSize: '0.74rem', color: 'var(--accent-primary)' }}>
                      Auto-updated by CGM
                    </span>
                  </div>
                  <div className="ism-scale-bar" aria-hidden="true" />
                  <div className="ism-scale-labels">
                    <span><strong>0.7×</strong> More resistant (Day-3 pod, stress, illness)</span>
                    <span><strong>1.0×</strong> Baseline</span>
                    <span><strong>1.3×</strong> More sensitive (Fresh site, post-workout)</span>
                  </div>
                </div>
              </>
            )}

            {/* ── Chapter 4: Field Logging Guide ─────────────────── */}
            {chapter === 'logging' && (
              <>
                <div className="manual-section-head">
                  <h3>Field Logging Guide</h3>
                  <p>
                    You don&rsquo;t need to log everything perfectly. Focus on the few inputs that actually move the needle on predictions.
                  </p>
                </div>

                <div className="logging-matrix">
                  <div className="logging-col is-high">
                    <div className="logging-col-head">
                      <h4>High-Impact Inputs</h4>
                      <span className="onboarding-status-badge is-ready">Biggest payoff</span>
                    </div>

                    <div className="logging-item">
                      <span className="logging-item-title">
                        <Camera size={14} color="var(--accent-primary)" />
                        Fat, Protein &amp; Sugar (Label Scanner)
                      </span>
                      <p>Scan packaged foods once and reuse them forever so BetaDaemon sees more than raw carb totals.</p>
                    </div>

                    <div className="logging-item">
                      <span className="logging-item-title">
                        <Syringe size={14} color="var(--status-warn)" />
                        Infusion Site Changes
                      </span>
                      <p>Log pod swaps promptly so the model resets for fresh sites and anticipates Day-3 slowdown.</p>
                    </div>

                    <div className="logging-item">
                      <span className="logging-item-title">
                        <Droplet size={14} color="var(--accent-primary)" />
                        CGM / Fingerstick Checks
                      </span>
                      <p>Live CGM keeps forecasts locked on track; during outages, occasional fingersticks anchor the filter.</p>
                    </div>
                  </div>

                  <div className="logging-col">
                    <div className="logging-col-head">
                      <h4>Automatic / Optional Signals</h4>
                      <span className="onboarding-status-badge">Set &amp; forget</span>
                    </div>

                    <div className="logging-item">
                      <span className="logging-item-title">
                        <HeartPulse size={14} color="var(--accent-primary)" />
                        Wearable Heart Rate
                      </span>
                      <p>Syncs automatically when connected to spot walks and workouts without manual exercise logging.</p>
                    </div>

                    <div className="logging-item">
                      <span className="logging-item-title">
                        <Tag size={14} color="var(--status-med)" />
                        Context Tags
                      </span>
                      <p>Optional notes (travel, stress, illness, poor sleep) help explain unusual patterns when reviewing trends.</p>
                    </div>

                    <div className="logging-item">
                      <span className="logging-item-title">
                        <Activity size={14} color="var(--status-ok)" />
                        Small Low-Carb Snacks
                      </span>
                      <p>Tiny bites under 5 g rarely need exact logging; the live filter absorbs small drifts automatically.</p>
                    </div>
                  </div>
                </div>

                <div className="logging-jump-bar">
                  <button
                    type="button"
                    className="onboarding-btn-primary"
                    onClick={onOpenFoodLibrary}
                  >
                    <UtensilsCrossed size={15} />
                    <span>Open Food Library</span>
                  </button>
                  <button
                    type="button"
                    className="onboarding-shortcut-btn"
                    onClick={onLogSiteChange}
                  >
                    <Syringe size={15} />
                    <span>Log Site Change</span>
                  </button>
                  <button
                    type="button"
                    className="onboarding-shortcut-btn is-secondary"
                    onClick={onOpenProfile}
                  >
                    <Settings size={15} />
                    <span>Open Profile</span>
                  </button>
                </div>

                <div className="sandbox-takeaway" style={{ display: 'flex', alignItems: 'center', gap: '0.55rem' }}>
                  <CheckCircle2 size={16} color="var(--status-ok)" style={{ flexShrink: 0 }} />
                  <span>
                    Reopen this Field Manual or the Quick Setup wizard anytime from the <strong>? Guide</strong> menu in the top-right header.
                  </span>
                </div>
              </>
            )}
          </div>
        </div>
      </div>
    </div>
  );
};

export default FieldManualModal;
