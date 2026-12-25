import type { CaseStudyWindow } from '../../api';

export type CaseStudyQualityView = 'verified' | 'all' | 'excluded';

export interface DataQualityBadge {
  label: string;
  tone: 'amber' | 'red' | 'slate';
  title: string;
}

/** Returns true when a case study passes objective data-quality gates. */
export function isCaseStudyVerified(w: Pick<CaseStudyWindow, 'data_quality' | 'excluded' | 'incoherent'>): boolean {
  if (w.data_quality) {
    return w.data_quality === 'verified';
  }
  return !w.excluded && !w.incoherent;
}

/** Formats the exclusion badge for non-verified case studies, or null when verified. */
export function formatDataQualityBadge(
  w: Pick<CaseStudyWindow, 'data_quality' | 'data_quality_reason' | 'excluded' | 'exclusionReason' | 'incoherent' | 'incoherentReason'>
): DataQualityBadge | null {
  if (isCaseStudyVerified(w)) return null;
  const quality = w.data_quality ?? (w.excluded ? 'data_anomaly' : 'incomplete_log');
  switch (quality) {
    case 'no_op5_telemetry':
      return {
        label: 'No OP5',
        tone: 'slate',
        title: w.data_quality_reason || 'OP5 basal telemetry coverage is below 50%',
      };
    case 'ai_estimate':
      return {
        label: 'AI Estimate',
        tone: 'amber',
        title: w.data_quality_reason || 'Contains AI-estimated meal macros',
      };
    case 'ethanol':
      return {
        label: 'Ethanol',
        tone: 'amber',
        title: w.data_quality_reason || 'Active alcohol (>1g) in evaluation window',
      };
    case 'incomplete_log':
      return {
        label: 'Incomplete Log',
        tone: 'amber',
        title: w.data_quality_reason || w.incoherentReason || 'Incomplete meal or bolus log',
      };
    case 'data_anomaly':
    default:
      return {
        label: 'Data Anomaly',
        tone: 'red',
        title: w.data_quality_reason || w.exclusionReason || 'Excluded due to data anomaly',
      };
  }
}

export function filterCaseStudiesByQuality<T extends Pick<CaseStudyWindow, 'data_quality' | 'excluded' | 'incoherent'>>(
  windows: T[],
  view: CaseStudyQualityView
): T[] {
  if (view === 'verified') return windows.filter(isCaseStudyVerified);
  if (view === 'excluded') return windows.filter((w) => !isCaseStudyVerified(w));
  return windows;
}

export interface CaseStudyKPIs {
  avgRMSE: number;
  avgClarkeA: number;
  avgCGEGA: number;
  scoredCount: number;
  verifiedCount: number;
  excludedCount: number;
}

/** Computes headline KPIs; defaults to verified-only cases when includeExcluded is false. */
export function computeCaseStudyKPIs(
  windows: Pick<CaseStudyWindow, 'rmse' | 'clarkeZoneA' | 'cgegaAccurate' | 'data_quality' | 'excluded' | 'incoherent'>[],
  includeExcluded: boolean
): CaseStudyKPIs {
  const verified = windows.filter(isCaseStudyVerified);
  const pool = includeExcluded ? windows : verified;
  const n = pool.length;
  return {
    avgRMSE: n > 0 ? pool.reduce((s, w) => s + w.rmse, 0) / n : 0,
    avgClarkeA: n > 0 ? pool.reduce((s, w) => s + w.clarkeZoneA, 0) / n : 0,
    avgCGEGA: n > 0 ? pool.reduce((s, w) => s + w.cgegaAccurate, 0) / n : 0,
    scoredCount: n,
    verifiedCount: verified.length,
    excludedCount: windows.length - verified.length,
  };
}
