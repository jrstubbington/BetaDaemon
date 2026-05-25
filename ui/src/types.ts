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
}

export interface MealComponent {
  foodId: number;
  servings: number;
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

export interface HistoricalData {
  start_time: string;
  bg_readings: { timestamp: string; value: number }[];
  meals: { id?: number; name?: string; timestamp: string; carbs_g: number; fat_g: number; protein_g: number; sugar_g?: number; fiber_g?: number }[];
  insulin: { timestamp: string; units: number; type: string }[];
  activity?: { timestamp: string; steps: number }[];
  forecast_band?: { min: number; max: number; mean: number }[];
}

export interface ResultsData {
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
    fiber_g: number;
    active_insulin: number;
    time_sin: number;
    time_cos: number;
  }[];
  states: TrajectoryState[];
  is_coherent?: boolean;
  coherence_reason?: string;
  confidence_metrics?: {
    min_total_dose: number;
    max_total_dose: number;
    min_immediate_dose: number;
    max_immediate_dose: number;
    min_delayed_dose: number;
    max_delayed_dose: number;
  };
}

export type TabId = 'dashboard' | 'optimize' | 'log' | 'history' | 'trends' | 'leaderboard' | 'physiology' | 'logbook';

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
