import React, { useMemo, useRef, useState } from 'react';
import { BookmarkPlus, Camera, Check, Image as ImageIcon, Plus, Sparkles, Trash2, X } from 'lucide-react';
import { createFood, errorMessage, estimateMeal } from '../../api';
import type {
  FoodItem,
  MealEstimateComponent,
  MealEstimateResponse,
  MealSourceConfidence,
} from '../../types';
import {
  aggregateEstimateMetadata,
  buildMealNameFromEstimate,
  buildPerUnitFoodPayload,
  computeEstimateTotals,
  formatEstimateMacro,
  normalizeEstimatePerUnit,
  sourceToolLabel,
} from './quickEstimateHelpers';

export interface AppliedMealEstimate {
  name: string;
  carbs_g: number;
  fat_g: number;
  protein_g: number;
  fiber_g: number;
  sugar_g: number;
  caffeine_mg?: number;
  alcohol_grams?: number;
  glycemic_index?: number;
  solid_lag_min?: number | null;
  matrix_coupling?: number | null;
  viscosity?: number | null;
  matrix_source?: string;
  source_confidence: MealSourceConfidence;
}

interface QuickEstimateBarProps {
  onApplyEstimate?: (estimate: AppliedMealEstimate) => void;
  onFoodSaved?: (food: FoodItem) => Promise<void> | void;
}

