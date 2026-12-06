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

// ── History ─────────────────────────────────────────────
export const fetchHistory = (hours = 24, signal?: AbortSignal) =>
  request<any>(`/api/history?hours=${hours}`, { signal });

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
    const data = await request<any>('/api/predictions/past', { signal });
    return data.forecast_band || [];
  } catch (err: any) {
    if (err?.name === 'AbortError') throw err;
    return [];
  }
};

export const fetchLatestPrediction = async (signal?: AbortSignal) => {
  try {
    const data = await request<{ start_time: string; curve: number[] }>('/api/predictions/latest', { signal });
    return data;
  } catch (err: any) {
    if (err?.name === 'AbortError') throw err;
    return null;
  }
};

// ── CGM ─────────────────────────────────────────────────
export const fetchCGM = (start: string, duration: number, signal?: AbortSignal) =>
  request<any[]>(`/api/cgm?start=${encodeURIComponent(start)}&duration=${duration}`, { signal });

// ── Dashboard & Fingerstick ─────────────────────────────
export const fetchCurrentBG = (signal?: AbortSignal) =>
  request<{ value: number; timestamp: string; trend?: string }>('/api/cgm/current', { signal }).catch(() => null);

export const fetchCurrentState = (signal?: AbortSignal) =>
  request<import('./types').CurrentStateResponse>('/api/state/current', { signal }).catch((err: any) => {
    if (err?.name === 'AbortError') throw err;
    return null;
  });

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

// ── Exclusion Windows ───────────────────────────────────
export const fetchExclusions = (hours?: number, signal?: AbortSignal) =>
  request<import('./types').ExclusionWindow[]>(
    hours != null ? `/api/exclusions?hours=${hours}` : '/api/exclusions',
    { signal }
  ).catch((err: any) => {
    if (err?.name === 'AbortError') throw err;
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

export const lookupBarcode = (code: string) =>
  request<import('./types').ScannedFoodPreview>(`/api/scanner/barcode/${encodeURIComponent(code)}`);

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

// ── Meals, Boluses & Fingersticks CRUD ──────────────────
export const fetchMeals = () =>
  request<any[]>('/api/meals').catch(() => []);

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
  }>
) => patch<import('./types').EventMutationResponse>(`/api/meals/${id}`, payload);

export const deleteMealById = (id: number) =>
  del<import('./types').EventMutationResponse>(`/api/meals/${id}`);

export const fetchBoluses = (hours = 168) =>
  request<any[]>(`/api/boluses?hours=${hours}`).catch(() => []);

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
  request<any[]>(`/api/fingersticks?hours=${hours}`).catch(() => []);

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
export const logMeal = (data: unknown) =>
  post<any>('/api/log/meal', data);

export const logInsulin = (data: unknown) =>
  post<any>('/api/log/insulin', data);

// ── Leaderboard ─────────────────────────────────────────
export const fetchLeaderboard = (hours: number) =>
  request<any>(`/api/leaderboard?hours=${hours}`);

// ── Trends & Food Insights ──────────────────────────────
export const fetchTrends = (days: number = 7, signal?: AbortSignal) =>
  request<any>(`/api/trends?days=${days}`, { signal });

export const fetchFoodCorrelations = (days: number = 90, signal?: AbortSignal) =>
  request<import('./types').FoodCorrelationsResponse>(`/api/insights/food-correlations?days=${days}`, { signal });

// ── Physiology ──────────────────────────────────────────
export const fetchPhysiology = () =>
  request<any>('/api/physiology');

export const triggerPhysiologyCalibration = () =>
  post<any>('/api/physiology/calibrate', {});

// ── Logbook ─────────────────────────────────────────────
export const fetchLogbook = () =>
  request<any[]>('/api/logbook').catch(() => []);

export const saveLogbookEntry = (entry: unknown) =>
  post<any>('/api/logbook', entry);

export const updateLogbookEntry = (entry: unknown) =>
  put<any>('/api/logbook', entry);

// ── Medications ─────────────────────────────────────────
export const logMedication = (data: { medication: string; dose_mg: number; notes?: string }) =>
  post<any>('/api/log/medication', data);

export const fetchMedications = (hours: number = 48) =>
  request<any[]>(`/api/medications?hours=${hours}`).catch(() => []);

// ── Case Studies ────────────────────────────────────────
export const fetchCaseStudies = (autoBasal: boolean = false, windowMode: 'dynamic' | 'fixed' = 'dynamic', signal?: AbortSignal) =>
  request<any>(`/api/casestudies?auto_basal=${autoBasal ? 'true' : 'false'}&window_mode=${windowMode}`, { signal });

export const saveCaseStudy = (data: {
  event_timestamp: string;
  event_type: string;
  label: string;
  carbs_g?: number;
  insulin_u?: number;
  starting_bg?: number;
}) => post<any>('/api/casestudies', data);

export const deleteCaseStudy = (id: number) =>
  del<any>('/api/casestudies', { id });

export const autoDetectCaseStudies = (hours: number = 168) =>
  post<import('./types').AutoDetectCaseStudiesResponse>(`/api/casestudies/autodetect?hours=${hours}`, {});

export const fetchSyncStatus = (signal?: AbortSignal) =>
  request<import('./types').SyncStatusResponse>('/api/sync/status', { signal });

export const toggleCaseStudyStar = (id: number) =>
  put<any>('/api/casestudies/star', { id });

export const updateCaseStudyNotes = (id: number, notes: string) =>
  put<any>('/api/casestudies/notes', { id, notes });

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
