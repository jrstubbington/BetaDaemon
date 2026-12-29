import type { AnthropometricsResponse } from '../../api';
import type {
  ClinicalSettings,
  CurrentStateResponse,
  PumpProfile,
  SyncStatusResponse,
} from '../../types';
import { siteTrackingEnabled } from '../../utils/pumpProfilePresentation';

export const ONBOARDING_STORAGE_KEY = 'betadaemon_onboarding_v2_done';
export const ONBOARDING_TDI_STORAGE_KEY = 'betadaemon_onboarding_tdi_u';
export const ONBOARDING_STEP_COUNT = 3;

export const KG_TO_LB = 2.20462262185;

export interface OnboardingStepMeta {
  index: number;
  shortLabel: string;
  title: string;
}

export const ONBOARDING_STEPS: readonly OnboardingStepMeta[] = [
  { index: 0, shortLabel: 'Welcome', title: 'Welcome to BetaDaemon' },
  { index: 1, shortLabel: 'Profile', title: 'Quick Profile Setup' },
  { index: 2, shortLabel: 'Data', title: 'Connect Your Data' },
] as const;

export function isOnboardingDone(storage?: Pick<Storage, 'getItem'> | null): boolean {
  try {
    const target =
      storage !== undefined
        ? storage
        : typeof window !== 'undefined'
          ? window.localStorage
          : null;
    if (!target) return false;
    return target.getItem(ONBOARDING_STORAGE_KEY) === 'true';
  } catch {
    return false;
  }
}

export function markOnboardingDone(storage?: Pick<Storage, 'setItem'> | null): void {
  try {
    const target =
      storage !== undefined
        ? storage
        : typeof window !== 'undefined'
          ? window.localStorage
          : null;
    if (!target) return;
    target.setItem(ONBOARDING_STORAGE_KEY, 'true');
  } catch {
    // Ignore storage quota/privacy-mode errors; the modal still closes cleanly.
  }
}

export function loadSavedTdi(storage?: Pick<Storage, 'getItem'> | null): number | null {
  try {
    const target =
      storage !== undefined
        ? storage
        : typeof window !== 'undefined'
          ? window.localStorage
          : null;
    if (!target) return null;
    const raw = target.getItem(ONBOARDING_TDI_STORAGE_KEY);
    if (!raw) return null;
    const n = Number(raw);
    return Number.isFinite(n) && n > 0 ? n : null;
  } catch {
    return null;
  }
}

export function saveTdi(tdi: number | null, storage?: Pick<Storage, 'setItem' | 'removeItem'> | null): void {
  try {
    const target =
      storage !== undefined
        ? storage
        : typeof window !== 'undefined'
          ? window.localStorage
          : null;
    if (!target) return;
    if (tdi !== null && Number.isFinite(tdi) && tdi > 0) {
      target.setItem(ONBOARDING_TDI_STORAGE_KEY, String(Number(tdi.toFixed(1))));
    } else {
      target.removeItem(ONBOARDING_TDI_STORAGE_KEY);
    }
  } catch {
    // Ignore storage failures.
  }
}

export function resolveOnboardingKeyAction(
  key: string,
  stepIndex: number,
  canAdvance: boolean,
  totalSteps = ONBOARDING_STEP_COUNT,
): 'close' | 'prev' | 'next' | null {
  if (key === 'Escape') return 'close';
  if (key === 'ArrowLeft') return stepIndex > 0 ? 'prev' : null;
  if (key === 'ArrowRight') {
    return stepIndex < totalSteps - 1 && canAdvance ? 'next' : null;
  }
  return null;
}

export type WeightUnit = 'kg' | 'lb';

export function kgToLb(kg: number): number {
  return kg * KG_TO_LB;
}

export function lbToKg(lb: number): number {
  return lb / KG_TO_LB;
}

export function formatWeightForUnit(kg: number, unit: WeightUnit): string {
  if (!Number.isFinite(kg) || kg <= 0) return '';
  const val = unit === 'lb' ? kgToLb(kg) : kg;
  return Number(val.toFixed(1)).toString();
}

export interface QuickProfileDraft {
  weight: string;
  weightUnit: WeightUnit;
  tdi: string;
  icr: string;
  cf: string;
}

export type QuickProfileValidation =
  | { valid: true; settings: ClinicalSettings; tdi: number | null }
  | { valid: false; error: string };

