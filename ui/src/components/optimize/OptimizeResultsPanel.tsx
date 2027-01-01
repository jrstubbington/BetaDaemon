import React, { useMemo, useState } from 'react';
import {
  ComposedChart,
  Line,
  XAxis,
  YAxis,
  CartesianGrid,
  Tooltip,
  ResponsiveContainer,
  ReferenceLine,
  ReferenceArea,
} from 'recharts';
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  RotateCcw,
  CheckCircle2,
  Bookmark,
  Zap,
  Columns2,
  TrendingUp,
  Activity,
  User,
  Cpu,
  Play,
  Pause,
} from 'lucide-react';
import type { ClinicalCounterfactual, DoseSchedule, SyncStatusResponse, OptimizeChartPoint } from '../../types';
import { giTierToIndex } from '../FoodLibrary/giTiers';
import { saveLogbookEntry, executePlan } from '../../api';
import { CoherenceLockNotice, CoherenceSoftWarningBanner, PlanFeasibilityBanner, PostHypoBanner } from './postHypoGuard';
import {
  executeDisabledByCoherence,
  isCoherenceBlocked,
  type PlanFeasibilityInfo,
  type PostHypoGuardInfo,
} from './postHypoGuardHelpers';
import { formatCounterfactualDelta, summarizeLiveCounterfactual } from './counterfactualHelpers';

export interface OptimizeFoodItem {
  id: number;
  name: string;
  carbs_g: number;
  fat_g: number;
  protein_g: number;
  sugar_g: number;
  fiber_g: number;
  caffeine_mg?: number;
  alcohol_grams?: number;
  glycemic_index?: number;
  gi_tier?: string;
}

export interface OptimizeMealComponent {
  foodId: number;
  servings: number;
}

export interface ParsedBolusSchedule {
  isSplit: boolean;
  immediateU: number;
  preBolusMin: number;
  delayedU: number;
  delayMin: number;
  extendedU: number;
  extendedDurMin: number;
  extendedStartMin: number;
  followUpU: number;
  followUpMin: number;
  totalU: number;
  chartBoluses: { x: number; units: number; label: string; color: string }[];
  chartWaves: {
    x1: number;
    x2: number;
    units: number;
    durationMin: number;
    startOffsetMin: number;
    label: string;
  }[];
}

export interface ExecuteOverrideState {
  immediate: number;
  delayed: number;
  delayMin: number;
  preBolusMin: number;
  extendedUnits: number;
  extendedDurationMin: number;
  extendedStartMin: number;
  followUpUnits: number;
  followUpMin: number;
}

export interface OptimizeResultsData {
  model_type?: string;
  delivery_mode?: 'extended_wave' | 'split_bolus';
  starting_state?: {
    mode: string;
    bg: number;
    iob: number;
    cob: number;
    raw_ode_iob: number;
    model_type: string;
    parameters_source: string;
  };
  bolus_plan: {
    ImmediateUnits: number;
    DelayedUnits: number;
    DelayMin: number;
    PreBolusMin: number;
  };
  dose_schedule?: DoseSchedule;
  schedule_breakdown?: string;
  bg_curve: number[];
  states: {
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
  }[];
  is_coherent?: boolean;
  coherence_reason?: string;
  // Non-blocking advisory set when a fresh fingerstick downgraded a 6h RMSE
  // coherence breach (dosing stays available; shown as an amber warning).
  coherence_soft_warning?: string;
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
  // older servers and for manual-sim / blocked runs). Never gates or alters
  // the recommended plan.
  ref_bolus_u?: number | null;
  delta_from_ref_u?: number | null;
  clinical_counterfactual?: ClinicalCounterfactual | null;
  // Present only while a <70 mg/dL reading occurred in the last 180 min.
  post_hypo_guard?: PostHypoGuardInfo | null;
  // Present when a substantial meal at normal BG collapsed to 0.0U or diverged from ICR.
  plan_feasibility?: PlanFeasibilityInfo | null;
}

interface OptimizeResultsPanelProps {
  results: OptimizeResultsData;
  parsedSchedule: ParsedBolusSchedule | null;
  executeOverride: ExecuteOverrideState;
  setExecuteOverride: React.Dispatch<React.SetStateAction<ExecuteOverrideState>>;
  formData: {
    name: string;
    carbs_g: number;
    fat_g: number;
    protein_g: number;
    sugar_g: number;
    fiber_g: number;
    caffeine_mg?: number;
    alcohol_grams?: number;
    glycemic_index: number;
    solid_lag_min?: number | null;
    matrix_coupling?: number | null;
    viscosity?: number | null;
    matrix_source?: string;
    source_confidence?: import('../../types').MealSourceConfidence;
    infusion_site: string;
    model_type: string;
    delivery_mode: 'extended_wave' | 'split_bolus';
    enable_lstm: boolean;
  };
  optimizeMealComponents: OptimizeMealComponent[];
  foods: OptimizeFoodItem[];
  syncStatus: SyncStatusResponse | null;
  logbookSaving: boolean;
  setLogbookSaving: (v: boolean) => void;
  chartData: OptimizeChartPoint[];
  currentState: OptimizeResultsData['states'][number] | undefined;
  currentTimeIndex: number;
  setCurrentTimeIndex: (idx: number) => void;
  isPlaying: boolean;
  togglePlayback: () => void;
  setIsPlaying: (v: boolean) => void;
  playbackSpeed: number;
  setPlaybackSpeed: (v: number) => void;
  layoutView: 'split' | 'graph' | 'flow';
  setLayoutView: (v: 'split' | 'graph' | 'flow') => void;
  diagramMode: 'anatomical' | 'technical';
  setDiagramMode: (v: 'anatomical' | 'technical') => void;
  theme: string;
  renderDiagram: () => React.ReactNode;
  showNotification: (msg: string, type: 'success' | 'error') => void;
  onPlanExecuted?: () => Promise<void> | void;
  /**
   * Additive Meal Builder gate: false when any builder row has an invalid
   * quantity/unit. Save Plan and Execute & Log are then disabled so an empty
   * resolved list is never mistaken for manual-only mode. Defaults to true.
   */
  mealInputsValid?: boolean;
  /**
   * Pump-profile bolus increment (provider/pump plan step 2.11) driving the
   * unit inputs' step attribute. Defaults to the historical 0.1 U when the
   * prop is absent so standalone usage is unchanged.
   */
  bolusStepU?: number;
}

