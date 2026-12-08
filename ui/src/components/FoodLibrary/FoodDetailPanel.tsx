import React, { useRef, useState } from 'react';
import { Barcode, Camera, Edit3, Plus, RefreshCw, ShieldCheck, Trash2 } from 'lucide-react';
import { errorMessage, scanIngredientsLabel } from '../../api';
import type { FoodItem } from '../../types';
import NutritionFactsCard from './NutritionFactsCard';
import {
  formatFoodMatrixSource,
  hasFoodMatrix,
  needsIngredientsScan,
} from './foodDetailPresentation';
import {
  EST_SOURCE_TOOLTIP,
  EST_SOURCE_TOOLTIP_NOVA,
  formatSourceLabel,
  getGITierMeta,
  isNovaComputed,
  isNutriScoreComputed,
} from './giTiers';

interface FoodDetailPanelProps {
  food: FoodItem;
  onAddToMealBuilder: (food: FoodItem) => void;
  onEdit: (food: FoodItem) => void;
  onDelete: (food: FoodItem) => void;
  onFoodUpdated?: (updated: FoodItem) => Promise<void> | void;
  showNotification?: (msg: string, type: 'success' | 'error') => void;
}

/**
 * Inspector detail for a single food: header actions, FDA nutrition facts,
 * glycemic behavior, Food Matrix descriptors, and provenance metadata. Rendered
 * inline in the desktop inspector pane and inside the mobile (<640px)
 * bottom-sheet overlay, so both presentations share identical actions and bindings.
 */
