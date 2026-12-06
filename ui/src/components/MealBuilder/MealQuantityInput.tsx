import React, { useMemo, useState } from 'react';
import { X } from 'lucide-react';
import type { FoodItem } from '../../types';
import {
  formatMultiplierHint,
  getMealUnitOptions,
  resolveQuantityToMultiplier,
} from '../../utils/mealQuantity';

interface MealQuantityInputProps {
  /** Stable row identifier (used for accessible label wiring). */
  rowId: string;
  food: FoodItem;
  /** Raw quantity-expression text; kept verbatim while typing. */
  quantity: string;
  /** Selected unit key: 'servings' | 'g' | 'count' | 'portion:<id>'. */
  unit: string;
  /** Row-level resolution error from the parent (unit unavailable, etc.). */
  error?: string | null;
  onQuantityChange: (rowId: string, quantity: string) => void;
  onUnitChange: (rowId: string, unit: string) => void;
  onRemove: (rowId: string) => void;
}

/**
 * One Meal Builder row: a controlled text quantity (accepts arithmetic like
 * 16/6 or (2+1)/3), a labeled unit dropdown, a resolved "= 2.67x" hint with
 * per-row scaled macros, and a remove control.
 *
 * The raw text is never rewritten or cleared while typing; resolution is a
 * pure derivation on every render, and the committed hint is refreshed on
 * blur/Enter. Unit switching (handled by the parent via
 * convertQuantityForUnitSwitch) preserves the physical amount.
 */
const MealQuantityInput: React.FC<MealQuantityInputProps> = ({
  rowId,
  food,
  quantity,
  unit,
  error,
  onQuantityChange,
  onUnitChange,
  onRemove,
}) => {
  // The committed-hint tick: bumped on blur/Enter so the "= 2.67x" hint is
  // (re)confirmed precisely when the user resolves their entry. Raw text and
  // live totals are untouched — nothing is cleared mid-typing.
  const [commitTick, setCommitTick] = useState(0);

  const options = useMemo(() => getMealUnitOptions(food), [food]);
  const selected = options.find((o) => o.key === unit) ?? null;
  const resolution = useMemo(
    () => resolveQuantityToMultiplier(food, quantity, unit),
    [food, quantity, unit],
  );

  const multiplier = resolution?.multiplier ?? null;
  const invalid = multiplier === null;
  const isPlainServingsNumber =
    unit === 'servings' && quantity.trim() !== '' && Number.isFinite(Number(quantity));

  const rowMacros = useMemo(() => {
    if (multiplier === null) return null;
    const round = (v: number) => Math.round(v * 10) / 10;
    return {
      carbs: round(food.carbs_g * multiplier),
      fat: round(food.fat_g * multiplier),
      protein: round(food.protein_g * multiplier),
      fiber: round(food.fiber_g * multiplier),
    };
  }, [food, multiplier]);

  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault(); // never submit the surrounding meal form
      setCommitTick((t) => t + 1);
    }
  };

  const unitSelectId = `meal-unit-${rowId}`;
  const qtyInputId = `meal-qty-${rowId}`;
  const errorId = `meal-qty-error-${rowId}`;

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', minWidth: 0, flex: 1 }}>
      <div style={{ display: 'flex', gap: '0.45rem', alignItems: 'center', minWidth: 0 }}>
        <span
          style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', color: 'var(--text-main)', fontSize: '0.85rem' }}
          title={`${food.name}${food.serving_desc ? ` — ${food.serving_desc}` : ''}`}
        >
          {food.name}
        </span>
        <input
          id={qtyInputId}
          type="text"
          inputMode="decimal"
          autoComplete="off"
          spellCheck={false}
          aria-label={`Quantity for ${food.name}`}
          aria-invalid={invalid}
          aria-describedby={invalid && error ? errorId : undefined}
          value={quantity}
          onChange={(e) => onQuantityChange(rowId, e.target.value)}
          onBlur={() => setCommitTick((t) => t + 1)}
          onKeyDown={handleKeyDown}
          placeholder="e.g. 1/2"
          style={{
            width: '76px',
            flexShrink: 0,
            padding: '4px 6px',
            boxSizing: 'border-box',
            borderRadius: '6px',
            border: `1px solid ${invalid ? 'var(--status-crit-border, #ef4444)' : 'var(--border-subtle)'}`,
            background: 'var(--bg-surface)',
            color: 'var(--text-main)',
            fontFamily: 'inherit',
          }}
        />
        <label
          htmlFor={unitSelectId}
          style={{ position: 'absolute', width: '1px', height: '1px', overflow: 'hidden', clip: 'rect(0 0 0 0)', whiteSpace: 'nowrap' }}
        >
          Unit for {food.name}
        </label>
        <select
          id={unitSelectId}
          value={selected ? unit : ''}
          onChange={(e) => onUnitChange(rowId, e.target.value)}
          disabled={options.length === 0}
          style={{
            flexShrink: 0,
            maxWidth: '110px',
            padding: '4px 4px',
            borderRadius: '6px',
            border: '1px solid var(--border-subtle)',
            background: 'var(--bg-surface)',
            color: 'var(--text-main)',
            fontSize: '0.8rem',
          }}
        >
          {!selected && <option value="">— pick unit —</option>}
          {options.map((o) => (
            <option key={o.key} value={o.key}>{o.label}</option>
          ))}
        </select>
        <button
          type="button"
          onClick={() => onRemove(rowId)}
          aria-label={`Remove ${food.name} from meal`}
          style={{ background: 'none', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', flexShrink: 0, display: 'inline-flex', padding: '2px' }}
        >
          <X size={13} />
        </button>
      </div>
      <div
        aria-live="polite"
        style={{ fontSize: '0.72rem', lineHeight: 1.35, minHeight: '0.95rem', color: 'var(--text-muted)', paddingLeft: '2px' }}
        data-commit-tick={commitTick}
      >
        {error ? (
          <span id={errorId} style={{ color: 'var(--status-crit-text, #ef4444)' }}>{error}</span>
        ) : invalid ? (
          quantity.trim() === '' ? (
            <span>Enter a quantity — fractions like 1/2 or (2+1)/3 work here.</span>
          ) : (
            <span style={{ color: 'var(--status-warn-text, #f59e0b)' }}>
              Invalid quantity — use 1/2, 0.75, or (2+1)/3.
            </span>
          )
        ) : (
          <span className="tabular-nums" style={{ display: 'inline-flex', gap: '0.55rem', flexWrap: 'wrap' }}>
            {!isPlainServingsNumber && (
              <span style={{ color: 'var(--accent-primary)' }}>{formatMultiplierHint(multiplier)}</span>
            )}
            {rowMacros && (
              <span>
                C {rowMacros.carbs}g · P {rowMacros.protein}g · F {rowMacros.fat}g
                {rowMacros.fiber > 0 ? ` · Fib ${rowMacros.fiber}g` : ''}
              </span>
            )}
          </span>
        )}
      </div>
    </div>
  );
};

export default MealQuantityInput;
