import type { EndoSparklinePoint } from '../../types';

export type DeltaPolarity = 'higher_good' | 'lower_good' | 'neutral';
export type DeltaTone = 'positive' | 'negative' | 'neutral';

export interface DeltaBadge {
  text: string;
  tone: DeltaTone;
}

function formatCompactServingNumber(num: number): string {
  if (!Number.isFinite(num) || num <= 0) return '0';
  if (num < 0.005) {
    return num.toFixed(4).replace(/\.?0+$/, '') || '0';
  }
  return num.toFixed(2).replace(/\.?0+$/, '') || '0';
}

/**
 * Cleans floating-point serving artifacts in logged meal display names
 * (e.g. `0.3333333333333333 servings` -> `0.33 servings`, `2.00 servings` -> `2 servings`,
 * `0.3333333333333333x Pasta` -> `0.33x Pasta`) without mutating unrelated text.
 */
export function formatMealDisplayName(name: string): string {
  if (!name) return '';
  let formatted = name.replace(/(\d+(?:\.\d+)?)\s+servings?\b/gi, (match, rawNum: string) => {
    const parsed = Number(rawNum);
    if (!Number.isFinite(parsed) || parsed <= 0) return match;
    const compact = formatCompactServingNumber(parsed);
    const unit = compact === '1' ? 'serving' : 'servings';
    return `${compact} ${unit}`;
  });
  formatted = formatted.replace(/(\d+\.\d{3,})x(?=\s|$)/gi, (match, rawNum: string) => {
    const parsed = Number(rawNum);
    if (!Number.isFinite(parsed) || parsed <= 0) return match;
    return `${formatCompactServingNumber(parsed)}x`;
  });
  return formatted;
}

/**
 * Formats a signed period-over-period delta badge and semantic tone.
 * Returns null when the delta is absent or non-finite.
 */
export function formatDeltaBadge(
  delta: number | null | undefined,
  opts: { unit: string; decimals: number; polarity: DeltaPolarity },
): DeltaBadge | null {
  if (delta === null || delta === undefined || !Number.isFinite(delta)) {
    return null;
  }
  const factor = Math.pow(10, opts.decimals);
  let rounded = Math.round(delta * factor) / factor;
  if (Object.is(rounded, -0) || rounded === 0) {
    rounded = 0;
  }

  const absText = Math.abs(rounded).toFixed(opts.decimals);
  const text =
    rounded > 0
      ? `+${absText}${opts.unit}`
      : rounded < 0
      ? `-${absText}${opts.unit}`
      : `${absText}${opts.unit}`;

  let tone: DeltaTone = 'neutral';
  if (rounded !== 0 && opts.polarity !== 'neutral') {
    const isGood =
      opts.polarity === 'higher_good' ? rounded > 0 : rounded < 0;
    tone = isGood ? 'positive' : 'negative';
  }

  return { text, tone };
}

export interface SparklinePointCoord {
  x: number;
  y: number;
  value: number;
  hour: number;
  minuteOfDay: number;
}

export interface SparklineLayout {
  points: SparklinePointCoord[];
  polyline: string;
  yMin: number;
  yMax: number;
  y70: number;
  y180: number;
  pad: { left: number; right: number; top: number; bottom: number };
}

/**
 * Computes SVG coordinates for a compact 24-hour glucose sparkline.
 */
export function computeSparklineLayout(
  trajectory: EndoSparklinePoint[],
  width: number = 320,
  height: number = 78,
): SparklineLayout {
  const pad = { left: 8, right: 8, top: 8, bottom: 18 };
  const plotW = Math.max(1, width - pad.left - pad.right);
  const plotH = Math.max(1, height - pad.top - pad.bottom);

  let maxObserved = 220;
  let minObserved = 55;
  for (const pt of trajectory) {
    if (Number.isFinite(pt.value) && pt.value > 0) {
      maxObserved = Math.max(maxObserved, pt.value);
      minObserved = Math.min(minObserved, pt.value);
    }
  }

  const yMin = Math.max(40, Math.floor((minObserved - 10) / 10) * 10);
  const yMax = Math.min(450, Math.max(220, Math.ceil((maxObserved + 15) / 20) * 20));

  const xForMin = (minOfDay: number) =>
    pad.left + (Math.max(0, Math.min(1440, minOfDay)) / 1440) * plotW;

  const yForVal = (val: number) => {
    const clamped = Math.max(yMin, Math.min(yMax, val));
    return pad.top + ((yMax - clamped) / Math.max(1, yMax - yMin)) * plotH;
  };

  const points: SparklinePointCoord[] = trajectory
    .filter((pt) => Number.isFinite(pt.value) && pt.value > 0)
    .map((pt) => {
      const minuteOfDay =
        typeof pt.minute_of_day === 'number' && pt.minute_of_day >= 0
          ? pt.minute_of_day
          : pt.hour * 60 + 30;
      return {
        x: xForMin(minuteOfDay),
        y: yForVal(pt.value),
        value: pt.value,
        hour: pt.hour,
        minuteOfDay,
      };
    });

  const polyline = points.map((p) => `${p.x.toFixed(1)},${p.y.toFixed(1)}`).join(' ');

  return {
    points,
    polyline,
    yMin,
    yMax,
    y70: yForVal(70),
    y180: yForVal(180),
    pad,
  };
}
