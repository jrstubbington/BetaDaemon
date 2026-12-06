import React, { useState } from 'react';
import type { FoodItem, FoodPhysicalForm } from '../../types';
import {
  EST_SOURCE_TOOLTIP,
  EST_SOURCE_TOOLTIP_NOVA,
  PHYSICAL_FORMS,
  getNovaMeta,
  getNutriscoreMeta,
  isNovaComputed,
  isNutriScoreComputed,
} from '../FoodLibrary/giTiers';
import FoodServingFields from '../FoodLibrary/FoodServingFields';
import {
  applyAutoMultipliers,
  buildServingCountPayload,
  buildServingUnitPayload,
  portionDraftsFromFood,
  serializePortionDrafts,
  validatePortionDrafts,
  validateServingCountDraft,
  type PortionDraft,
} from '../FoodLibrary/foodServingForm';
import { formatQuantityNumber } from '../../utils/mealQuantity';
import { API_BASE } from '../../api';

interface FoodLibraryModalProps {
  foods: FoodItem[];
  onClose: () => void;
  onFoodsChanged: () => void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

interface NewFoodForm {
  name: string;
  category: string;
  serving_desc: string;
  serving_weight_g: string;
  serving_count: string;
  serving_unit: string;
  serving_count_touched: boolean;
  serving_unit_touched: boolean;
  carbs_g: number | string;
  fat_g: number | string;
  protein_g: number | string;
  sugar_g: number | string;
  fiber_g: number | string;
  physical_form: FoodPhysicalForm;
}

// New items default to solid form (matches backend column default). Serving
// weight/count/unit and named portions are optional; untouched new metadata
// fields are omitted from requests so PUTs preserve stored values.
const EMPTY_FOOD_FORM: NewFoodForm = {
  name: '',
  category: 'Uncategorized',
  serving_desc: '',
  serving_weight_g: '',
  serving_count: '',
  serving_unit: '',
  serving_count_touched: false,
  serving_unit_touched: false,
  carbs_g: 0,
  fat_g: 0,
  protein_g: 0,
  sugar_g: 0,
  fiber_g: 0,
  physical_form: 'solid',
};

const FoodLibraryModal: React.FC<FoodLibraryModalProps> = ({ foods, onClose, onFoodsChanged, showNotification }) => {
  const [searchQuery, setSearchQuery] = useState('');
  const [editingFoodId, setEditingFoodId] = useState<number | null>(null);
  const [newFoodForm, setNewFoodForm] = useState<NewFoodForm>({ ...EMPTY_FOOD_FORM });
  const [portionDrafts, setPortionDrafts] = useState<PortionDraft[]>([]);
  const [portionsTouched, setPortionsTouched] = useState(false);
  const [portionsError, setPortionsError] = useState<string | null>(null);

  const resetFoodForm = () => {
    setNewFoodForm({ ...EMPTY_FOOD_FORM });
    setEditingFoodId(null);
    setPortionDrafts([]);
    setPortionsTouched(false);
    setPortionsError(null);
  };

  const startEditingFood = (f: FoodItem) => {
    setEditingFoodId(f.id);
    setNewFoodForm({
      name: f.name,
      category: f.category,
      serving_desc: f.serving_desc,
      serving_weight_g:
        f.serving_weight_g && f.serving_weight_g > 0 ? String(f.serving_weight_g) : '',
      serving_count:
        f.serving_count != null && f.serving_count > 0 ? formatQuantityNumber(f.serving_count) : '',
      serving_unit: f.serving_unit || '',
      serving_count_touched: false,
      serving_unit_touched: false,
      carbs_g: f.carbs_g,
      fat_g: f.fat_g,
      protein_g: f.protein_g,
      sugar_g: f.sugar_g,
      fiber_g: f.fiber_g,
      physical_form: f.physical_form || 'solid',
    });
    // Saved portions load as manual-mode drafts; untouched collections are
    // omitted from the PUT so unrelated edits never replace them.
    setPortionDrafts(portionDraftsFromFood(f));
    setPortionsTouched(false);
    setPortionsError(null);
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const editingFood = foods.find((f) => f.id === editingFoodId) ?? null;

    // Validate new metadata before any network call; keep all draft text on
    // failure rather than silently dropping rows.
    const countError = validateServingCountDraft(
      newFoodForm.serving_count,
      newFoodForm.serving_count_touched,
    );
    const portionError = validatePortionDrafts(portionDrafts);
    const firstError = countError ?? portionError;
    if (firstError) {
      setPortionsError(portionError);
      showNotification(firstError, 'error');
      return;
    }

    const parsedWeight = parseFloat(newFoodForm.serving_weight_g);
    const hasWeight = Number.isFinite(parsedWeight) && parsedWeight > 0;
    const editingHadWeight =
      editingFood != null && editingFood.serving_weight_g != null && editingFood.serving_weight_g > 0;
    // Legacy pointer field: an edited, user-cleared weight sends the
    // established numeric-zero clearing value; untouched weights are omitted.
    const weightPayload = hasWeight
      ? { serving_weight_g: parsedWeight }
      : editingFood != null && editingHadWeight
        ? { serving_weight_g: 0 }
        : {};

    const portionsChanged = editingFood != null ? portionsTouched : portionDrafts.length > 0;

    try {
      const url = editingFoodId ? `${API_BASE}/api/foods?id=${editingFoodId}` : `${API_BASE}/api/foods`;
      const method = editingFoodId ? 'PUT' : 'POST';
      const res = await fetch(url, {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: newFoodForm.name,
          category: newFoodForm.category,
          serving_desc: newFoodForm.serving_desc,
          carbs_g: parseFloat(newFoodForm.carbs_g.toString()) || 0,
          fat_g: parseFloat(newFoodForm.fat_g.toString()) || 0,
          protein_g: parseFloat(newFoodForm.protein_g.toString()) || 0,
          sugar_g: parseFloat(newFoodForm.sugar_g.toString()) || 0,
          fiber_g: parseFloat(newFoodForm.fiber_g.toString()) || 0,
          // Always send the form explicitly; new items default to 'solid'.
          physical_form: newFoodForm.physical_form || 'solid',
          ...weightPayload,
          ...buildServingCountPayload(newFoodForm.serving_count, newFoodForm.serving_count_touched),
          ...buildServingUnitPayload(newFoodForm.serving_unit, newFoodForm.serving_unit_touched),
          // Replacement document: omitted preserves the stored collection;
          // [] clears it; a populated array reconciles to exactly those rows.
          ...(portionsChanged ? { portions: serializePortionDrafts(portionDrafts) } : {}),
        })
      });
      if (res.ok) {
        showNotification(editingFoodId ? 'Food updated' : 'Food added to library', 'success');
        resetFoodForm();
        onFoodsChanged();
      } else {
        // Surface server validation failures instead of failing silently.
        let msg = `Failed to save food (${res.status})`;
        try {
          const data = await res.json();
          if (data?.message) msg = data.message;
          else if (data?.error) msg = data.error;
        } catch {
          // non-JSON body: keep the status-code message
        }
        showNotification(msg, 'error');
      }
    } catch {
      showNotification(editingFoodId ? 'Failed to update food' : 'Failed to add food', 'error');
    }
  };

  const handleDelete = async (id: number) => {
    try {
      const res = await fetch(`${API_BASE}/api/foods?id=${id}`, { method: 'DELETE' });
      if (res.ok) {
        showNotification('Food deleted', 'success');
        onFoodsChanged();
      }
    } catch {
      showNotification('Failed to delete food', 'error');
    }
  };

  const filteredFoods = foods.filter(f =>
    f.name.toLowerCase().includes(searchQuery.toLowerCase()) ||
    f.category.toLowerCase().includes(searchQuery.toLowerCase())
  );

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal-content" style={{ maxWidth: '600px' }}>
        <div className="modal-header">
          <h2>Food Library</h2>
          <button onClick={onClose} className="modal-close">✕</button>
        </div>

        <div style={{ marginBottom: '2rem' }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '1rem' }}>
            <h3 style={{ color: 'var(--text-primary)', margin: 0 }}>Saved Foods</h3>
            <input type="text" placeholder="Search foods..." value={searchQuery} onChange={e => setSearchQuery(e.target.value)}
              style={{ padding: '0.5rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-secondary)', color: 'var(--text-main)' }} />
          </div>
          {foods.length === 0 ? (
            <p style={{ color: 'var(--text-muted)' }}>No foods saved yet.</p>
          ) : (
            <div style={{ display: 'grid', gap: '0.5rem' }}>
              {filteredFoods.map(f => {
                const novaMeta = getNovaMeta(f.nova_group);
                const nutriMeta = getNutriscoreMeta(f.nutriscore_grade);
                return (
                <div key={f.id} style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', background: 'var(--bg-secondary)', padding: '0.75rem', borderRadius: '6px' }}>
                  <div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap' }}>
                      <strong>{f.name}</strong> <span style={{ color: 'var(--text-muted)' }}>({f.serving_desc})</span>
                      {novaMeta && (
                        <span className="quality-pill" title={isNovaComputed(f.nova_source) ? `${novaMeta.label} — ${EST_SOURCE_TOOLTIP_NOVA}` : novaMeta.label} style={{ color: novaMeta.color, background: novaMeta.bg, borderColor: novaMeta.border }}>
                          {novaMeta.short}
                          {isNovaComputed(f.nova_source) && <span className="quality-pill-est">est.</span>}
                        </span>
                      )}
                      {nutriMeta && (
                        <span className="quality-pill" title={isNutriScoreComputed(f.nutriscore_source) ? `${nutriMeta.label} — ${EST_SOURCE_TOOLTIP}` : nutriMeta.label} style={{ color: nutriMeta.color, background: nutriMeta.bg, borderColor: nutriMeta.border }}>
                          {nutriMeta.short}
                          {isNutriScoreComputed(f.nutriscore_source) && <span className="quality-pill-est">est.</span>}
                        </span>
                      )}
                    </div>
                    <span style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>
                      {f.category} | C: {f.carbs_g}g | F: {f.fat_g}g{f.saturated_fat_g != null ? ` (Sat ${f.saturated_fat_g}g)` : ''} | P: {f.protein_g}g | Fib: {f.fiber_g}g
                    </span>
                  </div>
                  <div style={{ display: 'flex', gap: '0.5rem' }}>
                    <button onClick={() => startEditingFood(f)}
                      style={{ background: 'var(--bg-color)', border: '1px solid var(--border-color)', color: 'var(--text-main)', cursor: 'pointer', padding: '0.25rem 0.5rem', borderRadius: '4px' }}>Edit</button>
                    <button onClick={() => { if (window.confirm(`Delete ${f.name}?`)) handleDelete(f.id); }}
                      style={{ background: 'none', border: 'none', color: '#ef4444', cursor: 'pointer', padding: '0.25rem 0.5rem' }}>Delete</button>
                  </div>
                </div>
                );
              })}
              {filteredFoods.length === 0 && (
                <p style={{ color: 'var(--text-muted)', textAlign: 'center', padding: '1rem' }}>No matching foods found.</p>
              )}
            </div>
          )}
        </div>

        <h3 style={{ color: 'var(--text-primary)', marginBottom: '1rem', borderTop: '1px solid var(--border-color)', paddingTop: '1.5rem' }}>{editingFoodId ? 'Edit Food' : 'Add New Food'}</h3>
        <form onSubmit={handleSubmit} style={{ display: 'grid', gap: '1rem' }}>
          <div style={{ display: 'grid', gridTemplateColumns: '2fr 1fr', gap: '1rem' }}>
            <div className="input-group"><label>Food Name</label><input type="text" required value={newFoodForm.name} onChange={e => setNewFoodForm({ ...newFoodForm, name: e.target.value })} placeholder="e.g. Medium Apple" /></div>
            <div className="input-group"><label>Category</label><input type="text" value={newFoodForm.category} onChange={e => setNewFoodForm({ ...newFoodForm, category: e.target.value })} placeholder="e.g. Breakfast" /></div>
          </div>
          <div className="input-group"><label>Serving Description</label><input type="text" required value={newFoodForm.serving_desc} onChange={e => setNewFoodForm({ ...newFoodForm, serving_desc: e.target.value })} placeholder="e.g. 1 apple (182g)" /></div>
          <div className="input-group">
            <label>Serving Weight (g) — optional</label>
            <input
              type="text"
              inputMode="decimal"
              autoComplete="off"
              value={newFoodForm.serving_weight_g}
              onChange={(e) => {
                const v = e.target.value;
                setNewFoodForm({ ...newFoodForm, serving_weight_g: v });
                // Weight changes recompute auto-mode portion multipliers only.
                setPortionDrafts((prev) => applyAutoMultipliers(prev, v));
              }}
              placeholder="e.g. 90"
            />
          </div>
          <FoodServingFields
            servingCount={newFoodForm.serving_count}
            servingUnit={newFoodForm.serving_unit}
            onServingCountChange={(v) => setNewFoodForm({ ...newFoodForm, serving_count: v, serving_count_touched: true })}
            onServingUnitChange={(v) => setNewFoodForm({ ...newFoodForm, serving_unit: v, serving_unit_touched: true })}
            baseWeightText={newFoodForm.serving_weight_g}
            portions={portionDrafts}
            onPortionsChange={(next) => {
              setPortionDrafts(next);
              setPortionsTouched(true);
            }}
            error={portionsError}
          />
          <div className="input-group">
            <label>Physical Form</label>
            <select
              value={newFoodForm.physical_form}
              onChange={e => setNewFoodForm({ ...newFoodForm, physical_form: e.target.value as FoodPhysicalForm })}
            >
              {PHYSICAL_FORMS.map(pf => (
                <option key={pf.value} value={pf.value}>{pf.label}</option>
              ))}
            </select>
          </div>
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '1rem' }}>
            <div className="input-group"><label>Carbohydrates (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.carbs_g} onChange={e => setNewFoodForm({ ...newFoodForm, carbs_g: parseFloat(e.target.value) || 0 })} /></div>
            <div className="input-group"><label>Sugar (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.sugar_g} onChange={e => setNewFoodForm({ ...newFoodForm, sugar_g: parseFloat(e.target.value) || 0 })} /></div>
            <div className="input-group"><label>Fat (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.fat_g} onChange={e => setNewFoodForm({ ...newFoodForm, fat_g: parseFloat(e.target.value) || 0 })} /></div>
            <div className="input-group"><label>Protein (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.protein_g} onChange={e => setNewFoodForm({ ...newFoodForm, protein_g: parseFloat(e.target.value) || 0 })} /></div>
            <div className="input-group"><label>Fiber (g)</label><input type="number" required min="0" step="0.1" value={newFoodForm.fiber_g} onChange={e => setNewFoodForm({ ...newFoodForm, fiber_g: parseFloat(e.target.value) || 0 })} /></div>
          </div>
          <div style={{ display: 'flex', gap: '1rem', marginTop: '0.5rem' }}>
            <button type="submit" className="primary" style={{ flex: 1 }}>{editingFoodId ? 'Update Food' : 'Save to Library'}</button>
            {editingFoodId && (
              <button type="button" onClick={resetFoodForm}
                style={{ background: 'var(--bg-secondary)', border: '1px solid var(--border-color)', color: 'var(--text-main)', cursor: 'pointer', padding: '0.75rem 1rem', borderRadius: '8px', flex: 0.5 }}>Cancel</button>
            )}
          </div>
        </form>
      </div>
    </div>
  );
};

export default FoodLibraryModal;
