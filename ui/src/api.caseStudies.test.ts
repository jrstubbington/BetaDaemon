import { afterEach, describe, expect, it, vi } from 'vitest';
import { fetchCaseStudies } from './api';

const realFetch = globalThis.fetch;

afterEach(() => {
  globalThis.fetch = realFetch;
  vi.restoreAllMocks();
});

describe('fetchCaseStudies', () => {
  it('defaults causal_ism to false and passes through causalIsm/appliedIsm fields', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      void input;
      return new Response(JSON.stringify({ modelName: 'Stubbington-Padova', causalIsm: false, windows: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    });
    globalThis.fetch = fetchMock as typeof fetch;

    const resp = await fetchCaseStudies(true, 'dynamic');
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/casestudies?auto_basal=true&window_mode=dynamic&causal_ism=false');
    expect(resp.causalIsm).toBe(false);
  });

  it('sends causal_ism=true when requested and preserves appliedIsm', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      void input;
      return new Response(JSON.stringify({
        modelName: 'Stubbington-Padova (Auto-Basal Sim) · Causal ISM',
        causalIsm: true,
        windows: [{ caseStudyId: 128, appliedIsm: 1.42 }],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    });
    globalThis.fetch = fetchMock as typeof fetch;

    const resp = await fetchCaseStudies(true, 'dynamic', undefined, true);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/casestudies?auto_basal=true&window_mode=dynamic&causal_ism=true');
    expect(resp.causalIsm).toBe(true);
    expect(resp.windows[0]?.appliedIsm).toBeCloseTo(1.42, 6);
  });
});
