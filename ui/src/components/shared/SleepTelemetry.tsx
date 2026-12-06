import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Moon } from 'lucide-react';
import { fetchSleepSummary } from '../../api';
import type { SleepSummary } from '../../api';
import { useDocumentVisible } from '../../hooks/useDocumentVisible';

// Observational sleep telemetry chip. Display-only: the trailing-24h union of
// recorded session intervals (including awake periods) is never a model input.
// It owns its abortable fetch lifecycle, separate from the Dashboard's
// clinical Promise-all loader, so a sleep error can never suppress glucose or
// state rendering.

const REFRESH_MS = 60000;

const isAbortError = (err: unknown): boolean => err instanceof Error && err.name === 'AbortError';

/** Formats fractional union minutes as compact hours/minutes. */
const formatSleepMinutes = (totalMin: number): string => {
  const total = Math.round(totalMin);
  if (!Number.isFinite(total) || total < 0) return '—';
  const h = Math.floor(total / 60);
  const m = total % 60;
  if (h === 0) return `${m}m`;
  return `${h}h ${m}m`;
};

const SLEEP_CHIP_TITLE =
  'Elapsed recorded sleep-session intervals in the trailing 24 hours, including awake periods. Not a measured time-asleep estimate.';

export const SleepSummaryChip: React.FC = () => {
  const [summary, setSummary] = useState<SleepSummary | null>(null);
  const [unavailable, setUnavailable] = useState<boolean>(false);
  const isDocumentVisible = useDocumentVisible();
  const mountedRef = useRef(true);
  const inFlightRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadSummary = useCallback(async (signal?: AbortSignal) => {
    if (inFlightRef.current) return;
    inFlightRef.current = true;
    try {
      const resp = await fetchSleepSummary(undefined, signal);
      if (signal?.aborted || !mountedRef.current) return;
      setSummary(resp);
      setUnavailable(false);
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current) return;
      // Missing route / network / schema failure is an explicit unavailable
      // state — never rendered as "0h" sleep.
      setUnavailable(true);
    } finally {
      inFlightRef.current = false;
    }
  }, []);

  // Refresh on mount and whenever the tab becomes visible; while visible,
  // poll at the established 60-second Dashboard cadence with abort and
  // in-flight protection. Timers and stale requests are cleaned up on
  // unmount / visibility change. The initial load is deferred so no state
  // update happens synchronously inside the effect body.
  useEffect(() => {
    if (!isDocumentVisible) return;
    const controller = new AbortController();
    const timer = setTimeout(() => {
      loadSummary(controller.signal);
    }, 0);
    const interval = setInterval(() => {
      loadSummary(controller.signal);
    }, REFRESH_MS);
    return () => {
      clearTimeout(timer);
      clearInterval(interval);
      controller.abort();
    };
  }, [loadSummary, isDocumentVisible]);

  let value = '—';
  let chipClass = '';
  let title = SLEEP_CHIP_TITLE;
  let sub: string | null = null;

  if (unavailable) {
    value = 'Unavailable';
    chipClass = 'warn';
    title = 'Sleep summary could not be loaded from the backend.';
  } else if (summary) {
    if (summary.data_available) {
      const total = summary.total_duration_min ?? summary.total_min ?? null;
      value = total != null ? formatSleepMinutes(total) : '—';
      sub = `${summary.session_count} session${summary.session_count === 1 ? '' : 's'}`;
      if (summary.latest_end_utc) {
        title += ` Latest recorded end: ${new Date(summary.latest_end_utc).toLocaleString()}.`;
      }
    } else {
      // Successful empty summary: no recorded sessions, not "0h of sleep".
      value = 'No sleep data';
    }
  }

  return (
    <div className={`status-chip ${chipClass}`} title={title}>
      <span className="status-chip-label">
        <Moon size={11} style={{ verticalAlign: '-1px', marginRight: '0.18rem' }} />
        Sleep (24h)
      </span>
      <span className="status-chip-val">{value}</span>
      {sub && <span className="sleep-context-chip-sub">{sub}</span>}
    </div>
  );
};

export default SleepSummaryChip;
