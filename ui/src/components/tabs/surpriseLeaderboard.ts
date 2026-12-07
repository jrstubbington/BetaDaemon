import type { FoodSurpriseEntry } from '../../types';
import { getNovaMeta, getNutriscoreMeta, type FoodQualityBadgeMeta } from '../FoodLibrary/giTiers';

/**
 * Pure view-model for one Model Surprise Leaderboard row.
 *
 * Both layouts (desktop 5-column table, mobile stacked cards) render from
 * this so formatting, threshold colors, and badge lookups stay in one place.
 */

/** Signed one-decimal readout shared by surprise/residual values ("+3.4" / "-2.0"). */
export const formatSignedMgdl = (val: number): string =>
  val > 0 ? `+${val.toFixed(1)}` : val.toFixed(1);

/** Threshold color: red = hits harder than modeled, blue = slower/lighter, green = aligned. */
export const surpriseColorFor = (meanSurpriseMgdl: number): string =>
  meanSurpriseMgdl >= 10 ? '#ef4444' : meanSurpriseMgdl <= -10 ? '#0ea5e9' : '#10b981';

export interface SurpriseRowViewModel {
  foodId: number;
  foodName: string;
  brand?: string;
  /** Raw log count; the desktop table renders the "(low n)" hint separately. */
  sampleCount: number;
  lowSample: boolean;
  /** Combined log readout for the mobile card ("12" or "12 (low n)"). */
  logsLabel: string;
  /** Signed mean surprise with units ("+14.2 mg/dL"). */
  surpriseLabel: string;
  surpriseColor: string;
  /** Spread readout under the surprise value ("RMSE 18.3 · 45 pts"). */
  rmseLabel: string;
  /** Saturated fat ("3.2g") or an em dash when unknown (never "0.0g"). */
  satFatLabel: string;
  novaPill: FoodQualityBadgeMeta | null;
  nutriscorePill: FoodQualityBadgeMeta | null;
}

export const surpriseRowViewModel = (row: FoodSurpriseEntry): SurpriseRowViewModel => ({
  foodId: row.food_id,
  foodName: row.food_name,
  brand: row.brand,
  sampleCount: row.sample_count,
  lowSample: row.low_sample,
  logsLabel: row.low_sample ? `${row.sample_count} (low n)` : `${row.sample_count}`,
  surpriseLabel: `${formatSignedMgdl(row.mean_surprise_mgdl)} mg/dL`,
  surpriseColor: surpriseColorFor(row.mean_surprise_mgdl),
  rmseLabel: `RMSE ${row.rmse_mgdl.toFixed(1)} · ${row.observation_count} pts`,
  satFatLabel: row.saturated_fat_g != null ? `${row.saturated_fat_g.toFixed(1)}g` : '—',
  novaPill: getNovaMeta(row.nova_group),
  nutriscorePill: getNutriscoreMeta(row.nutriscore_grade),
});
