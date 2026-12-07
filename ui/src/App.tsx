import React, { useState, useEffect, useMemo, useRef, useCallback } from 'react';
import { ComposedChart, Area, Bar, Line, Scatter, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine, ReferenceArea } from 'recharts';
import { Moon, Sun, Zap, Coffee, Syringe, Activity, TrendingUp, Clock, BookOpen, LayoutDashboard, Layers, Pill, FlaskConical, FileText, AlertTriangle, CheckCircle2, RefreshCw, X, ChevronDown, ChevronRight, User, Settings, Plus, BarChart3, StickyNote, UtensilsCrossed, HeartPulse, Scale, GitCompareArrows } from 'lucide-react';
import DashboardTab from './components/tabs/DashboardTab';
import TrendsTab from './components/tabs/TrendsTab';
import CaseStudiesTab from './components/tabs/CaseStudiesTab';
import AblationTab from './components/tabs/AblationTab';
import EndoReportTab from './components/tabs/EndoReportTab';
import EnKFResidualsTab from './components/tabs/EnKFResidualsTab';
import CounterfactualTab from './components/tabs/CounterfactualTab';
import OptimizeResultsPanel from './components/optimize/OptimizeResultsPanel';
import { attachClinicalCurveToPoints } from './components/optimize/counterfactualHelpers';
import FoodLibraryWorkspace from './components/FoodLibrary/FoodLibraryWorkspace';
import MealQuantityInput from './components/MealBuilder/MealQuantityInput';
import { GI_TIERS } from './components/FoodLibrary/giTiers';
import { triggerPhysiologyCalibration, fetchSyncStatus, fetchCurrentState, deleteExclusion, fetchClinicalSettings, saveClinicalSettingsApi, isAbortError, API_BASE, errorMessage, type CGMPoint, type LogbookEntry, type PhysiologyResponse } from './api';
import {
  DEFAULT_CLINICAL_SETTINGS,
  clinicalSettingsToDraft,
  hasClinicalSettingsChanges,
  parsePositiveClinicalDraftField,
  validateClinicalSettingsDraft,
  type ClinicalSettingsDraft,
} from './utils/clinicalSettings';
import {
  convertQuantityForUnitSwitch,
  createMealBuilderRow,
  resolveMealComponents,
  scaleMealComponents,
} from './utils/mealQuantity';
import { PROFILE_WEIGHT_KG, resolveLogWeight } from './utils/logWeight';
import type { SyncStatusResponse, HistoricalData, HistoricalMealEvent, EditableEvent, DoseSchedule, FoodItem, MealBuilderRow, OptimizeChartPoint, ClinicalSettings, ClinicalCounterfactual } from './types';
import { EventEditModal, EventDeleteConfirmModal } from './components/modals/EventEditModal';
import { EventLogTable } from './components/shared/EventLogTable';
import { presentSyncStream, syncToneColor } from './components/shared/syncHealthPresentation';
import { useDocumentVisible } from './hooks/useDocumentVisible';
import useMediaQuery from './hooks/useMediaQuery';
import { HEART_RATE_COLOR, HEART_RATE_DATA_KEY, HEART_RATE_SERIES_NAME, HEART_RATE_STROKE_WIDTH, HEART_RATE_Y_AXIS_ID, formatHeartRateBpm } from './heartRate';
import './index.css';

interface MealComponent {
  foodId: number;
  servings: number;
}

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

interface StartingStateSnapshot {
  mode: string;
  bg: number;
  iob: number;
  cob: number;
  raw_ode_iob: number;
  model_type: string;
  parameters_source: string;
}

interface ResultsData {
  model_type?: string;
  delivery_mode?: 'extended_wave' | 'split_bolus';
  starting_state?: StartingStateSnapshot;
  bolus_plan: {
    ImmediateUnits: number;
    DelayedUnits: number;
    DelayMin: number;
    PreBolusMin: number;
  };
  dose_schedule?: DoseSchedule;
  schedule_breakdown?: string;
  bg_curve: number[];
  history: {
    timestamp: string;
    bg_error: number;
    has_bg?: boolean;
    bg_source?: string;
    carbs_g: number;
    fat_g: number;
    protein_g: number;
    fiber_g: number;
    active_insulin: number;
    time_sin: number;
    time_cos: number;
  }[];
  states: TrajectoryState[];
  is_coherent?: boolean;
  coherence_reason?: string;
  // Pure ODE (pre-LSTM-residual merge) glucose baseline across the horizon.
  ode_baseline_mgdl?: number[];
  // Max |hybrid − ODE| deviation (mg/dL) across the horizon (0 when no LSTM merge).
  lstm_max_abs_delta: number;
  confidence_metrics?: {
    min_total_dose: number;
    max_total_dose: number;
    min_immediate_dose: number;
    max_immediate_dose: number;
    min_delayed_dose: number;
    max_delayed_dose: number;
  };
  stability?: {
    raw_dose: number;
    smoothed_dose: number;
    confidence: 'high' | 'medium' | 'low';
    confidence_note: string;
    variance: number;
    is_stable: boolean;
    sensor_anomaly: boolean;
  };
  clinical_recommendation?: {
    carb_dose: number;
    correction_dose: number;
    total_dose: number;
    icr: number;
    cf: number;
    target_bg: number;
    current_bg: number;
  };
  // Additive, non-blocking ICR-reference comparison (display-only; omitted by
  // older servers and for manual-sim / blocked runs).
  ref_bolus_u?: number | null;
  delta_from_ref_u?: number | null;
  clinical_counterfactual?: ClinicalCounterfactual | null;
}

/** One row of the logbook trajectory overlay chart. */
interface LogbookChartRow {
  time: number;
  predicted: number;
  actual?: number;
}

/** One ranked model row from the research leaderboard panel. */
interface LeaderboardScore {
  name: string;
  blended_score: number;
  correlation: number;
  rmse: number;
  clarke_zone_a?: number;
  cgega_benign?: number;
  predictions?: number[];
}

/** GET /api/leaderboard envelope used by the research panel. */
interface LeaderboardApiResponse {
  scores?: LeaderboardScore[];
  actualBGs?: (number | null)[];
}

/**
 * One row of the live history board chart. Every series (glucose, meals,
 * insulin, steps, HR, forecast) shares one numeric epochMs coordinate.
 */
interface HistoryBoardRow {
  epochMs: number;
  time: string;
  bg?: number;
  carbs?: number;
  insulin?: number;
  steps?: number;
  heart_rate_bpm?: number | null;
  pred_mean?: number;
  pred_min?: number;
  pred_max?: number;
}

