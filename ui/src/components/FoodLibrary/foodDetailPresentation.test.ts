import { describe, expect, it } from 'vitest';
import {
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
