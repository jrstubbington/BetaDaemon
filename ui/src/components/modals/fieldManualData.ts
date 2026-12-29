export type FieldManualChapterId = 'sandbox' | 'engine' | 'forecast' | 'logging';

export interface FieldManualChapterMeta {
  id: FieldManualChapterId;
  shortLabel: string;
  title: string;
  subtitle: string;
}

export const FIELD_MANUAL_CHAPTERS: readonly FieldManualChapterMeta[] = [
  {
    id: 'sandbox',
    shortLabel: 'Try a Meal',
    title: 'Try a Sample Meal',
    subtitle: 'Interactive Sandbox',
  },
  {
    id: 'engine',
    shortLabel: 'Engine Map',
    title: 'How the Engine Thinks',
    subtitle: 'Organ & Filter Map',
  },
  {
    id: 'forecast',
    shortLabel: 'Forecasts',
    title: 'Reading Your Forecast & Guardrails',
    subtitle: 'Curves & Schedules',
  },
  {
    id: 'logging',
    shortLabel: 'Logging Guide',
    title: 'Field Logging Guide',
    subtitle: 'What Moves the Needle',
  },
] as const;

export type SandboxMealId = 'pizza' | 'cereal' | 'steak';
export type SandboxMode = 'standard' | 'betadaemon';

export interface SandboxPoint {
  tMin: number;
  p50: number;
  p10: number;
  p90: number;
  ra: number; // Normalized nutrient appearance (0..100 scale for clear Ra vs X overlay)
  xAction: number; // Normalized active insulin action (0..100 scale)
}

export interface SandboxBolusBar {
  tMin: number;
  durationMin: number;
  units: number;
  label: string;
}

export interface SandboxModeScenario {
  modeLabel: string;
  scheduleSummary: string;
  peakBg: number;
  nadirBg: number;
  minP10: number;
  timeInRangePct: number;
  takeaway: string;
  fluxNote: string;
  bolusBars: SandboxBolusBar[];
  points: SandboxPoint[];
}

export interface SandboxMealPreset {
  id: SandboxMealId;
  name: string;
  shortName: string;
  macrosLabel: string;
  description: string;
  modes: Record<SandboxMode, SandboxModeScenario>;
}

const TIME_POINTS = [
  -30, -15, 0, 15, 30, 45, 60, 75, 90, 105, 120, 135, 150, 165, 180,
  195, 210, 225, 240, 255, 270, 285, 300, 315, 330, 345, 360,
] as const;

function buildSeries(
  p50Arr: readonly number[],
  spreadArr: readonly number[],
  raArr: readonly number[],
  xArr: readonly number[],
): SandboxPoint[] {
  return TIME_POINTS.map((tMin, i) => {
    const p50 = p50Arr[i];
    const spread = spreadArr[i];
    const p10 = Math.max(40, Math.round(p50 - spread * 0.92));
    const p90 = Math.min(310, Math.round(p50 + spread));
    return {
      tMin,
      p50,
      p10,
      p90,
      ra: raArr[i],
      xAction: xArr[i],
    };
  });
}

// Shared realistic spread growth (tight at t<=0, widening over horizon)
const SPREAD_STD = [
  6, 6, 8, 10, 12, 14, 15, 16, 17, 19, 21, 22, 24, 25, 26,
  27, 28, 28, 29, 29, 30, 30, 30, 30, 30, 30, 30,
] as const;

const SPREAD_OPT = [
  6, 6, 7, 9, 11, 13, 14, 15, 16, 17, 18, 19, 20, 20, 21,
  21, 22, 22, 22, 22, 22, 22, 22, 22, 22, 22, 22,
] as const;

// 1. High-Fat Pizza (85g C / 32g F / 34g P)
const PIZZA_RA = [
  0, 0, 2, 10, 18, 24, 26, 28, 32, 42, 56, 68, 76, 78, 72,
  62, 50, 40, 32, 25, 20, 16, 13, 10, 8, 6, 5,
] as const;
const PIZZA_X_STD = [
  6, 6, 8, 26, 54, 78, 88, 84, 74, 62, 50, 40, 30, 23, 17,
  13, 10, 8, 6, 5, 4, 4, 3, 3, 3, 3, 3,
] as const;
const PIZZA_X_OPT = [
  6, 6, 7, 14, 24, 34, 42, 48, 54, 60, 66, 69, 68, 64, 58,
  50, 42, 34, 27, 21, 17, 14, 11, 9, 8, 7, 6,
] as const;

