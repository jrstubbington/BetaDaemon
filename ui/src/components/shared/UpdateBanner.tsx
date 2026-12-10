import { RefreshCw, X } from 'lucide-react';

interface UpdateBannerProps {
  /** Hide the banner until a different remote version is detected. */
  onDismiss: () => void;
}

/**
 * Subtle, dismissible top banner shown when the version checker detects a
 * newer deployed UI build (see hooks/useVersionCheck.ts). The user stays in
 * control: Refresh is the only reload path, and the X hides the banner.
 */
export default function UpdateBanner({ onDismiss }: UpdateBannerProps) {
  return (
    <div
      role="status"
      style={{
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
        flexWrap: 'wrap',
        gap: '0.4rem',
        padding: '0.45rem 0.75rem',
        fontSize: '0.82rem',
        background: 'var(--status-warn-soft)',
        borderBottom: '1px solid var(--status-warn-border)',
        color: 'var(--status-warn)',
      }}
    >
      <span>A new version of BetaDaemon is available.</span>
      <button
        type="button"
        onClick={() => window.location.reload()}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: '0.35rem',
          padding: '0.25rem 0.7rem',
          fontSize: '0.8rem',
          borderRadius: '8px',
          border: '1px solid var(--status-warn-border)',
          background: 'var(--bg-inset)',
          color: 'var(--status-warn)',
          cursor: 'pointer',
        }}
      >
        <RefreshCw size={13} />
        Refresh
      </button>
      <button
        type="button"
        onClick={onDismiss}
        aria-label="Dismiss update notification"
        title="Dismiss"
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          justifyContent: 'center',
          width: '1.6rem',
          height: '1.6rem',
          borderRadius: '8px',
          border: '1px solid transparent',
          background: 'transparent',
          color: 'var(--status-warn)',
          cursor: 'pointer',
        }}
      >
        <X size={14} />
      </button>
    </div>
  );
}
