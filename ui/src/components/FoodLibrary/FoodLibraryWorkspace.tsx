import React, { useEffect, useMemo, useState } from 'react';
import {
  ArrowLeft,
  Database,
  DatabaseZap,
  Plus,
  Search,
  ShieldAlert,
  UtensilsCrossed,
  X,
} from 'lucide-react';
import { backfillFoodScores, deleteFood, errorMessage } from '../../api';
import type { FoodItem } from '../../types';
import useMediaQuery from '../../hooks/useMediaQuery';
import QuickEstimateBar, { type AppliedMealEstimate } from '../MealBuilder/QuickEstimateBar';
import FoodDetailPanel from './FoodDetailPanel';
import GIAuditModal from './GIAuditModal';
import ScanAddFoodModal, { type ScannerTab } from './ScanAddFoodModal';
import {
  opensDetailSheetOnSelect,
  shouldRenderDetailSheet,
  shouldRenderInlineInspector,
  type FoodDetailPresentationState,
} from './foodDetailPresentation';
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
  onApplyQuickEstimate?: (estimate: AppliedMealEstimate) => void;
  cameFromOptimize?: boolean;
  onBackToOptimize?: () => void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const FoodLibraryWorkspace: React.FC<FoodLibraryWorkspaceProps> = ({
  foods,
  onFoodsChanged,
  onAddToMealBuilder,
  onApplyQuickEstimate,
  cameFromOptimize = false,
  onBackToOptimize,
  showNotification,
}) => {
  const [searchQuery, setSearchQuery] = useState('');
  const [selectedCategory, setSelectedCategory] = useState<string>('ALL');
  const [selectedGITier, setSelectedGITier] = useState<string>('ALL');
  const [selectedFoodId, setSelectedFoodId] = useState<number | null>(null);

  const [scanModalOpen, setScanModalOpen] = useState(false);
  const [scanModalInitialTab, setScanModalInitialTab] = useState<ScannerTab>('barcode');
  const [scanModalInitialQuery, setScanModalInitialQuery] = useState('');
  const [editingFood, setEditingFood] = useState<FoodItem | null>(null);
  const [auditModalOpen, setAuditModalOpen] = useState(false);
  const [backfilling, setBackfilling] = useState(false);

  // Mobile (<640px) presentation: tapping a food opens the detail as a
  // bottom-sheet overlay instead of rendering it below the catalog list.
  const isMobileViewport = useMediaQuery('(max-width: 639px)');
  const [detailSheetOpen, setDetailSheetOpen] = useState(false);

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

  // Desktop renders the detail inline; clear any stale sheet flag when the
  // viewport leaves mobile so the overlay never re-appears on a later
  // shrink. Render-phase adjustment guarded by the previous viewport flag,
  // mirroring the filtered-list selection guard above.
  const [prevIsMobileViewport, setPrevIsMobileViewport] = useState(isMobileViewport);
  if (prevIsMobileViewport !== isMobileViewport) {
    setPrevIsMobileViewport(isMobileViewport);
    if (!isMobileViewport) setDetailSheetOpen(false);
  }

  // Escape dismisses the mobile detail sheet, matching modal conventions.
  useEffect(() => {
    if (!detailSheetOpen) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setDetailSheetOpen(false);
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [detailSheetOpen]);

  // Shared presentation state: inline inspector (desktop) vs bottom sheet
  // overlay (mobile). Selection state is preserved across both.
  const detailState: FoodDetailPresentationState = {
    isMobileViewport,
    hasSelectedFood: selectedFood != null,
    isSheetOpen: detailSheetOpen,
  };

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
              setScanModalInitialTab('barcode');
              setScanModalInitialQuery('');
              setScanModalOpen(true);
            }}
          >
            <Plus size={15} /> Scan / Add Food
          </button>
        </div>
      </div>

      <QuickEstimateBar
        onApplyEstimate={onApplyQuickEstimate}
        onFoodSaved={async (saved) => {
          await onFoodsChanged();
          setSelectedFoodId(saved.id);
          showNotification(`Saved "${saved.name}" to Food Library`, 'success');
        }}
      />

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
                <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap', justifyContent: 'center' }}>
                  {searchQuery.trim() && (
                    <button
                      type="button"
                      className="primary"
                      onClick={() => {
                        setEditingFood(null);
                        setScanModalInitialTab('usda');
                        setScanModalInitialQuery(searchQuery.trim());
                        setScanModalOpen(true);
                      }}
                    >
                      <Database size={14} /> Search USDA FDC
                    </button>
                  )}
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
                    onClick={() => {
                      setSelectedFoodId(f.id);
                      if (opensDetailSheetOnSelect(isMobileViewport)) setDetailSheetOpen(true);
                    }}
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
                        C {f.carbs_g}g · F {f.fat_g}g · P {f.protein_g}g · Fib {f.fiber_g}g{(f.alcohol_grams ?? 0) > 0 ? ` · Alc ${Math.round(f.alcohol_grams! * 10) / 10}g` : ''}
                      </span>
                    </div>
                  </button>
                );
              })
            )}
          </div>
        </section>

        {/* Right Pane: Food Inspector — inline on desktop; on mobile (<640px)
            the detail renders in the bottom-sheet overlay below instead. */}
        {shouldRenderInlineInspector(detailState) && (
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
              <FoodDetailPanel
                food={selectedFood}
                onAddToMealBuilder={onAddToMealBuilder}
                onEdit={(f) => {
                  setEditingFood(f);
                  setScanModalOpen(true);
                }}
                onDelete={handleDelete}
                onFoodUpdated={async (updated) => {
                  await onFoodsChanged();
                  setSelectedFoodId(updated.id);
                }}
                showNotification={showNotification}
              />
            )}
          </section>
        )}
      </div>

      {/* Mobile (<640px): tapping a food opens the detail in a dismissible
          bottom-sheet overlay instead of rendering it below the (up to
          72-item) catalog. Close via the X button, backdrop tap, or Escape;
          the body scrolls and the sheet sits above the fixed bottom nav.
          Closing preserves the selected-food state. */}
      {shouldRenderDetailSheet(detailState) && (
        <div
          className="foodlib-detail-sheet-backdrop"
          onClick={() => setDetailSheetOpen(false)}
        >
          <div
            className="foodlib-detail-sheet"
            role="dialog"
            aria-modal="true"
            aria-label="Food details"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="foodlib-detail-sheet-head">
              <span className="foodlib-detail-sheet-title">
                {selectedFood?.name ?? 'Food Details'}
              </span>
              <button
                type="button"
                className="foodlib-detail-sheet-close"
                onClick={() => setDetailSheetOpen(false)}
                aria-label="Close food details"
              >
                <X size={18} />
              </button>
            </div>
            <div className="foodlib-detail-sheet-body custom-scroll">
              {selectedFood && (
                <FoodDetailPanel
                  food={selectedFood}
                  onAddToMealBuilder={onAddToMealBuilder}
                  onEdit={(f) => {
                    setEditingFood(f);
                    setScanModalOpen(true);
                  }}
                  onDelete={handleDelete}
                  onFoodUpdated={async (updated) => {
                    await onFoodsChanged();
                    setSelectedFoodId(updated.id);
                  }}
                  showNotification={showNotification}
                />
              )}
            </div>
          </div>
        </div>
      )}

      {scanModalOpen && (
        <ScanAddFoodModal
          editingFood={editingFood}
          initialTab={scanModalInitialTab}
          initialUsdaQuery={scanModalInitialQuery}
          onClose={() => {
            setScanModalOpen(false);
            setEditingFood(null);
            setScanModalInitialTab('barcode');
            setScanModalInitialQuery('');
          }}
          onSaved={async (saved) => {
            await onFoodsChanged();
            setSelectedFoodId(saved.id);
            if (opensDetailSheetOnSelect(isMobileViewport)) setDetailSheetOpen(true);
          }}
          onSelectExisting={(existing) => {
            setSelectedFoodId(existing.id);
            if (opensDetailSheetOnSelect(isMobileViewport)) setDetailSheetOpen(true);
          }}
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
