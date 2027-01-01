/** Physical form of a food item — drives Nutri-Score beverage-category scoring. */
export type FoodPhysicalForm = 'solid' | 'semi_solid' | 'liquid';

/** Provenance for a Nutri-Score grade: official OFF, locally computed, or user-set. */
export type NutriScoreSource = 'off' | 'computed' | 'manual';

/** Provenance for a NOVA group: official OFF, computed from ingredients, or user-set. */
export type NovaSource = 'off' | 'computed_ingredients' | 'manual';

/** Provenance for Food Matrix physical digestion metadata. */
export type FoodMatrixSource = 'llm_off' | 'llm_scan' | 'llm_name_only' | 'manual' | 'mixed';

export interface FoodMatrixMetadata {
  solid_lag_min: number;
  matrix_coupling: number;
  viscosity: number;
  matrix_source: FoodMatrixSource | string;
  matrix_rationale?: string;
}

export interface IngredientsScanResponse {
  ingredients_text: string;
  matrix?: FoodMatrixMetadata;
  food?: FoodItem;
  enrichment_error?: string;
}

export interface FoodItem {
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
  barcode?: string;
  brand?: string;
  ingredients_text?: string;
  serving_weight_g?: number | null;
  gi_rationale?: string;
  source?: 'manual' | 'openfoodfacts' | 'usda_fdc' | 'vlm_scan' | string;
  gi_clamped?: boolean;
  updated_at?: string;
  nova_group?: number | null;
  nutriscore_grade?: string;
  nutriscore_source?: NutriScoreSource | null;
  nova_source?: NovaSource | null;
  physical_form?: FoodPhysicalForm;
  sodium_mg?: number | null;
  caffeine_mg?: number;
  alcohol_grams?: number;
  saturated_fat_g?: number | null;
  additives_count?: number | null;
  solid_lag_min?: number | null;
  matrix_coupling?: number | null;
  viscosity?: number | null;
  matrix_source?: FoodMatrixSource | string;
  matrix_rationale?: string;
  // ── Meal Builder / Food Library upgrade (additive) ──────
  // Effective item count per base serving, or null when unresolved. The
  // backend reports inferred values here without persisting them.
  serving_count?: number | null;
  // Effective count-unit label (e.g. "rolls"), or null when unresolved.
  serving_unit?: string | null;
  // Saved named portions ordered by sort_order then id; the backend always
  // returns a non-null array, but older-server responses may omit it.
  portions?: FoodPortion[];
}

/** A saved named portion: a multiplier of the base serving (weight is descriptive). */
export interface FoodPortion {
  id: number;
  food_id: number;
  label: string;
  multiplier: number;
  weight_g?: number | null;
  sort_order: number;
}

/** One row of the replacement portions document sent on food create/update. */
export interface FoodPortionUpsertRequest {
  /** Omitted/zero means a new row; a supplied ID must belong to this food. */
  id?: number;
  label: string;
  multiplier: number;
  /** Omitted/null means SQL NULL. */
  weight_g?: number | null;
  sort_order?: number;
}

export interface FoodUpsertPayload {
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
  barcode?: string;
  brand?: string;
  ingredients_text?: string;
  serving_weight_g?: number | null;
  gi_rationale?: string;
  source?: 'manual' | 'openfoodfacts' | 'usda_fdc' | 'vlm_scan' | string;
  gi_clamped?: boolean;
  nova_group?: number | null;
  nutriscore_grade?: string;
  nutriscore_source?: NutriScoreSource | null;
  nova_source?: NovaSource | null;
  physical_form?: FoodPhysicalForm;
  sodium_mg?: number | null;
  caffeine_mg?: number;
  alcohol_grams?: number;
  saturated_fat_g?: number | null;
  additives_count?: number | null;
  solid_lag_min?: number | null;
  matrix_coupling?: number | null;
  viscosity?: number | null;
  matrix_source?: FoodMatrixSource | string;
  matrix_rationale?: string;
  // ── Meal Builder / Food Library upgrade (additive) ──────
  // Omitted: preserve raw stored value on PUT, NULL on POST.
  // Null: clear (SQL NULL). Number: finite and greater than zero.
  serving_count?: number | null;
  // Omitted: preserve on PUT. Null/empty: clear. Otherwise trimmed text.
  serving_unit?: string | null;
  // Omitted/null: preserve collection on PUT; empty on POST.
  // Empty array: explicitly remove all portions. Non-empty: full replacement.
  portions?: FoodPortionUpsertRequest[];
}

/** One Open Food Facts sanity-gate finding attached to a barcode lookup. */
export interface OFFSanityIssue {
  code: string;
  detail: string;
}

export interface ScannerHealthResponse {
  vlm_reachable: boolean;
  vlm_url: string;
  vlm_model: string;
  vlm_model_available: boolean;
  off_enabled: boolean;
  usda_enabled?: boolean;
  usda_status?: 'configured' | 'demo_key' | 'disabled' | string;
  usda_using_demo_key?: boolean;
}

