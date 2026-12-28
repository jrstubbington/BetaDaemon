// Presentation catalog + pure helpers for Profile → Devices. Option ids match
// the server presets (pkg/delivery.ProfileByName / FormulationByName,
// pkg/glucose.SensorPresetByID). Numbers shown on cards are the model's design
// defaults (see pkg/delivery/presets.go, pkg/glucose/types.go), not label claims.
import type {
  DeviceHistoryItem,
  FormulationId,
  PumpPresetId,
  SensorPresetId,
} from '../types';

export interface PumpOption {
  id: PumpPresetId;
  label: string;
  subtitle: string;
  badges: string[];
}

export const PUMP_OPTIONS: PumpOption[] = [
  { id: 'omnipod-5', label: 'Omnipod 5', subtitle: 'Tubeless patch pod', badges: ['0.05 U steps', '72 h pod', 'Auto mode'] },
  { id: 'tandem-t-slim', label: 'Tandem t:slim X2', subtitle: 'Tubed pump', badges: ['0.01 U steps', '72 h set', 'Control-IQ'] },
  { id: 'mdi', label: 'MDI Pens', subtitle: 'Injections, no pump', badges: ['0.5 U steps', 'No site log'] },
  { id: 'default', label: 'Default / Generic', subtitle: 'Legacy dosing constants', badges: ['0.1 U steps', 'Patch-style'] },
];

export interface FormulationOption {
  id: FormulationId;
  label: string;
  subtitle: string;
  /** Model time-to-peak (min) / duration of action (min). */
  peakMin: number;
  diaMin: number;
}

export const FORMULATION_OPTIONS: FormulationOption[] = [
  { id: 'fiasp', label: 'Fiasp', subtitle: 'Fastest onset', peakMin: 60, diaMin: 300 },
  { id: 'novolog', label: 'NovoLog', subtitle: 'Rapid-acting', peakMin: 75, diaMin: 300 },
  { id: 'humalog', label: 'Humalog', subtitle: 'Rapid-acting', peakMin: 75, diaMin: 300 },
];

export interface SensorOption {
  id: Exclude<SensorPresetId, ''>;
  label: string;
  subtitle: string;
  /** Short badge texts: cadence, wear life, warm-up. */
  cadence: string;
  wear: string;
  warmup: string;
}

export const SENSOR_OPTIONS: SensorOption[] = [
  { id: 'dexcom_g6', label: 'Dexcom G6', subtitle: 'CGM', cadence: '5 min', wear: '10 d wear', warmup: '2 h warm-up' },
  { id: 'dexcom_g7', label: 'Dexcom G7', subtitle: 'CGM', cadence: '5 min', wear: '10.5 d wear', warmup: '30 min warm-up' },
  { id: 'dexcom_g7_15d', label: 'Dexcom G7 (15-day)', subtitle: 'CGM', cadence: '5 min', wear: '15.5 d wear', warmup: '30 min warm-up' },
  { id: 'libre_2', label: 'FreeStyle Libre 2', subtitle: 'CGM (LibreLinkUp feed)', cadence: '15 min', wear: '14 d wear', warmup: '1 h warm-up' },
  { id: 'libre_3', label: 'FreeStyle Libre 3', subtitle: 'CGM', cadence: '1 min', wear: '14 d wear', warmup: '1 h warm-up' },
  { id: 'medtronic_guardian', label: 'Medtronic Guardian', subtitle: 'CGM', cadence: '5 min', wear: '7 d wear', warmup: '2 h warm-up' },
  { id: 'none', label: 'No CGM / Fingerstick', subtitle: 'Manual readings', cadence: 'Manual', wear: 'No sensor', warmup: 'No warm-up' },
];

export const DEXCOM_G7_WEAR_OPTIONS: ReadonlyArray<{
  id: 'dexcom_g7' | 'dexcom_g7_15d';
  label: string;
  detail: string;
}> = [
  { id: 'dexcom_g7', label: '10-day sensor', detail: '10.5 d w/ grace' },
  { id: 'dexcom_g7_15d', label: '15-day sensor', detail: '15.5 d w/ grace' },
];

export function isDexcomG7Sensor(id: SensorPresetId | string | undefined): boolean {
  return id === 'dexcom_g7' || id === 'dexcom_g7_15d';
}

