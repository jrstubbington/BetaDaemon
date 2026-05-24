const API_BASE = 'http://localhost:8080';

async function request<T>(path: string, options?: RequestInit): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, options);
  if (!res.ok) throw new Error(`API error: ${res.status} ${res.statusText}`);
  return res.json();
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

function del<T>(path: string, body?: unknown): Promise<T> {
  return request<T>(path, {
    method: 'DELETE',
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
}

// ── History ─────────────────────────────────────────────
export const fetchHistory = (hours = 24) =>
  request<any>(`/api/history?hours=${hours}`);

export const fetchForecastBand = async () => {
  try {
    const data = await request<any>('/api/predictions/past');
    return data.forecast_band || [];
  } catch {
    return [];
  }
};

export const fetchLatestPrediction = async () => {
  try {
    const data = await request<{ start_time: string; curve: number[] }>('/api/predictions/latest');
    return data;
  } catch {
    return null;
  }
};

// ── CGM ─────────────────────────────────────────────────
export const fetchCGM = (start: string, duration: number) =>
  request<any[]>(`/api/cgm?start=${encodeURIComponent(start)}&duration=${duration}`);

// ── Dashboard ───────────────────────────────────────────
export const fetchCurrentBG = () =>
  request<{ value: number; timestamp: string; trend?: string }>('/api/cgm/current').catch(() => null);

// ── Optimize ────────────────────────────────────────────
export const runOptimizer = (data: unknown) =>
  post<any>('/api/optimize', data);

// ── Foods ───────────────────────────────────────────────
export const fetchFoods = () =>
  request<any[]>('/api/foods').catch(() => []);

export const createFood = (food: unknown) =>
  post<any>('/api/foods', food);

export const updateFood = (id: number, food: unknown) =>
  put<any>(`/api/foods?id=${id}`, food);

export const deleteFood = (id: number) =>
  del<any>(`/api/foods?id=${id}`);

// ── Meals ───────────────────────────────────────────────
export const fetchMeals = () =>
  request<any[]>('/api/meals').catch(() => []);

export const saveMeal = (meal: unknown) =>
  put<any>('/api/meals', meal);

export const deleteMeal = (id: number) =>
  del<any>('/api/meals', { id });

// ── Logging ─────────────────────────────────────────────
export const logMeal = (data: unknown) =>
  post<any>('/api/log/meal', data);

export const logInsulin = (data: unknown) =>
  post<any>('/api/log/insulin', data);

// ── Leaderboard ─────────────────────────────────────────
export const fetchLeaderboard = (hours: number) =>
  request<any>(`/api/leaderboard?hours=${hours}`);

// ── Trends ──────────────────────────────────────────────
export const fetchTrends = (days: number = 7) =>
  request<any>(`/api/trends?days=${days}`);

// ── Physiology ──────────────────────────────────────────
export const fetchPhysiology = () =>
  request<any>('/api/physiology');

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
export const fetchCaseStudies = () =>
  request<any>('/api/casestudies');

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
  post<any>(`/api/casestudies/autodetect?hours=${hours}`, {});

export const toggleCaseStudyStar = (id: number) =>
  put<any>('/api/casestudies/star', { id });

export const updateCaseStudyNotes = (id: number, notes: string) =>
  put<any>('/api/casestudies/notes', { id, notes });
