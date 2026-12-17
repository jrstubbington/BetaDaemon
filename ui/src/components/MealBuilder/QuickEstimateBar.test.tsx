// @vitest-environment jsdom
import React, { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import QuickEstimateBar, { type AppliedMealEstimate } from './QuickEstimateBar';
import * as api from '../../api';
import type { MealEstimateResponse } from '../../types';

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
    expect(textInput).toBeTruthy();

    // Update text input using native setter so React controlled input fires onChange
    const nativeInputValueSetter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set;
    await act(async () => {
      nativeInputValueSetter?.call(textInput, 'turkey sandwich and chips');
      textInput.dispatchEvent(new Event('input', { bubbles: true }));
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

    // Tweak Sourdough Bread carbs from 36 -> 40
    const breadCarbsInput = container.querySelector('input[aria-label="Sourdough Bread carbs g"]') as HTMLInputElement;
    expect(breadCarbsInput).toBeTruthy();
    await act(async () => {
      nativeInputValueSetter?.call(breadCarbsInput, '40');
      breadCarbsInput.dispatchEvent(new Event('input', { bubbles: true }));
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
});
