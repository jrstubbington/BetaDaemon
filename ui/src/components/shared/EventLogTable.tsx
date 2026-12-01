import React, { useMemo, useState } from 'react';
import { Coffee, Syringe, Droplet, Pencil, Trash2 } from 'lucide-react';
import type { EditableEvent, HistoricalData } from '../../types';

interface EventLogTableProps {
  data: HistoricalData | null;
  onEdit: (ev: EditableEvent) => void;
  onDelete: (ev: EditableEvent) => void;
}

type EventFilter = 'all' | 'meal' | 'bolus' | 'fingerstick';

export const EventLogTable: React.FC<EventLogTableProps> = ({ data, onEdit, onDelete }) => {
  const [filter, setFilter] = useState<EventFilter>('all');

  const events = useMemo(() => {
    if (!data) return [];
    const list: { tsMs: number; event: EditableEvent }[] = [];

    (data.meals || []).forEach((m) => {
      if (!m.id) return;
      list.push({
        tsMs: new Date(m.timestamp).getTime(),
        event: {
          kind: 'meal',
          id: m.id,
          timestamp: m.timestamp,
          name: m.name || '',
          carbs_g: m.carbs_g ?? 0,
          fat_g: m.fat_g ?? 0,
          protein_g: m.protein_g ?? 0,
          sugar_g: m.sugar_g ?? 0,
          fiber_g: m.fiber_g ?? 0,
          glycemic_index: m.glycemic_index ?? 0,
        },
      });
    });

    (data.insulin || []).forEach((ins) => {
      if (!ins.id) return;
      list.push({
        tsMs: new Date(ins.timestamp).getTime(),
        event: {
          kind: 'bolus',
          id: ins.id,
          timestamp: ins.timestamp,
          units: ins.units,
          type: ins.type || 'rapid',
          duration_min: ins.duration_min ?? 0,
        },
      });
    });

    (data.bg_readings || []).forEach((bg) => {
      if (!bg.id) return;
      if (bg.source !== 'fingerstick' && bg.source !== 'fingerstick_hi') return;
      list.push({
        tsMs: new Date(bg.timestamp).getTime(),
        event: {
          kind: 'fingerstick',
          id: bg.id,
          timestamp: bg.timestamp,
          value_mgdl: bg.value,
          source: bg.source,
          trend: bg.trend || '',
        },
      });
    });

    return list.sort((a, b) => b.tsMs - a.tsMs).map((item) => item.event);
  }, [data]);

  const counts = useMemo(() => {
    let meal = 0;
    let bolus = 0;
    let fingerstick = 0;
    events.forEach((ev) => {
      if (ev.kind === 'meal') meal++;
      else if (ev.kind === 'bolus') bolus++;
      else fingerstick++;
    });
    return { all: events.length, meal, bolus, fingerstick };
  }, [events]);

  const filtered = useMemo(() => {
    if (filter === 'all') return events;
    return events.filter((ev) => ev.kind === filter);
  }, [events, filter]);

  return (
    <div className="glass-panel event-log-card">
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap', marginBottom: '0.9rem' }}>
        <div>
          <h3 style={{ margin: 0, fontSize: '1.05rem', fontFamily: 'var(--font-title)', color: 'var(--text-main)' }}>
            Logged Events
          </h3>
          <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>
            Edit or remove past meals, boluses, and fingerstick checks (automatically replays EnKF state)
          </span>
        </div>

        <div style={{ display: 'flex', gap: '0.4rem', flexWrap: 'wrap' }}>
          {(
            [
              { id: 'all', label: `All (${counts.all})` },
              { id: 'meal', label: `Meals (${counts.meal})` },
              { id: 'bolus', label: `Boluses (${counts.bolus})` },
              { id: 'fingerstick', label: `Fingersticks (${counts.fingerstick})` },
            ] as { id: EventFilter; label: string }[]
          ).map((pill) => (
            <button
              key={pill.id}
              type="button"
              className={`event-filter-pill ${filter === pill.id ? 'active' : ''}`}
              onClick={() => setFilter(pill.id)}
            >
              {pill.label}
            </button>
          ))}
        </div>
      </div>

      {filtered.length === 0 ? (
        <div style={{ padding: '1.5rem 0', textAlign: 'center', color: 'var(--text-muted)', fontSize: '0.85rem' }}>
          No editable events in this window.
        </div>
      ) : (
        <div className="event-log-table-wrap">
          <table className="event-log-table">
            <thead>
              <tr>
                <th>Time</th>
                <th>Type</th>
                <th>Details</th>
                <th style={{ textAlign: 'right' }}>Actions</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((ev) => {
                const timeStr = new Date(ev.timestamp).toLocaleString([], {
                  month: 'short',
                  day: 'numeric',
                  hour: '2-digit',
                  minute: '2-digit',
                });

                let badgeIcon: React.ReactNode;
                let badgeLabel: string;
                let badgeClass: string;
                let details: string;

                if (ev.kind === 'meal') {
                  badgeIcon = <Coffee size={13} />;
                  badgeLabel = 'Meal';
                  badgeClass = 'meal';
                  const macros = [`${ev.carbs_g}g C`, `${ev.fat_g}g F`, `${ev.protein_g}g P`];
                  if (ev.fiber_g > 0) macros.push(`${ev.fiber_g}g Fib`);
                  if (ev.glycemic_index > 0) macros.push(`GI ${ev.glycemic_index}`);
                  details = `${ev.name || 'Unnamed Meal'} — ${macros.join(' · ')}`;
                } else if (ev.kind === 'bolus') {
                  badgeIcon = <Syringe size={13} />;
                  badgeLabel = 'Bolus';
                  badgeClass = 'bolus';
                  const durLabel = ev.duration_min && ev.duration_min > 0 ? ` · ${ev.duration_min}m wave` : '';
                  details = `${ev.units.toFixed(2).replace(/\.?0+$/, '')} U (${ev.type}${durLabel})`;
                } else {
                  badgeIcon = <Droplet size={13} />;
                  badgeLabel = 'Fingerstick';
                  badgeClass = 'fingerstick';
                  details =
                    ev.source === 'fingerstick_hi'
                      ? 'HI (>600 mg/dL)'
                      : `${Math.round(ev.value_mgdl)} mg/dL`;
                }

                return (
                  <tr key={`${ev.kind}-${ev.id}`}>
                    <td className="tabular-nums" style={{ whiteSpace: 'nowrap', color: 'var(--text-muted)', fontSize: '0.8rem' }}>
                      {timeStr}
                    </td>
                    <td>
                      <span className={`event-type-badge ${badgeClass}`}>
                        {badgeIcon}
                        <span>{badgeLabel}</span>
                      </span>
                    </td>
                    <td className="tabular-nums" style={{ color: 'var(--text-main)', fontSize: '0.85rem', fontWeight: 500 }}>
                      {details}
                    </td>
                    <td style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                      <button
                        type="button"
                        className="event-action-btn edit"
                        title="Edit event"
                        aria-label={`Edit ${badgeLabel}`}
                        onClick={() => onEdit(ev)}
                      >
                        <Pencil size={13} />
                        <span>Edit</span>
                      </button>
                      <button
                        type="button"
                        className="event-action-btn delete"
                        title="Delete event"
                        aria-label={`Delete ${badgeLabel}`}
                        onClick={() => onDelete(ev)}
                      >
                        <Trash2 size={13} />
                        <span>Delete</span>
                      </button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
};
