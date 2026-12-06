import React, { useEffect, useState } from 'react';
import { ShieldCheck, AlertTriangle, X, RefreshCw, ArrowRight } from 'lucide-react';
import { auditFoodsGI, errorMessage } from '../../api';
import type { GIAuditResponse } from '../../types';
import { getGITierMeta } from './giTiers';

interface GIAuditModalProps {
  onClose: () => void;
  onApplied: () => Promise<void> | void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const GIAuditModal: React.FC<GIAuditModalProps> = ({ onClose, onApplied, showNotification }) => {
  const [loading, setLoading] = useState(true);
  const [applying, setApplying] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [audit, setAudit] = useState<GIAuditResponse | null>(null);

  const runDryRun = async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await auditFoodsGI(true);
      setAudit(res);
    } catch (err: unknown) {
      setError(errorMessage(err, 'Failed to run GI safety audit.'));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    const run = async () => {
      await runDryRun();
    };
    void run();
  }, []);

  const handleApply = async () => {
    if (!audit || audit.flagged_count === 0) return;
    setApplying(true);
    setError(null);
    try {
      const res = await auditFoodsGI(false);
      await onApplied();
      showNotification(`Updated GI classification for ${res.updated_count} food(s)`, 'success');
      onClose();
    } catch (err: unknown) {
      setError(errorMessage(err, 'Failed to apply GI updates.'));
    } finally {
      setApplying(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal-content" style={{ width: '95%', maxWidth: '820px' }}>
        <div className="modal-header" style={{ borderBottom: '1px solid var(--border-subtle)', paddingBottom: '0.85rem' }}>
          <div>
            <h2 style={{ margin: 0 }}>Glycemic Speed Safety Audit</h2>
            <p style={{ margin: '0.2rem 0 0', fontSize: '0.8rem', color: 'var(--text-muted)' }}>
              Detects high-fat or very-low-carb foods marked Fast/Rapid that would fight the physiological fat brake.
            </p>
          </div>
          <button type="button" onClick={onClose} className="modal-close" aria-label="Close">
            <X size={18} />
          </button>
        </div>

        {loading ? (
          <div style={{ padding: '2.5rem 1rem', textAlign: 'center', color: 'var(--text-muted)' }}>
            <RefreshCw size={24} className="spin" style={{ marginBottom: '0.6rem' }} />
            <div>Scanning Food Library macros…</div>
          </div>
        ) : error ? (
          <div className="foodlib-alert-error" style={{ marginTop: '0.75rem' }}>
            <AlertTriangle size={16} />
            <span>{error}</span>
          </div>
        ) : audit && audit.flagged_count === 0 ? (
          <div className="foodlib-audit-clean">
            <ShieldCheck size={32} color="var(--status-ok)" />
            <div>
              <strong>All {audit.total_scanned} foods look physiologically consistent</strong>
              <p style={{ margin: '0.25rem 0 0', fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                No high-fat or low-carb items are over-classified as Fast or Rapid.
              </p>
            </div>
          </div>
        ) : audit ? (
          <>
            <div className="foodlib-audit-summary">
              <span>
                Scanned <strong className="tabular-nums">{audit.total_scanned}</strong> foods ·{' '}
                <strong className="tabular-nums" style={{ color: 'var(--status-warn)' }}>
                  {audit.flagged_count} flagged
                </strong>{' '}
                for safety clamping
              </span>
            </div>

            <div className="foodlib-audit-table-wrap">
              <table className="foodlib-audit-table">
                <thead>
                  <tr>
                    <th>Food</th>
                    <th>Old Tier → New Tier</th>
                    <th>Rationale</th>
                  </tr>
                </thead>
                <tbody>
                  {audit.diffs.map((d) => {
                    const oldMeta = getGITierMeta(d.old_tier);
                    const newMeta = getGITierMeta(d.new_tier);
                    return (
                      <tr key={d.id}>
                        <td style={{ fontWeight: 600, color: 'var(--text-main)' }}>{d.name}</td>
                        <td>
                          <div style={{ display: 'inline-flex', alignItems: 'center', gap: '0.4rem', flexWrap: 'wrap' }}>
                            <span className="gi-pill tabular-nums" style={{ borderColor: oldMeta.color, color: oldMeta.color }}>
                              {oldMeta.badge} {oldMeta.shortLabel} ({d.old_gi})
                            </span>
                            <ArrowRight size={13} color="var(--text-muted)" />
                            <span className="gi-pill tabular-nums" style={{ borderColor: newMeta.color, color: newMeta.color }}>
                              {newMeta.badge} {newMeta.shortLabel} ({d.new_gi})
                            </span>
                          </div>
                        </td>
                        <td style={{ fontSize: '0.8rem', color: 'var(--text-secondary)', lineHeight: 1.4 }}>
                          {d.rationale}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </>
        ) : null}

        <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '0.65rem', marginTop: '1.25rem' }}>
          <button type="button" className="btn-secondary" onClick={onClose}>
            Close
          </button>
          {audit && audit.flagged_count > 0 && (
            <button type="button" className="primary" disabled={applying || loading} onClick={handleApply}>
              {applying ? 'Applying Updates…' : `Apply ${audit.flagged_count} Updates`}
            </button>
          )}
        </div>
      </div>
    </div>
  );
};

export default GIAuditModal;
