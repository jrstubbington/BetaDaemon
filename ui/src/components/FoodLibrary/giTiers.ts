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
    examples: 'Glucose tabs, juice, Gatorade, fruit snacks, candy, soda, instant rice',
  },
  {
    value: 'fast',
    label: '🔥 Fast (GI 65–84)',
    shortLabel: 'Fast',
    badge: '🔥',
    color: '#f59e0b',
    gi: 75,
    examples: 'White rice, white bread, cornflakes, pretzels, plain bagels (low-fat refined starches only)',
  },
  {
    value: 'medium',
    label: '⚖️ Medium (GI 45–64)',
    shortLabel: 'Medium',
    badge: '⚖️',
    color: '#10b981',
    gi: 55,
    examples:
      'Pasta, oatmeal, banana, whole wheat bread, sweet potato — plus mixed/fatty foods (pizza, burritos, crackers, fried foods) so the fat brake works properly',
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

export const formatSourceLabel = (source?: string): { short: string; full: string; tone: 'off' | 'vlm' | 'manual' } => {
  switch (source) {
    case 'openfoodfacts':
      return { short: 'OFF', full: 'Open Food Facts', tone: 'off' };
    case 'vlm_scan':
      return { short: 'VLM', full: 'Local VLM Scan', tone: 'vlm' };
    default:
      return { short: 'Manual', full: 'Manual Entry', tone: 'manual' };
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
