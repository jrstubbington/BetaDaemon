import React from 'react';
import { Barcode, Edit3, Plus, ShieldCheck, Trash2 } from 'lucide-react';
import type { FoodItem } from '../../types';
import NutritionFactsCard from './NutritionFactsCard';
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
}

/**
 * Inspector detail for a single food: header actions, FDA nutrition facts,
 * glycemic behavior, and provenance metadata. Rendered inline in the
 * desktop inspector pane and inside the mobile (<640px) bottom-sheet
 * overlay, so both presentations share identical actions and bindings.
 */
const FoodDetailPanel: React.FC<FoodDetailPanelProps> = ({
  food,
  onAddToMealBuilder,
  onEdit,
  onDelete,
}) => {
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

          {/* Ingredients & Metadata Card */}
          <div className="foodlib-detail-card">
            <div className="foodlib-detail-card-head">
              <span>Ingredients & Provenance</span>
              {food.updated_at && (
                <span style={{ fontSize: '0.72rem', color: 'var(--text-muted)' }}>
                  Updated {food.updated_at.slice(0, 10)}
                </span>
              )}
            </div>

            {food.ingredients_text ? (
              <p className="foodlib-ingredients-text">{food.ingredients_text}</p>
            ) : (
              <p className="foodlib-ingredients-empty">
                No ingredients recorded yet. Edit this food or scan its package label to capture ingredients.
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
