import { describe, expect, it } from 'vitest';
import {
  computeCaseStudyKPIs,
  filterCaseStudiesByQuality,
  formatDataQualityBadge,
  isCaseStudyVerified,
} from './caseStudyQuality';
import type { CaseStudyWindow } from '../../api';

const makeWin = (overrides: Partial<CaseStudyWindow>): CaseStudyWindow => ({
  windowIndex: 1,
  label: 'Test',
  contextBGs: [],
  actualBGs: [],
  predictions: [],
  rmse: 20,
  clarkeZoneA: 80,
  cgegaAccurate: 75,
  cgegaBenign: 99,
  cgegaHypoAcc: 0,
  cgegaEuAcc: 75,
  cgegaHyperAcc: 75,
  hasMeal: true,
  hasCorrection: false,
  mealEvents: [],
  bolusEvents: [],
  contextMealEvents: [],
  contextBolusEvents: [],
  eventTimestamp: '2026-12-21T19:54:00Z',
  eventType: 'meal',
  starred: false,
  notes: '',
  caseStudyId: 1,
  ...overrides,
});

describe('caseStudyQuality', () => {
  const sample = [
    makeWin({ caseStudyId: 1, data_quality: 'verified', rmse: 20, clarkeZoneA: 80, cgegaAccurate: 78 }),
    makeWin({ caseStudyId: 2, data_quality: 'verified', rmse: 30, clarkeZoneA: 70, cgegaAccurate: 72 }),
    makeWin({ caseStudyId: 3, data_quality: 'no_op5_telemetry', data_quality_reason: 'OP5 basal telemetry 0% (<50%)', rmse: 60, clarkeZoneA: 40, cgegaAccurate: 45 }),
    makeWin({ caseStudyId: 4, data_quality: 'incomplete_log', data_quality_reason: 'Marked incomplete log', rmse: 70, clarkeZoneA: 35, cgegaAccurate: 40 }),
  ];

  it('identifies verified cases using explicit data_quality with legacy fallback', () => {
    expect(isCaseStudyVerified({ data_quality: 'verified' })).toBe(true);
    expect(isCaseStudyVerified({ data_quality: 'no_op5_telemetry' })).toBe(false);
    expect(isCaseStudyVerified({ excluded: false, incoherent: false })).toBe(true);
    expect(isCaseStudyVerified({ excluded: true })).toBe(false);
  });

  it('formats distinct exclusion badges and hides badge for verified cases', () => {
    expect(formatDataQualityBadge(sample[0])).toBeNull();
    expect(formatDataQualityBadge(sample[2])?.label).toBe('No OP5');
    expect(formatDataQualityBadge(sample[3])?.label).toBe('Incomplete Log');
    expect(formatDataQualityBadge({ data_quality: 'ai_estimate' })?.label).toBe('AI Estimate');
    expect(formatDataQualityBadge({ data_quality: 'ethanol' })?.label).toBe('Ethanol');
    expect(formatDataQualityBadge({ data_quality: 'data_anomaly' })?.label).toBe('Data Anomaly');
  });

  it('filters verified, excluded, and all views without deleting records', () => {
    expect(filterCaseStudiesByQuality(sample, 'verified').map((w) => w.caseStudyId)).toEqual([1, 2]);
    expect(filterCaseStudiesByQuality(sample, 'excluded').map((w) => w.caseStudyId)).toEqual([3, 4]);
    expect(filterCaseStudiesByQuality(sample, 'all').map((w) => w.caseStudyId)).toEqual([1, 2, 3, 4]);
  });

  it('defaults KPI aggregation to verified cases only and supports includeExcluded=true', () => {
    const verifiedOnly = computeCaseStudyKPIs(sample, false);
    expect(verifiedOnly.scoredCount).toBe(2);
    expect(verifiedOnly.verifiedCount).toBe(2);
    expect(verifiedOnly.excludedCount).toBe(2);
    expect(verifiedOnly.avgRMSE).toBeCloseTo(25, 6);
    expect(verifiedOnly.avgClarkeA).toBeCloseTo(75, 6);
    expect(verifiedOnly.avgCGEGA).toBeCloseTo(75, 6);

    const all = computeCaseStudyKPIs(sample, true);
    expect(all.scoredCount).toBe(4);
    expect(all.avgRMSE).toBeCloseTo(45, 6);
    expect(all.avgClarkeA).toBeCloseTo(56.25, 6);
  });

  it('returns zeroed KPIs when no verified cases exist instead of leaking excluded cases', () => {
    const onlyExcluded = [sample[2], sample[3]];
    const kpis = computeCaseStudyKPIs(onlyExcluded, false);
    expect(kpis.scoredCount).toBe(0);
    expect(kpis.avgRMSE).toBe(0);
    expect(kpis.excludedCount).toBe(2);
  });
});
