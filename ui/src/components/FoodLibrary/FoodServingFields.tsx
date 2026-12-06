import React, { useState } from 'react';
import { ChevronDown, ChevronRight, Plus, RotateCcw, Trash2 } from 'lucide-react';
import { evaluateQuantityExpression } from '../../utils/quantityExpression';
import {
  applyAutoMultipliers,
  createPortionDraft,
  type PortionDraft,
} from './foodServingForm';

/**
 * Shared serving-metadata / named-portions editor used by both food editors
 * (ScanAddFoodModal and FoodLibraryModal). It owns no food list and makes no
 * network requests; each modal owns its draft state (built from the pure
 * helpers in foodServingForm.ts) and renders this component.
 *
 * Behavior contracts live with the helpers in foodServingForm.ts; this
 * component adds the UI: optional Serving Count / Serving Unit inputs, a
 * collapsible Named Portions section with Label / optional Weight (g) /
 * Multiplier rows, auto-vs-manual multiplier indication, a "use weight ratio"
 * reset control, and add/remove row controls.
 */

const inputStyle: React.CSSProperties = {
  width: '100%',
  padding: '0.45rem 0.55rem',
  borderRadius: '6px',
  border: '1px solid var(--border-color)',
  background: 'var(--bg-secondary)',
  color: 'var(--text-main)',
  boxSizing: 'border-box',
};

interface FoodServingFieldsProps {
  servingCount: string;
  servingUnit: string;
  onServingCountChange: (v: string) => void;
  onServingUnitChange: (v: string) => void;
  /** Base serving-weight text from the parent form (drives auto multipliers). */
  baseWeightText: string;
  portions: PortionDraft[];
  onPortionsChange: (portions: PortionDraft[]) => void;
  /** Validation error surfaced by the parent on a failed save. */
  error?: string | null;
}

