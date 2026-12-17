// @vitest-environment jsdom
import React, { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import QuickEstimateBar, { type AppliedMealEstimate } from './QuickEstimateBar';
import * as api from '../../api';
import type { FoodItem, MealEstimateResponse } from '../../types';

function setInputValue(input: HTMLInputElement, value: string) {
  const nativeSetter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set;
  nativeSetter?.call(input, value);
  input.dispatchEvent(new Event('input', { bubbles: true }));
}

describe('QuickEstimateBar', () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement('div');
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    container.remove();
    vi.restoreAllMocks();
  });

  it('renders separate Camera (capture="environment") and Gallery (no capture) file inputs', async () => {
    await act(async () => {
      root.render(React.createElement(QuickEstimateBar, {}));
    });

    const cameraInput = container.querySelector('input[aria-label="Take plate photo"]') as HTMLInputElement;
    const galleryInput = container.querySelector('input[aria-label="Choose photo from gallery"]') as HTMLInputElement;

    expect(cameraInput).toBeTruthy();
    expect(cameraInput.type).toBe('file');
    expect(cameraInput.accept).toBe('image/*');
    expect(cameraInput.getAttribute('capture')).toBe('environment');

    expect(galleryInput).toBeTruthy();
    expect(galleryInput.type).toBe('file');
    expect(galleryInput.accept).toBe('image/*');
    expect(galleryInput.hasAttribute('capture')).toBe(false);
  });

  it('estimates meal from text, lets user tweak line items, and applies with ai_estimate confidence', async () => {
    const mockResp: MealEstimateResponse = {
      meal_name: 'Turkey Sandwich & Chips',
      components: [
        {
          name: 'Sourdough Bread',
          portion_desc: '2 slices',
          carbs_g: 36,
          fat_g: 1.5,
          protein_g: 7,
          fiber_g: 2,
          source_tool: 'search_usda',
        },
        {
          name: 'Kettle Chips',
          portion_desc: '1 oz bag',
          carbs_g: 15,
          fat_g: 9,
          protein_g: 2,
          fiber_g: 1.5,
          source_tool: 'search_open_food_facts',
        },
      ],
      totals: { carbs_g: 51, fat_g: 10.5, protein_g: 9, fiber_g: 3.5 },
      confidence: 'Standard deli slices + 1oz snack bag',
      source_confidence: 'ai_estimate',
      model: 'google/gemini-3.8-flash',
      tool_calls_made: 2,
    };

    const estimateSpy = vi.spyOn(api, 'estimateMeal').mockResolvedValue(mockResp);
    const onApply = vi.fn<(est: AppliedMealEstimate) => void>();

    await act(async () => {
      root.render(React.createElement(QuickEstimateBar, { onApplyEstimate: onApply }));
    });

    const textInput = container.querySelector('input[aria-label="Quick Estimate meal description"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(textInput, 'turkey sandwich and chips');
    });

    const estimateBtn = Array.from(container.querySelectorAll('button')).find(
      (b) => b.textContent?.trim() === 'Estimate',
    ) as HTMLButtonElement;
    expect(estimateBtn.disabled).toBe(false);

    await act(async () => {
      estimateBtn.click();
    });

    expect(estimateSpy).toHaveBeenCalledWith({ text: 'turkey sandwich and chips' });
    expect(container.textContent).toContain('Turkey Sandwich & Chips');
    expect(container.textContent).toContain('51g C');

    const breadCarbsInput = container.querySelector('input[aria-label="Sourdough Bread carbs g"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(breadCarbsInput, '40');
    });

    expect(container.textContent).toContain('55g C');

    const applyBtn = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Use Estimate in Meal Form'),
    ) as HTMLButtonElement;
    await act(async () => {
      applyBtn.click();
    });

    expect(onApply).toHaveBeenCalledTimes(1);
    expect(onApply).toHaveBeenCalledWith({
      name: 'Turkey Sandwich & Chips',
      carbs_g: 55,
      fat_g: 10.5,
      protein_g: 9,
      fiber_g: 3.5,
      sugar_g: 0,
      source_confidence: 'ai_estimate',
    });
  });

  it('normalizes macros per unit when divisor > 1 and saves to Food Library via createFood', async () => {
    const mockResp: MealEstimateResponse = {
      meal_name: 'Two Bakery Cookies',
      components: [
        {
          name: 'Chocolate Chip Cookie',
          portion_desc: '2 large cookies',
          carbs_g: 64,
          fat_g: 28,
          protein_g: 6,
          fiber_g: 2,
          source_tool: 'search_usda',
        },
      ],
      totals: { carbs_g: 64, fat_g: 28, protein_g: 6, fiber_g: 2 },
      confidence: 'Estimated 2 cookies',
      source_confidence: 'ai_estimate',
      model: 'google/gemini-3.8-flash',
      tool_calls_made: 1,
    };

    const createdFood: FoodItem = {
      id: 99,
      name: 'Bakery Cookie',
      category: 'Quick Estimate',
      serving_desc: '1 cookie',
      carbs_g: 32,
      fat_g: 14,
      protein_g: 3,
      sugar_g: 0,
      fiber_g: 1,
      gi_tier: 'medium',
      glycemic_index: 55,
      caffeine_mg: 0,
      alcohol_grams: 0,
      physical_form: 'solid',
      serving_count: 1,
      serving_unit: 'cookie',
      portions: [],
    };

    vi.spyOn(api, 'estimateMeal').mockResolvedValue(mockResp);
    const createFoodSpy = vi.spyOn(api, 'createFood').mockResolvedValue(createdFood);
    const onFoodSaved = vi.fn<(food: FoodItem) => void>();

    await act(async () => {
      root.render(React.createElement(QuickEstimateBar, { onFoodSaved }));
    });

    const textInput = container.querySelector('input[aria-label="Quick Estimate meal description"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(textInput, '2 bakery cookies');
    });

    const estimateBtn = Array.from(container.querySelectorAll('button')).find(
      (b) => b.textContent?.trim() === 'Estimate',
    ) as HTMLButtonElement;
    await act(async () => {
      estimateBtn.click();
    });

    const nameInput = container.querySelector('input[aria-label="Food Library item name"]') as HTMLInputElement;
    const divisorInput = container.querySelector('input[aria-label="Items or servings in estimate"]') as HTMLInputElement;
    const unitInput = container.querySelector('input[aria-label="Per-unit serving label"]') as HTMLInputElement;

    await act(async () => {
      setInputValue(nameInput, 'Bakery Cookie');
      setInputValue(divisorInput, '2');
      setInputValue(unitInput, 'cookie');
    });

    expect(container.textContent).toContain('Per 1 cookie: 32g C · 14g F · 3g P · 1g Fib');

    const saveBtn = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Save to Food Library'),
    ) as HTMLButtonElement;
    await act(async () => {
      saveBtn.click();
    });

    expect(createFoodSpy).toHaveBeenCalledTimes(1);
    expect(createFoodSpy).toHaveBeenCalledWith({
      name: 'Bakery Cookie',
      category: 'Quick Estimate',
      serving_desc: '1 cookie',
      serving_count: 1,
      serving_unit: 'cookie',
      carbs_g: 32,
      fat_g: 14,
      protein_g: 3,
      sugar_g: 0,
      fiber_g: 1,
      gi_tier: 'medium',
      glycemic_index: 55,
      source: 'vlm_scan',
    });
    expect(onFoodSaved).toHaveBeenCalledWith(createdFood);
    expect(container.textContent).toContain('Saved “Bakery Cookie” to Food Library.');
  });
});
