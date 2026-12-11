// Colocated Vitest tests for the Web Push preferences API (GET/PUT
// /api/push/preferences). Unlike fetchPumpProfile, load/save errors must
// PROPAGATE: the Profile → Notifications panel uses them for explicit
// loading/saved/error feedback instead of silently falling back.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PUSH_PREFERENCES, fetchPushPreferences, savePushPreferences } from './api';

const realFetch = globalThis.fetch;

afterEach(() => {
  globalThis.fetch = realFetch;
  vi.restoreAllMocks();
});

describe('fetchPushPreferences', () => {
  it('returns the served preferences from GET /api/push/preferences', async () => {
    const served = {
      ...DEFAULT_PUSH_PREFERENCES,
      quiet_hours_enabled: true,
      quiet_start: '22:00',
      quiet_end: '06:30',
      uncertainty_high: true,
    };
    const mock = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>(
      async () =>
        new Response(JSON.stringify(served), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
    );
    globalThis.fetch = mock as unknown as typeof fetch;

    const prefs = await fetchPushPreferences();
    expect(prefs).toEqual(served);
    expect(prefs.quiet_hours_enabled).toBe(true);
    expect(prefs.quiet_start).toBe('22:00');
    expect(mock.mock.calls[0][0]).toBe('/api/push/preferences');
  });

  it('propagates server errors so the UI can show load-error feedback', async () => {
    globalThis.fetch = vi.fn(async () => new Response('boom', { status: 500 })) as typeof fetch;
    await expect(fetchPushPreferences()).rejects.toThrow();
  });

  it('propagates transport failures so the UI can show load-error feedback', async () => {
    globalThis.fetch = vi.fn(async () => {
      throw new TypeError('network down');
    }) as typeof fetch;
    await expect(fetchPushPreferences()).rejects.toThrow();
  });
});

describe('savePushPreferences', () => {
  it('PUTs the full preference payload to /api/push/preferences', async () => {
    const mock = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>(
      async () =>
        new Response(JSON.stringify(DEFAULT_PUSH_PREFERENCES), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
    );
    globalThis.fetch = mock as unknown as typeof fetch;

    await savePushPreferences(DEFAULT_PUSH_PREFERENCES);
    expect(mock.mock.calls[0][0]).toBe('/api/push/preferences');
    const init = mock.mock.calls[0][1] as RequestInit;
    expect(init.method).toBe('PUT');
    expect(JSON.parse(String(init.body))).toEqual(DEFAULT_PUSH_PREFERENCES);
  });

  it('propagates save errors so the UI can show save-error feedback', async () => {
    globalThis.fetch = vi.fn(async () => new Response('boom', { status: 500 })) as typeof fetch;
    await expect(savePushPreferences(DEFAULT_PUSH_PREFERENCES)).rejects.toThrow();
  });
});
