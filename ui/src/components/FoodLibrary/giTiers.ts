import type { FoodPhysicalForm } from '../../types';

export interface GITierOption {
  value: string;
  label: string;
  shortLabel: string;
  badge: string;
  color: string;
  gi: number;
  examples?: string;
}

export const GI_TIERS: GITierOption[] = [
  {
    value: '',
    label: 'Auto (from macros)',
    shortLabel: 'Auto',
    badge: '🔄',
    color: 'var(--text-muted)',
    gi: 0,
  },
  {
    value: 'rapid',
    label: '⚡ Rapid (GI 85+)',
    shortLabel: 'Rapid',
    badge: '⚡',
    color: '#ef4444',
    gi: 90,
    examples:
      'Liquids and pure sugars only: glucose tabs, juice, soda, sports drinks, candy, fruit snacks, honey',
  },
  {
    value: 'fast',
    label: '🔥 Fast (GI 65–84)',
    shortLabel: 'Fast',
    badge: '🔥',
    color: '#f59e0b',
    gi: 75,
    examples:
      'Refined/baked starches: white bread, potatoes, crackers, pastries, white rice, cornflakes, pretzels',
  },
  {
    value: 'medium',
    label: '⚖️ Medium (GI 45–64)',
    shortLabel: 'Medium',
    badge: '⚖️',
    color: '#10b981',
    gi: 55,
    examples:
      'Pasta, oatmeal, banana, whole wheat bread, sweet potato — plus mixed/fatty foods (pizza, burritos, fried foods) so the fat brake works properly',
  },
  {
    value: 'slow',
    label: '🐢 Slow (GI 30–44)',
    shortLabel: 'Slow',
    badge: '🐢',
    color: '#0ea5e9',
    gi: 37,
    examples: 'Lentils, black beans, chickpeas, apples, oranges, pears, milk, yogurt, carrots',
  },
  {
    value: 'very_slow',
    label: '🪨 Very Slow (GI <30)',
    shortLabel: 'Very Slow',
    badge: '🪨',
    color: '#8b5cf6',
    gi: 22,
    examples: 'Nuts, seeds, hummus, broccoli, avocado, cheese, eggs, meat, leafy greens',
  },
];

export const giTierToIndex = (tier: string): number => {
  switch (tier) {
    case 'rapid':
      return 90;
    case 'fast':
      return 75;
    case 'medium':
      return 55;
    case 'slow':
      return 37;
    case 'very_slow':
      return 22;
    default:
      return 0;
  }
};

export const getGITierMeta = (tier?: string): GITierOption => {
  const found = GI_TIERS.find((t) => t.value === (tier || ''));
  return found ?? GI_TIERS[0];
};

export const formatSourceLabel = (
  source?: string
): { short: string; full: string; tone: 'off' | 'usda' | 'vlm' | 'manual' } => {
  switch (source) {
    case 'openfoodfacts':
      return { short: 'OFF', full: 'Open Food Facts', tone: 'off' };
    case 'usda_fdc':
      return { short: 'USDA FDC', full: 'USDA FDC', tone: 'usda' };
    case 'vlm_scan':
      return { short: 'VLM', full: 'Local VLM Scan', tone: 'vlm' };
    default:
      return { short: 'Manual', full: 'Manual Entry', tone: 'manual' };
  }
};

export interface FoodQualityBadgeMeta {
  short: string;
  label: string;
  color: string;
  bg: string;
  border: string;
}

// ── Physical form (Nutri-Score beverage scoring category) ──

export interface PhysicalFormOption {
  value: FoodPhysicalForm;
  label: string;
}

export const PHYSICAL_FORMS: PhysicalFormOption[] = [
  { value: 'solid', label: 'Solid' },
  { value: 'semi_solid', label: 'Semi-Solid' },
  { value: 'liquid', label: 'Liquid' },
];

export const getPhysicalFormMeta = (form?: string | null): PhysicalFormOption =>
  PHYSICAL_FORMS.find((f) => f.value === (form || 'solid')) ?? PHYSICAL_FORMS[0];

// ── Computed-source indicator (est.) ──

/** True when the Nutri-Score grade was locally computed (not OFF / not user-set). */
export const isNutriScoreComputed = (source?: string | null): boolean => source === 'computed';

/** True when the NOVA group was locally computed from ingredients (not OFF / not user-set). */
export const isNovaComputed = (source?: string | null): boolean => source === 'computed_ingredients';

export const EST_SOURCE_TOOLTIP =
  'Estimated from nutrition data (not official Open Food Facts)';

export const EST_SOURCE_TOOLTIP_NOVA =
  'Estimated from ingredients (not official Open Food Facts)';

export const getNovaMeta = (group?: number | null): FoodQualityBadgeMeta | null => {
  switch (group) {
    case 1:
      return {
        short: 'NOVA 1',
        label: 'Unprocessed / Minimally Processed',
        color: '#10b981',
        bg: 'rgba(16, 185, 129, 0.1)',
        border: 'rgba(16, 185, 129, 0.35)',
      };
    case 2:
      return {
        short: 'NOVA 2',
        label: 'Processed Culinary Ingredient',
        color: '#0ea5e9',
        bg: 'rgba(14, 165, 233, 0.1)',
        border: 'rgba(14, 165, 233, 0.35)',
      };
    case 3:
      return {
        short: 'NOVA 3',
        label: 'Processed Food',
        color: '#f59e0b',
        bg: 'rgba(245, 158, 11, 0.1)',
        border: 'rgba(245, 158, 11, 0.35)',
      };
    case 4:
      return {
        short: 'NOVA 4',
        label: 'Ultra-Processed Food',
        color: '#ef4444',
        bg: 'rgba(239, 68, 68, 0.1)',
        border: 'rgba(239, 68, 68, 0.35)',
      };
    default:
      return null;
  }
};

export const getNutriscoreMeta = (grade?: string): FoodQualityBadgeMeta | null => {
  switch ((grade || '').trim().toLowerCase()) {
    case 'a':
      return {
        short: 'NS A',
        label: 'Nutri-Score A',
        color: '#10b981',
        bg: 'rgba(16, 185, 129, 0.1)',
        border: 'rgba(16, 185, 129, 0.35)',
      };
    case 'b':
      return {
        short: 'NS B',
        label: 'Nutri-Score B',
        color: '#84cc16',
        bg: 'rgba(132, 204, 22, 0.1)',
        border: 'rgba(132, 204, 22, 0.35)',
      };
    case 'c':
      return {
        short: 'NS C',
        label: 'Nutri-Score C',
        color: '#eab308',
        bg: 'rgba(234, 179, 8, 0.1)',
        border: 'rgba(234, 179, 8, 0.35)',
      };
    case 'd':
      return {
        short: 'NS D',
        label: 'Nutri-Score D',
        color: '#f97316',
        bg: 'rgba(249, 115, 22, 0.1)',
        border: 'rgba(249, 115, 22, 0.35)',
      };
    case 'e':
      return {
        short: 'NS E',
        label: 'Nutri-Score E',
        color: '#ef4444',
        bg: 'rgba(239, 68, 68, 0.1)',
        border: 'rgba(239, 68, 68, 0.35)',
      };
    default:
      return null;
  }
};

export const COMMON_FOOD_CATEGORIES = [
  'Uncategorized',
  'Breakfast',
  'Beverages',
  'Rescue/Fast Sugar',
  'Snacks',
  'Grains & Pasta',
  'Fruits',
  'Vegetables',
  'Dairy',
  'Meals & Entrees',
];
