import React, { useState, useEffect, useMemo } from 'react';
import { ComposedChart, Area, Bar, Line, Scatter, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine, ReferenceArea } from 'recharts';
import { Moon, Sun, Zap, Coffee, Syringe, Activity, TrendingUp, Clock, BookOpen, LayoutDashboard, Layers, Pill, FlaskConical, FileText, AlertTriangle, CheckCircle2, RefreshCw, X, ChevronDown, ChevronRight } from 'lucide-react';
import DashboardTab from './components/tabs/DashboardTab';
import TrendsTab from './components/tabs/TrendsTab';
import CaseStudiesTab from './components/tabs/CaseStudiesTab';
import AblationTab from './components/tabs/AblationTab';
import EndoReportTab from './components/tabs/EndoReportTab';
import { triggerPhysiologyCalibration, fetchSyncStatus } from './api';
import type { SyncStatusResponse, HistoricalData, EditableEvent, CurrentStateResponse, DoseSchedule } from './types';
import { EventEditModal, EventDeleteConfirmModal } from './components/modals/EventEditModal';
import { EventLogTable } from './components/shared/EventLogTable';
import './index.css';

interface FoodItem {
  id: number;
  name: string;
  category: string;
  serving_desc: string;
  carbs_g: number;
  fat_g: number;
  protein_g: number;
  sugar_g: number;
  fiber_g: number;
  gi_tier: string;
  glycemic_index: number;
}

const GI_TIERS = [
  { value: '', label: 'Auto (from macros)', badge: '🔄', color: 'var(--text-muted)' },
  { value: 'rapid', label: '⚡ Rapid (GI 85+)', badge: '⚡', color: '#ef4444', examples: 'Glucose tabs, juice, white bread, instant rice, Gatorade, candy, jelly beans' },
  { value: 'fast', label: '🔥 Fast (GI 65-84)', badge: '🔥', color: '#f59e0b', examples: 'White rice, potato, cornflakes, crackers, pizza dough, bagels, waffles, pretzels' },
  { value: 'medium', label: '⚖️ Medium (GI 45-64)', badge: '⚖️', color: '#10b981', examples: 'Pasta, oatmeal, banana, whole wheat bread, sweet potato, ice cream, mango, pineapple' },
  { value: 'slow', label: '🐢 Slow (GI 30-44)', badge: '🐢', color: '#0ea5e9', examples: 'Lentils, black beans, chickpeas, apples, oranges, pears, milk, yogurt, carrots' },
  { value: 'very_slow', label: '🪨 Very Slow (GI <30)', badge: '🪨', color: '#8b5cf6', examples: 'Nuts, seeds, hummus, broccoli, avocado, cheese, eggs, meat, leafy greens' },
];

const giTierToIndex = (tier: string): number => {
  switch (tier) {
    case 'rapid': return 90;
    case 'fast': return 75;
    case 'medium': return 55;
    case 'slow': return 37;
    case 'very_slow': return 22;
    default: return 0;
  }
};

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
const PhysiologicalDiagram = ({ state, theme, mode = 'anatomical', infusionSite = 'Abdomen', modelType = 'stubbington' }: { state: TrajectoryState, theme: string, mode?: 'anatomical' | 'technical', infusionSite?: string, modelType?: string }) => {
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

        <svg viewBox="0 0 800 350" width="100%" height="100%" style={{ display: 'block' }}>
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
                {state.subq_1 > 0.1 && (
                  <circle cx={siteCoords.s1.x} cy={siteCoords.s1.y} r="2" fill={insulinColor} filter="url(#glow)">
                    <animate attributeName="cx" values={`${siteCoords.s1.x};400`} dur="1.5s" repeatCount="indefinite" />
                    <animate attributeName="cy" values={`${siteCoords.s1.y};120`} dur="1.5s" repeatCount="indefinite" />
                  </circle>
                )}
                {state.subq_2 > 0.1 && (
                  <circle cx={siteCoords.s2.x} cy={siteCoords.s2.y} r="2" fill={insulinColor} filter="url(#glow)">
                    <animate attributeName="cx" values={`${siteCoords.s2.x};400`} dur="2s" repeatCount="indefinite" />
                    <animate attributeName="cy" values={`${siteCoords.s2.y};120`} dur="2s" repeatCount="indefinite" />
                  </circle>
                )}

                {/* Flow from Stomach to Intestine to Blood */}
                {state.gut_stomach > 1 && (
                  <circle cx="405" cy="145" r="2" fill={liquidColor} filter="url(#glow)">
                    <animate attributeName="cx" values="405;400" dur="1s" repeatCount="indefinite" />
                    <animate attributeName="cy" values="145;185" dur="1s" repeatCount="indefinite" />
                  </circle>
                )}
                {state.gut_intestine > 1 && (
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
};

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

  useEffect(() => {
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
  }, []);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', color: 'var(--text-muted)' }}>
      <div className="loader-spinner"></div>
      <style>{`
        @keyframes spin { 0% { transform: rotate(0deg); } 100% { transform: rotate(360deg); } }
        @keyframes fade { 0% { opacity: 0; } 10% { opacity: 1; } 90% { opacity: 1; } 100% { opacity: 0; } }
        .loader-spinner { margin-bottom: 2rem; width: 60px; height: 60px; border: 4px solid rgba(255,255,255,0.05); border-top: 4px solid var(--accent-cyan); border-radius: 50%; animation: spin 1s cubic-bezier(0.4, 0, 0.2, 1) infinite; }
        .sims-main-text { fontFamily: var(--font-title); color: var(--text-main); fontSize: 1.75rem; animation: fade 2.8s infinite; text-align: center; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 90vw; }
        .sims-sub-text { marginTop: 0.5rem; animation: fade 1.4s infinite; text-align: center; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 90vw; }
      `}</style>
      <h2 className="sims-main-text">{mainText}</h2>
      <p className="sims-sub-text">{subText}</p>
    </div>
  );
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
    <div className="top-row" style={{ marginBottom: '1.5rem' }}>
      <div className="result-cards" style={{ flex: 1, marginBottom: 0, gridTemplateColumns: 'repeat(auto-fit, minmax(130px, 1fr))' }}>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(16, 185, 129, 0.12), transparent)', borderColor: 'var(--accent-emerald)' }} title="Time In Range (70-180 mg/dL). Goal: >70%">
          <span className="stat-label">Time In Range</span>
          <div className="stat-value">{tir.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(239, 68, 68, 0.12), transparent)', borderColor: 'rgba(239, 68, 68, 0.4)' }} title="Time Below Range (<70 mg/dL). Goal: <4%">
          <span className="stat-label">Time Below</span>
          <div className="stat-value" style={{ color: tbr > 4 ? '#ef4444' : undefined }}>{tbr.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(245, 158, 11, 0.12), transparent)', borderColor: 'var(--accent-secondary)' }} title="Time Above Range (>180 mg/dL). Goal: <25%">
          <span className="stat-label">Time Above</span>
          <div className="stat-value" style={{ color: tar > 25 ? 'var(--accent-secondary)' : undefined }}>{tar.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card highlight" title="Average Glucose">
          <span className="stat-label">Average BG</span>
          <div className="stat-value">{avgBg.toFixed(0)} <span style={{ fontSize: '1rem' }}>mg/dL</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(14, 165, 233, 0.1), transparent)', borderColor: 'var(--accent-tertiary)' }} title="Glucose Management Indicator (eA1C)">
          <span className="stat-label">GMI (eA1C)</span>
          <div className="stat-value">{gmi.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(139, 92, 246, 0.1), transparent)', borderColor: 'rgba(139, 92, 246, 0.4)' }} title="Coefficient of Variation (Glycemic Variability). Goal: <36%">
          <span className="stat-label">Variability (CV)</span>
          <div className="stat-value" style={{ color: cv > 36 ? '#8b5cf6' : undefined }}>{cv.toFixed(1)}<span style={{ fontSize: '1rem' }}>%</span></div>
        </div>
      </div>
    </div>
  );
};

