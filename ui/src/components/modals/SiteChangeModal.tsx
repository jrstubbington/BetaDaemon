import React, { useState } from 'react';
import { Activity, AlertTriangle } from 'lucide-react';
import { logSiteChange, errorMessage } from '../../api';

interface SiteChangeModalProps {
  onClose: () => void;
  onSaved: () => Promise<void> | void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const LOCATION_OPTIONS = ['Abdomen', 'Arm', 'Thigh', 'Buttocks'];

export const SiteChangeModal: React.FC<SiteChangeModalProps> = ({
  onClose,
  onSaved,
  showNotification,
}) => {
  const [location, setLocation] = useState('Abdomen');
  const [localTime, setLocalTime] = useState('');
  const [notes, setNotes] = useState('');
  const [previousSiteFailed, setPreviousSiteFailed] = useState(false);
  const [lookbackHours, setLookbackHours] = useState<string>('8');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);

    let parsedLookback = 8;
    if (previousSiteFailed) {
      parsedLookback = parseFloat(lookbackHours);
      if (!Number.isFinite(parsedLookback) || parsedLookback <= 0 || parsedLookback > 72) {
        setError('Lookback (hours) must be between 0.5 and 72 hours.');
        return;
      }
    }

    let isoTimestamp: string | undefined;
    if (localTime.trim()) {
      const dt = new Date(localTime);
      if (Number.isNaN(dt.getTime())) {
        setError('Invalid site change timestamp.');
        return;
      }
      isoTimestamp = dt.toISOString();
    }

    setSaving(true);
    try {
      await logSiteChange(location, notes.trim(), {
        timestamp: isoTimestamp,
        previous_site_failed: previousSiteFailed,
        failure_lookback_hours: previousSiteFailed ? parsedLookback : undefined,
      });
      showNotification(
        previousSiteFailed
          ? `Site change logged & ${parsedLookback}h leak exclusion recorded`
          : 'Site change logged',
        'success'
      );
      await onSaved();
      onClose();
    } catch (err: unknown) {
      const msg = errorMessage(err, 'Failed to log site change');
      setError(msg);
      showNotification(msg, 'error');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal-content" style={{ maxWidth: '460px' }} onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <h2 style={{ margin: 0, display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
            <Activity size={18} color="var(--accent-primary)" />
            <span>Log Infusion Site Change</span>
          </h2>
          <button type="button" onClick={onClose} className="modal-close" aria-label="Close">
            ✕
          </button>
        </div>

        <form onSubmit={handleSubmit} className="controls-form" style={{ gap: '0.95rem' }}>
          <div className="input-group">
            <label>Site Location</label>
            <select
              value={location}
              onChange={(e) => setLocation(e.target.value)}
              style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
            >
              {LOCATION_OPTIONS.map((opt) => (
                <option key={opt} value={opt}>
                  {opt}
                </option>
              ))}
            </select>
          </div>

          <div className="input-group">
            <label>Local Date &amp; Time (Optional — defaults to now)</label>
            <input
              type="datetime-local"
              value={localTime}
              onChange={(e) => setLocalTime(e.target.value)}
              style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
            />
          </div>

          <div className="input-group">
            <label>Notes (Optional)</label>
            <input
              type="text"
              value={notes}
              onChange={(e) => setNotes(e.target.value)}
              placeholder="e.g. Left side, kinked cannula or adhesive lift"
              style={{ padding: '0.6rem 0.8rem', fontSize: '0.95rem' }}
            />
          </div>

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
                fontSize: '0.9rem',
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
              <div style={{ marginTop: '0.75rem', display: 'flex', flexDirection: 'column', gap: '0.6rem' }}>
                <div className="input-group" style={{ marginBottom: 0 }}>
                  <label>Lookback (hours)</label>
                  <input
                    type="number"
                    min="0.5"
                    max="72"
                    step="0.5"
                    value={lookbackHours}
                    onChange={(e) => setLookbackHours(e.target.value)}
                    style={{ padding: '0.5rem 0.75rem', fontSize: '0.92rem' }}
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
                    Excludes this {lookbackHours || '8'}h window from SystemID refits and 6h coherence checks, and zeros the live EnKF subcutaneous insulin depot (<code>Isc1</code>/<code>Isc2</code>) so phantom leaked insulin does not stall dosing.
                  </span>
                </div>
              </div>
            )}
          </div>

          {error && (
            <div style={{ color: 'var(--status-crit-text)', fontSize: '0.82rem' }}>{error}</div>
          )}

          <div style={{ display: 'flex', gap: '0.6rem', justifyContent: 'flex-end', marginTop: '0.25rem' }}>
            <button type="button" onClick={onClose} className="btn-secondary" disabled={saving}>
              Cancel
            </button>
            <button type="submit" className="primary" disabled={saving}>
              {saving ? 'Saving...' : 'Commit Site Change'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
};