const QuickEstimateBar: React.FC<QuickEstimateBarProps> = ({
  onApplyEstimate,
  onFoodSaved,
}) => {
  const [text, setText] = useState('');
  const [imageDataUrl, setImageDataUrl] = useState<string | null>(null);
  const [imageName, setImageName] = useState<string>('');
  const [isEstimating, setIsEstimating] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [estimate, setEstimate] = useState<MealEstimateResponse | null>(null);
  const [components, setComponents] = useState<MealEstimateComponent[]>([]);

  // Per-unit Food Library save controls
  const [saveFoodName, setSaveFoodName] = useState('');
  const [saveDivisor, setSaveDivisor] = useState('1');
  const [saveUnitLabel, setSaveUnitLabel] = useState('serving');
  const [isSavingFood, setIsSavingFood] = useState(false);
  const [saveFoodError, setSaveFoodError] = useState<string | null>(null);
  const [savedFoodName, setSavedFoodName] = useState<string | null>(null);

  const cameraInputRef = useRef<HTMLInputElement>(null);
  const galleryInputRef = useRef<HTMLInputElement>(null);

  const totals = useMemo(() => computeEstimateTotals(components), [components]);
  const estimateMeta = useMemo(
    () => aggregateEstimateMetadata(components, estimate),
    [components, estimate],
  );
  const parsedDivisor = useMemo(() => parseFloat(saveDivisor), [saveDivisor]);
  const divisorValid = Number.isFinite(parsedDivisor) && parsedDivisor > 0;
  const perUnitTotals = useMemo(
    () => normalizeEstimatePerUnit(totals, parsedDivisor),
    [totals, parsedDivisor],
  );
  const canEstimate = !isEstimating && (text.trim().length > 0 || Boolean(imageDataUrl));
  const canSaveToLibrary =
    !isSavingFood &&
    components.length > 0 &&
    saveFoodName.trim().length > 0 &&
    divisorValid;

  const handleFileChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    setError(null);
    const reader = new FileReader();
    reader.onload = () => {
      if (typeof reader.result === 'string') {
        setImageDataUrl(reader.result);
        setImageName(file.name);
      } else {
        setError('Could not read the selected image file.');
      }
    };
    reader.onerror = () => {
      setError('Failed to read the selected image file.');
    };
    reader.readAsDataURL(file);
    e.target.value = '';
  };

  const clearPhoto = () => {
    setImageDataUrl(null);
    setImageName('');
  };

  const runEstimate = async () => {
    if (!canEstimate) return;
    setIsEstimating(true);
    setError(null);
    setSaveFoodError(null);
    setSavedFoodName(null);
    try {
      const resp = await estimateMeal({
        ...(text.trim() ? { text: text.trim() } : {}),
        ...(imageDataUrl ? { image_base64: imageDataUrl } : {}),
      });
      const nextComponents = Array.isArray(resp.components) ? resp.components : [];
      setEstimate(resp);
      setComponents(nextComponents);
      setSaveFoodName(buildMealNameFromEstimate(resp, nextComponents, text));
      setSaveDivisor('1');
      setSaveUnitLabel('serving');
    } catch (err: unknown) {
      setError(errorMessage(err, 'Quick Estimate failed'));
    } finally {
      setIsEstimating(false);
    }
  };

  const handleTextKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      e.stopPropagation();
      void runEstimate();
    }
  };

  const updateComponentField = (
    idx: number,
    field: keyof MealEstimateComponent,
    rawVal: string,
  ) => {
    setSavedFoodName(null);
    setComponents((prev) =>
      prev.map((item, i) => {
        if (i !== idx) return item;
        if (field === 'name' || field === 'portion_desc' || field === 'source_tool') {
          return { ...item, [field]: rawVal };
        }
        const parsed = parseFloat(rawVal);
        const safe = Number.isFinite(parsed) && parsed >= 0 ? parsed : 0;
        return { ...item, [field]: safe };
      }),
    );
  };

  const removeComponent = (idx: number) => {
    setSavedFoodName(null);
    setComponents((prev) => prev.filter((_, i) => i !== idx));
  };

  const addCustomComponent = () => {
    setSavedFoodName(null);
    setComponents((prev) => [
      ...prev,
      {
        name: 'Extra item',
        portion_desc: '1 serving',
        carbs_g: 0,
        sugar_g: 0,
        fat_g: 0,
        protein_g: 0,
        fiber_g: 0,
        source_tool: 'ai_estimate',
      },
    ]);
  };

  const clearEstimate = () => {
    setEstimate(null);
    setComponents([]);
    setError(null);
    setSaveFoodName('');
    setSaveDivisor('1');
    setSaveUnitLabel('serving');
    setSaveFoodError(null);
    setSavedFoodName(null);
  };

  const handleApply = () => {
    if (!estimate || components.length === 0 || !onApplyEstimate) return;
    const hasMatrix =
      estimateMeta.solid_lag_min !== null &&
      estimateMeta.matrix_coupling !== null &&
      estimateMeta.viscosity !== null;
    onApplyEstimate({
      name: saveFoodName.trim() || buildMealNameFromEstimate(estimate, components, text),
      carbs_g: totals.carbs_g,
      fat_g: totals.fat_g,
      protein_g: totals.protein_g,
      fiber_g: totals.fiber_g,
      sugar_g: totals.sugar_g,
      caffeine_mg: totals.caffeine_mg ?? 0,
      alcohol_grams: totals.alcohol_grams ?? 0,
      glycemic_index: estimateMeta.glycemic_index,
      ...(hasMatrix
        ? {
            solid_lag_min: estimateMeta.solid_lag_min,
            matrix_coupling: estimateMeta.matrix_coupling,
            viscosity: estimateMeta.viscosity,
            matrix_source: estimateMeta.matrix_source,
          }
        : {}),
      source_confidence: 'ai_estimate',
    });
    clearEstimate();
    setText('');
    clearPhoto();
  };

  const handleSaveToFoodLibrary = async () => {
    if (!canSaveToLibrary) return;
    setIsSavingFood(true);
    setSaveFoodError(null);
    setSavedFoodName(null);
    try {
      const payload = buildPerUnitFoodPayload(
        saveFoodName,
        totals,
        parsedDivisor,
        saveUnitLabel,
        estimateMeta,
      );
      const created = await createFood(payload);
      setSavedFoodName(created?.name || payload.name);
      if (onFoodSaved && created) {
        await onFoodSaved(created);
      }
    } catch (err: unknown) {
      setSaveFoodError(errorMessage(err, 'Failed to save item to Food Library'));
    } finally {
      setIsSavingFood(false);
    }
  };

  const effectiveUnit = saveUnitLabel.trim() || 'serving';

  return (
    <div
      className="inset-panel quick-estimate-card"
      role="region"
      aria-label="Quick Estimate (Photo / Text)"
    >
      <div className="quick-estimate-header">
        <span className="quick-estimate-title">
          <Sparkles size={13} /> Quick Estimate (Photo / Text)
        </span>
        <span className="quick-estimate-badge">AI · Excluded from calibration</span>
      </div>

      <div className="quick-estimate-input-row">
        <input
          type="text"
          className="quick-estimate-text"
          aria-label="Quick Estimate meal description"
          placeholder="e.g. 2 chocolate chip cookies, or chicken bowl"
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={handleTextKeyDown}
          disabled={isEstimating}
        />
        <input
          ref={cameraInputRef}
          type="file"
          accept="image/*"
          capture="environment"
          aria-label="Take plate photo"
          style={{ display: 'none' }}
          onChange={handleFileChange}
        />
        <input
          ref={galleryInputRef}
          type="file"
          accept="image/*"
          aria-label="Choose photo from gallery"
          style={{ display: 'none' }}
          onChange={handleFileChange}
        />
        <div className="quick-estimate-photo-triggers">
          <button
            type="button"
            className="btn-ghost quick-estimate-photo-btn"
            onClick={() => cameraInputRef.current?.click()}
            disabled={isEstimating}
            title="Take photo with camera"
            aria-label="Take photo with camera"
          >
            <Camera size={15} />
            <span>Camera</span>
          </button>
          <button
            type="button"
            className="btn-ghost quick-estimate-gallery-btn"
            onClick={() => galleryInputRef.current?.click()}
            disabled={isEstimating}
            title="Pick photo from gallery"
            aria-label="Pick photo from gallery"
          >
            <ImageIcon size={15} />
            <span>Gallery</span>
          </button>
          <button
            type="button"
            className="btn-secondary quick-estimate-submit-btn"
            disabled={!canEstimate}
            onClick={() => void runEstimate()}
          >
            {isEstimating ? 'Estimating...' : 'Estimate'}
          </button>
        </div>
      </div>

      {imageDataUrl && (
        <div className="quick-estimate-photo-preview">
          <img src={imageDataUrl} alt="Plate preview" className="quick-estimate-thumb" />
          <span className="quick-estimate-photo-name">{imageName || 'Plate photo attached'}</span>
          <button
            type="button"
            className="btn-ghost quick-estimate-clear-photo"
            onClick={clearPhoto}
            aria-label="Remove attached photo"
          >
            <X size={13} />
          </button>
        </div>
      )}

      {error && (
        <div className="quick-estimate-error" role="alert">
          {error}
        </div>
      )}

      {estimate && (
        <div className="quick-estimate-results">
          <div className="quick-estimate-results-top">
            <div>
              <div className="quick-estimate-meal-title">
                {buildMealNameFromEstimate(estimate, components, text)}
              </div>
              {estimate.confidence && (
                <div className="quick-estimate-confidence-note">{estimate.confidence}</div>
              )}
            </div>
            <button
              type="button"
              className="btn-ghost"
              onClick={clearEstimate}
              aria-label="Dismiss estimate"
              style={{ padding: '0.2rem 0.4rem', flexShrink: 0 }}
            >
              <X size={14} />
            </button>
          </div>

          <div className="quick-estimate-items">
            {components.map((item, idx) => (
              <div key={idx} className="quick-estimate-item">
                <div className="quick-estimate-item-head">
                  <input
                    type="text"
                    aria-label={`Component ${idx + 1} name`}
                    value={item.name}
                    onChange={(e) => updateComponentField(idx, 'name', e.target.value)}
                    className="quick-estimate-item-name"
                  />
                  <span className="quick-estimate-tool-pill">
                    {sourceToolLabel(item.source_tool)}
                  </span>
                  <button
                    type="button"
                    className="btn-ghost"
                    onClick={() => removeComponent(idx)}
                    aria-label={`Remove ${item.name}`}
                    style={{ padding: '0.2rem', flexShrink: 0 }}
                  >
                    <Trash2 size={13} />
                  </button>
                </div>

                <input
                  type="text"
                  aria-label={`Component ${idx + 1} portion`}
                  value={item.portion_desc}
                  onChange={(e) => updateComponentField(idx, 'portion_desc', e.target.value)}
                  className="quick-estimate-item-portion"
                  placeholder="Portion (e.g. 150g)"
                />

                <div className="quick-estimate-macro-grid">
                  <label className="quick-estimate-macro-cell">
                    <span>C (g)</span>
                    <input
                      type="number"
                      min="0"
                      step="0.1"
                      inputMode="decimal"
                      aria-label={`${item.name} carbs g`}
                      value={item.carbs_g}
                      onChange={(e) => updateComponentField(idx, 'carbs_g', e.target.value)}
                    />
                  </label>
                  <label className="quick-estimate-macro-cell">
                    <span>Sug (g)</span>
                    <input
                      type="number"
                      min="0"
                      step="0.1"
                      inputMode="decimal"
                      aria-label={`${item.name} sugar g`}
                      value={item.sugar_g ?? 0}
                      onChange={(e) => updateComponentField(idx, 'sugar_g', e.target.value)}
                    />
                  </label>
                  <label className="quick-estimate-macro-cell">
                    <span>F (g)</span>
                    <input
                      type="number"
                      min="0"
                      step="0.1"
                      inputMode="decimal"
                      aria-label={`${item.name} fat g`}
                      value={item.fat_g}
                      onChange={(e) => updateComponentField(idx, 'fat_g', e.target.value)}
                    />
                  </label>
                  <label className="quick-estimate-macro-cell">
                    <span>P (g)</span>
                    <input
                      type="number"
                      min="0"
                      step="0.1"
                      inputMode="decimal"
                      aria-label={`${item.name} protein g`}
                      value={item.protein_g}
                      onChange={(e) => updateComponentField(idx, 'protein_g', e.target.value)}
                    />
                  </label>
                  <label className="quick-estimate-macro-cell">
                    <span>Fib (g)</span>
                    <input
                      type="number"
                      min="0"
                      step="0.1"
                      inputMode="decimal"
                      aria-label={`${item.name} fiber g`}
                      value={item.fiber_g}
                      onChange={(e) => updateComponentField(idx, 'fiber_g', e.target.value)}
                    />
                  </label>
                </div>
              </div>
            ))}
          </div>

          <div className="quick-estimate-totals-bar tabular-nums">
            <span>
              <strong>Total:</strong> {formatEstimateMacro(totals.carbs_g)}g C ·{' '}
              {formatEstimateMacro(totals.sugar_g)}g S · {formatEstimateMacro(totals.fat_g)}g F ·{' '}
              {formatEstimateMacro(totals.protein_g)}g P · {formatEstimateMacro(totals.fiber_g)}g Fib
              {(totals.caffeine_mg ?? 0) > 0 ? ` · ${Math.round(totals.caffeine_mg!)}mg Caff` : ''}
              {(totals.alcohol_grams ?? 0) > 0 ? ` · ${formatEstimateMacro(totals.alcohol_grams!)}g Alc` : ''}
            </span>
            <button
              type="button"
              className="btn-ghost"
              onClick={addCustomComponent}
              style={{ fontSize: '0.73rem', padding: '0.2rem 0.45rem' }}
            >
              <Plus size={12} /> Add item
            </button>
          </div>

          <div
            className="quick-estimate-meta-line tabular-nums"
            style={{ fontSize: '0.73rem', color: 'var(--text-muted)', lineHeight: 1.35 }}
          >
            GI {estimateMeta.glycemic_index} · {estimateMeta.physical_form}
            {estimateMeta.solid_lag_min !== null &&
            estimateMeta.matrix_coupling !== null &&
            estimateMeta.viscosity !== null
              ? ` · Lag ${estimateMeta.solid_lag_min.toFixed(1)}m · Coupling ${estimateMeta.matrix_coupling.toFixed(2)} · Visc ${estimateMeta.viscosity.toFixed(2)}`
              : ''}
            {estimateMeta.matrix_rationale ? ` — ${estimateMeta.matrix_rationale}` : ''}
          </div>

          <div className="quick-estimate-save-box">
            <div className="quick-estimate-save-title">Save as Reusable Per-Unit Food</div>
            <div className="quick-estimate-save-grid">
              <label className="quick-estimate-save-field quick-estimate-save-name">
                <span>Food Name</span>
                <input
                  type="text"
                  aria-label="Food Library item name"
                  value={saveFoodName}
                  onChange={(e) => {
                    setSavedFoodName(null);
                    setSaveFoodName(e.target.value);
                  }}
                  placeholder="e.g. Homemade Cookie"
                />
              </label>
              <label className="quick-estimate-save-field">
                <span>Items / Servings</span>
                <input
                  type="number"
                  min="0.1"
                  step="any"
                  inputMode="decimal"
                  aria-label="Items or servings in estimate"
                  value={saveDivisor}
                  onChange={(e) => {
                    setSavedFoodName(null);
                    setSaveDivisor(e.target.value);
                  }}
                />
              </label>
              <label className="quick-estimate-save-field">
                <span>Unit Label</span>
                <input
                  type="text"
                  aria-label="Per-unit serving label"
                  value={saveUnitLabel}
                  onChange={(e) => {
                    setSavedFoodName(null);
                    setSaveUnitLabel(e.target.value);
                  }}
                  placeholder="each, cookie, serving"
                />
              </label>
            </div>
            <div className="quick-estimate-per-unit-preview tabular-nums">
              {divisorValid ? (
                <>
                  <strong>Per 1 {effectiveUnit}:</strong>{' '}
                  {formatEstimateMacro(perUnitTotals.carbs_g)}g C ·{' '}
                  {formatEstimateMacro(perUnitTotals.sugar_g)}g S ·{' '}
                  {formatEstimateMacro(perUnitTotals.fat_g)}g F ·{' '}
                  {formatEstimateMacro(perUnitTotals.protein_g)}g P ·{' '}
                  {formatEstimateMacro(perUnitTotals.fiber_g)}g Fib
                  {(perUnitTotals.caffeine_mg ?? 0) > 0
                    ? ` · ${Math.round(perUnitTotals.caffeine_mg!)}mg Caff`
                    : ''}
                  {(perUnitTotals.alcohol_grams ?? 0) > 0
                    ? ` · ${formatEstimateMacro(perUnitTotals.alcohol_grams!)}g Alc`
                    : ''}
                </>
              ) : (
                <span style={{ color: 'var(--status-warn-text, #f59e0b)' }}>
                  Enter a positive item/serving count to normalize macros.
                </span>
              )}
            </div>
            {saveFoodError && (
              <div className="quick-estimate-error" role="alert">
                {saveFoodError}
              </div>
            )}
            {savedFoodName && (
              <div className="quick-estimate-saved-note">
                Saved &ldquo;{savedFoodName}&rdquo; to Food Library.
              </div>
            )}
          </div>

          <div className="quick-estimate-actions">
            <button
              type="button"
              className="btn-secondary quick-estimate-save-btn"
              disabled={!canSaveToLibrary}
              onClick={() => void handleSaveToFoodLibrary()}
            >
              <BookmarkPlus size={14} />{' '}
              {isSavingFood ? 'Saving...' : 'Save to Food Library'}
            </button>
            {onApplyEstimate && (
              <button
                type="button"
                className="primary quick-estimate-apply-btn"
                disabled={components.length === 0}
                onClick={handleApply}
              >
                <Check size={14} /> Use Estimate in Meal Form
              </button>
            )}
            <button type="button" className="btn-ghost" onClick={clearEstimate}>
              Clear
            </button>
          </div>
        </div>
      )}
    </div>
  );
};

export default QuickEstimateBar;
