import type { DeviceHistoryItem } from '../../types';
import { buildDeviceTimeline } from '../../utils/devicesCatalog';

interface DeviceHistoryTimelineProps {
  /** Server order: chronological, oldest first. Rendered newest first. */
  items: DeviceHistoryItem[];
  /** Injectable clock for deterministic "scheduled" flags in tests. */
  now?: Date;
}

/** Compact Device History timeline: past configurations and their switch dates. */
export default function DeviceHistoryTimeline({ items, now }: DeviceHistoryTimelineProps) {
  const entries = buildDeviceTimeline(items, now);
  return (
    <section aria-label="Device history" data-testid="device-history">
      <h3 style={{ fontSize: '0.95rem', margin: '0 0 0.6rem', color: 'var(--text-main)' }}>Device History</h3>
      {entries.length === 0 ? (
        <p style={{ margin: 0, fontSize: '0.8rem', color: 'var(--text-muted)' }}>No device changes recorded yet.</p>
      ) : (
        <ol style={{ listStyle: 'none', margin: 0, padding: 0, display: 'flex', flexDirection: 'column', gap: '0.55rem' }}>
          {entries.map((e) => (
            <li
              key={`${e.id}-${e.when}`}
              data-active={e.active ? 'true' : 'false'}
              style={{
                display: 'flex',
                gap: '0.7rem',
                padding: '0.6rem 0.75rem',
                borderRadius: '10px',
                border: `1px solid ${e.active ? 'var(--accent-primary-border)' : 'var(--border-subtle)'}`,
                background: e.active ? 'var(--accent-primary-soft)' : 'var(--bg-inset)',
              }}
            >
              <span
                aria-hidden="true"
                style={{ width: 10, height: 10, borderRadius: '50%', marginTop: 5, flexShrink: 0, background: e.active ? 'var(--accent-primary)' : 'var(--text-muted)' }}
              />
              <div style={{ minWidth: 0, flex: 1 }}>
                <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.4rem', alignItems: 'center', fontSize: '0.78rem', color: 'var(--text-muted)' }}>
                  <span className="tabular-nums">{e.when}</span>
                  {e.active && <span style={{ color: 'var(--accent-primary)', fontWeight: 700 }}>Active</span>}
                  {e.isFuture && <span style={{ color: 'var(--status-warn)', fontWeight: 700 }}>Scheduled</span>}
                  {e.changes.length > 0 && <span>· Changed: {e.changes.join(', ')}</span>}
                </div>
                <div style={{ fontSize: '0.86rem', color: 'var(--text-main)', fontWeight: 600, marginTop: 2 }}>
                  {e.pump} · {e.formulation} · {e.sensor}
                </div>
                {e.notes && !e.isSeed && (
                  <div style={{ fontSize: '0.76rem', color: 'var(--text-secondary)', marginTop: 2 }}>{e.notes}</div>
                )}
              </div>
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}
