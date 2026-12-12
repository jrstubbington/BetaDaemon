interface DiscoverConfirmDialogProps {
  open: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}

/**
 * Safety guard shown before "Discover Physiology Now": the run uses CMA-ES and
 * can replace the active champion multipliers, so an accidental tap must not
 * trigger it. Renders nothing while closed.
 */
export default function DiscoverConfirmDialog({ open, onConfirm, onCancel }: DiscoverConfirmDialogProps) {
  if (!open) return null;
  return (
    <div
      role="presentation"
      onClick={onCancel}
      style={{ position: 'fixed', inset: 0, zIndex: 1000, display: 'flex', alignItems: 'center', justifyContent: 'center', padding: '1rem', background: 'rgba(2, 6, 23, 0.6)' }}
    >
      <div
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="discover-confirm-title"
        aria-describedby="discover-confirm-desc"
        onClick={(e) => e.stopPropagation()}
        style={{ width: '100%', maxWidth: 420, boxSizing: 'border-box', padding: '1.1rem', borderRadius: '14px', background: 'var(--bg-elevated)', border: '1px solid var(--border-strong)', display: 'flex', flexDirection: 'column', gap: '0.75rem' }}
      >
        <h3 id="discover-confirm-title" style={{ margin: 0, fontSize: '1.05rem', color: 'var(--text-main)' }}>
          Run physiology discovery?
        </h3>
        <p id="discover-confirm-desc" style={{ margin: 0, fontSize: '0.86rem', lineHeight: 1.45, color: 'var(--text-secondary)' }}>
          This runs CMA-ES on your recent history and, if the new fit scores better, will replace the active
          champion multipliers used for forecasts and dosing. A good existing calibration can be overwritten.
        </p>
        <div style={{ display: 'flex', gap: '0.6rem', justifyContent: 'flex-end', flexWrap: 'wrap' }}>
          <button type="button" className="btn-secondary" onClick={onCancel} style={{ minHeight: 44, flex: '1 1 120px' }}>
            Cancel
          </button>
          <button type="button" className="btn-primary" onClick={onConfirm} style={{ minHeight: 44, flex: '1 1 120px' }}>
            Run Discovery
          </button>
        </div>
      </div>
    </div>
  );
}
