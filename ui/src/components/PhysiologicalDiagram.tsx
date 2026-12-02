import React, { useEffect, useRef } from 'react';
import type { TrajectoryState } from '../types';
import { useDocumentVisible } from '../hooks/useDocumentVisible';

interface PhysiologicalDiagramProps {
  state: TrajectoryState;
  theme: string;
  mode?: 'anatomical' | 'technical';
  infusionSite?: string;
  modelType?: string;
  isAnimating?: boolean;
}

const PhysiologicalDiagram: React.FC<PhysiologicalDiagramProps> = React.memo(({
  state,
  theme,
  mode = 'anatomical',
  infusionSite = 'Abdomen',
  modelType = 'stubbington',
  isAnimating = true,
}) => {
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
  const q1Fill = Math.min(100, (state.q1 / 20) * 100);
  const q2Fill = Math.min(100, (state.q2 / 20) * 100);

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

      <div className="svg-container">
        <svg ref={svgRef} viewBox="0 0 800 350" width="100%" height="100%">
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
                <path d="M 150 120 L 150 180" />
                <path d="M 150 260 L 150 280 L 320 280 L 320 230" />
                <path d="M 650 120 L 650 180" />
                <path d="M 650 260 L 650 280 L 480 280 L 480 230" />
                <path d="M 400 150 L 400 80" />
              </g>

              {/* Animated Particles */}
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
              {/* Scaled Human Silhouette */}
              <g transform="translate(400, 160) scale(1.6) translate(-400, -160)">
                <path d="M 375 80 
                         C 360 80, 350 90, 345 105 
                         L 330 170 
                         C 328 178, 336 182, 340 174 
                         L 353 118 
                         L 353 200 
                         C 353 215, 365 220, 375 220
                         L 375 320
                         C 375 326, 390 326, 390 320
                         L 390 230
                         L 410 230
                         L 410 320
                         C 410 326, 425 326, 425 320
                         L 425 220
                         C 435 220, 447 215, 447 200
                         L 447 118
                         L 460 174
                         C 464 182, 472 178, 470 170
                         L 455 105
                         C 450 90, 440 80, 425 80
                         Z"
                  fill={isDark ? "rgba(255,255,255,0.02)" : "rgba(0,0,0,0.03)"}
                  stroke={isDark ? "rgba(255,255,255,0.15)" : "rgba(15,23,42,0.15)"}
                  strokeWidth="1.5"
                  strokeLinecap="round"
                  strokeLinejoin="round" />

                {/* Head & Neck */}
                <circle cx="400" cy="55" r="16" fill="none" stroke={isDark ? "rgba(255,255,255,0.15)" : "rgba(15,23,42,0.15)"} strokeWidth="1.5" />
                <path d="M 395 71 L 395 80 M 405 71 L 405 80" stroke={isDark ? "rgba(255,255,255,0.15)" : "rgba(15,23,42,0.15)"} strokeWidth="1.5" />

                {/* Tissues (Q2) - Peripheral Glow in the Limbs */}
                <circle cx="340" cy="150" r={4 + (q2Fill / 10)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />
                <circle cx="460" cy="150" r={4 + (q2Fill / 10)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />
                <circle cx="382" cy="280" r={5 + (q2Fill / 8)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />
                <circle cx="418" cy="280" r={5 + (q2Fill / 8)} fill="url(#glucoseGrad)" filter="url(#glow)" opacity={0.6} />

                {/* Central Vascular System */}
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

              {/* Minimalist Legend overlay on the left side */}
              <g transform="translate(60, 100)">
                <text x="0" y="0" fill={liquidColor} fontSize="14" fontWeight="800">Metabolic Flow</text>
                <text x="0" y="20" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">Stomach Fill: {stomachFill.toFixed(0)}%</text>
                <text x="0" y="35" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">Intestine Fill: {intestineFill.toFixed(0)}%</text>
                <text x="0" y="50" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">{isHovorka ? 'Accessible Gluc (Q1)' : 'Plasma Gluc (Gp)'}: {state.q1.toFixed(1)}</text>
                <text x="0" y="65" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">{isHovorka ? 'Peripheral Tiss (Q2)' : 'Tissue Gluc (Gt)'}: {state.q2.toFixed(1)}</text>
              </g>

              {/* Minimalist Legend overlay on the right side */}
              <g transform="translate(580, 100)">
                <text x="0" y="0" fill={insulinColor} fontSize="14" fontWeight="800">Insulin Kinetics</text>
                <text x="0" y="20" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">Site: {infusionSite}</text>
                <text x="0" y="35" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">{isHovorka ? 'Depot S1' : 'SC Depot (T1)'}: {state.subq_1.toFixed(2)} U</text>
                <text x="0" y="50" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">{isHovorka ? 'Depot S2' : 'Total SC Depot'}: {state.subq_2.toFixed(2)} U</text>
                <text x="0" y="65" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">Plasma I: {state.plasma_insulin.toFixed(1)} mU/L</text>
              </g>
            </>
          )}

          {/* Insulin Actions UI Indicator */}
          <g transform="translate(300, 310)">
            <text x="100" y="10" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">{isHovorka ? 'Insulin Action (X1, X2, X3)' : 'Insulin Action (Receptor, GLUT4, EGP Sup.)'}</text>
            <rect x="0" y="18" width="60" height="8" rx="4" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="0" y="18" width={isHovorka ? Math.min(60, state.x1 * 600) : Math.min(60, (state.x1 / 500) * 60)} height="8" rx="4" fill={insulinColor} filter="url(#glow)" />

            <rect x="70" y="18" width="60" height="8" rx="4" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="70" y="18" width={isHovorka ? Math.min(60, state.x2 * 120) : Math.min(60, (state.x2 / 500) * 60)} height="8" rx="4" fill={insulinColor} filter="url(#glow)" />

            <rect x="140" y="18" width="60" height="8" rx="4" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="140" y="18" width={Math.min(60, state.x3 * 60)} height="8" rx="4" fill={insulinColor} filter="url(#glow)" />
          </g>

        </svg>
      </div>
    </div>
  );
});

export default PhysiologicalDiagram;
