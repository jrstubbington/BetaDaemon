import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, ChevronRight, StickyNote, X } from 'lucide-react';
import { fetchContextTags, createContextTag, patchContextTag } from '../../api';
import type { ContextTag, ContextTagKind } from '../../api';
import { useDocumentVisible } from '../../hooks/useDocumentVisible';
import useMediaQuery from '../../hooks/useMediaQuery';
import { resolveContextCollapsed } from './contextCollapse';

// Observational daily-context quick tags. Display-only annotations: creating or
// ending a tag never triggers replay, optimization, exclusion windows, or any
// clinical event mutation — it only refreshes this panel's own tag list.

const CONTEXT_TAG_OPTIONS: { kind: ContextTagKind; label: string }[] = [
  { kind: 'illness', label: 'Illness' },
  { kind: 'high_stress', label: 'High Stress' },
  { kind: 'travel', label: 'Travel' },
  { kind: 'alcohol', label: 'Alcohol' },
  { kind: 'poor_sleep', label: 'Poor Sleep' },
  { kind: 'custom', label: 'Custom' },
];

const labelForKind = (kind: ContextTagKind): string =>
  CONTEXT_TAG_OPTIONS.find((o) => o.kind === kind)?.label ?? kind;

const SEVERITY_LABELS: Record<number, string> = { 1: 'Mild', 2: 'Moderate', 3: 'Severe' };

const isAbortError = (err: unknown): boolean => err instanceof Error && err.name === 'AbortError';

const errorMessage = (err: unknown, fallback: string): string =>
  err instanceof Error && err.message ? err.message : fallback;

// The backend range query is interval-overlap based, so an ongoing (end_utc =
// null) tag started anywhere inside this lookback still appears as active today.
const ACTIVE_LOOKBACK_MS = 30 * 24 * 3600000;

const isActiveNow = (tag: ContextTag, nowMs: number): boolean => {
  const startMs = new Date(tag.start_utc).getTime();
  if (!Number.isFinite(startMs) || startMs > nowMs) return false;
  if (tag.end_utc == null) return true;
  const endMs = new Date(tag.end_utc).getTime();
  return Number.isFinite(endMs) && endMs > nowMs;
};