const PIZZA_P50_STD = [
  112, 112, 112, 108, 96, 78, 64, 58, 62, 76, 98, 126, 156, 182, 202,
  214, 218, 216, 208, 198, 188, 178, 170, 162, 156, 150, 146,
] as const;
const PIZZA_P50_OPT = [
  112, 112, 112, 113, 114, 112, 108, 102, 98, 102, 112, 124, 136, 144, 148,
  146, 140, 134, 128, 124, 120, 118, 116, 115, 114, 113, 112,
] as const;

// 2. Sugary Cereal / Smoothie (84g C / 50g Sugar / 5g F)
const CEREAL_RA = [
  0, 0, 8, 38, 78, 96, 92, 76, 56, 40, 28, 19, 13, 9, 6,
  4, 3, 2, 1, 1, 0, 0, 0, 0, 0, 0, 0,
] as const;
const CEREAL_X_STD = [
  6, 6, 8, 24, 50, 74, 86, 82, 72, 60, 48, 38, 29, 22, 16,
  12, 9, 7, 5, 4, 4, 3, 3, 3, 3, 3, 3,
] as const;
const CEREAL_X_OPT = [
  6, 18, 42, 68, 86, 92, 86, 74, 60, 46, 35, 26, 19, 14, 11,
  9, 7, 6, 5, 4, 4, 3, 3, 3, 3, 3, 3,
] as const;

const CEREAL_P50_STD = [
  110, 110, 112, 136, 178, 218, 244, 240, 220, 192, 162, 138, 120, 108, 102,
  100, 100, 102, 104, 106, 108, 109, 110, 110, 110, 110, 110,
] as const;
const CEREAL_P50_OPT = [
  110, 110, 106, 112, 130, 148, 156, 152, 142, 132, 124, 118, 115, 113, 112,
  112, 111, 111, 110, 110, 110, 110, 110, 110, 110, 110, 110,
] as const;

// 3. Steak & Potatoes (35g C / 38g F / 45g P)
const STEAK_RA = [
  0, 0, 2, 12, 24, 30, 28, 26, 26, 28, 32, 36, 38, 40, 40,
  38, 36, 34, 32, 29, 26, 23, 20, 17, 14, 11, 8,
] as const;
const STEAK_X_STD = [
  6, 6, 8, 16, 28, 38, 42, 40, 34, 28, 22, 18, 14, 11, 9,
  7, 6, 5, 4, 4, 4, 3, 3, 3, 3, 3, 3,
] as const;
const STEAK_X_OPT = [
  6, 6, 7, 12, 18, 24, 26, 28, 30, 33, 36, 38, 40, 40, 39,
  37, 34, 31, 28, 24, 21, 18, 15, 12, 10, 8, 7,
] as const;

const STEAK_P50_STD = [
  110, 110, 110, 112, 114, 112, 106, 102, 106, 114, 126, 138, 152, 164, 176,
  186, 194, 200, 204, 206, 204, 200, 194, 188, 180, 172, 164,
] as const;
const STEAK_P50_OPT = [
  110, 110, 110, 112, 116, 118, 118, 116, 114, 116, 120, 124, 128, 132, 136,
  138, 136, 134, 130, 126, 122, 120, 118, 116, 114, 112, 111,
] as const;

