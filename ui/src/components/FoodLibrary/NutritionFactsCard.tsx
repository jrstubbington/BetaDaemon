import React from 'react';
import type { FoodItem } from '../../types';

interface NutritionFactsCardProps {
  food: FoodItem;
}

const fmtG = (v: number): string => {
  const n = Number.isFinite(v) ? Math.max(0, v) : 0;
  return Number.isInteger(n) ? `${n}g` : `${n.toFixed(1)}g`;
};

const NutritionFactsCard: React.FC<NutritionFactsCardProps> = ({ food }) => {
  const carbs = Math.max(0, food.carbs_g || 0);
  const fat = Math.max(0, food.fat_g || 0);
  const protein = Math.max(0, food.protein_g || 0);
  const fiber = Math.max(0, food.fiber_g || 0);
  const sugar = Math.max(0, food.sugar_g || 0);

  const carbKcal = carbs * 4;
  const fatKcal = fat * 9;
  const protKcal = protein * 4;
  const totalKcal = Math.round(carbKcal + fatKcal + protKcal);

  const denom = carbKcal + fatKcal + protKcal;
  const carbPct = denom > 0 ? Math.round((carbKcal / denom) * 100) : 0;
  const fatPct = denom > 0 ? Math.round((fatKcal / denom) * 100) : 0;
  const protPct = denom > 0 ? Math.max(0, 100 - carbPct - fatPct) : 0;

  const dvFat = Math.round((fat / 78) * 100);
  const satFat = food.saturated_fat_g != null && Number.isFinite(food.saturated_fat_g)
    ? Math.max(0, food.saturated_fat_g)
    : null;
  const dvSatFat = satFat != null ? Math.round((satFat / 20) * 100) : null;
  const sodiumMg = food.sodium_mg != null && Number.isFinite(food.sodium_mg)
    ? Math.max(0, food.sodium_mg)
    : null;
  const dvSodium = sodiumMg != null ? Math.round((sodiumMg / 2300) * 100) : null;
  const caffeineMg = food.caffeine_mg != null && Number.isFinite(food.caffeine_mg) && food.caffeine_mg > 0
    ? food.caffeine_mg
    : null;
  const alcoholGrams = food.alcohol_grams != null && Number.isFinite(food.alcohol_grams) && food.alcohol_grams > 0
    ? food.alcohol_grams
    : null;
  const dvCarbs = Math.round((carbs / 275) * 100);
  const dvFiber = Math.round((fiber / 28) * 100);
  const dvProtein = Math.round((protein / 50) * 100);

  return (
    <div className="fda-card" aria-label="Nutrition Facts">
      <div className="fda-card-header">
        <div className="fda-title">Nutrition Facts</div>
        <div className="fda-serving-row">
          <span>Serving size</span>
          <strong className="fda-serving-value tabular-nums">
            {food.serving_desc || '1 serving'}
            {food.serving_weight_g && food.serving_weight_g > 0 ? ` (${food.serving_weight_g}g)` : ''}
          </strong>
        </div>
      </div>

      <div className="fda-calories-row">
        <div>
          <div className="fda-amt-label">Amount per serving</div>
          <div className="fda-cal-label">Calories (est.)</div>
        </div>
        <div className="fda-cal-value tabular-nums">{totalKcal}</div>
      </div>

      <div className="fda-dv-header">
        <span>% Daily Value*</span>
      </div>

      <div className="fda-rows">
        <div className="fda-row fda-row-major">
          <span className="fda-row-label">
            <strong>Total Fat</strong> <span className="tabular-nums">{fmtG(fat)}</span>
          </span>
          <span className="fda-dv tabular-nums">{dvFat}%</span>
        </div>

        {satFat != null && (
          <div className="fda-row fda-row-sub">
            <span className="fda-row-label">
              Saturated Fat <span className="tabular-nums">{fmtG(satFat)}</span>
            </span>
            <span className="fda-dv tabular-nums">{dvSatFat}%</span>
          </div>
        )}

        {sodiumMg != null && (
          <div className="fda-row fda-row-major">
            <span className="fda-row-label">
              <strong>Sodium</strong> <span className="tabular-nums">{Math.round(sodiumMg)} mg</span>
            </span>
            <span className="fda-dv tabular-nums">{dvSodium}%</span>
          </div>
        )}

        <div className="fda-row fda-row-major">
          <span className="fda-row-label">
            <strong>Total Carbohydrate</strong> <span className="tabular-nums">{fmtG(carbs)}</span>
          </span>
          <span className="fda-dv tabular-nums">{dvCarbs}%</span>
        </div>

        <div className="fda-row fda-row-sub">
          <span className="fda-row-label">
            Dietary Fiber <span className="tabular-nums">{fmtG(fiber)}</span>
          </span>
          <span className="fda-dv tabular-nums">{dvFiber}%</span>
        </div>

        <div className="fda-row fda-row-sub">
          <span className="fda-row-label">
            Total Sugars <span className="tabular-nums">{fmtG(sugar)}</span>
          </span>
          <span className="fda-dv tabular-nums">—</span>
        </div>

        <div className="fda-row fda-row-major fda-row-last">
          <span className="fda-row-label">
            <strong>Protein</strong> <span className="tabular-nums">{fmtG(protein)}</span>
          </span>
          <span className="fda-dv tabular-nums">{dvProtein}%</span>
        </div>

        {caffeineMg != null && (
          <div className="fda-row fda-row-sub">
            <span className="fda-row-label">
              Caffeine <span className="tabular-nums">{Math.round(caffeineMg)} mg</span>
            </span>
            <span className="fda-dv tabular-nums">—</span>
          </div>
        )}

        {alcoholGrams != null && (
          <div className="fda-row fda-row-sub">
            <span className="fda-row-label">
              Alcohol <span className="tabular-nums">{Math.round(alcoholGrams * 10) / 10} g</span>
            </span>
            <span className="fda-dv tabular-nums">—</span>
          </div>
        )}
      </div>

      <div className="fda-macro-breakdown">
        <div className="fda-macro-bar" aria-label="Caloric macro split">
          {denom > 0 ? (
            <>
              <div style={{ width: `${carbPct}%`, background: '#38bdf8' }} title={`Carbs ${carbPct}%`} />
              <div style={{ width: `${fatPct}%`, background: '#f59e0b' }} title={`Fat ${fatPct}%`} />
              <div style={{ width: `${protPct}%`, background: '#10b981' }} title={`Protein ${protPct}%`} />
            </>
          ) : (
            <div style={{ width: '100%', background: 'var(--border-subtle)' }} />
          )}
        </div>
        <div className="fda-macro-legend tabular-nums">
          <span>
            <i style={{ background: '#38bdf8' }} /> Carbs {carbPct}%
          </span>
          <span>
            <i style={{ background: '#f59e0b' }} /> Fat {fatPct}%
          </span>
          <span>
            <i style={{ background: '#10b981' }} /> Protein {protPct}%
          </span>
        </div>
      </div>
    </div>
  );
};

export default NutritionFactsCard;
