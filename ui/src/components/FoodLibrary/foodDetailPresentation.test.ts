import { describe, expect, it } from 'vitest';
import {
  formatFoodMatrixSource,
  hasFoodMatrix,
  needsIngredientsScan,
  opensDetailSheetOnSelect,
  shouldRenderDetailSheet,
  shouldRenderInlineInspector,
  type FoodDetailPresentationState,
} from './foodDetailPresentation';

const state = (
  overrides: Partial<FoodDetailPresentationState> = {}
): FoodDetailPresentationState => ({
  isMobileViewport: false,
  hasSelectedFood: true,
  isSheetOpen: false,
  ...overrides,
});

describe('opensDetailSheetOnSelect', () => {
  it('opens the sheet for selections on mobile only', () => {
    expect(opensDetailSheetOnSelect(true)).toBe(true);
    expect(opensDetailSheetOnSelect(false)).toBe(false);
  });
});

describe('shouldRenderDetailSheet', () => {
  it('requires mobile viewport, a live selection, and an open flag', () => {
    expect(
      shouldRenderDetailSheet(state({ isMobileViewport: true, isSheetOpen: true }))
    ).toBe(true);

    // Desktop never shows the overlay, even with a selection and open flag.
    expect(shouldRenderDetailSheet(state({ isSheetOpen: true }))).toBe(false);

    // Mobile without a user-opened sheet (e.g. auto-snapped selection).
    expect(shouldRenderDetailSheet(state({ isMobileViewport: true }))).toBe(false);

    // Sheet flag set but the selection disappeared (e.g. filters cleared).
    expect(
      shouldRenderDetailSheet(
        state({ isMobileViewport: true, isSheetOpen: true, hasSelectedFood: false })
      )
    ).toBe(false);
  });
});

describe('shouldRenderInlineInspector', () => {
  it('renders the inline pane on desktop only', () => {
    expect(shouldRenderInlineInspector(state())).toBe(true);
    expect(
      shouldRenderInlineInspector(state({ isMobileViewport: true }))
    ).toBe(false);
  });
});

describe('food matrix presentation helpers', () => {
  it('detects missing or whitespace-only ingredients', () => {
    expect(needsIngredientsScan(undefined)).toBe(true);
    expect(needsIngredientsScan('')).toBe(true);
    expect(needsIngredientsScan('   \n  ')).toBe(true);
    expect(needsIngredientsScan('Enriched flour, cheese')).toBe(false);
  });

  it('requires all three finite numeric matrix descriptors', () => {
    expect(
      hasFoodMatrix({ solid_lag_min: 30, matrix_coupling: 0.85, viscosity: 0.5 })
    ).toBe(true);
    expect(
      hasFoodMatrix({ solid_lag_min: 0, matrix_coupling: 0, viscosity: 0 })
    ).toBe(true);
    expect(
      hasFoodMatrix({ solid_lag_min: null, matrix_coupling: 0.85, viscosity: 0.5 })
    ).toBe(false);
  });

  it('formats provenance labels cleanly', () => {
    expect(formatFoodMatrixSource('llm_scan').short).toBe('LLM · Scan');
    expect(formatFoodMatrixSource('llm_off').short).toBe('LLM · OFF');
    expect(formatFoodMatrixSource('llm_name_only').short).toBe('LLM · Name');
    expect(formatFoodMatrixSource('manual').short).toBe('Manual');
    expect(formatFoodMatrixSource('').short).toBe('Unset');
  });
});