export const SANDBOX_MEALS: Record<SandboxMealId, SandboxMealPreset> = {
  pizza: {
    id: 'pizza',
    name: 'High-Fat Pizza',
    shortName: 'Pizza',
    macrosLabel: '85g C / 32g F / 34g P',
    description: 'Heavy cheese & crust slow gastric emptying, triggering a classic early dip and 3–4h biphasic spike.',
    modes: {
      standard: {
        modeLabel: 'Standard Carb Ratio (Upfront)',
        scheduleSummary: '10.6 U all at 0m',
        peakBg: 218,
        nadirBg: 58,
        minP10: 44,
        timeInRangePct: 48,
        takeaway: 'All insulin arrives before fat-trapped carbs absorb — crashing early to 58 mg/dL, then rebounding to 218.',
        fluxNote: 'Insulin action (X) peaks at 60m while nutrient absorption (Ra) stays suppressed until 150–180m.',
        bolusBars: [{ tMin: 0, durationMin: 10, units: 10.6, label: '10.6 U now' }],
        points: buildSeries(PIZZA_P50_STD, SPREAD_STD, PIZZA_RA, PIZZA_X_STD),
      },
      betadaemon: {
        modeLabel: 'BetaDaemon Optimizer (Split / Wave)',
        scheduleSummary: '4.2 U now + 6.8 U wave (30–210m)',
        peakBg: 148,
        nadirBg: 98,
        minP10: 81,
        timeInRangePct: 100,
        takeaway: 'A smaller upfront bolus covers the crust while a 3h extended wave catches the late fat & protein release.',
        fluxNote: 'Active insulin (X) rises smoothly alongside delayed absorption (Ra), holding P10 safely above 70 mg/dL.',
        bolusBars: [
          { tMin: 0, durationMin: 10, units: 4.2, label: '4.2 U now' },
          { tMin: 30, durationMin: 180, units: 6.8, label: '6.8 U wave' },
        ],
        points: buildSeries(PIZZA_P50_OPT, SPREAD_OPT, PIZZA_RA, PIZZA_X_OPT),
      },
    },
  },
  cereal: {
    id: 'cereal',
    name: 'Sugary Cereal / Smoothie',
    shortName: 'Cereal / Smoothie',
    macrosLabel: '84g C / 50g Sugar / 5g F',
    description: 'Low-fat simple sugars rush through the fast liquid pathway, outrunning an un-timed bolus at meal start.',
    modes: {
      standard: {
        modeLabel: 'Standard Carb Ratio (Upfront)',
        scheduleSummary: '10.5 U all at 0m',
        peakBg: 244,
        nadirBg: 100,
        minP10: 76,
        timeInRangePct: 63,
        takeaway: 'Dosing at bite 1 lets fast sugar surge to 244 mg/dL before subcutaneous insulin reaches peak speed.',
        fluxNote: 'Absorption (Ra) spikes around 45m while insulin action (X) lags behind until 60–75m.',
        bolusBars: [{ tMin: 0, durationMin: 10, units: 10.5, label: '10.5 U now' }],
        points: buildSeries(CEREAL_P50_STD, SPREAD_STD, CEREAL_RA, CEREAL_X_STD),
      },
      betadaemon: {
        modeLabel: 'BetaDaemon Optimizer (Split / Wave)',
        scheduleSummary: '9.8 U pre-bolus (−20m)',
        peakBg: 156,
        nadirBg: 106,
        minP10: 96,
        timeInRangePct: 100,
        takeaway: 'A 20-minute head start lets insulin peak right with the rapid sugar arrival, cutting the peak by 88 mg/dL.',
        fluxNote: 'Shifting insulin earlier aligns X directly beneath the rapid Ra spike with minimal tail risk.',
        bolusBars: [{ tMin: -20, durationMin: 10, units: 9.8, label: '9.8 U (−20m)' }],
        points: buildSeries(CEREAL_P50_OPT, SPREAD_OPT, CEREAL_RA, CEREAL_X_OPT),
      },
    },
  },
  steak: {
    id: 'steak',
    name: 'Steak & Potatoes',
    shortName: 'Steak & Potatoes',
    macrosLabel: '35g C / 38g F / 45g P',
    description: 'Low carb upfront, but heavy protein fuels a slow 3–5 hour glucose rise after standard insulin fades.',
    modes: {
      standard: {
        modeLabel: 'Standard Carb Ratio (Upfront)',
        scheduleSummary: '4.4 U all at 0m',
        peakBg: 206,
        nadirBg: 102,
        minP10: 87,
        timeInRangePct: 67,
        takeaway: 'Carb-only dosing ignores 45g protein — glucose drifts steadily above 200 mg/dL between hours 3 and 5.',
        fluxNote: 'Standard insulin (X) drops below 15% by 150m while protein gluconeogenesis (Ra) peaks around 180–240m.',
        bolusBars: [{ tMin: 0, durationMin: 10, units: 4.4, label: '4.4 U now' }],
        points: buildSeries(STEAK_P50_STD, SPREAD_STD, STEAK_RA, STEAK_X_STD),
      },
      betadaemon: {
        modeLabel: 'BetaDaemon Optimizer (Split / Wave)',
        scheduleSummary: '2.6 U now + 4.2 U wave (60–240m)',
        peakBg: 138,
        nadirBg: 110,
        minP10: 93,
        timeInRangePct: 100,
        takeaway: 'A light upfront dose covers potatoes while a delayed 3h wave absorbs the slow protein tail without crashing.',
        fluxNote: 'Extended insulin action (X) mirrors the gentle 3–5h protein appearance curve (Ra).',
        bolusBars: [
          { tMin: 0, durationMin: 10, units: 2.6, label: '2.6 U now' },
          { tMin: 60, durationMin: 180, units: 4.2, label: '4.2 U wave' },
        ],
        points: buildSeries(STEAK_P50_OPT, SPREAD_OPT, STEAK_RA, STEAK_X_OPT),
      },
    },
  },
};