const ContextTagControl: React.FC<{
  showNotification?: (msg: string, type: 'success' | 'error') => void;
  // Enables the mobile-only collapsible card behavior: default-collapsed below
  // the 640px breakpoint with a tappable header/chevron; desktop stays
  // expanded and non-interactive exactly as before.
  collapsible?: boolean;
}> = ({ showNotification, collapsible = false }) => {
  const [activeTags, setActiveTags] = useState<ContextTag[]>([]);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [severity, setSeverity] = useState<string>('');
  const [notes, setNotes] = useState<string>('');
  const [mutating, setMutating] = useState<boolean>(false);
  // Mobile-only progressive disclosure. `null` means "use the breakpoint
  // default" (collapsed on mobile), so the default-collapsed behavior applies
  // only on mobile widths while an explicit tap still wins until then.
  const isMobileViewport = useMediaQuery('(max-width: 639px)');
  const [collapsedOverride, setCollapsedOverride] = useState<boolean | null>(null);
  const collapseEnabled = collapsible && isMobileViewport;
  const contextCollapsed = resolveContextCollapsed(collapsible, isMobileViewport, collapsedOverride);
  const toggleCollapsed = useCallback(() => {
    setCollapsedOverride((prev) => !resolveContextCollapsed(collapsible, isMobileViewport, prev));
  }, [collapsible, isMobileViewport]);
  const isDocumentVisible = useDocumentVisible();
  const mountedRef = useRef(true);
  const inFlightRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const notify = useCallback(
    (msg: string, type: 'success' | 'error') => {
      showNotification?.(msg, type);
    },
    [showNotification]
  );

  // Owns its abortable read lifecycle, fully separate from the Dashboard's
  // clinical Promise-all loader: a sleep/tag failure can never suppress
  // glucose/state rendering, and aborts stay silent.
  const loadActiveTags = useCallback(async (signal?: AbortSignal) => {
    if (inFlightRef.current) return;
    inFlightRef.current = true;
    try {
      const now = new Date();
      const start = new Date(now.getTime() - ACTIVE_LOOKBACK_MS).toISOString();
      const resp = await fetchContextTags(start, now.toISOString(), signal);
      if (signal?.aborted || !mountedRef.current) return;
      const nowMs = Date.now();
      setActiveTags((resp.context_tags ?? []).filter((t) => isActiveNow(t, nowMs)));
      setLoadError(null);
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current) return;
      // Older backend without the route degrades to an inline hint, not a crash.
      setActiveTags([]);
      setLoadError('Context tags unavailable');
    } finally {
      inFlightRef.current = false;
    }
  }, []);

  useEffect(() => {
    if (!isDocumentVisible) return;
    const controller = new AbortController();
    // Deferred so no state update happens synchronously inside the effect body.
    const timer = setTimeout(() => {
      loadActiveTags(controller.signal);
    }, 0);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [loadActiveTags, isDocumentVisible]);

  const startTag = useCallback(
    async (kind: ContextTagKind) => {
      const trimmedNotes = notes.trim();
      if (kind === 'custom' && !trimmedNotes) {
        notify('Custom tags need a short note — describe what changed', 'error');
        return;
      }
      setMutating(true);
      try {
        const sev = severity ? Number(severity) : null;
        await createContextTag({
          tag: kind,
          ...(sev != null && Number.isFinite(sev) ? { severity: sev } : {}),
          start_utc: new Date().toISOString(),
          end_utc: null,
          ...(trimmedNotes ? { notes: trimmedNotes } : {}),
        });
        notify(`${labelForKind(kind)} tag started`, 'success');
        setNotes('');
        await loadActiveTags();
      } catch (err) {
        notify(errorMessage(err, `Failed to start ${labelForKind(kind)} tag`), 'error');
      } finally {
        setMutating(false);
      }
    },
    [notes, severity, notify, loadActiveTags]
  );

  const endTag = useCallback(
    async (tag: ContextTag) => {
      setMutating(true);
      try {
        await patchContextTag(tag.id, { end_utc: new Date().toISOString() });
        notify(`${labelForKind(tag.tag)} tag ended`, 'success');
        await loadActiveTags();
      } catch (err) {
        notify(errorMessage(err, `Failed to end ${labelForKind(tag.tag)} tag`), 'error');
      } finally {
        setMutating(false);
      }
    },
    [notify, loadActiveTags]
  );

  const handleToggle = useCallback(
    (kind: ContextTagKind) => {
      if (mutating) return;
      const ongoing = activeTags.filter((t) => t.tag === kind);
      if (ongoing.length > 0) {
        // Toggle-off: end the most recent ongoing tag of this kind.
        const latest = ongoing.reduce((a, b) =>
          new Date(b.start_utc).getTime() > new Date(a.start_utc).getTime() ? b : a
        );
        endTag(latest);
      } else {
        startTag(kind);
      }
    },
    [mutating, activeTags, endTag, startTag]
  );

  const activeKinds = useMemo(() => new Set(activeTags.map((t) => t.tag)), [activeTags]);

  return (
    <div className="glass-panel sleep-context-panel">
      <h3
        className="sleep-context-title"
        onClick={collapseEnabled ? toggleCollapsed : undefined}
        onKeyDown={
          collapseEnabled
            ? (e) => {
                if (e.key === 'Enter' || e.key === ' ') {
                  e.preventDefault();
                  toggleCollapsed();
                }
              }
            : undefined
        }
        role={collapseEnabled ? 'button' : undefined}
        tabIndex={collapseEnabled ? 0 : undefined}
        aria-expanded={collapseEnabled ? !contextCollapsed : undefined}
        title={collapseEnabled ? (contextCollapsed ? 'Expand Context' : 'Collapse Context') : undefined}
        style={collapseEnabled ? { cursor: 'pointer', userSelect: 'none' } : undefined}
      >
        <StickyNote size={14} color="var(--status-info)" />
        <span>Context</span>
        <span className="sleep-context-hint">observational · no model effect</span>
        {collapseEnabled &&
          (contextCollapsed ? (
            <ChevronRight size={14} color="var(--text-muted)" style={{ flexShrink: 0 }} />
          ) : (
            <ChevronDown size={14} color="var(--text-muted)" style={{ flexShrink: 0 }} />
          ))}
      </h3>

      {!contextCollapsed && (
        <>
      <div className="sleep-context-toggle-row">
        {CONTEXT_TAG_OPTIONS.map(({ kind, label }) => {
          const isActive = activeKinds.has(kind);
          return (
            <button
              key={kind}
              type="button"
              disabled={mutating}
              className={`sleep-context-toggle ${isActive ? 'is-active' : ''}`}
              aria-pressed={isActive}
              title={
                isActive
                  ? `End ongoing ${label} tag (started ${new Date(
                      activeTags.filter((t) => t.tag === kind).slice(-1)[0]?.start_utc ?? ''
                    ).toLocaleString()})`
                  : `Start ongoing ${label} tag now`
              }
              onClick={() => handleToggle(kind)}
            >
              {label}
            </button>
          );
        })}
      </div>

      <div className="sleep-context-options">
        <select
          value={severity}
          onChange={(e) => setSeverity(e.target.value)}
          aria-label="Tag severity (optional)"
          title="Optional severity — metadata only, never a model multiplier"
          disabled={mutating}
        >
          <option value="">Severity —</option>
          <option value="1">1 · Mild</option>
          <option value="2">2 · Moderate</option>
          <option value="3">3 · Severe</option>
        </select>
        <input
          type="text"
          value={notes}
          onChange={(e) => setNotes(e.target.value)}
          placeholder="Note (optional · required for Custom)"
          aria-label="Tag notes (optional)"
          maxLength={2000}
          disabled={mutating}
        />
      </div>

      {activeTags.length > 0 && (
        <div className="sleep-context-chips">
          {activeTags.map((tag) => (
            <span
              key={tag.id}
              className="sleep-context-chip"
              title={`${labelForKind(tag.tag)} since ${new Date(tag.start_utc).toLocaleString()}${
                tag.severity != null ? ` · ${SEVERITY_LABELS[tag.severity] ?? tag.severity}` : ''
              }${tag.notes ? ` · ${tag.notes}` : ''}`}
            >
              <span className="sleep-context-chip-label">
                {labelForKind(tag.tag)}
                {tag.severity != null ? ` · ${SEVERITY_LABELS[tag.severity] ?? tag.severity}` : ''}
              </span>
              <button
                type="button"
                className="sleep-context-chip-end"
                disabled={mutating}
                onClick={() => endTag(tag)}
                aria-label={`End ${labelForKind(tag.tag)} tag`}
                title="End this tag now"
              >
                <X size={11} />
              </button>
            </span>
          ))}
        </div>
      )}

      {loadError && <div className="sleep-context-error">{loadError}</div>}
        </>
      )}
    </div>
  );
};

export default ContextTagControl;
