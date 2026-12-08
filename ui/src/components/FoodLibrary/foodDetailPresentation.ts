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

export const needsIngredientsScan = (ingredientsText?: string | null): boolean =>
  !(ingredientsText ?? '').trim();

export const hasFoodMatrix = (food: {
  solid_lag_min?: number | null;
  matrix_coupling?: number | null;
  viscosity?: number | null;
}): boolean =>
  typeof food.solid_lag_min === 'number' &&
  Number.isFinite(food.solid_lag_min) &&
  typeof food.matrix_coupling === 'number' &&
  Number.isFinite(food.matrix_coupling) &&
  typeof food.viscosity === 'number' &&
  Number.isFinite(food.viscosity);

export const formatFoodMatrixSource = (
  source?: string | null
): { short: string; full: string } => {
  switch ((source ?? '').trim().toLowerCase()) {
    case 'llm_scan':
      return { short: 'LLM · Scan', full: 'LLM enriched from scanned ingredients' };
    case 'llm_off':
      return { short: 'LLM · OFF', full: 'LLM enriched from Open Food Facts / USDA data' };
    case 'llm_name_only':
      return { short: 'LLM · Name', full: 'LLM enriched from food name & macros' };
    case 'manual':
      return { short: 'Manual', full: 'Manually set food matrix' };
    case 'mixed':
      return { short: 'Mixed', full: 'Combined meal snapshot sources' };
    default:
      return { short: 'Unset', full: 'Not yet enriched' };
  }
};