export const SANDBOX_MEAL_ORDER: readonly SandboxMealId[] = ['pizza', 'cereal', 'steak'] as const;

export interface ChartGeometry {
  width: number;
  height: number;
  padLeft: number;
  padRight: number;
  padTop: number;
  padBottom: number;
}

export const GLUCOSE_CHART_GEO: ChartGeometry = {
  width: 640,
  height: 248,
  padLeft: 46,
  padRight: 18,
  padTop: 18,
  padBottom: 42,
};

export const FLUX_CHART_GEO: ChartGeometry = {
  width: 640,
  height: 132,
  padLeft: 46,
  padRight: 18,
  padTop: 14,
  padBottom: 28,
};

export const CHART_T_MIN = -30;
export const CHART_T_MAX = 360;
export const CHART_BG_MIN = 40;
export const CHART_BG_MAX = 280;

export function mapChartX(tMin: number, geo: ChartGeometry): number {
  const usableW = geo.width - geo.padLeft - geo.padRight;
  const frac = (tMin - CHART_T_MIN) / (CHART_T_MAX - CHART_T_MIN);
  return geo.padLeft + Math.max(0, Math.min(1, frac)) * usableW;
}

export function mapChartY(val: number, minVal: number, maxVal: number, geo: ChartGeometry): number {
  const usableH = geo.height - geo.padTop - geo.padBottom;
  const frac = (val - minVal) / (maxVal - minVal);
  return geo.padTop + (1 - Math.max(0, Math.min(1, frac))) * usableH;
}

export function buildLinePath(
  points: readonly SandboxPoint[],
  accessor: (p: SandboxPoint) => number,
  minVal: number,
  maxVal: number,
  geo: ChartGeometry,
): string {
  if (points.length === 0) return '';
  return points
    .map((p, idx) => {
      const x = mapChartX(p.tMin, geo).toFixed(1);
      const y = mapChartY(accessor(p), minVal, maxVal, geo).toFixed(1);
      return `${idx === 0 ? 'M' : 'L'}${x},${y}`;
    })
    .join(' ');
}

export function buildAreaPath(
  points: readonly SandboxPoint[],
  lowerAccessor: (p: SandboxPoint) => number,
  upperAccessor: (p: SandboxPoint) => number,
  minVal: number,
  maxVal: number,
  geo: ChartGeometry,
): string {
  if (points.length === 0) return '';
  const upper = points.map((p, idx) => {
    const x = mapChartX(p.tMin, geo).toFixed(1);
    const y = mapChartY(upperAccessor(p), minVal, maxVal, geo).toFixed(1);
    return `${idx === 0 ? 'M' : 'L'}${x},${y}`;
  });
  const lower = [...points].reverse().map((p) => {
    const x = mapChartX(p.tMin, geo).toFixed(1);
    const y = mapChartY(lowerAccessor(p), minVal, maxVal, geo).toFixed(1);
    return `L${x},${y}`;
  });
  return `${upper.join(' ')} ${lower.join(' ')} Z`;
}

