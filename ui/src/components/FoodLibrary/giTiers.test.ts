import { describe, expect, it } from 'vitest';
import { formatSourceLabel, getGITierMeta, giTierToIndex } from './giTiers';

describe('giTierToIndex', () => {
  it.each([
    ['rapid', 90],
    ['fast', 75],
    ['medium', 55],
    ['slow', 37],
    ['very_slow', 22],
    // Auto and unknown tiers resolve to 0 so the backend macro inference
    // (TierFromGI remains the source of truth) can run.
    ['', 0],
    ['unknown-tier', 0],
  ])('maps tier %s to canonical GI %d', (tier, expected) => {
    expect(giTierToIndex(tier)).toBe(expected);
  });
});

describe('getGITierMeta', () => {
  it('keeps rapid at GI 85+ with liquid/sugar/candy examples', () => {
    const meta = getGITierMeta('rapid');
    expect(meta.label).toContain('85+');
    const examples = meta.examples?.toLowerCase() ?? '';
    expect(examples).toContain('liquid');
    expect(examples).toContain('sugar');
    expect(examples).toContain('candy');
  });

  it('lists refined/baked starches (bread, potatoes, crackers, pastries) for fast', () => {
    const meta = getGITierMeta('fast');
    expect(meta.label).toContain('GI 65');
    const examples = meta.examples?.toLowerCase() ?? '';
    expect(examples).toContain('bread');
    expect(examples).toContain('potatoes');
    expect(examples).toContain('crackers');
    expect(examples).toContain('pastries');
  });

  it('falls back to the auto tier for unknown values', () => {
    const meta = getGITierMeta('nope');
    expect(meta.value).toBe('');
    expect(meta.label).toContain('Auto');
  });
});

describe('formatSourceLabel', () => {
  it.each([
    ['openfoodfacts', 'OFF', 'Open Food Facts', 'off'],
    ['usda_fdc', 'USDA FDC', 'USDA FDC', 'usda'],
    ['vlm_scan', 'VLM', 'Local VLM Scan', 'vlm'],
    ['manual', 'Manual', 'Manual Entry', 'manual'],
    [undefined, 'Manual', 'Manual Entry', 'manual'],
  ])('formats source %s', (source, short, full, tone) => {
    expect(formatSourceLabel(source)).toEqual({ short, full, tone });
  });
});
