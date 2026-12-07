/**
 * X-axis tick selection for the AGP (Ambulatory Glucose Profile) chart.
 *
 * The chart data is one row per 5-minute bucket (288 rows for a full day),
 * each labeled "HH:MM" by the backend. Desktop keeps the historical density
 * of one tick every 24 buckets (2 hours); narrow viewports (< 640px) thin the
 * axis to 6-hour boundaries so "00:00"-style labels never collide at 375px.
 *
 * Selecting an explicit tick array — rather than hiding labels with CSS —
 * means Recharts never renders the skipped labels at all, so nothing is
 * merely clipped.
 */

/** Desktop density: one tick every 24 five-minute buckets (every 2 hours). */
export const AGP_DESKTOP_TICK_BUCKET_STEP = 24;

/**
 * Mobile density: 6-hour boundary labels. "24:00" is included so a future
 * axis that ends on a midnight bucket keeps its closing tick.
 */
export const AGP_MOBILE_TICK_LABELS = ['00:00', '06:00', '12:00', '18:00', '24:00'] as const;

/**
 * Returns the X-axis tick labels to render for the current viewport.
 *
 * @param isMobileViewport true below the app-wide 640px mobile breakpoint.
 * @param labels every chart row's time label, in bucket order.
 */
export const agpTicksForViewport = (isMobileViewport: boolean, labels: string[]): string[] => {
  if (isMobileViewport) {
    const mobileTicks: readonly string[] = AGP_MOBILE_TICK_LABELS;
    return labels.filter((label) => mobileTicks.includes(label));
  }
  return labels.filter((_, index) => index % AGP_DESKTOP_TICK_BUCKET_STEP === 0);
};