const FoodServingFields: React.FC<FoodServingFieldsProps> = ({
  servingCount,
  servingUnit,
  onServingCountChange,
  onServingUnitChange,
  baseWeightText,
  portions,
  onPortionsChange,
  error,
}) => {
  const [userOpened, setUserOpened] = useState(false);
  // A validation error forces the section open so the offending row is
  // visible; derived here instead of an effect to avoid cascading renders.
  const open = userOpened || error != null;

  const updateRow = (key: string, patch: Partial<PortionDraft>) => {
    onPortionsChange(portions.map((p) => (p.key === key ? { ...p, ...patch } : p)));
  };

  const handleWeightChange = (key: string, weightText: string) => {
    const next = portions.map((p) => (p.key === key ? { ...p, weightText } : p));
    onPortionsChange(applyAutoMultipliers(next, baseWeightText));
  };

  const handleMultiplierChange = (key: string, multiplierText: string) => {
    // Typing always wins, even if the value equals the current ratio.
    updateRow(key, { multiplierText, multiplierMode: 'manual' });
  };

  const returnToAuto = (key: string) => {
    const next = portions.map((p) => (p.key === key ? { ...p, multiplierMode: 'auto' as const } : p));
    onPortionsChange(applyAutoMultipliers(next, baseWeightText));
  };

  const removeRow = (key: string) => {
    onPortionsChange(portions.filter((p) => p.key !== key));
  };

  const addRow = () => {
    onPortionsChange([...portions, createPortionDraft()]);
    setUserOpened(true);
  };

  const baseWeight = evaluateQuantityExpression(baseWeightText);

  return (
    <div style={{ display: 'grid', gap: '0.75rem' }}>
      <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '0.75rem' }}>
        <div className="input-group">
          <label>Serving Count (optional)</label>
          <input
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={servingCount}
            onChange={(e) => onServingCountChange(e.target.value)}
            placeholder="e.g. 6"
          />
        </div>
        <div className="input-group">
          <label>Serving Unit (optional)</label>
          <input
            type="text"
            value={servingUnit}
            onChange={(e) => onServingUnitChange(e.target.value)}
            placeholder="e.g. rolls"
          />
        </div>
      </div>
      <div style={{ fontSize: '0.72rem', color: 'var(--text-muted)', lineHeight: 1.4, marginTop: '-0.35rem' }}>
        One base serving = count × unit (e.g. 6 rolls). Macros above always describe that whole serving —
        they are never divided by the count.
      </div>

      <div>
        <button
          type="button"
          onClick={() => setUserOpened((v) => !v)}
          aria-expanded={open}
          style={{
            display: 'flex', alignItems: 'center', gap: '0.4rem', width: '100%',
            background: 'var(--bg-secondary)', border: '1px solid var(--border-color)',
            borderRadius: '6px', padding: '0.5rem 0.65rem', cursor: 'pointer',
            color: 'var(--text-main)', fontSize: '0.82rem', fontWeight: 600,
          }}
        >
          {open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
          <span>Named Portions — optional</span>
          <span style={{ marginLeft: 'auto', fontSize: '0.72rem', fontWeight: 500, color: 'var(--text-muted)' }}>
            {portions.length} row{portions.length === 1 ? '' : 's'}
          </span>
        </button>

        {open && (
          <div style={{ display: 'grid', gap: '0.5rem', marginTop: '0.5rem' }}>
            <div style={{ fontSize: '0.72rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
              A named portion is a multiplier of the base serving (Small/Medium/Large are examples, not
              required). If you enter both weights, the multiplier auto-fills as portion weight ÷ serving
              weight — you can always type your own.
            </div>
            {portions.map((p) => {
              const autoAvailable = baseWeight !== null
                && p.weightText.trim() !== ''
                && evaluateQuantityExpression(p.weightText) !== null;
              return (
                <div
                  key={p.key}
                  style={{
                    display: 'grid', gridTemplateColumns: '1.2fr 0.8fr 0.8fr auto', gap: '0.4rem',
                    alignItems: 'center', padding: '0.45rem 0.5rem',
                    background: 'var(--bg-secondary)', border: '1px solid var(--border-subtle)',
                    borderRadius: '6px',
                  }}
                >
                  <input
                    type="text"
                    aria-label="Portion label"
                    value={p.label}
                    onChange={(e) => updateRow(p.key, { label: e.target.value })}
                    placeholder="e.g. Large"
                    style={inputStyle}
                  />
                  <input
                    type="text"
                    inputMode="decimal"
                    aria-label="Portion weight in grams (optional)"
                    value={p.weightText}
                    onChange={(e) => handleWeightChange(p.key, e.target.value)}
                    placeholder="Weight (g)"
                    style={inputStyle}
                  />
                  <input
                    type="text"
                    inputMode="decimal"
                    aria-label="Portion multiplier"
                    value={p.multiplierText}
                    onChange={(e) => handleMultiplierChange(p.key, e.target.value)}
                    placeholder="Multiplier"
                    title={p.multiplierMode === 'auto' ? 'Auto: portion weight ÷ serving weight' : 'Manual multiplier'}
                    style={{ ...inputStyle, borderColor: p.multiplierMode === 'auto' ? 'var(--accent-primary)' : 'var(--border-color)' }}
                  />
                  <div style={{ display: 'inline-flex', gap: '0.15rem', alignItems: 'center' }}>
                    {p.multiplierMode === 'manual' && autoAvailable && (
                      <button
                        type="button"
                        onClick={() => returnToAuto(p.key)}
                        title="Use weight ratio (portion weight ÷ serving weight)"
                        aria-label={`Use weight ratio for ${p.label || 'portion'}`}
                        style={{ background: 'none', border: 'none', color: 'var(--accent-primary)', cursor: 'pointer', padding: '2px', display: 'inline-flex' }}
                      >
                        <RotateCcw size={13} />
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => removeRow(p.key)}
                      aria-label={`Remove portion ${p.label || ''}`.trim()}
                      style={{ background: 'none', border: 'none', color: 'var(--status-crit-text, #ef4444)', cursor: 'pointer', padding: '2px', display: 'inline-flex' }}
                    >
                      <Trash2 size={13} />
                    </button>
                  </div>
                </div>
              );
            })}
            <button
              type="button"
              onClick={addRow}
              style={{
                display: 'inline-flex', alignItems: 'center', gap: '0.35rem', justifyContent: 'center',
                background: 'var(--bg-inset)', border: '1px dashed var(--border-color)',
                borderRadius: '6px', padding: '0.45rem', cursor: 'pointer',
                color: 'var(--text-main)', fontSize: '0.78rem', fontWeight: 600,
              }}
            >
              <Plus size={13} /> Add Portion
            </button>
            {error && (
              <div role="alert" style={{ color: 'var(--status-crit-text, #ef4444)', fontSize: '0.76rem', fontWeight: 600 }}>
                {error}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
};

export default FoodServingFields;
