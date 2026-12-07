/**
 * Pure decision helper for the mobile-only Context card collapse.
 *
 * The card is collapsible only when the feature is enabled AND the viewport is
 * below the 640px mobile breakpoint. With no explicit user override it
 * defaults to collapsed on mobile; on desktop (or when the feature is off) it
 * is always expanded, regardless of any stale override.
 */
export const resolveContextCollapsed = (
  collapsible: boolean,
  isMobileViewport: boolean,
  override: boolean | null
): boolean => (collapsible && isMobileViewport ? override ?? true : false);
