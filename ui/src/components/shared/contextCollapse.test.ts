import { describe, expect, it } from 'vitest';
import { resolveContextCollapsed } from './contextCollapse';

describe('resolveContextCollapsed mobile-only default', () => {
  it('defaults to collapsed on mobile widths when never toggled', () => {
    expect(resolveContextCollapsed(true, true, null)).toBe(true);
  });

  it('honors an explicit user override on mobile', () => {
    expect(resolveContextCollapsed(true, true, false)).toBe(false);
    expect(resolveContextCollapsed(true, true, true)).toBe(true);
  });

  it('stays expanded on desktop regardless of any override', () => {
    expect(resolveContextCollapsed(true, false, null)).toBe(false);
    expect(resolveContextCollapsed(true, false, true)).toBe(false);
  });

  it('never collapses when the collapsible feature is disabled', () => {
    expect(resolveContextCollapsed(false, true, null)).toBe(false);
    expect(resolveContextCollapsed(false, true, true)).toBe(false);
  });
});