const LogbookChart = ({ prediction, createdAt }: { prediction: number[], createdAt: string }) => {
  const [chartData, setChartData] = useState<any[]>([]);

  useEffect(() => {
    // Build prediction data
    const data: any[] = prediction.map((bg, i) => ({ time: i * 5, predicted: bg }));

    // Fetch actual CGM
    const dur = prediction.length * 5;
    fetch(`http://localhost:8080/api/cgm?start=${encodeURIComponent(createdAt)}&duration=${dur}`)
      .then(r => r.json())
      .then((cgm: any[]) => {
        // Merge CGM into nearest 5-min slots
        if (cgm && cgm.length > 0) {
          cgm.forEach((pt: any) => {
            const slot = Math.round(pt.min / 5) * 5;
            const idx = data.findIndex(d => d.time === slot);
            if (idx >= 0) {
              data[idx].actual = pt.value;
            }
          });
        }
        setChartData([...data]);
      })
      .catch(() => setChartData(data));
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
          formatter={(value: any, name: any) => [`${Number(value).toFixed(0)} mg/dL`, name === 'predicted' ? 'Predicted' : 'Actual']}
          labelFormatter={(label) => `T+${label} min`}
        />
        <ReferenceLine y={70} stroke="rgba(239,68,68,0.4)" strokeDasharray="3 3" />
        <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="3 3" />
        <Line type="monotone" dataKey="predicted" stroke="var(--accent-cyan)" strokeWidth={1.5} dot={false} name="predicted" />
        <Line type="monotone" dataKey="actual" stroke="rgba(255,255,255,0.7)" strokeWidth={1.5} strokeDasharray="4 3" dot={false} name="actual" connectNulls={false} />
      </ComposedChart>
    </ResponsiveContainer>
  );
};

function App() {
  const [theme, setTheme] = useState('dark');
  const [formData, setFormData] = useState({
    name: '',
    weight: 81.87,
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
  const [chartData, setChartData] = useState<any[]>([]);
  const [isLoading, setIsLoading] = useState(false);
  const [activeTab, setActiveTab] = useState<'dashboard' | 'optimize' | 'log' | 'history' | 'trends' | 'leaderboard' | 'physiology' | 'logbook' | 'casestudies' | 'ablation' | 'report'>('dashboard');
  const [logbookEntries, setLogbookEntries] = useState<any[]>([]);
  const [logbookSaving, setLogbookSaving] = useState(false);
  const [logbookEditId, setLogbookEditId] = useState<number | null>(null);
  const [logbookEditData, setLogbookEditData] = useState({ actual_dose: '', user_notes: '', outcome_notes: '', user_action: '' });
  const [logType, setLogType] = useState<'meal' | 'insulin' | 'medication' | 'site_change' | 'sensor_change'>('meal');
  const [logFormData, setLogFormData] = useState({
    name: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0,
    units: 0, type: 'rapid', duration_min: 0, location: 'Abdomen', notes: ''
  });
  const [notification, setNotification] = useState<{ message: string, type: 'success' | 'error' } | null>(null);

  // History State
  const [historyData, setHistoryData] = useState<HistoricalData | null>(null);
  const [historyHours, setHistoryHours] = useState<number>(24);
  const [isHistoryLoading, setIsHistoryLoading] = useState(false);
  const [dataVersion, setDataVersion] = useState(0);
  const [editingEvent, setEditingEvent] = useState<EditableEvent | null>(null);
  const [deletingEvent, setDeletingEvent] = useState<EditableEvent | null>(null);

  // Food Library State
  const [foods, setFoods] = useState<FoodItem[]>([]);
  const [, setMealComponents] = useState<MealComponent[]>([]);
  const [optimizeMealComponents, setOptimizeMealComponents] = useState<MealComponent[]>([]);
  const [manualMacrosOpen, setManualMacrosOpen] = useState(true);
  const [modalContext, setModalContext] = useState<'log' | 'optimize'>('log');
  const [isFoodLibraryModalOpen, setIsFoodLibraryModalOpen] = useState(false);
  const [isFastAddModalOpen, setIsFastAddModalOpen] = useState(false);
  const [isSimulationSettingsOpen, setIsSimulationSettingsOpen] = useState(false);

  useEffect(() => {
    setManualMacrosOpen(optimizeMealComponents.length === 0);
  }, [optimizeMealComponents.length]);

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

  useEffect(() => {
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
  }, [results, parsedSchedule]);
  const [editingFoodId, setEditingFoodId] = useState<number | null>(null);
  const [foodSearchQuery, setFoodSearchQuery] = useState('');
  const [fastAddSearchQuery, setFastAddSearchQuery] = useState('');
  const [newFoodForm, setNewFoodForm] = useState({
    name: '', category: 'Uncategorized', serving_desc: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0, gi_tier: '', glycemic_index: 0
  });

  // Leaderboard State
  const [leaderboardData, setLeaderboardData] = useState<any[] | null>(null);
  const [leaderboardActuals, setLeaderboardActuals] = useState<number[]>([]);
  const [selectedLeaderboardModel, setSelectedLeaderboardModel] = useState<string | null>(null);
  const [isLeaderboardLoading, setIsLeaderboardLoading] = useState(false);
  const [evalHours, setEvalHours] = useState(6);
  const [leaderboardSortBy, setLeaderboardSortBy] = useState<'blended' | 'rmse' | 'correlation'>('blended');

  // Physiology State
  const [physiologyData, setPhysiologyData] = useState<any>(null);
  const [isPhysiologyLoading, setIsPhysiologyLoading] = useState(false);

  // Sync Health Notification State
  const [syncStatus, setSyncStatus] = useState<SyncStatusResponse | null>(null);
  const [showSyncPopover, setShowSyncPopover] = useState(false);
  const [dismissedAlertKey, setDismissedAlertKey] = useState<string>('');

  const loadSyncStatus = async () => {
    try {
      const s = await fetchSyncStatus();
      setSyncStatus(s);
    } catch {
      // Ignore transient network errors when backend is restarting
    }
  };

  useEffect(() => {
    loadSyncStatus();
    const timer = setInterval(loadSyncStatus, 60000);
    return () => clearInterval(timer);
  }, []);
  const [isCalibrating, setIsCalibrating] = useState(false);
  const [calibrationStatus, setCalibrationStatus] = useState<string | null>(null);

  // Clinical Settings State (ICR, CF, Target BG)
  const [clinicalSettings, setClinicalSettings] = useState({ icr: 10, cf: 40, target_bg: 110 });

  const loadClinicalSettings = async () => {
    try {
      const res = await fetch('/api/settings');
      if (res.ok) {
        const data = await res.json();
        setClinicalSettings(data);
      }
    } catch (e) { /* silent */ }
  };

  const saveClinicalSettings = async () => {
    try {
      await fetch('/api/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(clinicalSettings)
      });
    } catch (e) { /* silent */ }
  };

  // Meals State
  const [mealsList, setMealsList] = useState<any[]>([]);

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

  const fetchForecastBand = async () => {
    try {
      const res = await fetch('http://localhost:8080/api/predictions/past');
      if (res.ok) {
        const data = await res.json();
        return data.forecast_band || [];
      }
    } catch (e) {
      console.error(e);
    }
    return [];
  };

  const loadHistoricalRecords = async (hours = historyHours) => {
    setIsHistoryLoading(true);
    try {
      const res = await fetch(`http://localhost:8080/api/history?hours=${hours}`);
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
  };

  const handleEventsMutated = async (_updatedState?: CurrentStateResponse) => {
    setDataVersion((v) => v + 1);
    await Promise.all([
      loadHistoricalRecords(historyHours),
      fetchMeals(),
      loadSyncStatus(),
    ]);
  };

  const loadFoods = async () => {
    try {
      const res = await fetch('http://localhost:8080/api/foods');
      if (res.ok) {
        const data = await res.json();
        setFoods(data || []);
      }
    } catch (e) {
      console.error("Failed to load foods:", e);
    }
  };

  const handleCreateFood = async (e: React.FormEvent) => {
    e.preventDefault();
    try {
      const url = editingFoodId ? `http://localhost:8080/api/foods?id=${editingFoodId}` : 'http://localhost:8080/api/foods';
      const method = editingFoodId ? 'PUT' : 'POST';
      const res = await fetch(url, {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          ...newFoodForm,
          carbs_g: parseFloat(newFoodForm.carbs_g.toString()) || 0,
          fat_g: parseFloat(newFoodForm.fat_g.toString()) || 0,
          protein_g: parseFloat(newFoodForm.protein_g.toString()) || 0,
          sugar_g: parseFloat(newFoodForm.sugar_g.toString()) || 0,
          fiber_g: parseFloat(newFoodForm.fiber_g.toString()) || 0,
          glycemic_index: newFoodForm.gi_tier ? giTierToIndex(newFoodForm.gi_tier) : (newFoodForm.glycemic_index || 0),
        })
      });
      if (res.ok) {
        showNotification(editingFoodId ? "Food updated" : "Food added to library", "success");
        setNewFoodForm({ name: '', category: 'Uncategorized', serving_desc: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0, gi_tier: '', glycemic_index: 0 });
        setEditingFoodId(null);
        loadFoods();
      }
    } catch (e) {
      showNotification(editingFoodId ? "Failed to update food" : "Failed to add food", "error");
    }
  };

  const handleDeleteFood = async (id: number) => {
    try {
      const res = await fetch(`http://localhost:8080/api/foods?id=${id}`, { method: 'DELETE' });
      if (res.ok) {
        showNotification("Food deleted", "success");
        loadFoods();
      }
    } catch (e) {
      showNotification("Failed to delete food", "error");
    }
  };

  useEffect(() => {
    if (activeTab === 'history') {
      loadHistoricalRecords(historyHours);
    } else if (activeTab === 'leaderboard') {
      loadLeaderboard();
    } else if (activeTab === 'physiology') {
      loadClinicalSettings();
    }
  }, [activeTab, historyHours]);

  const preparedHistoryData = React.useMemo(() => {
    if (!historyData) return [];

    const dataMap = new Map<number, any>();

    historyData.bg_readings?.forEach(bg => {
      const ts = new Date(bg.timestamp).getTime();
      if (!dataMap.has(ts)) dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(ts).bg = bg.value;
    });

    historyData.meals?.forEach(m => {
      const ts = new Date(m.timestamp).getTime();
      // Round to near minute to group events slightly
      const roundedTs = Math.round(ts / 60000) * 60000;
      if (!dataMap.has(roundedTs)) dataMap.set(roundedTs, { timestampMs: roundedTs, time: new Date(roundedTs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(roundedTs).carbs = (dataMap.get(roundedTs).carbs || 0) + m.carbs_g;
    });

    historyData.insulin?.forEach(i => {
      const ts = new Date(i.timestamp).getTime();
      const roundedTs = Math.round(ts / 60000) * 60000;
      if (!dataMap.has(roundedTs)) dataMap.set(roundedTs, { timestampMs: roundedTs, time: new Date(roundedTs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(roundedTs).insulin = (dataMap.get(roundedTs).insulin || 0) + i.units;
    });

    // Merge activity (step counts)
    (historyData as any).activity?.forEach((a: any) => {
      const ts = new Date(a.timestamp).getTime();
      const roundedTs = Math.round(ts / 60000) * 60000;
      if (!dataMap.has(roundedTs)) dataMap.set(roundedTs, { timestampMs: roundedTs, time: new Date(roundedTs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
      dataMap.get(roundedTs).steps = (dataMap.get(roundedTs).steps || 0) + a.steps;
    });

    if (historyData.start_time && historyData.forecast_band) {
      const startMs = new Date(historyData.start_time).getTime();
      historyData.forecast_band.forEach((bucket, idx) => {
        if (bucket.mean > 0) {
          const ts = startMs + (idx * 5 * 60000);
          if (!dataMap.has(ts)) dataMap.set(ts, { timestampMs: ts, time: new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) });
          const entry = dataMap.get(ts);
          entry.pred_mean = bucket.mean;
          entry.pred_min = bucket.min > 0 ? bucket.min : bucket.mean;
          entry.pred_max = bucket.max > 0 ? bucket.max : bucket.mean;
        }
      });
    }

    const sorted = Array.from(dataMap.values()).sort((a, b) => a.timestampMs - b.timestampMs);
    return sorted;
  }, [historyData]);

  const handleInputChange = (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => {
    const { name, value, type } = e.target;
    if (type === 'checkbox') {
      const checked = (e.target as HTMLInputElement).checked;
      setFormData({ ...formData, [name]: checked });
    } else {
      setFormData({ ...formData, [name]: (name === 'infusion_site' || name === 'model_type') ? value : parseFloat(value) || 0 });
    }
  };

  useEffect(() => {
    loadFoods();
  }, []);

  const handleLogInputChange = (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => {
    const { name, value } = e.target;
    if (name === 'type' || name === 'name') {
      setLogFormData({ ...logFormData, [name]: value });
    } else {
      setLogFormData({ ...logFormData, [name]: parseFloat(value) || 0 });
    }
  };

  const handleLogSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    try {
      let endpoint: string;
      let body: any;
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

        if (optimizeMealComponents.length > 0) {
          finalCarbs = 0; finalFat = 0; finalProtein = 0; finalSugar = 0; finalFiber = 0;
          let giWeightedSum = 0;
          let carbsForGI = 0;
          optimizeMealComponents.forEach(mc => {
            const f = foods.find(x => x.id === mc.foodId);
            if (f) {
              finalCarbs += f.carbs_g * mc.servings;
              finalFat += f.fat_g * mc.servings;
              finalProtein += f.protein_g * mc.servings;
              finalSugar += f.sugar_g * mc.servings;
              finalFiber += f.fiber_g * mc.servings;
              const foodGI = f.glycemic_index || giTierToIndex(f.gi_tier || '');
              if (foodGI > 0 && f.carbs_g > 0) {
                giWeightedSum += foodGI * f.carbs_g * mc.servings;
                carbsForGI += f.carbs_g * mc.servings;
              }
            }
          });
          if (carbsForGI > 0) {
            finalGI = Math.round(giWeightedSum / carbsForGI);
          }
        }
        body = { name: formData.name || 'Unnamed Meal', carbs_g: finalCarbs, fat_g: finalFat, protein_g: finalProtein, sugar_g: finalSugar, fiber_g: finalFiber, glycemic_index: finalGI };
      } else if (logType === 'site_change') {
        endpoint = '/api/log/site_change';
        body = { location: logFormData.location || 'Abdomen', notes: logFormData.notes || '' };
      } else if (logType === 'sensor_change') {
        endpoint = '/api/log/sensor_change';
        body = { location: logFormData.location || 'Abdomen', notes: logFormData.notes || '' };
      } else {
        endpoint = '/api/log/insulin';
        body = { units: logFormData.units, type: logFormData.type, duration_min: logFormData.duration_min || 0 };
      }

      const res = await fetch(`http://localhost:8080${endpoint}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
      });

      if (res.ok) {
        showNotification(`${logType === 'site_change' ? 'Site Change' : logType === 'sensor_change' ? 'Sensor Change' : logType.charAt(0).toUpperCase() + logType.slice(1)} committed to history`, 'success');
        if (logType !== 'meal') {
          setLogFormData({ name: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0, units: 0, type: 'rapid', duration_min: 0, location: 'Abdomen', notes: '' });
        } else {
          setFormData({ ...formData, name: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0 });
          setOptimizeMealComponents([]);
        }
        if (results) {
          handleSimulate(new Event('submit') as any);
        }
        if (logType === 'meal') {
          fetchMeals();
        }
      } else {
        showNotification(`Failed to log ${logType}`, 'error');
      }
    } catch (e) {
      console.error(e);
      showNotification('Command connection lost', 'error');
    }
  };

  const fetchMeals = async () => {
    try {
      const res = await fetch('http://localhost:8080/api/meals');
      if (res.ok) {
        const data = await res.json();
        setMealsList(data || []);
      }
    } catch (e) {
      console.error(e);
    }
  };

  const mealToEditableEvent = (meal: any): EditableEvent => ({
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

  useEffect(() => {
    if (activeTab === 'log') {
      fetchMeals();
    }
  }, [activeTab]);

  const handleSimulate = async (e: React.FormEvent) => {
    e.preventDefault();
    setIsLoading(true);
    try {
      let finalCarbs = formData.carbs_g;
      let finalFat = formData.fat_g;
      let finalProtein = formData.protein_g;
      let finalSugar = formData.sugar_g;
      let finalFiber = formData.fiber_g;

      let finalGlycemicIndex = 0;

      if (optimizeMealComponents.length > 0) {
        finalCarbs = 0; finalFat = 0; finalProtein = 0; finalSugar = 0; finalFiber = 0;
        let giWeightedSum = 0;
        let carbsForGI = 0;
        optimizeMealComponents.forEach(mc => {
          const f = foods.find(x => x.id === mc.foodId);
          if (f) {
            finalCarbs += f.carbs_g * mc.servings;
            finalFat += f.fat_g * mc.servings;
            finalProtein += f.protein_g * mc.servings;
            finalSugar += f.sugar_g * mc.servings;
            finalFiber += f.fiber_g * mc.servings;
            // Compute carb-weighted average GI
            const foodGI = f.glycemic_index || giTierToIndex(f.gi_tier || '');
            if (foodGI > 0 && f.carbs_g > 0) {
              giWeightedSum += foodGI * f.carbs_g * mc.servings;
              carbsForGI += f.carbs_g * mc.servings;
            }
          }
        });
        if (carbsForGI > 0) {
          finalGlycemicIndex = Math.round(giWeightedSum / carbsForGI);
        }
      }

      const simData = { ...formData, carbs_g: finalCarbs, fat_g: finalFat, protein_g: finalProtein, sugar_g: finalSugar, fiber_g: finalFiber, glycemic_index: finalGlycemicIndex };

      const response = await fetch('http://localhost:8080/api/optimize', {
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
        return {
          time: (index - data.history.length) * 5,
          history_bg: step.bg_error,
          pred_min: bucket ? bucket.min : undefined,
          pred_max: bucket ? bucket.max : undefined,
          pred_mean: bucket ? bucket.mean : undefined
        };
      });

      const tZeroBucket = (forecastBand && forecastBand.length > data.history.length && forecastBand[data.history.length].mean >= 0) ? forecastBand[data.history.length] : null;
      const tZero = {
        time: 0,
        history_bg: data.bg_curve[0],
        predicted_bg: data.bg_curve[0] < 0 ? 0 : data.bg_curve[0],
        pred_min: tZeroBucket ? tZeroBucket.min : undefined,
        pred_max: tZeroBucket ? tZeroBucket.max : undefined,
        pred_mean: tZeroBucket ? tZeroBucket.mean : undefined
      };

      const predictedData = data.bg_curve.map((bg: number, index: number) => {
        if (index === 0) return null;
        const bucket = (forecastBand && forecastBand.length > data.history.length + index && forecastBand[data.history.length + index].mean >= 0) ? forecastBand[data.history.length + index] : null;
        return {
          time: index * 5,
          predicted_bg: bg < 0 ? 0 : bg,
          pred_min: bucket ? bucket.min : undefined,
          pred_max: bucket ? bucket.max : undefined,
          pred_mean: bucket ? bucket.mean : undefined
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

  const loadLeaderboard = async () => {
    setIsLeaderboardLoading(true);
    try {
      const response = await fetch(`http://localhost:8080/api/leaderboard?hours=${evalHours}`);
      if (!response.ok) throw new Error('Failed to load leaderboard data');
      const data = await response.json();
      const rawScores = data.scores || [];
      const sorted = [...rawScores].sort((a: any, b: any) => {
        if (leaderboardSortBy === 'blended') return b.blended_score - a.blended_score; // higher is better
        if (leaderboardSortBy === 'correlation') return b.correlation - a.correlation; // higher is better
        return a.rmse - b.rmse; // lower is better
      });
      setLeaderboardActuals(data.actualBGs || []);
      setLeaderboardData(sorted);
      if (sorted.length > 0) setSelectedLeaderboardModel(sorted[0].name);
    } catch (err: any) {
      showNotification(err.message, 'error');
    } finally {
      setIsLeaderboardLoading(false);
    }
  };

  useEffect(() => {
    if (leaderboardData) {
      const sorted = [...leaderboardData].sort((a: any, b: any) => {
        if (leaderboardSortBy === 'blended') return b.blended_score - a.blended_score;
        if (leaderboardSortBy === 'correlation') return b.correlation - a.correlation;
        return a.rmse - b.rmse;
      });
      setLeaderboardData(sorted);
      if (sorted.length > 0) setSelectedLeaderboardModel(sorted[0].name);
    }
  }, [leaderboardSortBy]);

  const loadPhysiology = async () => {
    setIsPhysiologyLoading(true);
    try {
      const response = await fetch('http://localhost:8080/api/physiology');
      if (!response.ok) throw new Error('Failed to load physiology data');
      const data = await response.json();
      setPhysiologyData(data);
    } catch (err: any) {
      showNotification(err.message, 'error');
    } finally {
      setIsPhysiologyLoading(false);
    }
  };

  const handleCalibratePhysiology = async () => {
    setIsCalibrating(true);
    setCalibrationStatus(null);
    try {
      const res = await triggerPhysiologyCalibration();
      const statusMsg = res.promoted
        ? `Calibrated on ${res.window_label} (RMSE ${Number(res.champion_rmse).toFixed(1)} -> ${Number(res.challenger_rmse).toFixed(1)}): Discovered CF ~${Math.round(res.ratios?.discovered_cf || 0)} mg/dL/U, ICR ~1:${Math.round(res.ratios?.discovered_icr || 0)}g`
        : `Evaluated ${res.window_label} (RMSE ${Number(res.challenger_rmse).toFixed(1)}): kept active parameters (CF ~${Math.round(res.ratios?.discovered_cf || 0)} mg/dL/U, ICR ~1:${Math.round(res.ratios?.discovered_icr || 0)}g)`;
      setCalibrationStatus(statusMsg);
      await loadPhysiology();
    } catch (err: any) {
      showNotification(err?.message || 'Calibration failed', 'error');
    } finally {
      setIsCalibrating(false);
    }
  };

  return (
    <div className="app-container">
      <header className="header">
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.875rem' }}>
          <img src="/logo.svg" alt="BetaDaemon" style={{ height: '58px', width: '58px', filter: 'drop-shadow(0 0 8px rgba(20, 184, 166, 0.3))' }} />
          <div>
            <h1 style={{ marginBottom: '-4px' }}>BetaDaemon</h1>
            <span style={{ fontSize: '0.8rem', fontWeight: 600, color: 'var(--text-muted)', letterSpacing: '0.15em', textTransform: 'uppercase' }}>Command Center</span>
          </div>
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', position: 'relative' }}>
          {syncStatus && (
            <button
              onClick={() => setShowSyncPopover(prev => !prev)}
              title="View telemetry sync status"
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: '0.45rem',
                padding: '0.4rem 0.85rem',
                borderRadius: '999px',
                fontSize: '0.78rem',
                fontWeight: 600,
                cursor: 'pointer',
                background:
                  syncStatus.overall_status === 'alert'
                    ? 'rgba(239, 68, 68, 0.14)'
                    : syncStatus.overall_status === 'degraded'
                      ? 'rgba(245, 158, 11, 0.14)'
                      : 'rgba(16, 185, 129, 0.12)',
                border:
                  syncStatus.overall_status === 'alert'
                    ? '1px solid rgba(239, 68, 68, 0.45)'
                    : syncStatus.overall_status === 'degraded'
                      ? '1px solid rgba(245, 158, 11, 0.45)'
                      : '1px solid rgba(16, 185, 129, 0.35)',
                color:
                  syncStatus.overall_status === 'alert'
                    ? '#f87171'
                    : syncStatus.overall_status === 'degraded'
                      ? '#fbbf24'
                      : '#34d399',
              }}
            >
              <span
                style={{
                  width: 8,
                  height: 8,
                  borderRadius: '50%',
                  background:
                    syncStatus.overall_status === 'alert'
                      ? '#ef4444'
                      : syncStatus.overall_status === 'degraded'
                        ? '#f59e0b'
                        : '#10b981',
                }}
              />
              {syncStatus.overall_status === 'alert'
                ? 'Sync Alert'
                : syncStatus.overall_status === 'degraded'
                  ? 'Sync Notice'
                  : 'Synced'}
            </button>
          )}
          <button className="theme-toggle" onClick={toggleTheme}>
            {theme === 'dark' ? <Sun size={20} /> : <Moon size={20} />}
          </button>

          {showSyncPopover && syncStatus && (
            <div
              className="glass-panel"
              style={{
                position: 'absolute',
                top: '115%',
                right: 0,
                width: '340px',
                padding: '1rem',
                zIndex: 1000,
                boxShadow: '0 18px 40px rgba(0,0,0,0.45)',
              }}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.75rem' }}>
                <span style={{ fontWeight: 700, fontSize: '0.9rem' }}>Data Sync Health</span>
                <div style={{ display: 'flex', gap: '0.4rem' }}>
                  <button
                    onClick={loadSyncStatus}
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
              <div style={{ display: 'flex', flexDirection: 'column', gap: '0.55rem', marginBottom: syncStatus.alerts.length ? '0.85rem' : 0 }}>
                {syncStatus.streams.map(st => (
                  <div key={st.id} style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', fontSize: '0.8rem', padding: '0.4rem 0.55rem', borderRadius: '8px', background: 'rgba(255,255,255,0.03)' }}>
                    <div>
                      <div style={{ fontWeight: 600 }}>{st.name}</div>
                      <div style={{ fontSize: '0.72rem', color: 'var(--text-muted)' }}>{st.detail}</div>
                    </div>
                    <span
                      style={{
                        fontSize: '0.72rem',
                        fontWeight: 700,
                        color: st.status === 'ok' ? '#34d399' : st.status === 'stale' ? '#fbbf24' : 'var(--text-muted)',
                      }}
                    >
                      {st.age_label}
                    </span>
                  </div>
                ))}
              </div>
              {syncStatus.alerts.length > 0 && (
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.45rem', borderTop: '1px solid var(--border-color)', paddingTop: '0.65rem' }}>
                  {syncStatus.alerts.map(al => (
                    <div
                      key={al.code}
                      style={{
                        fontSize: '0.75rem',
                        padding: '0.5rem 0.6rem',
                        borderRadius: '8px',
                        background: al.severity === 'error' ? 'rgba(239,68,68,0.12)' : 'rgba(245,158,11,0.12)',
                        border: al.severity === 'error' ? '1px solid rgba(239,68,68,0.3)' : '1px solid rgba(245,158,11,0.3)',
                      }}
                    >
                      <div style={{ fontWeight: 700, color: al.severity === 'error' ? '#f87171' : '#fbbf24' }}>{al.title}</div>
                      <div style={{ color: 'var(--text-main)', marginTop: '2px', lineHeight: 1.35 }}>{al.message}</div>
                    </div>
                  ))}
                </div>
              )}
              {syncStatus.alerts.length === 0 && (
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', fontSize: '0.76rem', color: '#34d399', marginTop: '0.6rem' }}>
                  <CheckCircle2 size={14} /> All telemetry streams look coherent
                </div>
              )}
            </div>
          )}
        </div>
      </header>

      <div className="top-nav">
        <button className={`tab-btn ${activeTab === 'dashboard' ? 'active' : ''}`} onClick={() => setActiveTab('dashboard')}>
          <LayoutDashboard size={18} /> <span style={{ marginLeft: '8px' }}>Dashboard</span>
        </button>
        <button className={`tab-btn ${activeTab === 'optimize' ? 'active' : ''}`} onClick={() => setActiveTab('optimize')}>
          <Zap size={18} /> <span style={{ marginLeft: '8px' }}>Log & Optimize</span>
        </button>
        <button className={`tab-btn ${activeTab === 'history' ? 'active' : ''}`} onClick={() => setActiveTab('history')}>
          <Clock size={18} /> <span style={{ marginLeft: '8px' }}>History</span>
        </button>
        <button className={`tab-btn ${activeTab === 'trends' ? 'active' : ''}`} onClick={() => setActiveTab('trends')}>
          <Layers size={18} /> <span style={{ marginLeft: '8px' }}>Trends</span>
        </button>
        <button className={`tab-btn ${activeTab === 'leaderboard' ? 'active' : ''}`} onClick={() => setActiveTab('leaderboard')}>
          <TrendingUp size={18} /> <span style={{ marginLeft: '8px' }}>Ranks</span>
        </button>
        <button className={`tab-btn ${activeTab === 'physiology' ? 'active' : ''}`} onClick={() => { setActiveTab('physiology'); loadPhysiology(); }}>
          <Activity size={18} /> <span style={{ marginLeft: '8px' }}>Profile</span>
        </button>
        <button className={`tab-btn ${activeTab === 'logbook' ? 'active' : ''}`} onClick={() => { setActiveTab('logbook'); fetch('http://localhost:8080/api/logbook').then(r => r.json()).then(setLogbookEntries).catch(() => {}); }}>
          <BookOpen size={18} /> <span style={{ marginLeft: '8px' }}>Logbook</span>
        </button>
        <button className={`tab-btn ${activeTab === 'casestudies' ? 'active' : ''}`} onClick={() => setActiveTab('casestudies')}>
          <FlaskConical size={18} /> <span style={{ marginLeft: '8px' }}>Case Studies</span>
        </button>
        <button className={`tab-btn ${activeTab === 'ablation' ? 'active' : ''}`} onClick={() => setActiveTab('ablation')}>
          <Layers size={18} /> <span style={{ marginLeft: '8px' }}>Ablation</span>
        </button>
        <button className={`tab-btn ${activeTab === 'report' ? 'active' : ''}`} onClick={() => setActiveTab('report')}>
          <FileText size={18} /> <span style={{ marginLeft: '8px' }}>Endo Report</span>
        </button>
      </div>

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
              padding: '0.55rem 0.9rem',
              marginBottom: '0.75rem',
              borderRadius: '10px',
              fontSize: '0.82rem',
              background: isErr ? 'rgba(239, 68, 68, 0.12)' : 'rgba(245, 158, 11, 0.12)',
              border: isErr ? '1px solid rgba(239, 68, 68, 0.35)' : '1px solid rgba(245, 158, 11, 0.35)',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.55rem' }}>
              <AlertTriangle size={16} style={{ color: isErr ? '#f87171' : '#fbbf24', flexShrink: 0 }} />
              <span>
                <strong style={{ color: isErr ? '#f87171' : '#fbbf24' }}>{primary.title}:</strong> {primary.message}
              </span>
            </div>
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexShrink: 0 }}>
              <button
                onClick={() => setShowSyncPopover(true)}
                style={{ background: 'transparent', border: '1px solid var(--border-color)', borderRadius: '6px', padding: '0.2rem 0.55rem', fontSize: '0.74rem', color: 'var(--text-main)', cursor: 'pointer' }}
              >
                Details
              </button>
              <button
                onClick={() => setDismissedAlertKey(alertKey)}
                style={{ background: 'transparent', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', padding: '2px' }}
                title="Dismiss alert"
              >
                <X size={15} />
              </button>
            </div>
          </div>
        );
      })()}

      <div className={`grid ${activeTab === 'dashboard' || activeTab === 'physiology' || activeTab === 'casestudies' || activeTab === 'ablation' || activeTab === 'report' ? 'no-sidebar' : ''}`}>
        <aside className={`glass-panel sidebar-panel ${activeTab === 'dashboard' || activeTab === 'physiology' || activeTab === 'casestudies' || activeTab === 'ablation' || activeTab === 'report' ? 'hidden' : ''}`}>

          {activeTab === 'dashboard' ? (
            <div className="controls-form">
              <p style={{ color: 'var(--text-muted)' }}>Real-time overview of your metabolic status, glucose trajectory, and recent activity.</p>
            </div>
          ) : activeTab === 'history' ? (
            <div className="controls-form">
              <p style={{ color: 'var(--text-muted)' }}>Viewing the last {historyHours} hours of autonomous activity, including all logged meals, boluses, and fingerstick checks.</p>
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
          ) : activeTab === 'trends' ? (
            <div className="controls-form">
              <p style={{ color: 'var(--text-muted)' }}>Ambulatory Glucose Profile — overlay multiple days on a 24-hour clock to reveal time-of-day patterns and compare against model predictions.</p>
            </div>
          ) : activeTab === 'leaderboard' ? (
            <div className="controls-form">
              <p style={{ color: 'var(--text-muted)' }}>The Model Leaderboard dynamically evaluates all physiological models against your actual continuous glucose monitor data.</p>

              <div className="input-group" style={{ marginTop: '1.5rem', marginBottom: '1.5rem' }}>
                <label>Evaluation Window</label>
                <select value={evalHours} onChange={(e) => setEvalHours(Number(e.target.value))}>
                  <option value={3}>3 Hours (Short-term)</option>
                  <option value={6}>6 Hours (Standard)</option>
                  <option value={12}>12 Hours (Overnight/Extended)</option>
                  <option value={24}>24 Hours (Full Day)</option>
                </select>
              </div>

              <p style={{ color: 'var(--text-muted)' }}>It replays the past {evalHours} hours of meals and insulin to see which model's open-loop predictions were the most accurate.</p>
              <button className="primary" onClick={loadLeaderboard} disabled={isLeaderboardLoading} style={{ marginTop: '1rem' }}>
                {isLeaderboardLoading ? 'Evaluating...' : 'Refresh Rankings'}
              </button>
            </div>
          ) : activeTab === 'optimize' ? (
            <div className="controls-form optimize-sidebar-shell">
              <div className="optimize-subtabs">
                <button className="tab-btn" style={{ background: logType === 'meal' ? 'rgba(20, 184, 166, 0.15)' : 'transparent', color: logType === 'meal' ? 'var(--accent-primary)' : 'var(--text-muted)' }} onClick={() => setLogType('meal')}>
                  <Coffee size={16} style={{ marginRight: '8px' }} /> Meal
                </button>
                <button className="tab-btn" style={{ background: logType === 'insulin' ? 'rgba(245, 158, 11, 0.15)' : 'transparent', color: logType === 'insulin' ? 'var(--accent-secondary)' : 'var(--text-muted)' }} onClick={() => setLogType('insulin')}>
                  <Syringe size={16} style={{ marginRight: '8px' }} /> Insulin
                </button>
                <button className="tab-btn" style={{ background: logType === 'medication' ? 'rgba(168, 85, 247, 0.15)' : 'transparent', color: logType === 'medication' ? '#a855f7' : 'var(--text-muted)' }} onClick={() => setLogType('medication')}>
                  <Pill size={16} style={{ marginRight: '8px' }} /> Medication
                </button>
                <button className="tab-btn" style={{ background: logType === 'site_change' ? 'rgba(59, 130, 246, 0.15)' : 'transparent', color: logType === 'site_change' ? '#3b82f6' : 'var(--text-muted)' }} onClick={() => setLogType('site_change')}>
                  <Activity size={16} style={{ marginRight: '8px' }} /> Site
                </button>
                <button className="tab-btn" style={{ background: logType === 'sensor_change' ? 'rgba(236, 72, 153, 0.15)' : 'transparent', color: logType === 'sensor_change' ? '#ec4899' : 'var(--text-muted)' }} onClick={() => setLogType('sensor_change')}>
                  <Activity size={16} style={{ marginRight: '8px' }} /> Sensor
                </button>
              </div>

              {logType === 'meal' ? (
                <form onSubmit={handleSimulate} className="optimize-meal-form">
                  <div className="optimize-form-scroll custom-scroll">
                    <div style={{ padding: '0.75rem', borderRadius: '10px', background: 'rgba(15, 23, 42, 0.45)', border: '1px solid var(--border-color)' }}>
                      <div style={{ fontSize: '0.75rem', fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-secondary)', marginBottom: '0.5rem' }}>
                        Pump Delivery Mode
                      </div>
                      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: '6px' }}>
                        <button
                          type="button"
                          onClick={() => setFormData({ ...formData, delivery_mode: 'extended_wave' })}
                          style={{
                            padding: '0.5rem 0.55rem',
                            borderRadius: '8px',
                            border: formData.delivery_mode === 'extended_wave' ? '1px solid var(--accent-primary)' : '1px solid var(--border-color)',
                            background: formData.delivery_mode === 'extended_wave' ? 'rgba(20, 184, 166, 0.16)' : 'transparent',
                            color: formData.delivery_mode === 'extended_wave' ? 'var(--accent-primary)' : 'var(--text-muted)',
                            fontSize: '0.78rem',
                            fontWeight: 700,
                            cursor: 'pointer'
                          }}
                        >
                          Manual / Extended Wave
                        </button>
                        <button
                          type="button"
                          onClick={() => setFormData({ ...formData, delivery_mode: 'split_bolus' })}
                          style={{
                            padding: '0.5rem 0.55rem',
                            borderRadius: '8px',
                            border: formData.delivery_mode === 'split_bolus' ? '1px solid var(--accent-tertiary)' : '1px solid var(--border-color)',
                            background: formData.delivery_mode === 'split_bolus' ? 'rgba(14, 165, 233, 0.16)' : 'transparent',
                            color: formData.delivery_mode === 'split_bolus' ? 'var(--accent-tertiary)' : 'var(--text-muted)',
                            fontSize: '0.78rem',
                            fontWeight: 700,
                            cursor: 'pointer'
                          }}
                        >
                          Auto-Safe Split
                        </button>
                      </div>
                      <div style={{ fontSize: '0.72rem', color: 'var(--text-tertiary)', marginTop: '0.45rem', lineHeight: 1.35 }}>
                        {formData.delivery_mode === 'split_bolus'
                          ? 'Omnipod Automated Mode compatible — 2-part discrete split bolus (no extended waves).'
                          : 'Pump Manual Mode — Immediate + Extended Square Wave + optional Follow-Up bolus.'}
                      </div>
                    </div>

                    <div className="input-group">
                      <label>Weight (kg)</label>
                      <input type="number" name="weight" value={formData.weight} onChange={handleInputChange} step="0.1" style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem', borderRadius: '12px' }} />
                    </div>

                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: '0.25rem' }}>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                        <h3 style={{ margin: 0, color: 'var(--text-primary)', fontSize: '1.05rem' }}>Meal Builder</h3>
                      </div>
                      <div style={{ display: 'flex', gap: '0.5rem' }}>
                        <button type="button" className="tab-btn" onClick={() => setIsSimulationSettingsOpen(true)} style={{ padding: '4px 8px', fontSize: '1.1rem', display: 'flex', alignItems: 'center', justifyContent: 'center' }} title="Simulation Settings">
                          ⚙️
                        </button>
                        <button type="button" className="tab-btn" onClick={() => { setModalContext('optimize'); setIsFoodLibraryModalOpen(true); }} style={{ padding: '4px 10px', fontSize: '0.85rem', whiteSpace: 'nowrap' }}>
                          + Food Library
                        </button>
                      </div>
                    </div>

                    <div className="input-group">
                      <label>Meal Name / Description</label>
                      <input type="text" name="name" value={formData.name || ''} onChange={handleInputChange} placeholder="e.g. Turkey Sandwich" style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem', borderRadius: '12px' }} />
                    </div>

                    <div style={{ background: 'var(--bg-secondary)', padding: '0.85rem', borderRadius: '10px', border: '1px solid var(--border-color)' }}>
                      {optimizeMealComponents.length > 0 ? (
                        optimizeMealComponents.map((mc, idx) => {
                          const f = foods.find(x => x.id === mc.foodId);
                          return (
                            <div key={idx} style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', marginBottom: '0.5rem', minWidth: 0 }}>
                              <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', color: 'var(--text-primary)', fontSize: '0.88rem' }} title={f?.name}>{f?.name}</span>
                              <input
                                type="number"
                                min="0.1" step="0.1"
                                value={mc.servings}
                                onChange={(e) => {
                                  const newComps = [...optimizeMealComponents];
                                  newComps[idx].servings = parseFloat(e.target.value) || 0;
                                  setOptimizeMealComponents(newComps);
                                }}
                                style={{ width: '64px', flexShrink: 0, padding: '4px 6px', boxSizing: 'border-box', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'rgba(0, 0, 0, 0.2)', color: 'var(--text-main)' }}
                              />
                              <span style={{ color: 'var(--text-muted)', fontSize: '0.78rem', flexShrink: 0 }}>srv</span>
                              <button type="button" onClick={() => {
                                setOptimizeMealComponents(optimizeMealComponents.filter((_, i) => i !== idx));
                              }} style={{ background: 'none', border: 'none', color: 'var(--accent-secondary)', cursor: 'pointer', flexShrink: 0 }}>✕</button>
                            </div>
                          );
                        })
                      ) : (
                        <div style={{ color: 'var(--text-muted)', fontSize: '0.85rem', fontStyle: 'italic', marginBottom: '0.75rem' }}>
                          No foods added to meal yet. Select below or manually enter macros.
                        </div>
                      )}

                      <div style={{ marginTop: '0.65rem', borderTop: '1px solid var(--border-color)', paddingTop: '0.65rem' }}>
                        <button
                          type="button"
                          onClick={() => { setModalContext('optimize'); setIsFastAddModalOpen(true); }}
                          style={{
                            width: '100%',
                            background: 'var(--gradient-brand)',
                            color: 'white',
                            border: 'none',
                            borderRadius: '8px',
                            padding: '10px',
                            fontSize: '0.95rem',
                            fontWeight: 600,
                            cursor: 'pointer',
                            display: 'flex',
                            alignItems: 'center',
                            justifyContent: 'center',
                            gap: '0.5rem',
                            boxShadow: 'var(--shadow)'
                          }}
                        >
                          + Open Fast Add Menu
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
                        {!manualMacrosOpen && optimizeMealComponents.length > 0 && (
                          <span style={{ fontSize: '0.72rem', color: 'var(--accent-primary)', fontWeight: 700 }}>
                            {optimizeMealComponents.length} item{optimizeMealComponents.length === 1 ? '' : 's'} active
                          </span>
                        )}
                      </button>

                      {manualMacrosOpen && (
                        <div className="macro-override-grid">
                          <div className="input-group"><label style={{ fontSize: '0.72rem' }}>Carbs</label><input type="number" name="carbs_g" value={formData.carbs_g} onChange={handleInputChange} disabled={optimizeMealComponents.length > 0} /></div>
                          <div className="input-group"><label style={{ fontSize: '0.72rem' }}>Sugar</label><input type="number" name="sugar_g" value={formData.sugar_g} onChange={handleInputChange} disabled={optimizeMealComponents.length > 0} /></div>
                          <div className="input-group"><label style={{ fontSize: '0.72rem' }}>Fat</label><input type="number" name="fat_g" value={formData.fat_g} onChange={handleInputChange} disabled={optimizeMealComponents.length > 0} /></div>
                          <div className="input-group"><label style={{ fontSize: '0.72rem' }}>Protein</label><input type="number" name="protein_g" value={formData.protein_g} onChange={handleInputChange} disabled={optimizeMealComponents.length > 0} /></div>
                          <div className="input-group" style={{ gridColumn: '1 / -1' }}><label style={{ fontSize: '0.72rem' }}>Fiber</label><input type="number" name="fiber_g" value={formData.fiber_g} onChange={handleInputChange} disabled={optimizeMealComponents.length > 0} /></div>
                        </div>
                      )}
                    </div>

                    <div style={{ borderTop: '1px solid var(--border-color)', paddingTop: '0.85rem' }}>
                      <h3 style={{ fontSize: '1rem', marginBottom: '0.75rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)' }}>Food Log Book</h3>
                      <div style={{ display: 'flex', flexDirection: 'column', gap: '0.65rem' }}>
                        {mealsList.length === 0 && <span style={{ color: 'var(--text-muted)', fontSize: '0.85rem' }}>No meals logged yet.</span>}
                        {mealsList.map(meal => (
                          <div key={meal.id} style={{ background: theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.02)', padding: '0.75rem', borderRadius: '8px', border: '1px solid var(--border-color)' }}>
                            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '0.35rem', gap: '0.5rem' }}>
                              <div style={{ fontWeight: 600, color: 'var(--text-main)', fontSize: '0.88rem' }}>{meal.name || 'Unnamed Meal'}</div>
                              <div style={{ fontSize: '0.74rem', color: 'var(--text-muted)', flexShrink: 0 }}>{new Date(meal.timestamp).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}</div>
                            </div>
                            <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', marginBottom: '0.45rem' }}>
                              {meal.carbs_g}g C | {meal.fat_g}g F | {meal.protein_g}g P{meal.sugar_g ? ` | ${meal.sugar_g}g S` : ''}{meal.fiber_g ? ` | ${meal.fiber_g}g Fib` : ''}
                            </div>
                            <div style={{ display: 'flex', gap: '0.75rem' }}>
                              <button type="button" onClick={() => setEditingEvent(mealToEditableEvent(meal))} style={{ background: 'transparent', color: 'var(--accent-cyan)', border: 'none', cursor: 'pointer', fontSize: '0.75rem', padding: 0 }}>Edit</button>
                              <button type="button" onClick={() => setDeletingEvent(mealToEditableEvent(meal))} style={{ background: 'transparent', color: '#ef4444', border: 'none', cursor: 'pointer', fontSize: '0.75rem', padding: 0 }}>Delete</button>
                            </div>
                          </div>
                        ))}
                      </div>
                    </div>
                  </div>

                  <div className="optimize-sidebar-footer">
                    <button type="submit" className="primary" style={{ flex: 1 }} disabled={isLoading}>
                      {isLoading ? 'Processing...' : formData.simulate_only ? 'Run Simulation' : 'Run Optimizer'}
                    </button>
                    <button type="button" className="secondary" style={{ flex: 1, border: '1px solid var(--accent-primary)', color: 'var(--accent-primary)', background: 'transparent' }} onClick={() => {
                        handleLogSubmit(new Event('submit') as any);
                    }}>
                      Log Meal Only
                    </button>
                  </div>
                </form>
              ) : (
                <form onSubmit={handleLogSubmit} className="optimize-meal-form">
                  <div className="optimize-form-scroll custom-scroll">
                  {logType === 'medication' ? (
                  <>
                    <div style={{ background: 'linear-gradient(135deg, rgba(168, 85, 247, 0.08), rgba(139, 92, 246, 0.04))', padding: '1.25rem', borderRadius: '12px', border: '1px solid rgba(168, 85, 247, 0.2)' }}>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '12px', marginBottom: '1rem' }}>
                        <div style={{ width: '40px', height: '40px', borderRadius: '10px', background: 'linear-gradient(135deg, #a855f7, #7c3aed)', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
                          <Pill size={20} color="white" />
                        </div>
                        <div>
                          <div style={{ fontSize: '1.1rem', fontWeight: 600, color: 'var(--text-primary)' }}>Adderall XR</div>
                          <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>Mixed Amphetamine Salts — 20mg</div>
                        </div>
                      </div>
                      <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.6 }}>
                        Logs a stimulant dose to the <strong style={{ color: '#a855f7' }}>Sympathetic Drive</strong> model.
                        The PK simulation will boost EGP during active hours and predict
                        the evening withdrawal that causes your BG to drop.
                      </div>
                    </div>
                  </>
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
                      <div style={{ background: 'linear-gradient(135deg, rgba(59, 130, 246, 0.08), rgba(37, 99, 235, 0.04))', padding: '1.25rem', borderRadius: '12px', border: '1px solid rgba(59, 130, 246, 0.2)', marginBottom: '1rem' }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: '12px', marginBottom: '1rem' }}>
                          <div style={{ width: '40px', height: '40px', borderRadius: '10px', background: 'linear-gradient(135deg, #3b82f6, #2563eb)', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
                            <Activity size={20} color="white" />
                          </div>
                          <div>
                            <div style={{ fontSize: '1.1rem', fontWeight: 600, color: 'var(--text-primary)' }}>Infusion Site Change</div>
                            <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>Resets Site Age in Physics Engine</div>
                          </div>
                        </div>
                        <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.6 }}>
                          Logs a fresh infusion site change. This resets the <strong style={{ color: '#3b82f6' }}>Site Age</strong> counter to 0 hours,
                          restoring insulin absorption baseline and removing the fibrous barrier and macrophage penalties from the physical model.
                        </div>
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
                    </>
                  ) : logType === 'sensor_change' ? (
                    <>
                      <div style={{ background: 'linear-gradient(135deg, rgba(236, 72, 153, 0.08), rgba(219, 39, 119, 0.04))', padding: '1.25rem', borderRadius: '12px', border: '1px solid rgba(236, 72, 153, 0.2)', marginBottom: '1rem' }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: '12px', marginBottom: '1rem' }}>
                          <div style={{ width: '40px', height: '40px', borderRadius: '10px', background: 'linear-gradient(135deg, #ec4899, #db2777)', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
                            <Activity size={20} color="white" />
                          </div>
                          <div>
                            <div style={{ fontSize: '1.1rem', fontWeight: 600, color: 'var(--text-primary)' }}>CGM Sensor Change</div>
                            <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>Resets Sensor Age & Biofouling Model</div>
                          </div>
                        </div>
                        <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.6 }}>
                          Logs a fresh CGM sensor insertion. This resets the <strong style={{ color: '#ec4899' }}>Sensor Age</strong> to 0, clearing phase delay modifiers and trauma/biofouling noise from the physics engine.
                        </div>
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
) : activeTab === 'logbook' ? (
            <div className="controls-form">
              <p style={{ color: 'var(--text-muted)' }}>Track what the model recommended vs what you actually took. Add notes to build insight over time.</p>
            </div>
          ) : null}
        </aside>

        <main className={activeTab === 'history' ? 'main-panel-scroll history-main-column custom-scroll' : 'glass-panel main-panel-scroll'}>
          {activeTab === 'dashboard' ? (
            <DashboardTab
              theme={theme}
              onNavigate={(tab) => setActiveTab(tab)}
              refreshKey={dataVersion}
              onEventsMutated={handleEventsMutated}
              showNotification={showNotification}
              odeBaseline={results?.ode_baseline_mgdl}
              lstmMaxAbsDelta={results?.lstm_max_abs_delta}
              odeBaselineStartMs={results ? (resultsStartMs ?? undefined) : undefined}
            />
          ) : activeTab === 'history' ? (
            <>
              <section className="glass-panel history-chart-card">
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
                  <div style={{ display: 'flex', flexDirection: 'column' }}>
                    <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Historical Data View</h2>
                    <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                      {historyHours}-hour retrospective of blood glucose, meals, and insulin dosing
                    </span>
                  </div>
                </div>

                {!historyData || preparedHistoryData.length === 0 ? (
                  <div style={{ minHeight: '260px', display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
                    <TrendingUp size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
                    <p>No historical data available for the last {historyHours} hours.</p>
                  </div>
                ) : (
                  <>
                    <HistoryMetrics data={historyData} />
                    <div className="chart-container" style={{ height: '340px', flexShrink: 0, width: '100%' }}>
                      <ResponsiveContainer width="100%" height="100%">
                        <ComposedChart data={preparedHistoryData} margin={{ top: 20, right: 20, left: -20, bottom: 0 }}>
                          <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)'} />
                          <XAxis
                            dataKey="time"
                            stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                            fontSize={11}
                            minTickGap={30}
                          />
                          <YAxis
                            yAxisId="bg"
                            stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                            domain={[0, 'dataMax + 50']}
                            fontSize={11}
                          />
                          <YAxis
                            yAxisId="events"
                            orientation="right"
                            stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                            domain={[0, 'dataMax + 10']}
                            fontSize={11}
                            hide={true}
                          />
                          <YAxis
                            yAxisId="steps"
                            orientation="right"
                            stroke={theme === 'dark' ? '#475569' : '#94a3b8'}
                            domain={[0, 'dataMax + 100']}
                            fontSize={11}
                            hide={true}
                          />
                          <Tooltip
                            contentStyle={{ backgroundColor: theme === 'dark' ? 'rgba(15, 23, 42, 0.9)' : 'rgba(255, 255, 255, 0.9)', borderRadius: '12px', border: '1px solid var(--border-color)' }}
                          />

                          {/* Target ranges */}
                          <ReferenceLine yAxisId="bg" y={120} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                          <ReferenceLine yAxisId="bg" y={90} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />

                          {/* Activity step bars — rendered first so they sit beneath everything */}
                          <Bar yAxisId="steps" dataKey="steps" fill="var(--accent-primary)" fillOpacity={0.15} name="Steps" barSize={4} isAnimationActive={false} />

                          {/* Forecast Uncertainty Band */}
                          <Area
                            yAxisId="bg"
                            type="monotone"
                            dataKey={['pred_min', 'pred_max'] as any}
                            stroke="none"
                            fill="var(--accent-secondary)"
                            fillOpacity={0.15}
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
                            strokeWidth={3}
                            dot={{ r: 2, fill: '#94a3b8' }}
                            name="Actual Blood Glucose"
                            isAnimationActive={false}
                            connectNulls={true}
                          />

                          <Scatter
                            yAxisId="events"
                            dataKey="carbs"
                            fill="var(--accent-cyan)"
                            name="Carbs (g)"
                            shape="triangle"
                          />

                          <Scatter
                            yAxisId="events"
                            dataKey="insulin"
                            fill="var(--accent-secondary)"
                            name="Insulin (U)"
                            shape="circle"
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
          ) : activeTab === 'trends' ? (
            <TrendsTab theme={theme} showNotification={showNotification} />
          ) : activeTab === 'leaderboard' ? (
            <div style={{ display: 'flex', flexDirection: 'column', minHeight: '100%' }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
                <div style={{ display: 'flex', flexDirection: 'column' }}>
                  <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Model Leaderboard</h2>
                  <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                    Comparing prediction accuracy over the last {evalHours} hours
                  </span>
                </div>
                <div style={{ display: 'flex', gap: '1rem', alignItems: 'center' }}>
                  <div className="input-group" style={{ marginBottom: 0 }}>
                    <select
                      value={leaderboardSortBy}
                      onChange={(e) => setLeaderboardSortBy(e.target.value as any)}
                      style={{ padding: '0.5rem 1rem', background: 'rgba(255,255,255,0.05)', border: '1px solid var(--border-color)', borderRadius: '8px', color: 'var(--text-main)' }}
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
                <div style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: '1rem' }}>
                  {leaderboardData.map((model, idx) => (
                    <div
                      key={model.name}
                      onClick={() => setSelectedLeaderboardModel(selectedLeaderboardModel === model.name ? null : model.name)}
                      style={{
                        padding: '1.5rem',
                        borderRadius: '16px',
                        background: idx === 0 ? 'rgba(6, 182, 212, 0.1)' : 'rgba(255,255,255,0.02)',
                        border: idx === 0 ? '1px solid var(--accent-cyan)' : (selectedLeaderboardModel === model.name ? '1px solid rgba(255,255,255,0.2)' : '1px solid var(--border-color)'),
                        cursor: 'pointer',
                        transition: 'all 0.2s ease-in-out'
                      }}>
                      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: '1rem' }}>
                          <div style={{
                            width: '40px', height: '40px', borderRadius: '50%',
                            background: idx === 0 ? 'var(--accent-cyan)' : 'var(--bg-darker)',
                            display: 'flex', alignItems: 'center', justifyContent: 'center',
                            color: idx === 0 ? '#000' : 'var(--text-muted)',
                            fontWeight: 'bold', fontSize: '1.2rem'
                          }}>
                            {idx + 1}
                          </div>
                          <div>
                            <h3 style={{ margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)' }}>{model.name}</h3>
                            <span style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>{idx === 0 ? 'Current Best Predictor' : 'Alternative Model'}</span>
                          </div>
                        </div>
                        <div style={{ textAlign: 'right' }}>
                          <div style={{ fontSize: '1.5rem', fontWeight: 800, color: 'var(--text-main)' }}>
                            {leaderboardSortBy === 'blended' ? (
                              <>{model.blended_score.toFixed(1)} <span style={{ fontSize: '0.9rem', color: 'var(--text-muted)', fontWeight: 400 }}>(CG-EGA)</span></>
                            ) : leaderboardSortBy === 'correlation' ? (
                              <>r = {model.correlation.toFixed(3)} <span style={{ fontSize: '0.9rem', color: 'var(--text-muted)', fontWeight: 400 }}>(Correlation)</span></>
                            ) : (
                              <>±{model.rmse.toFixed(1)} <span style={{ fontSize: '0.9rem', color: 'var(--text-muted)', fontWeight: 400 }}>mg/dL (RMSE)</span></>
                            )}
                          </div>
                          <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>
                            RMSE: ±{model.rmse.toFixed(1)} | Clarke A: {(model.clarke_zone_a || 0).toFixed(0)}% | Benign: {(model.cgega_benign || 0).toFixed(0)}%
                          </span>
                        </div>
                      </div>

                      {selectedLeaderboardModel === model.name && model.predictions && (
                        <div style={{ marginTop: '1.5rem', height: '200px', width: '100%' }}>
                          <ResponsiveContainer width="100%" height="100%">
                            <ComposedChart data={model.predictions.map((p: number, i: number) => ({ time: i * 5, actual: leaderboardActuals[i], predicted: p }))} margin={{ top: 10, right: 10, left: -20, bottom: 0 }}>
                              <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" vertical={false} />
                              <XAxis dataKey="time" stroke="var(--text-muted)" tickFormatter={(val) => `${val}m`} />
                              <YAxis domain={['dataMin - 10', 'dataMax + 10']} stroke="var(--text-muted)" tickFormatter={(val) => Math.round(val).toString()} />
                              <Tooltip
                                contentStyle={{ background: 'var(--bg-darker)', border: '1px solid var(--border-color)', borderRadius: '8px' }}
                                formatter={(value: any) => [`${Number(value).toFixed(1)} mg/dL`]}
                                labelFormatter={(label) => `T+${label} min`}
                              />
                              <Line type="monotone" dataKey="actual" stroke="rgba(255,255,255,0.5)" strokeDasharray="5 5" strokeWidth={2} dot={false} name="Actual BG" />
                              <Line type="monotone" dataKey="predicted" stroke={idx === 0 ? "var(--accent-cyan)" : "var(--text-main)"} strokeWidth={2} dot={false} name="Predicted BG" />
                            </ComposedChart>
                          </ResponsiveContainer>
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              ) : (
                <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--text-muted)' }}>
                  <TrendingUp size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
                  <p>No leaderboard data available. Click Refresh Rankings to evaluate models.</p>
                </div>
              )}
            </div>
          ) : activeTab === 'logbook' ? (
            <div style={{ display: 'flex', flexDirection: 'column', minHeight: '100%' }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
                <div>
                  <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Recommendation Logbook</h2>
                  <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>Tracking model recommendations vs actual decisions</span>
                </div>
                <button className="action-btn primary" onClick={() => fetch('http://localhost:8080/api/logbook').then(r => r.json()).then(setLogbookEntries)}>
                  Refresh
                </button>
              </div>
              <div style={{ flex: 1, overflowY: 'auto' }}>
                {logbookEntries.length === 0 ? (
                  <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', color: 'var(--text-muted)' }}>
                    <BookOpen size={64} style={{ marginBottom: '1.5rem', opacity: 0.2 }} />
                    <h3 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)' }}>No Entries Yet</h3>
                    <p>Save a recommendation from the Optimize tab to start building your logbook.</p>
                  </div>
                ) : (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
                    {logbookEntries.map((entry: any) => (
                      <div key={entry.id} className="glass-panel" style={{ padding: '1.25rem' }}>
                        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '0.75rem' }}>
                          <div>
                            <span style={{ fontSize: '0.85rem', color: 'var(--accent-cyan)', fontWeight: 600 }}>
                              {new Date(entry.created_at.includes('T') ? entry.created_at : entry.created_at.replace(' ', 'T') + 'Z').toLocaleString()}
                            </span>
                            {entry.user_action && (
                              <span style={{
                                fontSize: '0.6rem', fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.05em',
                                padding: '0.15rem 0.4rem', borderRadius: '4px', marginLeft: '0.5rem',
                                background: entry.user_action === 'followed' ? 'rgba(34,197,94,0.15)' : entry.user_action === 'deviated' ? 'rgba(250,204,21,0.15)' : 'rgba(239,68,68,0.15)',
                                color: entry.user_action === 'followed' ? 'rgb(34,197,94)' : entry.user_action === 'deviated' ? 'rgb(250,204,21)' : 'rgb(239,68,68)',
                                border: `1px solid ${entry.user_action === 'followed' ? 'rgba(34,197,94,0.3)' : entry.user_action === 'deviated' ? 'rgba(250,204,21,0.3)' : 'rgba(239,68,68,0.3)'}`
                              }}>{entry.user_action}</span>
                            )}
                            <div style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.15rem' }}>
                              {entry.model_name}{entry.lstm_enabled ? ' + LSTM' : ''} • BG: {entry.starting_bg} mg/dL
                            </div>
                          </div>
                          <button 
                            style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-muted)', cursor: 'pointer', padding: '0.25rem 0.5rem', borderRadius: '6px', fontSize: '0.7rem' }}
                            onClick={() => { setLogbookEditId(logbookEditId === entry.id ? null : entry.id); setLogbookEditData({ actual_dose: entry.actual_dose?.toString() || '', user_notes: entry.user_notes || '', outcome_notes: entry.outcome_notes || '', user_action: entry.user_action || '' }); }}
                          >
                            {logbookEditId === entry.id ? 'Cancel' : 'Edit'}
                          </button>
                        </div>

                        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4, 1fr)', gap: '0.75rem', marginBottom: '0.75rem' }}>
                          <div style={{ padding: '0.5rem', borderRadius: '8px', background: 'rgba(0,255,200,0.05)', border: '1px solid rgba(0,255,200,0.15)', textAlign: 'center' }}>
                            <div style={{ fontSize: '0.65rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>Recommended</div>
                            <div style={{ fontSize: '1.1rem', fontWeight: 700, color: 'var(--accent-cyan)' }}>{entry.recommended_immediate.toFixed(1)}U</div>
                            {entry.recommended_delayed > 0 && <div style={{ fontSize: '0.65rem', color: 'var(--text-muted)' }}>+{entry.recommended_delayed.toFixed(1)}U @ {entry.recommended_delay_min}m</div>}
                          </div>
                          <div style={{ padding: '0.5rem', borderRadius: '8px', background: 'rgba(255,200,0,0.05)', border: '1px solid rgba(255,200,0,0.15)', textAlign: 'center' }}>
                            <div style={{ fontSize: '0.65rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>Actual Dose</div>
                            <div style={{ fontSize: '1.1rem', fontWeight: 700, color: entry.actual_dose != null ? 'rgb(250,204,21)' : 'var(--text-muted)' }}>{entry.actual_dose != null ? `${entry.actual_dose.toFixed(1)}U` : '—'}</div>
                          </div>
                          <div style={{ padding: '0.5rem', borderRadius: '8px', background: 'rgba(255,255,255,0.03)', border: '1px solid var(--border-color)', textAlign: 'center' }}>
                            <div style={{ fontSize: '0.65rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>Meal</div>
                            <div style={{ fontSize: '1.1rem', fontWeight: 700, color: 'var(--text-main)' }}>{entry.meal_carbs_g > 0 ? `${entry.meal_carbs_g}g` : 'None'}</div>
                            {entry.meal_fat_g > 0 && <div style={{ fontSize: '0.65rem', color: 'var(--text-muted)' }}>F:{entry.meal_fat_g}g P:{entry.meal_protein_g}g</div>}
                          </div>
                          <div style={{ padding: '0.5rem', borderRadius: '8px', background: 'rgba(255,255,255,0.03)', border: '1px solid var(--border-color)', textAlign: 'center' }}>
                            <div style={{ fontSize: '0.65rem', color: 'var(--text-muted)', textTransform: 'uppercase' }}>Model Params</div>
                            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', lineHeight: 1.6 }}>
                              ISM:{entry.p_is.toFixed(2)} IAS:{entry.p_ia.toFixed(2)}<br/>ABG:{entry.p_abg.toFixed(2)}
                            </div>
                          </div>
                        </div>

                        {entry.user_notes && !logbookEditId && (
                          <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontStyle: 'italic', padding: '0.5rem', background: 'rgba(255,255,255,0.02)', borderRadius: '6px', marginBottom: '0.5rem' }}>
                            📝 {entry.user_notes}
                          </div>
                        )}

                        {entry.outcome_notes && !logbookEditId && (
                          <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)', fontStyle: 'italic', padding: '0.5rem', background: 'rgba(0,255,200,0.03)', borderRadius: '6px' }}>
                            📊 {entry.outcome_notes}
                          </div>
                        )}

                        {entry.predicted_trajectory && entry.predicted_trajectory.length > 0 && (
                          <div style={{ marginTop: '0.5rem' }}>
                            <button
                              style={{ background: 'none', border: 'none', color: 'var(--accent-cyan)', cursor: 'pointer', fontSize: '0.75rem', padding: 0 }}
                              onClick={(e) => {
                                const wrapper = e.currentTarget.nextElementSibling as HTMLElement;
                                if (wrapper.style.display !== 'none') {
                                  wrapper.style.display = 'none';
                                } else {
                                  wrapper.style.display = 'block';
                                }
                              }}
                            >
                              📈 {entry.predicted_trajectory.length} point prediction — click to toggle
                            </button>
                            <div style={{ display: 'none', marginTop: '0.5rem', height: '140px' }}>
                              <LogbookChart prediction={entry.predicted_trajectory} createdAt={entry.created_at} />
                            </div>
                          </div>
                        )}

                        {logbookEditId === entry.id && (
                          <div style={{ marginTop: '0.75rem', padding: '0.75rem', background: 'rgba(255,255,255,0.03)', borderRadius: '8px', border: '1px solid var(--border-color)' }}>
                            <div style={{ display: 'grid', gridTemplateColumns: '1fr 2fr', gap: '0.5rem', alignItems: 'center' }}>
                              <label style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>Actual Dose (U)</label>
                              <input type="number" step="0.1" value={logbookEditData.actual_dose} onChange={e => setLogbookEditData({...logbookEditData, actual_dose: e.target.value})} style={{ padding: '0.35rem 0.5rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.8rem' }} />
                              <label style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>Notes</label>
                              <input type="text" placeholder="Why did you follow/deviate?" value={logbookEditData.user_notes} onChange={e => setLogbookEditData({...logbookEditData, user_notes: e.target.value})} style={{ padding: '0.35rem 0.5rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.8rem' }} />
                              <label style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>Outcome</label>
                              <input type="text" placeholder="How did it go?" value={logbookEditData.outcome_notes} onChange={e => setLogbookEditData({...logbookEditData, outcome_notes: e.target.value})} style={{ padding: '0.35rem 0.5rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.8rem' }} />
                            </div>
                            <div style={{ display: 'flex', gap: '0.5rem', marginTop: '0.5rem', alignItems: 'center' }}>
                              <label style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginRight: '0.25rem' }}>Action:</label>
                              {(['followed', 'deviated', 'ignored'] as const).map(action => (
                                <button key={action} onClick={() => setLogbookEditData({...logbookEditData, user_action: logbookEditData.user_action === action ? '' : action})} style={{
                                  padding: '0.25rem 0.6rem', borderRadius: '6px', fontSize: '0.7rem', fontWeight: 600, cursor: 'pointer', textTransform: 'uppercase',
                                  background: logbookEditData.user_action === action 
                                    ? (action === 'followed' ? 'rgba(34,197,94,0.2)' : action === 'deviated' ? 'rgba(250,204,21,0.2)' : 'rgba(239,68,68,0.2)')
                                    : 'transparent',
                                  color: action === 'followed' ? 'rgb(34,197,94)' : action === 'deviated' ? 'rgb(250,204,21)' : 'rgb(239,68,68)',
                                  border: `1px solid ${action === 'followed' ? 'rgba(34,197,94,0.4)' : action === 'deviated' ? 'rgba(250,204,21,0.4)' : 'rgba(239,68,68,0.4)'}`
                                }}>{action}</button>
                              ))}
                            </div>
                            <button className="action-btn primary" style={{ marginTop: '0.5rem', fontSize: '0.75rem', padding: '0.35rem 1rem' }} onClick={() => {
                              const body: any = { id: entry.id };
                              if (logbookEditData.actual_dose) body.actual_dose = parseFloat(logbookEditData.actual_dose);
                              if (logbookEditData.user_notes) body.user_notes = logbookEditData.user_notes;
                              if (logbookEditData.outcome_notes) body.outcome_notes = logbookEditData.outcome_notes;
                              if (logbookEditData.user_action) body.user_action = logbookEditData.user_action;
                              fetch('http://localhost:8080/api/logbook', { method: 'PUT', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body) })
                                .then(() => { setLogbookEditId(null); fetch('http://localhost:8080/api/logbook').then(r => r.json()).then(setLogbookEntries); });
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
          ) : activeTab === 'physiology' ? (
            <div style={{ display: 'flex', flexDirection: 'column', minHeight: '100%', gap: '2rem' }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', borderBottom: '1px solid var(--border-color)', paddingBottom: '1.5rem' }}>
                <div>
                  <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.8rem', margin: 0, display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                    <Activity size={28} style={{ color: 'var(--accent-cyan)' }} />
                    Physiological & Clinical Profile
                  </h2>
                  <span style={{ fontSize: '0.85rem', color: 'var(--text-muted)', marginTop: '0.25rem', display: 'block' }}>
                    Personalized metabolic constants derived via System Identification alongside your clinical parameters.
                  </span>
                </div>
                <div style={{ display: 'flex', gap: '0.75rem', alignItems: 'center', flexWrap: 'wrap' }}>
                  {physiologyData && (
                    <span
                      style={{
                        padding: '0.35rem 0.75rem',
                        borderRadius: '999px',
                        fontSize: '0.78rem',
                        fontWeight: 700,
                        background: physiologyData.is_calibrated ? 'rgba(16, 185, 129, 0.14)' : 'rgba(245, 158, 11, 0.14)',
                        color: physiologyData.is_calibrated ? '#10b981' : '#f59e0b',
                      }}
                    >
                      {physiologyData.is_calibrated ? 'MAP-Calibrated' : 'Population Baseline'}
                    </span>
                  )}
                  <button
                    className="action-btn"
                    onClick={() => handleCalibratePhysiology()}
                    disabled={isCalibrating}
                    style={{
                      padding: '0.55rem 1rem',
                      borderRadius: '10px',
                      border: '1px solid var(--accent-primary)',
                      background: 'rgba(20, 184, 166, 0.14)',
                      color: 'var(--accent-primary)',
                      fontWeight: 700,
                      cursor: 'pointer',
                    }}
                  >
                    {isCalibrating ? 'Discovering...' : 'Discover Physiology Now'}
                  </button>
                  <button className="action-btn primary" onClick={() => loadPhysiology()} disabled={isPhysiologyLoading}>
                    {isPhysiologyLoading ? 'Refreshing...' : 'Refresh Multipliers'}
                  </button>
                </div>
              </div>

              {calibrationStatus && (
                <div
                  className="glass-panel"
                  style={{
                    padding: '0.85rem 1.25rem',
                    borderColor: 'rgba(16, 185, 129, 0.4)',
                    background: 'rgba(16, 185, 129, 0.08)',
                    fontSize: '0.88rem',
                    color: 'var(--text-main)',
                  }}
                >
                  {calibrationStatus}
                </div>
              )}

              {isPhysiologyLoading || !physiologyData ? (
                <div style={{ padding: '4rem', textAlign: 'center', color: 'var(--text-muted)', fontSize: '1.1rem' }}>
                  <div className="spinner" style={{ marginBottom: '1rem' }}></div>
                  Loading your physiological model...
                </div>
              ) : (
                <div style={{ display: 'grid', gridTemplateColumns: '2.5fr 1.5fr', gap: '2rem' }}>
                  {/* Left Column: Physiological Model Parameters */}
                  <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem' }}>
                    <div className="glass-panel" style={{ padding: '2rem', background: 'rgba(255,255,255,0.01)', border: '1px solid var(--border-color)', borderRadius: '16px', boxShadow: '0 8px 32px 0 rgba(0, 0, 0, 0.37)' }}>
                      <h3 style={{ fontSize: '1.3rem', marginBottom: '0.5rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                        <Zap size={22} style={{ color: 'var(--accent-primary)' }} />
                        Identified Model Multipliers &amp; Discovered Ratios
                      </h3>
                      <p style={{ color: 'var(--text-muted)', fontSize: '0.9rem', marginBottom: '1.5rem', lineHeight: 1.6 }}>
                        BetaDaemon&apos;s 4D MAP CMA-ES optimizer calibrates insulin sensitivity, gastric emptying, hepatic output, and subcutaneous absorption against your real history, then simulates your ODEs to discover your emergent Correction Factor (CF) and Carb Ratio (ICR).
                      </p>

                      {/* Highlight Cards: Model-Discovered CF and ICR */}
                      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(260px, 1fr))', gap: '1.25rem', marginBottom: '1.5rem' }}>
                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(16, 185, 129, 0.12), transparent)', padding: '1.35rem', borderRadius: '16px', border: '1px solid rgba(16, 185, 129, 0.4)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>Model-Discovered Correction Factor (CF)</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.45rem 0', color: '#10b981' }}>
                            ~{Math.round(physiologyData.discovered_cf || 0)} mg/dL / U
                          </div>
                          <div style={{ fontSize: '0.84rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            Expected 5-hour glucose drop per 1U bolus from calibrated ODE physics (Peak action ~{physiologyData.peak_action_min || 60} min).
                          </div>
                        </div>

                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(56, 189, 248, 0.12), transparent)', padding: '1.35rem', borderRadius: '16px', border: '1px solid rgba(56, 189, 248, 0.4)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>Model-Discovered Carb Ratio (ICR)</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.45rem 0', color: '#38bdf8' }}>
                            1 : {Math.round(physiologyData.discovered_icr || 0)}g
                          </div>
                          <div style={{ fontSize: '0.84rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            Grams of carbohydrate covered cleanly by 1U rapid insulin over 5 hours.
                          </div>
                        </div>
                      </div>

                      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(280px, 1fr))', gap: '1.5rem' }}>
                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(20, 184, 166, 0.08), transparent)', borderColor: 'var(--accent-primary)', padding: '1.5rem', borderRadius: '16px', border: '1px solid var(--border-color)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>Insulin Sensitivity Multiplier</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.5rem 0', color: 'var(--text-main)' }}>{physiologyData.insulin_sensitivity_multiplier.toFixed(2)}x</div>
                          <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            {physiologyData.insulin_sensitivity_multiplier > 1.0 ? "You are more sensitive to insulin than average." : "You are more resistant to insulin than average."}
                          </div>
                        </div>

                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(245, 158, 11, 0.08), transparent)', borderColor: 'var(--accent-secondary)', padding: '1.5rem', borderRadius: '16px', border: '1px solid var(--border-color)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>Gastric Emptying Multiplier</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.5rem 0', color: 'var(--text-main)' }}>{physiologyData.gastric_emptying_multiplier.toFixed(2)}x</div>
                          <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            {physiologyData.gastric_emptying_multiplier > 1.0 ? "Your digestion and carb absorption is faster than average." : "Your digestion and carb absorption is slower than average."}
                          </div>
                        </div>

                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(139, 92, 246, 0.08), transparent)', borderColor: 'var(--accent-tertiary)', padding: '1.5rem', borderRadius: '16px', border: '1px solid var(--border-color)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>Endogenous Glucose Prod. (Liver)</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.5rem 0', color: 'var(--text-main)' }}>{physiologyData.egp_multiplier.toFixed(2)}x</div>
                          <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            {physiologyData.egp_multiplier > 1.0 ? "Your liver produces more baseline glucose than average." : "Your liver produces less baseline glucose than average."}
                          </div>
                        </div>

                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(236, 72, 153, 0.08), transparent)', borderColor: '#ec4899', padding: '1.5rem', borderRadius: '16px', border: '1px solid var(--border-color)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>SubQ Absorption Speed (Ktr)</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.5rem 0', color: 'var(--text-main)' }}>{physiologyData.ktr_multiplier ? physiologyData.ktr_multiplier.toFixed(2) : "1.00"}x</div>
                          <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            {(physiologyData.ktr_multiplier || 1.0) >= 1.0 ? "Subcutaneous insulin enters circulation at normal/fast speed." : "Subcutaneous insulin absorbs more slowly into plasma."}
                          </div>
                        </div>

                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(16, 185, 129, 0.08), transparent)', borderColor: '#10b981', padding: '1.5rem', borderRadius: '16px', border: '1px solid var(--border-color)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>Carb Bioavailability</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.5rem 0', color: 'var(--text-main)' }}>{physiologyData.carb_bioavailability_multiplier ? physiologyData.carb_bioavailability_multiplier.toFixed(2) : "1.00"}x</div>
                          <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            {physiologyData.carb_bioavailability_multiplier > 1.0 ? "Carbs have a stronger glycemic impact than average." : "Carbs have a weaker glycemic impact than average."}
                          </div>
                        </div>

                        <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(6, 182, 212, 0.08), transparent)', borderColor: 'var(--accent-cyan)', padding: '1.5rem', borderRadius: '16px', border: '1px solid var(--border-color)' }}>
                          <span className="stat-label" style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--text-muted)' }}>Glucose Disposal Efficiency (Km0)</span>
                          <div className="stat-value" style={{ fontSize: '2.2rem', fontWeight: 800, margin: '0.5rem 0', color: 'var(--text-main)' }}>{physiologyData.km0_multiplier ? physiologyData.km0_multiplier.toFixed(2) : "0.60"}x</div>
                          <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                            {physiologyData.km0_multiplier < 1.0 ? "Your cells dispose of glucose more efficiently at normal BG ranges." : "Your cells dispose of glucose less efficiently at normal BG ranges."}
                          </div>
                        </div>
                      </div>

                      {/* Coherence Gauge */}
                      {physiologyData.coherence && (() => {
                        const coh = physiologyData.coherence;
                        const score = coh.score;
                        const gaugeColor = score >= 85 ? '#10b981' : score >= 65 ? '#f59e0b' : score >= 40 ? '#f97316' : '#ef4444';
                        const radius = 54;
                        const circumference = 2 * Math.PI * radius;
                        const progress = (score / 100) * circumference;
                        return (
                          <div style={{ marginTop: '2rem', paddingTop: '1.5rem', borderTop: '1px solid var(--border-color)' }}>
                            <h4 style={{ fontSize: '1rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)', marginBottom: '1rem', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                              <Activity size={18} style={{ color: gaugeColor }} />
                              Model Coherence
                            </h4>
                            <div style={{ display: 'flex', alignItems: 'center', gap: '2rem' }}>
                              {/* Circular gauge */}
                              <div style={{ position: 'relative', width: '120px', height: '120px', flexShrink: 0 }}>
                                <svg width="120" height="120" viewBox="0 0 130 130" style={{ transform: 'rotate(-90deg)' }}>
                                  <circle cx="65" cy="65" r={radius} fill="none" stroke="var(--border-color)" strokeWidth="8" opacity={0.3} />
                                  <circle cx="65" cy="65" r={radius} fill="none" stroke={gaugeColor} strokeWidth="8" strokeLinecap="round" strokeDasharray={`${progress} ${circumference}`} style={{ transition: 'stroke-dasharray 1s ease-out' }} />
                                </svg>
                                <div style={{ position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%, -50%)', textAlign: 'center' }}>
                                  <div style={{ fontSize: '1.6rem', fontWeight: 700, color: gaugeColor, fontFamily: 'var(--font-mono)' }}>{score.toFixed(0)}</div>
                                  <div style={{ fontSize: '0.65rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.05em' }}>/ 100</div>
                                </div>
                              </div>
                              {/* Rating + description */}
                              <div style={{ flex: 1 }}>
                                <div style={{ display: 'inline-flex', alignItems: 'center', gap: '0.4rem', padding: '0.25rem 0.75rem', borderRadius: '999px', background: `${gaugeColor}20`, color: gaugeColor, fontSize: '0.8rem', fontWeight: 600, marginBottom: '0.5rem' }}>
                                  {score >= 85 ? '✓' : score >= 40 ? '⚠' : '⛔'} {coh.rating}
                                </div>
                                <p style={{ color: 'var(--text-muted)', fontSize: '0.85rem', lineHeight: 1.5, margin: 0 }}>
                                  {score >= 85 ? 'All identified parameters are within clinically expected ranges. The model is physiologically plausible.' : score >= 65 ? 'Some parameters have drifted from clinical norms. Predictions remain usable but may lose accuracy in edge cases.' : 'Multiple parameters have diverged significantly from expected values. Model predictions may be unreliable.'}
                                </p>
                              </div>
                            </div>

                            {/* Flagged parameters */}
                            {coh.flags && coh.flags.length > 0 && (
                              <div style={{ marginTop: '1rem', display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
                                {coh.flags.map((flag: any) => (
                                  <div key={flag.name} style={{ padding: '0.75rem 1rem', borderRadius: '10px', background: flag.severity === 'critical' ? 'rgba(239, 68, 68, 0.08)' : 'rgba(245, 158, 11, 0.08)', border: `1px solid ${flag.severity === 'critical' ? 'rgba(239, 68, 68, 0.25)' : 'rgba(245, 158, 11, 0.25)'}`, fontSize: '0.82rem' }}>
                                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginBottom: '0.3rem' }}>
                                      <span style={{ fontWeight: 600, color: flag.severity === 'critical' ? '#ef4444' : '#f59e0b', textTransform: 'uppercase', fontSize: '0.7rem', letterSpacing: '0.04em' }}>{flag.severity === 'critical' ? '⛔' : '⚠'} {flag.severity}</span>
                                      <span style={{ color: 'var(--text-main)', fontWeight: 600 }}>{flag.name}</span>
                                    </div>
                                    <div style={{ color: 'var(--text-muted)', lineHeight: 1.4 }}>{flag.note}</div>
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
                  <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem' }}>
                    <div className="glass-panel" style={{ padding: '2rem', background: 'rgba(255,255,255,0.01)', border: '1px solid var(--border-color)', borderRadius: '16px', boxShadow: '0 8px 32px 0 rgba(0, 0, 0, 0.37)' }}>
                      <h3 style={{ fontSize: '1.3rem', marginBottom: '0.5rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                        <BookOpen size={22} style={{ color: 'var(--accent-cyan)' }} />
                        Clinical Parameters
                      </h3>
                      <p style={{ color: 'var(--text-muted)', fontSize: '0.9rem', marginBottom: '2rem', lineHeight: 1.5 }}>
                        Your established clinical settings. These represent your real-world settings used for comparison with the model predictions.
                      </p>

                      <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem' }}>
                        <div className="input-group" style={{ marginBottom: 0 }}>
                          <label style={{ fontSize: '0.9rem', color: 'var(--text-main)', display: 'block', marginBottom: '0.5rem', fontWeight: 500 }}>Insulin-to-Carb Ratio (ICR)</label>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                            <input type="number" step="0.5" min="1" value={clinicalSettings.icr}
                              style={{ width: '90px', padding: '0.5rem 0.75rem', borderRadius: '8px', background: 'var(--bg-darker)', border: '1px solid var(--border-color)', color: 'var(--text-main)', fontSize: '1rem' }}
                              onChange={(e) => {
                                const val = parseFloat(e.target.value) || 10;
                                setClinicalSettings(prev => ({ ...prev, icr: val }));
                              }}
                              onBlur={() => saveClinicalSettings()}
                            />
                            <span style={{ fontSize: '0.9rem', color: 'var(--text-muted)' }}>g/U (1U covers {clinicalSettings.icr}g carbs)</span>
                          </div>
                        </div>

                        <div className="input-group" style={{ marginBottom: 0 }}>
                          <label style={{ fontSize: '0.9rem', color: 'var(--text-main)', display: 'block', marginBottom: '0.5rem', fontWeight: 500 }}>Correction Factor (ISF)</label>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                            <input type="number" step="1" min="1" value={clinicalSettings.cf}
                              style={{ width: '90px', padding: '0.5rem 0.75rem', borderRadius: '8px', background: 'var(--bg-darker)', border: '1px solid var(--border-color)', color: 'var(--text-main)', fontSize: '1rem' }}
                              onChange={(e) => {
                                const val = parseFloat(e.target.value) || 40;
                                setClinicalSettings(prev => ({ ...prev, cf: val }));
                              }}
                              onBlur={() => saveClinicalSettings()}
                            />
                            <span style={{ fontSize: '0.9rem', color: 'var(--text-muted)' }}>mg/dL/U (1U drops BG by {clinicalSettings.cf} mg/dL)</span>
                          </div>
                        </div>

                        <div className="input-group" style={{ marginBottom: 0 }}>
                          <label style={{ fontSize: '0.9rem', color: 'var(--text-main)', display: 'block', marginBottom: '0.5rem', fontWeight: 500 }}>Target Glucose</label>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                            <input type="number" step="5" min="70" max="180" value={clinicalSettings.target_bg}
                              style={{ width: '90px', padding: '0.5rem 0.75rem', borderRadius: '8px', background: 'var(--bg-darker)', border: '1px solid var(--border-color)', color: 'var(--text-main)', fontSize: '1rem' }}
                              onChange={(e) => {
                                const val = parseFloat(e.target.value) || 110;
                                setClinicalSettings(prev => ({ ...prev, target_bg: val }));
                              }}
                              onBlur={() => saveClinicalSettings()}
                            />
                            <span style={{ fontSize: '0.9rem', color: 'var(--text-muted)' }}>mg/dL (optimal steady-state target)</span>
                          </div>
                        </div>
                      </div>
                    </div>
                  </div>
                </div>
              )}
            </div>
          ) : activeTab === 'casestudies' ? (
            <CaseStudiesTab theme={theme} />
          ) : activeTab === 'ablation' ? (
            <AblationTab />
          ) : activeTab === 'report' ? (
            <EndoReportTab theme={theme} />
          ) : isLoading ? (
            <SimsLoadingScreen />
          ) : results ? (
            <div style={{ display: 'flex', flexDirection: 'column', gap: '0.75rem', flex: 1, minHeight: 0 }}>

              {results.is_coherent === false && (
                <div style={{
                  padding: '1rem',
                  backgroundColor: 'rgba(239, 68, 68, 0.1)',
                  border: '1px solid rgba(239, 68, 68, 0.4)',
                  borderRadius: '12px',
                  display: 'flex',
                  alignItems: 'flex-start',
                  gap: '0.75rem',
                  color: 'rgb(252, 165, 165)'
                }}>
                  <svg style={{ width: '20px', height: '20px', flexShrink: 0, marginTop: '2px', color: '#ef4444' }} fill="none" viewBox="0 0 24 24" stroke="currentColor">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-3L13.732 4c-.77-1.333-2.694-1.333-3.464 0L3.34 16c-.77 1.333.192 3 1.732 3z" />
                  </svg>
                  <div>
                    <h4 style={{ margin: '0 0 0.25rem 0', fontWeight: 600, color: '#fca5a5' }}>Safety Check Failed: Incoherent Model</h4>
                    <p style={{ margin: 0, fontSize: '0.875rem', lineHeight: '1.4' }}>
                      {results.coherence_reason} Bolus recommendations may be highly unreliable. Please use caution and consider manually adjusting or switching to a more stable model.
                    </p>
                  </div>
                </div>
              )}

              {/* Stability Assessment Banner */}
              {results.stability && (() => {
                const s = results.stability;
                const colors: Record<string, { bg: string; border: string; icon: string; label: string }> = {
                  high: { bg: 'rgba(16, 185, 129, 0.08)', border: 'rgba(16, 185, 129, 0.4)', icon: '✓', label: 'HIGH CONFIDENCE' },
                  medium: { bg: 'rgba(245, 158, 11, 0.08)', border: 'rgba(245, 158, 11, 0.4)', icon: '⚠', label: 'MEDIUM CONFIDENCE' },
                  low: { bg: 'rgba(239, 68, 68, 0.08)', border: 'rgba(239, 68, 68, 0.4)', icon: '⛔', label: 'LOW CONFIDENCE — VOLATILE' },
                };
                const c = colors[s.confidence] || colors.medium;
                return (
                  <div style={{
                    background: c.bg,
                    border: `1px solid ${c.border}`,
                    borderRadius: '16px',
                    padding: '1rem 1.25rem',
                    marginBottom: '0.75rem',
                    display: 'flex',
                    flexDirection: 'column',
                    gap: '0.5rem'
                  }}>
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                        <span style={{ fontSize: '1.1rem' }}>{c.icon}</span>
                        <span style={{ fontSize: '0.8rem', fontWeight: 700, textTransform: 'uppercase' as const, letterSpacing: '0.05em', color: c.border }}>{c.label}</span>
                      </div>
                      {s.raw_dose !== s.smoothed_dose && (
                        <div style={{ fontSize: '0.8rem', color: 'var(--text-secondary)' }}>
                          Raw: {s.raw_dose.toFixed(1)}U → Smoothed: {s.smoothed_dose.toFixed(1)}U
                        </div>
                      )}
                    </div>
                    {s.confidence_note && (
                      <p style={{ margin: 0, fontSize: '0.85rem', color: 'var(--text-secondary)', lineHeight: '1.4' }}>
                        {s.confidence_note}
                      </p>
                    )}
                    {!s.is_stable && (
                      <div style={{ fontSize: '0.8rem', color: 'var(--text-tertiary)', fontStyle: 'italic' }}>
                        σ = {Math.sqrt(s.variance).toFixed(2)}U — Wait for 1-2 additional CGM ticks before dosing.
                      </div>
                    )}
                  </div>
                );
              })()}

              <div className="top-row" style={{ marginBottom: 0 }}>
                {parsedSchedule && !parsedSchedule.isSplit ? (
                  <div className="result-cards" style={{ flex: 1, marginBottom: 0 }}>
                    <div className="stat-card highlight" title="Immediate discrete bolus.">
                      <span className="stat-label">Immediate</span>
                      <div className="stat-value">{parsedSchedule.immediateU.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                      <div style={{ fontSize: '0.72rem', color: 'var(--text-secondary)', marginTop: '0.2rem' }}>
                        {parsedSchedule.immediateU > 0
                          ? parsedSchedule.preBolusMin > 0
                            ? `Pre-bolus ${parsedSchedule.preBolusMin}m`
                            : parsedSchedule.preBolusMin < 0
                              ? `Post-bolus +${Math.abs(parsedSchedule.preBolusMin)}m`
                              : 'At meal'
                          : 'None'}
                      </div>
                    </div>
                    <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(245, 158, 11, 0.12), transparent)', borderColor: 'var(--accent-secondary)' }} title="Continuous extended/square-wave SC infusion.">
                      <span className="stat-label">Extended Wave</span>
                      <div className="stat-value">{parsedSchedule.extendedU.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                      <div style={{ fontSize: '0.72rem', color: 'var(--text-secondary)', marginTop: '0.2rem' }}>
                        {parsedSchedule.extendedU > 0
                          ? `over ${parsedSchedule.extendedDurMin} min (start +${parsedSchedule.extendedStartMin}m)`
                          : 'None'}
                      </div>
                    </div>
                    <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(14, 165, 233, 0.1), transparent)', borderColor: 'var(--accent-tertiary)' }} title="Optional late discrete follow-up bolus.">
                      <span className="stat-label">Follow-Up</span>
                      <div className="stat-value">{parsedSchedule.followUpU.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                      <div style={{ fontSize: '0.72rem', color: 'var(--text-secondary)', marginTop: '0.2rem' }}>
                        {parsedSchedule.followUpU > 0 ? `@ +${parsedSchedule.followUpMin}m` : 'None'}
                      </div>
                    </div>
                    <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(5, 150, 105, 0.1), transparent)', borderColor: 'var(--accent-emerald)' }} title="Total planned insulin across immediate, extended wave, and follow-up.">
                      <span className="stat-label">Total Plan</span>
                      <div className="stat-value">{parsedSchedule.totalU.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                      <div style={{ fontSize: '0.72rem', color: 'var(--text-secondary)', marginTop: '0.2rem' }}>
                        Manual Mode Wave
                      </div>
                    </div>
                  </div>
                ) : (
                  <div className="result-cards" style={{ flex: 1, marginBottom: 0 }}>
                    <div className="stat-card highlight" title="The amount of insulin to deliver immediately right now.">
                      <span className="stat-label">Immediate</span>
                      <div className="stat-value">{results.bolus_plan.ImmediateUnits.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                    </div>
                    <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(245, 158, 11, 0.12), transparent)', borderColor: 'var(--accent-secondary)' }} title="The amount of insulin to deliver later to cover future glucose spikes.">
                      <span className="stat-label">Delayed Split</span>
                      <div className="stat-value">{results.bolus_plan.DelayedUnits.toFixed(1)} <span style={{ fontSize: '1rem' }}>U</span></div>
                    </div>
                    <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(14, 165, 233, 0.1), transparent)', borderColor: 'var(--accent-tertiary)' }} title={results.bolus_plan.PreBolusMin < 0 ? "The number of minutes you should wait AFTER eating BEFORE you take the Immediate bolus." : "The number of minutes you should wait AFTER taking the Immediate bolus BEFORE you start eating."}>
                      <span className="stat-label">{results.bolus_plan.PreBolusMin < 0 ? 'Post-Bolus' : 'Pre-Bolus'}</span>
                      <div className="stat-value">{Math.abs(results.bolus_plan.PreBolusMin)} <span style={{ fontSize: '1rem' }}>min</span></div>
                    </div>
                    <div className="stat-card" style={{ background: 'linear-gradient(180deg, rgba(5, 150, 105, 0.1), transparent)', borderColor: 'var(--accent-emerald)' }} title="The number of minutes AFTER you eat when you should deliver the Delayed bolus (Omnipod Automated Mode compatible).">
                      <span className="stat-label">Delay At</span>
                      <div className="stat-value">{results.bolus_plan.DelayMin} <span style={{ fontSize: '1rem' }}>min</span></div>
                    </div>
                  </div>
                )}
              </div>

              {/* Clinical ICR Recommendation */}
              {results.clinical_recommendation && results.clinical_recommendation.total_dose > 0 && (
                <div style={{
                  background: 'linear-gradient(135deg, rgba(168, 85, 247, 0.06), rgba(139, 92, 246, 0.03))',
                  border: '1px solid rgba(168, 85, 247, 0.25)',
                  borderRadius: '16px',
                  padding: '1rem 1.25rem',
                  marginBottom: '0rem',
                  display: 'flex',
                  alignItems: 'center',
                  gap: '1rem',
                  flexWrap: 'wrap'
                }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flex: '0 0 auto' }}>
                    <div style={{ width: '36px', height: '36px', borderRadius: '10px', background: 'linear-gradient(135deg, #a855f7, #7c3aed)', display: 'flex', alignItems: 'center', justifyContent: 'center', fontSize: '1.1rem' }}>
                      📋
                    </div>
                    <div>
                      <div style={{ fontSize: '0.8rem', fontWeight: 700, textTransform: 'uppercase' as const, letterSpacing: '0.05em', color: '#a855f7' }}>Your ICR Suggests</div>
                      <div style={{ fontSize: '0.75rem', color: 'var(--text-tertiary)' }}>Based on your clinical ratios (1:{results.clinical_recommendation.icr})</div>
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: '1rem', flex: 1, justifyContent: 'flex-end', flexWrap: 'wrap' }}>
                    {results.clinical_recommendation.carb_dose > 0 && (
                      <div style={{ textAlign: 'center', minWidth: '80px' }}>
                        <div style={{ fontSize: '0.7rem', color: 'var(--text-tertiary)', textTransform: 'uppercase', fontWeight: 600 }}>Carb Cover</div>
                        <div style={{ fontSize: '1.4rem', fontWeight: 700, color: '#c084fc' }}>{results.clinical_recommendation.carb_dose.toFixed(1)}<span style={{ fontSize: '0.8rem', fontWeight: 400 }}>U</span></div>
                      </div>
                    )}
                    {results.clinical_recommendation.correction_dose > 0 && (
                      <div style={{ textAlign: 'center', minWidth: '80px' }}>
                        <div style={{ fontSize: '0.7rem', color: 'var(--text-tertiary)', textTransform: 'uppercase', fontWeight: 600 }}>Correction</div>
                        <div style={{ fontSize: '1.4rem', fontWeight: 700, color: '#c084fc' }}>{results.clinical_recommendation.correction_dose.toFixed(1)}<span style={{ fontSize: '0.8rem', fontWeight: 400 }}>U</span></div>
                      </div>
                    )}
                    <div style={{ textAlign: 'center', minWidth: '80px', borderLeft: '1px solid rgba(168, 85, 247, 0.2)', paddingLeft: '1rem' }}>
                      <div style={{ fontSize: '0.7rem', color: 'var(--text-tertiary)', textTransform: 'uppercase', fontWeight: 600 }}>ICR Total</div>
                      <div style={{ fontSize: '1.6rem', fontWeight: 700, color: '#a855f7' }}>{results.clinical_recommendation.total_dose.toFixed(1)}<span style={{ fontSize: '0.8rem', fontWeight: 400 }}>U</span></div>
                    </div>
                  </div>
                </div>
              )}

              <div style={{ display: 'flex', gap: '1rem', flexWrap: 'wrap', alignItems: 'flex-start' }}>
                {results.confidence_metrics && (
                  <div style={{
                    flex: 1,
                    minWidth: '250px',
                    background: 'rgba(30, 41, 59, 0.4)',
                    border: '1px solid var(--border-color)',
                    padding: '1rem',
                    borderRadius: '16px',
                    display: 'flex',
                    flexDirection: 'column',
                    gap: '0.75rem'
                  }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                      <div style={{ padding: '0.5rem', background: 'rgba(14, 165, 233, 0.1)', borderRadius: '8px', color: 'var(--accent-primary)' }}>
                        <Activity size={20} />
                      </div>
                      <div>
                        <div style={{ fontSize: '0.85rem', color: 'var(--text-secondary)', fontWeight: 600, textTransform: 'uppercase', letterSpacing: '0.05em' }}>Safe Dosage Ranges</div>
                        <div style={{ fontSize: '0.8rem', color: 'var(--text-tertiary)', marginTop: '0.1rem' }}>Based on evaluated near-optimal trajectories within safety margin</div>
                      </div>
                    </div>

                    <div style={{ display: 'flex', gap: '0.75rem', flexWrap: 'wrap' }}>
                      <div style={{ flex: 1, minWidth: '120px', background: 'rgba(0,0,0,0.2)', padding: '0.5rem 0.75rem', borderRadius: '12px', borderLeft: '3px solid var(--accent-primary)' }}>
                        <div style={{ fontSize: '0.75rem', color: 'var(--text-tertiary)', textTransform: 'uppercase', fontWeight: 600, marginBottom: '0.25rem' }}>Immediate</div>
                        <div style={{ fontSize: '1rem', fontWeight: 700, color: 'var(--text-primary)' }}>
                          {results.confidence_metrics.min_immediate_dose.toFixed(1)}U <span style={{ color: 'var(--text-secondary)', fontWeight: 400, fontSize: '0.8rem', margin: '0 0.15rem' }}>to</span> {results.confidence_metrics.max_immediate_dose.toFixed(1)}U
                        </div>
                      </div>

                      <div style={{ flex: 1, minWidth: '120px', background: 'rgba(0,0,0,0.2)', padding: '0.5rem 0.75rem', borderRadius: '12px', borderLeft: '3px solid var(--accent-secondary)' }}>
                        <div style={{ fontSize: '0.75rem', color: 'var(--text-tertiary)', textTransform: 'uppercase', fontWeight: 600, marginBottom: '0.25rem' }}>Delayed</div>
                        <div style={{ fontSize: '1rem', fontWeight: 700, color: 'var(--text-primary)' }}>
                          {results.confidence_metrics.min_delayed_dose.toFixed(1)}U <span style={{ color: 'var(--text-secondary)', fontWeight: 400, fontSize: '0.8rem', margin: '0 0.15rem' }}>to</span> {results.confidence_metrics.max_delayed_dose.toFixed(1)}U
                        </div>
                      </div>

                      <div style={{ flex: 1, minWidth: '120px', background: 'rgba(0,0,0,0.2)', padding: '0.5rem 0.75rem', borderRadius: '12px', borderLeft: '3px solid var(--text-primary)' }}>
                        <div style={{ fontSize: '0.75rem', color: 'var(--text-tertiary)', textTransform: 'uppercase', fontWeight: 600, marginBottom: '0.25rem' }}>Total Dose</div>
                        <div style={{ fontSize: '1rem', fontWeight: 700, color: 'var(--text-primary)' }}>
                          {results.confidence_metrics.min_total_dose.toFixed(1)}U <span style={{ color: 'var(--text-secondary)', fontWeight: 400, fontSize: '0.8rem', margin: '0 0.15rem' }}>to</span> {results.confidence_metrics.max_total_dose.toFixed(1)}U
                        </div>
                      </div>
                    </div>
                  </div>
                )}

              {/* Take Action */}
              {results && (
                <div style={{ flex: 1, minWidth: '250px', display: 'flex', flexDirection: 'column', gap: '0.75rem', background: 'rgba(30, 41, 59, 0.4)', border: '1px solid var(--border-color)', padding: '1rem', borderRadius: '16px' }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                    <div style={{ padding: '0.5rem', background: 'linear-gradient(135deg, rgba(16, 185, 129, 0.2), rgba(20, 184, 166, 0.1))', borderRadius: '8px', color: 'var(--accent-emerald)' }}>
                      <Zap size={20} />
                    </div>
                    <div>
                      <div style={{ fontSize: '0.85rem', color: 'var(--text-secondary)', fontWeight: 600, textTransform: 'uppercase', letterSpacing: '0.05em' }}>Execute & Log Plan</div>
                      <div style={{ fontSize: '0.8rem', color: 'var(--text-tertiary)', marginTop: '0.1rem' }}>Automatically record meal and bolus timings to your log data</div>
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: '0.75rem', flexWrap: 'wrap', marginTop: '0.5rem' }}>
                    <div style={{ flex: 1, minWidth: '65px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                      <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>Imm (U)</label>
                      <input type="number" step="0.1" value={executeOverride.immediate} onChange={(e) => setExecuteOverride({...executeOverride, immediate: parseFloat(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                    </div>
                    <div style={{ flex: 1, minWidth: '65px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                      <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>Pre (m)</label>
                      <input type="number" step="5" value={executeOverride.preBolusMin} onChange={(e) => setExecuteOverride({...executeOverride, preBolusMin: parseInt(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                    </div>
                    {parsedSchedule && !parsedSchedule.isSplit ? (
                      <>
                        <div style={{ flex: 1, minWidth: '65px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>Ext (U)</label>
                          <input type="number" step="0.1" value={executeOverride.extendedUnits} onChange={(e) => setExecuteOverride({...executeOverride, extendedUnits: parseFloat(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                        </div>
                        <div style={{ flex: 1, minWidth: '65px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>Dur (m)</label>
                          <input type="number" step="15" min="0" max="480" value={executeOverride.extendedDurationMin} onChange={(e) => setExecuteOverride({...executeOverride, extendedDurationMin: parseInt(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                        </div>
                        <div style={{ flex: 1, minWidth: '65px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>Ext +m</label>
                          <input type="number" step="5" min="0" value={executeOverride.extendedStartMin} onChange={(e) => setExecuteOverride({...executeOverride, extendedStartMin: parseInt(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                        </div>
                        <div style={{ flex: 1, minWidth: '65px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>FU (U)</label>
                          <input type="number" step="0.1" min="0" value={executeOverride.followUpUnits} onChange={(e) => setExecuteOverride({...executeOverride, followUpUnits: parseFloat(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                        </div>
                        <div style={{ flex: 1, minWidth: '65px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>FU +m</label>
                          <input type="number" step="15" min="0" value={executeOverride.followUpMin} onChange={(e) => setExecuteOverride({...executeOverride, followUpMin: parseInt(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                        </div>
                      </>
                    ) : (
                      <>
                        <div style={{ flex: 1, minWidth: '70px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>Del (U)</label>
                          <input type="number" step="0.1" value={executeOverride.delayed} onChange={(e) => setExecuteOverride({...executeOverride, delayed: parseFloat(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                        </div>
                        <div style={{ flex: 1, minWidth: '70px', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <label style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>Del (min)</label>
                          <input type="number" step="5" value={executeOverride.delayMin} onChange={(e) => setExecuteOverride({...executeOverride, delayMin: parseInt(e.target.value) || 0})} style={{ padding: '0.4rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-darker)', color: 'var(--text-main)', fontSize: '0.85rem', width: '100%' }} />
                        </div>
                      </>
                    )}
                  </div>
                  
                  <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap' }}>
                    <input
                      type="text"
                      placeholder="Add a note (optional)..."
                      id="execute-note-input"
                      style={{
                        flex: 1, minWidth: '150px', padding: '0.6rem 0.75rem', borderRadius: '10px',
                        border: '1px solid var(--border-color)', background: 'var(--bg-darker)',
                        color: 'var(--text-main)', fontSize: '0.85rem'
                      }}
                    />
                    <div style={{ display: 'flex', gap: '0.5rem' }}>
                      <button
                        className="action-btn"
                        disabled={logbookSaving}
                        style={{ whiteSpace: 'nowrap', padding: '0.6rem 1rem', background: 'rgba(255, 255, 255, 0.05)', color: 'var(--text-secondary)', border: '1px solid var(--border-color)', borderRadius: '10px', fontWeight: 600, cursor: 'pointer' }}
                        onClick={async () => {
                          setLogbookSaving(true);
                          const noteEl = document.getElementById('execute-note-input') as HTMLInputElement;
                          const note = noteEl?.value || null;
                          const modelNames: Record<string, string> = {
                            'stubbington': 'Stubbington-Padova',
                            'uva_padova_baseline': 'UVA/Padova (Dalla Man 2014)',
                            'hovorka': 'Hovorka'
                          };
                          let logCarbs = formData.carbs_g;
                          let logFat = formData.fat_g;
                          let logProtein = formData.protein_g;
                          if (optimizeMealComponents.length > 0) {
                            logCarbs = 0; logFat = 0; logProtein = 0;
                            optimizeMealComponents.forEach((mc: any) => {
                              const f = foods.find((x: any) => x.id === mc.foodId);
                              if (f) {
                                logCarbs += f.carbs_g * mc.servings;
                                logFat += f.fat_g * mc.servings;
                                logProtein += f.protein_g * mc.servings;
                              }
                            });
                          }
                          const entry = {
                            starting_bg: results.bg_curve[0],
                            model_name: modelNames[formData.model_type] || formData.model_type,
                            lstm_enabled: formData.enable_lstm,
                            meal_carbs_g: logCarbs,
                            meal_fat_g: logFat,
                            meal_protein_g: logProtein,
                            recommended_immediate: executeOverride.immediate,
                            recommended_delayed: parsedSchedule && !parsedSchedule.isSplit
                              ? Math.round((executeOverride.extendedUnits + executeOverride.followUpUnits) * 10) / 10
                              : executeOverride.delayed,
                            recommended_delay_min: parsedSchedule && !parsedSchedule.isSplit
                              ? (executeOverride.extendedUnits > 0 ? executeOverride.extendedStartMin : executeOverride.followUpMin)
                              : executeOverride.delayMin,
                            recommended_prebolus_min: executeOverride.preBolusMin,
                            user_notes: note,
                            predicted_trajectory: results.bg_curve,
                          };
                          try {
                            await fetch('http://localhost:8080/api/logbook', {
                              method: 'POST',
                              headers: { 'Content-Type': 'application/json' },
                              body: JSON.stringify(entry)
                            });
                            if (noteEl) noteEl.value = '';
                            alert('Saved to logbook (Simulation Only)');
                          } catch (e) {
                            alert('Failed to save to logbook');
                          }
                          setLogbookSaving(false);
                        }}
                      >
                        Save Only
                      </button>
                      <button
                        className="action-btn primary"
                        disabled={logbookSaving}
                        style={{ whiteSpace: 'nowrap', padding: '0.6rem 1rem', background: 'var(--accent-emerald)', color: '#0f172a', border: 'none', borderRadius: '10px', fontWeight: 700, cursor: 'pointer', boxShadow: '0 0 10px rgba(16, 185, 129, 0.3)' }}
                        onClick={async () => {
                          setLogbookSaving(true);
                          const noteEl = document.getElementById('execute-note-input') as HTMLInputElement;
                          const note = noteEl?.value || null;
                          const modelNames: Record<string, string> = {
                            'stubbington': 'Stubbington-Padova',
                            'uva_padova_baseline': 'UVA/Padova (Dalla Man 2014)',
                            'hovorka': 'Hovorka'
                          };
                          let logCarbs = formData.carbs_g;
                          let logFat = formData.fat_g;
                          let logProtein = formData.protein_g;
                          let logSugar = formData.sugar_g;
                          let logFiber = formData.fiber_g;
                          let logName = formData.name || "Optimized Meal";
                          if (optimizeMealComponents.length > 0) {
                            logCarbs = 0; logFat = 0; logProtein = 0; logSugar = 0; logFiber = 0;
                            const names: string[] = [];
                            optimizeMealComponents.forEach((mc: any) => {
                              const f = foods.find((x: any) => x.id === mc.foodId);
                              if (f) {
                                logCarbs += f.carbs_g * mc.servings;
                                logFat += f.fat_g * mc.servings;
                                logProtein += f.protein_g * mc.servings;
                                logSugar += f.sugar_g * mc.servings;
                                logFiber += f.fiber_g * mc.servings;
                                names.push(`${mc.servings}x ${f.name}`);
                              }
                            });
                            logName = names.join(" + ");
                          }
                          const logbookEntry = {
                            starting_bg: results.bg_curve[0],
                            model_name: modelNames[formData.model_type] || formData.model_type,
                            lstm_enabled: formData.enable_lstm,
                            meal_carbs_g: logCarbs,
                            meal_fat_g: logFat,
                            meal_protein_g: logProtein,
                            recommended_immediate: results.bolus_plan.ImmediateUnits,
                            recommended_delayed: results.bolus_plan.DelayedUnits,
                            recommended_delay_min: results.bolus_plan.DelayMin,
                            recommended_prebolus_min: results.bolus_plan.PreBolusMin,
                            user_notes: note,
                            predicted_trajectory: results.bg_curve,
                          };
                          const payload = {
                            name: logName,
                            carbs_g: logCarbs,
                            fat_g: logFat,
                            protein_g: logProtein,
                            sugar_g: logSugar,
                            fiber_g: logFiber,
                            glycemic_index: formData.glycemic_index,
                            delivery_mode: results.delivery_mode || formData.delivery_mode,
                            immediate_units: executeOverride.immediate,
                            delayed_units: executeOverride.delayed,
                            extended_units: executeOverride.extendedUnits,
                            extended_duration_min: executeOverride.extendedDurationMin,
                            extended_start_min: executeOverride.extendedStartMin,
                            follow_up_units: executeOverride.followUpUnits,
                            follow_up_min: executeOverride.followUpMin,
                            prebolus_min: executeOverride.preBolusMin,
                            delay_min: executeOverride.delayMin,
                            logbook_entry: logbookEntry,
                          };
                          try {
                            const resp = await fetch('http://localhost:8080/api/log/execute', {
                              method: 'POST',
                              headers: { 'Content-Type': 'application/json' },
                              body: JSON.stringify(payload)
                            });
                            if (!resp.ok) throw new Error("Server error");
                            if (noteEl) noteEl.value = '';
                            alert('Plan executed and logged successfully!');
                          } catch (e) {
                            alert('Failed to execute plan');
                          }
                          setLogbookSaving(false);
                        }}
                      >
                        {logbookSaving ? 'Executing...' : 'Execute & Log'}
                      </button>
                    </div>
                  </div>
                </div>
              )}
            </div>

              {results.bg_curve.some(bg => bg < 70) && (
                <div style={{ background: 'rgba(239, 68, 68, 0.12)', border: '1px solid rgba(239, 68, 68, 0.4)', padding: '1rem', borderRadius: '16px', display: 'flex', alignItems: 'center', gap: '1rem', color: '#ef4444', fontWeight: 800 }}>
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
                  gridTemplateColumns: layoutView === 'split' ? '1fr 1fr' : '1fr',
                  gap: '1.5rem',
                  marginTop: '0.5rem',
                  minHeight: 0
                }}
              >

                {/* Animated Physiological Dashboard */}
                {currentState && (layoutView === 'split' || layoutView === 'flow') && (
                  <div className="dashboard-section glass-panel" style={{ margin: 0, display: 'flex', flexDirection: 'column', justifyContent: 'space-between', padding: '1.5rem', flex: 1, minHeight: 0 }}>
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
                      <div style={{ display: 'flex', flexDirection: 'column' }}>
                        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>
                          {(results.model_type || formData.model_type) === 'hovorka'
                            ? 'Hovorka Physiology Flow'
                            : (results.model_type || formData.model_type) === 'uva_padova_baseline'
                              ? 'UVA/Padova (Dalla Man) Physiology Flow'
                              : 'Stubbington-Padova Physiology Flow'}
                        </h2>
                        <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                          {diagramMode === 'anatomical'
                            ? ((results.model_type || formData.model_type) === 'hovorka'
                                ? 'Visualizing subcutaneous depots, circulatory tracks, and organ disposal'
                                : '47-state EnKF posterior: SC transit depots, multi-stream gut, liver, and GLUT4 disposal')
                            : 'Compartmental modeling schematic representation'}
                        </span>
                      </div>
                      <div className="timeline-badge" style={{ fontSize: '0.9rem', padding: '0.4rem 0.8rem', background: 'var(--accent-cyan)', color: '#000', fontWeight: 'bold' }}>
                        T {currentState.time_min > 0 ? '+' : ''}{currentState.time_min} min
                      </div>
                    </div>

                    <PhysiologicalDiagram state={currentState} theme={theme} mode={diagramMode} infusionSite={formData.infusion_site} modelType={results.model_type || formData.model_type} />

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
                  <div className="glass-panel" style={{ padding: '1.5rem', display: 'flex', flexDirection: 'column', justifyContent: 'space-between', flex: 1, minHeight: 0 }}>
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
                      <div style={{ display: 'flex', flexDirection: 'column' }}>
                        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.4rem', margin: 0 }}>Glucose Prediction Curve</h2>
                        <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)', marginTop: '0.1rem' }}>
                          {results.schedule_breakdown ? `Schedule: ${results.schedule_breakdown}` : 'Simulated glycemic response under insulin bolus plan'}
                        </span>
                      </div>
                      {parsedSchedule && (parsedSchedule.chartWaves.length > 0 || parsedSchedule.chartBoluses.length > 0) && (
                        <div style={{ display: 'flex', gap: '0.75rem', alignItems: 'center', fontSize: '0.72rem', color: 'var(--text-secondary)', flexWrap: 'wrap' }}>
                          {parsedSchedule.chartBoluses.length > 0 && (
                            <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}>
                              <span style={{ width: '10px', height: '2px', background: '#14b8a6', display: 'inline-block' }} /> Bolus Marker
                            </span>
                          )}
                          {parsedSchedule.chartWaves.length > 0 && (
                            <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}>
                              <span style={{ width: '12px', height: '10px', background: 'rgba(245, 158, 11, 0.25)', border: '1px dashed #f59e0b', display: 'inline-block', borderRadius: '2px' }} /> Extended Wave
                            </span>
                          )}
                        </div>
                      )}
                    </div>

                    <div className="chart-container" style={{ flex: 1, minHeight: 0, height: '100%', marginTop: 0 }}>
                      <ResponsiveContainer width="100%" height="100%">
                        <ComposedChart data={chartData} margin={{ top: 18, right: 10, left: -20, bottom: 0 }}>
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
                            allowDataOverflow={true}
                            fontSize={11}
                          />
                          <Tooltip content={<CustomTooltip />} />
                          <ReferenceLine y={120} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />
                          <ReferenceLine y={90} stroke="#ef4444" strokeOpacity={0.3} strokeDasharray="8 8" />

                          {/* Shaded Extended Wave Delivery Bars */}
                          {parsedSchedule?.chartWaves.map((w, idx) => (
                            <ReferenceArea
                              key={`wave-${idx}`}
                              x1={w.x1}
                              x2={w.x2}
                              fill="rgba(245, 158, 11, 0.16)"
                              stroke="#f59e0b"
                              strokeOpacity={0.55}
                              strokeDasharray="4 4"
                              label={{ value: w.label, position: 'insideTopLeft', fill: '#f59e0b', fontSize: 11, fontWeight: 700 }}
                            />
                          ))}

                          {/* Discrete Bolus Delivery Markers */}
                          {parsedSchedule?.chartBoluses.map((b, idx) => (
                            <ReferenceLine
                              key={`bolus-${idx}`}
                              x={b.x}
                              stroke={b.color}
                              strokeWidth={2}
                              strokeDasharray="3 3"
                              strokeOpacity={0.85}
                              label={{ value: b.label, position: 'top', fill: b.color, fontSize: 11, fontWeight: 700 }}
                            />
                          ))}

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
                            isAnimationActive={false}
                            connectNulls={true}
                          />
                          <Line
                            type="monotone"
                            dataKey="predicted_bg"
                            stroke="var(--accent-cyan)"
                            strokeWidth={5}
                            dot={false}
                            name="Current Prediction"
                            filter="drop-shadow(0 0 8px var(--glow-cyan))"
                            isAnimationActive={false}
                            connectNulls={true}
                          />
                        </ComposedChart>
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

      {isSimulationSettingsOpen && (
        <div style={{ position: 'fixed', top: 0, left: 0, right: 0, bottom: 0, backgroundColor: 'rgba(0,0,0,0.7)', zIndex: 1000, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
          <div style={{ background: 'var(--bg-color)', padding: '2rem', borderRadius: '12px', width: '90%', maxWidth: '500px', border: '1px solid var(--border-color)', maxHeight: '90vh', overflowY: 'auto' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
              <h2 style={{ margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)' }}>Simulation Settings</h2>
              <button onClick={() => setIsSimulationSettingsOpen(false)} style={{ background: 'none', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', fontSize: '1.5rem' }}>✕</button>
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
              <div className="input-group" style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', marginTop: '10px' }}>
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
                <div className="input-group" style={{ marginTop: '10px' }}>
                  <label style={{ color: 'var(--accent-secondary)' }}>Manual Insulin (Units)</label>
                  <input type="number" name="manual_bolus" value={formData.manual_bolus} onChange={handleInputChange} step="0.1" style={{ borderColor: 'var(--accent-secondary)' }} />
                </div>
              )}
              <div className="input-group" style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', marginTop: '10px' }}>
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
            
            <div style={{ marginTop: '2rem', display: 'flex', justifyContent: 'flex-end' }}>
              <button className="primary" onClick={() => setIsSimulationSettingsOpen(false)}>Done</button>
            </div>
          </div>
        </div>
      )}

      {isFoodLibraryModalOpen && (
        <div style={{ position: 'fixed', top: 0, left: 0, right: 0, bottom: 0, backgroundColor: 'rgba(0,0,0,0.7)', zIndex: 1000, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
          <div style={{ background: 'var(--bg-color)', padding: '2rem', borderRadius: '12px', width: '90%', maxWidth: '600px', border: '1px solid var(--border-color)', maxHeight: '90vh', overflowY: 'auto' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem' }}>
              <h2 style={{ margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)' }}>Food Library</h2>
              <button onClick={() => setIsFoodLibraryModalOpen(false)} style={{ background: 'none', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', fontSize: '1.5rem' }}>✕</button>
            </div>

            <div style={{ marginBottom: '2rem' }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1rem' }}>
                <h3 style={{ color: 'var(--text-primary)', margin: 0 }}>Saved Foods</h3>
                <input
                  type="text"
                  placeholder="Search foods..."
                  value={foodSearchQuery}
                  onChange={e => setFoodSearchQuery(e.target.value)}
                  style={{ padding: '0.5rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-secondary)', color: 'var(--text-main)' }}
                />
              </div>
              {foods.length === 0 ? (
                <p style={{ color: 'var(--text-muted)' }}>No foods saved yet.</p>
              ) : (
                <div style={{ display: 'grid', gap: '0.5rem' }}>
                  {foods.filter(f => f.name.toLowerCase().includes(foodSearchQuery.toLowerCase()) || f.category.toLowerCase().includes(foodSearchQuery.toLowerCase())).map(f => (
                    <div key={f.id} style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', background: 'var(--bg-secondary)', padding: '0.75rem', borderRadius: '6px' }}>
                      <div>
                        <strong>{f.name}</strong> <span style={{ color: 'var(--text-muted)' }}>({f.serving_desc})</span>{f.gi_tier && (() => { const tier = GI_TIERS.find(t => t.value === f.gi_tier); return tier ? <span style={{ marginLeft: '0.5rem', fontSize: '0.8rem', color: tier.color }}>{tier.badge} {f.gi_tier.replace('_', ' ')}</span> : null; })()}<br />
                        <span style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>{f.category} | C: {f.carbs_g}g | F: {f.fat_g}g | P: {f.protein_g}g | Fib: {f.fiber_g}g</span>
                      </div>
                      <div style={{ display: 'flex', gap: '0.5rem' }}>
                        <button onClick={() => {
                          setEditingFoodId(f.id);
                          setNewFoodForm({
                            name: f.name, category: f.category, serving_desc: f.serving_desc, carbs_g: f.carbs_g, fat_g: f.fat_g, protein_g: f.protein_g, sugar_g: f.sugar_g, fiber_g: f.fiber_g, gi_tier: f.gi_tier || '', glycemic_index: f.glycemic_index || 0
                          });
                        }} style={{ background: 'var(--bg-color)', border: '1px solid var(--border-color)', color: 'var(--text-main)', cursor: 'pointer', padding: '0.25rem 0.5rem', borderRadius: '4px' }}>Edit</button>
                        <button onClick={() => { if (window.confirm(`Are you sure you want to delete ${f.name}?`)) handleDeleteFood(f.id); }} style={{ background: 'none', border: 'none', color: '#ef4444', cursor: 'pointer', padding: '0.25rem 0.5rem' }}>Delete</button>
                      </div>
                    </div>
                  ))}
                  {foods.filter(f => f.name.toLowerCase().includes(foodSearchQuery.toLowerCase()) || f.category.toLowerCase().includes(foodSearchQuery.toLowerCase())).length === 0 && (
                    <p style={{ color: 'var(--text-muted)', textAlign: 'center', padding: '1rem' }}>No matching foods found.</p>
                  )}
                </div>
              )}
            </div>

            <h3 style={{ color: 'var(--text-primary)', marginBottom: '1rem', borderTop: '1px solid var(--border-color)', paddingTop: '1.5rem' }}>{editingFoodId ? 'Edit Food' : 'Add New Food'}</h3>
            <form onSubmit={handleCreateFood} style={{ display: 'grid', gap: '1rem' }}>
              <div style={{ display: 'grid', gridTemplateColumns: '2fr 1fr', gap: '1rem' }}>
                <div className="input-group"><label>Food Name</label><input type="text" required value={newFoodForm.name} onChange={e => setNewFoodForm({ ...newFoodForm, name: e.target.value })} placeholder="e.g. Medium Apple" /></div>
                <div className="input-group"><label>Category</label><input type="text" value={newFoodForm.category} onChange={e => setNewFoodForm({ ...newFoodForm, category: e.target.value })} placeholder="e.g. Breakfast" /></div>
              </div>
              <div className="input-group"><label>Serving Description</label><input type="text" required value={newFoodForm.serving_desc} onChange={e => setNewFoodForm({ ...newFoodForm, serving_desc: e.target.value })} placeholder="e.g. 1 apple (182g)" /></div>
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '1rem' }}>
                <div className="input-group"><label>Carbohydrates (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.carbs_g} onChange={e => setNewFoodForm({ ...newFoodForm, carbs_g: parseFloat(e.target.value) || 0 })} /></div>
                <div className="input-group"><label>Sugar (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.sugar_g} onChange={e => setNewFoodForm({ ...newFoodForm, sugar_g: parseFloat(e.target.value) || 0 })} /></div>
                <div className="input-group"><label>Fat (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.fat_g} onChange={e => setNewFoodForm({ ...newFoodForm, fat_g: parseFloat(e.target.value) || 0 })} /></div>
                <div className="input-group"><label>Protein (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.protein_g} onChange={e => setNewFoodForm({ ...newFoodForm, protein_g: parseFloat(e.target.value) || 0 })} /></div>
                <div className="input-group"><label>Fiber (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.fiber_g} onChange={e => setNewFoodForm({ ...newFoodForm, fiber_g: parseFloat(e.target.value) || 0 })} /></div>
              </div>
              <div style={{ marginTop: '0.5rem' }}>
                <div className="input-group">
                  <label>Glycemic Speed</label>
                  <select value={newFoodForm.gi_tier} onChange={e => setNewFoodForm({ ...newFoodForm, gi_tier: e.target.value })} style={{ width: '100%', padding: '0.5rem', background: 'var(--bg-color)', color: 'var(--text-main)', border: '1px solid var(--border-color)', borderRadius: '6px' }}>
                    {GI_TIERS.map(tier => (
                      <option key={tier.value} value={tier.value}>{tier.label}</option>
                    ))}
                  </select>
                  {newFoodForm.gi_tier && (() => { const tier = GI_TIERS.find(t => t.value === newFoodForm.gi_tier); return tier && 'examples' in tier ? <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)', marginTop: '0.25rem' }}>Examples: {tier.examples}</div> : null; })()}
                </div>
              </div>
              <div style={{ display: 'flex', gap: '1rem', marginTop: '0.5rem' }}>
                <button type="submit" className="primary" style={{ flex: 1 }}>{editingFoodId ? 'Update Food' : 'Save to Library'}</button>
                {editingFoodId && (
                  <button type="button" onClick={() => {
                    setEditingFoodId(null);
                    setNewFoodForm({ name: '', category: 'Uncategorized', serving_desc: '', carbs_g: 0, fat_g: 0, protein_g: 0, sugar_g: 0, fiber_g: 0, gi_tier: '', glycemic_index: 0 });
                  }} style={{ background: 'var(--bg-secondary)', border: '1px solid var(--border-color)', color: 'var(--text-main)', cursor: 'pointer', padding: '0.75rem 1rem', borderRadius: '8px', flex: 0.5 }}>Cancel</button>
                )}
              </div>
            </form>
          </div>
        </div>
      )}

      {notification && (
        <div className="notification" style={{ borderColor: notification.type === 'error' ? '#ef4444' : 'var(--accent-primary)' }}>
          <Zap size={20} color={notification.type === 'error' ? '#ef4444' : 'var(--accent-primary)'} />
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
        <div style={{ position: 'fixed', top: 0, left: 0, right: 0, bottom: 0, backgroundColor: 'rgba(0,0,0,0.7)', zIndex: 1000, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
          <div style={{ background: 'var(--bg-color)', padding: '2rem', borderRadius: '12px', width: '95%', maxWidth: '900px', border: '1px solid var(--border-color)', maxHeight: '90vh', overflowY: 'auto' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1.5rem', borderBottom: '1px solid var(--border-color)', paddingBottom: '1rem' }}>
              <h2 style={{ margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)' }}>Fast Add Menu</h2>
              <button onClick={() => setIsFastAddModalOpen(false)} style={{ background: 'none', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', fontSize: '1.5rem' }}>✕</button>
            </div>

            <div style={{ marginBottom: '2rem' }}>
              <input
                type="text"
                placeholder="Search foods or categories..."
                value={fastAddSearchQuery}
                onChange={e => setFastAddSearchQuery(e.target.value)}
                style={{ width: '100%', padding: '0.75rem', borderRadius: '8px', border: '1px solid var(--border-color)', background: 'var(--bg-secondary)', color: 'var(--text-main)', fontSize: '1rem' }}
              />
            </div>

            {foods.length === 0 ? (
              <p style={{ color: 'var(--text-muted)', textAlign: 'center', padding: '2rem' }}>No foods in library. Add foods using the Food Library button first!</p>
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '2rem' }}>
                {Object.entries(foods.filter(f => f.name.toLowerCase().includes(fastAddSearchQuery.toLowerCase()) || f.category.toLowerCase().includes(fastAddSearchQuery.toLowerCase())).reduce((acc, f) => {
                  const cat = f.category || 'Uncategorized';
                  if (!acc[cat]) acc[cat] = [];
                  acc[cat].push(f);
                  return acc;
                }, {} as Record<string, FoodItem[]>)).sort((a, b) => a[0].localeCompare(b[0])).map(([category, catFoods]) => (
                  <div key={category}>
                    <h3 style={{ margin: '0 0 1rem 0', color: 'var(--text-primary)', borderBottom: '1px solid var(--border-color)', paddingBottom: '0.5rem' }}>{category}</h3>
                    <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(250px, 1fr))', gap: '1rem' }}>
                      {catFoods.map(f => (
                        <button
                          key={f.id}
                          type="button"
                          onClick={() => {
                            const newComp = { foodId: f.id, servings: 1 };
                            if (modalContext === 'log') {
                              setMealComponents(prev => [...prev, newComp]);
                            } else {
                              setOptimizeMealComponents(prev => [...prev, newComp]);
                            }
                            showNotification(`Added ${f.name} to meal`, 'success');
                          }}
                          style={{
                            background: 'var(--bg-secondary)',
                            border: '1px solid var(--border-color)',
                            borderRadius: '8px',
                            padding: '1rem',
                            cursor: 'pointer',
                            display: 'flex',
                            flexDirection: 'column',
                            alignItems: 'flex-start',
                            textAlign: 'left',
                            gap: '4px',
                            transition: 'all 0.2s',
                          }}
                          onMouseEnter={e => e.currentTarget.style.borderColor = 'var(--accent-primary)'}
                          onMouseLeave={e => e.currentTarget.style.borderColor = 'var(--border-color)'}
                        >
                          <span style={{ fontWeight: 700, color: 'var(--text-main)', fontSize: '1rem' }}>{f.name}{f.gi_tier && (() => { const tier = GI_TIERS.find(t => t.value === f.gi_tier); return tier ? <span style={{ marginLeft: '0.4rem', fontSize: '0.8rem' }} title={tier.label}>{tier.badge}</span> : null; })()}</span>
                          <span style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>{f.serving_desc}</span>
                          <div style={{ display: 'flex', gap: '0.5rem', marginTop: '0.5rem', fontSize: '0.8rem', width: '100%', justifyContent: 'space-between' }}>
                            <span style={{ color: 'var(--accent-secondary)' }}>C: {f.carbs_g}g</span>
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