const PUMP_LABELS = Object.fromEntries(PUMP_OPTIONS.map((o) => [o.id, o.label])) as Record<string, string>;
const FORMULATION_LABELS = Object.fromEntries(FORMULATION_OPTIONS.map((o) => [o.id, o.label])) as Record<string, string>;
const SENSOR_LABELS = Object.fromEntries(SENSOR_OPTIONS.map((o) => [o.id, o.label])) as Record<string, string>;

export const pumpLabel = (id: string): string => PUMP_LABELS[id] ?? id;
export const formulationLabel = (id: string): string => FORMULATION_LABELS[id] ?? id;
export const sensorLabel = (id: string): string => (id === '' ? 'Not set (default CGM)' : (SENSOR_LABELS[id] ?? id));

/** Narrow an arbitrary server pump name to a selectable preset (unknown → default). */
export function toPumpPresetId(name: string | undefined): PumpPresetId {
  return PUMP_OPTIONS.some((o) => o.id === name) ? (name as PumpPresetId) : 'default';
}

export function toFormulationId(name: string | undefined): FormulationId {
  return FORMULATION_OPTIONS.some((o) => o.id === name) ? (name as FormulationId) : 'fiasp';
}

export function toSensorPresetId(id: string | undefined): SensorPresetId {
  return id !== undefined && SENSOR_OPTIONS.some((o) => o.id === id) ? (id as SensorPresetId) : '';
}

/**
 * Convert a `datetime-local` value (wall-clock in the browser's zone) to an
 * RFC 3339 UTC string. Returns undefined for "Now" (empty) or an unparsable value.
 */
export function effectiveFromToIso(localValue: string): string | undefined {
  if (!localValue.trim()) return undefined;
  const d = new Date(localValue);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

/** Format an RFC 3339 timestamp for the timeline; empty (seed) → "Initial". */
export function formatSwitchDate(iso: string, isSeed: boolean): string {
  if (isSeed || !iso) return 'Initial configuration';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

export interface DeviceHistoryEntryView {
  id: number;
  when: string;
  pump: string;
  formulation: string;
  sensor: string;
  /** Which of pump / insulin / sensor changed versus the previous entry. */
  changes: string[];
  notes: string;
  isSeed: boolean;
  active: boolean;
  isFuture: boolean;
}

/**
 * Build the timeline view-model: newest first, each entry annotated with what
 * changed versus the entry before it chronologically. `items` is the server's
 * chronological (oldest-first) order.
 */
export function buildDeviceTimeline(items: DeviceHistoryItem[], now: Date = new Date()): DeviceHistoryEntryView[] {
  const views = items.map((it, i) => {
    const prev = i > 0 ? items[i - 1] : undefined;
    const changes: string[] = [];
    if (prev) {
      if (prev.pump_preset !== it.pump_preset) changes.push('Pump');
      if (prev.formulation !== it.formulation) changes.push('Insulin');
      if (prev.sensor_preset_id !== it.sensor_preset_id) changes.push('Sensor');
    }
    const when = it.effective_from ? new Date(it.effective_from) : undefined;
    return {
      id: it.id,
      when: formatSwitchDate(it.effective_from, it.is_seed),
      pump: pumpLabel(it.pump_preset),
      formulation: formulationLabel(it.formulation),
      sensor: sensorLabel(it.sensor_preset_id),
      changes,
      notes: it.notes ?? '',
      isSeed: it.is_seed,
      active: it.active,
      isFuture: !!when && !it.is_seed && when.getTime() > now.getTime(),
    } satisfies DeviceHistoryEntryView;
  });
  return views.reverse();
}

/**
 * Sampled insulin-action curve (normalized 0..1) used by the formulation
 * illustration: y = (t/peak)·e^(1 − t/peak), so it peaks at `peakMin`.
 */
export function actionCurvePoints(peakMin: number, diaMin: number, samples = 24): Array<[number, number]> {
  const pts: Array<[number, number]> = [];
  for (let i = 0; i <= samples; i++) {
    const t = (diaMin * i) / samples;
    const x = t / peakMin;
    pts.push([t / diaMin, x * Math.exp(1 - x)]);
  }
  return pts;
}
