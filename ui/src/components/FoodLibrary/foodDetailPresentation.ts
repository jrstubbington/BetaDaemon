/**
 * Pure presentation decisions for the Food Library detail panel.
 *
 * Desktop (>=640px) keeps the historical side-by-side layout: the detail
 * renders inline in the inspector pane next to the catalog. Mobile
 * (<640px) instead opens the detail as a dismissible bottom-sheet overlay,
 * so it never renders below the (up to 72-item) scrollable food list.
 */
export interface FoodDetailPresentationState {
  /** Viewport is below the 640px mobile breakpoint. */
  isMobileViewport: boolean;
  /** A food is currently selected (a detail can render). */
  hasSelectedFood: boolean;
  /** The user has requested the mobile detail sheet (row tap / save / pick). */
  isSheetOpen: boolean;
}

/**
 * Selecting a food (row tap, scan save, or existing-item pick) opens the
 * detail sheet overlay only on mobile; desktop keeps inline selection.
 */
export const opensDetailSheetOnSelect = (isMobileViewport: boolean): boolean =>
  isMobileViewport;

/**
 * The bottom sheet overlays the catalog only on mobile, only with a live
 * selection, and only while the user has it open.
 */
export const shouldRenderDetailSheet = (
  state: FoodDetailPresentationState
): boolean => state.isMobileViewport && state.hasSelectedFood && state.isSheetOpen;

/**
 * The inline inspector pane renders on desktop only; on mobile the sheet
 * replaces it so the detail never appears below the catalog list.
 */
export const shouldRenderInlineInspector = (
  state: FoodDetailPresentationState
): boolean => !state.isMobileViewport;
