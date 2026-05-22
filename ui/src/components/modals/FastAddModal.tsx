import React, { useState } from 'react';
import type { FoodItem, MealComponent } from '../../types';

interface FastAddModalProps {
  foods: FoodItem[];
  onClose: () => void;
  onAddFood: (component: MealComponent) => void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const FastAddModal: React.FC<FastAddModalProps> = ({ foods, onClose, onAddFood, showNotification }) => {
  const [searchQuery, setSearchQuery] = useState('');

  const filteredFoods = foods.filter(f =>
    f.name.toLowerCase().includes(searchQuery.toLowerCase()) ||
    f.category.toLowerCase().includes(searchQuery.toLowerCase())
  );

  const grouped = filteredFoods.reduce((acc, f) => {
    const cat = f.category || 'Uncategorized';
    if (!acc[cat]) acc[cat] = [];
    acc[cat].push(f);
    return acc;
  }, {} as Record<string, FoodItem[]>);

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal-content" style={{ maxWidth: '900px' }}>
        <div className="modal-header">
          <h2>Fast Add Menu</h2>
          <button onClick={onClose} className="modal-close">✕</button>
        </div>

        <div style={{ marginBottom: '2rem' }}>
          <input
            type="text"
            placeholder="Search foods or categories..."
            value={searchQuery}
            onChange={e => setSearchQuery(e.target.value)}
            style={{ width: '100%', padding: '0.75rem', borderRadius: '8px', border: '1px solid var(--border-color)', background: 'var(--bg-secondary)', color: 'var(--text-main)', fontSize: '1rem' }}
          />
        </div>

        {foods.length === 0 ? (
          <p style={{ color: 'var(--text-muted)', textAlign: 'center', padding: '2rem' }}>No foods in library. Add foods using the Food Library button first!</p>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '2rem' }}>
            {Object.entries(grouped).sort((a, b) => a[0].localeCompare(b[0])).map(([category, catFoods]) => (
              <div key={category}>
                <h3 style={{ margin: '0 0 1rem 0', color: 'var(--text-primary)', borderBottom: '1px solid var(--border-color)', paddingBottom: '0.5rem' }}>{category}</h3>
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(250px, 1fr))', gap: '1rem' }}>
                  {catFoods.map(f => (
                    <button
                      key={f.id}
                      type="button"
                      onClick={() => {
                        onAddFood({ foodId: f.id, servings: 1 });
                        showNotification(`Added ${f.name} to meal`, 'success');
                      }}
                      className="fast-add-food-btn"
                    >
                      <span style={{ fontWeight: 700, color: 'var(--text-main)', fontSize: '1rem' }}>{f.name}</span>
                      <span style={{ fontSize: '0.85rem', color: 'var(--text-muted)' }}>{f.serving_desc}</span>
                      <div style={{ display: 'flex', gap: '0.5rem', marginTop: '0.5rem', fontSize: '0.8rem', width: '100%', justifyContent: 'space-between' }}>
                        <span style={{ color: 'var(--accent-secondary)' }}>C: {f.carbs_g}g</span>
                        <span style={{ color: 'var(--text-muted)' }}>P: {f.protein_g}g</span>
                        <span style={{ color: 'var(--text-muted)' }}>Fib: {f.fiber_g}g</span>
                        <span style={{ color: 'var(--text-muted)' }}>F: {f.fat_g}g</span>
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
