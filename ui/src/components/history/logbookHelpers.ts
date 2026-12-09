import type { CGMPoint, LogbookAccuracy, LogbookBolusEvent, LogbookEntry } from '../../api';

export interface FormattedRecommendedPlan {
  lines: string[];
  totalU: number;
  isMultiPart: boolean;
}

export interface FormattedActualDosePlan {
  isManual: boolean;
  totalU: number | null;
  lines: string[];
  hasFuture: boolean;
}

export type EffectiveLogbookStatus = 'followed' | 'deviated' | 'ignored' | 'pending';

export interface ResolvedLogbookStatus {
  status: EffectiveLogbookStatus | null;
  isAuto: boolean;
}

export interface LogbookChartRow {
  time: number;
  predicted: number;
  cgm?: number;
  fingerstick?: number;
}

export interface LogbookYAxisConfig {
  domain: [number, number];
  ticks: number[];
}

const round1 = (v: number): number => {
  if (!Number.isFinite(v)) return 0;
  const r = Math.round(v * 10) / 10;
  return r === 0 ? 0 : r;
};

const formatTimingTag = (offsetMin: number): string => {
  const rounded = Math.round(offsetMin);
  if (Math.abs(rounded) < 3) return '';
  return rounded > 0 ? ` @ +${rounded}m` : ` @ ${rounded}m`;
};

const interpolatePredictionAt = (prediction: number[], minute: number): number => {
  if (prediction.length === 0) return 0;
  const step = minute / 5;
  const lo = Math.max(0, Math.floor(step));
  if (lo >= prediction.length - 1) {
    return prediction[prediction.length - 1];
  }
  const hi = lo + 1;
  const frac = step - lo;
  return prediction[lo] * (1 - frac) + prediction[hi] * frac;
};

export function formatRecommendedPlan(entry: LogbookEntry): FormattedRecommendedPlan {
  const imm = entry.recommended_immediate || 0;
  const ext = entry.recommended_extended || 0;
  const extDur = entry.recommended_extended_duration_min || 0;
  const extStart = entry.recommended_extended_start_min || 0;
  const fu = entry.recommended_followup || 0;
  const fuMin = entry.recommended_followup_min || 0;
  const delayed = entry.recommended_delayed || 0;
  const delayMin = entry.recommended_delay_min || 0;

  if (ext > 0 || fu > 0) {
    const lines: string[] = [imm > 0 ? `${imm.toFixed(1)}U now` : '0U upfront'];
    if (ext > 0) {
      const startPart = extStart > 0 ? ` @ +${extStart}m` : ' now';
      lines.push(`${ext.toFixed(1)}U ext / ${extDur}m${startPart}`);
    }
    if (fu > 0) {
      lines.push(`${fu.toFixed(1)}U @ +${fuMin}m`);
    }
    return {
      lines,
      totalU: round1(imm + ext + fu),
      isMultiPart: lines.length > 1,
    };
  }

  if (delayed > 0) {
    return {
      lines: [
        imm > 0 ? `${imm.toFixed(1)}U now` : '0U upfront',
        `${delayed.toFixed(1)}U @ +${delayMin}m`,
      ],
      totalU: round1(imm + delayed),
      isMultiPart: true,
    };
  }

  return {
    lines: [imm > 0 ? `${imm.toFixed(1)}U now` : '0U upfront'],
    totalU: round1(imm),
    isMultiPart: false,
  };
}

export function formatBolusEventLabel(b: LogbookBolusEvent): string {
  const isExt = b.type === 'extended' || b.duration_min > 0;
  const base = isExt
    ? `${b.units.toFixed(1)}U ext / ${b.duration_min}m`
    : `${b.units.toFixed(1)}U rapid`;
  const timing = formatTimingTag(b.offset_min);
  const sched = b.is_future ? ' (sched)' : '';
  return `${base}${timing}${sched}`;
}

export function formatActualDosePlan(entry: LogbookEntry): FormattedActualDosePlan {
  const boluses = entry.matched_boluses || [];
  const hasFuture = boluses.some((b) => b.is_future);
  const bolusLines = boluses.map(formatBolusEventLabel);

  if (entry.actual_dose != null) {
    return {
      isManual: true,
      totalU: round1(entry.actual_dose),
      lines: bolusLines,
      hasFuture,
    };
  }

  if (boluses.length > 0) {
    const total = entry.auto_actual_dose != null
      ? entry.auto_actual_dose
      : boluses.reduce((sum, b) => sum + b.units, 0);
    return {
      isManual: false,
      totalU: round1(total),
      lines: bolusLines,
      hasFuture,
    };
  }

  return {
    isManual: false,
    totalU: null,
    lines: [],
    hasFuture: false,
  };
}

