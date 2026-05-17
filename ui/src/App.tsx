import React, { useState, useEffect } from 'react';
import { LineChart, Line, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine } from 'recharts';
import { Moon, Sun, Zap, Coffee, Syringe, Activity, TrendingUp } from 'lucide-react';
import './index.css';

interface TrajectoryState {
  time_min: number;
  iob: number;
  cob: number;
  gut_stomach: number;
  gut_intestine: number;
  subq_1: number;
  subq_2: number;
  plasma_insulin: number;
  x1: number;
  x2: number;
  x3: number;
  q1: number;
  q2: number;
}

interface ResultsData {
  bolus_plan: {
    ImmediateUnits: number;
    DelayedUnits: number;
    DelayMin: number;
    PreBolusMin: number;
  };
  bg_curve: number[];
  history: {
    timestamp: string;
    bg_error: number;
    carbs_g: number;
    fat_g: number;
    protein_g: number;
    active_insulin: number;
    time_sin: number;
    time_cos: number;
  }[];
  states: TrajectoryState[];
}

const CustomTooltip = ({ active, payload, label }: any) => {
  if (active && payload && payload.length) {
    return (
      <div className="custom-tooltip">
        <p className="label">{`T ${label > 0 ? '+' : ''}${label} min`}</p>
        {payload.map((entry: any, index: number) => (
          <div key={index} className="item" style={{ color: entry.color }}>
            <span>{entry.name}:</span>
            <span style={{ fontWeight: 800 }}>{entry.value.toFixed(1)} mg/dL</span>
          </div>
        ))}
      </div>
    );
  }
  return null;
};

