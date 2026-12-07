import React, { useEffect, useRef } from 'react';
import { useDocumentVisible } from '../../hooks/useDocumentVisible';
import type { TrajectoryState } from '../../types';

interface PhysiologicalDiagramProps {
  state: TrajectoryState;
  theme: string;
  mode?: 'anatomical' | 'technical';
  infusionSite?: string;
  modelType?: string;
  isAnimating?: boolean;
}

const PhysiologicalDiagram = React.memo(({
  state,
  theme,
  mode = 'anatomical',
  infusionSite = 'Abdomen',
  modelType = 'stubbington',
  isAnimating = false,
}: PhysiologicalDiagramProps) => {
  const isDocumentVisible = useDocumentVisible();
  const shouldAnimate = isAnimating && isDocumentVisible;
  const svgRef = useRef<SVGSVGElement | null>(null);

  useEffect(() => {
    const svg = svgRef.current;
    if (!svg) return;
    if (shouldAnimate) {
      svg.unpauseAnimations?.();
    } else {
      svg.pauseAnimations?.();
    }
  }, [shouldAnimate, mode]);

  if (!state) return null;
  const isDark = theme === 'dark';
  const isHovorka = modelType === 'hovorka';

  // Fills (clamped 0-100)
  const stomachFill = Math.min(100, (state.gut_stomach / 80) * 100);
  const intestineFill = Math.min(100, (state.gut_intestine / 80) * 100);
  const subq1Fill = Math.min(100, (state.subq_1 / 10) * 100);
  const subq2Fill = Math.min(100, (state.subq_2 / 10) * 100);
  const plasmaFill = Math.min(100, (state.plasma_insulin / 150) * 100);
  const q1Fill = Math.min(100, (state.q1 / 20) * 100); // Accessible glucose
  const q2Fill = Math.min(100, (state.q2 / 20) * 100); // Non-accessible

  // Action bars
  const x3Fill = Math.min(100, state.x3 * 100);

  const getLiquidY = (fillPct: number, h: number) => h - (fillPct / 100) * h;
  const liquidColor = isDark ? "rgba(45, 212, 191, 0.6)" : "rgba(20, 184, 166, 0.6)";
  const insulinColor = isDark ? "rgba(251, 191, 36, 0.6)" : "rgba(245, 158, 11, 0.6)";

  // Injection site coords on the anatomical silhouette
  const getInfusionSiteCoords = () => {
    switch (infusionSite) {
      case 'Arm':
        return { s1: { x: 335, y: 125 }, s2: { x: 345, y: 122 } };
      case 'Leg':
        return { s1: { x: 420, y: 260 }, s2: { x: 412, y: 245 } };
      case 'Abdomen':
      default:
        return { s1: { x: 365, y: 155 }, s2: { x: 378, y: 158 } };
    }
  };
  const siteCoords = getInfusionSiteCoords();

  return (
    <div className="physiology-dashboard">
      <div className="metrics-panel">
        <div className="metric">
          <span className="metric-label">IOB</span>
          <span className="metric-val">{state.iob.toFixed(2)} <span style={{ fontSize: '0.85rem' }}>U</span></span>
        </div>
        <div className="metric">
          <span className="metric-label">COB</span>
          <span className="metric-val">{state.cob.toFixed(0)} <span style={{ fontSize: '0.85rem' }}>g</span></span>
        </div>
        <div className="metric">
          <span className="metric-label">Plasma Ins.</span>
          <span className="metric-val">{state.plasma_insulin.toFixed(1)} <span style={{ fontSize: '0.85rem' }}>mU/L</span></span>
        </div>
        <div className="metric">
          <span className="metric-label">EGP Sup.</span>
          <span className="metric-val">{x3Fill.toFixed(0)} <span style={{ fontSize: '0.85rem' }}>%</span></span>
        </div>
      </div>

      <div className="svg-container" style={{ position: 'relative', width: '100%', height: '100%', overflow: 'hidden' }}>

        {/* HTML Overlays for Legends (Replacing SVG Text) */}
        <div className="glass-panel" style={{ position: 'absolute', top: '10px', left: '10px', padding: '1rem', border: '1px solid var(--border-color)', borderRadius: '12px', minWidth: '170px', zIndex: 10, background: isDark ? 'rgba(15, 23, 42, 0.4)' : 'rgba(255, 255, 255, 0.4)' }}>
          <h4 style={{ margin: '0 0 0.5rem 0', color: liquidColor, fontFamily: 'var(--font-title)', fontSize: '0.9rem' }}>Metabolic Flow</h4>
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.35rem', fontSize: '0.75rem', fontWeight: 600, color: 'var(--text-muted)' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>Stomach Fill:</span> <span style={{ color: 'var(--text-main)' }}>{stomachFill.toFixed(0)}%</span></div>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>Intestine Fill:</span> <span style={{ color: 'var(--text-main)' }}>{intestineFill.toFixed(0)}%</span></div>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>{isHovorka ? 'Gluc (Q1)' : 'Plasma (Gp)'}:</span> <span style={{ color: 'var(--text-main)' }}>{state.q1.toFixed(1)}</span></div>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>{isHovorka ? 'Tiss (Q2)' : 'Tissue (Gt)'}:</span> <span style={{ color: 'var(--text-main)' }}>{state.q2.toFixed(1)}</span></div>
          </div>
        </div>

        <div className="glass-panel" style={{ position: 'absolute', top: '10px', right: '10px', padding: '1rem', border: '1px solid var(--border-color)', borderRadius: '12px', minWidth: '170px', zIndex: 10, background: isDark ? 'rgba(15, 23, 42, 0.4)' : 'rgba(255, 255, 255, 0.4)' }}>
          <h4 style={{ margin: '0 0 0.5rem 0', color: insulinColor, fontFamily: 'var(--font-title)', fontSize: '0.9rem' }}>Insulin Kinetics</h4>
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.35rem', fontSize: '0.75rem', fontWeight: 600, color: 'var(--text-muted)' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>Site:</span> <span style={{ color: 'var(--text-main)' }}>{infusionSite}</span></div>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>{isHovorka ? 'Depot S1' : 'SC Depot (T1)'}:</span> <span style={{ color: 'var(--text-main)' }}>{state.subq_1.toFixed(2)} U</span></div>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>{isHovorka ? 'Depot S2' : 'Total SC Depot'}:</span> <span style={{ color: 'var(--text-main)' }}>{state.subq_2.toFixed(2)} U</span></div>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}><span>Plasma I:</span> <span style={{ color: 'var(--text-main)' }}>{state.plasma_insulin.toFixed(1)} mU/L</span></div>
          </div>
        </div>

        <svg ref={svgRef} viewBox="0 0 800 350" width="100%" height="100%" style={{ display: 'block' }}>
          <defs>
            <filter id="glow">
              <feGaussianBlur stdDeviation="4" result="coloredBlur" />
              <feMerge>
                <feMergeNode in="coloredBlur" />
                <feMergeNode in="SourceGraphic" />
              </feMerge>
            </filter>
            <linearGradient id="glucoseGrad" x1="0" y1="1" x2="0" y2="0">
              <stop offset="0%" stopColor={liquidColor} stopOpacity="1" />
              <stop offset="100%" stopColor={liquidColor} stopOpacity="0.3" />
            </linearGradient>
            <linearGradient id="insulinGrad" x1="0" y1="1" x2="0" y2="0">
              <stop offset="0%" stopColor={insulinColor} stopOpacity="1" />
              <stop offset="100%" stopColor={insulinColor} stopOpacity="0.3" />
            </linearGradient>
          </defs>

          {mode === 'technical' ? (
            <>
              {/* Connection Lines */}
              <g fill="none" stroke={isDark ? "rgba(255,255,255,0.1)" : "rgba(0,0,0,0.1)"} strokeWidth="6" strokeLinecap="round">
                {/* Meal to Blood */}
                <path d="M 150 120 L 150 180" />
                <path d="M 150 260 L 150 280 L 320 280 L 320 230" />
                {/* Insulin to Plasma */}
                <path d="M 650 120 L 650 180" />
                <path d="M 650 260 L 650 280 L 480 280 L 480 230" />
                {/* Q1 to Q2 */}
                <path d="M 400 150 L 400 80" />
              </g>

              {/* Animated Particles - Only active when playing & visible */}
              {shouldAnimate && state.gut_stomach > 1 && <circle cx="150" cy="150" r="4" fill={liquidColor} filter="url(#glow)"><animate attributeName="cy" values="120;180" dur="1s" repeatCount="indefinite" /></circle>}
              {shouldAnimate && state.gut_intestine > 1 && <circle cx="200" cy="280" r="4" fill={liquidColor} filter="url(#glow)"><animateMotion path="M -50 -20 L -50 0 L 120 0 L 120 -50" dur="2s" repeatCount="indefinite" /></circle>}

              {shouldAnimate && state.subq_1 > 0.1 && <circle cx="650" cy="150" r="4" fill={insulinColor} filter="url(#glow)"><animate attributeName="cy" values="120;180" dur="1.5s" repeatCount="indefinite" /></circle>}
              {shouldAnimate && state.subq_2 > 0.1 && <circle cx="600" cy="280" r="4" fill={insulinColor} filter="url(#glow)"><animateMotion path="M 50 -20 L 50 0 L -120 0 L -120 -50" dur="2.5s" repeatCount="indefinite" /></circle>}

              {/* Tissues (Q2 / Gt) Top Center */}
              <g transform="translate(350, 20)">
                <rect width="100" height="60" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(q2Fill, 60)} width="100" height={60 - getLiquidY(q2Fill, 60)} rx="10" fill="url(#glucoseGrad)" />
                <text x="50" y="35" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">{isHovorka ? 'Tissues (Q2)' : 'Tissue (Gt)'}</text>
              </g>

              {/* Blood Plasma (Q1/Gp & I) Center */}
              <g transform="translate(300, 150)">
                <rect width="200" height="80" rx="15" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect x="0" y={getLiquidY(q1Fill, 80)} width="100" height={80 - getLiquidY(q1Fill, 80)} rx="15" fill="url(#glucoseGrad)" />
                <rect x="100" y={getLiquidY(plasmaFill, 80)} width="100" height={80 - getLiquidY(plasmaFill, 80)} rx="15" fill="url(#insulinGrad)" />
                <text x="100" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="16" fontWeight="800">Blood Plasma</text>
                <text x="50" y="65" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="10">{isHovorka ? 'Glucose (Q1)' : 'Plasma (Gp)'}</text>
                <text x="150" y="65" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="10">{isHovorka ? 'Insulin (I)' : 'Plasma (Ip)'}</text>
              </g>

              {/* Gut (D1, D2) Left */}
              <g transform="translate(100, 40)">
                <rect width="100" height="80" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(stomachFill, 80)} width="100" height={80 - getLiquidY(stomachFill, 80)} rx="10" fill="url(#glucoseGrad)" />
                <text x="50" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">Stomach</text>
              </g>
              <g transform="translate(100, 180)">
                <rect width="100" height="80" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(intestineFill, 80)} width="100" height={80 - getLiquidY(intestineFill, 80)} rx="10" fill="url(#glucoseGrad)" />
                <text x="50" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">Intestine</text>
              </g>

              {/* Subq (S1, S2 / T1, Total SC) Right */}
              <g transform="translate(600, 40)">
                <rect width="100" height="80" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(subq1Fill, 80)} width="100" height={80 - getLiquidY(subq1Fill, 80)} rx="10" fill="url(#insulinGrad)" />
                <text x="50" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">{isHovorka ? 'Depot (S1)' : 'SC Hexamer (T1)'}</text>
              </g>
              <g transform="translate(600, 180)">
                <rect width="100" height="80" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(subq2Fill, 80)} width="100" height={80 - getLiquidY(subq2Fill, 80)} rx="10" fill="url(#insulinGrad)" />
                <text x="50" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">{isHovorka ? 'Depot (S2)' : 'SC Total Depot'}</text>
              </g>
            </>
          ) : (
            <>
              {/* Geometric Digital Twin */}
              <g transform="translate(400, 160) scale(1.6) translate(-400, -160)">
                {/* Head */}
                <rect x="382" y="55" width="36" height="46" rx="18" fill={isDark ? "rgba(255,255,255,0.01)" : "rgba(0,0,0,0.02)"} stroke={isDark ? "rgba(255,255,255,0.15)" : "rgba(15,23,42,0.15)"} strokeWidth="1.5" />

                {/* Neck */}
                <rect x="393" y="100" width="14" height="12" fill={isDark ? "rgba(255,255,255,0.01)" : "rgba(0,0,0,0.02)"} stroke={isDark ? "rgba(255,255,255,0.15)" : "rgba(15,23,42,0.15)"} strokeWidth="1.5" strokeDasharray="2 3" strokeLinecap="round" />

                {/* Torso */}
                <rect x="360" y="110" width="80" height="110" rx="25" fill={isDark ? "rgba(255,255,255,0.01)" : "rgba(0,0,0,0.02)"} stroke={isDark ? "rgba(255,255,255,0.15)" : "rgba(15,23,42,0.15)"} strokeWidth="1.5" />

                {/* Left Arm (Dashed tech look) */}
                <rect x="330" y="115" width="22" height="85" rx="11" fill="none" stroke={isDark ? "rgba(255,255,255,0.1)" : "rgba(15,23,42,0.1)"} strokeWidth="1.5" strokeDasharray="4 4" strokeLinecap="round" />

                {/* Right Arm (Dashed tech look) */}
                <rect x="448" y="115" width="22" height="85" rx="11" fill="none" stroke={isDark ? "rgba(255,255,255,0.1)" : "rgba(15,23,42,0.1)"} strokeWidth="1.5" strokeDasharray="4 4" strokeLinecap="round" />

                {/* Left Leg */}
                <rect x="368" y="225" width="26" height="95" rx="13" fill="none" stroke={isDark ? "rgba(255,255,255,0.1)" : "rgba(15,23,42,0.1)"} strokeWidth="1.5" strokeDasharray="4 4" strokeLinecap="round" />

                {/* Right Leg */}
                <rect x="406" y="225" width="26" height="95" rx="13" fill="none" stroke={isDark ? "rgba(255,255,255,0.1)" : "rgba(15,23,42,0.1)"} strokeWidth="1.5" strokeDasharray="4 4" strokeLinecap="round" />

                {/* Tissues (Q2) - Peripheral Glow in the Limbs */}
                <circle cx="340" cy="150" r={4 + (q2Fill / 10)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />
                <circle cx="460" cy="150" r={4 + (q2Fill / 10)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />
                <circle cx="382" cy="280" r={5 + (q2Fill / 8)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />
                <circle cx="418" cy="280" r={5 + (q2Fill / 8)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />

                {/* Central Vascular System (Blood Plasma Q1 & I) */}
                {/* Heart / Aorta */}
                <ellipse cx="400" cy="120" rx={8 + (plasmaFill / 10)} ry={12 + (plasmaFill / 10)} fill={insulinColor} filter="url(#glow)" opacity={0.8} />
                <ellipse cx="400" cy="120" rx={6 + (q1Fill / 10)} ry={10 + (q1Fill / 10)} fill={liquidColor} filter="url(#glow)" opacity={0.8} />

                {/* Stomach (D1) */}
                <g transform="translate(405, 145) rotate(15)">
                  <ellipse cx="0" cy="0" rx="12" ry="16" fill={isDark ? "rgba(30,41,59,0.5)" : "rgba(226,232,240,0.5)"} stroke={isDark ? "rgba(71,85,105,0.8)" : "rgba(203,213,225,0.8)"} strokeWidth="1" />
                  <ellipse cx="0" cy={16 - (stomachFill / 100) * 16} rx={10 * (stomachFill > 0 ? 1 : 0)} ry={(stomachFill / 100) * 14} fill={liquidColor} filter="url(#glow)" />
                </g>

                {/* Intestines (D2) */}
                <g transform="translate(400, 185)">
                  <rect x="-15" y="-12" width="30" height="24" rx="8" fill={isDark ? "rgba(30,41,59,0.5)" : "rgba(226,232,240,0.5)"} stroke={isDark ? "rgba(71,85,105,0.8)" : "rgba(203,213,225,0.8)"} strokeWidth="1" />
                  <rect x="-13" y={10 - (intestineFill / 100) * 20} width="26" height={(intestineFill / 100) * 20} rx="6" fill={liquidColor} filter="url(#glow)" />
                </g>

                {/* Subcutaneous Depots (S1, S2) */}
                <circle cx={siteCoords.s1.x} cy={siteCoords.s1.y} r={3 + (subq1Fill / 15)} fill={insulinColor} filter="url(#glow)" opacity={0.9} />
                <circle cx={siteCoords.s2.x} cy={siteCoords.s2.y} r={3 + (subq2Fill / 15)} fill={insulinColor} filter="url(#glow)" opacity={0.9} />

                {/* Flow particles from S1/S2 to Heart */}
                {shouldAnimate && state.subq_1 > 0.1 && (
                  <circle cx={siteCoords.s1.x} cy={siteCoords.s1.y} r="2" fill={insulinColor} filter="url(#glow)">
                    <animate attributeName="cx" values={`${siteCoords.s1.x};400`} dur="1.5s" repeatCount="indefinite" />
                    <animate attributeName="cy" values={`${siteCoords.s1.y};120`} dur="1.5s" repeatCount="indefinite" />
                  </circle>
                )}
                {shouldAnimate && state.subq_2 > 0.1 && (
                  <circle cx={siteCoords.s2.x} cy={siteCoords.s2.y} r="2" fill={insulinColor} filter="url(#glow)">
                    <animate attributeName="cx" values={`${siteCoords.s2.x};400`} dur="2s" repeatCount="indefinite" />
                    <animate attributeName="cy" values={`${siteCoords.s2.y};120`} dur="2s" repeatCount="indefinite" />
                  </circle>
                )}

                {/* Flow from Stomach to Intestine to Blood */}
                {shouldAnimate && state.gut_stomach > 1 && (
                  <circle cx="405" cy="145" r="2" fill={liquidColor} filter="url(#glow)">
                    <animate attributeName="cx" values="405;400" dur="1s" repeatCount="indefinite" />
                    <animate attributeName="cy" values="145;185" dur="1s" repeatCount="indefinite" />
                  </circle>
                )}
                {shouldAnimate && state.gut_intestine > 1 && (
                  <circle cx="400" cy="185" r="2" fill={liquidColor} filter="url(#glow)">
                    <animate attributeName="cy" values="185;120" dur="2s" repeatCount="indefinite" />
                  </circle>
                )}
              </g>

            </>
          )}

          {/* Insulin Actions UI Indicator */}
          <g transform="translate(300, 320)">
            <text x="100" y="10" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700" fontFamily="var(--font-title)">{isHovorka ? 'Insulin Action (X1, X2, X3)' : 'Insulin Action (Receptor, GLUT4, EGP Sup.)'}</text>
            <rect x="0" y="18" width="60" height="6" rx="3" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="0" y="18" width={isHovorka ? Math.min(60, state.x1 * 600) : Math.min(60, (state.x1 / 500) * 60)} height="6" rx="3" fill={insulinColor} filter="url(#glow)" />

            <rect x="70" y="18" width="60" height="6" rx="3" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="70" y="18" width={isHovorka ? Math.min(60, state.x2 * 120) : Math.min(60, (state.x2 / 500) * 60)} height="6" rx="3" fill={insulinColor} filter="url(#glow)" />

            <rect x="140" y="18" width="60" height="6" rx="3" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="140" y="18" width={Math.min(60, state.x3 * 60)} height="6" rx="3" fill={insulinColor} filter="url(#glow)" />
          </g>

        </svg>
      </div>
    </div>
  );
});

PhysiologicalDiagram.displayName = 'PhysiologicalDiagram';

export default PhysiologicalDiagram;
