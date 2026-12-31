// API base: same-origin by default (paths already start with /api/...).
// Override for deployments where the API lives elsewhere (e.g. behind a
// gateway that strips the /api prefix) with VITE_API_BASE at build time.
// In Docker, nginx (deploy/docker/nginx.conf) reverse-proxies /api/ to the
// core service; during local dev, ui/vite.config.ts proxies /api to :8080.
export const API_BASE = (import.meta.env.VITE_API_BASE as string | undefined) ?? '';

async function request<T>(path: string, options?: RequestInit): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, options);
  const text = await res.text();
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`;
    if (text) {
      try {
        const parsed = JSON.parse(text);
        if (parsed?.message) msg = parsed.message;
        else if (parsed?.error) msg = parsed.error;
        else msg = text;
      } catch {
        msg = text;
      }
    }
    throw new Error(msg);
  }
  if (!text.trim()) {
    return undefined as T;
  }
  return JSON.parse(text) as T;
}

function post<T>(path: string, body: unknown): Promise<T> {
  return request<T>(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
}

function put<T>(path: string, body: unknown): Promise<T> {
  return request<T>(path, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
}

function patch<T>(path: string, body: unknown): Promise<T> {
  return request<T>(path, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
}

function del<T>(path: string, body?: unknown): Promise<T> {
  return request<T>(path, {
    method: 'DELETE',
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
}

// ── Pump profile (provider/pump abstraction plan, step 2.11) ───────────
// Mirrors delivery.DefaultProfile() (pkg/delivery/types.go): the constants the
// dosing stack implicitly assumed before the pump abstraction. Used as the
// safe fallback when GET /api/pump/profile fails or is unreachable (e.g.
// offline PWA, older core without the route) — never blank the dosing UI.
export const DEFAULT_PUMP_PROFILE: import('./types').PumpProfile = {
  name: 'default',
  modality: 'patch_pump',
  bolus_step_u: 0.1,
  min_bolus_u: 0,
  max_bolus_u: 30,
  supports_extended: true,
  extended_dur_min: 60,
  extended_dur_max: 240,
  extended_step_min: 15,
  start_delay_min: 0,
  start_delay_max: 60,
  start_delay_step_min: 5,
  immediate_window_min: 20,
  allow_rapid_during_extended: true,
  supports_auto_basal: true,
  auto_mode_disables_extended: false,
  site_life_hours: 168,
  formulation: { name: 'fiasp', peak_min: 60, dia_min: 300 },
};

/**
 * Fetch the active pump/delivery profile (GET /api/pump/profile).
 * Falls back to DEFAULT_PUMP_PROFILE (identical to the core service's
 * delivery.DefaultProfile()) on any transport/server error so a failing
 * endpoint never blanks dosing inputs. Abort errors still propagate.
 */
export async function fetchPumpProfile(signal?: AbortSignal): Promise<import('./types').PumpProfile> {
  try {
    return await request<import('./types').PumpProfile>('/api/pump/profile', { signal });
  } catch (err: unknown) {
    if (isAbortError(err)) throw err;
    return DEFAULT_PUMP_PROFILE;
  }
}

// ── Profile → Devices (dated device history) ───────────
export const DEFAULT_SENSOR_META: import('./types').DeviceSensorMeta = {
  kind: 'cgm',
  provider: '',
  cadence_min: 5,
  life_hours: 0,
  warmup_min: 0,
  tau_min: 0,
};

export const fetchDevicesProfile = (signal?: AbortSignal): Promise<import('./types').DevicesProfile> =>
  request<import('./types').DevicesProfile>('/api/devices/profile', { signal });

/** Append a dated device/insulin/sensor transition; resolves to the new active devices. */
export const saveDevicesProfile = (
  body: import('./types').DevicesProfileUpdate
): Promise<import('./types').DevicesProfile> =>
  put<import('./types').DevicesProfile>('/api/devices/profile', body);

export const fetchDevicesHistory = async (
  signal?: AbortSignal
): Promise<import('./types').DeviceHistoryItem[]> =>
  (await request<{ history: import('./types').DeviceHistoryItem[] }>('/api/devices/history', { signal })).history ?? [];

// ── Web Push (bolus alerts) ─────────────────────────────
export const fetchVapidPublicKey = async (): Promise<string> =>
  (await request<{ public_key: string }>('/api/push/vapid-public-key')).public_key;

export const subscribePush = (subscription: PushSubscriptionJSON): Promise<{ subscribed: boolean }> =>
  post('/api/push/subscribe', subscription);

export const unsubscribePush = (endpoint: string): Promise<{ removed: boolean }> =>
  del('/api/push/subscribe', { endpoint });

export const sendPushTest = (): Promise<{ delivered: number; pruned: number }> =>
  post('/api/push/test', {});

// ── Web Push preferences (GET/PUT /api/push/preferences) ─
// Alert-trigger and quiet-hour preferences, persisted server-side. The
// defaults mirror the backend's contract defaults so a first-time user (or a
// core that has never stored preferences) sees sensible editable values.
export const DEFAULT_PUSH_PREFERENCES: import('./types').PushPreferences = {
  bolus_due: true,
  bg_check_due: true,
  hypo_risk: true,
  site_change_due: true,
  uncertainty_high: false,
  quiet_hours_enabled: false,
  quiet_start: '23:00',
  quiet_end: '07:00',
  hypo_bypass_quiet_hours: true,
};

/** Fetch saved Web Push alert preferences (GET /api/push/preferences). */
export const fetchPushPreferences = (): Promise<import('./types').PushPreferences> =>
  request<import('./types').PushPreferences>('/api/push/preferences');

/** Persist Web Push alert preferences (PUT /api/push/preferences). */
export const savePushPreferences = (
  prefs: import('./types').PushPreferences,
): Promise<import('./types').PushPreferences> =>
  put<import('./types').PushPreferences>('/api/push/preferences', prefs);

// ── Shared error narrowing helpers ──────────────────────
// Fetch aborts surface as DOMException/Error-like objects whose `name` is
// 'AbortError'. Structural narrowing (typeof + `in`) keeps call sites free of
// `any` without relying on instanceof across browser/jsdom environments.
export function isAbortError(err: unknown): boolean {
  return typeof err === 'object' && err !== null && 'name' in err && err.name === 'AbortError';
}

/** Extracts a human-readable message from an unknown caught error. */
export function errorMessage(err: unknown, fallback: string): string {
  if (
    typeof err === 'object' &&
    err !== null &&
    'message' in err &&
    typeof err.message === 'string' &&
    err.message
  ) {
    return err.message;
  }
  return fallback;
}

// ── History ─────────────────────────────────────────────
export const fetchHistory = (hours = 24, signal?: AbortSignal) =>
  request<import('./types').HistoricalData>(`/api/history?hours=${hours}`, { signal });

// ── Heart Rate (observational overlay) ───────────────────
// Additive heart-rate contract fields for case-study windows. Everything is
// optional so staggered deploys stay safe: older responses without these
// fields must not fail or render 0 bpm. Nulls stay null — HR is display-only
// and is never summed, interpolated, or projected into predictions.
export interface CaseStudyHeartRatePoint {
  stepIndex: number;
  bpm: number | null;
}

export interface CaseStudyHeartRateFields {
  /** UTC timestamp of stepIndex 0 (the pinned event sits at +5 minutes). */
  chartOrigin?: string;
  /** Sparse per-step heart rate; negative indices cover context/warmup. */
  heartRate?: CaseStudyHeartRatePoint[];
}

export const fetchForecastBand = async (signal?: AbortSignal) => {
  try {
    const data = await request<{ forecast_band?: import('./types').ForecastBucket[] }>('/api/predictions/past', { signal });
    return data.forecast_band || [];
  } catch (err: unknown) {
    if (isAbortError(err)) throw err;
    return [];
  }
};

export const fetchLatestPrediction = async (signal?: AbortSignal) => {
  try {
    const data = await request<{ start_time: string; curve: number[] }>('/api/predictions/latest', { signal });
    return data;
  } catch (err: unknown) {
    if (isAbortError(err)) throw err;
    return null;
  }
};

// ── CGM ─────────────────────────────────────────────────
/** One CGM or fingerstick sample from GET /api/cgm. */
export interface CGMPoint {
  timestamp?: string;
  min?: number;
  value: number;
  source?: string;
}

export const fetchCGM = (start: string, duration: number, signal?: AbortSignal) =>
  request<CGMPoint[]>(`/api/cgm?start=${encodeURIComponent(start)}&duration=${duration}`, { signal });

// ── Dashboard & Fingerstick ─────────────────────────────
export const fetchCurrentBG = (signal?: AbortSignal) =>
  request<{ value: number; timestamp: string; trend?: string }>('/api/cgm/current', { signal }).catch(() => null);

export const fetchCurrentState = (signal?: AbortSignal) => {
  const tzOffset = new Date().getTimezoneOffset();
  return request<import('./types').CurrentStateResponse>(
    `/api/state/current?tz_offset=${encodeURIComponent(String(tzOffset))}`,
    { signal }
  ).catch((err: unknown) => {
    if (isAbortError(err)) throw err;
    return null;
  });
};

export const logBG = (value_mgdl: number, source = 'fingerstick', censored_high = false) =>
  post<{ status: string; value_mgdl: number; source: string; timestamp: string }>('/api/log/bg', {
    value_mgdl,
    source,
    censored_high,
  });

export const logSiteChange = (
  location = 'Abdomen',
  notes = '',
  options?: {
    timestamp?: string;
    previous_site_failed?: boolean;
    failure_lookback_hours?: number;
  }
) =>
  post<{ status: string; exclusion_window?: import('./types').ExclusionWindow }>('/api/log/site_change', {
    location,
    notes,
    ...(options?.timestamp ? { timestamp: options.timestamp } : {}),
    ...(options?.previous_site_failed
      ? {
          previous_site_failed: true,
          failure_lookback_hours: options.failure_lookback_hours ?? 8,
        }
      : {}),
  });

export const logSensorChange = (
  location = 'Abdomen',
  notes = '',
  options?: {
    timestamp?: string;
  }
) =>
  post<{ status: string }>('/api/log/sensor_change', {
    location,
    notes,
    ...(options?.timestamp ? { timestamp: options.timestamp } : {}),
  });

export const fetchLatestSiteChange = (signal?: AbortSignal) =>
  request<{ timestamp?: string }>('/api/site_change/latest', { signal });

export const fetchLatestSensorChange = (signal?: AbortSignal) =>
  request<{ timestamp?: string }>('/api/sensor_change/latest', { signal });

export const executePlan = (payload: unknown) =>
  post<StatusResponse>('/api/log/execute', payload);

// ── Exclusion Windows ───────────────────────────────────
export const fetchExclusions = (hours?: number, signal?: AbortSignal) =>
  request<import('./types').ExclusionWindow[]>(
    hours != null ? `/api/exclusions?hours=${hours}` : '/api/exclusions',
    { signal }
  ).catch((err: unknown) => {
    if (isAbortError(err)) throw err;
    return [] as import('./types').ExclusionWindow[];
  });

export const createExclusion = (payload: {
  start_ts: string;
  end_ts: string;
  reason?: import('./types').ExclusionReason | string;
  notes?: string;
}) => post<import('./types').ExclusionWindow>('/api/exclusions', payload);

export const deleteExclusion = (id: number) =>
  del<{ status: string; id: number }>(`/api/exclusions/${id}`);

// ── Optimize ────────────────────────────────────────────
// Typed with the shared response shape so the additive, non-blocking
// ICR-reference comparison fields (ref_bolus_u / delta_from_ref_u) are
// visible to callers. Both are optional/nullable for older servers.
export const runOptimizer = (data: unknown) =>
  post<import('./types').ResultsData>('/api/optimize', data);

// ── Foods & Scanner ─────────────────────────────────────
// Portions are normalized to a non-null array so older-server responses
// (which lack the field entirely) remain safe to render and convert.
export const fetchFoods = () =>
  request<import('./types').FoodItem[]>('/api/foods')
    .then((foods) => (foods || []).map((f) => ({ ...f, portions: f.portions ?? [] })))
    .catch(() => [] as import('./types').FoodItem[]);

export const createFood = (food: import('./types').FoodUpsertPayload) =>
  post<import('./types').FoodItem>('/api/foods', food);

export const updateFood = (id: number, food: import('./types').FoodUpsertPayload) =>
  put<import('./types').FoodItem>(`/api/foods?id=${id}`, food);

export const deleteFood = (id: number) =>
  del<void>(`/api/foods?id=${id}`);

export const auditFoodsGI = (dryRun: boolean) =>
  post<import('./types').GIAuditResponse>('/api/foods/audit-gi', { dry_run: dryRun });

// Idempotent metadata backfill: fills missing physical_form / Nutri-Score /
// NOVA on existing rows with explicit provenance. Never overwrites 'off' or
// 'manual' values. Safe to run repeatedly (second run is a no-op).
export const backfillFoodScores = () =>
  post<import('./types').BackfillScoresResponse>('/api/foodlib/backfill-scores', {});

export const fetchScannerHealth = () =>
  request<import('./types').ScannerHealthResponse>('/api/scanner/health');

export const searchUSDAFoods = (
  query: string,
  dataType: import('./types').USDASearchDataType = 'all',
  limit = 15,
  signal?: AbortSignal
) => {
  const qs = new URLSearchParams({
    q: query.trim(),
    data_type: dataType,
    limit: String(limit),
  });
  return request<import('./types').USDASearchResponse>(`/api/scanner/usda/search?${qs.toString()}`, {
    signal,
  });
};

/**
 * Structured barcode-lookup failure carrying the OFF sanity-gate fields the
 * backend attaches to non-2xx bodies (e.g. 404 product_not_found with
 * vlm_fallback_required + sanity_issues).
 */
export class BarcodeLookupError extends Error {
  status: number;
  /** Machine-readable error code from the response body, when present. */
  code?: string;
  /** True when the backend recommends VLM label verification. */
  vlmFallbackRequired: boolean;
  /** Parsed sanity_issues array; empty when the body carried none. */
  sanityIssues: import('./types').OFFSanityIssue[];

  constructor(
    message: string,
    status: number,
    fields?: {
      code?: string;
      vlmFallbackRequired?: boolean;
      sanityIssues?: import('./types').OFFSanityIssue[];
    }
  ) {
    super(message);
    this.name = 'BarcodeLookupError';
    this.status = status;
    this.code = fields?.code;
    this.vlmFallbackRequired = fields?.vlmFallbackRequired ?? false;
    this.sanityIssues = fields?.sanityIssues ?? [];
  }
}

/** Narrowing helper so call sites can branch on the structured fields. */
export function isBarcodeLookupError(err: unknown): err is BarcodeLookupError {
  return err instanceof BarcodeLookupError;
}

// Barcode lookups use their own fetch wrapper (instead of the shared request
// helper) so non-2xx bodies can be parsed into the structured
// BarcodeLookupError above. Message precedence still mirrors request():
// message > error > raw body > "status statusText", so callers that only
// read .message see no behavior change.
export const lookupBarcode = async (
  code: string
): Promise<import('./types').ScannedFoodPreview> => {
  const res = await fetch(`${API_BASE}/api/scanner/barcode/${encodeURIComponent(code)}`);
  const text = await res.text();
  if (!res.ok) {
    let parsed: unknown = null;
    if (text) {
      try {
        parsed = JSON.parse(text);
      } catch {
        // Best-effort only: non-JSON bodies fall back to the status message.
      }
    }
    const body =
      parsed && typeof parsed === 'object'
        ? (parsed as {
            message?: unknown;
            error?: unknown;
            vlm_fallback_required?: unknown;
            sanity_issues?: unknown;
          })
        : {};
    let msg = `${res.status} ${res.statusText}`;
    if (typeof body.message === 'string' && body.message) {
      msg = body.message;
    } else if (typeof body.error === 'string' && body.error) {
      msg = body.error;
    } else if (text) {
      msg = text;
    }
    const rawIssues = body.sanity_issues;
    const sanityIssues: import('./types').OFFSanityIssue[] = Array.isArray(rawIssues)
      ? rawIssues.filter(
          (issue): issue is import('./types').OFFSanityIssue =>
            typeof issue === 'object' &&
            issue !== null &&
            typeof (issue as { code?: unknown }).code === 'string'
        )
      : [];
    throw new BarcodeLookupError(msg, res.status, {
      code: typeof body.error === 'string' ? body.error : undefined,
      vlmFallbackRequired: body.vlm_fallback_required === true,
      sanityIssues,
    });
  }
  if (!text.trim()) {
    throw new BarcodeLookupError(
      `Barcode lookup returned an empty response (${res.status}).`,
      res.status
    );
  }
  return JSON.parse(text) as import('./types').ScannedFoodPreview;
};

export const scanNutritionLabel = async (params: {
  labelBlob: Blob;
  ingredientsBlob?: Blob | null;
  barcode?: string;
}): Promise<import('./types').ScannedFoodPreview> => {
  const form = new FormData();
  form.append('label_image', params.labelBlob, 'label.jpg');
  if (params.ingredientsBlob) {
    form.append('ingredients_image', params.ingredientsBlob, 'ingredients.jpg');
  }
  if (params.barcode && params.barcode.trim()) {
    form.append('barcode', params.barcode.trim());
  }
  return request<import('./types').ScannedFoodPreview>('/api/scanner/label', {
    method: 'POST',
    body: form,
  });
};

export const scanIngredientsLabel = async (params: {
  ingredientsBlob: Blob;
  foodId?: number;
  name?: string;
  brand?: string;
  category?: string;
  carbs_g?: number;
  sugar_g?: number;
  fat_g?: number;
  saturated_fat_g?: number | null;
  protein_g?: number;
  fiber_g?: number;
  serving_weight_g?: number | null;
}): Promise<import('./types').IngredientsScanResponse> => {
  const form = new FormData();
  form.append('ingredients_image', params.ingredientsBlob, 'ingredients.jpg');
  if (params.foodId && params.foodId > 0) {
    form.append('food_id', String(params.foodId));
  }
  if (params.name && params.name.trim()) {
    form.append('name', params.name.trim());
  }
  if (params.brand && params.brand.trim()) {
    form.append('brand', params.brand.trim());
  }
  if (params.category && params.category.trim()) {
    form.append('category', params.category.trim());
  }
  if (params.carbs_g !== undefined && Number.isFinite(params.carbs_g)) {
    form.append('carbs_g', String(params.carbs_g));
  }
  if (params.sugar_g !== undefined && Number.isFinite(params.sugar_g)) {
    form.append('sugar_g', String(params.sugar_g));
  }
  if (params.fat_g !== undefined && Number.isFinite(params.fat_g)) {
    form.append('fat_g', String(params.fat_g));
  }
  if (params.saturated_fat_g !== undefined && params.saturated_fat_g !== null && Number.isFinite(params.saturated_fat_g)) {
    form.append('saturated_fat_g', String(params.saturated_fat_g));
  }
  if (params.protein_g !== undefined && Number.isFinite(params.protein_g)) {
    form.append('protein_g', String(params.protein_g));
  }
  if (params.fiber_g !== undefined && Number.isFinite(params.fiber_g)) {
    form.append('fiber_g', String(params.fiber_g));
  }
  if (params.serving_weight_g !== undefined && params.serving_weight_g !== null && Number.isFinite(params.serving_weight_g) && params.serving_weight_g > 0) {
    form.append('serving_weight_g', String(params.serving_weight_g));
  }
  return request<import('./types').IngredientsScanResponse>('/api/scanner/ingredients', {
    method: 'POST',
    body: form,
  });
};

// ── Meals, Boluses & Fingersticks CRUD ──────────────────
export const fetchMeals = () =>
  request<import('./types').HistoricalMealEvent[]>('/api/meals').catch(() => []);

export const saveMeal = (meal: unknown) =>
  put<import('./types').EventMutationResponse>('/api/meals', meal);

export const deleteMeal = (id: number) =>
  del<import('./types').EventMutationResponse>('/api/meals', { id });

export const updateMeal = (
  id: number,
  payload: {
    timestamp?: string;
    name?: string;
    carbs_g?: number;
    fat_g?: number;
    protein_g?: number;
    sugar_g?: number;
    fiber_g?: number;
    glycemic_index?: number;
    caffeine_mg?: number;
    alcohol_grams?: number;
    source_confidence?: import('./types').MealSourceConfidence;
  }
) => put<import('./types').EventMutationResponse>(`/api/meals/${id}`, payload);

export const patchMeal = (
  id: number,
  payload: Partial<{
    timestamp: string;
    name: string;
    carbs_g: number;
    fat_g: number;
    protein_g: number;
    sugar_g: number;
    fiber_g: number;
    glycemic_index: number;
    caffeine_mg: number;
    alcohol_grams: number;
    source_confidence: import('./types').MealSourceConfidence;
  }>
) => patch<import('./types').EventMutationResponse>(`/api/meals/${id}`, payload);

export const deleteMealById = (id: number) =>
  del<import('./types').EventMutationResponse>(`/api/meals/${id}`);

export const fetchBoluses = (hours = 168) =>
  request<import('./types').HistoricalInsulinEvent[]>(`/api/boluses?hours=${hours}`).catch(() => []);

export const createBolus = (payload: {
  timestamp?: string;
  units: number;
  type?: string;
  duration_min?: number;
}) => post<import('./types').EventMutationResponse>('/api/boluses', payload);

export const updateBolus = (
  id: number,
  payload: { timestamp?: string; units?: number; type?: string; duration_min?: number }
) => put<import('./types').EventMutationResponse>(`/api/boluses/${id}`, payload);

export const deleteBolus = (id: number) =>
  del<import('./types').EventMutationResponse>(`/api/boluses/${id}`);

export const fetchFingersticks = (hours = 168) =>
  request<import('./types').HistoricalBGReading[]>(`/api/fingersticks?hours=${hours}`).catch(() => []);

export const updateFingerstick = (
  id: number,
  payload: { timestamp?: string; value_mgdl?: number; source?: string; trend?: string; censored_high?: boolean }
) => put<import('./types').EventMutationResponse>(`/api/fingersticks/${id}`, payload);

export const deleteFingerstick = (id: number) =>
  del<import('./types').EventMutationResponse>(`/api/fingersticks/${id}`);

export const updateSiteChange = (
  id: number,
  payload: {
    timestamp?: string;
    location?: string;
    notes?: string;
    previous_site_failed?: boolean;
    failure_lookback_hours?: number;
  }
) => put<import('./types').EventMutationResponse>(`/api/site_changes/${id}`, payload);

export const deleteSiteChange = (id: number) =>
  del<import('./types').EventMutationResponse>(`/api/site_changes/${id}`);

export const updateSensorChange = (
  id: number,
  payload: { timestamp?: string; location?: string; notes?: string }
) => put<import('./types').EventMutationResponse>(`/api/sensor_changes/${id}`, payload);

export const deleteSensorChange = (id: number) =>
  del<import('./types').EventMutationResponse>(`/api/sensor_changes/${id}`);

// ── Logging ─────────────────────────────────────────────
/** Generic {status} mutation envelope returned by logging endpoints. */
export interface StatusResponse {
  status: string;
}

export const logMeal = (data: unknown) =>
  post<StatusResponse>('/api/log/meal', data);

export const estimateMeal = (payload: import('./types').MealEstimateRequest) =>
  post<import('./types').MealEstimateResponse>('/api/meals/estimate', payload);

export const logInsulin = (data: unknown) =>
  post<StatusResponse>('/api/log/insulin', data);

// ── Leaderboard ─────────────────────────────────────────
/** One ranked model row from GET /api/leaderboard. */
export interface LeaderboardScore {
  name: string;
  blended_score: number;
  correlation: number;
  rmse: number;
  clarke_zone_a?: number;
  cgega_benign?: number;
  predictions?: number[];
}

/** GET /api/leaderboard envelope. */
export interface LeaderboardApiResponse {
  scores?: LeaderboardScore[];
  actualBGs?: (number | null)[];
}

export const fetchLeaderboard = (hours: number) =>
  request<LeaderboardApiResponse>(`/api/leaderboard?hours=${hours}`);

// ── Trends & Food Insights ──────────────────────────────
/** One 5-minute time-of-day aggregation bucket on the AGP overlay. */
export interface TrendBucket {
  minute: number;
  label: string;
  p10: number;
  p25: number;
  p50: number;
  p75: number;
  p90: number;
  count: number;
}

export interface TrendDayTracePoint {
  minute: number;
  bg: number;
}

export interface TrendDayTrace {
  date: string;
  points: TrendDayTracePoint[];
}

export interface TrendEventSummary {
  block: string;
  start_hour: number;
  end_hour: number;
  avg_carbs: number;
  avg_insulin: number;
  total_carbs: number;
  total_insulin: number;
  meal_count: number;
  insulin_count: number;
  day_count: number;
  tir: number;
  tbr: number;
  tar: number;
}

/** GET /api/trends overlay payload. */
export interface TrendOverlayData {
  days: number;
  bands: TrendBucket[];
  day_traces: TrendDayTrace[];
  prediction_bands: TrendBucket[];
  event_summary: TrendEventSummary[];
}

export const fetchTrends = (days: number = 7, signal?: AbortSignal) =>
  request<TrendOverlayData>(`/api/trends?days=${days}`, { signal });

export const fetchFoodCorrelations = (days: number = 90, signal?: AbortSignal) =>
  request<import('./types').FoodCorrelationsResponse>(`/api/insights/food-correlations?days=${days}`, { signal });

// ── Physiology ──────────────────────────────────────────
/** One flagged parameter row in the physiology coherence report. */
export interface PhysiologyParameterFlag {
  name: string;
  value: number;
  clinicalNorm: number;
  divergence: number;
  severity: string;
  note: string;
}

export interface PhysiologyCoherence {
  score: number;
  rating: string;
  flags: PhysiologyParameterFlag[] | null;
  totalDivergence: number;
}

/** GET /api/physiology response. Calibration-discovery fields are additive. */
export interface PhysiologyResponse {
  insulin_sensitivity_multiplier: number;
  gastric_emptying_multiplier: number;
  egp_multiplier: number;
  insulin_action_speed_multiplier: number;
  carb_bioavailability_multiplier: number;
  coherence?: PhysiologyCoherence;
  is_calibrated?: boolean;
  discovered_cf?: number;
  discovered_icr?: number;
  peak_action_min?: number;
  ktr_multiplier?: number;
  km0_multiplier?: number;
  a_dawn?: number;
  a_fotf?: number;
}

/** POST /api/physiology/calibrate response. */
export interface PhysiologyCalibrationResponse {
  promoted: boolean;
  window_label: string;
  champion_rmse?: number;
  challenger_rmse?: number;
  rejection_reason?: string;
  status?: string;
  ratios?: { discovered_cf?: number; discovered_icr?: number };
}

export const fetchPhysiology = () =>
  request<PhysiologyResponse>('/api/physiology');

export const triggerPhysiologyCalibration = (forcePromote = false) =>
  post<PhysiologyCalibrationResponse>('/api/physiology/calibrate', forcePromote ? { force_promote: true } : {});

export const resetPhysiologyToBaseline = () =>
  post<PhysiologyResponse>('/api/physiology/reset', {});

// ── Logbook ─────────────────────────────────────────────
/** One actual logged bolus matched to a Decision Logbook entry. */
export interface LogbookBolusEvent {
  id: number;
  timestamp: string;
  offset_min: number;
  units: number;
  type: string;
  duration_min: number;
  decision_id?: number | null;
  is_future: boolean;
}

/** Post-mortem accuracy metrics for BG readings inside the decision window. */
export interface LogbookAccuracy {
  count: number;
  fingerstick_count: number;
  cgm_count: number;
  mae: number;
  bias: number;
}

/** One saved optimizer-run logbook entry from GET /api/logbook. */
export interface LogbookEntry {
  id: number;
  created_at: string;
  model_name: string;
  lstm_enabled?: boolean;
  starting_bg: number;
  recommended_immediate: number;
  recommended_delayed: number;
  recommended_delay_min: number;
  recommended_prebolus_min?: number;
  recommended_extended?: number;
  recommended_extended_duration_min?: number;
  recommended_extended_start_min?: number;
  recommended_followup?: number;
  recommended_followup_min?: number;
  delivery_mode?: string;
  actual_dose?: number | null;
  meal_carbs_g: number;
  meal_fat_g: number;
  meal_protein_g: number;
  p_is: number;
  p_ia: number;
  p_abg: number;
  user_notes?: string | null;
  outcome_notes?: string | null;
  user_action?: string | null;
  predicted_trajectory?: number[];
  matched_boluses?: LogbookBolusEvent[];
  auto_actual_dose?: number | null;
  auto_user_action?: string;
  accuracy?: LogbookAccuracy | null;
}

export const fetchLogbook = () =>
  request<LogbookEntry[]>('/api/logbook').catch(() => []);

export const saveLogbookEntry = (entry: unknown) =>
  post<StatusResponse>('/api/logbook', entry);

export const updateLogbookEntry = (entry: unknown) =>
  put<StatusResponse>('/api/logbook', entry);

// ── Medications ─────────────────────────────────────────
export interface MedicationLogEntry {
  id: number;
  timestamp: string;
  medication: string;
  dose_mg: number;
  notes?: string | null;
}

export const logMedication = (data: { medication: string; dose_mg: number; notes?: string }) =>
  post<StatusResponse>('/api/log/medication', data);

export const fetchMedications = (hours: number = 48) =>
  request<MedicationLogEntry[]>(`/api/medications?hours=${hours}`).catch(() => []);

// ── Case Studies ────────────────────────────────────────
export interface CaseStudyMealEvent {
  stepIndex: number;
  carbsG: number;
}

export interface CaseStudyBolusEvent {
  stepIndex: number;
  units: number;
}

export type CaseStudyDataQuality =
  | 'verified'
  | 'no_op5_telemetry'
  | 'ai_estimate'
  | 'ethanol'
  | 'incomplete_log'
  | 'data_anomaly';

export type CaseStudyQualityOverride = '' | 'incomplete_log' | 'data_anomaly';

export interface CaseStudyFluxSample {
  stepIndex: number;
  ra: number;
  disposal: number;
  net_egp: number;
}

// chartOrigin / heartRate are additive, optional heart-rate contract fields:
// older backend responses without them must not fail or render 0 bpm.
// fluxes / fluxUnits are additive, optional modeled ODE flux contract fields
// (normalized to mg/dL/min by default).
export interface CaseStudyWindow extends CaseStudyHeartRateFields {
  fluxes?: CaseStudyFluxSample[];
  fluxUnits?: string;
  windowIndex: number;
  label: string;
  contextBGs: number[];
  actualBGs: number[];
  predictions: number[];
  rmse: number;
  clarkeZoneA: number;
  cgegaAccurate: number;
  cgegaBenign: number;
  cgegaHypoAcc: number;
  cgegaEuAcc: number;
  cgegaHyperAcc: number;
  hasMeal: boolean;
  hasCorrection: boolean;
  mealEvents: CaseStudyMealEvent[];
  bolusEvents: CaseStudyBolusEvent[];
  contextMealEvents: CaseStudyMealEvent[];
  contextBolusEvents: CaseStudyBolusEvent[];
  eventTimestamp: string;
  eventType: string;
  starred: boolean;
  notes: string;
  caseStudyId: number;
  warmupHours?: number;
  tailHours?: number;
  dynamicBounds?: boolean;
  priorContamination?: boolean;
  priorEventDetail?: string;
  truncatedByExclusion?: boolean;
  truncatedByObs?: boolean;
  excluded?: boolean;
  exclusionReason?: string;
  incoherent?: boolean;
  incoherentReason?: string;
  clipped_pct?: number;
  clipped_start?: boolean;
  data_quality?: CaseStudyDataQuality;
  data_quality_reason?: string;
  data_quality_override?: CaseStudyQualityOverride;
  op5_coverage_pct?: number;
  appliedIsm?: number;
}

/** GET /api/casestudies envelope. */
export interface CaseStudiesResponse {
  modelName: string;
  causalIsm?: boolean;
  windows: CaseStudyWindow[];
}

export const fetchCaseStudies = (
  autoBasal: boolean = false,
  windowMode: 'dynamic' | 'fixed' = 'dynamic',
  signal?: AbortSignal,
  causalIsm: boolean = false,
) =>
  request<CaseStudiesResponse>(
    `/api/casestudies?auto_basal=${autoBasal ? 'true' : 'false'}&window_mode=${windowMode}&causal_ism=${causalIsm ? 'true' : 'false'}`,
    { signal },
  );

export const saveCaseStudy = (data: {
  event_timestamp: string;
  event_type: string;
  label: string;
  carbs_g?: number;
  insulin_u?: number;
  starting_bg?: number;
}) => post<StatusResponse>('/api/casestudies', data);

export const deleteCaseStudy = (id: number) =>
  del<StatusResponse>('/api/casestudies', { id });

export const autoDetectCaseStudies = (hours: number = 168) =>
  post<import('./types').AutoDetectCaseStudiesResponse>(`/api/casestudies/autodetect?hours=${hours}`, {});

export const fetchSyncStatus = (signal?: AbortSignal) =>
  request<import('./types').SyncStatusResponse>('/api/sync/status', { signal });

export const toggleCaseStudyStar = (id: number) =>
  put<StatusResponse>('/api/casestudies/star', { id });

export const updateCaseStudyNotes = (id: number, notes: string) =>
  put<StatusResponse>('/api/casestudies/notes', { id, notes });

export const updateCaseStudyQuality = (id: number, data_quality_override: CaseStudyQualityOverride) =>
  put<StatusResponse>('/api/casestudies/quality', { id, data_quality_override });

// ── Endocrinologist Report ──────────────────────────────
export const fetchEndoReport = (params?: { days?: number; start?: string; end?: string }) => {
  const qs = new URLSearchParams();
  if (params?.days) qs.set('days', String(params.days));
  if (params?.start) qs.set('start', params.start);
  if (params?.end) qs.set('end', params.end);
  qs.set('tz_offset', String(new Date().getTimezoneOffset()));
  return request<import('./types').EndoReportResponse>(`/api/report/endo?${qs.toString()}`);
};

// ── Sleep & Daily Context Telemetry (observational) ──────
// Additive observational contracts. Sleep/context data is display-only: it is
// never a model input, never affects forecasts/doses/scoring, and never
// triggers EnKF replay. Nullable fields stay null — unknown is not zero.
// Read failures propagate (callers render an explicit unavailable state) and
// aborts rethrow so background-tab cleanup stays silent.

/** One stored sleep session row. Stage totals and nap flag are nullable. */
export interface SleepSession {
  id: number;
  source: string;
  external_id: string | null;
  start_utc: string;
  end_utc: string;
  duration_min: number;
  deep_min: number | null;
  light_min: number | null;
  rem_min: number | null;
  awake_min: number | null;
  is_nap: boolean | null;
  created_at: string;
  updated_at: string;
}

/** GET /api/sleep/sessions range envelope. */
export interface SleepSessionsResponse {
  start_utc: string;
  end_utc: string;
  sessions: SleepSession[];
}

/** GET /api/sleep/summary trailing-24h union summary. */
export interface SleepSummary {
  start_utc: string;
  end_utc: string;
  data_available: boolean;
  /** Union of clipped session intervals in minutes; null when no data. */
  total_duration_min: number | null;
  /** Legacy/alias field some deployments emit for the same union. */
  total_min?: number | null;
  duration_basis?: string;
  session_count: number;
  nap_count: number;
  unclassified_count: number;
  latest_end_utc: string | null;
  overlap_deduplicated: boolean;
  /** Some deployments inline the overlapping sessions on the summary. */
  sessions?: SleepSession[];
}

/** Allowed context-tag kinds (backend CHECK constraint). */
export type ContextTagKind = 'illness' | 'high_stress' | 'poor_sleep' | 'travel' | 'alcohol' | 'custom';

/** One stored context/confounder annotation. Ongoing tags have end_utc null. */
export interface ContextTag {
  id: number;
  tag: ContextTagKind;
  severity: number | null;
  start_utc: string;
  end_utc: string | null;
  notes: string | null;
  created_at: string;
  updated_at: string;
}

/** GET /api/context_tags range envelope. */
export interface ContextTagsResponse {
  start_utc: string;
  end_utc: string;
  context_tags: ContextTag[];
}

/** POST /api/context_tags body. Omitted severity means unknown (not mild). */
export interface ContextTagCreatePayload {
  tag: ContextTagKind;
  severity?: number | null;
  start_utc: string;
  end_utc?: string | null;
  notes?: string | null;
}

/** PATCH /api/context_tags/{id} body — omitted fields are unchanged. */
export interface ContextTagPatchPayload {
  tag?: ContextTagKind;
  severity?: number | null;
  start_utc?: string;
  end_utc?: string | null;
  notes?: string | null;
}

/** POST/PATCH mutation envelope with the full canonical row. */
export interface ContextTagMutationResponse {
  status: string;
  id: number;
  context_tag: ContextTag;
}

export const fetchSleepSessions = (start: string, end: string, signal?: AbortSignal) =>
  request<SleepSessionsResponse>(
    `/api/sleep/sessions?start=${encodeURIComponent(start)}&end=${encodeURIComponent(end)}`,
    { signal }
  );

export const fetchSleepSummary = (at?: string, signal?: AbortSignal) =>
  request<SleepSummary>(
    at ? `/api/sleep/summary?at=${encodeURIComponent(at)}` : '/api/sleep/summary',
    { signal }
  );

export const fetchContextTags = (start: string, end: string, signal?: AbortSignal) =>
  request<ContextTagsResponse>(
    `/api/context_tags?start=${encodeURIComponent(start)}&end=${encodeURIComponent(end)}`,
    { signal }
  );

export const fetchContextTag = (id: number, signal?: AbortSignal) =>
  request<ContextTag>(`/api/context_tags/${id}`, { signal });

export const createContextTag = (payload: ContextTagCreatePayload) =>
  post<ContextTagMutationResponse>('/api/context_tags', payload);

export const patchContextTag = (id: number, payload: ContextTagPatchPayload) =>
  patch<ContextTagMutationResponse>(`/api/context_tags/${id}`, payload);

export const deleteContextTag = (id: number) =>
  del<{ status: string; id: number }>(`/api/context_tags/${id}`);

// ── Clinical Settings ───────────────────────────────────
export const fetchClinicalSettings = (signal?: AbortSignal) =>
  request<import('./types').ClinicalSettings>('/api/settings', { signal });

export const saveClinicalSettingsApi = (settings: import('./types').ClinicalSettings) =>
  put<import('./types').ClinicalSettings>('/api/settings', settings);

// ── Anthropometrics & Body Composition (optional) ───────
export interface AnthropometricsResponse {
  anthropometrics?: {
    height_cm?: number | null;
    sex?: string;
    default_body_fat_pct?: number | null;
    updated_at_utc?: string;
  };
  effective?: {
    effective_weight_kg?: number;
    weight_source?: string;
    weight_samples_14d?: number;
    body_fat_pct?: number;
    ffm_kg?: number;
    ffm_frac?: number;
    ffm_source?: string;
    vg_prior_raw?: number;
    vg_prior_mult?: number;
  };
}

/**
 * Fetch anthropometric & smoothed body-composition priors (GET /api/anthropometrics).
 * Returns null on transport/server failure so readiness UIs degrade gracefully.
 * Abort errors still propagate.
 */
export async function fetchAnthropometrics(
  signal?: AbortSignal,
): Promise<AnthropometricsResponse | null> {
  try {
    return await request<AnthropometricsResponse>('/api/anthropometrics', { signal });
  } catch (err: unknown) {
    if (isAbortError(err)) throw err;
    return null;
  }
}

// ── Research: EnKF Residuals, Counterfactual & ML Status ──
export const fetchEnKFResiduals = (days = 14, signal?: AbortSignal) => {
  const qs = new URLSearchParams();
  qs.set('days', String(days));
  qs.set('tz_offset', String(new Date().getTimezoneOffset()));
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (tz) {
      qs.set('tz', tz);
    }
  } catch {
    // Ignore environments without Intl timeZone support; tz_offset still applies.
  }
  return request<import('./types').EnKFResidualBreakdownResponse>(
    `/api/research/enkf-residuals?${qs.toString()}`,
    { signal }
  );
};

export const fetchCounterfactualScorecard = (days = 14, includeDeviated = false, signal?: AbortSignal) => {
  const qs = includeDeviated ? `days=${days}&include_deviated=true` : `days=${days}`;
  return request<import('./types').CounterfactualScorecardResponse>(`/api/research/counterfactual?${qs}`, { signal });
};

export const fetchMLStatus = (signal?: AbortSignal) =>
  request<import('./types').MLStatusResponse>('/api/research/ml-status', { signal });

// ── Ablation ────────────────────────────────────────────
export const fetchAblationResults = (signal?: AbortSignal) =>
  request<import('./types').AblationResult[]>('/api/ablation/results', { signal });

export const fetchAblationProgress = (signal?: AbortSignal) =>
  request<import('./types').AblationProgress>('/api/ablation/progress', { signal });

export const startAblationRun = (fresh = false) =>
  post<StatusResponse>(fresh ? '/api/ablation/run?fresh=true' : '/api/ablation/run', {});