// Sub-component for the interactive diagram
const PhysiologicalDiagram = ({ state, theme, mode = 'anatomical', infusionSite = 'Abdomen' }: { state: TrajectoryState, theme: string, mode?: 'anatomical' | 'technical', infusionSite?: string }) => {
  if (!state) return null;
  const isDark = theme === 'dark';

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
  const liquidColor = isDark ? "rgba(34, 211, 238, 0.6)" : "rgba(6, 182, 212, 0.6)";
  const insulinColor = isDark ? "rgba(244, 114, 182, 0.6)" : "rgba(217, 70, 239, 0.6)";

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
        <svg viewBox="0 0 800 350" width="100%" height="100%">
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

              {/* Animated Particles - Only visible if there's significant flow */}
              {state.gut_stomach > 1 && <circle cx="150" cy="150" r="4" fill={liquidColor} filter="url(#glow)"><animate attributeName="cy" values="120;180" dur="1s" repeatCount="indefinite" /></circle>}
              {state.gut_intestine > 1 && <circle cx="200" cy="280" r="4" fill={liquidColor} filter="url(#glow)"><animateMotion path="M -50 -20 L -50 0 L 120 0 L 120 -50" dur="2s" repeatCount="indefinite" /></circle>}

              {state.subq_1 > 0.1 && <circle cx="650" cy="150" r="4" fill={insulinColor} filter="url(#glow)"><animate attributeName="cy" values="120;180" dur="1.5s" repeatCount="indefinite" /></circle>}
              {state.subq_2 > 0.1 && <circle cx="600" cy="280" r="4" fill={insulinColor} filter="url(#glow)"><animateMotion path="M 50 -20 L 50 0 L -120 0 L -120 -50" dur="2.5s" repeatCount="indefinite" /></circle>}

              {/* Tissues (Q2) Top Center */}
              <g transform="translate(350, 20)">
                <rect width="100" height="60" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(q2Fill, 60)} width="100" height={60 - getLiquidY(q2Fill, 60)} rx="10" fill="url(#glucoseGrad)" />
                <text x="50" y="35" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">Tissues (Q2)</text>
              </g>

              {/* Blood Plasma (Q1 & I) Center */}
              <g transform="translate(300, 150)">
                <rect width="200" height="80" rx="15" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect x="0" y={getLiquidY(q1Fill, 80)} width="100" height={80 - getLiquidY(q1Fill, 80)} rx="15" fill="url(#glucoseGrad)" />
                <rect x="100" y={getLiquidY(plasmaFill, 80)} width="100" height={80 - getLiquidY(plasmaFill, 80)} rx="15" fill="url(#insulinGrad)" />
                <text x="100" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="16" fontWeight="800">Blood Plasma</text>
                <text x="50" y="65" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="10">Glucose (Q1)</text>
                <text x="150" y="65" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="10">Insulin (I)</text>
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

              {/* Subq (S1, S2) Right */}
              <g transform="translate(600, 40)">
                <rect width="100" height="80" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(subq1Fill, 80)} width="100" height={80 - getLiquidY(subq1Fill, 80)} rx="10" fill="url(#insulinGrad)" />
                <text x="50" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">Depot (S1)</text>
              </g>
              <g transform="translate(600, 180)">
                <rect width="100" height="80" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(subq2Fill, 80)} width="100" height={80 - getLiquidY(subq2Fill, 80)} rx="10" fill="url(#insulinGrad)" />
                <text x="50" y="45" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="14" fontWeight="800">Depot (S2)</text>
              </g>
            </>
          ) : (
            <>
              {/* Symmetrical Dashed Callout Lines */}
              <g fill="none" stroke={isDark ? "rgba(255,255,255,0.12)" : "rgba(15,23,42,0.12)"} strokeWidth="1.5" strokeDasharray="3 3">
                {/* Left Column connectors */}
                <path d="M 388 122 L 170 122" /> {/* Stomach */}
                <path d="M 400 155 L 170 155" /> {/* Intestine */}
                <path d="M 410 230 L 170 230" /> {/* Tissues */}

                {/* Right Column connectors */}
                <path d={`M ${siteCoords.s1.x} ${siteCoords.s1.y} L 630 68`} /> {/* S1 Depot */}
                <path d={`M ${siteCoords.s2.x} ${siteCoords.s2.y} L 630 168`} /> {/* S2 Depot */}
                <path d="M 400 105 L 520 105 L 520 268 L 630 268" /> {/* Blood Plasma */}
              </g>

              {/* Symmetrical flows / traveling particles */}
              {state.gut_stomach > 1 && (
                <circle cx="130" cy="115" r="4.5" fill={liquidColor} filter="url(#glow)">
                  <animate attributeName="cy" values="100;135" dur="1s" repeatCount="indefinite" />
                </circle>
              )}
              {state.gut_intestine > 1 && (
                <circle cx="280" cy="155" r="4.5" fill={liquidColor} filter="url(#glow)">
                  <animate attributeName="cx" values="170;385" dur="2s" repeatCount="indefinite" />
                </circle>
              )}
              {state.subq_1 > 0.1 && (
                <circle cx="670" cy="115" r="4.5" fill={insulinColor} filter="url(#glow)">
                  <animate attributeName="cy" values="100;135" dur="1.5s" repeatCount="indefinite" />
                </circle>
              )}
              {state.subq_2 > 0.1 && (
                <circle cx="530" cy="168" r="4.5" fill={insulinColor} filter="url(#glow)">
                  <animate attributeName="cx" values="630;375" dur="2.5s" repeatCount="indefinite" />
                </circle>
              )}

              {/* Glowing circular vascular paths overlay on chest & core */}
              <g fill="none" stroke={isDark ? "rgba(34, 211, 238, 0.25)" : "rgba(6, 182, 212, 0.2)"} strokeWidth="2.5" strokeLinecap="round">
                <path d="M 400 95 L 400 230" />
                <path d="M 400 230 L 385 300" />
                <path d="M 400 230 L 415 300" />
                <path d="M 400 95 L 345 130" />
                <path d="M 400 95 L 455 130" />
              </g>

              {/* Torso & Limbs wireframe silhouette contour */}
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
                fill="none"
                stroke={isDark ? "rgba(255,255,255,0.18)" : "rgba(15,23,42,0.18)"}
                strokeWidth="3"
                strokeLinecap="round"
                strokeLinejoin="round" />

              {/* Head & Neck */}
              <circle cx="400" cy="55" r="16" fill="none" stroke={isDark ? "rgba(255,255,255,0.18)" : "rgba(15,23,42,0.18)"} strokeWidth="3" />
              <path d="M 395 71 L 395 80 M 405 71 L 405 80" stroke={isDark ? "rgba(255,255,255,0.18)" : "rgba(15,23,42,0.18)"} strokeWidth="3" />

              {/* Glowing Organ Pins */}
              <g>
                <circle cx="388" cy="122" r="5" fill={liquidColor} filter="url(#glow)" />
                <circle cx="400" cy="155" r="5" fill={liquidColor} filter="url(#glow)" />
                <circle cx="410" cy="230" r="5" fill={liquidColor} filter="url(#glow)" />
                <circle cx="400" cy="105" r="5.5" fill={isDark ? "#e11d48" : "#be123c"} filter="url(#glow)" /> {/* Blood Plasma heart */}
                <circle cx={siteCoords.s1.x} cy={siteCoords.s1.y} r="5" fill={insulinColor} filter="url(#glow)" />
                <circle cx={siteCoords.s2.x} cy={siteCoords.s2.y} r="5" fill={insulinColor} filter="url(#glow)" />
              </g>

              {/* LEFT Column Tanks (Metabolic/Glucose Track) */}
              <g transform="translate(90, 35)">
                <rect width="80" height="65" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(stomachFill, 65)} width="80" height={65 - getLiquidY(stomachFill, 65)} rx="10" fill="url(#glucoseGrad)" />
                <text x="40" y="38" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="12" fontWeight="800">Stomach</text>
              </g>

              <g transform="translate(90, 135)">
                <rect width="80" height="65" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(intestineFill, 65)} width="80" height={65 - getLiquidY(intestineFill, 65)} rx="10" fill="url(#glucoseGrad)" />
                <text x="40" y="38" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="12" fontWeight="800">Intestine</text>
              </g>

              <g transform="translate(90, 235)">
                <rect width="80" height="65" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(q2Fill, 65)} width="80" height={65 - getLiquidY(q2Fill, 65)} rx="10" fill="url(#glucoseGrad)" />
                <text x="40" y="38" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="12" fontWeight="800">Tissues</text>
              </g>

              {/* RIGHT Column Tanks (Insulin/Circulation Track) */}
              <g transform="translate(630, 35)">
                <rect width="80" height="65" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(subq1Fill, 65)} width="80" height={65 - getLiquidY(subq1Fill, 65)} rx="10" fill="url(#insulinGrad)" />
                <text x="40" y="38" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="12" fontWeight="800">Depot (S1)</text>
              </g>

              <g transform="translate(630, 135)">
                <rect width="80" height="65" rx="10" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect y={getLiquidY(subq2Fill, 65)} width="80" height={65 - getLiquidY(subq2Fill, 65)} rx="10" fill="url(#insulinGrad)" />
                <text x="40" y="38" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="12" fontWeight="800">Depot (S2)</text>
              </g>

              <g transform="translate(630, 235)">
                <rect width="100" height="65" rx="12" fill={isDark ? "#1e293b" : "#e2e8f0"} stroke={isDark ? "#475569" : "#cbd5e1"} strokeWidth="2" />
                <rect x="0" y={getLiquidY(q1Fill, 65)} width="50" height={65 - getLiquidY(q1Fill, 65)} rx="10" fill="url(#glucoseGrad)" />
                <rect x="50" y={getLiquidY(plasmaFill, 65)} width="50" height={65 - getLiquidY(plasmaFill, 65)} rx="10" fill="url(#insulinGrad)" />
                <text x="50" y="28" textAnchor="middle" fill={isDark ? "#fff" : "#000"} fontSize="11" fontWeight="800">Blood Plasma</text>
                <text x="25" y="48" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="8">Glucose</text>
                <text x="75" y="48" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="8">Insulin</text>
              </g>
            </>
          )}

          {/* Insulin Actions UI Indicator */}
          <g transform="translate(300, 310)">
            <text x="100" y="10" textAnchor="middle" fill={isDark ? "#94a3b8" : "#64748b"} fontSize="11" fontWeight="700">Insulin Action (X1, X2, X3)</text>
            <rect x="0" y="18" width="60" height="8" rx="4" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="0" y="18" width={Math.min(60, state.x1 * 600)} height="8" rx="4" fill={insulinColor} filter="url(#glow)" />

            <rect x="70" y="18" width="60" height="8" rx="4" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="70" y="18" width={Math.min(60, state.x2 * 120)} height="8" rx="4" fill={insulinColor} filter="url(#glow)" />

            <rect x="140" y="18" width="60" height="8" rx="4" fill={isDark ? "#334155" : "#cbd5e1"} />
            <rect x="140" y="18" width={Math.min(60, state.x3 * 60)} height="8" rx="4" fill={insulinColor} filter="url(#glow)" />
          </g>

        </svg>
      </div>
    </div>
  );
};

