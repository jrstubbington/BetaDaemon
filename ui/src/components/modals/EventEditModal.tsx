import React, { useState } from 'react';
import { Coffee, Syringe, Droplet, Activity, Radio, AlertTriangle } from 'lucide-react';
import type { CurrentStateResponse, EditableEvent, MealSourceConfidence } from '../../types';
import {
  updateMeal,
  deleteMealById,
  updateBolus,
  deleteBolus,
  updateFingerstick,
  deleteFingerstick,
  updateSiteChange,
  deleteSiteChange,
  updateSensorChange,
  deleteSensorChange,
  errorMessage,
} from '../../api';

function toLocalDateTimeInput(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function fromLocalDateTimeInput(localStr: string): string {
  const d = new Date(localStr);
  if (Number.isNaN(d.getTime())) return localStr;
  return d.toISOString();
}

function formatEventTimestamp(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  });
}

interface EventEditModalProps {
  event: EditableEvent;
  onClose: () => void;
  onSaved: (state?: CurrentStateResponse) => Promise<void> | void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

export const EventEditModal: React.FC<EventEditModalProps> = ({
  event,
  onClose,
  onSaved,
  showNotification,
}) => {
  const [localTime, setLocalTime] = useState(() => toLocalDateTimeInput(event.timestamp));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Meal fields
  const [name, setName] = useState(event.kind === 'meal' ? event.name : '');
  const [carbs, setCarbs] = useState(event.kind === 'meal' ? String(event.carbs_g) : '0');
  const [sugar, setSugar] = useState(event.kind === 'meal' ? String(event.sugar_g) : '0');
  const [fat, setFat] = useState(event.kind === 'meal' ? String(event.fat_g) : '0');
  const [protein, setProtein] = useState(event.kind === 'meal' ? String(event.protein_g) : '0');
  const [fiber, setFiber] = useState(event.kind === 'meal' ? String(event.fiber_g) : '0');
  const [gi, setGi] = useState(event.kind === 'meal' ? String(event.glycemic_index) : '0');
  const [caffeine, setCaffeine] = useState(event.kind === 'meal' ? String(event.caffeine_mg ?? 0) : '0');
  const [alcohol, setAlcohol] = useState(event.kind === 'meal' ? String(event.alcohol_grams ?? 0) : '0');
  const [sourceConfidence, setSourceConfidence] = useState<MealSourceConfidence>(
    event.kind === 'meal' ? (event.source_confidence ?? 'verified_weighed') : 'verified_weighed'
  );

  // Bolus fields
  const [units, setUnits] = useState(event.kind === 'bolus' ? String(event.units) : '0');
  const [bolusType, setBolusType] = useState(event.kind === 'bolus' ? event.type || 'rapid' : 'rapid');
  const [durationMin, setDurationMin] = useState(
    event.kind === 'bolus' ? String(event.duration_min ?? 0) : '0'
  );

  // Fingerstick fields
  const [bgValue, setBgValue] = useState(event.kind === 'fingerstick' ? String(event.value_mgdl) : '120');
  const [censoredHigh, setCensoredHigh] = useState(
    event.kind === 'fingerstick' && event.source === 'fingerstick_hi'
  );

  // Site / Sensor Change fields
  const [location, setLocation] = useState(
    event.kind === 'site_change' || event.kind === 'sensor_change' ? event.location || 'Abdomen' : 'Abdomen'
  );
  const [notes, setNotes] = useState(
    event.kind === 'site_change' || event.kind === 'sensor_change' ? event.notes || '' : ''
  );
  const [previousSiteFailed, setPreviousSiteFailed] = useState(
    event.kind === 'site_change' ? Boolean(event.previous_site_failed) : false
  );
  const [failureLookbackHours, setFailureLookbackHours] = useState(
    event.kind === 'site_change' && event.failure_lookback_hours ? String(event.failure_lookback_hours) : '8'
  );

  // Reset the form whenever a different event arrives. Render-phase adjustment
  // guarded by the previous event identity: React discards the in-progress
  // render and re-renders immediately, so no effect is needed.
  const [prevEvent, setPrevEvent] = useState(event);
  if (prevEvent !== event) {
    setPrevEvent(event);
    setLocalTime(toLocalDateTimeInput(event.timestamp));
    setError(null);
    if (event.kind === 'meal') {
      setName(event.name);
      setCarbs(String(event.carbs_g));
      setSugar(String(event.sugar_g));
      setFat(String(event.fat_g));
      setProtein(String(event.protein_g));
      setFiber(String(event.fiber_g));
      setGi(String(event.glycemic_index));
      setCaffeine(String(event.caffeine_mg ?? 0));
      setAlcohol(String(event.alcohol_grams ?? 0));
      setSourceConfidence(event.source_confidence ?? 'verified_weighed');
    } else if (event.kind === 'bolus') {
      setUnits(String(event.units));
      setBolusType(event.type || 'rapid');
      setDurationMin(String(event.duration_min ?? 0));
    } else if (event.kind === 'site_change' || event.kind === 'sensor_change') {
      setLocation(event.location || 'Abdomen');
      setNotes(event.notes || '');
      if (event.kind === 'site_change') {
        setPreviousSiteFailed(Boolean(event.previous_site_failed));
        setFailureLookbackHours(event.failure_lookback_hours ? String(event.failure_lookback_hours) : '8');
      } else {
        setPreviousSiteFailed(false);
        setFailureLookbackHours('8');
      }
    } else {
      setBgValue(String(event.value_mgdl));
      setCensoredHigh(event.source === 'fingerstick_hi');
    }
  }

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!localTime) {
      setError('Please select a valid date and time.');
      return;
    }
    const tsISO = fromLocalDateTimeInput(localTime);
    setError(null);
    setSaving(true);