const FoodDetailPanel: React.FC<FoodDetailPanelProps> = ({
  food,
  onAddToMealBuilder,
  onEdit,
  onDelete,
  onFoodUpdated,
  showNotification,
}) => {
  const ingFileRef = useRef<HTMLInputElement | null>(null);
  const [ingScanning, setIngScanning] = useState(false);
  const [ingScanError, setIngScanError] = useState<string | null>(null);

  const missingIngredients = needsIngredientsScan(food.ingredients_text);
  const matrixPopulated = hasFoodMatrix(food);
  const matrixSrc = formatFoodMatrixSource(food.matrix_source);

  const handleIngredientsFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;

    setIngScanning(true);
    setIngScanError(null);
    try {
      const res = await scanIngredientsLabel({
        ingredientsBlob: file,
        foodId: food.id,
      });
      if (res.food && onFoodUpdated) {
        await onFoodUpdated(res.food);
      }
      if (res.enrichment_error) {
        showNotification?.(
          `Saved ingredients, but Food Matrix enrichment failed: ${res.enrichment_error}`,
          'error'
        );
      } else {
        showNotification?.(
          `Scanned ingredients & updated Food Matrix for "${food.name}"`,
          'success'
        );
      }
    } catch (err: unknown) {
      const msg = errorMessage(err, 'Failed to scan ingredients photo');
      setIngScanError(msg);
      showNotification?.(msg, 'error');
    } finally {
      setIngScanning(false);
    }
  };
  return (
    <div className="foodlib-inspector-content">
      <div className="foodlib-inspector-head">
        <div>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
            <h3 className="foodlib-inspector-title">{food.name}</h3>
            {(() => {
              const src = formatSourceLabel(food.source);
              return (
                <span className={`source-pill source-pill-${src.tone}`}>{src.full}</span>
              );
            })()}
          </div>
          <div className="foodlib-inspector-sub">
            {food.brand ? <strong>{food.brand} · </strong> : null}
            <span>{food.category || 'Uncategorized'}</span>
            {food.barcode && (
              <span className="tabular-nums" style={{ marginLeft: '0.55rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
                <Barcode size={13} /> {food.barcode}
              </span>
            )}
          </div>
        </div>

        <div className="foodlib-inspector-actions">
          <button
            type="button"
            className="primary"
            onClick={() => onAddToMealBuilder(food)}
          >
            <Plus size={14} /> Add to Meal Builder
          </button>
          <button
            type="button"
            className="btn-secondary"
            onClick={() => onEdit(food)}
          >
            <Edit3 size={14} /> Edit
          </button>
          <button
            type="button"
            className="btn-danger-subtle"
            onClick={() => onDelete(food)}
            aria-label={`Delete ${food.name}`}
          >
            <Trash2 size={14} /> Delete
          </button>
        </div>
      </div>

      <div className="foodlib-inspector-body">
        <div className="foodlib-inspector-left">
          <NutritionFactsCard food={food} />
        </div>

        <div className="foodlib-inspector-right">
          {/* Glycemic Behavior Card */}
          {(() => {
            const tierMeta = getGITierMeta(food.gi_tier);
            const effectiveGI =
              food.glycemic_index > 0 ? food.glycemic_index : tierMeta.gi;
            return (
              <div className="foodlib-detail-card">
                <div className="foodlib-detail-card-head">
                  <span>Glycemic Behavior</span>
                  {food.gi_clamped && (
                    <span
                      className="gi-pill"
                      style={{
                        color: 'var(--status-warn)',
                        borderColor: 'var(--status-warn-border)',
                        background: 'var(--status-warn-soft)',
                      }}
                    >
                      <ShieldCheck size={12} /> Clamped for fat/macro load
                    </span>
                  )}
                </div>

                <div className="foodlib-gi-summary">
                  <span
                    className="gi-pill gi-pill-lg"
                    style={{ color: tierMeta.color, borderColor: tierMeta.color }}
                  >
                    {tierMeta.badge} {tierMeta.shortLabel}
                  </span>
                  <span className="tabular-nums foodlib-gi-number">
                    {effectiveGI > 0 ? `GI ${effectiveGI}` : 'Auto (from macros)'}
                  </span>
                </div>

                <p className="foodlib-rationale-text">
                  {food.gi_rationale
                    ? food.gi_rationale
                    : tierMeta.examples
                    ? `Typical profile: ${tierMeta.examples}.`
                    : 'Glycemic speed will be inferred dynamically from macronutrient composition.'}
                </p>
              </div>
            );
          })()}

          {/* Food Matrix Card */}
          <div className="foodlib-detail-card">
            <div className="foodlib-detail-card-head">
              <span>Food Matrix (Gastric Physics)</span>
              <span
                className="source-pill source-pill-neutral"
                title={matrixSrc.full}
              >
                {matrixSrc.short}
              </span>
            </div>

            {matrixPopulated ? (
              <>
                <div className="foodlib-meta-grid tabular-nums">
                  <div>
                    <span>Solid Lag</span>
                    <strong>{food.solid_lag_min?.toFixed(1)} min</strong>
                  </div>
                  <div>
                    <span>Matrix Coupling</span>
                    <strong>{food.matrix_coupling?.toFixed(2)}</strong>
                  </div>
                  <div>
                    <span>Viscosity</span>
                    <strong>{food.viscosity?.toFixed(2)}</strong>
                  </div>
                </div>
                {food.matrix_rationale && (
                  <p className="foodlib-rationale-text" style={{ marginTop: '0.45rem' }}>
                    {food.matrix_rationale}
                  </p>
                )}
              </>
            ) : (
              <p className="foodlib-ingredients-empty" style={{ margin: 0 }}>
                Not enriched yet — auto-enriches on save or when scanning ingredients.
              </p>
            )}
          </div>

          {/* Ingredients & Metadata Card */}
          <div className="foodlib-detail-card">
            <div className="foodlib-detail-card-head">
              <span>Ingredients & Provenance</span>
              <div style={{ display: 'inline-flex', alignItems: 'center', gap: '0.5rem' }}>
                {missingIngredients && (
                  <button
                    type="button"
                    className="btn-secondary"
                    style={{ padding: '0.28rem 0.58rem', fontSize: '0.76rem' }}
                    disabled={ingScanning}
                    onClick={() => ingFileRef.current?.click()}
                  >
                    {ingScanning ? (
                      <>
                        <RefreshCw size={12} className="spin" /> Scanning…
                      </>
                    ) : (
                      <>
                        <Camera size={12} /> Scan Ingredients
                      </>
                    )}
                  </button>
                )}
                {food.updated_at && (
                  <span style={{ fontSize: '0.72rem', color: 'var(--text-muted)' }}>
                    Updated {food.updated_at.slice(0, 10)}
                  </span>
                )}
              </div>
            </div>

            <input
              ref={ingFileRef}
              type="file"
              accept="image/*"
              capture="environment"
              onChange={handleIngredientsFile}
              style={{ display: 'none' }}
              aria-label={`Scan ingredients for ${food.name}`}
            />

            {ingScanError && (
              <p style={{ color: 'var(--status-danger)', fontSize: '0.78rem', margin: '0 0 0.4rem' }}>
                {ingScanError}
              </p>
            )}

            {food.ingredients_text ? (
              <p className="foodlib-ingredients-text">{food.ingredients_text}</p>
            ) : (
              <p className="foodlib-ingredients-empty">
                No ingredients recorded yet. Use <strong>Scan Ingredients</strong> or edit this food to capture ingredients and upgrade Food Matrix scoring.
              </p>
            )}

            <div className="foodlib-meta-grid tabular-nums">
              <div>
                <span>Barcode</span>
                <strong>{food.barcode || '—'}</strong>
              </div>
              <div>
                <span>Brand</span>
                <strong>{food.brand || '—'}</strong>
              </div>
              <div>
                <span>Serving Weight</span>
                <strong>
                  {food.serving_weight_g && food.serving_weight_g > 0
                    ? `${food.serving_weight_g} g`
                    : '—'}
                </strong>
              </div>
              <div>
                <span>NOVA Group</span>
                <strong
                  title={
                    isNovaComputed(food.nova_source)
                      ? EST_SOURCE_TOOLTIP_NOVA
                      : undefined
                  }
                >
                  {food.nova_group ? `NOVA ${food.nova_group}` : '—'}
                  {isNovaComputed(food.nova_source) && (
                    <span className="quality-pill-est">est.</span>
                  )}
                </strong>
              </div>
              <div>
                <span>Nutri-Score</span>
                <strong
                  title={
                    isNutriScoreComputed(food.nutriscore_source)
                      ? EST_SOURCE_TOOLTIP
                      : undefined
                  }
                >
                  {food.nutriscore_grade
                    ? food.nutriscore_grade.toUpperCase()
                    : '—'}
                  {isNutriScoreComputed(food.nutriscore_source) && (
                    <span className="quality-pill-est">est.</span>
                  )}
                </strong>
              </div>
              <div>
                <span>Physical Form</span>
                <strong>
                  {(food.physical_form || 'solid').replace('_', '-')}
                </strong>
              </div>
              <div>
                <span>Sodium</span>
                <strong>
                  {food.sodium_mg != null
                    ? `${food.sodium_mg} mg`
                    : '—'}
                </strong>
              </div>
              <div>
                <span>Sat Fat / Additives</span>
                <strong>
                  {food.saturated_fat_g != null
                    ? `${food.saturated_fat_g}g`
                    : '—'}{' '}
                  / {food.additives_count != null ? food.additives_count : '—'}
                </strong>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
};

export default FoodDetailPanel;
