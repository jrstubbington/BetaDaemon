// Colocated Vitest tests for fetchPumpProfile (provider/pump abstraction
// plan, step 2.11): the endpoint must never blank the dosing UI — any failure
// falls back to DEFAULT_PUMP_PROFILE, which mirrors the core service's
// delivery.DefaultProfile() exactly.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PUMP_PROFILE, fetchPumpProfile } from './api';
import type { PumpProfile } from './types';

const realFetch = globalThis.fetch;

afterEach(() => {
  globalThis.fetch = realFetch;
  vi.restoreAllMocks();
});

/** Mirror of pkg/delivery TandemTSlim() — a non-default profile to prove passthrough. */
const TANDEM_PROFILE: PumpProfile = {
  ...DEFAULT_PUMP_PROFILE,
  name: 'tandem-t-slim',
  modality: 'tube_pump',
  bolus_step_u: 0.01,
  site_life_hours: 72,
};

describe('fetchPumpProfile', () => {
  it('returns the served profile on success', async () => {
    globalThis.fetch = vi.fn(async () =>
      new Response(JSON.stringify(TANDEM_PROFILE), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    ) as typeof fetch;
    const profile = await fetchPumpProfile();
    expect(profile).toEqual(TANDEM_PROFILE);
    expect(profile.bolus_step_u).toBe(0.01);
  });

  it('falls back to the default profile on server errors (missing route / 500)', async () => {
    globalThis.fetch = vi.fn(async () => new Response('boom', { status: 500 })) as typeof fetch;
    const profile = await fetchPumpProfile();
    expect(profile).toEqual(DEFAULT_PUMP_PROFILE);
    expect(profile.bolus_step_u).toBe(0.1);
    expect(profile.supports_extended).toBe(true);
    expect(profile.site_life_hours).toBe(168);
  });

  it('falls back to the default profile on transport failures', async () => {
    globalThis.fetch = vi.fn(async () => {
      throw new TypeError('network down');
    }) as typeof fetch;
    const profile = await fetchPumpProfile();
    expect(profile).toEqual(DEFAULT_PUMP_PROFILE);
  });

  it('falls back to the default profile on non-JSON responses', async () => {
    globalThis.fetch = vi.fn(async () => new Response('<html>gateway error</html>', { status: 200 })) as typeof fetch;
    const profile = await fetchPumpProfile();
    expect(profile).toEqual(DEFAULT_PUMP_PROFILE);
  });
});
