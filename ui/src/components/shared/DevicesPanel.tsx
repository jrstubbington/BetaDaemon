import { type ReactNode, useCallback, useEffect, useState } from 'react';
import { Check, Cpu } from 'lucide-react';
import {
  errorMessage,
  fetchDevicesHistory,
  fetchDevicesProfile,
  isAbortError,
  saveDevicesProfile,
} from '../../api';
import type {
  DeviceHistoryItem,
  DeviceSensorMeta,
  DevicesProfile,
  FormulationId,
  PumpPresetId,
  PumpProfile,
  SensorPresetId,
} from '../../types';
import {
  DEXCOM_G7_WEAR_OPTIONS,
  FORMULATION_OPTIONS,
  PUMP_OPTIONS,
  SENSOR_OPTIONS,
  effectiveFromToIso,
  isDexcomG7Sensor,
  toFormulationId,
  toPumpPresetId,
  toSensorPresetId,
} from '../../utils/devicesCatalog';
import DeviceHistoryTimeline from './DeviceHistoryTimeline';
import DeviceIllustration, { FormulationIllustration } from './DeviceIllustration';

interface DevicesPanelProps {
  /** Active pump profile (shared app state); used for the initial selection. */
  pumpProfile: PumpProfile;
  /** Called with the new active pump profile after a successful save so the
   *  app's bolus step / extended-bolus / site-tracking UI updates immediately. */
  onPumpProfileChange?: (profile: PumpProfile) => void;
  /** Called with the new active sensor metadata after a successful save so the
   *  Dashboard sensor wear threshold updates immediately. */
  onSensorMetaChange?: (sensor: DeviceSensorMeta) => void;
}

interface Draft {
  pump: PumpPresetId;
  formulation: FormulationId;
  sensor: SensorPresetId;
  /** '' = Now; otherwise a datetime-local value. */
  effectiveLocal: string;
  notes: string;
}

/** A selectable card (radio semantics, ≥ 44px touch target). */
export function OptionCard({
  selected,
  onSelect,
  art,
  title,
  subtitle,
  badges,
}: {
  selected: boolean;
  onSelect: () => void;
  art: ReactNode;
  title: string;
  subtitle: string;
  badges: string[];
}) {
  return (
    <button
      type="button"
      role="radio"
      aria-checked={selected}
      onClick={onSelect}
      style={{
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'stretch',
        gap: '0.35rem',
        textAlign: 'left',
        minHeight: 44,
        padding: '0.6rem',
        borderRadius: '12px',
        cursor: 'pointer',
        color: 'var(--text-main)',
        background: selected ? 'var(--accent-primary-soft)' : 'var(--bg-inset)',
        border: `1.5px solid ${selected ? 'var(--accent-primary)' : 'var(--border-subtle)'}`,
        position: 'relative',
      }}
    >
      {selected && (
        <span aria-hidden="true" style={{ position: 'absolute', top: 6, right: 6, color: 'var(--accent-primary)' }}>
          <Check size={16} />
        </span>
      )}
      <div style={{ display: 'flex', justifyContent: 'center' }}>{art}</div>
      <div style={{ fontWeight: 700, fontSize: '0.88rem' }}>{title}</div>
      <div style={{ fontSize: '0.74rem', color: 'var(--text-muted)' }}>{subtitle}</div>
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.25rem' }}>
        {badges.map((b) => (
          <span
            key={b}
            style={{
              fontSize: '0.68rem',
              padding: '0.1rem 0.45rem',
              borderRadius: '999px',
              border: '1px solid var(--border-subtle)',
              color: 'var(--text-secondary)',
              background: 'var(--bg-surface)',
            }}
          >
            {b}
          </span>
        ))}
      </div>
    </button>
  );
}

// Theme-aware field styling (the app uses CSS variables, not Tailwind).
const inputStyle = {
  minHeight: 44,
  boxSizing: 'border-box',
  background: 'var(--bg-surface)',
  color: 'var(--text-main)',
  border: '1px solid var(--border-strong)',
  borderRadius: '8px',
  padding: '0 0.6rem',
  colorScheme: 'inherit',
} as const;

const gridStyle = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fit, minmax(150px, 1fr))',
  gap: '0.6rem',
} as const;

function Section({ title, hint, children }: { title: string; hint: string; children: ReactNode }) {
  return (
    <section style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
      <div>
        <h3 style={{ fontSize: '0.95rem', margin: 0, color: 'var(--text-main)' }}>{title}</h3>
        <span style={{ fontSize: '0.76rem', color: 'var(--text-muted)' }}>{hint}</span>
      </div>
      {children}
    </section>
  );
}

const draftFromDevices = (d: DevicesProfile): Draft => ({
  pump: toPumpPresetId(d.pump_preset),
  formulation: toFormulationId(d.formulation),
  sensor: toSensorPresetId(d.sensor_preset_id),
  effectiveLocal: '',
  notes: '',
});

/**
 * Profile → Devices: pick the pump, rapid insulin and CGM sensor, record when
 * the switch took effect, and review the dated device history. Saving appends
 * a dated transition (never overwrites) so historical replay/calibration keep
 * using the devices that were actually active at the time.
 */
