import type { EnKFResidualBreakdownResponse, MLStatusResponse } from '../../types';

export type ResidualTone =
  | 'empty'
  | 'neutral'
  | 'positive-mild'
  | 'positive-high'
  | 'negative-mild'
  | 'negative-high';

export function formatSignedResidual(val: number | null | undefined): string {
  if (val == null || !Number.isFinite(val)) return '—';
  const rounded = Math.round(val * 10) / 10;
  if (rounded === 0) return '0.0';
  return rounded > 0 ? `+${rounded.toFixed(1)}` : rounded.toFixed(1);
}

export function formatMetricMgdl(val: number | null | undefined): string {
  if (val == null || !Number.isFinite(val)) return '—';
  const rounded = Math.round(val * 10) / 10;
  if (rounded === 0) return '0.0';
  return rounded.toFixed(1);
}

export function residualToneFor(val: number | null | undefined, n: number): ResidualTone {
  if (n <= 0 || val == null || !Number.isFinite(val)) return 'empty';
  if (val > 18) return 'positive-high';
  if (val > 6) return 'positive-mild';
  if (val < -18) return 'negative-high';
  if (val < -6) return 'negative-mild';
  return 'neutral';
}

export function residualColorFor(tone: ResidualTone): string {
  switch (tone) {
    case 'positive-high':
      return '#ef4444';
    case 'positive-mild':
      return '#f59e0b';
    case 'negative-high':
      return '#2563eb';
    case 'negative-mild':
      return '#0ea5e9';
    case 'neutral':
      return '#10b981';
    case 'empty':
    default:
      return 'var(--text-muted)';
  }
}

export function formatStatusTimestamp(iso: string | null | undefined): string {
  if (!iso) return 'Never';
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return iso;
  try {
    return new Date(ms).toLocaleString(undefined, {
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
    });
  } catch {
    return iso;
  }
}

export function mlSidecarBadge(status: MLStatusResponse): {
  label: string;
  tone: 'ok' | 'warn' | 'offline';
} {
  if (!status.sidecar_reachable) {
    return { label: 'Offline', tone: 'offline' };
  }
  if (status.model_loaded && status.checkpoint_exists) {
    return { label: 'Online · Trained', tone: 'ok' };
  }
  return { label: 'Online · Awaiting Data', tone: 'warn' };
}

export function sparseNoticeText(data: EnKFResidualBreakdownResponse): string | null {
  if (!data.sparse_data) return null;
  if (data.data_mode === 'empty' || data.total_observations === 0) {
    return `No paired EnKF observations in the last ${data.days} days. Buckets populate automatically as fingerstick or continuous CGM readings arrive.`;
  }
  if (data.data_mode === 'fingerstick') {
    return `Sparse fingerstick data (${data.fingerstick_observations} out-of-sample checks, 0% CGM coverage). Buckets with n < 5 are flagged low n and will light up automatically once continuous CGM resumes.`;
  }
  return `Partial CGM coverage (${data.cgm_coverage_pct.toFixed(1)}% CGM coverage across ${data.total_observations} readings). Buckets with n < 5 are flagged low n until continuous CGM data fills in.`;
}