export type USDASearchDataType = 'all' | 'foundation' | 'branded';

export interface USDASearchResult {
  fdc_id: number;
  data_type: string;
  preview: ScannedFoodPreview;
}

export interface USDASearchResponse {
  query: string;
  total_hits: number;
  results: USDASearchResult[];
  using_demo_key: boolean;
}

export interface ScannedFoodPreview {
  name: string;
  brand: string;
  category: string;
  serving_desc: string;
  serving_description: string;
  serving_weight_g?: number | null;
  carbs_g: number;
  sugar_g: number;
  fiber_g: number;
  fat_g: number;
  saturated_fat_g?: number | null;
  protein_g: number;
  ingredients_text: string;
  barcode?: string;
  gi_tier: string;
  glycemic_index: number;
  gi_rationale: string;
  gi_clamped: boolean;
  is_liquid_rescue: boolean;
  confidence: number;
  source: 'manual' | 'openfoodfacts' | 'usda_fdc' | 'vlm_scan' | string;
  cached?: boolean;
  existing_food?: FoodItem | null;
  nova_group?: number | null;
  nutriscore_grade?: string;
  nutriscore_source?: NutriScoreSource | null;
  nova_source?: NovaSource | null;
  physical_form?: FoodPhysicalForm;
  sodium_mg?: number | null;
  caffeine_mg?: number;
  alcohol_grams?: number;
  additives_count?: number | null;
  solid_lag_min?: number | null;
  matrix_coupling?: number | null;
  viscosity?: number | null;
  matrix_source?: FoodMatrixSource | string;
  matrix_rationale?: string;
  // ── OFF sanity gate / VLM gating (additive, optional) ──────
  // The backend omits these on clean OFF hits; older servers lack them
  // entirely. Never treat absent as zero or as "false" semantics beyond
  // the safe defaults (no issues, no fallback needed).
  /** Sanity-check findings on the OFF data; empty/omitted when clean. */
  sanity_issues?: OFFSanityIssue[];
  /** True when the backend recommends VLM label verification. */
  vlm_fallback_required?: boolean;
  /** True when this preview came from (or was verified by) the VLM. */
  vlm_verification_used?: boolean;
  /** Energy per serving from OFF, when present. */
  kcal?: number;
}

export interface BackfillScoreDiff {
  id: number;
  name: string;
  field: 'physical_form' | 'nutriscore_grade' | 'nova_group' | string;
  old_value: string;
  new_value: string;
}

export interface BackfillScoresResponse {
  total_scanned: number;
  updated_count: number;
  physical_forms_updated: number;
  nutriscores_computed: number;
  nova_groups_computed: number;
  protected_count: number;
  diffs: BackfillScoreDiff[];
}

export interface GIAuditDiff {
  id: number;
  name: string;
  old_tier: string;
  old_gi: number;
  new_tier: string;
  new_gi: number;
  rationale: string;
}

export interface GIAuditResponse {
  dry_run: boolean;
  total_scanned: number;
  flagged_count: number;
  updated_count: number;
  diffs: GIAuditDiff[];
}

export interface MealComponent {
  foodId: number;
  /** Resolved base-serving multiplier (unrounded; expressions never sent raw). */
  servings: number;
  /** Concise resolved display text, e.g. "16 rolls" — display snapshot only. */
  displayQuantity?: string;
}

/** One editable Meal Builder draft row. There is no stored last-good multiplier. */
export interface MealBuilderRow {
  /** Stable client-generated row ID (duplicate foods get independent rows). */
  id: string;
  foodId: number;
  /** Raw quantity-expression text; kept verbatim while typing. */
  quantity: string;
  /** Selected unit key: 'servings' | 'g' | 'count' | 'portion:<id>'. */
  unit: string;
}