export default function DevicesPanel({ pumpProfile, onPumpProfileChange, onSensorMetaChange }: DevicesPanelProps) {
  const [draft, setDraft] = useState<Draft>({
    pump: toPumpPresetId(pumpProfile.name),
    formulation: toFormulationId(pumpProfile.formulation?.name),
    sensor: '',
    effectiveLocal: '',
    notes: '',
  });
  const [saved, setSaved] = useState<Pick<Draft, 'pump' | 'formulation' | 'sensor'> | null>(null);
  const [history, setHistory] = useState<DeviceHistoryItem[]>([]);
  const [isSaving, setIsSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState(false);

  const refreshHistory = useCallback(async (signal?: AbortSignal) => {
    try {
      setHistory(await fetchDevicesHistory(signal));
    } catch (err: unknown) {
      if (!isAbortError(err)) setError(errorMessage(err, 'Could not load device history.'));
    }
  }, []);

  useEffect(() => {
    const ctrl = new AbortController();
    fetchDevicesProfile(ctrl.signal)
      .then((d) => {
        const next = draftFromDevices(d);
        setDraft(next);
        setSaved({ pump: next.pump, formulation: next.formulation, sensor: next.sensor });
      })
      .catch((err: unknown) => {
        if (!isAbortError(err)) setError(errorMessage(err, 'Could not load devices.'));
      });
    fetchDevicesHistory(ctrl.signal)
      .then(setHistory)
      .catch((err: unknown) => {
        if (!isAbortError(err)) setError(errorMessage(err, 'Could not load device history.'));
      });
    return () => ctrl.abort();
  }, []);

  const dirty =
    saved === null ||
    saved.pump !== draft.pump ||
    saved.formulation !== draft.formulation ||
    saved.sensor !== draft.sensor ||
    draft.effectiveLocal !== '' ||
    draft.notes.trim() !== '';

  const handleSave = async () => {
    setIsSaving(true);
    setError(null);
    setNotice(false);
    try {
      const result = await saveDevicesProfile({
        pump_preset: draft.pump,
        formulation: draft.formulation,
        sensor_preset_id: draft.sensor,
        effective_from: effectiveFromToIso(draft.effectiveLocal),
        notes: draft.notes.trim() || undefined,
      });
      // Refresh app-level pump & sensor metadata so dosing and wear UI update now.
      onPumpProfileChange?.(result.pump);
      onSensorMetaChange?.(result.sensor);
      const next = draftFromDevices(result);
      setDraft(next);
      setSaved({ pump: next.pump, formulation: next.formulation, sensor: next.sensor });
      setNotice(true);
      await refreshHistory();
    } catch (err: unknown) {
      setError(errorMessage(err, 'Could not save device change.'));
    } finally {
      setIsSaving(false);
    }
  };

  const update = <K extends keyof Draft>(key: K, value: Draft[K]) => {
    setNotice(false);
    setDraft((d) => ({ ...d, [key]: value }));
  };

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem' }} data-testid="devices-panel">
      <div>
        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.3rem', margin: 0, display: 'flex', alignItems: 'center', gap: '0.6rem' }}>
          <Cpu size={20} style={{ color: 'var(--accent-primary)' }} />
          Devices
        </h2>
        <span style={{ fontSize: '0.8rem', color: 'var(--text-muted)', display: 'block', marginTop: '0.2rem' }}>
          Changes are dated and appended — past data is still evaluated with the devices you were using then.
        </span>
      </div>

      <Section title="Insulin Delivery / Pump" hint="Sets bolus step size, extended-bolus controls and site tracking.">
        <div role="radiogroup" aria-label="Insulin delivery" style={gridStyle}>
          {PUMP_OPTIONS.map((o) => (
            <OptionCard
              key={o.id}
              selected={draft.pump === o.id}
              onSelect={() => update('pump', o.id)}
              art={<DeviceIllustration id={o.id} width={84} />}
              title={o.label}
              subtitle={o.subtitle}
              badges={o.badges}
            />
          ))}
        </div>
      </Section>

      <Section title="Rapid Insulin Formulation" hint="Drives the insulin-on-board curve (model peak and duration).">
        <div role="radiogroup" aria-label="Rapid insulin formulation" style={gridStyle}>
          {FORMULATION_OPTIONS.map((o) => (
            <OptionCard
              key={o.id}
              selected={draft.formulation === o.id}
              onSelect={() => update('formulation', o.id)}
              art={
                <div style={{ width: 84, height: 65 }}>
                  <FormulationIllustration id={o.id} peakMin={o.peakMin} diaMin={o.diaMin} />
                </div>
              }
              title={o.label}
              subtitle={o.subtitle}
              badges={[`Peak ~${o.peakMin} min`, `Lasts ${o.diaMin / 60} h`]}
            />
          ))}
        </div>
      </Section>

      <Section title="CGM Sensor" hint="Sets sensor cadence, wear life, warm-up and lag for the glucose model.">
        <div role="radiogroup" aria-label="CGM sensor" style={gridStyle}>
          {SENSOR_OPTIONS.filter((o) => o.id !== 'dexcom_g7_15d').map((o) => {
            const isG7 = o.id === 'dexcom_g7';
            const selected = isG7 ? isDexcomG7Sensor(draft.sensor) : draft.sensor === o.id;
            const wearBadge = isG7
              ? draft.sensor === 'dexcom_g7_15d'
                ? '15.5 d wear'
                : draft.sensor === 'dexcom_g7'
                  ? '10.5 d wear'
                  : '10.5 / 15.5 d wear'
              : o.wear;
            return (
              <OptionCard
                key={o.id}
                selected={selected}
                onSelect={() => update('sensor', isG7 ? (isDexcomG7Sensor(draft.sensor) ? draft.sensor : 'dexcom_g7') : o.id)}
                art={<DeviceIllustration id={o.id} width={84} />}
                title={o.label}
                subtitle={o.subtitle}
                badges={[`Reads ${o.cadence}`, wearBadge, o.warmup]}
              />
            );
          })}
        </div>
        {isDexcomG7Sensor(draft.sensor) && (
          <div
            data-testid="dexcom-g7-wear-selector"
            style={{
              display: 'flex',
              flexDirection: 'column',
              gap: '0.5rem',
              padding: '0.65rem 0.75rem',
              borderRadius: '12px',
              background: 'var(--bg-inset)',
              border: '1px solid var(--border-subtle)',
            }}
          >
            <div>
              <div style={{ fontSize: '0.82rem', fontWeight: 700, color: 'var(--text-main)' }}>
                Dexcom G7 Sensor Wear
              </div>
              <div style={{ fontSize: '0.73rem', color: 'var(--text-muted)' }}>
                Sets the dashboard overdue threshold and sensor biofouling curve.
              </div>
            </div>
            <div
              role="radiogroup"
              aria-label="Dexcom G7 sensor wear"
              style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '0.5rem' }}
            >
              {DEXCOM_G7_WEAR_OPTIONS.map((opt) => {
                const active = draft.sensor === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    role="radio"
                    aria-checked={active}
                    onClick={() => update('sensor', opt.id)}
                    style={{
                      display: 'flex',
                      flexDirection: 'column',
                      alignItems: 'center',
                      justifyContent: 'center',
                      gap: '0.1rem',
                      minHeight: 44,
                      padding: '0.45rem 0.6rem',
                      borderRadius: '10px',
                      cursor: 'pointer',
                      color: 'var(--text-main)',
                      background: active ? 'var(--accent-primary-soft)' : 'var(--bg-surface)',
                      border: `1.5px solid ${active ? 'var(--accent-primary)' : 'var(--border-subtle)'}`,
                    }}
                  >
                    <span style={{ fontSize: '0.82rem', fontWeight: 700 }}>{opt.label}</span>
                    <span style={{ fontSize: '0.7rem', color: 'var(--text-muted)' }}>{opt.detail}</span>
                  </button>
                );
              })}
            </div>
          </div>
        )}
      </Section>

      <Section title="Effective From" hint="When did this switch take effect? Leave on Now for a change made just now.">
        <div style={{ display: 'flex', flexDirection: 'column', gap: '0.6rem' }}>
          <label style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem', fontSize: '0.78rem', color: 'var(--text-muted)' }}>
            Effective from
            <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap' }}>
              <input
                type="datetime-local"
                aria-label="Effective from (date and time)"
                value={draft.effectiveLocal}
                onChange={(e) => update('effectiveLocal', e.target.value)}
                style={{ ...inputStyle, flex: '1 1 200px' }}
              />
              <button
                type="button"
                className="btn-secondary"
                onClick={() => update('effectiveLocal', '')}
                disabled={draft.effectiveLocal === ''}
                style={{ minHeight: 44 }}
              >
                Now
              </button>
            </div>
            <span>{draft.effectiveLocal === '' ? 'Now' : 'Custom date/time (your local time)'}</span>
          </label>
          <label style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem', fontSize: '0.78rem', color: 'var(--text-muted)' }}>
            Notes (optional)
            <input
              type="text"
              value={draft.notes}
              maxLength={200}
              placeholder="e.g. new pump, switched to Libre 3"
              onChange={(e) => update('notes', e.target.value)}
              style={inputStyle}
            />
          </label>
        </div>
      </Section>

      {error && (
        <div role="alert" style={{ color: 'var(--status-crit-text)', fontSize: '0.82rem' }}>
          {error}
        </div>
      )}
      {notice && (
        <div role="status" style={{ color: 'var(--status-ok)', fontSize: '0.82rem' }}>
          Saved — new settings are active now.
        </div>
      )}
      <button
        type="button"
        className="btn-primary"
        onClick={() => void handleSave()}
        disabled={isSaving || !dirty}
        style={{ minHeight: 44 }}
      >
        {isSaving ? 'Saving...' : 'Save Device Change'}
      </button>

      <DeviceHistoryTimeline items={history} />
    </div>
  );
}