/** One Recharts tooltip payload entry the prediction tooltip reads. */
interface PredictionTooltipEntry {
  color?: string;
  name?: string | number;
  value?: unknown;
}

/** Props Recharts injects into the custom prediction tooltip content. */
interface CustomPredictionTooltipProps {
  active?: boolean;
  payload?: PredictionTooltipEntry[];
  label?: string | number;
}

const MODEL_NAMES: Record<string, string> = {
  stubbington: 'Stubbington-Padova',
  uva_padova_baseline: 'UVA/Padova (Dalla Man 2014)',
  hovorka: 'Hovorka',
};

const CustomPredictionTooltip = ({ active, payload, label }: CustomPredictionTooltipProps) => {
  if (active && payload && payload.length) {
    return (
      <div className="custom-tooltip">
        <p className="label">{`T ${Number(label) > 0 ? '+' : ''}${label} min`}</p>
        {payload.map((entry, index: number) => (
          <div key={index} className="item" style={{ color: entry.color }}>
            <span>{entry.name}:</span>
            <span style={{ fontWeight: 700 }}>{Number(entry.value).toFixed(1)} mg/dL</span>
          </div>
        ))}
      </div>
    );
  }
  return null;
};

const OptimizeResultsPanel: React.FC<OptimizeResultsPanelProps> = ({
  results,
  parsedSchedule,
  executeOverride,
  setExecuteOverride,
  formData,
  optimizeMealComponents,
  foods,
  syncStatus,
  logbookSaving,
  setLogbookSaving,
  chartData,
  currentState,
  currentTimeIndex,
  setCurrentTimeIndex,
  isPlaying,
  togglePlayback,
  setIsPlaying,
  playbackSpeed,
  setPlaybackSpeed,
  layoutView,
  setLayoutView,
  diagramMode,
  setDiagramMode,
  theme,
  renderDiagram,
  showNotification,
  onPlanExecuted,
  mealInputsValid = true,
  bolusStepU = 0.1,
}) => {
  // Profile-driven step attribute for all bolus-unit inputs (e.g. 0.05 U
  // Omnipod 5, 0.01 U Tandem, 0.5 U MDI pen).
  const bolusStep = String(bolusStepU);
  const [alertExpanded, setAlertExpanded] = useState(false);
  const [refExpanded, setRefExpanded] = useState(false);
  const [executeNote, setExecuteNote] = useState('');

  const isSplit = Boolean(parsedSchedule?.isSplit);
  const coherenceLocked = isCoherenceBlocked(results);

  // Manual logging must never be hard-disabled by the coherence block: the
  // user explicitly acknowledges the low-coherence state and logs anyway, so
  // insulin they actually took is still recorded (otherwise IOB is corrupted
  // and model coherence gets worse). The acknowledgment resets automatically
  // once coherence is restored (adjust-state-during-render pattern).
  const [coherenceAck, setCoherenceAck] = useState(false);
  const [prevCoherenceLocked, setPrevCoherenceLocked] = useState(coherenceLocked);
  if (prevCoherenceLocked !== coherenceLocked) {
    setPrevCoherenceLocked(coherenceLocked);
    setCoherenceAck(false);
  }
  const executeLocked = executeDisabledByCoherence(coherenceLocked, coherenceAck);

  // Unified, mode-aware alert aggregation
  const alertSummary = useMemo(() => {
    const startMode = results.starting_state?.mode;
    const isNoCGM =
      startMode === 'fingerstick' ||
      startMode === 'no_data' ||
      (startMode !== 'cgm' && Boolean(syncStatus?.fingerstick_mode));

    const items: { severity: 'critical' | 'warning'; title: string; detail: string }[] = [];

    const hasHypoNadir = results.bg_curve.some((bg) => bg < 70);
    if (hasHypoNadir) {
      const nadir = Math.round(Math.min(...results.bg_curve));
      items.push({
        severity: 'critical',
        title: `Predicted Hypoglycemia (${nadir} mg/dL)`,
        detail: `Projected glucose nadir drops to ${nadir} mg/dL (<70 mg/dL). Reduce bolus or add fast carbohydrates.`,
      });
    }

    const isIncoherent = results.is_coherent === false;
    if (isIncoherent) {
      items.push({
        severity: 'critical',
        title: 'Safety Check: Model Coherence Blocked',
        detail:
          results.coherence_reason ||
          'Model safety check failed; verify current BG and consider manual dosing.',
      });
    }

    const s = results.stability;
    if (s) {
      const noteText = (s.confidence_note || '').trim();
      const coherenceText = (results.coherence_reason || '').trim();
      const noteIsDuplicate = isIncoherent && noteText !== '' && noteText === coherenceText;

      if (s.confidence !== 'high' || !s.is_stable || s.sensor_anomaly) {
        if (!noteIsDuplicate && noteText !== '') {
          // Ensure stale/cached CGM-tick phrasing never surfaces in fingerstick/no-CGM mode
          const sanitizedNote = isNoCGM
            ? noteText.replace(
                /wait for 1(?:-2)? additional CGM ticks?[^.]*\.?/gi,
                'confirm with a fresh fingerstick check and inspect your infusion site.'
              )
            : noteText;

          items.push({
            severity: s.confidence === 'low' ? 'critical' : 'warning',
            title:
              s.confidence === 'low'
                ? 'Low Confidence — Volatile Estimate'
                : 'Moderate Confidence Advisory',
            detail: sanitizedNote,
          });
        }

        if (!s.is_stable && s.variance > 0) {
          const sigma = Math.sqrt(s.variance).toFixed(2);
          items.push({
            severity: s.confidence === 'low' ? 'critical' : 'warning',
            title: `Dose Spread σ = ${sigma}U`,
            detail: isNoCGM
              ? `σ = ${sigma}U across recent calculations — confirm with a fresh fingerstick check and inspect your infusion site before dosing.`
              : `σ = ${sigma}U across recent ticks — wait for 1–2 additional CGM ticks before dosing.`,
          });
        }
      }
    }

    if (items.length === 0) return null;

    const hasCritical = items.some((i) => i.severity === 'critical');
    const primary = items[0];
    return {
      severity: hasCritical ? ('critical' as const) : ('warning' as const),
      primaryTitle: primary.title,
      primaryDetail: primary.detail,
      items,
      rawVsSmoothed:
        s && s.raw_dose !== s.smoothed_dose && s.raw_dose > 0
          ? `Raw ${s.raw_dose.toFixed(1)}U → Smoothed ${s.smoothed_dose.toFixed(1)}U`
          : null,
    };
  }, [results, syncStatus]);

  // Override detection against parsedSchedule
  const baseImm = parsedSchedule ? parsedSchedule.immediateU : results.bolus_plan.ImmediateUnits;
  const basePre = parsedSchedule ? parsedSchedule.preBolusMin : results.bolus_plan.PreBolusMin;
  const baseDel = parsedSchedule ? parsedSchedule.delayedU : results.bolus_plan.DelayedUnits;
  const baseDelMin = parsedSchedule ? parsedSchedule.delayMin : results.bolus_plan.DelayMin;
  const baseExtU = parsedSchedule ? parsedSchedule.extendedU : 0;
  const baseExtDur = parsedSchedule ? parsedSchedule.extendedDurMin : 0;
  const baseExtStart = parsedSchedule ? parsedSchedule.extendedStartMin : 0;
  const baseFollowU = parsedSchedule ? parsedSchedule.followUpU : 0;
  const baseFollowMin = parsedSchedule ? parsedSchedule.followUpMin : 0;

  const diff = (a: number, b: number) => Math.abs(a - b) > 0.04;
  const immEdited = diff(executeOverride.immediate, baseImm) || executeOverride.preBolusMin !== basePre;
  const extEdited =
    diff(executeOverride.extendedUnits, baseExtU) ||
    executeOverride.extendedDurationMin !== baseExtDur ||
    executeOverride.extendedStartMin !== baseExtStart;
  const fuEdited =
    diff(executeOverride.followUpUnits, baseFollowU) || executeOverride.followUpMin !== baseFollowMin;
  const splitDelEdited = diff(executeOverride.delayed, baseDel) || executeOverride.delayMin !== baseDelMin;
  const isOverridden = isSplit ? immEdited || splitDelEdited : immEdited || extEdited || fuEdited;

  const totalOverrideU = isSplit
    ? Math.round((executeOverride.immediate + executeOverride.delayed) * 10) / 10
    : Math.round((executeOverride.immediate + executeOverride.extendedUnits + executeOverride.followUpUnits) * 10) / 10;

  // Non-blocking ICR reference comparison, computed from the saved response
  // values only (never from the edited override). Purely informational: it
  // never gates, clamps, or alters the recommended bolus. Hidden entirely
  // when the backend omits/nulls either field (older servers, manual-sim,
  // blocked runs) or supplies non-finite values.
  const refComparison = (() => {
    const refU = results.ref_bolus_u;
    const deltaRaw = results.delta_from_ref_u;
    if (typeof refU !== 'number' || !Number.isFinite(refU)) return null;
    if (typeof deltaRaw !== 'number' || !Number.isFinite(deltaRaw)) return null;
    const delta = deltaRaw === 0 ? 0 : deltaRaw; // normalize -0
    const sign = delta >= 0 ? '+' : '-';
    return {
      refText: refU.toFixed(1),
      deltaText: `${sign}${Math.abs(delta).toFixed(1)}`,
      // Strictly signed delta > 2.5 U (not absolute value, not >= 2.5).
      highlighted: delta > 2.5,
    };
  })();

  const resetToRecommended = () => {
    setExecuteOverride({
      immediate: baseImm,
      delayed: baseDel,
      delayMin: baseDelMin,
      preBolusMin: basePre,
      extendedUnits: baseExtU,
      extendedDurationMin: baseExtDur,
      extendedStartMin: baseExtStart,
      followUpUnits: baseFollowU,
      followUpMin: baseFollowMin,
    });
  };

  const resolveMealMacros = () => {
    let logCarbs = formData.carbs_g;
    let logFat = formData.fat_g;
    let logProtein = formData.protein_g;
    let logSugar = formData.sugar_g;
    let logFiber = formData.fiber_g;
    let logCaffeine = formData.caffeine_mg ?? 0;
    let logAlcohol = formData.alcohol_grams ?? 0;
    let logGlycemicIndex = formData.glycemic_index;
    let logName = formData.name || 'Optimized Meal';

    if (optimizeMealComponents.length > 0) {
      logCarbs = 0;
      logFat = 0;
      logProtein = 0;
      logSugar = 0;
      logFiber = 0;
      logCaffeine = 0;
      logAlcohol = 0;
      let giWeightedSum = 0;
      let carbsForGI = 0;
      const names: string[] = [];
      optimizeMealComponents.forEach((mc) => {
        const f = foods.find((x) => x.id === mc.foodId);
        if (f) {
          logCarbs += f.carbs_g * mc.servings;
          logFat += f.fat_g * mc.servings;
          logProtein += f.protein_g * mc.servings;
          logSugar += f.sugar_g * mc.servings;
          logFiber += f.fiber_g * mc.servings;
          logCaffeine += (f.caffeine_mg ?? 0) * mc.servings;
          logAlcohol += (f.alcohol_grams ?? 0) * mc.servings;
          const foodGI = f.glycemic_index || giTierToIndex(f.gi_tier || '');
          if (foodGI > 0 && f.carbs_g > 0) {
            giWeightedSum += foodGI * f.carbs_g * mc.servings;
            carbsForGI += f.carbs_g * mc.servings;
          }
          names.push(`${mc.servings}x ${f.name}`);
        }
      });
      logGlycemicIndex = carbsForGI > 0 ? Math.round(giWeightedSum / carbsForGI) : 0;
      logName = names.join(' + ');
    }
    return { logCarbs, logFat, logProtein, logSugar, logFiber, logCaffeine, logAlcohol, logGlycemicIndex, logName };
  };

  const handleSaveOnly = async () => {
    setLogbookSaving(true);
    const { logCarbs, logFat, logProtein } = resolveMealMacros();
    const note = executeNote.trim() || null;
    const deliveryMode = results.delivery_mode || formData.delivery_mode;
    const entry = {
      starting_bg: results.bg_curve[0],
      model_name: MODEL_NAMES[formData.model_type] || formData.model_type,
      lstm_enabled: formData.enable_lstm,
      meal_carbs_g: logCarbs,
      meal_fat_g: logFat,
      meal_protein_g: logProtein,
      delivery_mode: deliveryMode,
      recommended_immediate: executeOverride.immediate,
      recommended_delayed: !isSplit
        ? Math.round((executeOverride.extendedUnits + executeOverride.followUpUnits) * 10) / 10
        : executeOverride.delayed,
      recommended_delay_min: !isSplit
        ? executeOverride.extendedUnits > 0
          ? executeOverride.extendedStartMin
          : executeOverride.followUpMin
        : executeOverride.delayMin,
      recommended_prebolus_min: executeOverride.preBolusMin,
      recommended_extended: !isSplit ? executeOverride.extendedUnits : 0,
      recommended_extended_duration_min: !isSplit ? executeOverride.extendedDurationMin : 0,
      recommended_extended_start_min: !isSplit ? executeOverride.extendedStartMin : 0,
      recommended_followup: !isSplit ? executeOverride.followUpUnits : 0,
      recommended_followup_min: !isSplit ? executeOverride.followUpMin : 0,
      user_notes: note,
      predicted_trajectory: results.bg_curve,
    };
    try {
      await saveLogbookEntry(entry);
      setExecuteNote('');
      showNotification('Plan saved to Decision Logbook', 'success');
    } catch {
      showNotification('Failed to save plan to logbook', 'error');
    } finally {
      setLogbookSaving(false);
    }
  };

  const handleExecuteAndLog = async () => {
    if (executeLocked) return;
    setLogbookSaving(true);
    const { logCarbs, logFat, logProtein, logSugar, logFiber, logCaffeine, logAlcohol, logGlycemicIndex, logName } = resolveMealMacros();
    const note = executeNote.trim() || null;
    const deliveryMode = results.delivery_mode || formData.delivery_mode;
    const recDelayed = !isSplit
      ? Math.round((baseExtU + baseFollowU) * 10) / 10
      : baseDel;
    const recDelayMin = !isSplit
      ? baseExtU > 0
        ? baseExtStart
        : baseFollowMin
      : baseDelMin;
    const logbookEntry = {
      starting_bg: results.bg_curve[0],
      model_name: MODEL_NAMES[formData.model_type] || formData.model_type,
      lstm_enabled: formData.enable_lstm,
      meal_carbs_g: logCarbs,
      meal_fat_g: logFat,
      meal_protein_g: logProtein,
      delivery_mode: deliveryMode,
      recommended_immediate: baseImm,
      recommended_delayed: recDelayed,
      recommended_delay_min: recDelayMin,
      recommended_prebolus_min: basePre,
      recommended_extended: !isSplit ? baseExtU : 0,
      recommended_extended_duration_min: !isSplit ? baseExtDur : 0,
      recommended_extended_start_min: !isSplit ? baseExtStart : 0,
      recommended_followup: !isSplit ? baseFollowU : 0,
      recommended_followup_min: !isSplit ? baseFollowMin : 0,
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
      caffeine_mg: logCaffeine,
      alcohol_grams: logAlcohol,
      glycemic_index: logGlycemicIndex,
      source_confidence: optimizeMealComponents.length > 0 ? 'verified_weighed' : (formData.source_confidence || 'verified_weighed'),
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
      ...(optimizeMealComponents.length > 0
        ? {
            food_links: optimizeMealComponents.map((mc) => ({
              food_id: mc.foodId,
              servings: mc.servings,
            })),
            food_ids: optimizeMealComponents.map((mc) => mc.foodId),
          }
        : formData.solid_lag_min != null ||
            formData.matrix_coupling != null ||
            formData.viscosity != null
          ? {
              ...(formData.solid_lag_min != null ? { solid_lag_min: formData.solid_lag_min } : {}),
              ...(formData.matrix_coupling != null ? { matrix_coupling: formData.matrix_coupling } : {}),
              ...(formData.viscosity != null ? { viscosity: formData.viscosity } : {}),
              ...(formData.matrix_source ? { matrix_source: formData.matrix_source } : {}),
            }
          : {}),
      logbook_entry: logbookEntry,
    };
    try {
      await executePlan(payload);
      setExecuteNote('');
      showNotification('Plan executed and logged to history', 'success');
      if (onPlanExecuted) {
        await onPlanExecuted();
      }
    } catch {
      showNotification('Failed to execute plan', 'error');
    } finally {
      setLogbookSaving(false);
    }
  };

  const clin = results.clinical_recommendation;
  const conf = results.confidence_metrics;
  const hasRefData = Boolean((clin && clin.total_dose > 0) || conf);

  const timingText =
    executeOverride.preBolusMin > 0
      ? `Pre-bolus ${executeOverride.preBolusMin}m`
      : executeOverride.preBolusMin < 0
        ? `Post-bolus +${Math.abs(executeOverride.preBolusMin)}m`
        : 'At meal (0m)';

  const isSparseHistory = useMemo(() => {
    const startingState = results.starting_state;
    if (startingState?.mode && startingState.mode !== 'cgm') {
      return true;
    }
    const pastPoints = (chartData || []).filter((p) => p.time < 0);
    if (pastPoints.length === 0) return false;
    const validCount = pastPoints.filter((p) => p.history_bg != null && p.history_bg > 0).length;
    return validCount < pastPoints.length * 0.5;
  }, [results.starting_state, chartData]);

  const liveCF = useMemo(
    () => summarizeLiveCounterfactual(results.bg_curve, results.clinical_counterfactual),
    [results.bg_curve, results.clinical_counterfactual]
  );

  return (
    <div className="opt-results-scroll custom-scroll">
      {/* 1. Unified, Mode-Aware Expandable Safety & Confidence Banner */}
      {alertSummary && (
        <div className={`opt-alert-banner ${alertSummary.severity}`}>
          <div
            className="opt-alert-header"
            role="button"
            tabIndex={0}
            aria-expanded={alertExpanded}
            onClick={() => setAlertExpanded((v) => !v)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                setAlertExpanded((v) => !v);
              }
            }}
          >
            <div className="opt-alert-title-row">
              <AlertTriangle
                size={16}
                style={{
                  color: alertSummary.severity === 'critical' ? 'var(--status-crit)' : 'var(--status-warn)',
                  flexShrink: 0,
                }}
              />
              <span className="opt-alert-title">{alertSummary.primaryTitle}</span>
              {!alertExpanded && (
                <span className="opt-alert-summary">— {alertSummary.primaryDetail}</span>
              )}
            </div>
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexShrink: 0 }}>
              {alertSummary.items.length > 1 && (
                <span
                  className="tabular-nums"
                  style={{
                    fontSize: '0.7rem',
                    fontWeight: 700,
                    padding: '0.12rem 0.45rem',
                    borderRadius: '999px',
                    background: 'var(--bg-surface)',
                    border: '1px solid var(--border-subtle)',
                    color: 'var(--text-secondary)',
                  }}
                >
                  {alertSummary.items.length} alerts
                </span>
              )}
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.2rem', fontSize: '0.75rem', fontWeight: 600, color: 'var(--text-secondary)' }}>
                {alertExpanded ? 'Hide' : 'Details'}
                {alertExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
              </span>
            </div>
          </div>

          {alertExpanded && (
            <div className="opt-alert-details">
              {alertSummary.items.map((item, idx) => (
                <div key={idx} style={{ display: 'flex', gap: '0.45rem', alignItems: 'flex-start' }}>
                  <span style={{ fontWeight: 700, color: item.severity === 'critical' ? 'var(--status-crit-text)' : 'var(--status-warn)' }}>
                    •
                  </span>
                  <div>
                    <strong style={{ color: 'var(--text-main)' }}>{item.title}:</strong> {item.detail}
                  </div>
                </div>
              ))}
              {alertSummary.rawVsSmoothed && (
                <div className="tabular-nums" style={{ fontSize: '0.76rem', color: 'var(--text-muted)', marginTop: '0.15rem' }}>
                  Smoothing applied: {alertSummary.rawVsSmoothed}
                </div>
              )}
            </div>
          )}
        </div>
      )}

      {coherenceLocked && (
        <CoherenceLockNotice
          reason={results.coherence_reason}
          acknowledged={coherenceAck}
          onAcknowledge={setCoherenceAck}
        />
      )}
      {!coherenceLocked && <CoherenceSoftWarningBanner warning={results.coherence_soft_warning} />}
      <PlanFeasibilityBanner feasibility={results.plan_feasibility} />
      <PostHypoBanner guard={results.post_hypo_guard} />

      {/* 2. Unified Recommended Plan & Execute Card (Inline Editable) */}
      <section
        className="opt-plan-card"
        data-locked={executeLocked ? 'true' : undefined}
        style={executeLocked ? { opacity: 0.55, filter: 'grayscale(0.6)' } : undefined}
      >
        <div className="opt-plan-header">
          <div className="opt-plan-title">
            <h2>Recommended Plan</h2>
            <span className="opt-mode-pill">
              {isSplit ? 'Auto-Safe Split' : 'Extended Wave'}
            </span>
            {(results.plan_feasibility?.infeasible || results.plan_feasibility?.model_mismatch) && (
              <span
                className="opt-confidence-pill"
                data-testid="plan-mismatch-badge"
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: '0.25rem',
                  background: 'var(--status-crit-soft, rgba(239,68,68,0.14))',
                  borderColor: 'var(--status-crit-border, rgba(239,68,68,0.4))',
                  color: 'var(--status-crit-text, #ef4444)',
                }}
              >
                <AlertTriangle size={12} /> Model Mismatch
              </span>
            )}
            {!alertSummary &&
              !(results.plan_feasibility?.infeasible || results.plan_feasibility?.model_mismatch) &&
              results.stability?.confidence === 'high' && (
              <span className="opt-confidence-pill" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
                <CheckCircle2 size={12} /> High Confidence
              </span>
            )}
          </div>

          <div className="opt-plan-total">
            {isOverridden && (
              <button
                type="button"
                className="btn-ghost"
                onClick={resetToRecommended}
                title="Reset overridden doses back to optimizer recommendation"
                style={{ color: 'var(--status-warn)', borderColor: 'var(--status-warn-border)' }}
              >
                <RotateCcw size={13} /> Modified · Reset
              </button>
            )}
            <span style={{ fontSize: '0.72rem', fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.06em', color: 'var(--text-muted)' }}>
              Total
            </span>
            <span className="opt-plan-total-val tabular-nums">{totalOverrideU.toFixed(1)} U</span>
          </div>
        </div>

        {/* Non-blocking ICR reference comparison (display-only; never alters the plan) */}
        {refComparison && (
          <div
            className="tabular-nums"
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: '0.4rem',
              fontSize: '0.78rem',
              fontWeight: 600,
              padding: '0.3rem 0.6rem',
              borderRadius: '8px',
              marginTop: '0.45rem',
              ...(refComparison.highlighted
                ? {
                    background: 'var(--status-warn-soft)',
                    border: '1px solid var(--status-warn-border)',
                    color: 'var(--status-warn)',
                  }
                : {
                    background: 'var(--bg-surface)',
                    border: '1px solid var(--border-subtle)',
                    color: 'var(--text-secondary)',
                  }),
            }}
            title="IOB-adjusted ICR reference vs. the original model recommendation. Informational only — the model can legitimately recommend more or less than the reference, and this never caps or alters the plan."
          >
            {refComparison.highlighted && <AlertTriangle size={13} style={{ flexShrink: 0 }} />}
            <span>
              ICR Ref: {refComparison.refText} U ({refComparison.deltaText} U model adjustment)
            </span>
          </div>
        )}

        {/* Inline Editable Plan Grid */}
        {!isSplit ? (
          <div className="opt-plan-grid">
            {/* Immediate + Pre/Post timing */}
            <div className={`opt-plan-field ${immEdited ? 'overridden' : ''}`}>
              <div className="opt-plan-field-label">
                <span>Immediate · {timingText}</span>
                {immEdited && <span className="opt-edited-tag">Edited</span>}
              </div>
              <div className="opt-plan-inputs">
                <label className="opt-inline-input-wrap" title="Immediate discrete bolus (Units)">
                  <input
                    type="number"
                    step={bolusStep}
                    min="0"
                    aria-label="Immediate Units"
                    value={executeOverride.immediate}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, immediate: parseFloat(e.target.value) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">U</span>
                </label>
                <label className="opt-inline-input-wrap" title="Pre-bolus minutes before meal (negative = post-bolus)">
                  <span className="opt-inline-unit">Pre</span>
                  <input
                    type="number"
                    step="5"
                    aria-label="Pre-bolus minutes"
                    value={executeOverride.preBolusMin}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, preBolusMin: parseInt(e.target.value, 10) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">m</span>
                </label>
              </div>
            </div>

            {/* Extended Wave */}
            <div className={`opt-plan-field ${extEdited ? 'overridden' : ''}`}>
              <div className="opt-plan-field-label">
                <span>Extended Square Wave</span>
                {extEdited && <span className="opt-edited-tag">Edited</span>}
              </div>
              <div className="opt-plan-inputs">
                <label className="opt-inline-input-wrap" title="Extended square wave insulin (Units)">
                  <input
                    type="number"
                    step={bolusStep}
                    min="0"
                    aria-label="Extended Wave Units"
                    value={executeOverride.extendedUnits}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, extendedUnits: parseFloat(e.target.value) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">U</span>
                </label>
                <label className="opt-inline-input-wrap" title="Extended wave duration (minutes)">
                  <span className="opt-inline-unit">Dur</span>
                  <input
                    type="number"
                    step="15"
                    min="0"
                    max="480"
                    aria-label="Extended Wave Duration"
                    value={executeOverride.extendedDurationMin}
                    onChange={(e) =>
                      setExecuteOverride({
                        ...executeOverride,
                        extendedDurationMin: parseInt(e.target.value, 10) || 0,
                      })
                    }
                  />
                  <span className="opt-inline-unit">m</span>
                </label>
                <label className="opt-inline-input-wrap" title="Extended wave start offset after meal (minutes)">
                  <span className="opt-inline-unit">+</span>
                  <input
                    type="number"
                    step="5"
                    min="0"
                    aria-label="Extended Wave Start Offset"
                    value={executeOverride.extendedStartMin}
                    onChange={(e) =>
                      setExecuteOverride({
                        ...executeOverride,
                        extendedStartMin: parseInt(e.target.value, 10) || 0,
                      })
                    }
                  />
                  <span className="opt-inline-unit">m</span>
                </label>
              </div>
            </div>

            {/* Follow-Up */}
            <div className={`opt-plan-field ${fuEdited ? 'overridden' : ''}`}>
              <div className="opt-plan-field-label">
                <span>Follow-Up Bolus</span>
                {fuEdited && <span className="opt-edited-tag">Edited</span>}
              </div>
              <div className="opt-plan-inputs">
                <label className="opt-inline-input-wrap" title="Follow-up discrete bolus (Units)">
                  <input
                    type="number"
                    step={bolusStep}
                    min="0"
                    aria-label="Follow-Up Units"
                    value={executeOverride.followUpUnits}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, followUpUnits: parseFloat(e.target.value) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">U</span>
                </label>
                <label className="opt-inline-input-wrap" title="Follow-up delay after start (minutes)">
                  <span className="opt-inline-unit">At +</span>
                  <input
                    type="number"
                    step="15"
                    min="0"
                    aria-label="Follow-Up Offset Minutes"
                    value={executeOverride.followUpMin}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, followUpMin: parseInt(e.target.value, 10) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">m</span>
                </label>
              </div>
            </div>
          </div>
        ) : (
          <div className="opt-plan-grid">
            {/* Immediate */}
            <div className={`opt-plan-field ${diff(executeOverride.immediate, baseImm) ? 'overridden' : ''}`}>
              <div className="opt-plan-field-label">
                <span>Immediate Bolus</span>
                {diff(executeOverride.immediate, baseImm) && <span className="opt-edited-tag">Edited</span>}
              </div>
              <div className="opt-plan-inputs">
                <label className="opt-inline-input-wrap">
                  <input
                    type="number"
                    step={bolusStep}
                    min="0"
                    aria-label="Immediate Units"
                    value={executeOverride.immediate}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, immediate: parseFloat(e.target.value) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">U</span>
                </label>
              </div>
            </div>

            {/* Pre / Post Bolus Timing */}
            <div className={`opt-plan-field ${executeOverride.preBolusMin !== basePre ? 'overridden' : ''}`}>
              <div className="opt-plan-field-label">
                <span>{executeOverride.preBolusMin < 0 ? 'Post-Bolus Delay' : 'Pre-Bolus Wait'}</span>
                {executeOverride.preBolusMin !== basePre && <span className="opt-edited-tag">Edited</span>}
              </div>
              <div className="opt-plan-inputs">
                <label className="opt-inline-input-wrap">
                  <input
                    type="number"
                    step="5"
                    aria-label="Pre-Bolus Minutes"
                    value={executeOverride.preBolusMin}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, preBolusMin: parseInt(e.target.value, 10) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">min</span>
                </label>
              </div>
            </div>

            {/* Delayed Split */}
            <div className={`opt-plan-field ${splitDelEdited ? 'overridden' : ''}`}>
              <div className="opt-plan-field-label">
                <span>Delayed Split</span>
                {splitDelEdited && <span className="opt-edited-tag">Edited</span>}
              </div>
              <div className="opt-plan-inputs">
                <label className="opt-inline-input-wrap">
                  <input
                    type="number"
                    step={bolusStep}
                    min="0"
                    aria-label="Delayed Units"
                    value={executeOverride.delayed}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, delayed: parseFloat(e.target.value) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">U</span>
                </label>
                <label className="opt-inline-input-wrap">
                  <span className="opt-inline-unit">At +</span>
                  <input
                    type="number"
                    step="5"
                    min="0"
                    aria-label="Delay Minutes"
                    value={executeOverride.delayMin}
                    onChange={(e) =>
                      setExecuteOverride({ ...executeOverride, delayMin: parseInt(e.target.value, 10) || 0 })
                    }
                  />
                  <span className="opt-inline-unit">m</span>
                </label>
              </div>
            </div>
          </div>
        )}

        {/* Single-Row Note + Execute/Save Actions */}
        <div className="opt-plan-actions">
          <input
            type="text"
            className="opt-note-input"
            placeholder="Optional note (e.g., high-fat dinner, pre-walk)..."
            value={executeNote}
            onChange={(e) => setExecuteNote(e.target.value)}
          />
          <button
            type="button"
            className="btn-secondary"
            disabled={logbookSaving || !mealInputsValid}
            onClick={handleSaveOnly}
          >
            <Bookmark size={14} /> Save Only
          </button>
          <button
            type="button"
            className="btn-primary"
            disabled={logbookSaving || !mealInputsValid || executeLocked}
            title={executeLocked ? 'Locked: acknowledge low model coherence above to log anyway' : undefined}
            onClick={handleExecuteAndLog}
          >
            <Zap size={14} /> {logbookSaving ? 'Logging...' : 'Execute & Log'}
          </button>
        </div>

        {/* Demoted Clinical Reference & Safe Ranges Disclosure */}
        {hasRefData && (
          <div className="opt-ref-disclosure">
            <button
              type="button"
              className="opt-ref-toggle"
              aria-expanded={refExpanded}
              onClick={() => setRefExpanded((v) => !v)}
            >
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}>
                {refExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                <span>Clinical Reference &amp; Safe Ranges</span>
              </span>
              <span className="opt-ref-summary">
                {clin && clin.total_dose > 0 && (
                  <span>
                    ICR (1:{clin.icr}): <strong>{clin.total_dose.toFixed(1)}U</strong>
                  </span>
                )}
                {conf && (
                  <span>
                    Safe Total:{' '}
                    <strong>
                      {results.plan_feasibility?.infeasible && conf.max_total_dose <= 0.05
                        ? `Infeasible (${conf.min_total_dose.toFixed(1)}–${conf.max_total_dose.toFixed(1)}U)`
                        : `${conf.min_total_dose.toFixed(1)}–${conf.max_total_dose.toFixed(1)}U`}
                    </strong>
                  </span>
                )}
              </span>
            </button>

            {refExpanded && (
              <div className="opt-ref-body">
                {clin && clin.total_dose > 0 && (
                  <div className="opt-ref-box">
                    <span className="opt-ref-box-title">
                      Standard ICR Reference (1:{clin.icr} · CF {clin.cf})
                    </span>
                    <div className="opt-ref-kv">
                      <span>
                        Carb Cover: <strong>{clin.carb_dose.toFixed(1)}U</strong>
                      </span>
                      <span>
                        Correction: <strong>{clin.correction_dose.toFixed(1)}U</strong>
                      </span>
                      <span>
                        ICR Total: <strong>{clin.total_dose.toFixed(1)}U</strong>
                      </span>
                    </div>
                  </div>
                )}
                {conf && (
                  <div className="opt-ref-box">
                    <span className="opt-ref-box-title">Near-Optimal Safe Dosage Ranges</span>
                    <div className="opt-ref-kv">
                      <span>
                        Immediate:{' '}
                        <strong>
                          {conf.min_immediate_dose.toFixed(1)}–{conf.max_immediate_dose.toFixed(1)}U
                        </strong>
                      </span>
                      <span>
                        Delayed:{' '}
                        <strong>
                          {conf.min_delayed_dose.toFixed(1)}–{conf.max_delayed_dose.toFixed(1)}U
                        </strong>
                      </span>
                      <span>
                        Total:{' '}
                        <strong>
                          {conf.min_total_dose.toFixed(1)}–{conf.max_total_dose.toFixed(1)}U
                        </strong>
                      </span>
                    </div>
                  </div>
                )}
              </div>
            )}
          </div>
        )}
      </section>

      {/* 3. View Switcher Bar */}
      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          gap: '0.75rem',
          flexWrap: 'wrap',
          flexShrink: 0,
        }}
      >
        <div className="segmented-control">
          <button
            type="button"
            className={`segmented-btn ${layoutView === 'split' ? 'active' : ''}`}
            onClick={() => setLayoutView('split')}
          >
            <Columns2 size={14} /> Split View
          </button>
          <button
            type="button"
            className={`segmented-btn ${layoutView === 'graph' ? 'active' : ''}`}
            onClick={() => setLayoutView('graph')}
          >
            <TrendingUp size={14} /> Prediction Graph
          </button>
          <button
            type="button"
            className={`segmented-btn ${layoutView === 'flow' ? 'active' : ''}`}
            onClick={() => setLayoutView('flow')}
          >
            <Activity size={14} /> Physiological Flow
          </button>
        </div>

        {(layoutView === 'split' || layoutView === 'flow') && (
          <div className="segmented-control">
            <button
              type="button"
              className={`segmented-btn ${diagramMode === 'anatomical' ? 'active' : ''}`}
              onClick={() => setDiagramMode('anatomical')}
            >
              <User size={13} /> Anatomical
            </button>
            <button
              type="button"
              className={`segmented-btn ${diagramMode === 'technical' ? 'active' : ''}`}
              onClick={() => setDiagramMode('technical')}
            >
              <Cpu size={13} /> Technical
            </button>
          </div>
        )}
      </div>

      {/* 4. Elevated Chart & Physiological Flow Grid */}
      <div
        className="dashboard-results-grid"
        style={{
          gridTemplateColumns: layoutView === 'split' ? '1fr 1fr' : '1fr',
        }}
      >
        {/* Animated Physiological Dashboard */}
        {currentState && (layoutView === 'split' || layoutView === 'flow') && (
          <div
            className="glass-panel"
            style={{
              display: 'flex',
              flexDirection: 'column',
              justifyContent: 'space-between',
              padding: '1.1rem',
              minHeight: 0,
            }}
          >
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.85rem' }}>
              <div>
                <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.1rem', margin: 0 }}>
                  {(results.model_type || formData.model_type) === 'hovorka'
                    ? 'Hovorka Physiology Flow'
                    : (results.model_type || formData.model_type) === 'uva_padova_baseline'
                      ? 'UVA/Padova (Dalla Man) Physiology Flow'
                      : 'Stubbington-Padova Physiology Flow'}
                </h2>
                <span style={{ fontSize: '0.74rem', color: 'var(--text-muted)' }}>
                  {diagramMode === 'anatomical'
                    ? (results.model_type || formData.model_type) === 'hovorka'
                      ? 'Subcutaneous depots, circulatory tracks, and organ disposal'
                      : '47-state EnKF posterior: SC transit depots, multi-stream gut, liver, and GLUT4 disposal'
                    : 'Compartmental modeling schematic representation'}
                </span>
              </div>
              <div className="timeline-badge">
                T {currentState.time_min > 0 ? '+' : ''}
                {currentState.time_min} min
              </div>
            </div>

            {renderDiagram()}

            <div className="playback-controls" style={{ marginTop: '0.75rem' }}>
              <button
                type="button"
                className="play-btn"
                onClick={togglePlayback}
                style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', justifyContent: 'center' }}
              >
                {isPlaying ? (
                  <>
                    <Pause size={14} /> Pause
                  </>
                ) : (
                  <>
                    <Play size={14} /> Play
                  </>
                )}
              </button>
              <input
                type="range"
                className="time-slider"
                min={0}
                max={results.states.length - 1}
                value={currentTimeIndex}
                onChange={(e) => {
                  setIsPlaying(false);
                  setCurrentTimeIndex(parseInt(e.target.value, 10));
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

        {/* Glucose Prediction Curve */}
        {(layoutView === 'split' || layoutView === 'graph') && (
          <div
            className="glass-panel"
            style={{
              padding: '1.1rem',
              display: 'flex',
              flexDirection: 'column',
              justifyContent: 'space-between',
              minHeight: '360px',
            }}
          >
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.75rem', gap: '0.75rem', flexWrap: 'wrap' }}>
              <div>
                <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.15rem', margin: 0 }}>
                  Glucose Prediction Curve
                </h2>
                <span className="tabular-nums" style={{ fontSize: '0.74rem', color: 'var(--text-muted)' }}>
                  {results.schedule_breakdown
                    ? `Schedule: ${results.schedule_breakdown}`
                    : 'Simulated glycemic response under insulin bolus plan'}
                </span>
              </div>
              {(liveCF || (parsedSchedule && (parsedSchedule.chartWaves.length > 0 || parsedSchedule.chartBoluses.length > 0))) && (
                <div style={{ display: 'flex', gap: '0.75rem', alignItems: 'center', fontSize: '0.72rem', color: 'var(--text-muted)', flexWrap: 'wrap' }}>
                  {parsedSchedule && parsedSchedule.chartBoluses.length > 0 && (
                    <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}>
                      <span style={{ width: '10px', height: '2px', background: '#14b8a6', display: 'inline-block' }} /> Bolus Marker
                    </span>
                  )}
                  {parsedSchedule && parsedSchedule.chartWaves.length > 0 && (
                    <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}>
                      <span
                        style={{
                          width: '12px',
                          height: '10px',
                          background: 'rgba(245, 158, 11, 0.25)',
                          border: '1px dashed #f59e0b',
                          display: 'inline-block',
                          borderRadius: '2px',
                        }}
                      />{' '}
                      Extended Wave
                    </span>
                  )}
                  {liveCF && (
                    <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}>
                      <span
                        style={{
                          width: '14px',
                          height: '0',
                          borderTop: '2px dashed #94a3b8',
                          display: 'inline-block',
                        }}
                      />{' '}
                      {liveCF.bolusLabel}
                    </span>
                  )}
                </div>
              )}
            </div>

            {liveCF && (
              <div className="opt-cf-callout tabular-nums" aria-label="In silico counterfactual comparison">
                <span className="opt-cf-title">
                  vs. Clinical ({liveCF.bolusU.toFixed(1)}U upfront):
                </span>
                <span
                  className={`opt-cf-metric ${
                    liveCF.peakDelta <= -5 ? 'good' : liveCF.peakDelta >= 5 ? 'warn' : 'neutral'
                  }`}
                >
                  Peak {formatCounterfactualDelta(liveCF.peakDelta, ' mg/dL')}
                </span>
                <span className="opt-cf-sep">·</span>
                <span
                  className={`opt-cf-metric ${
                    liveCF.nadirDelta >= 5 ? 'good' : liveCF.nadirDelta <= -5 ? 'warn' : 'neutral'
                  }`}
                >
                  Nadir {formatCounterfactualDelta(liveCF.nadirDelta, ' mg/dL')}
                </span>
                <span className="opt-cf-sep">·</span>
                <span
                  className={`opt-cf-metric ${
                    liveCF.tirDelta >= 2 ? 'good' : liveCF.tirDelta <= -2 ? 'warn' : 'neutral'
                  }`}
                >
                  TIR {formatCounterfactualDelta(liveCF.tirDelta, '%')}
                </span>
                {liveCF.hypoAvoided && (
                  <span className="opt-cf-badge good">Hypo avoided</span>
                )}
                {liveCF.hypoIncurred && (
                  <span className="opt-cf-badge warn">Nadir &lt;70</span>
                )}
              </div>
            )}

            <div className="chart-container" style={{ flex: 1, minHeight: '300px', height: '100%', marginTop: 0 }}>
              <ResponsiveContainer width="100%" height="100%">
                <ComposedChart data={chartData} margin={{ top: 18, right: 10, left: -20, bottom: 0 }}>
                  <CartesianGrid
                    strokeDasharray="3 3"
                    vertical={false}
                    stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(15,23,42,0.05)'}
                  />
                  <XAxis
                    dataKey="time"
                    stroke="var(--text-muted)"
                    fontSize={11}
                    tickFormatter={(t) => (t === 0 ? 'Now' : `${t}m`)}
                  />
                  <YAxis stroke="var(--text-muted)" domain={[0, 300]} allowDataOverflow={true} fontSize={11} />
                  <Tooltip content={<CustomPredictionTooltip />} />
                  <ReferenceLine y={180} stroke="rgba(245, 158, 11, 0.35)" strokeDasharray="6 6" />
                  <ReferenceLine y={70} stroke="rgba(239, 68, 68, 0.4)" strokeDasharray="6 6" />
                  <ReferenceLine y={120} stroke="rgba(16, 185, 129, 0.22)" strokeDasharray="4 6" />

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
                    <ReferenceLine
                      x={currentState.time_min}
                      stroke="var(--accent-primary)"
                      strokeWidth={2}
                      strokeOpacity={0.8}
                    />
                  )}

                  <Line
                    type="monotone"
                    dataKey="history_bg"
                    stroke={isSparseHistory ? 'transparent' : 'var(--text-muted)'}
                    strokeWidth={isSparseHistory ? 0 : 2}
                    dot={
                      isSparseHistory
                        ? { r: 4, fill: 'var(--status-info)', stroke: 'var(--bg-surface)', strokeWidth: 1.5 }
                        : false
                    }
                    activeDot={isSparseHistory ? { r: 6, fill: 'var(--status-info)' } : { r: 4 }}
                    name={isSparseHistory ? 'Fingerstick BG' : 'Actual BG'}
                    strokeOpacity={isSparseHistory ? 1 : 0.6}
                    isAnimationActive={false}
                    connectNulls={false}
                  />
                  {liveCF && (
                    <Line
                      type="monotone"
                      dataKey="clinical_bg"
                      stroke="#94a3b8"
                      strokeWidth={2}
                      strokeDasharray="6 4"
                      strokeOpacity={0.85}
                      dot={false}
                      name={liveCF.bolusLabel}
                      isAnimationActive={false}
                      connectNulls={true}
                    />
                  )}
                  <Line
                    type="monotone"
                    dataKey="predicted_bg"
                    stroke="var(--accent-primary)"
                    strokeWidth={3}
                    dot={false}
                    name="Current Prediction"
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
  );
};

export default OptimizeResultsPanel;