export function validateQuickProfileDraft(
  draft: QuickProfileDraft,
  baseSettings: ClinicalSettings,
): QuickProfileValidation {
  const rawWeight = Number(draft.weight.trim());
  if (!draft.weight.trim() || !Number.isFinite(rawWeight) || rawWeight <= 0) {
    return { valid: false, error: 'Please enter a valid body weight.' };
  }
  const weightKg = draft.weightUnit === 'lb' ? lbToKg(rawWeight) : rawWeight;
  if (weightKg < 30 || weightKg > 250) {
    const minLabel = draft.weightUnit === 'lb' ? '66–551 lb' : '30–250 kg';
    return { valid: false, error: `Body weight must be between ${minLabel}.` };
  }

  let tdi: number | null = null;
  if (draft.tdi.trim()) {
    const parsedTdi = Number(draft.tdi.trim());
    if (!Number.isFinite(parsedTdi) || parsedTdi < 5 || parsedTdi > 300) {
      return { valid: false, error: 'Total daily insulin (TDI) must be between 5 and 300 U/day.' };
    }
    tdi = Number(parsedTdi.toFixed(1));
  }

  let icr = baseSettings.icr;
  if (draft.icr.trim()) {
    const parsedIcr = Number(draft.icr.trim());
    if (!Number.isFinite(parsedIcr) || parsedIcr < 1 || parsedIcr > 100) {
      return { valid: false, error: 'Carb ratio (ICR) must be between 1 and 100 g/U.' };
    }
    icr = Number(parsedIcr.toFixed(1));
  }

  let cf = baseSettings.cf;
  if (draft.cf.trim()) {
    const parsedCf = Number(draft.cf.trim());
    if (!Number.isFinite(parsedCf) || parsedCf < 1 || parsedCf > 400) {
      return { valid: false, error: 'Correction factor (CF) must be between 1 and 400 mg/dL per U.' };
    }
    cf = Number(parsedCf.toFixed(1));
  }

  return {
    valid: true,
    settings: {
      icr,
      cf,
      target_bg: baseSettings.target_bg || 110,
      max_auto_basal_rate: baseSettings.max_auto_basal_rate ?? 6,
      body_weight_kg: Number(weightKg.toFixed(2)),
    },
    tdi,
  };
}

export type ReadinessStatus = 'ready' | 'warn' | 'optional';

export interface ConnectionCardItem {
  id: 'cgm_stream' | 'heart_rate' | 'site_changes';
  title: string;
  badge: string;
  status: ReadinessStatus;
  description: string;
  subnote?: string;
}

export interface ReadinessInput {
  clinicalSettings?: ClinicalSettings | null;
  anthropometrics?: AnthropometricsResponse | null;
  syncStatus?: SyncStatusResponse | null;
  currentState?: CurrentStateResponse | null;
  pumpProfile?: PumpProfile | null;
  latestSiteChangeTs?: string | null;
  hasRecentHeartRate?: boolean;
  nowMs?: number;
}

function formatRelativeAge(isoTimestamp: string, nowMs: number): string | null {
  const parsed = Date.parse(isoTimestamp);
  if (!Number.isFinite(parsed)) return null;
  const diffMin = Math.max(0, Math.round((nowMs - parsed) / 60000));
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHr = diffMin / 60;
  if (diffHr < 48) return `${Math.round(diffHr)}h ago`;
  return `${(diffHr / 24).toFixed(1)}d ago`;
}

export function evaluateReadiness(input: ReadinessInput): ConnectionCardItem[] {
  const nowMs = input.nowMs ?? Date.now();
  const sync = input.syncStatus ?? null;
  const state = input.currentState ?? null;
  const streams = sync?.streams ?? [];

  // 1. CGM / Fingersticks
  const cgmStream = streams.find((s) => s.id === 'dexcom_cgm');
  const cgmActive = cgmStream?.status === 'ok' || state?.mode === 'cgm' || state?.cgm_active === true;
  const fingerstickMode =
    !cgmActive && (sync?.fingerstick_mode === true || state?.mode === 'fingerstick');

  let cgmStatus: ReadinessStatus = 'warn';
  let cgmBadge = 'Not Connected';
  let cgmSubnote = 'Connect your CGM sync or log your first fingerstick reading.';
  if (cgmActive) {
    cgmStatus = 'ready';
    cgmBadge = 'Connected';
    cgmSubnote =
      cgmStream?.age_label && cgmStream.age_label !== 'Never'
        ? `Latest reading ${cgmStream.age_label}.`
        : 'Live glucose stream is active.';
  } else if (fingerstickMode) {
    cgmStatus = 'warn';
    cgmBadge = 'Fingerstick Mode';
    cgmSubnote = 'Working from logged fingerstick checks until CGM reconnects.';
  }

  // 2. Wearable Heart Rate (Optional)
  const hrStream = streams.find((s) => s.id === 'google_health');
  const hrConnected = hrStream?.status === 'ok' || input.hasRecentHeartRate === true;

  // 3. Site Change Tracking (Optional)
  const siteTracking = input.pumpProfile ? siteTrackingEnabled(input.pumpProfile) : true;
  const siteAge =
    input.latestSiteChangeTs && siteTracking
      ? formatRelativeAge(input.latestSiteChangeTs, nowMs)
      : null;

  return [
    {
      id: 'cgm_stream',
      title: 'CGM / Fingersticks',
      badge: cgmBadge,
      status: cgmStatus,
      description: 'Syncs live glucose automatically, or lets you log fingerstick checks anytime.',
      subnote: cgmSubnote,
    },
    {
      id: 'heart_rate',
      title: 'Wearable Heart Rate',
      badge: hrConnected ? 'Connected' : 'Optional',
      status: hrConnected ? 'ready' : 'optional',
      description: 'Optional — helps catch workouts and walks automatically.',
      subnote: hrConnected
        ? 'Activity stream connected.'
        : 'Works fine without a watch; add it later in Profile.',
    },
    {
      id: 'site_changes',
      title: 'Site Change Tracking',
      badge: !siteTracking ? 'Not needed (MDI)' : siteAge ? `Changed ${siteAge}` : 'Optional',
      status: !siteTracking ? 'optional' : siteAge ? 'ready' : 'optional',
      description: 'Optional — helps adjust for fresh vs. Day-3 pods.',
      subnote: !siteTracking
        ? 'Not required for pen / MDI therapy.'
        : siteAge
          ? `Last site change logged ${siteAge}.`
          : 'Tap below whenever you start a new pod or infusion site.',
    },
  ];
}