export function resolveEffectiveStatus(entry: LogbookEntry): ResolvedLogbookStatus {
  const manual = (entry.user_action || '').trim().toLowerCase();
  if (manual === 'followed' || manual === 'deviated' || manual === 'ignored' || manual === 'pending') {
    return { status: manual, isAuto: false };
  }
  const auto = (entry.auto_user_action || '').trim().toLowerCase();
  if (auto === 'followed' || auto === 'deviated' || auto === 'ignored' || auto === 'pending') {
    return { status: auto, isAuto: true };
  }
  return { status: null, isAuto: false };
}

export function formatAccuracyPill(accuracy?: LogbookAccuracy | null): string | null {
  if (!accuracy || accuracy.count <= 0) return null;
  const mae = Math.round(accuracy.mae);
  const biasVal = Math.round(accuracy.bias);
  const normalizedBias = biasVal === 0 ? 0 : biasVal;
  const sign = normalizedBias > 0 ? '+' : normalizedBias < 0 ? '-' : '';
  return `n=${accuracy.count} · MAE: ${mae} mg/dL · Bias: ${sign}${Math.abs(normalizedBias)} mg/dL`;
}

export function computeLogbookYAxis(values: number[]): LogbookYAxisConfig {
  const finite = values.filter((v) => Number.isFinite(v));
  if (finite.length === 0) {
    return { domain: [50, 250], ticks: [50, 100, 150, 200, 250] };
  }
  const rawMin = Math.min(...finite);
  const rawMax = Math.max(...finite);
  const step = rawMax - rawMin < 75 ? 25 : 50;
  let yMin = Math.floor((rawMin - 10) / step) * step;
  if (yMin < 0) yMin = 0;
  let yMax = Math.ceil((rawMax + 10) / step) * step;
  if (yMax <= yMin) yMax = yMin + step * 2;

  const ticks: number[] = [];
  for (let v = yMin; v <= yMax; v += step) {
    ticks.push(v);
  }
  return { domain: [yMin, yMax], ticks };
}

export function computeLogbookXTicks(maxTime: number): number[] {
  if (maxTime <= 0) return [0];
  const step = maxTime > 360 ? 120 : 60;
  const ticks: number[] = [];
  for (let t = 0; t <= maxTime; t += step) {
    ticks.push(t);
  }
  if (ticks[ticks.length - 1] !== maxTime) {
    ticks.push(maxTime);
  }
  return ticks;
}

export function buildLogbookChartSeries(
  prediction: number[],
  bgPoints: CGMPoint[]
): LogbookChartRow[] {
  if (prediction.length === 0) return [];
  const maxTime = (prediction.length - 1) * 5;
  const rowsByMinute = new Map<number, LogbookChartRow>();

  prediction.forEach((bg, idx) => {
    const t = idx * 5;
    rowsByMinute.set(t, { time: t, predicted: bg });
  });

  for (const pt of bgPoints) {
    if (pt.min == null || !Number.isFinite(pt.min) || !Number.isFinite(pt.value)) continue;
    if (pt.min < -0.5 || pt.min > maxTime + 0.5) continue;
    const isFS = pt.source === 'fingerstick' || pt.source === 'fingerstick_hi';
    const minute = isFS
      ? Math.max(0, Math.min(maxTime, Math.round(pt.min)))
      : Math.max(0, Math.min(maxTime, Math.round(pt.min / 5) * 5));

    let row = rowsByMinute.get(minute);
    if (!row) {
      row = {
        time: minute,
        predicted: interpolatePredictionAt(prediction, minute),
      };
      rowsByMinute.set(minute, row);
    }
    if (isFS) {
      row.fingerstick = pt.value;
    } else {
      row.cgm = pt.value;
    }
  }

  return Array.from(rowsByMinute.values()).sort((a, b) => a.time - b.time);
}

export function formatShortBolusMarker(b: LogbookBolusEvent): string {
  const isExt = b.type === 'extended' || b.duration_min > 0;
  if (isExt) {
    return `${b.units.toFixed(1)}U ext/${b.duration_min}m`;
  }
  return `${b.units.toFixed(1)}U`;
}