    try {
      if (event.kind === 'meal') {
        const c = parseFloat(carbs) || 0;
        const s = parseFloat(sugar) || 0;
        const f = parseFloat(fat) || 0;
        const p = parseFloat(protein) || 0;
        const fib = parseFloat(fiber) || 0;
        const giVal = Math.round(parseFloat(gi) || 0);
        const caff = parseFloat(caffeine) || 0;
        const alc = parseFloat(alcohol) || 0;
        if (c < 0 || s < 0 || f < 0 || p < 0 || fib < 0 || caff < 0 || alc < 0) {
          setError('Macronutrients, caffeine, and alcohol cannot be negative.');
          setSaving(false);
          return;
        }
        if (giVal < 0 || giVal > 150) {
          setError('Glycemic index must be between 0 (Auto) and 150.');
          setSaving(false);
          return;
        }
        const resp = await updateMeal(event.id, {
          timestamp: tsISO,
          name: name.trim(),
          carbs_g: c,
          sugar_g: s,
          fat_g: f,
          protein_g: p,
          fiber_g: fib,
          glycemic_index: giVal,
          caffeine_mg: caff,
          alcohol_grams: alc,
          source_confidence: sourceConfidence,
        });
        showNotification('Meal updated and metabolic state replayed', 'success');
        await onSaved(resp.state);
        onClose();
      } else if (event.kind === 'bolus') {
        const u = parseFloat(units);
        if (Number.isNaN(u) || u <= 0 || u > 100) {
          setError('Insulin units must be between 0.05 and 100.');
          setSaving(false);
          return;
        }
        const dur = Math.round(parseFloat(durationMin) || 0);
        if (dur < 0 || dur > 480) {
          setError('Duration must be between 0 (Instant) and 480 min.');
          setSaving(false);
          return;
        }
        const resp = await updateBolus(event.id, {
          timestamp: tsISO,
          units: u,
          type: bolusType.trim() || 'rapid',
          duration_min: dur,
        });
        showNotification('Bolus updated and IOB replayed', 'success');
        await onSaved(resp.state);
        onClose();
      } else if (event.kind === 'site_change') {
        let lookback = 8;
        if (previousSiteFailed) {
          lookback = parseFloat(failureLookbackHours);
          if (Number.isNaN(lookback) || lookback < 0.5 || lookback > 72) {
            setError('Lookback (hours) must be between 0.5 and 72 hours.');
            setSaving(false);
            return;
          }
        }
        const resp = await updateSiteChange(event.id, {
          timestamp: tsISO,
          location: location.trim() || 'Abdomen',
          notes: notes.trim(),
          previous_site_failed: previousSiteFailed,
          failure_lookback_hours: previousSiteFailed ? lookback : 0,
        });
        showNotification(
          previousSiteFailed
            ? `Site change updated & ${lookback}h leak exclusion replayed`
            : 'Site change updated and metabolic state replayed',
          'success'
        );
        await onSaved(resp.state);
        onClose();
      } else if (event.kind === 'sensor_change') {
        const resp = await updateSensorChange(event.id, {
          timestamp: tsISO,
          location: location.trim() || 'Abdomen',
          notes: notes.trim(),
        });
        showNotification('Sensor change updated and metabolic state replayed', 'success');
        await onSaved(resp.state);
        onClose();
      } else {
        const val = censoredHigh ? 600 : parseFloat(bgValue);
        if (!censoredHigh && (Number.isNaN(val) || val < 20 || val > 600)) {
          setError('Fingerstick BG must be between 20 and 600 mg/dL.');
          setSaving(false);
          return;
        }
        const resp = await updateFingerstick(event.id, {
          timestamp: tsISO,
          value_mgdl: val,
          censored_high: censoredHigh,
          source: censoredHigh ? 'fingerstick_hi' : 'fingerstick',
          trend: censoredHigh ? 'HI' : 'Manual',
        });
        showNotification('Fingerstick updated and EnKF trajectory replayed', 'success');
        await onSaved(resp.state);
        onClose();
      }
    } catch (err: unknown) {
      const msg = errorMessage(err, 'Failed to save changes');
      setError(msg);
      showNotification(msg, 'error');
    } finally {
      setSaving(false);
    }
  };

  const titleMeta =
    event.kind === 'meal'
      ? { label: 'Edit Meal', icon: <Coffee size={20} color="var(--accent-cyan)" /> }
      : event.kind === 'bolus'
        ? { label: 'Edit Insulin Bolus', icon: <Syringe size={20} color="var(--accent-secondary)" /> }
        : event.kind === 'site_change'
          ? { label: 'Edit Site Change', icon: <Activity size={20} color="#c084fc" /> }
          : event.kind === 'sensor_change'
            ? { label: 'Edit Sensor Change', icon: <Radio size={20} color="#22d3ee" /> }
            : { label: 'Edit Fingerstick BG', icon: <Droplet size={20} color="#ec4899" /> };

  const bolusTypeOptions = ['rapid', 'long', 'deliveredBolus', 'correction', 'extended', 'basal'];
  if (event.kind === 'bolus' && event.type && !bolusTypeOptions.includes(event.type)) {
    bolusTypeOptions.unshift(event.type);
  }

  const locationOptions = ['Abdomen', 'Arm', 'Thigh', 'Buttocks'];
  if ((event.kind === 'site_change' || event.kind === 'sensor_change') && event.location && !locationOptions.includes(event.location)) {
    locationOptions.unshift(event.location);
  }

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && !saving && onClose()}>
      <div className="modal-content" style={{ maxWidth: '500px' }}>
        <div className="modal-header">
          <h2 style={{ display: 'flex', alignItems: 'center', gap: '0.6rem', fontSize: '1.35rem' }}>
            {titleMeta.icon}
            <span>{titleMeta.label}</span>
          </h2>
          <button type="button" onClick={onClose} disabled={saving} className="modal-close">
            ✕
          </button>
        </div>

        <form onSubmit={handleSubmit} className="controls-form" style={{ gap: '1rem' }}>
          <div className="input-group">
            <label>Local Date & Time</label>
            <input
              type="datetime-local"
              value={localTime}
              onChange={(e) => setLocalTime(e.target.value)}
              required
              style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
            />
          </div>

          {event.kind === 'meal' && (
            <>
              <div className="input-group">
                <label>Meal Name / Description</label>
                <input
                  type="text"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="e.g. Turkey Sandwich"
                  style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
                />
              </div>
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '0.75rem' }}>
                <div className="input-group">
                  <label>Carbs (g)</label>
                  <input
                    type="number"
                    min="0"
                    step="0.1"
                    value={carbs}
                    onChange={(e) => setCarbs(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group">
                  <label>Sugar (g)</label>
                  <input
                    type="number"
                    min="0"
                    step="0.1"
                    value={sugar}
                    onChange={(e) => setSugar(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group">
                  <label>Fat (g)</label>
                  <input
                    type="number"
                    min="0"
                    step="0.1"
                    value={fat}
                    onChange={(e) => setFat(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group">
                  <label>Protein (g)</label>
                  <input
                    type="number"
                    min="0"
                    step="0.1"
                    value={protein}
                    onChange={(e) => setProtein(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group">
                  <label>Fiber (g)</label>
                  <input
                    type="number"
                    min="0"
                    step="0.1"
                    value={fiber}
                    onChange={(e) => setFiber(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group">
                  <label>Glycemic Index (0 = Auto)</label>
                  <input
                    type="number"
                    min="0"
                    max="150"
                    step="1"
                    value={gi}
                    onChange={(e) => setGi(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group">
                  <label>Caffeine (mg)</label>
                  <input
                    type="number"
                    min="0"
                    step="1"
                    value={caffeine}
                    onChange={(e) => setCaffeine(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group">
                  <label>Alcohol (g)</label>
                  <input
                    type="number"
                    min="0"
                    step="0.5"
                    value={alcohol}
                    onChange={(e) => setAlcohol(e.target.value)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  />
                </div>
                <div className="input-group" style={{ gridColumn: '1 / -1' }}>
                  <label>Source Confidence</label>
                  <select
                    value={sourceConfidence}
                    onChange={(e) => setSourceConfidence(e.target.value as MealSourceConfidence)}
                    style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
                  >
                    <option value="verified_weighed">Verified / Weighed</option>
                    <option value="chain_menu_api">Chain Menu API</option>
                    <option value="ai_estimate">AI Estimate (Excluded from calibration)</option>
                  </select>
                </div>
              </div>
            </>
          )}

          {event.kind === 'bolus' && (
            <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '0.75rem' }}>
              <div className="input-group">
                <label>Dose (Units)</label>
                <input
                  type="number"
                  min="0.05"
                  max="100"
                  step="0.05"
                  value={units}
                  onChange={(e) => setUnits(e.target.value)}
                  required
                  style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
                />
              </div>
              <div className="input-group">
                <label>Insulin Type</label>
                <select
                  value={bolusType}
                  onChange={(e) => setBolusType(e.target.value)}
                  style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
                >
                  {bolusTypeOptions.map((opt) => (
                    <option key={opt} value={opt}>
                      {opt}
                    </option>
                  ))}
                </select>
              </div>
              <div className="input-group" style={{ gridColumn: '1 / -1' }}>
                <label>Duration (min, 0 = Instant)</label>
                <input
                  type="number"
                  min="0"
                  max="480"
                  step="15"
                  value={durationMin}
                  onChange={(e) => setDurationMin(e.target.value)}
                  style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
                />
              </div>
            </div>
          )}

          {(event.kind === 'site_change' || event.kind === 'sensor_change') && (
            <>
              <div className="input-group">
                <label>{event.kind === 'site_change' ? 'Site Location' : 'Sensor Location'}</label>
                <select
                  value={location}
                  onChange={(e) => setLocation(e.target.value)}
                  style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
                >
                  {locationOptions.map((opt) => (
                    <option key={opt} value={opt}>
                      {opt}
                    </option>
                  ))}
                </select>
              </div>
              <div className="input-group">
                <label>Notes (Optional)</label>
                <input
                  type="text"
                  value={notes}
                  onChange={(e) => setNotes(e.target.value)}
                  placeholder={event.kind === 'site_change' ? 'e.g. Left side, slightly bruised' : 'e.g. Back of arm'}
                  style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
                />
              </div>
              {event.kind === 'site_change' && (
                <div
                  className="inset-panel"
                  style={{
                    padding: '0.8rem 0.9rem',
                    borderRadius: '10px',
                    border: previousSiteFailed
                      ? '1px solid rgba(245, 158, 11, 0.5)'
                      : '1px solid var(--border-subtle)',
                    background: previousSiteFailed
                      ? 'rgba(245, 158, 11, 0.09)'
                      : 'var(--bg-inset)',
                  }}
                >
                  <label
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      gap: '0.55rem',
                      cursor: 'pointer',
                      fontWeight: 600,
                      fontSize: '0.88rem',
                      color: 'var(--text-main)',
                      margin: 0,
                    }}
                  >
                    <input
                      type="checkbox"
                      checked={previousSiteFailed}
                      onChange={(e) => setPreviousSiteFailed(e.target.checked)}
                      style={{ width: '16px', height: '16px', accentColor: '#f59e0b', cursor: 'pointer' }}
                    />
                    <span>Previous site leaked / failed</span>
                  </label>
                  {previousSiteFailed && (
                    <div style={{ marginTop: '0.7rem', display: 'flex', flexDirection: 'column', gap: '0.55rem' }}>
                      <div className="input-group" style={{ marginBottom: 0 }}>
                        <label>Lookback (hours)</label>
                        <input
                          type="number"
                          min="0.5"
                          max="72"
                          step="0.5"
                          value={failureLookbackHours}
                          onChange={(e) => setFailureLookbackHours(e.target.value)}
                          style={{ padding: '0.55rem 0.75rem', fontSize: '0.92rem' }}
                        />
                      </div>
                      <div
                        style={{
                          display: 'flex',
                          alignItems: 'flex-start',
                          gap: '0.45rem',
                          fontSize: '0.78rem',
                          lineHeight: 1.45,
                          color: '#fbbf24',
                        }}
                      >
                        <AlertTriangle size={14} style={{ flexShrink: 0, marginTop: '2px' }} />
                        <span>
                          Excludes this {failureLookbackHours || '8'}h window from SystemID and 6h coherence checks, and resets the live EnKF subcutaneous insulin depot (<code>Isc1</code>/<code>Isc2</code>).
                        </span>
                      </div>
                    </div>
                  )}
                </div>
              )}
            </>
          )}

          {event.kind === 'fingerstick' && (
            <>
              <div className="input-group">
                <label>Blood Glucose (mg/dL)</label>
                <input
                  type="number"
                  min="20"
                  max="600"
                  step="1"
                  value={censoredHigh ? '600' : bgValue}
                  disabled={censoredHigh}
                  onChange={(e) => setBgValue(e.target.value)}
                  required={!censoredHigh}
                  style={{ padding: '0.65rem 0.85rem', fontSize: '0.95rem' }}
                />
              </div>
              <label
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  gap: '0.55rem',
                  fontSize: '0.85rem',
                  color: 'var(--text-main)',
                  cursor: 'pointer',
                }}
              >
                <input
                  type="checkbox"
                  checked={censoredHigh}
                  onChange={(e) => setCensoredHigh(e.target.checked)}
                />
                <span>Meter read HI (&gt;600 mg/dL)</span>
              </label>
            </>
          )}

          {error && (
            <div style={{ color: '#f87171', fontSize: '0.82rem', padding: '0.45rem 0.65rem', borderRadius: '8px', background: 'rgba(239,68,68,0.12)', border: '1px solid rgba(239,68,68,0.3)' }}>
              {error}
            </div>
          )}

          <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '0.75rem', marginTop: '0.5rem' }}>
            <button
              type="button"
              onClick={onClose}
              disabled={saving}
              style={{
                padding: '0.65rem 1.15rem',
                borderRadius: '10px',
                border: '1px solid var(--border-color)',
                background: 'transparent',
                color: 'var(--text-muted)',
                fontWeight: 600,
                cursor: 'pointer',
              }}
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={saving}
              className="primary"
              style={{ marginTop: 0, padding: '0.65rem 1.35rem', fontSize: '0.95rem', borderRadius: '10px' }}
            >
              {saving ? 'Replaying...' : 'Save & Replay'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
};

interface EventDeleteConfirmModalProps {
  event: EditableEvent;
  onClose: () => void;
  onDeleted: (state?: CurrentStateResponse) => Promise<void> | void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

export const EventDeleteConfirmModal: React.FC<EventDeleteConfirmModalProps> = ({
  event,
  onClose,
  onDeleted,
  showNotification,
}) => {
  const [deleting, setDeleting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const summary =
    event.kind === 'meal'
      ? `${event.name || 'Meal'} (${event.carbs_g}g carbs, ${event.fat_g}g fat, ${event.protein_g}g protein)`
      : event.kind === 'bolus'
        ? `${event.units}U ${event.type}`
        : event.kind === 'site_change'
          ? `Site Change — ${event.location}${event.notes ? ` (${event.notes})` : ''}`
          : event.kind === 'sensor_change'
            ? `Sensor Change — ${event.location}${event.notes ? ` (${event.notes})` : ''}`
            : event.source === 'fingerstick_hi'
              ? 'Meter HI (>600 mg/dL)'
              : `${Math.round(event.value_mgdl)} mg/dL fingerstick`;

  const handleConfirmDelete = async () => {
    setDeleting(true);
    setError(null);
    try {
      let resp;
      if (event.kind === 'meal') {
        resp = await deleteMealById(event.id);
      } else if (event.kind === 'bolus') {
        resp = await deleteBolus(event.id);
      } else if (event.kind === 'site_change') {
        resp = await deleteSiteChange(event.id);
      } else if (event.kind === 'sensor_change') {
        resp = await deleteSensorChange(event.id);
      } else {
        resp = await deleteFingerstick(event.id);
      }
      showNotification('Event deleted and metabolic state replayed', 'success');
      await onDeleted(resp.state);
      onClose();
    } catch (err: unknown) {
      const msg = errorMessage(err, 'Failed to delete event');
      setError(msg);
      showNotification(msg, 'error');
    } finally {
      setDeleting(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && !deleting && onClose()}>
      <div className="modal-content" style={{ maxWidth: '440px' }}>
        <div className="modal-header" style={{ marginBottom: '1rem' }}>
          <h2 style={{ display: 'flex', alignItems: 'center', gap: '0.6rem', fontSize: '1.25rem', color: '#f87171' }}>
            <AlertTriangle size={20} color="#ef4444" />
            <span>Delete Logged Event?</span>
          </h2>
          <button type="button" onClick={onClose} disabled={deleting} className="modal-close">
            ✕
          </button>
        </div>

        <div style={{ fontSize: '0.9rem', color: 'var(--text-main)', marginBottom: '0.75rem' }}>
          <div style={{ fontWeight: 700 }}>{summary}</div>
          <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)', marginTop: '0.25rem' }}>
            Logged at {formatEventTimestamp(event.timestamp)}
          </div>
        </div>

        <p style={{ fontSize: '0.82rem', color: 'var(--text-muted)', lineHeight: 1.5, marginBottom: '1.25rem' }}>
          Removing this entry will immediately re-replay the EnKF physiological model from that timestamp forward to update IOB, COB, and forecast telemetry.
        </p>

        {error && (
          <div style={{ color: '#f87171', fontSize: '0.82rem', marginBottom: '0.75rem', padding: '0.45rem 0.65rem', borderRadius: '8px', background: 'rgba(239,68,68,0.12)', border: '1px solid rgba(239,68,68,0.3)' }}>
            {error}
          </div>
        )}

        <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '0.75rem' }}>
          <button
            type="button"
            onClick={onClose}
            disabled={deleting}
            style={{
              padding: '0.6rem 1.1rem',
              borderRadius: '10px',
              border: '1px solid var(--border-color)',
              background: 'transparent',
              color: 'var(--text-muted)',
              fontWeight: 600,
              cursor: 'pointer',
            }}
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={handleConfirmDelete}
            disabled={deleting}
            style={{
              padding: '0.6rem 1.2rem',
              borderRadius: '10px',
              border: '1px solid rgba(239, 68, 68, 0.5)',
              background: 'rgba(239, 68, 68, 0.85)',
              color: '#fff',
              fontWeight: 700,
              cursor: 'pointer',
            }}
          >
            {deleting ? 'Deleting...' : 'Delete & Replay'}
          </button>
        </div>
      </div>
    </div>
  );
};
