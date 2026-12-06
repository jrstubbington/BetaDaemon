import React, { useMemo, useState } from 'react';
import {
  ArrowLeft,
  Barcode,
  DatabaseZap,
  Edit3,
  Plus,
  Search,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  UtensilsCrossed,
  X,
} from 'lucide-react';
import { backfillFoodScores, deleteFood, errorMessage } from '../../api';
import type { FoodItem } from '../../types';
import GIAuditModal from './GIAuditModal';
import NutritionFactsCard from './NutritionFactsCard';
import ScanAddFoodModal from './ScanAddFoodModal';
import {
  EST_SOURCE_TOOLTIP,
  EST_SOURCE_TOOLTIP_NOVA,
  GI_TIERS,
  formatSourceLabel,
  getGITierMeta,
  getNovaMeta,
  getNutriscoreMeta,
  isNovaComputed,
  isNutriScoreComputed,
} from './giTiers';

interface FoodLibraryWorkspaceProps {
  foods: FoodItem[];
  onFoodsChanged: () => Promise<void> | void;
  onAddToMealBuilder: (food: FoodItem) => void;
  cameFromOptimize?: boolean;
  onBackToOptimize?: () => void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const FoodLibraryWorkspace: React.FC<FoodLibraryWorkspaceProps> = ({
  foods,
  onFoodsChanged,
  onAddToMealBuilder,
  cameFromOptimize = false,
  onBackToOptimize,
  showNotification,
}) => {
  const [searchQuery, setSearchQuery] = useState('');
  const [selectedCategory, setSelectedCategory] = useState<string>('ALL');
  const [selectedGITier, setSelectedGITier] = useState<string>('ALL');
  const [selectedFoodId, setSelectedFoodId] = useState<number | null>(null);

  const [scanModalOpen, setScanModalOpen] = useState(false);
  const [editingFood, setEditingFood] = useState<FoodItem | null>(null);
  const [auditModalOpen, setAuditModalOpen] = useState(false);
  const [backfilling, setBackfilling] = useState(false);

  const categories = useMemo(() => {
    const set = new Set<string>();
    foods.forEach((f) => set.add(f.category || 'Uncategorized'));
    return ['ALL', ...Array.from(set).sort((a, b) => a.localeCompare(b))];
  }, [foods]);

  const filteredFoods = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return foods.filter((f) => {
      const cat = f.category || 'Uncategorized';
      if (selectedCategory !== 'ALL' && cat !== selectedCategory) return false;
      if (selectedGITier !== 'ALL' && (f.gi_tier || '') !== selectedGITier) return false;
      if (!q) return true;
      return (
        f.name.toLowerCase().includes(q) ||
        cat.toLowerCase().includes(q) ||
        (f.brand || '').toLowerCase().includes(q) ||
        (f.barcode || '').toLowerCase().includes(q) ||
        (f.ingredients_text || '').toLowerCase().includes(q)
      );
    });
  }, [foods, searchQuery, selectedCategory, selectedGITier]);

  // Keep the selection valid as the filtered list changes: empty lists clear
  // the selection, invalid selections snap to the first row. Render-phase
  // adjustment guarded by the previous filtered-list identity.
  const [prevFilteredFoods, setPrevFilteredFoods] = useState(filteredFoods);
  if (prevFilteredFoods !== filteredFoods) {
    setPrevFilteredFoods(filteredFoods);
    if (filteredFoods.length === 0) {
      setSelectedFoodId(null);
    } else if (!selectedFoodId || !filteredFoods.some((f) => f.id === selectedFoodId)) {
      setSelectedFoodId(filteredFoods[0].id);
    }
  }

  const selectedFood = useMemo(
    () => filteredFoods.find((f) => f.id === selectedFoodId) || null,
    [filteredFoods, selectedFoodId]
  );

  const handleDelete = async (food: FoodItem) => {
    if (!window.confirm(`Delete "${food.name}" from Food Library?`)) return;
    try {
      await deleteFood(food.id);
      showNotification(`Deleted "${food.name}"`, 'success');
      await onFoodsChanged();
    } catch (err: unknown) {
      showNotification(errorMessage(err, 'Failed to delete food'), 'error');
    }
  };

  // Idempotent metadata backfill for legacy rows (missing physical form /
  // Nutri-Score / NOVA). Protected 'off' / 'manual' values are never touched.
  const handleBackfillScores = async () => {
    setBackfilling(true);
    try {
      const res = await backfillFoodScores();
      showNotification(
        res.updated_count > 0
          ? `Backfilled ${res.updated_count} of ${res.total_scanned} foods (${res.protected_count} protected)`
          : `No missing scores found (${res.total_scanned} foods scanned)`,
        'success'
      );
      await onFoodsChanged();
    } catch (err: unknown) {
      showNotification(errorMessage(err, 'Score backfill failed'), 'error');
    } finally {
      setBackfilling(false);
    }
  };

  return (
    <div className="foodlib-workspace">
      <div className="foodlib-header">
        <div className="foodlib-header-left">
          {cameFromOptimize && onBackToOptimize && (
            <button type="button" className="btn-ghost" onClick={onBackToOptimize}>
              <ArrowLeft size={15} /> Back to Log &amp; Optimize
            </button>
          )}
          <div>
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.55rem' }}>
              <UtensilsCrossed size={19} color="var(--accent-primary)" />
              <h2 style={{ margin: 0, fontFamily: 'var(--font-title)', fontSize: '1.22rem' }}>
                Food Library &amp; Label Scanner
              </h2>
              <span className="foodlib-count-pill tabular-nums">{foods.length} items</span>
            </div>
            <p style={{ margin: '0.18rem 0 0', fontSize: '0.8rem', color: 'var(--text-muted)' }}>
              Search saved meals, inspect FDA macros &amp; GI rationale, scan barcodes, or capture nutrition labels locally.
            </p>
          </div>
        </div>

        <div className="foodlib-header-actions">
          <button
            type="button"
            className="btn-ghost"
            onClick={handleBackfillScores}
            disabled={backfilling}
            title="Fill missing Physical Form / Nutri-Score / NOVA on saved foods (never overwrites Open Food Facts or manual values)"
          >
            <DatabaseZap size={15} /> {backfilling ? 'Backfilling…' : 'Backfill scores'}
          </button>
          <button
            type="button"
            className="btn-secondary"
            onClick={() => setAuditModalOpen(true)}
          >
            <ShieldAlert size={15} /> Audit GI
          </button>
          <button
            type="button"
            className="primary"
            onClick={() => {
              setEditingFood(null);
              setScanModalOpen(true);
            }}
          >
            <Plus size={15} /> Scan / Add Food
          </button>
        </div>
      </div>

      <div className="foodlib-split-grid">
        {/* Left Pane: Searchable & Filterable Catalog */}
        <section className="foodlib-catalog-pane" aria-label="Food catalog">
          <div className="foodlib-search-row">
            <div className="foodlib-search-box">
              <Search size={15} color="var(--text-muted)" />
              <input
                type="text"
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                placeholder="Search name, brand, barcode, ingredients..."
                aria-label="Search foods"
              />
              {searchQuery && (
                <button
                  type="button"
                  onClick={() => setSearchQuery('')}
                  className="foodlib-search-clear"
                  aria-label="Clear search"
                >
                  <X size={13} />
                </button>
              )}
            </div>

            <select
              className="foodlib-gi-filter"
              value={selectedGITier}
              onChange={(e) => setSelectedGITier(e.target.value)}
              aria-label="Filter by GI tier"
            >
              <option value="ALL">All GI Tiers</option>
              {GI_TIERS.filter((t) => t.value !== '').map((t) => (
                <option key={t.value} value={t.value}>
                  {t.badge} {t.shortLabel}
                </option>
              ))}
              <option value="">🔄 Auto / Unset</option>
            </select>
          </div>

          <div className="foodlib-category-pills" role="tablist" aria-label="Filter by category">
            {categories.map((cat) => (
              <button
                key={cat}
                type="button"
                className={`foodlib-cat-pill ${selectedCategory === cat ? 'active' : ''}`}
                onClick={() => setSelectedCategory(cat)}
              >
                {cat === 'ALL' ? 'All Categories' : cat}
              </button>
            ))}
          </div>

          <div className="foodlib-list custom-scroll">
            {filteredFoods.length === 0 ? (
              <div className="foodlib-empty-list">
                <p>No foods match your filter.</p>
                <button
                  type="button"
                  className="btn-secondary"
                  onClick={() => {
                    setSearchQuery('');
                    setSelectedCategory('ALL');
                    setSelectedGITier('ALL');
                  }}
                >
                  Reset Filters
                </button>
              </div>
            ) : (
              filteredFoods.map((f) => {
                const isSelected = selectedFood?.id === f.id;
                const tierMeta = getGITierMeta(f.gi_tier);
                const src = formatSourceLabel(f.source);
                const novaMeta = getNovaMeta(f.nova_group);
                const nutriMeta = getNutriscoreMeta(f.nutriscore_grade);
                return (
                  <button
                    key={f.id}
                    type="button"
                    className={`foodlib-row ${isSelected ? 'selected' : ''}`}
                    onClick={() => setSelectedFoodId(f.id)}
                  >
                    <div className="foodlib-row-top">
                      <div className="foodlib-row-title-wrap">
                        <span className="foodlib-row-name">{f.name}</span>
                        {f.brand && <span className="foodlib-row-brand">{f.brand}</span>}
                      </div>
                      <div className="foodlib-row-badges">
                        {novaMeta && (
                          <span
                            className="quality-pill"
                            title={isNovaComputed(f.nova_source) ? `${novaMeta.label} — ${EST_SOURCE_TOOLTIP_NOVA}` : novaMeta.label}
                            style={{ color: novaMeta.color, background: novaMeta.bg, borderColor: novaMeta.border }}
                          >
                            {novaMeta.short}
                            {isNovaComputed(f.nova_source) && <span className="quality-pill-est">est.</span>}
                          </span>
                        )}
                        {nutriMeta && (
                          <span
                            className="quality-pill"
                            title={isNutriScoreComputed(f.nutriscore_source) ? `${nutriMeta.label} — ${EST_SOURCE_TOOLTIP}` : nutriMeta.label}
                            style={{ color: nutriMeta.color, background: nutriMeta.bg, borderColor: nutriMeta.border }}
                          >
                            {nutriMeta.short}
                            {isNutriScoreComputed(f.nutriscore_source) && <span className="quality-pill-est">est.</span>}
                          </span>
                        )}
                        <span className={`source-pill source-pill-${src.tone}`} title={src.full}>
                          {src.short}
                        </span>
                        <span
                          className="gi-pill"
                          style={{ color: tierMeta.color, borderColor: tierMeta.color }}
                        >
                          {tierMeta.badge} {tierMeta.shortLabel}
                        </span>
                      </div>
                    </div>
                    <div className="foodlib-row-bottom">
                      <span className="foodlib-row-serving">
                        {f.category || 'Uncategorized'} · {f.serving_desc}
                      </span>
                      <span className="foodlib-row-macros tabular-nums">
                        C {f.carbs_g}g · F {f.fat_g}g · P {f.protein_g}g · Fib {f.fiber_g}g
                      </span>
                    </div>
                  </button>
                );
              })
            )}
          </div>
        </section>

        {/* Right Pane: Food Inspector */}
        <section className="foodlib-inspector-pane custom-scroll" aria-label="Food inspector">
          {!selectedFood ? (
            <div className="foodlib-inspector-empty">
              <UtensilsCrossed size={42} style={{ opacity: 0.2 }} />
              <h3 style={{ margin: '0.6rem 0 0.25rem', fontFamily: 'var(--font-title)' }}>
                Select a Food to Inspect
              </h3>
              <p style={{ margin: 0, fontSize: '0.85rem', color: 'var(--text-muted)' }}>
                Choose any item on the left or click Scan / Add Food to import via barcode or label photo.
              </p>
            </div>
          ) : (
            <div className="foodlib-inspector-content">
              <div className="foodlib-inspector-head">
                <div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                    <h3 className="foodlib-inspector-title">{selectedFood.name}</h3>
                    {(() => {
                      const src = formatSourceLabel(selectedFood.source);
                      return (
                        <span className={`source-pill source-pill-${src.tone}`}>{src.full}</span>
                      );
                    })()}
                  </div>
                  <div className="foodlib-inspector-sub">
                    {selectedFood.brand ? <strong>{selectedFood.brand} · </strong> : null}
                    <span>{selectedFood.category || 'Uncategorized'}</span>
                    {selectedFood.barcode && (
                      <span className="tabular-nums" style={{ marginLeft: '0.55rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
                        <Barcode size={13} /> {selectedFood.barcode}
                      </span>
                    )}
                  </div>
                </div>

                <div className="foodlib-inspector-actions">
                  <button
                    type="button"
                    className="primary"
                    onClick={() => onAddToMealBuilder(selectedFood)}
                  >
                    <Plus size={14} /> Add to Meal Builder
                  </button>
                  <button
                    type="button"
                    className="btn-secondary"
                    onClick={() => {
                      setEditingFood(selectedFood);
                      setScanModalOpen(true);
                    }}
                  >
                    <Edit3 size={14} /> Edit
                  </button>
                  <button
                    type="button"
                    className="btn-danger-subtle"
                    onClick={() => handleDelete(selectedFood)}
                    aria-label={`Delete ${selectedFood.name}`}
                  >
                    <Trash2 size={14} /> Delete
                  </button>
                </div>
              </div>

              <div className="foodlib-inspector-body">
                <div className="foodlib-inspector-left">
                  <NutritionFactsCard food={selectedFood} />
                </div>

                <div className="foodlib-inspector-right">
                  {/* Glycemic Behavior Card */}
                  {(() => {
                    const tierMeta = getGITierMeta(selectedFood.gi_tier);
                    const effectiveGI =
                      selectedFood.glycemic_index > 0 ? selectedFood.glycemic_index : tierMeta.gi;
                    return (
                      <div className="foodlib-detail-card">
                        <div className="foodlib-detail-card-head">
                          <span>Glycemic Behavior</span>
                          {selectedFood.gi_clamped && (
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
                          {selectedFood.gi_rationale
                            ? selectedFood.gi_rationale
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
                      <span>Ingredients &amp; Provenance</span>
                      {selectedFood.updated_at && (
                        <span style={{ fontSize: '0.72rem', color: 'var(--text-muted)' }}>
                          Updated {selectedFood.updated_at.slice(0, 10)}
                        </span>
                      )}
                    </div>

                    {selectedFood.ingredients_text ? (
                      <p className="foodlib-ingredients-text">{selectedFood.ingredients_text}</p>
                    ) : (
                      <p className="foodlib-ingredients-empty">
                        No ingredients recorded yet. Edit this food or scan its package label to capture ingredients.
                      </p>
                    )}

                    <div className="foodlib-meta-grid tabular-nums">
                      <div>
                        <span>Barcode</span>
                        <strong>{selectedFood.barcode || '—'}</strong>
                      </div>
                      <div>
                        <span>Brand</span>
                        <strong>{selectedFood.brand || '—'}</strong>
                      </div>
                      <div>
                        <span>Serving Weight</span>
                        <strong>
                          {selectedFood.serving_weight_g && selectedFood.serving_weight_g > 0
                            ? `${selectedFood.serving_weight_g} g`
                            : '—'}
                        </strong>
                      </div>
                      <div>
                        <span>NOVA Group</span>
                        <strong
                          title={
                            isNovaComputed(selectedFood.nova_source)
                              ? EST_SOURCE_TOOLTIP_NOVA
                              : undefined
                          }
                        >
                          {selectedFood.nova_group ? `NOVA ${selectedFood.nova_group}` : '—'}
                          {isNovaComputed(selectedFood.nova_source) && (
                            <span className="quality-pill-est">est.</span>
                          )}
                        </strong>
                      </div>
                      <div>
                        <span>Nutri-Score</span>
                        <strong
                          title={
                            isNutriScoreComputed(selectedFood.nutriscore_source)
                              ? EST_SOURCE_TOOLTIP
                              : undefined
                          }
                        >
                          {selectedFood.nutriscore_grade
                            ? selectedFood.nutriscore_grade.toUpperCase()
                            : '—'}
                          {isNutriScoreComputed(selectedFood.nutriscore_source) && (
                            <span className="quality-pill-est">est.</span>
                          )}
                        </strong>
                      </div>
                      <div>
                        <span>Physical Form</span>
                        <strong>
                          {(selectedFood.physical_form || 'solid').replace('_', '-')}
                        </strong>
                      </div>
                      <div>
                        <span>Sodium</span>
                        <strong>
                          {selectedFood.sodium_mg != null
                            ? `${selectedFood.sodium_mg} mg`
                            : '—'}
                        </strong>
                      </div>
                      <div>
                        <span>Sat Fat / Additives</span>
                        <strong>
                          {selectedFood.saturated_fat_g != null
                            ? `${selectedFood.saturated_fat_g}g`
                            : '—'}{' '}
                          / {selectedFood.additives_count != null ? selectedFood.additives_count : '—'}
                        </strong>
                      </div>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          )}
        </section>
      </div>

      {scanModalOpen && (
        <ScanAddFoodModal
          editingFood={editingFood}
          onClose={() => {
            setScanModalOpen(false);
            setEditingFood(null);
          }}
          onSaved={async (saved) => {
            await onFoodsChanged();
            setSelectedFoodId(saved.id);
          }}
          onSelectExisting={(existing) => setSelectedFoodId(existing.id)}
          showNotification={showNotification}
        />
      )}

      {auditModalOpen && (
        <GIAuditModal
          onClose={() => setAuditModalOpen(false)}
          onApplied={onFoodsChanged}
          showNotification={showNotification}
        />
      )}
    </div>
  );
};

export default FoodLibraryWorkspace;