export interface TrajectoryState {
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

export interface ForecastPoint {
  timestamp: string;
  mean: number;
  low: number;
  high: number;
}

export interface ForecastBucket {
  min: number;
  max: number;
  mean: number;
}

export interface BioStatBar {
  id: string;
  name: string;
  subtitle: string;
  score: number;
  status: string;
  tone: 'emerald' | 'cyan' | 'amber' | 'rose';
  higher_good: boolean;
  summary: string;
  drivers: string[];
}

export interface BioStatSuite {
  computed_at: string;
  stats: BioStatBar[];
}

export interface NextCheck {
  minutes_from_now: number;
  suggested_time: string;
  reason: string;
  urgency: 'high' | 'medium' | 'low';
  voi_score?: number;
  hypo_prob_pct?: number;
  info_gain_bits?: number;
  trigger_kind?: string;
}

export type BedtimeReadinessStatus = 'green' | 'amber' | 'red';

export interface BedtimeReadiness {
  status: BedtimeReadinessStatus;
  headline: string;
  reasons: string[];
  suggested_recheck_at?: string;
  estimated_clear_at?: string;
}

export type FluxLeader = 'insulin' | 'carbs' | 'balanced';

export interface FluxPoint {
  timestamp: string;
  offset_min: number;
  carb_pull_mg_dl_min: number;
  insulin_pull_mg_dl_min: number;
  net_flux_mg_dl_min: number;
}

export interface FluxSummary {
  leader: FluxLeader;
  crossover_at?: string;
  peak_carb_at?: string;
  peak_insulin_at?: string;
}

export interface MorningForcingTelemetry {
  a_dawn: number;
  a_fotf: number;
  dawn_mult: number;
  fotf_mult: number;
  fotf_active: boolean;
  wake_time_utc?: string | null;
  minutes_since_wake?: number | null;
  active_caffeine_mg: number;
  caffeine_norm: number;
  caffeine_is_factor: number;
  caffeine_egp_mult: number;
  active_alcohol_grams?: number;
  alcohol_egp_factor?: number;
}

export interface CurrentStateResponse {
  mode: 'cgm' | 'fingerstick' | 'no_data';
  last_bg?: number | null;
  last_bg_timestamp?: string;
  last_bg_source?: string;
  minutes_since_last_bg: number;
  cgm_active?: boolean;
  minutes_since_last_cgm?: number;
  estimated_bg?: number | null;
  estimated_bg_low?: number | null;
  estimated_bg_high?: number | null;
  uncertainty_pm: number;
  iob: number;
  cob: number;
  trend: string;
  observed_slope_mg_dl_min?: number;
  needs_fingerstick: boolean;
  fingerstick_reason: string;
  site_occlusion_suspected?: boolean;
  occlusion_reason?: string;
  bio_stats?: BioStatSuite;
  history_trajectory?: ForecastPoint[];
  forecast: ForecastPoint[];
  next_check?: NextCheck;
  upcoming_carbs_g?: number;
  next_meal_in_min?: number;
  upcoming_bolus_u?: number;
  next_bolus_in_min?: number;
  pure_ode_forecast?: number[];
  bedtime_readiness?: BedtimeReadiness;
  flux_timeline?: FluxPoint[];
  flux_summary?: FluxSummary;
  morning_forcing?: MorningForcingTelemetry;
}

export interface HistoricalBGReading {
  id: number;
  timestamp: string;
  value: number;
  source?: string;
  trend?: string;
}

export type MealSourceConfidence = 'verified_weighed' | 'chain_menu_api' | 'ai_estimate';

export interface HistoricalMealEvent {
  id: number;
  name?: string;
  timestamp: string;
  carbs_g: number;
  fat_g: number;
  protein_g: number;
  sugar_g?: number;
  fiber_g?: number;
  glycemic_index?: number;
  caffeine_mg?: number;
  alcohol_grams?: number;
  source_confidence?: MealSourceConfidence;
}

export interface HistoricalInsulinEvent {
  id: number;
  timestamp: string;
  units: number;
  type: string;
  duration_min?: number;
}

export interface HistoricalDeviceChangeEvent {
  id: number;
  timestamp: string;
  location: string;
  notes?: string;
  previous_site_failed?: boolean;
  failure_lookback_hours?: number;
}

export type ExclusionReason = 'site_leak' | 'occlusion' | 'bad_sensor' | 'illness';

export interface ExclusionWindow {
  id: number;
  start_ts: string;
  end_ts: string;
  reason: ExclusionReason | string;
  notes?: string;
  created_at?: string;
}

export interface HistoricalData {
  start_time: string;
  bg_readings: HistoricalBGReading[];
  meals: HistoricalMealEvent[];
  insulin: HistoricalInsulinEvent[];
  // heart_rate_bpm is an optional, nullable observational field: absent/null
  // must render as a gap (never 0) and is never summed or interpolated.
  activity?: { timestamp: string; steps: number; heart_rate_bpm?: number | null }[];
  site_changes?: HistoricalDeviceChangeEvent[];
  sensor_changes?: HistoricalDeviceChangeEvent[];
  exclusion_windows?: ExclusionWindow[];
  forecast_band?: { min: number; max: number; mean: number }[];
}

export type EditableEvent =
  | {
      kind: 'meal';
      id: number;
      timestamp: string;
      name: string;
      carbs_g: number;
      fat_g: number;
      protein_g: number;
      sugar_g: number;
      fiber_g: number;
      glycemic_index: number;
      caffeine_mg?: number;
      alcohol_grams?: number;
      source_confidence?: MealSourceConfidence;
    }
  | {
      kind: 'bolus';
      id: number;
      timestamp: string;
      units: number;
      type: string;
      duration_min?: number;
    }
  | {
      kind: 'fingerstick';
      id: number;
      timestamp: string;
      value_mgdl: number;
      source: string;
      trend: string;
    }
  | {
      kind: 'site_change';
      id: number;
      timestamp: string;
      location: string;
      notes: string;
      previous_site_failed?: boolean;
      failure_lookback_hours?: number;
    }
  | {
      kind: 'sensor_change';
      id: number;
      timestamp: string;
      location: string;
      notes: string;
    };

export interface EventMutationResponse {
  status: string;
  id: number;
  replayed_from?: string;
  state?: CurrentStateResponse;
}

export interface StartingStateSnapshot {
  mode: string;
  bg: number;
  iob: number;
  cob: number;
  raw_ode_iob: number;
  model_type: string;
  parameters_source: string;
}

export interface DiscreteBolus {
  at_min: number;
  units: number;
}

export interface ExtendedWave {
  start_min: number;
  duration_min: number;
  total_units: number;
}

export interface DoseSchedule {
  meal_start_min: number;
  boluses: DiscreteBolus[];
  extended_waves: ExtendedWave[];
}

/**
 * Additive, non-blocking ICR-reference comparison metadata on the optimize
 * response. Both fields are optional/nullable: older servers omit them, and
 * the backend omits them for manual-sim / blocked runs. Display-only — they
 * must never gate, clamp, or alter the recommended bolus.
 */
export interface OptimizeReferenceComparison {
  /** IOB-adjusted ICR reference bolus in units, or null/omitted when unavailable. */
  ref_bolus_u?: number | null;
  /** Signed model-recommended total minus the reference, in units. */
  delta_from_ref_u?: number | null;
}

export interface ClinicalCounterfactual {
  bolus_u: number;
  trajectory: number[];
  peak_bg: number;
  min_bg: number;
  tir_pct: number;
}

export interface ResultsData extends OptimizeReferenceComparison {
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
  clinical_counterfactual?: ClinicalCounterfactual | null;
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
  // Pure ODE (pre-LSTM-residual merge) glucose baseline across the horizon.
  ode_baseline_mgdl?: number[];
  // Max |hybrid − ODE| deviation (mg/dL) across the horizon (0 when no LSTM merge).
  lstm_max_abs_delta: number;
  coherence_reason?: string;
  // Non-blocking advisory set when a fresh fingerstick downgraded a 6h RMSE
  // coherence breach (dosing stays available; the UI shows an amber warning).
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
}

export type TabId = 'dashboard' | 'optimize' | 'foods' | 'log' | 'history' | 'trends' | 'leaderboard' | 'physiology' | 'logbook' | 'casestudies' | 'ablation' | 'report' | 'residuals' | 'counterfactual';

export interface EndoReportPeriod {
  start_date: string;
  end_date: string;
  days: number;
  generated_at: string;
  tz_offset_min: number;
  data_mode: 'cgm' | 'fingerstick' | 'hybrid' | 'empty';
  earliest_db_date?: string;
  latest_db_date?: string;
  latest_cgm_date?: string;
}

export interface EndoKPIs {
  total_readings: number;
  cgm_readings: number;
  fingerstick_readings: number;
  hi_count: number;
  active_days: number;
  cgm_active_pct: number;
  checks_per_active_day: number;
  mean_bg: number;
  sd_bg: number;
  cv_pct: number;
  cv_reliable: boolean;
  gmi: number;
  gmi_reliable: boolean;
  tbr_very_low_pct: number;
  tbr_low_pct: number;
  tbr_total_pct: number;
  tir_pct: number;
  tar_high_pct: number;
  tar_very_high_pct: number;
  tar_total_pct: number;
  avg_daily_bolus_u: number;
  avg_daily_basal_u: number;
  avg_daily_tdd_u: number;
  basal_pct: number;
  bolus_pct: number;
  avg_daily_carbs_g: number;
  total_meals_logged: number;
  total_boluses_logged: number;
}

export interface EndoHourlyAGP {
  hour: number;
  label: string;
  count: number;
  p10: number;
  p25: number;
  median: number;
  p75: number;
  p90: number;
  mean: number;
}

export interface EndoBGEntry {
  time: string;
  value: number;
  source: string;
}

export interface EndoMealEntry {
  time: string;
  name: string;
  carbs_g: number;
  protein_g: number;
  fat_g: number;
}

export interface EndoBolusEntry {
  time: string;
  units: number;
  type: string;
}

export interface EndoDailyLog {
  date: string;
  day_label: string;
  cgm_count: number;
  fingerstick_count: number;
  hi_count: number;
  mean_bg: number;
  min_bg: number;
  max_bg: number;
  tir_pct: number;
  total_carbs_g: number;
  total_bolus_u: number;
  meal_count: number;
  bolus_count: number;
  site_change_note?: string;
  fingersticks: EndoBGEntry[];
  meals: EndoMealEntry[];
  boluses: EndoBolusEntry[];
}

export interface EndoInsight {
  id: string;
  category: string;
  severity: 'positive' | 'warning' | 'info';
  title: string;
  summary: string;
  metric: string;
  print_title?: string;
  print_summary?: string;
}

export interface EndoAGPPoint {
  minute_of_day: number;
  time: string;
  date: string;
  value: number;
  source: string;
}

export interface EndoEstimatedTIR {
  available: boolean;
  method: string;
  max_gap_hours: number;
  covered_hours: number;
  covered_steps: number;
  span_count: number;
  mean_bg: number;
  tbr_very_low_pct: number;
  tbr_low_pct: number;
  tbr_total_pct: number;
  tir_pct: number;
  tir_low_pct: number;
  tir_high_pct: number;
  tar_high_pct: number;
  tar_very_high_pct: number;
  tar_total_pct: number;
}

export interface EndoProfile {
  icr: number;
  cf: number;
  target_bg: number;
  is_calibrated: boolean;
  discovered_cf: number;
  discovered_icr: number;
}

export interface EndoSparklinePoint {
  hour: number;
  minute_of_day: number;
  value: number;
  count: number;
}

export interface EndoBestDay {
  date: string;
  day_label: string;
  reading_count: number;
  cgm_coverage_pct: number;
  tir_pct: number;
  mean_bg: number;
  cv_pct: number;
  total_carbs_g: number;
  total_bolus_u: number;
  total_basal_u: number;
  total_insulin_u: number;
  trajectory: EndoSparklinePoint[];
}

export interface EndoPeriodComparison {
  prior_start_date: string;
  prior_end_date: string;
  prior_data_mode: string;
  prior_readings: number;
  tir_pct_delta?: number | null;
  tar_total_pct_delta?: number | null;
  tbr_total_pct_delta?: number | null;
  mean_bg_delta?: number | null;
  gmi_delta?: number | null;
  cv_pct_delta?: number | null;
  avg_daily_tdd_u_delta?: number | null;
  avg_daily_carbs_g_delta?: number | null;
}

export interface EndoTimeOfDayBlock {
  key: 'overnight' | 'morning' | 'afternoon' | 'evening' | string;
  label: string;
  time_range: string;
  reading_count: number;
  mean_bg: number;
  tir_pct: number;
  tar_pct: number;
  tbr_pct: number;
}

export interface EndoDayGroupStats {
  window_days: number;
  active_days: number;
  reading_count: number;
  meal_count: number;
  bolus_count: number;
  tir_pct: number;
  mean_bg: number;
  avg_daily_carbs_g: number;
  avg_daily_bolus_u: number;
  avg_daily_basal_u: number;
  avg_daily_insulin_u: number;
}

export interface EndoWeekdayWeekend {
  weekday: EndoDayGroupStats;
  weekend: EndoDayGroupStats;
}

export interface EndoEventSummary {
  low_70_count: number;
  low_54_count: number;
  high_250_count: number;
  rebound_high_count: number;
}

export interface EndoReportResponse {
  period: EndoReportPeriod;
  kpis: EndoKPIs;
  profile?: EndoProfile;
  estimated_tir?: EndoEstimatedTIR;
  estimated_agp_hourly?: EndoHourlyAGP[];
  agp_hourly: EndoHourlyAGP[];
  fingerstick_points: EndoAGPPoint[];
  daily_log: EndoDailyLog[];
  insights: EndoInsight[];
  best_day?: EndoBestDay | null;
  prior_comparison?: EndoPeriodComparison | null;
  time_of_day?: EndoTimeOfDayBlock[];
  weekday_weekend?: EndoWeekdayWeekend | null;
  event_summary?: EndoEventSummary;
}

export interface FormData {
  weight: number;
  carbs_g: number;
  sugar_g: number;
  fat_g: number;
  protein_g: number;
  fiber_g: number;
  infusion_site: string;
  model_type: string;
  enable_lstm: boolean;
  simulate_only: boolean;
  manual_bolus: number;
}

export interface LogFormData {
  name: string;
  carbs_g: number;
  fat_g: number;
  protein_g: number;
  sugar_g: number;
  fiber_g: number;
  units: number;
  type: string;
}

export type SyncStreamState =
  | 'disabled'
  | 'attempted_failed'
  | 'successful_empty'
  | 'successful_with_events'
  | 'scheduled_only'
  | 'observed';

export type SyncCollectionState =
  | 'disabled'
  | 'attempted_failed'
  | 'successful_empty'
  | 'successful_with_events';

export interface SyncStreamStatus {
  id: string;
  name: string;
  status: 'ok' | 'stale' | 'disconnected' | 'never';
  last_sync_at?: string;
  age_minutes: number;
  age_label: string;
  detail: string;
  /** Machine-readable state the sync-health UI branches on (omitted when the legacy status enum is authoritative). */
  state?: SyncStreamState;
  /** Collector pipeline outcome for the basal telemetry stream, independent of legacy basal_rates rows. */
  collection_state?: SyncCollectionState;
  /** Legacy basal_rates rows exist (programmed schedule records — not telemetry, not delivered insulin). */
  has_legacy_scheduled?: boolean;
  /** True only when delivered insulin is verified; programmed/scheduled basal never satisfies this. */
  delivery_verified?: boolean;
  /** Collector's PII-free "Glooko observed a bolus" marker time (RFC3339). */
  observed_at?: string;
  /** Qualifies observed_at: 'observed_recent' (<=24h) or 'observed_stale' (>24h). */
  observed_state?: 'observed_recent' | 'observed_stale';
}

export interface SyncAlert {
  code: string;
  severity: 'error' | 'warning';
  title: string;
  message: string;
}

export interface SyncStatusResponse {
  overall_status: 'healthy' | 'degraded' | 'alert';
  fingerstick_mode: boolean;
  streams: SyncStreamStatus[];
  alerts: SyncAlert[];
  carbs_24h: number;
  bolus_24h: number;
  checked_at: string;
}

export interface AutoDetectCaseStudiesResponse {
  pinned: number;
  skipped: number;
  skipped_reasons?: string[];
}

export interface FoodSurpriseEntry {
  food_id: number;
  food_name: string;
  brand?: string;
  sample_count: number;
  observation_count: number;
  mean_surprise_mgdl: number;
  rmse_mgdl: number;
  direction: 'harder' | 'lighter' | 'aligned' | string;
  low_sample: boolean;
  nova_group?: number | null;
  nutriscore_grade?: string;
  saturated_fat_g?: number | null;
  fat_g: number;
  additives_count?: number | null;
}

export interface NovaMatrixBucket {
  nova_group: number;
  label: string;
  meal_count: number;
  observation_count: number;
  mean_residual_mgdl: number;
  mae_mgdl: number;
  low_sample: boolean;
}

export interface SaturatedFatBucket {
  bucket: 'low' | 'moderate' | 'high' | string;
  label: string;
  meal_count: number;
  observation_count: number;
  mean_late_residual_mgdl: number;
  mae_late_mgdl: number;
  avg_sat_fat_g: number;
  avg_sat_fat_ratio: number;
  low_sample: boolean;
}

export interface SaturatedFatCorrelation {
  buckets: SaturatedFatBucket[];
  sat_fat_grams_r: number | null;
  sat_fat_ratio_r: number | null;
  sample_meals: number;
  low_sample: boolean;
}

export interface WeeklyDietQualityPoint {
  week_start: string;
  total_meals: number;
  nova_1_to_3_meals: number;
  nova_4_meals: number;
  nova_4_meal_pct: number;
  nova_1_to_3_kcal: number;
  nova_4_kcal: number;
  nova_4_kcal_pct: number;
  avg_additives: number | null;
}

export interface NutriscoreBucket {
  grade: string;
  count: number;
  pct: number;
}

export interface DietQualityDriftSummary {
  weekly: WeeklyDietQualityPoint[];
  total_tagged_meals: number;
  overall_nova_4_meal_pct: number;
  overall_nova_4_kcal_pct: number;
  avg_additives_per_meal: number | null;
  nutriscore_distribution: NutriscoreBucket[];
  sparse_data: boolean;
}

export interface FoodCorrelationsResponse {
  days: number;
  total_meals_in_window: number;
  excluded_meals_count: number;
  linked_meals_count: number;
  evaluated_meals_count: number;
  sparse_data: boolean;
  surprise_leaderboard: FoodSurpriseEntry[];
  nova_matrix: NovaMatrixBucket[];
  saturated_fat_impact: SaturatedFatCorrelation;
  diet_quality_drift: DietQualityDriftSummary;
}

/**
 * One row on the Log & Optimize glucose chart. `time` is minutes relative to
 * the meal/simulation start (negative = history); `history_bg` keeps null for
 * steps with no observation so gaps stay gaps (never 0).
 */
export interface OptimizeChartPoint {
  time: number;
  history_bg?: number | null;
  predicted_bg?: number;
  clinical_bg?: number;
  pred_min?: number;
  pred_max?: number;
  pred_mean?: number;
}

export interface ClinicalSettings {
  icr: number;
  cf: number;
  target_bg: number;
  max_auto_basal_rate?: number;
  body_weight_kg?: number;
}

export interface ResidualBucketStats {
  key: string;
  label: string;
  sublabel?: string;
  n: number;
  mean_residual_mgdl: number | null;
  rmse_mgdl: number | null;
  mae_mgdl: number | null;
  low_sample: boolean;
}

export interface BolusSizeResidualRow {
  size_key: 'small' | 'medium' | 'large' | string;
  size_label: string;
  early: ResidualBucketStats;
  mid_late: ResidualBucketStats;
}

export interface EnKFResidualBreakdownResponse {
  days: number;
  window_start: string;
  window_end: string;
  total_observations: number;
  cgm_observations: number;
  fingerstick_observations: number;
  excluded_count: number;
  cgm_coverage_pct: number;
  data_mode: 'cgm' | 'hybrid' | 'fingerstick' | 'empty' | string;
  sparse_data: boolean;
  overall: ResidualBucketStats;
  by_bolus_size_timing: BolusSizeResidualRow[];
  by_time_of_day: ResidualBucketStats[];
  by_pod_site_age: ResidualBucketStats[];
  unattributed_pod_age: number;
}

export interface MLStatusResponse {
  sidecar_reachable: boolean;
  sidecar_status: 'healthy' | 'degraded' | 'offline' | string;
  sidecar_error?: string;
  model_loaded: boolean;
  checkpoint_exists: boolean;
  checkpoint_path?: string;
  model_dir?: string;
  checkpoint_updated_at: string | null;
  last_trained_at: string | null;
  eligible_training_windows: number;
  min_windows_to_train: number;
  lookback_days: number;
  longest_continuous_hours: number;
  training_ready: boolean;
}

export type CounterfactualOutcome = 'win' | 'tie' | 'loss';
export type CounterfactualComparisonMethod = 'cgm_matched' | 'in_silico_ode';
export type CounterfactualAdherenceStatus = 'followed' | 'deviated';

export interface CounterfactualMealRow {
  id: number;
  meal_time: string;
  decision_time: string;
  meal_name: string;
  carbs_g: number;
  fat_g: number;
  protein_g: number;
  starting_bg: number;
  starting_iob: number;
  mode: string;
  actual_bolus_u: number;
  recommended_bolus_u: number;
  recommended_prebolus_min: number;
  recommended_delayed_u: number;
  clinical_bolus_u: number;
  obs_count: number;
  sample_count: number;
  sparse_obs: boolean;
  comparison_method: CounterfactualComparisonMethod;
  adherence_status: CounterfactualAdherenceStatus;
  actual_peak_bg: number;
  clinical_peak_bg: number;
  peak_delta_mg_dl: number;
  actual_min_bg: number;
  clinical_min_bg: number;
  min_delta_mg_dl: number;
  actual_tir_pct: number;
  clinical_tir_pct: number;
  tir_delta_pct: number;
  hypo_avoided: boolean;
  hypo_incurred: boolean;
  outcome: CounterfactualOutcome;
  outcome_reason: string;
}

export interface CounterfactualScorecardResponse {
  days: number;
  window_start: string;
  window_end: string;
  baseline_label: string;
  include_deviated: boolean;
  icr: number;
  cf: number;
  target_bg: number;
  meals_evaluated: number;
  avg_peak_delta_mg_dl: number | null;
  avg_tir_delta_pct: number | null;
  hypos_avoided: number;
  wins: number;
  ties: number;
  losses: number;
  skipped_excluded: number;
  skipped_insufficient_bg: number;
  skipped_no_state: number;
  skipped_overlapping: number;
  skipped_small_snack: number;
  skipped_deviated: number;
  skipped_unoptimized: number;
  meals: CounterfactualMealRow[];
}

export interface AblationResult {
  id: number;
  studyId: string;
  configName: string;
  description: string;
  extRef: string;
  depth: number; // 0=reference, 1=single, 2=pair, 3=triple
  evalRmse: number;
  params: number[];
  divergence: Record<string, number>;
  predictions: number[];
  actuals: number[];
  cgegaOverall: number;
  cgegaBenign: number;
  cgegaHypo: number;
  cgegaEu: number;
  cgegaHyper: number;
}

export interface AblationProgress {
  running: boolean;
  totalConfigs: number;
  completedNum: number;
  currentConfig: string;
  startedAt: string; // RFC3339 timestamp from server
  results: {
    configName: string;
    rmse: number;
    deltaRmse: number;
    deltaPct: number;
  }[];
}

// ── Pump delivery profile (provider/pump abstraction plan, step 2.11) ────
// Mirrors GET /api/pump/profile (services/core handleGetPumpProfile
// encoding pkg/delivery.PumpProfile). Field names match the Go JSON tags
// exactly; a failing/absent endpoint must never blank the dosing UI, so
// callers pair this with DEFAULT_PUMP_PROFILE (ui/src/api.ts) as the
// safe fallback.

/** Insulin delivery hardware category (pkg/delivery.Modality). */
export type PumpModality = 'patch_pump' | 'tube_pump' | 'mdi';

/** Rapid-acting insulin formulation used for IOB computation. */
export interface Formulation {
  /** Canonical formulation name (e.g. "fiasp"). */
  name: string;
  /** Time-to-peak of the IOB curve in minutes. */
  peak_min: number;
  /** Duration of insulin action in minutes. */
  dia_min: number;
}

/** Active pump/delivery capabilities driving dosing UI behavior. */
export interface PumpProfile {
  /** Profile identifier (e.g. "default", "omnipod-5", "tandem-t-slim", "mdi"). */
  name: string;
  modality: PumpModality;
  /** Deliverable bolus resolution and bounds (Units). */
  bolus_step_u: number;
  min_bolus_u: number;
  max_bolus_u: number;
  /** Square-wave (extended) bolus availability and duration snapping (minutes). */
  supports_extended: boolean;
  extended_dur_min: number;
  extended_dur_max: number;
  extended_step_min: number;
  /** Extended-wave start delay relative to the immediate bolus (minutes). */
  start_delay_min: number;
  start_delay_max: number;
  start_delay_step_min: number;
  /** Simulation-clock window [0, N) treated as immediate bolus delivery. */
  immediate_window_min: number;
  /** Whether a rapid bolus may overlap an active extended wave. */
  allow_rapid_during_extended: boolean;
  supports_auto_basal: boolean;
  /** Whether automated mode turns off extended boluses (e.g. Omnipod 5). */
  auto_mode_disables_extended: boolean;
  /** Infusion-site wear cap in hours; 0 disables site tracking (MDI). */
  site_life_hours: number;
  formulation: Formulation;
}

/**
 * Web Push alert preferences (GET/PUT /api/push/preferences). Alert triggers
 * are observational reminders only — they never alter dosing logic.
 */
export interface PushPreferences {
  /** Follow-up and extended-wave bolus reminders. */
  bolus_due: boolean;
  /** VOI peak / fingerstick check prompts. */
  bg_check_due: boolean;
  /** Low uncertainty-bound hypo warnings. */
  hypo_risk: boolean;
  /** Infusion-site wear reminders (pump profiles only; hidden for MDI). */
  site_change_due: boolean;
  /** Wide EnKF uncertainty-cone nudges. */
  uncertainty_high: boolean;
  /** Suppress non-critical alerts during the quiet window. */
  quiet_hours_enabled: boolean;
  /** Quiet window start, "HH:MM" local time. */
  quiet_start: string;
  /** Quiet window end, "HH:MM" local time. */
  quiet_end: string;
  /** Let hypo-risk alerts through even during quiet hours. */
  hypo_bypass_quiet_hours: boolean;
}

// ── Profile → Devices (dated device/insulin/CGM-sensor history) ────────
// Mirrors GET/PUT /api/devices/profile and GET /api/devices/history
// (services/core/device_history.go).

/** Selectable pump/delivery presets (pkg/delivery.ProfileByName). */
export type PumpPresetId = 'default' | 'omnipod-5' | 'tandem-t-slim' | 'mdi';
/** Rapid-acting insulin formulations (pkg/delivery.FormulationByName). */
export type FormulationId = 'fiasp' | 'novolog' | 'humalog';
/** CGM sensor presets (pkg/glucose.SensorPresetByID); '' = service default. */
export type SensorPresetId =
  | ''
  | 'dexcom_g6'
  | 'dexcom_g7'
  | 'dexcom_g7_15d'
  | 'libre_2'
  | 'libre_3'
  | 'medtronic_guardian'
  | 'none';

export interface DeviceSensorMeta {
  kind: string;
  provider: string;
  cadence_min: number;
  life_hours: number;
  warmup_min: number;
  tau_min: number;
}

/** GET/PUT /api/devices/profile response: the devices active now. */
export interface DevicesProfile {
  pump_preset: string;
  pump: PumpProfile;
  formulation: string;
  formulation_params: Formulation;
  sensor_preset_id: string;
  sensor: DeviceSensorMeta;
  /** RFC 3339 UTC; absent until a dated transition has been recorded. */
  effective_from?: string;
  notes?: string;
}

/** PUT /api/devices/profile request body. */
export interface DevicesProfileUpdate {
  pump_preset: PumpPresetId;
  formulation: FormulationId;
  sensor_preset_id: SensorPresetId;
  /** RFC 3339; omitted = now. */
  effective_from?: string;
  notes?: string;
}

/** One row of GET /api/devices/history (chronological, oldest first). */
export interface DeviceHistoryItem {
  id: number;
  /** RFC 3339 UTC; empty for the synthesized initial configuration. */
  effective_from: string;
  pump_preset: string;
  modality: string;
  formulation: string;
  sensor_preset_id: string;
  notes?: string;
  is_seed: boolean;
  active: boolean;
}

// ── Quick Estimate (/api/meals/estimate) ─────────────────────────────────
export interface MealEstimateComponent {
  name: string;
  portion_desc: string;
  carbs_g: number;
  sugar_g?: number;
  fat_g: number;
  protein_g: number;
  fiber_g: number;
  caffeine_mg?: number;
  alcohol_grams?: number;
  gi_tier?: string;
  glycemic_index?: number;
  physical_form?: FoodPhysicalForm;
  solid_lag_min?: number | null;
  matrix_coupling?: number | null;
  viscosity?: number | null;
  source_tool: string;
}

export interface MealEstimateTotals {
  carbs_g: number;
  sugar_g: number;
  fat_g: number;
  protein_g: number;
  fiber_g: number;
  caffeine_mg?: number;
  alcohol_grams?: number;
}

export interface MealEstimateRequest {
  text?: string;
  image_base64?: string;
}

export interface MealEstimateResponse {
  meal_name: string;
  components: MealEstimateComponent[];
  totals: MealEstimateTotals;
  gi_tier?: string;
  glycemic_index?: number;
  physical_form?: FoodPhysicalForm;
  solid_lag_min?: number | null;
  matrix_coupling?: number | null;
  viscosity?: number | null;
  matrix_source?: FoodMatrixSource | string;
  matrix_rationale?: string;
  confidence: string;
  source_confidence: MealSourceConfidence;
  model: string;
  tool_calls_made: number;
}
