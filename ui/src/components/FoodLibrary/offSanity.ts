import type { OFFSanityIssue } from '../../types';

/**
 * Concise, user-facing descriptions for the backend's Open Food Facts
 * sanity-gate issue codes. Unknown codes fall back to the server-provided
 * detail text, then the raw code — new backend checks stay readable even
 * before the UI learns their codes.
 */
export function describeSanityIssue(issue: OFFSanityIssue): string {
  switch (issue.code) {
    case 'barcode_not_found':
      return 'Barcode not found in Open Food Facts or USDA FDC.';
    case 'missing_serving_size':
      return 'Serving size is missing or invalid.';
    case 'sugars_exceed_carbs':
      return 'Sugars exceed total carbohydrates.';
    case 'fiber_exceeds_carbs':
      return 'Fiber exceeds total carbohydrates.';
    case 'saturated_fat_exceeds_fat':
      return 'Saturated fat exceeds total fat.';
    case 'suspicious_zero_macros':
      return 'Calories reported with zero carbs, protein, and fat.';
    case 'atwater_drift':
      return 'Calories do not match the macronutrient totals (Atwater check).';
    default:
      return issue.detail?.trim() || issue.code;
  }
}

/** Joins issue descriptions into one readable, space-separated summary. */
export function sanityIssuesSummary(issues: OFFSanityIssue[]): string {
  return issues.map(describeSanityIssue).join(' ');
}