export type EngineLoopId = 'gut' | 'liver' | 'insulin' | 'enkf';

export interface EngineLoopInfo {
  id: EngineLoopId;
  title: string;
  shortTitle: string;
  accent: 'teal' | 'amber' | 'violet' | 'emerald';
  summary: string;
  highlights: string[];
  techSpecs: string[];
}

export const ENGINE_LOOPS: readonly EngineLoopInfo[] = [
  {
    id: 'gut',
    title: 'Gut & Food Matrix',
    shortTitle: 'Gut & Food',
    accent: 'amber',
    summary:
      'Separates fast sugary drinks from solid fatty meals and slow protein so digestion timing matches what you actually ate.',
    highlights: [
      'Low-viscosity sugars bypass solid grinding and hit the bloodstream quickly.',
      'High fat and dense textures trap carbs briefly, creating a delayed second rise.',
      'Dietary protein converts gently into glucose 3–5 hours after eating.',
    ],
    techSpecs: [
      '12-minute liquid FIFO dead-time buffer feeding a 1-pole gastric pool (k_liq = 0.09/min).',
      'Viscosity- and fat-attenuated solid sugar dissolution (45% base fraction, saturating 45 g fat brake).',
      'Three-stream mass-conserving transit (carb, lipid/FFA Randle loop, protein GNG at 35%).',
    ],
  },
  {
    id: 'liver',
    title: 'Liver & Glycogen',
    shortTitle: 'Liver',
    accent: 'teal',
    summary:
      'Tracks your body’s built-in glucose battery—releasing steady background fuel between meals and storing excess sugar during stacked meals.',
    highlights: [
      'Balances dawn rises and gentle fasting drifts when you skip meals.',
      'Handles back-to-back meals differently than a first fasted meal.',
      'Triggers built-in counter-regulation signals when glucose drops low.',
    ],
    techSpecs: [
      'Depletable hepatic glycogen store separating fast glycogenolysis from reciprocal gluconeogenesis (0.35×).',
      'Direct-plus-delayed insulin hepatic suppression (50/50 plasma I + delayed Id) with exact fasting equilibrium.',
      'Endogenous FFA-primed net hepatic glucose uptake (+50% max lift on primed stacked meals).',
    ],
  },
  {
    id: 'insulin',
    title: 'Insulin & Tissue Disposal',
    shortTitle: 'Insulin',
    accent: 'violet',
    summary:
      'Follows insulin from your pump pod into muscle and fat tissue—accounting for formulation speed, pod age, and non-step exercise.',
    highlights: [
      'Models fast vs. lingering insulin action tails so stacked doses are accounted for accurately.',
      'Adjusts for fresher Day 1–2 infusion sites versus slower aging Day-3 pods.',
      'Uses wearable heart-rate spikes to spot workouts that steps alone miss.',
    ],
    techSpecs: [
      'Dual-pool subcutaneous depot (70% monomer / 30% hexamer Erlang chain, 94/6 capillary/lymphatic split).',
      'Parallel slow insulin-action tail (FracSlow = 0.14, t95 ≈ 225 min, peak ≈ 57 min).',
      'Pod-age efficacy curve (1.20× → 0.85× over 40–72h) and causal HR excess bridge (zeroed in forecasts).',
    ],
  },
  {
    id: 'enkf',
    title: 'Live EnKF Adaptation',
    shortTitle: 'Live Filter',
    accent: 'emerald',
    summary:
      'Runs 15 parallel "what-if" twins side by side, updating your live sensitivity and uncertainty cone every time a new reading arrives.',
    highlights: [
      'Narrows uncertainty when readings are steady and widens it during big meals or gaps.',
      'Automatically spots more sensitive or more resistant days via live ISM drift.',
      'Keeps true blood glucose separate from lagged interstitial sensor readings.',
    ],
    techSpecs: [
      '15-member deterministic Whitaker–Hamill Square-Root Ensemble Kalman Filter (EnSRF).',
      'Online ISM clamped to [0.50×, 1.80×] baseline with 18h mean reversion and 60-min meal-freeze smoother.',
      'Dual vascular plasma vs. interstitial CGM observation operators (τ_CGM = 7.0 min) + sparse-gap gating.',
    ],
  },
] as const;
