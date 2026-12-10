import { describe, expect, it } from 'vitest';
import { isVersionOutdated } from './versionCheck';

describe('isVersionOutdated', () => {
  it('ignores mismatches when the bundled version is unset (local dev)', () => {
    expect(isVersionOutdated(undefined, '20261210T210000Z')).toBe(false);
    expect(isVersionOutdated('', 'abc1234')).toBe(false);
  });

  it('ignores missing or malformed remote versions', () => {
    expect(isVersionOutdated('abc1234', undefined)).toBe(false);
    expect(isVersionOutdated('abc1234', null)).toBe(false);
    expect(isVersionOutdated('abc1234', 1234)).toBe(false);
    expect(isVersionOutdated('abc1234', '')).toBe(false);
    expect(isVersionOutdated('abc1234', { version: 'nested' })).toBe(false);
  });

  it('reports an update when the remote version differs from the bundled one', () => {
    expect(isVersionOutdated('abc1234', 'def5678')).toBe(true);
    expect(isVersionOutdated('20261210T210000Z', '20261210T220000Z')).toBe(true);
  });

  it('reports no update when the versions match', () => {
    expect(isVersionOutdated('abc1234', 'abc1234')).toBe(false);
    expect(isVersionOutdated('20261210T210000Z', '20261210T210000Z')).toBe(false);
  });
});