function App() {
  const [theme, setTheme] = useState('dark');
  const [formData, setFormData] = useState({
    weight: 83.91,
    carbs_g: 0.0,
    sugar_g: 0.0,
    fat_g: 0.0,
    protein_g: 0.0,
    infusion_site: 'Abdomen'
  });

  const [results, setResults] = useState<ResultsData | null>(null);
  const [chartData, setChartData] = useState<any[]>([]);
  const [isLoading, setIsLoading] = useState(false);
  const [activeTab, setActiveTab] = useState<'optimize' | 'log'>('optimize');
  const [logType, setLogType] = useState<'meal' | 'insulin'>('meal');
  const [logFormData, setLogFormData] = useState({
    carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0,
    units: 0, type: 'rapid'
  });
  const [notification, setNotification] = useState<{ message: string, type: 'success' | 'error' } | null>(null);

  // Playback State
  const [isPlaying, setIsPlaying] = useState(false);
  const [playbackSpeed, setPlaybackSpeed] = useState(1);
  const [currentTimeIndex, setCurrentTimeIndex] = useState(0);
  const [layoutView, setLayoutView] = useState<'split' | 'graph' | 'flow'>('split');
  const [diagramMode, setDiagramMode] = useState<'anatomical' | 'technical'>('anatomical');

  const showNotification = (message: string, type: 'success' | 'error' = 'success') => {
    setNotification({ message, type });
    setTimeout(() => setNotification(null), 4000);
  };

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
  }, [theme]);

  const toggleTheme = () => setTheme(theme === 'dark' ? 'light' : 'dark');

  useEffect(() => {
    let interval: any;
    if (isPlaying && results && results.states && results.states.length > 0) {
      interval = setInterval(() => {
        setCurrentTimeIndex((prev) => {
          if (prev >= results.states.length - 1) {
            setIsPlaying(false);
            return prev;
          }
          return prev + 1;
        });
      }, 200 / playbackSpeed);
    }
    return () => clearInterval(interval);
  }, [isPlaying, playbackSpeed, results]);

  const fetchPastPrediction = async () => {
    try {
      const res = await fetch('http://localhost:8080/api/predictions/past');
      if (res.ok) {
        const data = await res.json();
        return data.past_prediction || [];
      }
    } catch (e) {
      console.error(e);
    }
    return [];
  };

  const handleInputChange = (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => {
    const { name, value } = e.target;
    setFormData({ ...formData, [name]: name === 'infusion_site' ? value : parseFloat(value) || 0 });
  };

  const handleLogInputChange = (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => {
    const { name, value } = e.target;
    setLogFormData({ ...logFormData, [name]: name === 'type' ? value : parseFloat(value) || 0 });
  };

  const handleLogSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    try {
      const endpoint = logType === 'meal' ? '/api/log/meal' : '/api/log/insulin';
      const body = logType === 'meal'
        ? { carbs_g: logFormData.carbs_g, fat_g: logFormData.fat_g, protein_g: logFormData.protein_g, sugar_g: logFormData.sugar_g }
        : { units: logFormData.units, type: logFormData.type };

      const res = await fetch(`http://localhost:8080${endpoint}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
      });

      if (res.ok) {
        showNotification(`${logType.charAt(0).toUpperCase() + logType.slice(1)} committed to history`, 'success');
        setLogFormData({ carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, units: 0, type: 'rapid' });
        if (results) {
          handleSimulate(new Event('submit') as any);
        }
      } else {
        showNotification(`Failed to log ${logType}`, 'error');
      }
    } catch (e) {
      console.error(e);
      showNotification('Command connection lost', 'error');
    }
  };

  const handleSimulate = async (e: React.FormEvent) => {
    e.preventDefault();
    setIsLoading(true);
    try {
      const response = await fetch('http://localhost:8080/api/optimize', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(formData)
      });

      if (!response.ok) throw new Error('Failed to fetch from API');

      const data: ResultsData = await response.json();
      setResults(data);
      setCurrentTimeIndex(24); // Set to t=0 (index 24)
      setIsPlaying(false);

      const pastPrediction = await fetchPastPrediction();

      const historyData = (data.history || []).map((step, index) => ({
        time: (index - 24) * 5,
        history_bg: step.bg_error,
        past_predicted_bg: (pastPrediction && pastPrediction.length > index) ? pastPrediction[index] : undefined
      }));

      const tZero = {
        time: 0,
        history_bg: data.bg_curve[0],
        predicted_bg: data.bg_curve[0],
        past_predicted_bg: (pastPrediction && pastPrediction.length > 24) ? pastPrediction[24] : undefined
      };

      const predictedData = data.bg_curve.map((bg: number, index: number) => {
        if (index === 0) return null;
        return {
          time: index * 5,
          predicted_bg: bg,
          past_predicted_bg: (pastPrediction && pastPrediction.length > 24 + index) ? pastPrediction[24 + index] : undefined
        };
      }).filter(Boolean);

      setChartData([...historyData, tZero, ...predictedData]);
    } catch (err) {
      console.error(err);
      showNotification('Solver execution failed', 'error');
    } finally {
      setIsLoading(false);
    }
  };

  const togglePlayback = () => setIsPlaying(!isPlaying);
  const currentState = results?.states?.[currentTimeIndex];

  return (
    <div className="app-container">
      <header className="header">
        <h1>BetaDaemon Command</h1>
        <button className="theme-toggle" onClick={toggleTheme}>
          {theme === 'dark' ? <Sun size={20} /> : <Moon size={20} />}
        </button>
      </header>

      <div className="grid">
        <aside className="glass-panel">
          <div className="tab-nav">
            <button className={`tab-btn ${activeTab === 'optimize' ? 'active' : ''}`} onClick={() => setActiveTab('optimize')}>
              <Zap size={16} style={{ marginRight: '8px' }} /> Optimize
            </button>
            <button className={`tab-btn ${activeTab === 'log' ? 'active' : ''}`} onClick={() => setActiveTab('log')}>
              <Activity size={16} style={{ marginRight: '8px' }} /> Log Data
            </button>
          </div>

          {activeTab === 'optimize' ? (
            <form className="controls-form" onSubmit={handleSimulate}>
              <div className="input-group">
                <label>Weight (kg)</label>
                <input type="number" name="weight" value={formData.weight} onChange={handleInputChange} step="0.1" />
              </div>
              <div className="input-group">
                <label>Carbohydrates (g)</label>
                <input type="number" name="carbs_g" value={formData.carbs_g} onChange={handleInputChange} />
              </div>
              <div className="input-group">
                <label>Sugar (g)</label>
                <input type="number" name="sugar_g" value={formData.sugar_g} onChange={handleInputChange} />
              </div>
              <div className="input-group">
                <label>Fat (g)</label>
                <input type="number" name="fat_g" value={formData.fat_g} onChange={handleInputChange} />
              </div>
              <div className="input-group">
                <label>Protein (g)</label>
                <input type="number" name="protein_g" value={formData.protein_g} onChange={handleInputChange} />
              </div>
              <div className="input-group">
                <label>Infusion Site</label>
                <select name="infusion_site" value={formData.infusion_site} onChange={handleInputChange}>
                  <option value="Abdomen">Abdomen</option>
                  <option value="Arm">Arm</option>
                  <option value="Leg">Leg / Buttocks</option>
                </select>
              </div>
              <button type="submit" className="primary" disabled={isLoading}>
                {isLoading ? 'Processing Physics...' : 'Execute Optimizer'}
              </button>
            </form>
          ) : (
            <div className="controls-form">
              <div style={{ display: 'flex', gap: '8px', marginBottom: '1rem' }}>
                <button className="tab-btn" style={{ background: logType === 'meal' ? 'rgba(34, 211, 238, 0.15)' : 'transparent', color: logType === 'meal' ? 'var(--accent-cyan)' : 'var(--text-muted)' }} onClick={() => setLogType('meal')}>
                  <Coffee size={16} style={{ marginRight: '8px' }} /> Meal
                </button>
                <button className="tab-btn" style={{ background: logType === 'insulin' ? 'rgba(244, 114, 182, 0.15)' : 'transparent', color: logType === 'insulin' ? 'var(--accent-magenta)' : 'var(--text-muted)' }} onClick={() => setLogType('insulin')}>
                  <Syringe size={16} style={{ marginRight: '8px' }} /> Insulin
                </button>
              </div>

              <form onSubmit={handleLogSubmit} style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem' }}>
                {logType === 'meal' ? (
                  <>
                    <div className="input-group"><label>Carbohydrates (g)</label><input type="number" name="carbs_g" value={logFormData.carbs_g} onChange={handleLogInputChange} /></div>
                    <div className="input-group"><label>Sugar (g)</label><input type="number" name="sugar_g" value={logFormData.sugar_g} onChange={handleLogInputChange} /></div>
                    <div className="input-group"><label>Fat (g)</label><input type="number" name="fat_g" value={logFormData.fat_g} onChange={handleLogInputChange} /></div>
                    <div className="input-group"><label>Protein (g)</label><input type="number" name="protein_g" value={logFormData.protein_g} onChange={handleLogInputChange} /></div>
                  </>
                ) : (
                  <>
                    <div className="input-group"><label>Units</label><input type="number" name="units" value={logFormData.units} onChange={handleLogInputChange} step="0.1" /></div>
                    <div className="input-group"><label>Type</label>
                      <select name="type" value={logFormData.type} onChange={handleLogInputChange}>
                        <option value="rapid">Rapid-Acting</option>
                        <option value="long">Long-Acting</option>
                      </select>
                    </div>
                  </>
                )}
                <button type="submit" className="primary">Commit {logType === 'meal' ? 'Meal' : 'Insulin'}</button>
              </form>
            </div>
          )}
        </aside>

        <main className="glass-panel main-panel-scroll">
          {isLoading ? (
            <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', color: 'var(--text-muted)' }}>
              <div className="loader-spinner"></div>
              <style>{`@keyframes spin { 0% { transform: rotate(0deg); } 100% { transform: rotate(360deg); } } .loader-spinner { margin-bottom: 2rem; width: 60px; height: 60px; border: 4px solid rgba(255,255,255,0.05); border-top: 4px solid var(--accent-cyan); border-radius: 50%; animation: spin 1s cubic-bezier(0.4, 0, 0.2, 1) infinite; }`}</style>
              <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.75rem' }}>Solving Physiology ODEs</h2>
              <p style={{ marginTop: '0.5rem' }}>Searching for global bolus optimum...</p>
            </div>
          ) : results ? (
            <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem' }}>

              <div className="top-row" style={{ marginBottom: 0 }}>
                <div className="result-cards" style={{ flex: 1, marginBottom: 0 }}>
                  <div className="stat-card highlight">
                    <span className="stat-label">Immediate</span>
                    <div className="stat-value">{results.bolus_plan.ImmediateUnits.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                  </div>
                  <div className="stat-card highlight-magenta">
                    <span className="stat-label">Delayed</span>
                    <div className="stat-value">{results.bolus_plan.DelayedUnits.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                  </div>
                  <div className="stat-card">
                    <span className="stat-label">Wait Time</span>
                    <div className="stat-value">{results.bolus_plan.PreBolusMin} <span style={{ fontSize: '1rem' }}>min</span></div>
                  </div>
                  <div className="stat-card">
                    <span className="stat-label">Delay At</span>
                    <div className="stat-value">{results.bolus_plan.DelayMin} <span style={{ fontSize: '1rem' }}>min</span></div>
                  </div>
                </div>
              </div>

              {results.bg_curve.some(bg => bg < 70) && (
                <div style={{ background: 'rgba(244, 63, 94, 0.12)', border: '1px solid rgba(244, 63, 94, 0.4)', padding: '1rem', borderRadius: '16px', display: 'flex', alignItems: 'center', gap: '1rem', color: '#f43f5e', fontWeight: 800 }}>
                  <Zap size={20} />
                  <span>CRITICAL ALERT: Predicted glucose nadir below 70 mg/dL. Consider reducing bolus or adding carbs.</span>
                </div>
              )}

              {/* Glassmorphic Layout Tabs Switcher */}
              <div style={{
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                background: theme === 'dark' ? 'rgba(30, 41, 59, 0.4)' : 'rgba(241, 245, 249, 0.6)',
                padding: '0.5rem',
                borderRadius: '16px',
                border: '1px solid var(--border-color)',
                backdropFilter: 'blur(12px)',
                boxShadow: theme === 'dark' ? '0 4px 30px rgba(0, 0, 0, 0.2)' : '0 4px 30px rgba(0, 0, 0, 0.05)',
                marginTop: '0.25rem'
              }}>
                <div style={{ display: 'flex', gap: '0.5rem' }}>
                  <button
                    onClick={() => setLayoutView('split')}
                    style={{
                      background: layoutView === 'split' ? 'var(--accent-cyan)' : 'transparent',
                      color: layoutView === 'split' ? '#0f172a' : 'var(--text-main)',
                      border: 'none',
                      padding: '0.6rem 1.2rem',
                      borderRadius: '12px',
                      cursor: 'pointer',
                      fontWeight: '700',
                      fontSize: '0.85rem',
                      display: 'flex',
                      alignItems: 'center',
                      gap: '0.5rem',
                      transition: 'all 0.25s cubic-bezier(0.4, 0, 0.2, 1)',
                      boxShadow: layoutView === 'split' ? '0 0 12px var(--glow-cyan)' : 'none'
                    }}
                  >
                    📊 Split View
                  </button>
                  <button
                    onClick={() => setLayoutView('graph')}
                    style={{
                      background: layoutView === 'graph' ? 'var(--accent-cyan)' : 'transparent',
                      color: layoutView === 'graph' ? '#0f172a' : 'var(--text-main)',
                      border: 'none',
                      padding: '0.6rem 1.2rem',
                      borderRadius: '12px',
                      cursor: 'pointer',
                      fontWeight: '700',
                      fontSize: '0.85rem',
                      display: 'flex',
                      alignItems: 'center',
                      gap: '0.5rem',
                      transition: 'all 0.25s cubic-bezier(0.4, 0, 0.2, 1)',
                      boxShadow: layoutView === 'graph' ? '0 0 12px var(--glow-cyan)' : 'none'
                    }}
                  >
                    📈 Prediction Graph
                  </button>
                  <button
                    onClick={() => setLayoutView('flow')}
                    style={{
                      background: layoutView === 'flow' ? 'var(--accent-cyan)' : 'transparent',
                      color: layoutView === 'flow' ? '#0f172a' : 'var(--text-main)',
                      border: 'none',
                      padding: '0.6rem 1.2rem',
                      borderRadius: '12px',
                      cursor: 'pointer',
                      fontWeight: '700',
                      fontSize: '0.85rem',
                      display: 'flex',
                      alignItems: 'center',
                      gap: '0.5rem',
                      transition: 'all 0.25s cubic-bezier(0.4, 0, 0.2, 1)',
                      boxShadow: layoutView === 'flow' ? '0 0 12px var(--glow-cyan)' : 'none'
                    }}
                  >
                    👤 Physiological Flow
                  </button>
                </div>

                {/* Anatomical Mode Toggle inside active tab switcher */}
                {(layoutView === 'split' || layoutView === 'flow') && (
                  <div style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: '0.25rem',
                    background: theme === 'dark' ? 'rgba(0, 0, 0, 0.2)' : 'rgba(0, 0, 0, 0.05)',
                    padding: '0.25rem',
                    borderRadius: '10px'
                  }}>
                    <button
                      onClick={() => setDiagramMode('anatomical')}
                      style={{
                        background: diagramMode === 'anatomical' ? 'rgba(0, 242, 254, 0.15)' : 'transparent',
                        color: diagramMode === 'anatomical' ? 'var(--accent-cyan)' : 'var(--text-muted)',
                        border: diagramMode === 'anatomical' ? '1px solid rgba(0, 242, 254, 0.3)' : '1px solid transparent',
                        padding: '0.35rem 0.75rem',
                        borderRadius: '8px',
                        cursor: 'pointer',
                        fontWeight: '700',
                        fontSize: '0.75rem',
                        display: 'flex',
                        alignItems: 'center',
                        gap: '0.25rem',
                        transition: 'all 0.2s'
                      }}
                    >
                      👤 Anatomical
                    </button>
                    <button
                      onClick={() => setDiagramMode('technical')}
                      style={{
                        background: diagramMode === 'technical' ? 'rgba(0, 242, 254, 0.15)' : 'transparent',
                        color: diagramMode === 'technical' ? 'var(--accent-cyan)' : 'var(--text-muted)',
                        border: diagramMode === 'technical' ? '1px solid rgba(0, 242, 254, 0.3)' : '1px solid transparent',
                        padding: '0.35rem 0.75rem',
                        borderRadius: '8px',
                        cursor: 'pointer',
                        fontWeight: '700',
                        fontSize: '0.75rem',
                        display: 'flex',
                        alignItems: 'center',
                        gap: '0.25rem',
                        transition: 'all 0.2s'
                      }}
                    >
                      ⚙️ Technical
                    </button>
                  </div>
                )}
              </div>

              {/* Main content grid: Flow on the left, Graph on the right */}
              <div
                className="dashboard-results-grid"
                style={{
                  gridTemplateColumns: layoutView === 'split' ? undefined : '1fr',
                  gap: '1.5rem',
                  marginTop: '0.5rem'
                }}
              >

                {/* Animated Physiological Dashboard */}
                {currentState && (layoutView === 'split' || layoutView === 'flow') && (
                  <div className="dashboard-section glass-panel" style={{ margin: 0, height: '100%', display: 'flex', flexDirection: 'column', justifyContent: 'space-between', padding: '1.5rem' }}>
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
                      <div style={{ display: 'flex', flexDirection: 'column' }}>
                        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Hovorka Physiology Flow</h2>
                        <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                          {diagramMode === 'anatomical' ? 'Visualizing subcutaneous depots, circulatory tracks, and organ disposal' : 'Compartmental modeling schematic representation'}
                        </span>
                      </div>
                      <div className="timeline-badge" style={{ fontSize: '0.9rem', padding: '0.4rem 0.8rem', background: 'var(--accent-cyan)', color: '#000', fontWeight: 'bold' }}>
                        T {currentState.time_min > 0 ? '+' : ''}{currentState.time_min} min
                      </div>
                    </div>

                    <PhysiologicalDiagram state={currentState} theme={theme} mode={diagramMode} infusionSite={formData.infusion_site} />

                    <div className="playback-controls" style={{ marginTop: '1.5rem' }}>
                      <button className="play-btn" onClick={togglePlayback} style={{ display: 'flex', alignItems: 'center', gap: '0.25rem', minWidth: '85px', justifyContent: 'center' }}>
                        {isPlaying ? '⏸ Pause' : '▶ Play'}
                      </button>
                      <input
                        type="range"
                        className="time-slider"
                        min={0}
                        max={results.states.length - 1}
                        value={currentTimeIndex}
                        onChange={(e) => {
                          setIsPlaying(false);
                          setCurrentTimeIndex(parseInt(e.target.value));
                        }}
                      />
                      <select
                        className="speed-selector"
                        value={playbackSpeed}
                        onChange={(e) => setPlaybackSpeed(Number(e.target.value))}
                      >
                        <option value={1}>1x Speed</option>
                        <option value={2}>2x Speed</option>
                        <option value={4}>4x Speed</option>
                        <option value={8}>8x Speed</option>
                      </select>
                    </div>
                  </div>
                )}

                {/* Glucose Prediction Graph */}
                {(layoutView === 'split' || layoutView === 'graph') && (
                  <div className="glass-panel" style={{ padding: '1.5rem', height: '100%', display: 'flex', flexDirection: 'column', justifyContent: 'space-between' }}>
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
                      <div style={{ display: 'flex', flexDirection: 'column' }}>
                        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Glucose Prediction Curve</h2>
                        <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                          Simulated glycemic response under insulin bolus plan
                        </span>
                      </div>
                    </div>

                    <div className="chart-container" style={{ flex: 1, minHeight: '380px', height: '100%', marginTop: 0 }}>
                      <ResponsiveContainer width="100%" height="100%">
                        <LineChart data={chartData} margin={{ top: 10, right: 10, left: -20, bottom: 0 }}>
                          <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)'} />
                          <XAxis
                            dataKey="time"
                            stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                            fontSize={11}
                            tickFormatter={(t) => t === 0 ? 'Now' : `${t}m`}
                          />
                          <YAxis
                            stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                            domain={[0, 300]}
                            fontSize={11}
                          />
                          <Tooltip content={<CustomTooltip />} />
                          <ReferenceLine y={120} stroke="#f43f5e" strokeOpacity={0.3} strokeDasharray="8 8" />
                          <ReferenceLine y={90} stroke="#f43f5e" strokeOpacity={0.3} strokeDasharray="8 8" />

                          {/* Synchronized Timeline Indicator */}
                          {currentState && (
                            <ReferenceLine x={currentState.time_min} stroke="var(--accent-cyan)" strokeWidth={2} strokeOpacity={0.8} />
                          )}

                          <Line
                            type="monotone"
                            dataKey="history_bg"
                            stroke="#94a3b8"
                            strokeWidth={3}
                            dot={false}
                            name="Actual BG"
                            strokeOpacity={0.5}
                          />
                          <Line
                            type="monotone"
                            dataKey="predicted_bg"
                            stroke="var(--accent-cyan)"
                            strokeWidth={5}
                            dot={false}
                            name="Prediction"
                            filter="drop-shadow(0 0 8px var(--glow-cyan))"
                          />
                          <Line
                            type="monotone"
                            dataKey="past_predicted_bg"
                            stroke="var(--accent-orange)"
                            strokeWidth={3}
                            dot={false}
                            strokeDasharray="4 4"
                            name="2h Forecast Accuracy"
                          />
                        </LineChart>
                      </ResponsiveContainer>
                    </div>
                  </div>
                )}

              </div>
            </div>

          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', color: 'var(--text-muted)' }}>
              <TrendingUp size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
              <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)' }}>Awaiting Physiological Data</h2>
              <p>Execute optimizer to view predictive trajectories.</p>
            </div>
          )}
        </main>
      </div>

      {notification && (
        <div className="notification" style={{ borderColor: notification.type === 'error' ? '#f43f5e' : 'var(--accent-cyan)' }}>
          <Zap size={20} color={notification.type === 'error' ? '#f43f5e' : 'var(--accent-cyan)'} />
          <span>{notification.message}</span>
        </div>
      )}
    </div>
  );
}

export default App;