// Sub-component for the interactive diagram
const PhysiologicalDiagram = React.memo(({
  state,
  theme,
  mode = 'anatomical',
  infusionSite = 'Abdomen',
  modelType = 'stubbington',
  isAnimating = false,
}: {
  state: TrajectoryState;
  theme: string;
  mode?: 'anatomical' | 'technical';
  infusionSite?: string;
  modelType?: string;
  isAnimating?: boolean;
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

const loadingPhrases = [
  "Reticulating splines...",
  "Solving Physiology ODEs...",
  "Calibrating insulin sensitivity...",
  "Searching for global bolus optimum...",
  "Estimating gastric emptying rate...",
  "Backpropagating LSTM errors...",
  "Consulting the pancreas...",
  "Modeling carbohydrate absorption...",
  "Crunching endogenous glucose production...",
  "Warming up the Hovorka equations...",
  "Tuning UVA/Padova constants...",
  "Calculating residual standard error...",
  "Evaluating multi-phase insulin kinetics...",
  "Simulating hepatic extraction...",
  "Deriving beta-cell responsiveness...",
  "Aligning subcutaneous delays...",
  "Integrating glucose-insulin dynamics...",
  "Optimizing objective function...",
  "Applying Nelder-Mead simplex...",
  "Scaling physiological bounds...",
  "Bypassing the liver...",
  "Negotiating with glucose receptors...",
  "Checking interstitial fluid levels...",
  "Predicting the future...",
  "Generating multi-horizon forecasts...",
  "Computing optimal wait times..."
];

const SimsLoadingScreen = () => {
  const [mainText, setMainText] = useState(loadingPhrases[1]);
  const [subText, setSubText] = useState(loadingPhrases[3]);
  const isDocumentVisible = useDocumentVisible();

  useEffect(() => {
    if (!isDocumentVisible) return;
    const mainInterval = setInterval(() => {
      setMainText(loadingPhrases[Math.floor(Math.random() * loadingPhrases.length)]);
    }, 2800);

    const subInterval = setInterval(() => {
      setSubText(loadingPhrases[Math.floor(Math.random() * loadingPhrases.length)]);
    }, 1400);

    return () => {
      clearInterval(mainInterval);
      clearInterval(subInterval);
    };
  }, [isDocumentVisible]);

  return (
    <div className="loading-screen">
      <div className="loader-spinner"></div>
      <h2 className="sims-main-text">{mainText}</h2>
      <p className="sims-sub-text">{subText}</p>
    </div>
  );
};

// Default-tooltip formatter for the history board: heart-rate entries render
// with bpm units; null/absent samples render as an em dash — never 0.
// Scatter series echo their x-axis coordinate as a payload entry named after
// the axis dataKey ("epochMs"), which duplicated the raw epoch value in the
// tooltip; those entries are dropped here so the tooltip keeps a single
// local-clock label (via labelFormatter) plus clean metric rows only.
const historyTooltipFormatter = (value: unknown, name: unknown): [React.ReactNode, string] | null => {
  const label = typeof name === 'string' ? name : String(name);
  if (label === 'epochMs') return null;
  if (label === HEART_RATE_SERIES_NAME) {
    return [formatHeartRateBpm(typeof value === 'number' ? value : null), label];
  }
  return [value as React.ReactNode, label];
};

const HistoryMetrics = ({ data }: { data: HistoricalData }) => {
  if (!data || !data.bg_readings || data.bg_readings.length === 0) return null;

  const readings = data.bg_readings.map(r => r.value);
  const total = readings.length;

  let inRange = 0;
  let belowRange = 0;
  let aboveRange = 0;
  let sum = 0;

  readings.forEach(bg => {
    if (bg < 70) belowRange++;
    else if (bg > 180) aboveRange++;
    else inRange++;
    sum += bg;
  });

  const tir = (inRange / total) * 100;
  const tbr = (belowRange / total) * 100;
  const tar = (aboveRange / total) * 100;
  const avgBg = sum / total;

  // GMI Formula: 3.31 + (0.02392 * mean_BG)
  const gmi = 3.31 + (0.02392 * avgBg);

  // Coefficient of Variation (CV)
  const meanSqDiff = readings.reduce((acc, val) => acc + Math.pow(val - avgBg, 2), 0) / total;
  const stdDev = Math.sqrt(meanSqDiff);
  const cv = (stdDev / avgBg) * 100;

  return (
    <div className="top-row" style={{ marginBottom: '1rem' }}>
      <div className="result-cards" style={{ flex: 1, marginBottom: 0, gridTemplateColumns: 'repeat(auto-fit, minmax(130px, 1fr))' }}>
        <div className="stat-card" title="Time In Range (70-180 mg/dL). Goal: >70%">
          <span className="stat-label">Time In Range</span>
          <div className="stat-value" style={{ color: tir >= 70 ? 'var(--status-ok)' : 'var(--status-warn)' }}>{tir.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card" title="Time Below Range (<70 mg/dL). Goal: <4%">
          <span className="stat-label">Time Below</span>
          <div className="stat-value" style={{ color: tbr > 4 ? 'var(--status-crit)' : undefined }}>{tbr.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card" title="Time Above Range (>180 mg/dL). Goal: <25%">
          <span className="stat-label">Time Above</span>
          <div className="stat-value" style={{ color: tar > 25 ? 'var(--status-warn)' : undefined }}>{tar.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card highlight" title="Average Glucose">
          <span className="stat-label">Average BG</span>
          <div className="stat-value">{avgBg.toFixed(0)} <span style={{ fontSize: '0.9rem' }}>mg/dL</span></div>
        </div>
        <div className="stat-card" title="Glucose Management Indicator (eA1C)">
          <span className="stat-label">GMI (eA1C)</span>
          <div className="stat-value">{gmi.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
        <div className="stat-card" title="Coefficient of Variation (Glycemic Variability). Goal: <36%">
          <span className="stat-label">Variability (CV)</span>
          <div className="stat-value" style={{ color: cv > 36 ? 'var(--status-warn)' : undefined }}>{cv.toFixed(1)}<span style={{ fontSize: '0.9rem' }}>%</span></div>
        </div>
      </div>
    </div>
  );
};

const LogbookChart = ({ prediction, createdAt }: { prediction: number[], createdAt: string }) => {
  const [chartData, setChartData] = useState<LogbookChartRow[]>([]);

  useEffect(() => {
    const controller = new AbortController();
    // Build prediction data
    const data: LogbookChartRow[] = prediction.map((bg, i) => ({ time: i * 5, predicted: bg }));

    // Fetch actual CGM
    const dur = prediction.length * 5;
    fetch(`${API_BASE}/api/cgm?start=${encodeURIComponent(createdAt)}&duration=${dur}`, {
      signal: controller.signal,
    })
      .then(r => r.json())
      .then((cgm: CGMPoint[]) => {
        if (controller.signal.aborted) return;
        // Merge CGM into nearest 5-min slots
        if (cgm && cgm.length > 0) {
          cgm.forEach((pt) => {
            const slot = Math.round((pt.min ?? Number.NaN) / 5) * 5;
            const idx = data.findIndex(d => d.time === slot);
            if (idx >= 0) {
              data[idx].actual = pt.value;
            }
          });
        }
        setChartData([...data]);
      })
      .catch(() => {
        if (!controller.signal.aborted) {
          setChartData(data);
        }
      });

    return () => {
      controller.abort();
    };
  }, [prediction, createdAt]);

  if (chartData.length === 0) return null;

  return (
    <ResponsiveContainer width="100%" height="100%">
      <ComposedChart data={chartData} margin={{ top: 5, right: 5, left: -25, bottom: 0 }}>
        <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" vertical={false} />
        <XAxis dataKey="time" stroke="var(--text-muted)" tick={{ fontSize: 10 }} tickFormatter={(v: number) => `${v}m`} />
        <YAxis domain={['dataMin - 10', 'dataMax + 10']} stroke="var(--text-muted)" tick={{ fontSize: 10 }} />
        <Tooltip
          contentStyle={{ background: 'var(--bg-darker)', border: '1px solid var(--border-color)', borderRadius: '8px', fontSize: '0.75rem' }}
          formatter={(value: unknown, name: unknown) => [`${Number(value).toFixed(0)} mg/dL`, name === 'predicted' ? 'Predicted' : 'Actual']}
          labelFormatter={(label) => `T+${label} min`}
        />
        <ReferenceLine y={70} stroke="rgba(239,68,68,0.4)" strokeDasharray="3 3" />
        <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="3 3" />
        <Line type="monotone" dataKey="predicted" stroke="var(--accent-cyan)" strokeWidth={1.5} dot={false} isAnimationActive={false} name="predicted" />
        <Line type="monotone" dataKey="actual" stroke="rgba(255,255,255,0.7)" strokeWidth={1.5} strokeDasharray="4 3" dot={false} isAnimationActive={false} name="actual" connectNulls={false} />
      </ComposedChart>
    </ResponsiveContainer>
  );
};

function App() {
  const [theme, setTheme] = useState('dark');
  const [formData, setFormData] = useState({
    name: '',
    weight: PROFILE_WEIGHT_KG,
    carbs_g: 0.0,
    sugar_g: 0.0,
    fat_g: 0.0,
    protein_g: 0.0,
    fiber_g: 0.0,
    glycemic_index: 0,
    infusion_site: 'Abdomen',
    model_type: 'stubbington',
    delivery_mode: 'extended_wave' as 'extended_wave' | 'split_bolus',
    enable_lstm: true,
    simulate_only: false,
    manual_bolus: 0.0
  });

  const [results, setResults] = useState<ResultsData | null>(null);
  // Wall-clock ms anchor for the start of the latest optimize run's bg_curve /
  // ode_baseline_mgdl horizon (5-minute steps from this anchor).
  const [resultsStartMs, setResultsStartMs] = useState<number | null>(null);
  const [chartData, setChartData] = useState<OptimizeChartPoint[]>([]);
  const [isLoading, setIsLoading] = useState(false);
  const [activeTab, setActiveTab] = useState<'dashboard' | 'optimize' | 'foods' | 'history' | 'trends' | 'leaderboard' | 'physiology' | 'casestudies' | 'ablation' | 'report' | 'residuals' | 'counterfactual'>('dashboard');
  const [historySubTab, setHistorySubTab] = useState<'events' | 'logbook'>('events');
  const [researchMenuOpen, setResearchMenuOpen] = useState(false);
  const researchMenuRef = useRef<HTMLDivElement>(null);
  const [logbookEntries, setLogbookEntries] = useState<LogbookEntry[]>([]);
  const [expandedLogbookIds, setExpandedLogbookIds] = useState<Record<number, boolean>>({});
  const [logbookSaving, setLogbookSaving] = useState(false);
  const [logbookEditId, setLogbookEditId] = useState<number | null>(null);
  const [logbookEditData, setLogbookEditData] = useState({ actual_dose: '', user_notes: '', outcome_notes: '', user_action: '' });
  const [logType, setLogType] = useState<'meal' | 'insulin' | 'medication' | 'site_change' | 'sensor_change'>('meal');
  // Mobile Log-tab ergonomics (responsive subtask 3): below 640px the weight
  // input collapses behind a compact chip (defaulting to the profile weight)
  // and the submit actions move above the meal history. Matches the 639px
  // breakpoint convention used across the app.
  const isMobileViewport = useMediaQuery('(max-width: 639px)');
  const [weightEditorOpen, setWeightEditorOpen] = useState(false);
  const [logFormData, setLogFormData] = useState({
    name: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0,
    units: 0, type: 'rapid', duration_min: 0, location: 'Abdomen', notes: '', timestamp: '',
    previous_site_failed: false, failure_lookback_hours: 8
  });
  const [notification, setNotification] = useState<{ message: string, type: 'success' | 'error' } | null>(null);

  // History State
  const [historyData, setHistoryData] = useState<HistoricalData | null>(null);
  const [historyHours, setHistoryHours] = useState<number>(24);
  const [isHistoryLoading, setIsHistoryLoading] = useState(false);
  const [dataVersion, setDataVersion] = useState(0);
  const [editingEvent, setEditingEvent] = useState<EditableEvent | null>(null);
  const [deletingEvent, setDeletingEvent] = useState<EditableEvent | null>(null);
  // Off-by-default observational heart-rate overlay toggle for the live
  // History board.
  const [showHistoryHeartRate, setShowHistoryHeartRate] = useState(false);

  // Food Library State
  const [foods, setFoods] = useState<FoodItem[]>([]);
  const [, setMealComponents] = useState<MealComponent[]>([]);
  // Meal Builder editable rows: raw quantity-expression text + selected unit.
  // There is no stored last-good multiplier — resolution is derived below.
  const [mealBuilderRows, setMealBuilderRows] = useState<MealBuilderRow[]>([]);
  const [manualMacrosOpen, setManualMacrosOpen] = useState(true);
  const [modalContext, setModalContext] = useState<'log' | 'optimize'>('log');
  const [foodLibFromOptimize, setFoodLibFromOptimize] = useState(false);
  const [isFastAddModalOpen, setIsFastAddModalOpen] = useState(false);
  const [isSimulationSettingsOpen, setIsSimulationSettingsOpen] = useState(false);

  // The manual-macro panel auto-collapses when the first builder row is
  // added and reopens when the builder is cleared. Render-phase adjustment
  // on the previous row count: no effect, no cascading render.
  const [prevMealBuilderRowCount, setPrevMealBuilderRowCount] = useState(mealBuilderRows.length);
  if (prevMealBuilderRowCount !== mealBuilderRows.length) {
    setPrevMealBuilderRowCount(mealBuilderRows.length);
    setManualMacrosOpen(mealBuilderRows.length === 0);
  }

  // Derived, validated meal components. One invalid row (bad expression,
  // missing food, deleted portion) invalidates the whole collection — rows
  // are never silently dropped from a meal or submitted partially.
  const mealResolution = useMemo(
    () => resolveMealComponents(mealBuilderRows, foods),
    [mealBuilderRows, foods],
  );
  const mealBuilderValid = mealBuilderRows.length === 0 || mealResolution.valid;
  const resolvedMealComponents = mealResolution.components;
  const mealRowErrors = mealResolution.valid ? {} : mealResolution.errors;
  // Live meal totals recompute on every row edit, even with the manual
  // macro panel collapsed. Full precision is kept; display rounds only.
  const mealTotals = useMemo(
    () => scaleMealComponents(resolvedMealComponents, foods),
    [resolvedMealComponents, foods],
  );

  const addMealBuilderRow = useCallback((foodId: number) => {
    setMealBuilderRows((prev) => [...prev, createMealBuilderRow(foodId)]);
  }, []);

  const updateMealBuilderRowQuantity = useCallback((rowId: string, quantity: string) => {
    setMealBuilderRows((prev) => prev.map((r) => (r.id === rowId ? { ...r, quantity } : r)));
  }, []);

  const removeMealBuilderRow = useCallback((rowId: string) => {
    setMealBuilderRows((prev) => prev.filter((r) => r.id !== rowId));
  }, []);

  // Unit switching preserves the physical amount: 1 serving → 90 g → 6 rolls
  // keeps macros unchanged. Invalid expressions keep their text and the row
  // stays invalid until fixed — no value is invented.
  const handleMealUnitChange = useCallback((rowId: string, unit: string) => {
    setMealBuilderRows((prev) =>
      prev.map((r) => {
        if (r.id !== rowId) return r;
        if (unit === r.unit) return r;
        const food = foods.find((f) => f.id === r.foodId);
        if (!food) return { ...r, unit };
        const converted = convertQuantityForUnitSwitch(food, r.quantity, r.unit, unit);
        return { ...r, unit, quantity: converted ? converted.quantity : r.quantity };
      }),
    );
  }, [foods]);

  // Any meal-row edit/add/remove conservatively invalidates currently
  // displayed optimization results so a stale plan is never executed against
  // a new meal. UI-state only; algorithms and server caches are untouched.
  const mealRowsInitialized = useRef(false);
  useEffect(() => {
    if (!mealRowsInitialized.current) {
      mealRowsInitialized.current = true;
      return;
    }
    setResults((prev) => (prev ? null : prev));
  }, [mealBuilderRows]);

  const parsedSchedule = useMemo(() => {
    if (!results) return null;
    const sched = results.dose_schedule;
    const mealStart = sched?.meal_start_min ?? 0;
    const boluses = sched?.boluses || [];
    const waves = sched?.extended_waves || [];
    const isSplit = results.delivery_mode === 'split_bolus' && waves.length === 0;

    let immediateU = 0;
    let preBolusMin = 0; // + = pre-bolus before meal, - = post-bolus delay
    let delayedU = 0;
    let delayMin = 0;
    let extendedU = 0;
    let extendedDurMin = 0;
    let extendedStartMin = 0;
    let followUpU = 0;
    let followUpMin = 0;

    if (sched && (boluses.length > 0 || waves.length > 0)) {
      if (isSplit) {
        boluses.forEach((b, idx) => {
          if (b.units <= 0) return;
          if (idx === 0 && b.at_min <= 45) {
            immediateU += b.units;
            preBolusMin = -b.at_min;
          } else {
            delayedU += b.units;
            delayMin = b.at_min + mealStart;
          }
        });
      } else {
        boluses.forEach((b) => {
          if (b.units <= 0) return;
          if (b.at_min <= 45) {
            immediateU += b.units;
            preBolusMin = -b.at_min;
          } else {
            followUpU += b.units;
            followUpMin = b.at_min;
          }
        });
        waves.forEach((w) => {
          if (w.total_units <= 0 || w.duration_min <= 0) return;
          extendedU += w.total_units;
          extendedDurMin = w.duration_min;
          extendedStartMin = Math.max(0, w.start_min + mealStart);
        });
      }
    } else if (results.bolus_plan) {
      immediateU = results.bolus_plan.ImmediateUnits;
      delayedU = results.bolus_plan.DelayedUnits;
      delayMin = results.bolus_plan.DelayMin;
      preBolusMin = results.bolus_plan.PreBolusMin;
    }

    const totalU = Math.round((immediateU + extendedU + followUpU + delayedU) * 10) / 10;
    const snap5 = (v: number) => Math.round(v / 5) * 5;
    const chartBoluses = boluses
      .filter((b) => b.units > 0)
      .map((b, idx) => ({
        x: snap5(Math.max(0, b.at_min + mealStart)),
        units: b.units,
        label: b.at_min <= 45 ? `Imm ${b.units.toFixed(1)}U` : isSplit && idx > 0 ? `Del ${b.units.toFixed(1)}U` : `FU ${b.units.toFixed(1)}U`,
        color: b.at_min <= 45 ? '#14b8a6' : '#0ea5e9',
      }));
    const chartWaves = waves
      .filter((w) => w.total_units > 0 && w.duration_min > 0)
      .map((w) => {
        const startSim = snap5(Math.max(0, w.start_min + mealStart));
        const endSim = snap5(Math.min(600, startSim + w.duration_min));
        return {
          x1: startSim,
          x2: Math.max(startSim + 5, endSim),
          units: w.total_units,
          durationMin: w.duration_min,
          startOffsetMin: Math.max(0, w.start_min + mealStart),
          label: `Ext ${w.total_units.toFixed(1)}U / ${w.duration_min}m`,
        };
      });

    return {
      isSplit,
      immediateU,
      preBolusMin,
      delayedU,
      delayMin,
      extendedU,
      extendedDurMin,
      extendedStartMin,
      followUpU,
      followUpMin,
      totalU,
      chartBoluses,
      chartWaves,
    };
  }, [results]);

  const [executeOverride, setExecuteOverride] = useState({
    immediate: 0,
    delayed: 0,
    delayMin: 0,
    preBolusMin: 0,
    extendedUnits: 0,
    extendedDurationMin: 0,
    extendedStartMin: 0,
    followUpUnits: 0,
    followUpMin: 0
  });

  // Reset the execute override to the latest plan whenever a new optimize
  // run arrives. This is a render-phase adjustment guarded by the previous
  // results identity: React discards the in-progress render and re-renders
  // immediately, so no effect (and no cascading effect render) is needed.
  const [prevResults, setPrevResults] = useState(results);
  if (prevResults !== results) {
    setPrevResults(results);
    if (results && parsedSchedule) {
      setExecuteOverride({
        immediate: parsedSchedule.immediateU,
        delayed: parsedSchedule.delayedU,
        delayMin: parsedSchedule.delayMin,
        preBolusMin: parsedSchedule.preBolusMin,
        extendedUnits: parsedSchedule.extendedU,
        extendedDurationMin: parsedSchedule.extendedDurMin,
        extendedStartMin: parsedSchedule.extendedStartMin,
        followUpUnits: parsedSchedule.followUpU,
        followUpMin: parsedSchedule.followUpMin
      });
    } else if (results && results.bolus_plan) {
      setExecuteOverride({
        immediate: results.bolus_plan.ImmediateUnits,
        delayed: results.bolus_plan.DelayedUnits,
        delayMin: results.bolus_plan.DelayMin,
        preBolusMin: results.bolus_plan.PreBolusMin,
        extendedUnits: 0,
        extendedDurationMin: 0,
        extendedStartMin: 0,
        followUpUnits: 0,
        followUpMin: 0
      });
    }
  }
  const [fastAddSearchQuery, setFastAddSearchQuery] = useState('');

  // Leaderboard State
  const [leaderboardData, setLeaderboardData] = useState<LeaderboardScore[] | null>(null);
  const [leaderboardActuals, setLeaderboardActuals] = useState<(number | null)[]>([]);
  const [selectedLeaderboardModel, setSelectedLeaderboardModel] = useState<string | null>(null);
  const [isLeaderboardLoading, setIsLeaderboardLoading] = useState(false);
  const [evalHours, setEvalHours] = useState(6);
  const [leaderboardSortBy, setLeaderboardSortBy] = useState<'blended' | 'rmse' | 'correlation'>('blended');

  // Physiology State
  const [physiologyData, setPhysiologyData] = useState<PhysiologyResponse | null>(null);
  const [isPhysiologyLoading, setIsPhysiologyLoading] = useState(false);

  // Sync Health Notification State
  const SYNC_ALERT_DISMISS_STORAGE_KEY = 'betadaemon.syncAlert.dismissedKey';
  const [syncStatus, setSyncStatus] = useState<SyncStatusResponse | null>(null);
  const [showSyncPopover, setShowSyncPopover] = useState(false);
  const [dismissedAlertKey, setDismissedAlertKey] = useState<string>(() => {
    try {
      return localStorage.getItem(SYNC_ALERT_DISMISS_STORAGE_KEY) || '';
    } catch {
      return '';
    }
  });
  const isDocumentVisible = useDocumentVisible();
  const lastSyncFetchRef = useRef(0);

  const loadSyncStatus = useCallback(async (signal?: AbortSignal) => {
    try {
      const s = await fetchSyncStatus(signal);
      if (!signal?.aborted) {
        setSyncStatus(s);
        lastSyncFetchRef.current = Date.now();
      }
    } catch {
      // Ignore transient network errors when backend is restarting or request aborted
    }
  }, []);

  useEffect(() => {
    if (!isDocumentVisible) return;
    const controller = new AbortController();
    let inFlight = false;
    const runSyncPoll = async () => {
      if (inFlight || controller.signal.aborted) return;
      inFlight = true;
      try {
        await loadSyncStatus(controller.signal);
      } finally {
        inFlight = false;
      }
    };

    if (lastSyncFetchRef.current === 0 || Date.now() - lastSyncFetchRef.current >= 60000) {
      runSyncPoll();
    }
    const timer = setInterval(runSyncPoll, 60000);
    return () => {
      clearInterval(timer);
      controller.abort();
    };
  }, [isDocumentVisible, loadSyncStatus]);
  const [isCalibrating, setIsCalibrating] = useState(false);
  const [calibrationStatus, setCalibrationStatus] = useState<string | null>(null);

  // Clinical Settings State (ICR, CF, Target BG)
  const [clinicalSettings, setClinicalSettings] = useState<ClinicalSettings>(DEFAULT_CLINICAL_SETTINGS);
  const [clinicalDraft, setClinicalDraft] = useState<ClinicalSettingsDraft>(() =>
    clinicalSettingsToDraft(DEFAULT_CLINICAL_SETTINGS),
  );
  const [isSavingClinicalSettings, setIsSavingClinicalSettings] = useState(false);
  const [clinicalSaveError, setClinicalSaveError] = useState<string | null>(null);
  const [clinicalSavedNotice, setClinicalSavedNotice] = useState(false);

  // Meals State
  const [mealsList, setMealsList] = useState<HistoricalMealEvent[]>([]);

  // Playback State
  const [isPlaying, setIsPlaying] = useState(false);
  const [playbackSpeed, setPlaybackSpeed] = useState(1);
  const [currentTimeIndex, setCurrentTimeIndex] = useState(0);
  const [layoutView, setLayoutView] = useState<'split' | 'graph' | 'flow'>('split');
  const [diagramMode, setDiagramMode] = useState<'anatomical' | 'technical'>('anatomical');

  const notificationTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const showNotification = useCallback((message: string, type: 'success' | 'error' = 'success') => {
    if (notificationTimerRef.current !== null) {
      clearTimeout(notificationTimerRef.current);
    }
    setNotification({ message, type });
    notificationTimerRef.current = setTimeout(() => {
      notificationTimerRef.current = null;
      setNotification(null);
    }, 4000);
  }, []);

  useEffect(() => {
    return () => {
      if (notificationTimerRef.current !== null) {
        clearTimeout(notificationTimerRef.current);
      }
    };
  }, []);

  // Latest-value refs keep loadLeaderboard's identity stable across
  // evalHours / leaderboardSortBy changes, so the tab-activation effect does
  // not refetch until the user clicks Refresh Rankings (the window selector
  // only takes effect on the next explicit refresh).
  const leaderboardQueryRef = useRef({ evalHours, leaderboardSortBy });
  useEffect(() => {
    leaderboardQueryRef.current = { evalHours, leaderboardSortBy };
  }, [evalHours, leaderboardSortBy]);

  const loadLeaderboard = useCallback(async () => {
    const { evalHours: hours, leaderboardSortBy: sortBy } = leaderboardQueryRef.current;
    setIsLeaderboardLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/leaderboard?hours=${hours}`);
      if (!response.ok) throw new Error('Failed to load leaderboard data');
      const data: LeaderboardApiResponse = await response.json();
      const rawScores = data.scores || [];
      const sorted = [...rawScores].sort((a, b) => {
        if (sortBy === 'blended') return b.blended_score - a.blended_score; // higher is better
        if (sortBy === 'correlation') return b.correlation - a.correlation; // higher is better
        return a.rmse - b.rmse; // lower is better
      });
      setLeaderboardActuals(data.actualBGs || []);
      setLeaderboardData(sorted);
      if (sorted.length > 0) setSelectedLeaderboardModel(sorted[0].name);
    } catch (err: unknown) {
      showNotification(errorMessage(err, 'Failed to load leaderboard data'), 'error');
    } finally {
      setIsLeaderboardLoading(false);
    }
  }, [showNotification]);

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
  }, [theme]);

  const toggleTheme = () => setTheme(theme === 'dark' ? 'light' : 'dark');

  const isFlowVisible = isDocumentVisible && activeTab === 'optimize' && (layoutView === 'split' || layoutView === 'flow');
  const currentTimeIndexRef = useRef(currentTimeIndex);
  useEffect(() => {
    currentTimeIndexRef.current = currentTimeIndex;
  }, [currentTimeIndex]);

  useEffect(() => {
    const stateCount = results?.states?.length ?? 0;
    if (!isPlaying || !isFlowVisible || stateCount === 0) return;

    const interval = setInterval(() => {
      const next = currentTimeIndexRef.current + 1;
      if (next >= stateCount - 1) {
        const lastIdx = stateCount - 1;
        currentTimeIndexRef.current = lastIdx;
        setCurrentTimeIndex(lastIdx);
        setIsPlaying(false);
        return;
      }
      currentTimeIndexRef.current = next;
      setCurrentTimeIndex(next);
    }, 200 / playbackSpeed);

    return () => clearInterval(interval);
  }, [isPlaying, isFlowVisible, playbackSpeed, results]);

  const fetchForecastBand = async () => {
    try {
      const res = await fetch(`${API_BASE}/api/predictions/past`);
      if (res.ok) {
        const data = await res.json();
        return data.forecast_band || [];
      }
    } catch (e) {
      console.error(e);
    }
    return [];
  };

  const loadHistoricalRecords = useCallback(async (hours: number) => {
    setIsHistoryLoading(true);
    try {
      const res = await fetch(`${API_BASE}/api/history?hours=${hours}`);
      if (res.ok) {
        const data = await res.json();
        setHistoryData(data);
      }
    } catch (e) {
      console.error(e);
      showNotification('Failed to load historical data', 'error');
    } finally {
      setIsHistoryLoading(false);
    }
  }, [showNotification]);

  const [upcomingSchedule, setUpcomingSchedule] = useState<{
    carbs_g: number;
    next_meal_in_min?: number;
    bolus_u: number;
    next_bolus_in_min?: number;
  } | null>(null);

  const loadUpcomingSchedule = useCallback(async () => {
    try {
      const s = await fetchCurrentState();
      if (s && ((s.upcoming_carbs_g ?? 0) > 0 || (s.upcoming_bolus_u ?? 0) > 0)) {
        setUpcomingSchedule({
          carbs_g: s.upcoming_carbs_g ?? 0,
          next_meal_in_min: s.next_meal_in_min,
          bolus_u: s.upcoming_bolus_u ?? 0,
          next_bolus_in_min: s.next_bolus_in_min,
        });
      } else {
        setUpcomingSchedule(null);
      }
    } catch {
      // Ignore transient errors
    }
  }, []);

  // Declared before handleEventsMutated and the tab-activation effect so the
  // React Compiler sees it defined before first use.
  const fetchMeals = useCallback(async () => {
    try {
      const res = await fetch(`${API_BASE}/api/meals`);
      if (res.ok) {
        const data = await res.json();
        setMealsList(data || []);
      }
    } catch (e) {
      console.error(e);
    }
  }, []);

  const handleEventsMutated = async () => {
    setDataVersion((v) => v + 1);
    await Promise.all([
      loadHistoricalRecords(historyHours),
      fetchMeals(),
      loadSyncStatus(),
      loadUpcomingSchedule(),
    ]);
  };

  // Clear Meal Builder macros & stale pre-execute results after Execute & Log so
  // clicking Optimize immediately afterward never double-counts the newly logged meal.
  const handlePlanExecuted = async () => {
    setMealBuilderRows([]);
    setFormData((prev) => ({
      ...prev,
      name: '',
      carbs_g: 0,
      fat_g: 0,
      protein_g: 0,
      sugar_g: 0,
      fiber_g: 0,
    }));
    setResults(null);
    setResultsStartMs(null);
    setChartData([]);
    await handleEventsMutated();
  };

  const loadFoods = useCallback(async () => {
    try {
      const res = await fetch(`${API_BASE}/api/foods`);
      if (res.ok) {
        const data = await res.json();
        setFoods(data || []);
      }
    } catch (e) {
      console.error("Failed to load foods:", e);
    }
  }, []);

  const loadLogbookEntries = useCallback(async () => {
    try {
      const r = await fetch(`${API_BASE}/api/logbook`);
      if (r.ok) {
        const data = await r.json();
        setLogbookEntries(data || []);
      }
    } catch {
      // ignore transient errors
    }
  }, []);

  useEffect(() => {
    if (!researchMenuOpen) return;
    const handleOutsideClick = (e: MouseEvent) => {
      if (researchMenuRef.current && !researchMenuRef.current.contains(e.target as Node)) {
        setResearchMenuOpen(false);
      }
    };
    const handleEscape = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setResearchMenuOpen(false);
    };
    document.addEventListener('mousedown', handleOutsideClick);
    document.addEventListener('keydown', handleEscape);
    return () => {
      document.removeEventListener('mousedown', handleOutsideClick);
      document.removeEventListener('keydown', handleEscape);
    };
  }, [researchMenuOpen]);

  const handleSaveClinicalSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    const validation = validateClinicalSettingsDraft(clinicalDraft);
    if (!validation.valid) {
      setClinicalSaveError(validation.error);
      setClinicalSavedNotice(false);
      return;
    }

    setIsSavingClinicalSettings(true);
    setClinicalSaveError(null);
    setClinicalSavedNotice(false);
    try {
      const saved = await saveClinicalSettingsApi(validation.value);
      setClinicalSettings(saved);
      setClinicalDraft(clinicalSettingsToDraft(saved));
      setClinicalSavedNotice(true);
      showNotification('Clinical parameters saved.', 'success');
    } catch (err: unknown) {
      const msg = errorMessage(err, 'Failed to save clinical parameters');
      setClinicalSaveError(msg);
      showNotification(msg, 'error');
    } finally {
      setIsSavingClinicalSettings(false);
    }
  };

  const handleResetClinicalSettings = () => {
    setClinicalDraft(clinicalSettingsToDraft(clinicalSettings));
    setClinicalSaveError(null);
    setClinicalSavedNotice(false);
  };

  useEffect(() => {
    if (activeTab !== 'physiology') return;
    const controller = new AbortController();
    const load = async () => {
      try {
        const data = await fetchClinicalSettings(controller.signal);
        setClinicalSettings(data);
        setClinicalDraft(clinicalSettingsToDraft(data));
        setClinicalSaveError(null);
        setClinicalSavedNotice(false);
      } catch (err: unknown) {
        if (isAbortError(err)) return;
        setClinicalSaveError(errorMessage(err, 'Failed to load clinical parameters'));
      }
    };
    void load();
    return () => controller.abort();
  }, [activeTab]);

  useEffect(() => {
    const run = async () => {
      if (activeTab === 'history') {
        if (historySubTab === 'events') {
          await loadHistoricalRecords(historyHours);
        } else {
          await loadLogbookEntries();
        }
      } else if (activeTab === 'leaderboard') {
        await loadLeaderboard();
      } else if (activeTab === 'optimize') {
        await Promise.all([fetchMeals(), loadUpcomingSchedule()]);
      } else if (activeTab === 'foods') {
        await loadFoods();
      }
    };
    void run();
  }, [activeTab, historyHours, historySubTab, loadHistoricalRecords, loadLogbookEntries, loadLeaderboard, fetchMeals, loadUpcomingSchedule, loadFoods]);

  const preparedHistoryData = React.useMemo(() => {
    if (!historyData) return [];

    // Every series (glucose, meals, insulin, steps, HR, forecast, exclusions)
    // shares ONE numeric coordinate field: epochMs (UTC epoch milliseconds),
    // snapped to a common 5-minute grid. Glucose (~5m cadence), HR buckets
    // (5m) and forecast buckets (5m) therefore land in the SAME buckets, so
    // glucose/model/event rows merge INTO existing HR buckets instead of
    // interleaving between them — interleaved rows carry heart_rate_bpm:
    // null, which (with connectNulls={false}) shattered the HR line into
    // invisible isolated dots wherever glucose data existed. The merge is
    // order-independent: each series writes into the shared bucket map and
    // never overwrites heart_rate_bpm. Rows are sorted ascending by epochMs
    // before rendering.
    const bucketMs = 5 * 60 * 1000;
    const snap = (ms: number) => Math.round(ms / bucketMs) * bucketMs;
    const clockLabel = (ms: number) => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    const dataMap = new Map<number, HistoryBoardRow>();
    const bucketAt = (ms: number): HistoryBoardRow => {
      const key = snap(ms);
      let entry = dataMap.get(key);
      if (!entry) {
        entry = { epochMs: key, time: clockLabel(key) };
        dataMap.set(key, entry);
      }
      return entry;
    };

    historyData.bg_readings?.forEach(bg => {
      bucketAt(new Date(bg.timestamp).getTime()).bg = bg.value;
    });

    historyData.meals?.forEach(m => {
      const entry = bucketAt(new Date(m.timestamp).getTime());
      entry.carbs = (entry.carbs || 0) + m.carbs_g;
    });

    historyData.insulin?.forEach(i => {
      const entry = bucketAt(new Date(i.timestamp).getTime());
      entry.insulin = (entry.insulin || 0) + i.units;
    });

    // Merge activity (step counts) + observational heart rate. Steps sum
    // across same-bucket entries; bpm is an instantaneous measurement and is
    // NEVER summed (the latest sample in a bucket wins). Null/absent samples
    // stay gaps — the HR Line renders with connectNulls={false}, never 0.
    historyData.activity?.forEach((a) => {
      const entry = bucketAt(new Date(a.timestamp).getTime());
      entry.steps = (entry.steps || 0) + a.steps;
      if (typeof a.heart_rate_bpm === 'number' && Number.isFinite(a.heart_rate_bpm)) {
        entry.heart_rate_bpm = a.heart_rate_bpm;
      }
    });

    if (historyData.start_time && historyData.forecast_band) {
      const startMs = snap(new Date(historyData.start_time).getTime());
      historyData.forecast_band.forEach((fb, idx) => {
        if (fb.mean > 0) {
          const entry = bucketAt(startMs + idx * 5 * 60000);
          entry.pred_mean = fb.mean;
          entry.pred_min = fb.min > 0 ? fb.min : fb.mean;
          entry.pred_max = fb.max > 0 ? fb.max : fb.mean;
        }
      });
    }

    const sorted = Array.from(dataMap.values()).sort((a, b) => a.epochMs - b.epochMs);
    return sorted;
  }, [historyData]);

  const hasHistoryHeartRate = React.useMemo(
    () => preparedHistoryData.some((d) => typeof d.heart_rate_bpm === 'number'),
    [preparedHistoryData]
  );

  const historyExclusionOverlays = React.useMemo(() => {
    const wins = historyData?.exclusion_windows || [];
    if (wins.length === 0 || preparedHistoryData.length === 0) return [];
    const firstMs = preparedHistoryData[0].epochMs;
    const lastMs = preparedHistoryData[preparedHistoryData.length - 1].epochMs;
    return wins
      .map((w) => {
        const startMs = new Date(w.start_ts).getTime();
        const endMs = new Date(w.end_ts).getTime();
        if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) return null;
        if (endMs < firstMs || startMs > lastMs) return null;
        // Numeric epoch endpoints: the history x-axis is numeric time, so
        // exclusion windows align by instant instead of category label.
        return { ...w, x1: Math.max(startMs, firstMs), x2: Math.min(endMs, lastMs) };
      })
      .filter((x): x is NonNullable<typeof x> => x !== null);
  }, [historyData, preparedHistoryData]);

  const handleInputChange = (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => {
    const { name, value, type } = e.target;
    if (type === 'checkbox') {
      const checked = (e.target as HTMLInputElement).checked;
      setFormData({ ...formData, [name]: checked });
    } else {
      setFormData({ ...formData, [name]: (name === 'infusion_site' || name === 'model_type' || name === 'name') ? value : parseFloat(value) || 0 });
    }
  };

  useEffect(() => {
    const run = async () => {
      await loadFoods();
    };
    void run();
  }, [loadFoods]);

  const handleLogInputChange = (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => {
    const { name, value, type } = e.target;
    if (type === 'checkbox') {
      const checked = (e.target as HTMLInputElement).checked;
      setLogFormData({ ...logFormData, [name]: checked });
    } else if (name === 'type' || name === 'name' || name === 'location' || name === 'notes' || name === 'timestamp') {
      setLogFormData({ ...logFormData, [name]: value });
    } else {
      setLogFormData({ ...logFormData, [name]: parseFloat(value) || 0 });
    }
  };

  const handleLogSubmit = async (e: { preventDefault: () => void }) => {
    e.preventDefault();
    try {
      let endpoint: string;
      let body: Record<string, unknown>;
      if (logType === 'medication') {
        endpoint = '/api/log/medication';
        body = { medication: 'adderall_xr', dose_mg: 20.0 };
      } else if (logType === 'meal') {
        endpoint = '/api/log/meal';
        let finalCarbs = formData.carbs_g;
        let finalFat = formData.fat_g;
        let finalProtein = formData.protein_g;
        let finalSugar = formData.sugar_g;
        let finalFiber = formData.fiber_g;
        let finalGI = 0;
        let finalName = String(formData.name ?? '').trim();
        let foodLinks: { food_id: number; servings: number }[] | undefined;
        let foodIds: number[] | undefined;

        if (mealBuilderRows.length > 0) {
          // Invalid rows never log: re-check validity before sending anything.
          if (!mealResolution.valid) {
            showNotification('Fix the highlighted meal quantities before logging', 'error');
            return;
          }
          finalCarbs = mealTotals.carbs_g;
          finalFat = mealTotals.fat_g;
          finalProtein = mealTotals.protein_g;
          finalSugar = mealTotals.sugar_g;
          finalFiber = mealTotals.fiber_g;
          finalGI = mealTotals.effectiveGI;
          // Base-serving multipliers, unrounded — never grams/counts and never
          // the rounded hint. Scaled macros are submitted alongside them.
          foodLinks = resolvedMealComponents.map(mc => ({ food_id: mc.foodId, servings: mc.servings }));
          foodIds = resolvedMealComponents.map(mc => mc.foodId);
          if (!finalName) {
            const names = resolvedMealComponents
              .map(mc => {
                const f = foods.find(x => x.id === mc.foodId);
                if (!f) return '';
                return mc.displayQuantity ? `${f.name} (${mc.displayQuantity})` : `${mc.servings}x ${f.name}`;
              })
              .filter(Boolean);
            if (names.length > 0) {
              finalName = names.join(' + ');
            }
          }
        }
        body = {
          name: finalName || 'Unnamed Meal',
          carbs_g: finalCarbs,
          fat_g: finalFat,
          protein_g: finalProtein,
          sugar_g: finalSugar,
          fiber_g: finalFiber,
          glycemic_index: finalGI,
          ...(foodLinks ? { food_links: foodLinks, food_ids: foodIds } : {}),
        };
      } else if (logType === 'site_change') {
        endpoint = '/api/log/site_change';
        body = {
          location: logFormData.location || 'Abdomen',
          notes: logFormData.notes || '',
          ...(logFormData.timestamp ? { timestamp: new Date(logFormData.timestamp).toISOString() } : {}),
          ...(logFormData.previous_site_failed
            ? {
                previous_site_failed: true,
                failure_lookback_hours: logFormData.failure_lookback_hours > 0 ? logFormData.failure_lookback_hours : 8,
              }
            : {}),
        };
      } else if (logType === 'sensor_change') {
        endpoint = '/api/log/sensor_change';
        body = {
          location: logFormData.location || 'Abdomen',
          notes: logFormData.notes || '',
          ...(logFormData.timestamp ? { timestamp: new Date(logFormData.timestamp).toISOString() } : {}),
        };
      } else {
        endpoint = '/api/log/insulin';
        body = { units: logFormData.units, type: logFormData.type, duration_min: logFormData.duration_min || 0 };
      }

      const res = await fetch(`${API_BASE}${endpoint}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
      });

      if (res.ok) {
        showNotification(`${logType === 'site_change' ? 'Site Change' : logType === 'sensor_change' ? 'Sensor Change' : logType.charAt(0).toUpperCase() + logType.slice(1)} committed to history`, 'success');
        if (logType !== 'meal') {
          setLogFormData({ name: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0, units: 0, type: 'rapid', duration_min: 0, location: 'Abdomen', notes: '', timestamp: '', previous_site_failed: false, failure_lookback_hours: 8 });
        } else {
          setFormData({ ...formData, name: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0 });
          setMealBuilderRows([]);
        }
        await handleEventsMutated();
        if (results) {
          handleSimulate(new Event('submit'));
        }
      } else {
        showNotification(`Failed to log ${logType}`, 'error');
      }
    } catch (e) {
      console.error(e);
      showNotification('Command connection lost', 'error');
    }
  };

  const mealToEditableEvent = (meal: HistoricalMealEvent): EditableEvent => ({
    kind: 'meal',
    id: meal.id,
    timestamp: meal.timestamp,
    name: meal.name || '',
    carbs_g: meal.carbs_g ?? 0,
    fat_g: meal.fat_g ?? 0,
    protein_g: meal.protein_g ?? 0,
    sugar_g: meal.sugar_g ?? 0,
    fiber_g: meal.fiber_g ?? 0,
    glycemic_index: meal.glycemic_index ?? 0,
  });

  const handleSimulate = async (e: { preventDefault: () => void }) => {
    e.preventDefault();
    setIsLoading(true);
    try {
      let finalCarbs = formData.carbs_g;
      let finalFat = formData.fat_g;
      let finalProtein = formData.protein_g;
      let finalSugar = formData.sugar_g;
      let finalFiber = formData.fiber_g;

      let finalGlycemicIndex = 0;

      if (mealBuilderRows.length > 0) {
        // Invalid rows never simulate: re-check validity before sending anything.
        if (!mealResolution.valid) {
          showNotification('Fix the highlighted meal quantities before simulating', 'error');
          setIsLoading(false);
          return;
        }
        finalCarbs = mealTotals.carbs_g;
        finalFat = mealTotals.fat_g;
        finalProtein = mealTotals.protein_g;
        finalSugar = mealTotals.sugar_g;
        finalFiber = mealTotals.fiber_g;
        finalGlycemicIndex = mealTotals.effectiveGI;
      }

      // Weight always resolves to a positive value: the mobile-collapsed field
      // (or a cleared input, which the shared handler coerces to 0) falls back
      // to the profile weight instead of sending a degenerate 0 kg to the solver.
      const simData = { ...formData, weight: resolveLogWeight(formData.weight), carbs_g: finalCarbs, fat_g: finalFat, protein_g: finalProtein, sugar_g: finalSugar, fiber_g: finalFiber, glycemic_index: finalGlycemicIndex };

      const response = await fetch(`${API_BASE}/api/optimize`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(simData)
      });

      if (!response.ok) throw new Error('Failed to fetch from API');

      const data: ResultsData = await response.json();
      setResults(data);
      setResultsStartMs(Date.now()); // Anchor the ODE baseline horizon to this run
      setCurrentTimeIndex(data.history.length); // Set to t=0
      setIsPlaying(false);

      const forecastBand = await fetchForecastBand();

      const historyData = (data.history || []).map((step, index) => {
        const bucket = (forecastBand && forecastBand.length > index && forecastBand[index].mean >= 0) ? forecastBand[index] : null;
        const validBG =
          step.has_bg === false || !step.bg_error || step.bg_error <= 0
            ? null
            : step.bg_error;
        return {
          time: (index - data.history.length) * 5,
          history_bg: validBG,
          pred_min: bucket ? bucket.min : undefined,
          pred_max: bucket ? bucket.max : undefined,
          pred_mean: bucket ? bucket.mean : undefined
        };
      });

      const tZeroBucket = (forecastBand && forecastBand.length > data.history.length && forecastBand[data.history.length].mean >= 0) ? forecastBand[data.history.length] : null;
      const tZero = {
        time: 0,
        history_bg: data.starting_state?.mode === 'cgm' && data.bg_curve[0] > 0 ? data.bg_curve[0] : null,
        predicted_bg: data.bg_curve[0] < 0 ? 0 : data.bg_curve[0],
        pred_min: tZeroBucket ? tZeroBucket.min : undefined,
        pred_max: tZeroBucket ? tZeroBucket.max : undefined,
        pred_mean: tZeroBucket ? tZeroBucket.mean : undefined
      };

      const predictedData = data.bg_curve.map((bg: number, index: number): OptimizeChartPoint | null => {
        if (index === 0) return null;
        const bucket = (forecastBand && forecastBand.length > data.history.length + index && forecastBand[data.history.length + index].mean >= 0) ? forecastBand[data.history.length + index] : null;
        return {
          time: index * 5,
          predicted_bg: bg < 0 ? 0 : bg,
          pred_min: bucket ? bucket.min : undefined,
          pred_max: bucket ? bucket.max : undefined,
          pred_mean: bucket ? bucket.mean : undefined
        };
      }).filter((p): p is OptimizeChartPoint => p !== null);

      setChartData(
        attachClinicalCurveToPoints(
          [...historyData, tZero, ...predictedData],
          data.clinical_counterfactual?.trajectory
        )
      );
    } catch (err) {
      console.error(err);
      showNotification('Solver execution failed', 'error');
    } finally {
      setIsLoading(false);
    }
  };

  const togglePlayback = () => {
    if (!isPlaying && results?.states?.length && currentTimeIndex >= results.states.length - 1) {
      currentTimeIndexRef.current = 0;
      setCurrentTimeIndex(0);
    }
    setIsPlaying(!isPlaying);
  };
  const currentState = results?.states?.[currentTimeIndex];

  // Re-sort the leaderboard whenever the sort selector changes. This is a
  // render-phase adjustment guarded by the previous selector value: React
  // discards the in-progress render and re-renders immediately, so no effect
  // (and no cascading effect render) is needed.
  const [prevLeaderboardSortBy, setPrevLeaderboardSortBy] = useState(leaderboardSortBy);
  if (prevLeaderboardSortBy !== leaderboardSortBy) {
    setPrevLeaderboardSortBy(leaderboardSortBy);
    if (leaderboardData) {
      const sorted = [...leaderboardData].sort((a, b) => {
        if (leaderboardSortBy === 'blended') return b.blended_score - a.blended_score;
        if (leaderboardSortBy === 'correlation') return b.correlation - a.correlation;
        return a.rmse - b.rmse;
      });
      setLeaderboardData(sorted);
      if (sorted.length > 0) setSelectedLeaderboardModel(sorted[0].name);
    }
  }

  const loadPhysiology = async () => {
    setIsPhysiologyLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/physiology`);
      if (!response.ok) throw new Error('Failed to load physiology data');
      const data = await response.json();
      setPhysiologyData(data);
    } catch (err: unknown) {
      showNotification(errorMessage(err, 'Failed to load physiology data'), 'error');
    } finally {
      setIsPhysiologyLoading(false);
    }
  };

  const handleCalibratePhysiology = async () => {
    setIsCalibrating(true);
    setCalibrationStatus(null);
    try {
      const res = await triggerPhysiologyCalibration();
      const champStr = Number(res.champion_rmse || 0).toFixed(1);
      const chalStr = Number(res.challenger_rmse || 0).toFixed(1);
      const statusMsg = res.promoted
        ? `Calibrated on ${res.window_label} (RMSE ${champStr} -> ${chalStr}): Discovered CF ~${Math.round(res.ratios?.discovered_cf || 0)} mg/dL/U, ICR ~1:${Math.round(res.ratios?.discovered_icr || 0)}g`
        : `Evaluated ${res.window_label} — Kept Champion (RMSE ${champStr} vs. Challenger ${chalStr}): CF ~${Math.round(res.ratios?.discovered_cf || 0)} mg/dL/U, ICR ~1:${Math.round(res.ratios?.discovered_icr || 0)}g`;
      setCalibrationStatus(statusMsg);
      await loadPhysiology();
    } catch (err: unknown) {
      showNotification(errorMessage(err, 'Calibration failed'), 'error');
    } finally {
      setIsCalibrating(false);
    }
  };

  const researchTabs = [
    { id: 'leaderboard' as const, label: 'Ranks', icon: <TrendingUp size={15} /> },
    { id: 'residuals' as const, label: 'Residuals & ML', icon: <Activity size={15} /> },
    { id: 'counterfactual' as const, label: 'Counterfactual', icon: <GitCompareArrows size={15} /> },
    { id: 'casestudies' as const, label: 'Case Studies', icon: <FlaskConical size={15} /> },
    { id: 'ablation' as const, label: 'Ablation', icon: <BarChart3 size={15} /> },
    { id: 'report' as const, label: 'Endo Report', icon: <FileText size={15} /> },
  ];
  const activeResearchItem = researchTabs.find(t => t.id === activeTab);
  const isResearchTab = Boolean(activeResearchItem);
  const hideSidebar =
    activeTab === 'dashboard' ||
    activeTab === 'foods' ||
    activeTab === 'physiology' ||
    activeTab === 'residuals' ||
    activeTab === 'counterfactual' ||
    activeTab === 'casestudies' ||
    activeTab === 'ablation' ||
    activeTab === 'report' ||
    activeTab === 'trends' ||
    (activeTab === 'history' && historySubTab === 'logbook');

  return (
    <div className="app-container">
      <header className="header">
        <div className="header-brand">
          <img src="/logo.svg" alt="BetaDaemon" className="header-logo" />
          <div>
            <h1>BetaDaemon</h1>
            <span className="header-subtitle">Command Center</span>
          </div>
        </div>
        <div className="header-actions">
          {syncStatus && (
            <button
              type="button"
              className="header-utility-btn"
              onClick={() => {
                setShowSyncPopover(prev => {
                  const opening = !prev;
                  if (opening && dismissedAlertKey) {
                    setDismissedAlertKey('');
                    try {
                      localStorage.removeItem(SYNC_ALERT_DISMISS_STORAGE_KEY);
                    } catch {
                      // ignore storage failure
                    }
                  }
                  return opening;
                });
              }}
              title="View telemetry sync status"
              style={{
                background:
                  syncStatus.overall_status === 'alert'
                    ? 'var(--status-crit-soft)'
                    : syncStatus.overall_status === 'degraded'
                      ? 'var(--status-warn-soft)'
                      : 'var(--status-ok-soft)',
                borderColor:
                  syncStatus.overall_status === 'alert'
                    ? 'var(--status-crit-border)'
                    : syncStatus.overall_status === 'degraded'
                      ? 'var(--status-warn-border)'
                      : 'var(--status-ok-border)',
                color:
                  syncStatus.overall_status === 'alert'
                    ? 'var(--status-crit-text)'
                    : syncStatus.overall_status === 'degraded'
                      ? 'var(--status-warn)'
                      : 'var(--status-ok)',
              }}
            >
              <span
                style={{
                  width: 7,
                  height: 7,
                  borderRadius: '50%',
                  background:
                    syncStatus.overall_status === 'alert'
                      ? 'var(--status-crit)'
                      : syncStatus.overall_status === 'degraded'
                        ? 'var(--status-warn)'
                        : 'var(--status-ok)',
                }}
              />
              {syncStatus.overall_status === 'alert'
                ? 'Sync Alert'
                : syncStatus.overall_status === 'degraded'
                  ? 'Sync Notice'
                  : 'Synced'}
            </button>
          )}
          <button
            type="button"
            className={`header-utility-btn ${activeTab === 'physiology' ? 'active' : ''}`}
            onClick={() => {
              setActiveTab('physiology');
              setResearchMenuOpen(false);
              loadPhysiology();
            }}
            title="Physiological & Clinical Profile"
          >
            <User size={14} />
            <span>Profile</span>
          </button>
          <button
            type="button"
            className="theme-toggle"
            onClick={toggleTheme}
            aria-label={`Switch to ${theme === 'dark' ? 'light' : 'dark'} mode`}
          >
            {theme === 'dark' ? <Sun size={16} /> : <Moon size={16} />}
          </button>

          {showSyncPopover && syncStatus && (
            <div
              className="glass-panel"
              style={{
                position: 'absolute',
                top: '115%',
                right: 0,
                width: 'min(340px, calc(100vw - 1.5rem))',
                padding: '1rem',
                zIndex: 1000,
                boxShadow: 'var(--shadow-elevated)',
              }}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.75rem' }}>
                <span style={{ fontWeight: 700, fontSize: '0.9rem' }}>Data Sync Health</span>
                <div style={{ display: 'flex', gap: '0.4rem' }}>
                  <button
                    onClick={() => loadSyncStatus()}
                    style={{ background: 'transparent', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', padding: '2px' }}
                    title="Refresh sync status"
                  >
                    <RefreshCw size={14} />
                  </button>
                  <button
                    onClick={() => setShowSyncPopover(false)}
                    style={{ background: 'transparent', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', padding: '2px' }}
                  >
                    <X size={14} />
                  </button>
                </div>
              </div>
              <div style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem', marginBottom: syncStatus.alerts.length ? '0.85rem' : 0 }}>
                {syncStatus.streams.map(st => {
                  const pres = presentSyncStream(st);
                  return (
                    <div key={st.id} style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.5rem', fontSize: '0.8rem', padding: '0.45rem 0.6rem', borderRadius: '8px', background: 'var(--bg-inset)', border: '1px solid var(--border-subtle)' }}>
                      <div style={{ minWidth: 0 }}>
                        <div style={{ fontWeight: 600 }}>{st.name}</div>
                        <div style={{ fontSize: '0.72rem', color: 'var(--text-muted)' }}>{pres.detail}</div>
                      </div>
                      <span
                        className="tabular-nums"
                        style={{
                          fontSize: '0.72rem',
                          fontWeight: 700,
                          textAlign: 'right',
                          color: syncToneColor(pres.tone),
                        }}
                      >
                        {pres.label}
                      </span>
                    </div>
                  );
                })}
              </div>
              {syncStatus.alerts.length > 0 && (
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.45rem', borderTop: '1px solid var(--border-subtle)', paddingTop: '0.65rem' }}>
                  {syncStatus.alerts.map(al => (
                    <div
                      key={al.code}
                      style={{
                        fontSize: '0.75rem',
                        padding: '0.5rem 0.6rem',
                        borderRadius: '8px',
                        background: al.severity === 'error' ? 'var(--status-crit-soft)' : 'var(--status-warn-soft)',
                        border: al.severity === 'error' ? '1px solid var(--status-crit-border)' : '1px solid var(--status-warn-border)',
                      }}
                    >
                      <div style={{ fontWeight: 700, color: al.severity === 'error' ? 'var(--status-crit-text)' : 'var(--status-warn)' }}>{al.title}</div>
                      <div style={{ color: 'var(--text-main)', marginTop: '2px', lineHeight: 1.35 }}>{al.message}</div>
                    </div>
                  ))}
                </div>
              )}
              {syncStatus.alerts.length === 0 && (
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', fontSize: '0.76rem', color: 'var(--status-ok)', marginTop: '0.6rem' }}>
                  <CheckCircle2 size={14} /> All telemetry streams look coherent
                </div>
              )}
            </div>
          )}
        </div>
      </header>

      <nav className="top-nav" aria-label="Primary navigation">
        <button type="button" className={`tab-btn ${activeTab === 'dashboard' ? 'active' : ''}`} onClick={() => { setActiveTab('dashboard'); setResearchMenuOpen(false); }}>
          <LayoutDashboard size={17} /> <span>Dashboard</span>
        </button>
        <button type="button" className={`tab-btn ${activeTab === 'optimize' ? 'active' : ''}`} onClick={() => { setActiveTab('optimize'); setFoodLibFromOptimize(false); setResearchMenuOpen(false); }}>
          <Zap size={17} /> <span className="nav-label-full">Log &amp; Optimize</span><span className="nav-label-short">Log</span>
        </button>
        <button type="button" className={`tab-btn ${activeTab === 'foods' ? 'active' : ''}`} onClick={() => { setActiveTab('foods'); setFoodLibFromOptimize(false); setResearchMenuOpen(false); }}>
          <UtensilsCrossed size={17} /> <span className="nav-label-full">Food Library</span><span className="nav-label-short">Foods</span>
        </button>
        <button type="button" className={`tab-btn ${activeTab === 'history' ? 'active' : ''}`} onClick={() => { setActiveTab('history'); setResearchMenuOpen(false); }}>
          <Clock size={17} /> <span>History</span>
        </button>
        <button type="button" className={`tab-btn ${activeTab === 'trends' ? 'active' : ''}`} onClick={() => { setActiveTab('trends'); setResearchMenuOpen(false); }}>
          <Layers size={17} /> <span>Trends</span>
        </button>

        <div className="nav-dropdown-wrap" ref={researchMenuRef}>
          <button
            type="button"
            className={`tab-btn nav-dropdown-trigger ${isResearchTab ? 'active' : ''}`}
            aria-expanded={researchMenuOpen}
            aria-haspopup="menu"
            onClick={() => setResearchMenuOpen(prev => !prev)}
          >
            <FlaskConical size={17} />
            <span className="nav-label-full">{activeResearchItem ? `Research · ${activeResearchItem.label}` : 'Research'}</span>
            <span className="nav-label-short">Lab</span>
            <ChevronDown size={14} />
          </button>
          {researchMenuOpen && (
            <div className="nav-dropdown-menu" role="menu">
              {researchTabs.map(item => (
                <button
                  key={item.id}
                  type="button"
                  role="menuitem"
                  className={`nav-dropdown-item ${activeTab === item.id ? 'active' : ''}`}
                  onClick={() => {
                    setActiveTab(item.id);
                    setResearchMenuOpen(false);
                  }}
                >
                  {item.icon}
                  <span>{item.label}</span>
                </button>
              ))}
            </div>
          )}
        </div>
      </nav>

      {(() => {
        if (!syncStatus || syncStatus.alerts.length === 0) return null;
        const primary = syncStatus.alerts.find(a => a.severity === 'error') || syncStatus.alerts[0];
        const alertKey = syncStatus.alerts.map(a => a.code).join(',');
        if (dismissedAlertKey === alertKey) return null;
        const isErr = primary.severity === 'error';
        return (
          <div
            className="no-print"
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: '0.75rem',
              padding: '0.5rem 0.85rem',
              borderRadius: '10px',
              fontSize: '0.8rem',
              flexShrink: 0,
              background: isErr ? 'var(--status-crit-soft)' : 'var(--status-warn-soft)',
              border: isErr ? '1px solid var(--status-crit-border)' : '1px solid var(--status-warn-border)',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', minWidth: 0 }}>
              <AlertTriangle size={15} style={{ color: isErr ? 'var(--status-crit)' : 'var(--status-warn)', flexShrink: 0 }} />
              <span>
                <strong style={{ color: isErr ? 'var(--status-crit-text)' : 'var(--status-warn)' }}>{primary.title}:</strong> {primary.message}
              </span>
            </div>
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', flexShrink: 0 }}>
              <button
                type="button"
                className="btn-ghost"
                onClick={() => setShowSyncPopover(true)}
                style={{ padding: '0.2rem 0.55rem', fontSize: '0.73rem' }}
              >
                Details
              </button>
              <button
                type="button"
                onClick={() => {
                  setDismissedAlertKey(alertKey);
                  try {
                    localStorage.setItem(SYNC_ALERT_DISMISS_STORAGE_KEY, alertKey);
                  } catch {
                    // ignore storage failure
                  }
                }}
                style={{ background: 'transparent', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', padding: '2px' }}
                title="Dismiss alert"
              >
                <X size={14} />
              </button>
            </div>
          </div>
        );
      })()}

      <div className={`grid ${hideSidebar ? 'no-sidebar' : ''}`}>
        <aside className={`glass-panel sidebar-panel ${hideSidebar ? 'hidden' : ''}`}>

          {activeTab === 'history' ? (
            <div className="controls-form">
              <p style={{ color: 'var(--text-muted)', fontSize: '0.86rem', lineHeight: 1.5 }}>
                Viewing the last {historyHours} hours of metabolic activity, including logged meals, boluses, and fingerstick checks.
              </p>
              <div className="input-group">
                <label>Time Window</label>
                <select value={historyHours} onChange={(e) => setHistoryHours(Number(e.target.value))}>
                  <option value={24}>24 Hours</option>
                  <option value={48}>48 Hours</option>
                  <option value={168}>7 Days</option>
                </select>
              </div>
              <button className="primary" onClick={() => loadHistoricalRecords(historyHours)} disabled={isHistoryLoading}>
                {isHistoryLoading ? 'Loading...' : 'Refresh History'}
              </button>
            </div>
          ) : activeTab === 'leaderboard' ? (
            <div className="controls-form">
              <p style={{ color: 'var(--text-muted)', fontSize: '0.86rem', lineHeight: 1.5 }}>
                Evaluates all physiological models against your actual continuous glucose monitor data.
              </p>

              <div className="input-group">
                <label>Evaluation Window</label>
                <select value={evalHours} onChange={(e) => setEvalHours(Number(e.target.value))}>
                  <option value={3}>3 Hours (Short-term)</option>
                  <option value={6}>6 Hours (Standard)</option>
                  <option value={12}>12 Hours (Overnight/Extended)</option>
                  <option value={24}>24 Hours (Full Day)</option>
                </select>
              </div>

              <p style={{ color: 'var(--text-muted)', fontSize: '0.84rem', lineHeight: 1.5 }}>
                Replays the past {evalHours} hours of meals and insulin to rank open-loop predictive accuracy.
              </p>
              <button className="primary" onClick={loadLeaderboard} disabled={isLeaderboardLoading}>
                {isLeaderboardLoading ? 'Evaluating...' : 'Refresh Rankings'}
              </button>
            </div>
          ) : activeTab === 'optimize' ? (
            <div className="controls-form optimize-sidebar-shell">
              <div className="optimize-subtabs">
                <button type="button" className={`tab-btn ${logType === 'meal' ? 'active' : ''}`} onClick={() => setLogType('meal')}>
                  <Coffee size={14} /> Meal
                </button>
                <button type="button" className={`tab-btn ${logType === 'insulin' ? 'active' : ''}`} onClick={() => setLogType('insulin')}>
                  <Syringe size={14} /> Insulin
                </button>
                <button type="button" className={`tab-btn med-tab ${logType === 'medication' ? 'active' : ''}`} onClick={() => setLogType('medication')}>
                  <Pill size={14} style={{ color: logType === 'medication' ? 'var(--status-med)' : undefined }} /> Med
                </button>
                <button type="button" className={`tab-btn ${logType === 'site_change' ? 'active' : ''}`} onClick={() => setLogType('site_change')}>
                  <Activity size={14} /> Site
                </button>
                <button type="button" className={`tab-btn ${logType === 'sensor_change' ? 'active' : ''}`} onClick={() => setLogType('sensor_change')}>
                  <Activity size={14} /> Sensor
                </button>
              </div>

              {logType === 'meal' ? (
                <form onSubmit={handleSimulate} className="optimize-meal-form">
                  <div className="optimize-form-scroll custom-scroll">
                    {upcomingSchedule && upcomingSchedule.carbs_g > 0 && (
                      <div
                        className="inset-panel tabular-nums"
                        style={{
                          padding: '0.55rem 0.7rem',
                          borderColor: 'var(--accent-primary-border)',
                          background: 'var(--accent-primary-soft)',
                          fontSize: '0.75rem',
                          color: 'var(--text-secondary)',
                          lineHeight: 1.4,
                        }}
                      >
                        <strong style={{ color: 'var(--accent-primary)' }}>
                          Scheduled meal pending (+{Math.round(upcomingSchedule.carbs_g)}g
                          {upcomingSchedule.next_meal_in_min ? ` in ${upcomingSchedule.next_meal_in_min}m` : ''})
                        </strong>{' '}
                        — already included in simulation; any macros added below stack on top.
                      </div>
                    )}
                    <div className="inset-panel">
                      <div style={{ fontSize: '0.68rem', fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.06em', color: 'var(--text-muted)', marginBottom: '0.45rem' }}>
                        Pump Delivery Mode
                      </div>
                      <div className="segmented-control" style={{ width: '100%' }}>
                        <button
                          type="button"
                          className={`segmented-btn ${formData.delivery_mode === 'extended_wave' ? 'active' : ''}`}
                          style={{ flex: 1, fontSize: '0.76rem', padding: '0.42rem 0.5rem' }}
                          onClick={() => setFormData({ ...formData, delivery_mode: 'extended_wave' })}
                        >
                          Extended Wave
                        </button>
                        <button
                          type="button"
                          className={`segmented-btn ${formData.delivery_mode === 'split_bolus' ? 'active' : ''}`}
                          style={{ flex: 1, fontSize: '0.76rem', padding: '0.42rem 0.5rem' }}
                          onClick={() => setFormData({ ...formData, delivery_mode: 'split_bolus' })}
                        >
                          Auto-Safe Split
                        </button>
                      </div>
                      <div style={{ fontSize: '0.72rem', color: 'var(--text-muted)', marginTop: '0.45rem', lineHeight: 1.35 }}>
                        {formData.delivery_mode === 'split_bolus'
                          ? 'Omnipod Automated Mode compatible — 2-part discrete split bolus (no extended waves).'
                          : 'Pump Manual Mode — Immediate + Extended Square Wave + optional Follow-Up bolus.'}
                      </div>
                    </div>

                    {isMobileViewport ? (
                      <div className="log-weight-collapse">
                        {weightEditorOpen ? (
                          <>
                            <div className="input-group" style={{ flex: 1, minWidth: 0 }}>
                              <label>Weight (kg)</label>
                              <input type="number" name="weight" value={formData.weight} onChange={handleInputChange} step="0.1" inputMode="decimal" />
                            </div>
                            <button type="button" className="btn-ghost log-weight-done" onClick={() => setWeightEditorOpen(false)}>
                              <ChevronDown size={14} /> Done
                            </button>
                          </>
                        ) : (
                          <button type="button" className="log-weight-chip" onClick={() => setWeightEditorOpen(true)}>
                            <Scale size={13} />
                            <span>Weight</span>
                            <span className="tabular-nums">{resolveLogWeight(formData.weight)} kg</span>
                          </button>
                        )}
                      </div>
                    ) : (
                      <div className="input-group">
                        <label>Weight (kg)</label>
                        <input type="number" name="weight" value={formData.weight} onChange={handleInputChange} step="0.1" />
                      </div>
                    )}

                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: '0.15rem' }}>
                      <h3 style={{ margin: 0, color: 'var(--text-main)', fontSize: '0.96rem', fontFamily: 'var(--font-title)' }}>Meal Builder</h3>
                      <div style={{ display: 'flex', gap: '0.35rem' }}>
                        <button type="button" className="btn-ghost" onClick={() => setIsSimulationSettingsOpen(true)} title="Simulation Settings">
                          <Settings size={14} />
                        </button>
                        <button type="button" className="btn-ghost" onClick={() => { setModalContext('optimize'); setFoodLibFromOptimize(true); setActiveTab('foods'); }}>
                          <Plus size={13} /> Food Library
                        </button>
                      </div>
                    </div>

                    <div className="input-group">
                      <label>Meal Name / Description</label>
                      <input type="text" name="name" value={formData.name || ''} onChange={handleInputChange} placeholder="e.g. Turkey Sandwich" />
                    </div>

                    <div className="inset-panel">
                      {mealBuilderRows.length > 0 ? (
                        mealBuilderRows.map(row => {
                          const f = foods.find(x => x.id === row.foodId);
                          return (
                            <div key={row.id} style={{ marginBottom: '0.45rem', minWidth: 0 }}>
                              {f ? (
                                <MealQuantityInput
                                  rowId={row.id}
                                  food={f}
                                  quantity={row.quantity}
                                  unit={row.unit}
                                  error={mealRowErrors[row.id] ?? null}
                                  onQuantityChange={updateMealBuilderRowQuantity}
                                  onUnitChange={handleMealUnitChange}
                                  onRemove={removeMealBuilderRow}
                                />
                              ) : (
                                <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
                                  <span style={{ flex: 1, color: 'var(--status-crit-text, #ef4444)', fontSize: '0.8rem' }}>
                                    This food is no longer available.
                                  </span>
                                  <button type="button" onClick={() => removeMealBuilderRow(row.id)} style={{ background: 'none', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', flexShrink: 0, display: 'inline-flex', padding: '2px' }} aria-label="Remove item">
                                    <X size={13} />
                                  </button>
                                </div>
                              )}
                            </div>
                          );
                        })
                      ) : (
                        <div style={{ color: 'var(--text-muted)', fontSize: '0.8rem', marginBottom: '0.6rem', lineHeight: 1.4 }}>
                          No foods added yet. Use Fast Add or enter macros below.
                        </div>
                      )}

                      {mealBuilderRows.length > 0 && (
                        <div className="tabular-nums" aria-live="polite" style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginBottom: '0.5rem', display: 'flex', flexWrap: 'wrap', gap: '0.35rem 0.75rem' }}>
                          {mealBuilderValid ? (
                            <>
                              <span style={{ color: 'var(--accent-primary)', fontWeight: 700 }}>Live totals</span>
                              <span>C {Math.round(mealTotals.carbs_g * 10) / 10}g</span>
                              <span>P {Math.round(mealTotals.protein_g * 10) / 10}g</span>
                              <span>F {Math.round(mealTotals.fat_g * 10) / 10}g</span>
                              <span>S {Math.round(mealTotals.sugar_g * 10) / 10}g</span>
                              <span>Fib {Math.round(mealTotals.fiber_g * 10) / 10}g</span>
                            </>
                          ) : (
                            <span style={{ color: 'var(--status-warn-text, #f59e0b)' }}>
                              Fix the highlighted quantities to enable logging and simulation.
                            </span>
                          )}
                        </div>
                      )}

                      <div style={{ marginTop: '0.5rem', borderTop: '1px solid var(--border-subtle)', paddingTop: '0.55rem' }}>
                        <button
                          type="button"
                          className="btn-secondary"
                          style={{ width: '100%' }}
                          onClick={() => { setModalContext('optimize'); setIsFastAddModalOpen(true); }}
                        >
                          <Plus size={14} /> Open Fast Add Menu
                        </button>
                      </div>
                    </div>

                    <div className="macro-override-section">
                      <button
                        type="button"
                        className="macro-override-toggle"
                        aria-expanded={manualMacrosOpen}
                        onClick={() => setManualMacrosOpen(prev => !prev)}
                      >
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.4rem' }}>
                          {manualMacrosOpen ? <ChevronDown size={15} /> : <ChevronRight size={15} />}
                          <span>Manual Macro Override</span>
                        </span>
                        {!manualMacrosOpen && mealBuilderRows.length > 0 && (
                          <span style={{ fontSize: '0.72rem', color: 'var(--accent-primary)', fontWeight: 700 }}>
                            {mealBuilderRows.length} item{mealBuilderRows.length === 1 ? '' : 's'} active
                          </span>
                        )}
                      </button>

                      {manualMacrosOpen && (
                        <div className="macro-override-grid">
                          <div className="input-group"><label style={{ fontSize: '0.7rem' }}>Carbs (g)</label><input type="number" name="carbs_g" value={formData.carbs_g} onChange={handleInputChange} disabled={mealBuilderRows.length > 0} /></div>
                          <div className="input-group"><label style={{ fontSize: '0.7rem' }}>Sugar (g)</label><input type="number" name="sugar_g" value={formData.sugar_g} onChange={handleInputChange} disabled={mealBuilderRows.length > 0} /></div>
                          <div className="input-group"><label style={{ fontSize: '0.7rem' }}>Fat (g)</label><input type="number" name="fat_g" value={formData.fat_g} onChange={handleInputChange} disabled={mealBuilderRows.length > 0} /></div>
                          <div className="input-group"><label style={{ fontSize: '0.7rem' }}>Protein (g)</label><input type="number" name="protein_g" value={formData.protein_g} onChange={handleInputChange} disabled={mealBuilderRows.length > 0} /></div>
                          <div className="input-group" style={{ gridColumn: '1 / -1' }}><label style={{ fontSize: '0.7rem' }}>Fiber (g)</label><input type="number" name="fiber_g" value={formData.fiber_g} onChange={handleInputChange} disabled={mealBuilderRows.length > 0} /></div>
                        </div>
                      )}
                    </div>

                    {isMobileViewport && (
                      <div className="log-mobile-actions">
                        <button type="submit" className="primary" disabled={isLoading || !mealBuilderValid}>
                          {isLoading ? 'Processing...' : formData.simulate_only ? 'Run Simulation' : 'Run Optimizer'}
                        </button>
                        <button type="button" className="btn-secondary" disabled={!mealBuilderValid} onClick={() => {
                            handleLogSubmit(new Event('submit'));
                          }}>
                          Log Meal Only
                        </button>
                      </div>
                    )}

                    <div style={{ borderTop: '1px solid var(--border-subtle)', paddingTop: '0.75rem' }}>
                      <h3 style={{ fontSize: '0.9rem', marginBottom: '0.55rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)' }}>Recent Logged Meals</h3>
                      <div style={{ display: 'flex', flexDirection: 'column', gap: '0.45rem' }}>
                        {mealsList.length === 0 && <span style={{ color: 'var(--text-muted)', fontSize: '0.8rem' }}>No meals logged yet.</span>}
                        {mealsList.slice(0, 6).map(meal => (
                          <div key={meal.id} style={{ background: 'var(--bg-inset)', padding: '0.6rem 0.7rem', borderRadius: '8px', border: '1px solid var(--border-subtle)' }}>
                            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '0.25rem', gap: '0.5rem' }}>
                              <div style={{ fontWeight: 600, color: 'var(--text-main)', fontSize: '0.83rem' }}>{meal.name || 'Unnamed Meal'}</div>
                              <div className="tabular-nums" style={{ fontSize: '0.72rem', color: 'var(--text-muted)', flexShrink: 0 }}>{new Date(meal.timestamp).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}</div>
                            </div>
                            <div className="tabular-nums" style={{ fontSize: '0.74rem', color: 'var(--text-muted)', marginBottom: '0.35rem' }}>
                              {meal.carbs_g}g C · {meal.fat_g}g F · {meal.protein_g}g P{meal.sugar_g ? ` · ${meal.sugar_g}g S` : ''}{meal.fiber_g ? ` · ${meal.fiber_g}g Fib` : ''}
                            </div>
                            <div style={{ display: 'flex', gap: '0.65rem' }}>
                              <button type="button" onClick={() => setEditingEvent(mealToEditableEvent(meal))} style={{ background: 'transparent', color: 'var(--accent-primary)', border: 'none', cursor: 'pointer', fontSize: '0.73rem', fontWeight: 600, padding: 0 }}>Edit</button>
                              <button type="button" onClick={() => setDeletingEvent(mealToEditableEvent(meal))} style={{ background: 'transparent', color: 'var(--status-crit-text)', border: 'none', cursor: 'pointer', fontSize: '0.73rem', fontWeight: 600, padding: 0 }}>Delete</button>
                            </div>
                          </div>
                        ))}
                      </div>
                    </div>
                  </div>

                  {!isMobileViewport && (
                    <div className="optimize-sidebar-footer">
                      <button type="submit" className="primary" style={{ flex: 1 }} disabled={isLoading || !mealBuilderValid}>
                        {isLoading ? 'Processing...' : formData.simulate_only ? 'Run Simulation' : 'Run Optimizer'}
                      </button>
                      <button type="button" className="btn-secondary" style={{ flex: 1 }} disabled={!mealBuilderValid} onClick={() => {
                          handleLogSubmit(new Event('submit'));
                        }}>
                        Log Meal Only
                      </button>
                    </div>
                  )}
                </form>
              ) : (
                <form onSubmit={handleLogSubmit} className="optimize-meal-form">
                  <div className="optimize-form-scroll custom-scroll">
                  {logType === 'medication' ? (
                    <div className="inset-panel" style={{ padding: '1rem', borderColor: 'var(--status-med-border)' }}>
                      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '10px', marginBottom: '0.75rem' }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: '10px' }}>
                          <div style={{ width: '36px', height: '36px', borderRadius: '9px', background: 'var(--status-med-soft)', border: '1px solid var(--status-med-border)', display: 'flex', alignItems: 'center', justifyContent: 'center', color: 'var(--status-med)' }}>
                            <Pill size={18} />
                          </div>
                          <div>
                            <div style={{ fontSize: '0.98rem', fontWeight: 700, color: 'var(--text-main)' }}>Adderall XR</div>
                            <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)' }}>Mixed Amphetamine Salts — 20mg</div>
                          </div>
                        </div>
                        <span className="badge-med">Stimulant PK</span>
                      </div>
                      <div style={{ fontSize: '0.82rem', color: 'var(--text-secondary)', lineHeight: 1.55 }}>
                        Logs a stimulant dose to the <strong style={{ color: 'var(--text-main)' }}>Sympathetic Drive</strong> model.
                        The PK simulation boosts EGP during active hours and models the evening withdrawal drop.
                      </div>
                    </div>
                  ) : logType === 'insulin' ? (
                    <>
                      <div className="input-group"><label>Units</label><input type="number" name="units" value={logFormData.units} onChange={handleLogInputChange} step="0.1" /></div>
                      <div className="input-group"><label>Type</label>
                        <select name="type" value={logFormData.type} onChange={handleLogInputChange}>
                          <option value="rapid">Rapid-Acting</option>
                          <option value="extended">Extended Square Wave</option>
                          <option value="long">Long-Acting</option>
                        </select>
                      </div>
                      <div className="input-group">
                        <label>Duration (min, 0 = Instant)</label>
                        <input type="number" name="duration_min" min="0" max="480" step="15" value={logFormData.duration_min} onChange={handleLogInputChange} />
                      </div>
                    </>
                  ) : logType === 'site_change' ? (
                    <>
                      <div className="inset-panel" style={{ padding: '1rem' }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: '10px', marginBottom: '0.75rem' }}>
                          <div style={{ width: '36px', height: '36px', borderRadius: '9px', background: 'var(--accent-primary-soft)', border: '1px solid var(--accent-primary-border)', display: 'flex', alignItems: 'center', justifyContent: 'center', color: 'var(--accent-primary)' }}>
                            <Activity size={18} />
                          </div>
                          <div>
                            <div style={{ fontSize: '0.98rem', fontWeight: 700, color: 'var(--text-main)' }}>Infusion Site Change</div>
                            <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)' }}>Resets Site Age in Physics Engine</div>
                          </div>
                        </div>
                        <div style={{ fontSize: '0.82rem', color: 'var(--text-secondary)', lineHeight: 1.55 }}>
                          Resets the <strong style={{ color: 'var(--text-main)' }}>Site Age</strong> counter to 0 hours, restoring insulin absorption baseline and clearing cannula fatigue penalties.
                        </div>
                      </div>
                      <div className="input-group">
                        <label>Date &amp; Time (Optional — defaults to now)</label>
                        <input type="datetime-local" name="timestamp" value={logFormData.timestamp} onChange={handleLogInputChange} />
                      </div>
                      <div className="input-group">
                        <label>Site Location</label>
                        <select name="location" value={logFormData.location} onChange={handleLogInputChange}>
                          <option value="Abdomen">Abdomen</option>
                          <option value="Arm">Arm</option>
                          <option value="Thigh">Thigh</option>
                          <option value="Buttocks">Buttocks</option>
                        </select>
                      </div>
                      <div className="input-group">
                        <label>Notes (Optional)</label>
                        <input type="text" name="notes" value={logFormData.notes} onChange={handleLogInputChange} placeholder="e.g. Left side, slightly bruised" />
                      </div>
                      <div
                        className="inset-panel"
                        style={{
                          padding: '0.8rem 0.9rem',
                          borderRadius: '10px',
                          border: logFormData.previous_site_failed
                            ? '1px solid rgba(245, 158, 11, 0.5)'
                            : '1px solid var(--border-subtle)',
                          background: logFormData.previous_site_failed
                            ? 'rgba(245, 158, 11, 0.09)'
                            : 'var(--bg-inset)',
                        }}
                      >
                        <label
                          style={{
                            display: 'flex',
                            alignItems: 'center',
                            gap: '0.55rem',
                            cursor: 'pointer',
                            fontWeight: 600,
                            fontSize: '0.88rem',
                            color: 'var(--text-main)',
                            margin: 0,
                          }}
                        >
                          <input
                            type="checkbox"
                            name="previous_site_failed"
                            checked={logFormData.previous_site_failed}
                            onChange={handleLogInputChange}
                            style={{ width: '16px', height: '16px', accentColor: '#f59e0b', cursor: 'pointer' }}
                          />
                          <span>Previous site leaked / failed</span>
                        </label>
                        {logFormData.previous_site_failed && (
                          <div style={{ marginTop: '0.7rem', display: 'flex', flexDirection: 'column', gap: '0.55rem' }}>
                            <div className="input-group" style={{ marginBottom: 0 }}>
                              <label>Lookback (hours)</label>
                              <input
                                type="number"
                                name="failure_lookback_hours"
                                min="0.5"
                                max="72"
                                step="0.5"
                                value={logFormData.failure_lookback_hours}
                                onChange={handleLogInputChange}
                              />
                            </div>
                            <div style={{ fontSize: '0.78rem', color: '#fbbf24', lineHeight: 1.45 }}>
                              Excludes this lookback window from SystemID and 6h coherence checks, and resets the live EnKF subcutaneous insulin depot (<code>Isc1</code>/<code>Isc2</code>).
                            </div>
                          </div>
                        )}
                      </div>
                    </>
                  ) : logType === 'sensor_change' ? (
                    <>
                      <div className="inset-panel" style={{ padding: '1rem' }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: '10px', marginBottom: '0.75rem' }}>
                          <div style={{ width: '36px', height: '36px', borderRadius: '9px', background: 'var(--status-info-soft)', border: '1px solid var(--status-info-border)', display: 'flex', alignItems: 'center', justifyContent: 'center', color: 'var(--status-info)' }}>
                            <Activity size={18} />
                          </div>
                          <div>
                            <div style={{ fontSize: '0.98rem', fontWeight: 700, color: 'var(--text-main)' }}>CGM Sensor Change</div>
                            <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)' }}>Resets Sensor Age &amp; Biofouling Model</div>
                          </div>
                        </div>
                        <div style={{ fontSize: '0.82rem', color: 'var(--text-secondary)', lineHeight: 1.55 }}>
                          Resets <strong style={{ color: 'var(--text-main)' }}>Sensor Age</strong> to 0, clearing phase delay modifiers and biofouling noise in the physics engine.
                        </div>
                      </div>
                      <div className="input-group">
                        <label>Date &amp; Time (Optional — defaults to now)</label>
                        <input type="datetime-local" name="timestamp" value={logFormData.timestamp} onChange={handleLogInputChange} />
                      </div>
                      <div className="input-group">
                        <label>Sensor Location</label>
                        <select name="location" value={logFormData.location} onChange={handleLogInputChange}>
                          <option value="Abdomen">Abdomen</option>
                          <option value="Arm">Arm</option>
                          <option value="Thigh">Thigh</option>
                          <option value="Buttocks">Buttocks</option>
                        </select>
                      </div>
                      <div className="input-group">
                        <label>Notes (Optional)</label>
                        <input type="text" name="notes" value={logFormData.notes} onChange={handleLogInputChange} placeholder="e.g. Back of arm" />
                      </div>
                    </>
                  ) : null}
                  </div>
                  <div className="optimize-sidebar-footer">
                    <button type="submit" className="primary" style={{ flex: 1 }}>Commit {logType === 'medication' ? 'Adderall Dose' : logType === 'site_change' ? 'Site Change' : logType === 'sensor_change' ? 'Sensor Change' : 'Insulin'}</button>
                  </div>
                </form>
              )}
            </div>
          ) : null}
        </aside>

        <main className={activeTab === 'history' && historySubTab === 'events' ? 'main-panel-scroll history-main-column custom-scroll' : 'glass-panel main-panel-scroll'}>
          {activeTab === 'dashboard' ? (
            <DashboardTab
              theme={theme}
              onNavigate={(tab, subMode) => {
                if (tab === 'log') {
                  setActiveTab('optimize');
                  setLogType(subMode || 'meal');
                } else {
                  setActiveTab(tab);
                  if (subMode) setLogType(subMode);
                }
              }}
              refreshKey={dataVersion}
              onEventsMutated={handleEventsMutated}
              showNotification={showNotification}
              odeBaseline={results?.ode_baseline_mgdl}
              lstmMaxAbsDelta={results?.lstm_max_abs_delta}
              odeBaselineStartMs={results ? (resultsStartMs ?? undefined) : undefined}
            />
          ) : activeTab === 'foods' ? (
            <FoodLibraryWorkspace
              foods={foods}
              onFoodsChanged={loadFoods}
              onAddToMealBuilder={(food) => {
                addMealBuilderRow(food.id);
                showNotification(`Added ${food.name} to Meal Builder`, 'success');
              }}
              cameFromOptimize={foodLibFromOptimize}
              onBackToOptimize={() => {
                setFoodLibFromOptimize(false);
                setActiveTab('optimize');
              }}
              showNotification={showNotification}
            />
          ) : activeTab === 'history' ? (
            historySubTab === 'logbook' ? (
              <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1rem', gap: '0.75rem', flexWrap: 'wrap', flexShrink: 0 }}>
                  <div>
                    <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.3rem', margin: 0 }}>Decision Logbook</h2>
                    <span style={{ fontSize: '0.76rem', color: 'var(--text-muted)' }}>Model dosing recommendations compared against actual decisions</span>
                  </div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.6rem', flexWrap: 'wrap' }}>
                    <div className="segmented-control">
                      <button type="button" className="segmented-btn" onClick={() => setHistorySubTab('events')}>
                        <Clock size={14} /> Activity &amp; Events
                      </button>
                      <button type="button" className="segmented-btn active" onClick={() => setHistorySubTab('logbook')}>
                        <BookOpen size={14} /> Decision Logbook
                      </button>
                    </div>
                    <button type="button" className="btn-secondary" onClick={loadLogbookEntries}>
                      <RefreshCw size={14} /> Refresh
                    </button>
                  </div>
                </div>
                <div className="custom-scroll" style={{ flex: 1, overflowY: 'auto', paddingRight: '4px' }}>
                  {logbookEntries.length === 0 ? (
                    <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', minHeight: '260px', color: 'var(--text-muted)' }}>
                      <BookOpen size={52} style={{ marginBottom: '1rem', opacity: 0.25 }} />
                      <h3 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)' }}>No Entries Yet</h3>
                      <p style={{ fontSize: '0.86rem' }}>Save or execute a recommendation from Log &amp; Optimize to start building your logbook.</p>
                    </div>
                  ) : (
                    <div style={{ display: 'flex', flexDirection: 'column', gap: '0.85rem' }}>
                      {logbookEntries.map((entry) => (
                        <div key={entry.id} className="inset-panel" style={{ padding: '1rem' }}>
                          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '0.7rem', gap: '0.75rem' }}>
                            <div>
                              <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--accent-primary)', fontWeight: 700 }}>
                                {new Date(entry.created_at.includes('T') ? entry.created_at : entry.created_at.replace(' ', 'T') + 'Z').toLocaleString()}
                              </span>
                              {entry.user_action && (
                                <span style={{
                                  fontSize: '0.65rem', fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.05em',
                                  padding: '0.15rem 0.45rem', borderRadius: '999px', marginLeft: '0.5rem',
                                  background: entry.user_action === 'followed' ? 'var(--status-ok-soft)' : entry.user_action === 'deviated' ? 'var(--status-warn-soft)' : 'var(--status-crit-soft)',
                                  color: entry.user_action === 'followed' ? 'var(--status-ok)' : entry.user_action === 'deviated' ? 'var(--status-warn)' : 'var(--status-crit-text)',
                                  border: `1px solid ${entry.user_action === 'followed' ? 'var(--status-ok-border)' : entry.user_action === 'deviated' ? 'var(--status-warn-border)' : 'var(--status-crit-border)'}`
                                }}>{entry.user_action}</span>
                              )}
                              <div className="tabular-nums" style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.15rem' }}>
                                {entry.model_name}{entry.lstm_enabled ? ' + LSTM' : ''} · Starting BG: {entry.starting_bg} mg/dL
                              </div>
                            </div>
                            <button
                              type="button"
                              className="btn-ghost"
                              onClick={() => { setLogbookEditId(logbookEditId === entry.id ? null : entry.id); setLogbookEditData({ actual_dose: entry.actual_dose?.toString() || '', user_notes: entry.user_notes || '', outcome_notes: entry.outcome_notes || '', user_action: entry.user_action || '' }); }}
                            >
                              {logbookEditId === entry.id ? 'Cancel' : 'Edit'}
                            </button>
                          </div>

                          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(130px, 1fr))', gap: '0.6rem', marginBottom: '0.65rem' }}>
                            <div style={{ padding: '0.55rem 0.65rem', borderRadius: '8px', background: 'var(--bg-surface)', border: '1px solid var(--border-subtle)', textAlign: 'center' }}>
                              <div style={{ fontSize: '0.66rem', color: 'var(--text-muted)', textTransform: 'uppercase', fontWeight: 700, letterSpacing: '0.05em' }}>Recommended</div>
                              <div className="tabular-nums" style={{ fontSize: '1.1rem', fontWeight: 700, color: 'var(--accent-primary)' }}>{entry.recommended_immediate.toFixed(1)}U</div>
                              {entry.recommended_delayed > 0 && <div className="tabular-nums" style={{ fontSize: '0.68rem', color: 'var(--text-muted)' }}>+{entry.recommended_delayed.toFixed(1)}U @ {entry.recommended_delay_min}m</div>}
                            </div>
                            <div style={{ padding: '0.55rem 0.65rem', borderRadius: '8px', background: 'var(--bg-surface)', border: '1px solid var(--border-subtle)', textAlign: 'center' }}>
                              <div style={{ fontSize: '0.66rem', color: 'var(--text-muted)', textTransform: 'uppercase', fontWeight: 700, letterSpacing: '0.05em' }}>Actual Dose</div>
                              <div className="tabular-nums" style={{ fontSize: '1.1rem', fontWeight: 700, color: entry.actual_dose != null ? 'var(--status-warn)' : 'var(--text-muted)' }}>{entry.actual_dose != null ? `${entry.actual_dose.toFixed(1)}U` : '—'}</div>
                            </div>
                            <div style={{ padding: '0.55rem 0.65rem', borderRadius: '8px', background: 'var(--bg-surface)', border: '1px solid var(--border-subtle)', textAlign: 'center' }}>
                              <div style={{ fontSize: '0.66rem', color: 'var(--text-muted)', textTransform: 'uppercase', fontWeight: 700, letterSpacing: '0.05em' }}>Meal</div>
                              <div className="tabular-nums" style={{ fontSize: '1.1rem', fontWeight: 700, color: 'var(--text-main)' }}>{entry.meal_carbs_g > 0 ? `${entry.meal_carbs_g}g` : 'None'}</div>
                              {entry.meal_fat_g > 0 && <div className="tabular-nums" style={{ fontSize: '0.68rem', color: 'var(--text-muted)' }}>F:{entry.meal_fat_g}g · P:{entry.meal_protein_g}g</div>}
                            </div>
                            <div style={{ padding: '0.55rem 0.65rem', borderRadius: '8px', background: 'var(--bg-surface)', border: '1px solid var(--border-subtle)', textAlign: 'center' }}>
                              <div style={{ fontSize: '0.66rem', color: 'var(--text-muted)', textTransform: 'uppercase', fontWeight: 700, letterSpacing: '0.05em' }}>Model Params</div>
                              <div className="tabular-nums" style={{ fontSize: '0.7rem', color: 'var(--text-muted)', lineHeight: 1.5, marginTop: '2px' }}>
                                ISM:{entry.p_is.toFixed(2)} · IAS:{entry.p_ia.toFixed(2)}<br />ABG:{entry.p_abg.toFixed(2)}
                              </div>
                            </div>
                          </div>

                          {entry.user_notes && logbookEditId !== entry.id && (
                            <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', fontSize: '0.8rem', color: 'var(--text-secondary)', padding: '0.45rem 0.65rem', background: 'var(--bg-surface)', border: '1px solid var(--border-subtle)', borderRadius: '7px', marginBottom: '0.4rem' }}>
                              <StickyNote size={13} style={{ color: 'var(--text-muted)', flexShrink: 0 }} />
                              <span>{entry.user_notes}</span>
                            </div>
                          )}

                          {entry.outcome_notes && logbookEditId !== entry.id && (
                            <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', fontSize: '0.8rem', color: 'var(--text-secondary)', padding: '0.45rem 0.65rem', background: 'var(--accent-primary-soft)', border: '1px solid var(--accent-primary-border)', borderRadius: '7px' }}>
                              <Activity size={13} style={{ color: 'var(--accent-primary)', flexShrink: 0 }} />
                              <span>{entry.outcome_notes}</span>
                            </div>
                          )}

                          {entry.predicted_trajectory && entry.predicted_trajectory.length > 0 && (
                            <div style={{ marginTop: '0.45rem' }}>
                              <button
                                type="button"
                                className="btn-ghost"
                                style={{ fontSize: '0.74rem', padding: '0.25rem 0.6rem' }}
                                aria-expanded={Boolean(expandedLogbookIds[entry.id])}
                                onClick={() => {
                                  setExpandedLogbookIds((prev) => ({ ...prev, [entry.id]: !prev[entry.id] }));
                                }}
                              >
                                <TrendingUp size={13} /> {entry.predicted_trajectory.length}-pt trajectory vs actual
                              </button>
                              {expandedLogbookIds[entry.id] && (
                                <div style={{ marginTop: '0.5rem', height: '140px' }}>
                                  <LogbookChart prediction={entry.predicted_trajectory} createdAt={entry.created_at} />
                                </div>
                              )}
                            </div>
                          )}

                          {logbookEditId === entry.id && (
                            <div style={{ marginTop: '0.65rem', padding: '0.8rem', background: 'var(--bg-surface)', borderRadius: '9px', border: '1px solid var(--border-subtle)' }}>
                              <div style={{ display: 'grid', gridTemplateColumns: '1fr 2fr', gap: '0.5rem', alignItems: 'center' }}>
                                <label style={{ fontSize: '0.76rem', color: 'var(--text-muted)', fontWeight: 600 }}>Actual Dose (U)</label>
                                <input type="number" step="0.1" value={logbookEditData.actual_dose} onChange={e => setLogbookEditData({...logbookEditData, actual_dose: e.target.value})} style={{ padding: '0.4rem 0.6rem', borderRadius: '7px', border: '1px solid var(--border-subtle)', background: 'var(--bg-inset)', color: 'var(--text-main)', fontSize: '0.82rem' }} />
                                <label style={{ fontSize: '0.76rem', color: 'var(--text-muted)', fontWeight: 600 }}>Notes</label>
                                <input type="text" placeholder="Why did you follow/deviate?" value={logbookEditData.user_notes} onChange={e => setLogbookEditData({...logbookEditData, user_notes: e.target.value})} style={{ padding: '0.4rem 0.6rem', borderRadius: '7px', border: '1px solid var(--border-subtle)', background: 'var(--bg-inset)', color: 'var(--text-main)', fontSize: '0.82rem' }} />
                                <label style={{ fontSize: '0.76rem', color: 'var(--text-muted)', fontWeight: 600 }}>Outcome</label>
                                <input type="text" placeholder="How did it go?" value={logbookEditData.outcome_notes} onChange={e => setLogbookEditData({...logbookEditData, outcome_notes: e.target.value})} style={{ padding: '0.4rem 0.6rem', borderRadius: '7px', border: '1px solid var(--border-subtle)', background: 'var(--bg-inset)', color: 'var(--text-main)', fontSize: '0.82rem' }} />
                              </div>
                              <div style={{ display: 'flex', gap: '0.45rem', marginTop: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
                                <label style={{ fontSize: '0.76rem', color: 'var(--text-muted)', marginRight: '0.25rem', fontWeight: 600 }}>Action:</label>
                                {(['followed', 'deviated', 'ignored'] as const).map(action => (
                                  <button type="button" key={action} onClick={() => setLogbookEditData({...logbookEditData, user_action: logbookEditData.user_action === action ? '' : action})} style={{
                                    padding: '0.25rem 0.6rem', borderRadius: '6px', fontSize: '0.72rem', fontWeight: 700, cursor: 'pointer', textTransform: 'uppercase',
                                    background: logbookEditData.user_action === action
                                      ? (action === 'followed' ? 'var(--status-ok-soft)' : action === 'deviated' ? 'var(--status-warn-soft)' : 'var(--status-crit-soft)')
                                      : 'transparent',
                                    color: action === 'followed' ? 'var(--status-ok)' : action === 'deviated' ? 'var(--status-warn)' : 'var(--status-crit-text)',
                                    border: `1px solid ${action === 'followed' ? 'var(--status-ok-border)' : action === 'deviated' ? 'var(--status-warn-border)' : 'var(--status-crit-border)'}`
                                  }}>{action}</button>
                                ))}
                              </div>
                              <button type="button" className="btn-primary" style={{ marginTop: '0.65rem', fontSize: '0.78rem', padding: '0.42rem 0.9rem' }} onClick={() => {
                                const body: { id: number; actual_dose?: number; user_notes?: string; outcome_notes?: string; user_action?: string } = { id: entry.id };
                                if (logbookEditData.actual_dose) body.actual_dose = parseFloat(logbookEditData.actual_dose);
                                if (logbookEditData.user_notes) body.user_notes = logbookEditData.user_notes;
                                if (logbookEditData.outcome_notes) body.outcome_notes = logbookEditData.outcome_notes;
                                if (logbookEditData.user_action) body.user_action = logbookEditData.user_action;
                                fetch(`${API_BASE}/api/logbook`, { method: 'PUT', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body) })
                                  .then(() => { setLogbookEditId(null); loadLogbookEntries(); });
                              }}>
                                Save Changes
                              </button>
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </div>
            ) : (
            <>
              <section className="glass-panel history-chart-card">
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.1rem', gap: '0.75rem', flexWrap: 'wrap' }}>
                  <div style={{ display: 'flex', flexDirection: 'column' }}>
                    <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.3rem', margin: 0 }}>Historical Data View</h2>
                    <span className="tabular-nums" style={{ fontSize: '0.76rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                      {historyHours}-hour retrospective of blood glucose, meals, and insulin dosing
                    </span>
                    {historyExclusionOverlays.length > 0 && (
                      <div style={{ display: 'flex', gap: '0.4rem', flexWrap: 'wrap', marginTop: '0.45rem' }}>
                        {historyExclusionOverlays.map((w) => (
                          <span
                            key={`hist-excl-badge-${w.id}`}
                            style={{
                              display: 'inline-flex',
                              alignItems: 'center',
                              gap: '0.3rem',
                              padding: '0.2rem 0.5rem',
                              borderRadius: '999px',
                              border: '1px solid rgba(245, 158, 11, 0.45)',
                              background: 'rgba(245, 158, 11, 0.12)',
                              color: '#fbbf24',
                              fontSize: '0.7rem',
                              fontWeight: 600,
                            }}
                            title={`${w.reason}: ${new Date(w.start_ts).toLocaleString()}–${new Date(w.end_ts).toLocaleString()}${w.notes ? ` · ${w.notes}` : ''}`}
                          >
                            <AlertTriangle size={11} />
                            <span>Excluded: {w.reason.replace('_', ' ')}</span>
                            <button
                              type="button"
                              onClick={async () => {
                                await deleteExclusion(w.id);
                                showNotification('Exclusion window removed', 'success');
                                await handleEventsMutated();
                              }}
                              title="Remove exclusion window"
                              aria-label="Remove exclusion window"
                              style={{ background: 'transparent', border: 'none', color: 'inherit', cursor: 'pointer', padding: 0, lineHeight: 1 }}
                            >
                              ×
                            </button>
                          </span>
                        ))}
                      </div>
                    )}
                  </div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.6rem', flexWrap: 'wrap' }}>
                    <div className="segmented-control">
                      <button type="button" className="segmented-btn active" onClick={() => setHistorySubTab('events')}>
                        <Clock size={14} /> Activity &amp; Events
                      </button>
                      <button type="button" className="segmented-btn" onClick={() => setHistorySubTab('logbook')}>
                        <BookOpen size={14} /> Decision Logbook
                      </button>
                    </div>
                    {hasHistoryHeartRate && (
                      <button
                        type="button"
                        onClick={() => setShowHistoryHeartRate((v) => !v)}
                        aria-pressed={showHistoryHeartRate}
                        aria-label="Toggle heart-rate overlay"
                        title="Toggle heart-rate overlay (missing samples render as gaps, never 0)"
                        style={{
                          display: 'inline-flex',
                          alignItems: 'center',
                          gap: '0.3rem',
                          padding: '0.28rem 0.6rem',
                          borderRadius: '999px',
                          border: `1px solid ${showHistoryHeartRate ? 'rgba(251,113,133,0.5)' : 'var(--border-subtle)'}`,
                          background: showHistoryHeartRate ? 'rgba(251,113,133,0.12)' : 'var(--bg-inset)',
                          color: showHistoryHeartRate ? HEART_RATE_COLOR : 'var(--text-muted)',
                          fontSize: '0.72rem',
                          fontWeight: 600,
                          letterSpacing: '0.03em',
                          cursor: 'pointer',
                        }}
                      >
                        <HeartPulse size={12} />
                        Show HR
                      </button>
                    )}
                  </div>
                </div>

                {!historyData || preparedHistoryData.length === 0 ? (
                  <div style={{ minHeight: '260px', display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
                    <TrendingUp size={52} style={{ marginBottom: '1rem', opacity: 0.25 }} />
                    <p>No historical data available for the last {historyHours} hours.</p>
                  </div>
                ) : (
                  <>
                    <HistoryMetrics data={historyData} />
                    <div className="chart-container" style={{ height: '340px', flexShrink: 0, width: '100%' }}>
                      <ResponsiveContainer width="100%" height="100%">
                        <ComposedChart data={preparedHistoryData} margin={{ top: 20, right: 20, left: -20, bottom: 0 }}>
                          <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(15,23,42,0.05)'} />
                          {/* Numeric epoch x-axis: HR, CGM and exclusion windows
                              align by instant on one shared epochMs coordinate;
                              clock strings remain as display labels only. */}
                          <XAxis
                            dataKey="epochMs"
                            type="number"
                            domain={['dataMin', 'dataMax']}
                            stroke="var(--text-muted)"
                            fontSize={11}
                            minTickGap={30}
                            tickFormatter={(ms: number) => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}
                          />
                          <YAxis
                            yAxisId="bg"
                            stroke="var(--text-muted)"
                            domain={[0, 'dataMax + 50']}
                            fontSize={11}
                          />
                          <YAxis
                            yAxisId="events"
                            orientation="right"
                            stroke="var(--text-muted)"
                            domain={[0, 'dataMax + 10']}
                            fontSize={11}
                            hide={true}
                          />
                          <YAxis
                            yAxisId="steps"
                            orientation="right"
                            stroke="var(--text-muted)"
                            domain={[0, 'dataMax + 100']}
                            fontSize={11}
                            hide={true}
                          />
                          {showHistoryHeartRate && (
                            <YAxis
                              yAxisId={HEART_RATE_Y_AXIS_ID}
                              orientation="right"
                              domain={[40, 200]}
                              stroke="var(--text-muted)"
                              fontSize={11}
                              width={34}
                              tickFormatter={(v: number) => `${Math.round(v)}`}
                            />
                          )}
                          <Tooltip
                            contentStyle={{ backgroundColor: 'var(--bg-elevated)', borderRadius: '10px', border: '1px solid var(--border-strong)', color: 'var(--text-main)' }}
                            labelFormatter={(ms: unknown) => new Date(Number(ms)).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}
                            formatter={historyTooltipFormatter}
                          />

                          {/* Target ranges */}
                          <ReferenceLine yAxisId="bg" y={180} stroke="rgba(245, 158, 11, 0.35)" strokeDasharray="6 6" />
                          <ReferenceLine yAxisId="bg" y={70} stroke="rgba(239, 68, 68, 0.4)" strokeDasharray="6 6" />
                          {historyExclusionOverlays.map((w) => (
                            <ReferenceArea
                              key={`hist-excl-${w.id}`}
                              yAxisId="bg"
                              x1={w.x1}
                              x2={w.x2}
                              fill="rgba(245, 158, 11, 0.11)"
                              stroke="rgba(245, 158, 11, 0.35)"
                              strokeDasharray="3 3"
                            />
                          ))}

                          {/* Activity step bars — rendered first so they sit beneath everything */}
                          <Bar yAxisId="steps" dataKey="steps" fill="var(--accent-primary)" fillOpacity={0.15} name="Steps" barSize={4} isAnimationActive={false} />

                          {/* Observational heart-rate overlay — thin line on an
                              independent right-hand bpm axis. connectNulls={false}
                              keeps null/absent samples as visible gaps — never
                              0, never bridged, never projected forward. */}
                          {showHistoryHeartRate && (
                            <Line
                              yAxisId={HEART_RATE_Y_AXIS_ID}
                              type="monotone"
                              dataKey={HEART_RATE_DATA_KEY}
                              stroke={HEART_RATE_COLOR}
                              strokeWidth={HEART_RATE_STROKE_WIDTH}
                              strokeOpacity={0.35}
                              dot={false}
                              isAnimationActive={false}
                              connectNulls={false}
                              name={HEART_RATE_SERIES_NAME}
                            />
                          )}

                          {/* Forecast Uncertainty Band */}
                          <Area
                            yAxisId="bg"
                            type="monotone"
                            dataKey={['pred_min', 'pred_max'] as unknown as (row: HistoryBoardRow) => [number | undefined, number | undefined]}
                            stroke="none"
                            fill="var(--accent-secondary)"
                            fillOpacity={0.14}
                            name="Historical Forecast Range"
                            isAnimationActive={false}
                            connectNulls={true}
                          />

                          <Line
                            yAxisId="bg"
                            type="monotone"
                            dataKey="pred_mean"
                            stroke="var(--accent-secondary)"
                            strokeWidth={2}
                            dot={false}
                            strokeDasharray="4 4"
                            name="Historical Forecast Mean"
                            isAnimationActive={false}
                            connectNulls={true}
                          />

                          <Line
                            yAxisId="bg"
                            type="monotone"
                            dataKey="bg"
                            stroke="#94a3b8"
                            strokeWidth={2.5}
                            dot={{ r: 2, fill: '#94a3b8' }}
                            name="Actual Blood Glucose"
                            isAnimationActive={false}
                            connectNulls={true}
                          />

                          <Scatter
                            yAxisId="events"
                            dataKey="carbs"
                            fill="var(--accent-primary)"
                            name="Carbs (g)"
                            shape="triangle"
                            isAnimationActive={false}
                          />

                          <Scatter
                            yAxisId="events"
                            dataKey="insulin"
                            fill="var(--accent-secondary)"
                            name="Insulin (U)"
                            shape="circle"
                            isAnimationActive={false}
                          />
                        </ComposedChart>
                      </ResponsiveContainer>
                    </div>
                  </>
                )}
              </section>

              {historyData && (
                <EventLogTable
                  data={historyData}
                  onEdit={setEditingEvent}
                  onDelete={setDeletingEvent}
                />
              )}
            </>
            )
          ) : activeTab === 'trends' ? (
            <TrendsTab theme={theme} showNotification={showNotification} />
          ) : activeTab === 'leaderboard' ? (
            <div className="custom-scroll" style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, overflowY: 'auto', paddingRight: '4px' }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.15rem', gap: '0.75rem', flexWrap: 'wrap' }}>
                <div style={{ display: 'flex', flexDirection: 'column' }}>
                  <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.3rem', margin: 0 }}>Model Leaderboard</h2>
                  <span className="tabular-nums" style={{ fontSize: '0.76rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                    Comparing prediction accuracy over the last {evalHours} hours
                  </span>
                </div>
                <div style={{ display: 'flex', gap: '0.65rem', alignItems: 'center' }}>
                  <div className="input-group" style={{ marginBottom: 0 }}>
                    <select
                      value={leaderboardSortBy}
                      onChange={(e) => setLeaderboardSortBy(e.target.value as 'blended' | 'rmse' | 'correlation')}
                      style={{ padding: '0.45rem 0.85rem', fontSize: '0.84rem' }}
                    >
                      <option value="blended">Sort by CG-EGA Score</option>
                      <option value="correlation">Sort by Correlation</option>
                      <option value="rmse">Sort by RMSE</option>
                    </select>
                  </div>
                  <button className="primary" onClick={loadLeaderboard} disabled={isLeaderboardLoading}>
                    {isLeaderboardLoading ? 'Evaluating...' : 'Refresh Rankings'}
                  </button>
                </div>
              </div>

              {isLeaderboardLoading ? (
                <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
                  <div className="loader-spinner"></div>
                  <p>Running simulations...</p>
                </div>
              ) : leaderboardData && leaderboardData.length > 0 ? (
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }}>
                  {leaderboardData.map((model, idx) => (
                    <div
                      key={model.name}
                      onClick={() => setSelectedLeaderboardModel(selectedLeaderboardModel === model.name ? null : model.name)}
                      style={{
                        padding: '1.1rem 1.25rem',
                        borderRadius: 'var(--radius-md)',
                        background: idx === 0 ? 'var(--accent-primary-soft)' : 'var(--bg-inset)',
                        border: idx === 0 ? '1px solid var(--accent-primary-border)' : (selectedLeaderboardModel === model.name ? '1px solid var(--border-strong)' : '1px solid var(--border-subtle)'),
                        cursor: 'pointer',
                        transition: 'border-color 0.18s ease'
                      }}>
                      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: '0.85rem' }}>
                          <div className="tabular-nums" style={{
                            width: '34px', height: '34px', borderRadius: '50%',
                            background: idx === 0 ? 'var(--accent-primary)' : 'var(--bg-surface)',
                            border: idx === 0 ? 'none' : '1px solid var(--border-subtle)',
                            display: 'flex', alignItems: 'center', justifyContent: 'center',
                            color: idx === 0 ? '#ffffff' : 'var(--text-muted)',
                            fontWeight: 800, fontSize: '0.95rem'
                          }}>
                            {idx + 1}
                          </div>
                          <div>
                            <h3 style={{ margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)', fontSize: '1.05rem' }}>{model.name}</h3>
                            <span style={{ fontSize: '0.78rem', color: 'var(--text-muted)' }}>{idx === 0 ? 'Current Best Predictor' : 'Alternative Model'}</span>
                          </div>
                        </div>
                        <div style={{ textAlign: 'right' }}>
                          <div className="tabular-nums" style={{ fontSize: '1.3rem', fontWeight: 800, color: 'var(--text-main)' }}>
                            {leaderboardSortBy === 'blended' ? (
                              <>{model.blended_score.toFixed(1)} <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontWeight: 500 }}>(CG-EGA)</span></>
                            ) : leaderboardSortBy === 'correlation' ? (
                              <>r = {model.correlation.toFixed(3)} <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontWeight: 500 }}>(Correlation)</span></>
                            ) : (
                              <>±{model.rmse.toFixed(1)} <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontWeight: 500 }}>mg/dL (RMSE)</span></>
                            )}
                          </div>
                          <span className="tabular-nums" style={{ fontSize: '0.74rem', color: 'var(--text-muted)' }}>
                            RMSE: ±{model.rmse.toFixed(1)} · Clarke A: {(model.clarke_zone_a || 0).toFixed(0)}% · Benign: {(model.cgega_benign || 0).toFixed(0)}%
                          </span>
                        </div>
                      </div>

                      {selectedLeaderboardModel === model.name && model.predictions && (() => {
                        const lbChartData = model.predictions.map((p: number, i: number) => {
                          const raw = leaderboardActuals[i];
                          const actual = raw != null && raw > 0 ? raw : null;
                          return { time: i * 5, actual, predicted: p };
                        });
                        const obsCount = lbChartData.filter((d) => d.actual !== null).length;
                        const isSparseActuals = obsCount > 0 && obsCount < model.predictions.length * 0.5;
                        return (
                          <div style={{ marginTop: '1rem', height: '200px', width: '100%' }}>
                            <ResponsiveContainer width="100%" height="100%">
                              <ComposedChart data={lbChartData} margin={{ top: 10, right: 10, left: -20, bottom: 0 }}>
                                <CartesianGrid strokeDasharray="3 3" stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(15,23,42,0.05)'} vertical={false} />
                                <XAxis dataKey="time" stroke="var(--text-muted)" tickFormatter={(val) => `${val}m`} fontSize={11} />
                                <YAxis domain={['dataMin - 10', 'dataMax + 10']} stroke="var(--text-muted)" tickFormatter={(val) => Math.round(val).toString()} fontSize={11} />
                                <Tooltip
                                  contentStyle={{ background: 'var(--bg-elevated)', border: '1px solid var(--border-strong)', borderRadius: '8px', color: 'var(--text-main)' }}
                                  formatter={(value: unknown, name: unknown) => [value != null ? `${Number(value).toFixed(1)} mg/dL` : '—', String(name)]}
                                  labelFormatter={(label) => `T+${label} min`}
                                />
                                <Line
                                  type="monotone"
                                  dataKey="actual"
                                  stroke={isSparseActuals ? 'transparent' : 'var(--text-muted)'}
                                  strokeDasharray={isSparseActuals ? undefined : '5 5'}
                                  strokeWidth={isSparseActuals ? 0 : 2}
                                  dot={isSparseActuals ? { r: 4, fill: 'var(--status-info)', stroke: 'var(--bg-surface)', strokeWidth: 1.5 } : false}
                                  activeDot={isSparseActuals ? { r: 6, fill: 'var(--status-info)' } : { r: 4 }}
                                  connectNulls={false}
                                  isAnimationActive={false}
                                  name={isSparseActuals ? 'Fingerstick BG' : 'Actual BG'}
                                />
                                <Line type="monotone" dataKey="predicted" stroke={idx === 0 ? 'var(--accent-primary)' : 'var(--text-main)'} strokeWidth={2} dot={false} isAnimationActive={false} name="Predicted BG" />
                              </ComposedChart>
                            </ResponsiveContainer>
                          </div>
                        );
                      })()}
                    </div>
                  ))}
                </div>
              ) : (
                <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
                  <TrendingUp size={52} style={{ marginBottom: '1rem', opacity: 0.25 }} />
                  <p>No leaderboard data available. Click Refresh Rankings to evaluate models.</p>
                </div>
              )}
            </div>
          ) : activeTab === 'physiology' ? (
            <div className="custom-scroll" style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, overflowY: 'auto', gap: '1.25rem', paddingRight: '4px' }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', borderBottom: '1px solid var(--border-subtle)', paddingBottom: '1rem', gap: '0.75rem', flexWrap: 'wrap' }}>
                <div>
                  <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.45rem', margin: 0, display: 'flex', alignItems: 'center', gap: '0.6rem' }}>
                    <Activity size={22} style={{ color: 'var(--accent-primary)' }} />
                    Physiological &amp; Clinical Profile
                  </h2>
                  <span style={{ fontSize: '0.82rem', color: 'var(--text-muted)', marginTop: '0.2rem', display: 'block' }}>
                    Personalized metabolic constants derived via System Identification alongside your clinical parameters.
                  </span>
                </div>
                <div style={{ display: 'flex', gap: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
                  {physiologyData && (
                    <span
                      style={{
                        padding: '0.3rem 0.7rem',
                        borderRadius: '999px',
                        fontSize: '0.74rem',
                        fontWeight: 700,
                        background: physiologyData.is_calibrated ? 'var(--status-ok-soft)' : 'var(--status-warn-soft)',
                        border: physiologyData.is_calibrated ? '1px solid var(--status-ok-border)' : '1px solid var(--status-warn-border)',
                        color: physiologyData.is_calibrated ? 'var(--status-ok)' : 'var(--status-warn)',
                      }}
                    >
                      {physiologyData.is_calibrated ? 'MAP-Calibrated' : 'Population Baseline'}
                    </span>
                  )}
                  <button
                    type="button"
                    className="btn-secondary"
                    onClick={() => handleCalibratePhysiology()}
                    disabled={isCalibrating}
                  >
                    {isCalibrating ? 'Discovering...' : 'Discover Physiology Now'}
                  </button>
                  <button type="button" className="btn-primary" onClick={() => loadPhysiology()} disabled={isPhysiologyLoading}>
                    {isPhysiologyLoading ? 'Refreshing...' : 'Refresh Multipliers'}
                  </button>
                </div>
              </div>

              {calibrationStatus && (
                <div
                  className="inset-panel tabular-nums"
                  style={{
                    borderColor: 'var(--status-ok-border)',
                    background: 'var(--status-ok-soft)',
                    fontSize: '0.84rem',
                    color: 'var(--text-main)',
                  }}
                >
                  {calibrationStatus}
                </div>
              )}

              {isPhysiologyLoading || !physiologyData ? (
                <div style={{ padding: '4rem', textAlign: 'center', color: 'var(--text-muted)', fontSize: '1rem' }}>
                  <div className="loader-spinner" style={{ margin: '0 auto 1rem' }}></div>
                  Loading your physiological model...
                </div>
              ) : (
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 300px), 1fr))', gap: '1.25rem', alignItems: 'start' }}>
                  {/* Left Column: Physiological Model Parameters */}
                  <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem', gridColumn: 'span 1' }}>
                    <div className="inset-panel" style={{ padding: '1.25rem' }}>
                      <h3 style={{ fontSize: '1.1rem', marginBottom: '0.4rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)', display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
                        <Zap size={18} style={{ color: 'var(--accent-primary)' }} />
                        Identified Model Multipliers &amp; Discovered Ratios
                      </h3>
                      <p style={{ color: 'var(--text-muted)', fontSize: '0.84rem', marginBottom: '1.15rem', lineHeight: 1.55 }}>
                        BetaDaemon&apos;s 6D biphasic MAP CMA-ES optimizer calibrates insulin sensitivity, gastric emptying, hepatic output, and subcutaneous absorption against your real history, then simulates your ODEs to discover emergent CF and ICR.
                      </p>

                      {/* Highlight Cards: Model-Discovered CF and ICR */}
                      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: '0.85rem', marginBottom: '1rem' }}>
                        <div className="stat-card highlight" style={{ background: 'var(--bg-surface)' }}>
                          <span className="stat-label">Discovered Correction Factor (CF)</span>
                          <div className="stat-value" style={{ fontSize: '1.75rem', margin: '0.3rem 0', color: 'var(--accent-primary)' }}>
                            ~{Math.round(physiologyData.discovered_cf || 0)} mg/dL / U
                          </div>
                          <div className="tabular-nums" style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            Expected 5h glucose drop per 1U bolus (Peak action ~{physiologyData.peak_action_min || 60} min).
                          </div>
                        </div>

                        <div className="stat-card" style={{ background: 'var(--bg-surface)', borderColor: 'var(--status-info-border)' }}>
                          <span className="stat-label">Discovered Carb Ratio (ICR)</span>
                          <div className="stat-value" style={{ fontSize: '1.75rem', margin: '0.3rem 0', color: 'var(--status-info)' }}>
                            1 : {Math.round(physiologyData.discovered_icr || 0)}g
                          </div>
                          <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            Grams of carbohydrate covered cleanly by 1U rapid insulin over 5 hours.
                          </div>
                        </div>
                      </div>

                      {(() => {
                        const describeMult = (val: number, lowText: string, highText: string) =>
                          val >= 0.98 && val <= 1.02
                            ? 'At physiological baseline.'
                            : val > 1.02
                              ? highText
                              : lowText;
                        const ktrVal = physiologyData.ktr_multiplier ?? 1.0;
                        const bioVal = physiologyData.carb_bioavailability_multiplier ?? 1.0;
                        const km0Val = physiologyData.km0_multiplier ?? 1.0;
                        return (
                          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(210px, 1fr))', gap: '0.75rem' }}>
                            <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                              <span className="stat-label">Insulin Sensitivity</span>
                              <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{physiologyData.insulin_sensitivity_multiplier.toFixed(2)}x</div>
                              <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                                {describeMult(physiologyData.insulin_sensitivity_multiplier, 'More resistant to insulin than average.', 'More sensitive to insulin than average.')}
                              </div>
                            </div>

                            <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                              <span className="stat-label">Gastric Emptying</span>
                              <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{physiologyData.gastric_emptying_multiplier.toFixed(2)}x</div>
                              <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                                {describeMult(physiologyData.gastric_emptying_multiplier, 'Digestion and carb absorption slower than average.', 'Digestion and carb absorption faster than average.')}
                              </div>
                            </div>

                            <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                              <span className="stat-label">Hepatic EGP (Liver)</span>
                              <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{physiologyData.egp_multiplier.toFixed(2)}x</div>
                              <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                                {describeMult(physiologyData.egp_multiplier, 'Lower baseline liver glucose output than average.', 'Higher baseline liver glucose output than average.')}
                              </div>
                            </div>

                            <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                              <span className="stat-label">SubQ Absorption (Ktr)</span>
                              <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{ktrVal.toFixed(2)}x</div>
                              <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                                {describeMult(ktrVal, 'Subcutaneous insulin absorbs more slowly into plasma.', 'Subcutaneous insulin enters circulation faster than average.')}
                              </div>
                            </div>

                            <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                              <span className="stat-label">Carb Bioavailability</span>
                              <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{bioVal.toFixed(2)}x</div>
                              <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                                {describeMult(bioVal, 'Carbs have a weaker glycemic impact than average.', 'Carbs have a stronger glycemic impact than average.')}
                              </div>
                            </div>

                            <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                              <span className="stat-label">Glucose Disposal (Km0)</span>
                              <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{km0Val.toFixed(2)}x</div>
                              <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                                {describeMult(km0Val, 'Cells dispose of glucose more efficiently at normal ranges.', 'Cells dispose of glucose less efficiently at normal ranges.')}
                              </div>
                            </div>
                          </div>
                        );
                      })()}

                      {/* Coherence Gauge */}
                      {physiologyData.coherence && (() => {
                        const coh = physiologyData.coherence;
                        const score = coh.score;
                        const gaugeColor = score >= 85 ? 'var(--status-ok)' : score >= 65 ? 'var(--status-warn)' : 'var(--status-crit)';
                        const radius = 54;
                        const circumference = 2 * Math.PI * radius;
                        const progress = (score / 100) * circumference;
                        return (
                          <div style={{ marginTop: '1.25rem', paddingTop: '1.15rem', borderTop: '1px solid var(--border-subtle)' }}>
                            <h4 style={{ fontSize: '0.95rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)', marginBottom: '0.85rem', display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
                              <Activity size={16} style={{ color: gaugeColor }} />
                              Model Coherence
                            </h4>
                            <div style={{ display: 'flex', alignItems: 'center', gap: '1.5rem' }}>
                              <div style={{ position: 'relative', width: '106px', height: '106px', flexShrink: 0 }}>
                                <svg width="106" height="106" viewBox="0 0 130 130" style={{ transform: 'rotate(-90deg)' }}>
                                  <circle cx="65" cy="65" r={radius} fill="none" stroke="var(--border-subtle)" strokeWidth="8" />
                                  <circle cx="65" cy="65" r={radius} fill="none" stroke={gaugeColor} strokeWidth="8" strokeLinecap="round" strokeDasharray={`${progress} ${circumference}`} style={{ transition: 'stroke-dasharray 0.6s ease-out' }} />
                                </svg>
                                <div style={{ position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%, -50%)', textAlign: 'center' }}>
                                  <div className="tabular-nums" style={{ fontSize: '1.45rem', fontWeight: 700, color: gaugeColor, fontFamily: 'var(--font-mono)' }}>{score.toFixed(0)}</div>
                                  <div style={{ fontSize: '0.62rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.05em' }}>/ 100</div>
                                </div>
                              </div>
                              <div style={{ flex: 1 }}>
                                <div style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', padding: '0.2rem 0.65rem', borderRadius: '999px', background: 'var(--bg-surface)', border: '1px solid var(--border-subtle)', color: gaugeColor, fontSize: '0.76rem', fontWeight: 700, marginBottom: '0.45rem' }}>
                                  {coh.rating}
                                </div>
                                <p style={{ color: 'var(--text-muted)', fontSize: '0.82rem', lineHeight: 1.5, margin: 0 }}>
                                  {score >= 85 ? 'All identified parameters are within clinically expected ranges. The model is physiologically plausible.' : score >= 65 ? 'Some parameters have drifted from clinical norms. Predictions remain usable but may lose accuracy in edge cases.' : 'Multiple parameters have diverged significantly from expected values. Model predictions may be unreliable.'}
                                </p>
                              </div>
                            </div>

                            {coh.flags && coh.flags.length > 0 && (
                              <div style={{ marginTop: '0.85rem', display: 'flex', flexDirection: 'column', gap: '0.45rem' }}>
                                {coh.flags.map((flag) => (
                                  <div key={flag.name} style={{ padding: '0.65rem 0.85rem', borderRadius: '8px', background: flag.severity === 'critical' ? 'var(--status-crit-soft)' : 'var(--status-warn-soft)', border: `1px solid ${flag.severity === 'critical' ? 'var(--status-crit-border)' : 'var(--status-warn-border)'}`, fontSize: '0.8rem' }}>
                                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginBottom: '0.2rem' }}>
                                      <span style={{ fontWeight: 700, color: flag.severity === 'critical' ? 'var(--status-crit-text)' : 'var(--status-warn)', textTransform: 'uppercase', fontSize: '0.68rem', letterSpacing: '0.04em' }}>{flag.severity}</span>
                                      <span style={{ color: 'var(--text-main)', fontWeight: 600 }}>{flag.name}</span>
                                    </div>
                                    <div style={{ color: 'var(--text-secondary)', lineHeight: 1.4 }}>{flag.note}</div>
                                  </div>
                                ))}
                              </div>
                            )}
                          </div>
                        );
                      })()}
                    </div>
                  </div>

                  {/* Right Column: Clinical Parameters */}
                  <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
                    <form onSubmit={handleSaveClinicalSettings} className="inset-panel" style={{ padding: '1.25rem' }}>
                      {(() => {
                        const isClinicalDirty = hasClinicalSettingsChanges(clinicalDraft, clinicalSettings);
                        const validation = validateClinicalSettingsDraft(clinicalDraft);
                        const previewICR = parsePositiveClinicalDraftField(clinicalDraft.icr) ?? clinicalSettings.icr;
                        const previewCF = parsePositiveClinicalDraftField(clinicalDraft.cf) ?? clinicalSettings.cf;

                        return (
                          <>
                            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: '0.6rem', flexWrap: 'wrap', marginBottom: '0.4rem' }}>
                              <h3 style={{ fontSize: '1.1rem', margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)', display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
                                <BookOpen size={18} style={{ color: 'var(--accent-primary)' }} />
                                Clinical Parameters
                              </h3>
                              {isClinicalDirty ? (
                                <span style={{ padding: '0.18rem 0.55rem', borderRadius: '999px', fontSize: '0.72rem', fontWeight: 700, background: 'var(--status-warn-soft)', border: '1px solid var(--status-warn-border)', color: 'var(--status-warn)' }}>
                                  Unsaved changes
                                </span>
                              ) : clinicalSavedNotice ? (
                                <span style={{ padding: '0.18rem 0.55rem', borderRadius: '999px', fontSize: '0.72rem', fontWeight: 700, background: 'var(--status-ok-soft)', border: '1px solid var(--status-ok-border)', color: 'var(--status-ok)' }}>
                                  Saved
                                </span>
                              ) : null}
                            </div>
                            <p style={{ color: 'var(--text-muted)', fontSize: '0.84rem', marginBottom: '1.15rem', lineHeight: 1.5 }}>
                              Your established clinical settings used for reference alongside model predictions and on the Endo Report.
                            </p>

                            <div style={{ display: 'flex', flexDirection: 'column', gap: '1.05rem' }}>
                              <div className="input-group" style={{ marginBottom: 0 }}>
                                <label htmlFor="clinical-icr">Insulin-to-Carb Ratio (ICR)</label>
                                <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                                  <input
                                    id="clinical-icr"
                                    type="number"
                                    step="0.5"
                                    min="1"
                                    max="100"
                                    value={clinicalDraft.icr}
                                    style={{ width: '96px', background: 'var(--bg-surface)' }}
                                    onChange={(e) => {
                                      setClinicalDraft(prev => ({ ...prev, icr: e.target.value }));
                                      setClinicalSaveError(null);
                                      setClinicalSavedNotice(false);
                                    }}
                                  />
                                  <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                                    g/U (1U covers {previewICR}g carbs)
                                  </span>
                                </div>
                              </div>

                              <div className="input-group" style={{ marginBottom: 0 }}>
                                <label htmlFor="clinical-cf">Correction Factor (ISF)</label>
                                <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                                  <input
                                    id="clinical-cf"
                                    type="number"
                                    step="1"
                                    min="1"
                                    max="400"
                                    value={clinicalDraft.cf}
                                    style={{ width: '96px', background: 'var(--bg-surface)' }}
                                    onChange={(e) => {
                                      setClinicalDraft(prev => ({ ...prev, cf: e.target.value }));
                                      setClinicalSaveError(null);
                                      setClinicalSavedNotice(false);
                                    }}
                                  />
                                  <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                                    mg/dL/U (1U drops BG by {previewCF} mg/dL)
                                  </span>
                                </div>
                              </div>

                              <div className="input-group" style={{ marginBottom: 0 }}>
                                <label htmlFor="clinical-target-bg">Target Glucose</label>
                                <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                                  <input
                                    id="clinical-target-bg"
                                    type="number"
                                    step="5"
                                    min="70"
                                    max="180"
                                    value={clinicalDraft.target_bg}
                                    style={{ width: '96px', background: 'var(--bg-surface)' }}
                                    onChange={(e) => {
                                      setClinicalDraft(prev => ({ ...prev, target_bg: e.target.value }));
                                      setClinicalSaveError(null);
                                      setClinicalSavedNotice(false);
                                    }}
                                  />
                                  <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                                    mg/dL (optimal steady-state target)
                                  </span>
                                </div>
                              </div>
                            </div>

                            {(!validation.valid || clinicalSaveError) && (
                              <div
                                role="alert"
                                style={{
                                  marginTop: '0.95rem',
                                  padding: '0.6rem 0.75rem',
                                  borderRadius: '8px',
                                  background: 'var(--status-crit-soft)',
                                  border: '1px solid var(--status-crit-border)',
                                  color: 'var(--status-crit-text)',
                                  fontSize: '0.8rem',
                                  fontWeight: 600,
                                }}
                              >
                                {clinicalSaveError || (!validation.valid ? validation.error : '')}
                              </div>
                            )}

                            <div style={{ display: 'flex', alignItems: 'center', gap: '0.65rem', flexWrap: 'wrap', marginTop: '1.15rem' }}>
                              <button
                                type="submit"
                                className="btn-primary"
                                disabled={!isClinicalDirty || !validation.valid || isSavingClinicalSettings}
                              >
                                {isSavingClinicalSettings ? 'Saving...' : 'Save Parameters'}
                              </button>
                              {isClinicalDirty && (
                                <button
                                  type="button"
                                  className="btn-secondary"
                                  onClick={handleResetClinicalSettings}
                                  disabled={isSavingClinicalSettings}
                                >
                                  Reset
                                </button>
                              )}
                            </div>
                          </>
                        );
                      })()}
                    </form>
                  </div>
                </div>
              )}
            </div>
          ) : activeTab === 'residuals' ? (
            <EnKFResidualsTab showNotification={showNotification} />
          ) : activeTab === 'counterfactual' ? (
            <CounterfactualTab showNotification={showNotification} />
          ) : activeTab === 'casestudies' ? (
            <CaseStudiesTab theme={theme} />
          ) : activeTab === 'ablation' ? (
            <AblationTab />
          ) : activeTab === 'report' ? (
            <EndoReportTab theme={theme} />
          ) : isLoading ? (
            <SimsLoadingScreen />
          ) : results ? (
            <OptimizeResultsPanel
              results={results}
              parsedSchedule={parsedSchedule}
              executeOverride={executeOverride}
              setExecuteOverride={setExecuteOverride}
              formData={formData}
              optimizeMealComponents={resolvedMealComponents}
              mealInputsValid={mealBuilderValid}
              foods={foods}
              syncStatus={syncStatus}
              logbookSaving={logbookSaving}
              setLogbookSaving={setLogbookSaving}
              chartData={chartData}
              currentState={currentState}
              currentTimeIndex={currentTimeIndex}
              setCurrentTimeIndex={setCurrentTimeIndex}
              isPlaying={isPlaying}
              togglePlayback={togglePlayback}
              setIsPlaying={setIsPlaying}
              playbackSpeed={playbackSpeed}
              setPlaybackSpeed={setPlaybackSpeed}
              layoutView={layoutView}
              setLayoutView={setLayoutView}
              diagramMode={diagramMode}
              setDiagramMode={setDiagramMode}
              theme={theme}
              renderDiagram={() => (
                <PhysiologicalDiagram
                  state={currentState!}
                  theme={theme}
                  mode={diagramMode}
                  infusionSite={formData.infusion_site}
                  modelType={results.model_type || formData.model_type}
                  isAnimating={isPlaying && isFlowVisible}
                />
              )}
              showNotification={showNotification}
              onPlanExecuted={handlePlanExecuted}
            />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', color: 'var(--text-muted)' }}>
              <TrendingUp size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
              <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)' }}>Awaiting Physiological Data</h2>
              <p>Execute optimizer to view predictive trajectories.</p>
            </div>
          )}
        </main>
      </div>

      {isSimulationSettingsOpen && (
        <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && setIsSimulationSettingsOpen(false)}>
          <div className="modal-content" style={{ maxWidth: '480px' }}>
            <div className="modal-header">
              <h2>Simulation Settings</h2>
              <button type="button" onClick={() => setIsSimulationSettingsOpen(false)} className="modal-close"><X size={18} /></button>
            </div>

            <div className="controls-form">
              <div className="input-group">
                <label>Infusion Site</label>
                <select name="infusion_site" value={formData.infusion_site} onChange={handleInputChange}>
                  <option value="Abdomen">Abdomen</option>
                  <option value="Arm">Arm</option>
                  <option value="Leg">Leg / Buttocks</option>
                </select>
              </div>
              <div className="input-group">
                <label>Model Selection</label>
                <select name="model_type" value={formData.model_type} onChange={handleInputChange}>
                  <option value="stubbington">Stubbington-Padova</option>
                  <option value="uva_padova_baseline">UVA/Padova — Dalla Man (2014)</option>
                  <option value="hovorka">Hovorka (2004)</option>
                </select>
              </div>
              <div className="input-group" style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' }}>
                <label style={{ margin: 0 }}>Manual Simulation Mode</label>
                <input
                  type="checkbox"
                  name="simulate_only"
                  checked={formData.simulate_only}
                  onChange={handleInputChange}
                  style={{ width: 'auto' }}
                />
              </div>
              {formData.simulate_only && (
                <div className="input-group">
                  <label style={{ color: 'var(--status-warn)' }}>Manual Insulin (Units)</label>
                  <input type="number" name="manual_bolus" value={formData.manual_bolus} onChange={handleInputChange} step="0.1" style={{ borderColor: 'var(--status-warn-border)' }} />
                </div>
              )}
              <div className="input-group" style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' }}>
                <label style={{ margin: 0 }}>Enable LSTM Predictions</label>
                <input
                  type="checkbox"
                  name="enable_lstm"
                  checked={formData.enable_lstm}
                  onChange={handleInputChange}
                  style={{ width: 'auto' }}
                />
              </div>
            </div>

            <div style={{ marginTop: '1.5rem', display: 'flex', justifyContent: 'flex-end' }}>
              <button type="button" className="primary" onClick={() => setIsSimulationSettingsOpen(false)}>Done</button>
            </div>
          </div>
        </div>
      )}

      {notification && (
        <div className="notification" style={{ borderColor: notification.type === 'error' ? 'var(--status-crit-border)' : 'var(--accent-primary-border)' }}>
          <Zap size={18} color={notification.type === 'error' ? 'var(--status-crit)' : 'var(--accent-primary)'} />
          <span>{notification.message}</span>
        </div>
      )}

      {editingEvent && (
        <EventEditModal
          event={editingEvent}
          onClose={() => setEditingEvent(null)}
          onSaved={handleEventsMutated}
          showNotification={showNotification}
        />
      )}
      {deletingEvent && (
        <EventDeleteConfirmModal
          event={deletingEvent}
          onClose={() => setDeletingEvent(null)}
          onDeleted={handleEventsMutated}
          showNotification={showNotification}
        />
      )}

      {isFastAddModalOpen && (
        <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && setIsFastAddModalOpen(false)}>
          <div className="modal-content" style={{ width: '95%', maxWidth: '880px' }}>
            <div className="modal-header" style={{ borderBottom: '1px solid var(--border-subtle)', paddingBottom: '0.85rem' }}>
              <h2>Fast Add Menu</h2>
              <button type="button" onClick={() => setIsFastAddModalOpen(false)} className="modal-close"><X size={18} /></button>
            </div>

            <div style={{ marginBottom: '1.25rem' }}>
              <input
                type="text"
                placeholder="Search foods or categories..."
                value={fastAddSearchQuery}
                onChange={e => setFastAddSearchQuery(e.target.value)}
                style={{ width: '100%', padding: '0.65rem 0.85rem', borderRadius: '9px', border: '1px solid var(--border-subtle)', background: 'var(--bg-inset)', color: 'var(--text-main)', fontSize: '0.92rem' }}
              />
            </div>

            {foods.length === 0 ? (
              <p style={{ color: 'var(--text-muted)', textAlign: 'center', padding: '2rem' }}>No foods in library. Add foods using the Food Library button first.</p>
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem' }}>
                {Object.entries(foods.filter(f => f.name.toLowerCase().includes(fastAddSearchQuery.toLowerCase()) || f.category.toLowerCase().includes(fastAddSearchQuery.toLowerCase())).reduce((acc, f) => {
                  const cat = f.category || 'Uncategorized';
                  if (!acc[cat]) acc[cat] = [];
                  acc[cat].push(f);
                  return acc;
                }, {} as Record<string, FoodItem[]>)).sort((a, b) => a[0].localeCompare(b[0])).map(([category, catFoods]) => (
                  <div key={category}>
                    <h3 style={{ margin: '0 0 0.75rem 0', color: 'var(--text-main)', fontSize: '0.95rem', fontFamily: 'var(--font-title)', borderBottom: '1px solid var(--border-subtle)', paddingBottom: '0.4rem' }}>{category}</h3>
                    <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(240px, 1fr))', gap: '0.75rem' }}>
                      {catFoods.map(f => (
                        <button
                          key={f.id}
                          type="button"
                          className="fast-add-food-btn"
                          onClick={() => {
                            if (modalContext === 'log') {
                              setMealComponents(prev => [...prev, { foodId: f.id, servings: 1 }]);
                            } else {
                              addMealBuilderRow(f.id);
                            }
                            showNotification(`Added ${f.name} to meal`, 'success');
                          }}
                        >
                          <span style={{ fontWeight: 700, color: 'var(--text-main)', fontSize: '0.94rem' }}>{f.name}{f.gi_tier && (() => { const tier = GI_TIERS.find(t => t.value === f.gi_tier); return tier ? <span style={{ marginLeft: '0.4rem', fontSize: '0.78rem' }} title={tier.label}>{tier.badge}</span> : null; })()}</span>
                          <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)' }}>{f.serving_desc}</span>
                          <div className="tabular-nums" style={{ display: 'flex', gap: '0.5rem', marginTop: '0.35rem', fontSize: '0.78rem', width: '100%', justifyContent: 'space-between' }}>
                            <span style={{ color: 'var(--accent-primary)', fontWeight: 600 }}>C: {f.carbs_g}g</span>
                            <span style={{ color: 'var(--text-muted)' }}>P: {f.protein_g}g</span>
                            <span style={{ color: 'var(--text-muted)' }}>Fib: {f.fiber_g}g</span>
                            <span style={{ color: 'var(--text-muted)' }}>F: {f.fat_g}g</span>
                          </div>
                        </button>
                      ))}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

export default App;
