import React, { useState } from 'react';
import { X } from 'lucide-react';
import { GI_TIERS } from '../FoodLibrary/giTiers';
import type { FoodItem } from '../../types';

interface FastAddModalProps {
  foods: FoodItem[];
  onSelectFood: (food: FoodItem) => void;
  onClose: () => void;
}

const FastAddModal: React.FC<FastAddModalProps> = ({ foods, onSelectFood, onClose }) => {
  const [searchQuery, setSearchQuery] = useState('');

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal-content" style={{ width: '95%', maxWidth: '880px' }}>
        <div className="modal-header" style={{ borderBottom: '1px solid var(--border-subtle)', paddingBottom: '0.85rem' }}>
          <h2>Fast Add Menu</h2>
          <button type="button" onClick={onClose} className="modal-close"><X size={18} /></button>
        </div>

        <div style={{ marginBottom: '1.25rem' }}>
          <input
            type="text"
            placeholder="Search foods or categories..."
            value={searchQuery}
            onChange={e => setSearchQuery(e.target.value)}
            style={{ width: '100%', padding: '0.65rem 0.85rem', borderRadius: '9px', border: '1px solid var(--border-subtle)', background: 'var(--bg-inset)', color: 'var(--text-main)', fontSize: '0.92rem' }}
          />
        </div>

        {foods.length === 0 ? (
          <p style={{ color: 'var(--text-muted)', textAlign: 'center', padding: '2rem' }}>No foods in library. Add foods using the Food Library button first.</p>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem' }}>
            {Object.entries(foods.filter(f => f.name.toLowerCase().includes(searchQuery.toLowerCase()) || f.category.toLowerCase().includes(searchQuery.toLowerCase())).reduce((acc, f) => {
              const cat = f.category || 'Uncategorized';
              if (!acc[cat]) acc[cat] = [];
              acc[cat].push(f);
              return acc;
            }, {} as Record<string, FoodItem[]>)).sort((a, b) => a[0].localeCompare(b[0])).map(([category, catFoods]) => (
              <div key={category}>
                <h3 style={{ margin: '0 0 0.75rem 0', color: 'var(--text-main)', fontSize: '0.95rem', fontFamily: 'var(--font-title)', borderBottom: '1px solid var(--border-subtle)', paddingBottom: '0.4rem' }}>{category}</h3>
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(240px, 1fr))', gap: '0.75rem' }}>
                  {catFoods.map(f => (
                    <button
                      key={f.id}
                      type="button"
                      className="fast-add-food-btn"
                      onClick={() => onSelectFood(f)}
                    >
                      <span style={{ fontWeight: 700, color: 'var(--text-main)', fontSize: '0.94rem' }}>{f.name}{f.gi_tier && (() => { const tier = GI_TIERS.find(t => t.value === f.gi_tier); return tier ? <span style={{ marginLeft: '0.4rem', fontSize: '0.78rem' }} title={tier.label}>{tier.badge}</span> : null; })()}</span>
                      <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)' }}>{f.serving_desc}</span>
                      <div className="tabular-nums" style={{ display: 'flex', gap: '0.5rem', marginTop: '0.35rem', fontSize: '0.78rem', width: '100%', justifyContent: 'space-between' }}>
                        <span style={{ color: 'var(--accent-primary)', fontWeight: 600 }}>C: {f.carbs_g}g</span>
                        <span style={{ color: 'var(--text-muted)' }}>P: {f.protein_g}g</span>
                        <span style={{ color: 'var(--text-muted)' }}>Fib: {f.fiber_g}g</span>
                        <span style={{ color: 'var(--text-muted)' }}>F: {f.fat_g}g</span>
                        {(f.alcohol_grams ?? 0) > 0 && (
                          <span style={{ color: 'var(--text-muted)' }}>Alc: {Math.round(f.alcohol_grams! * 10) / 10}g</span>
                        )}
                      </div>
                    </button>
                  ))}
                </div>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
};

export default FastAddModal;
