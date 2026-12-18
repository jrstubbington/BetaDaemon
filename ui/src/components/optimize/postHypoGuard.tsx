import React from 'react';
import { AlertTriangle, Lock } from 'lucide-react';

import {
  COHERENCE_ACK_LABEL,
  COHERENCE_LOCK_MESSAGE,
  type PlanFeasibilityInfo,
  type PostHypoGuardInfo,
} from './postHypoGuardHelpers';

/**
 * Explains the MODEL COHERENCE BLOCKED state. Logging is never removed: the
 * notice carries an explicit acknowledgment toggle so the user can always
 * record insulin they actually took (hard-disabling the Log button corrupts
 * IOB and makes model coherence worse).
 */
export const CoherenceLockNotice: React.FC<{
  reason?: string;
  acknowledged?: boolean;
  onAcknowledge?: (v: boolean) => void;
}> = ({ reason, acknowledged = false, onAcknowledge }) => (
  <div
    role="alert"
    data-testid="coherence-lock-notice"
    style={{
      display: 'flex',
      gap: '0.5rem',
      alignItems: 'flex-start',
      padding: '0.6rem 0.75rem',
      borderRadius: '10px',
      marginBottom: '0.6rem',
      background: 'var(--status-crit-soft, rgba(239,68,68,0.12))',
      border: '1px solid var(--status-crit-border, rgba(239,68,68,0.4))',
      color: 'var(--text-main)',
      fontSize: '0.82rem',
    }}
  >
    <Lock size={16} style={{ flexShrink: 0, marginTop: 2 }} />
    <div style={{ minWidth: 0, flex: 1 }}>
      <strong>Dosing locked — Model Coherence Blocked.</strong>
      <div>{COHERENCE_LOCK_MESSAGE}</div>
      {reason && <div style={{ color: 'var(--text-muted)', marginTop: '0.2rem' }}>{reason}</div>}
      {onAcknowledge && (
        <label
          data-testid="coherence-ack-toggle"
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: '0.4rem',
            marginTop: '0.45rem',
            fontWeight: 600,
            fontSize: '0.8rem',
            cursor: 'pointer',
          }}
        >
          <input
            type="checkbox"
            checked={acknowledged}
            onChange={(e) => onAcknowledge(e.target.checked)}
          />
          {COHERENCE_ACK_LABEL}
        </label>
      )}
    </div>
  </div>
);

/**
 * Amber advisory shown when a fresh fingerstick downgraded a 6h RMSE coherence
 * breach. Non-blocking: dosing stays available and the plan is fully usable.
 */
export const CoherenceSoftWarningBanner: React.FC<{ warning?: string | null }> = ({ warning }) => {
  if (!warning) return null;
  return (
    <div
      role="status"
      data-testid="coherence-soft-warning"
      style={{
        display: 'flex',
        gap: '0.5rem',
        alignItems: 'flex-start',
        padding: '0.6rem 0.75rem',
        borderRadius: '10px',
        marginBottom: '0.6rem',
        background: 'var(--status-warn-soft, rgba(245,158,11,0.12))',
        border: '1px solid var(--status-warn-border, rgba(245,158,11,0.45))',
        color: 'var(--text-main)',
        fontSize: '0.82rem',
      }}
    >
      <AlertTriangle size={16} style={{ flexShrink: 0, marginTop: 2, color: 'var(--status-warn, #f59e0b)' }} />
      <div style={{ minWidth: 0, flex: 1 }}>
        <strong>Model Coherence Advisory — dosing available.</strong>
        <div>{warning}</div>
      </div>
    </div>
  );
};

/** Amber callout shown above the plan when the post-hypo guard is active. */
export const PostHypoBanner: React.FC<{ guard?: PostHypoGuardInfo | null }> = ({ guard }) => {
  if (!guard || !guard.active) return null;
  const held = guard.held === true || guard.attenuation_factor === 0;
  return (
    <div
      role="status"
      data-testid="post-hypo-banner"
      style={{
        display: 'flex',
        gap: '0.5rem',
        alignItems: 'flex-start',
        padding: '0.6rem 0.75rem',
        borderRadius: '10px',
        marginBottom: '0.6rem',
        background: 'var(--status-warn-soft, rgba(245,158,11,0.12))',
        border: '1px solid var(--status-warn-border, rgba(245,158,11,0.45))',
        color: 'var(--text-main)',
        fontSize: '0.82rem',
      }}
    >
      <AlertTriangle size={16} style={{ flexShrink: 0, marginTop: 2, color: 'var(--status-warn, #f59e0b)' }} />
      <div>
        <strong>{held ? 'Post-hypo hold: bolus held at 0 U' : 'Post-hypo recovery: bolus attenuated'}</strong>
        <div className="tabular-nums">
          Recent low: {Math.round(guard.nadir_mg_dl)} mg/dL
          {!held && (
            <>
              {' · '}Rescue carbs excluded: {Math.round(guard.rescue_carbs_deducted_g)} g
              {' · '}Coverage: {Math.round(guard.attenuation_factor * 100)}%
            </>
          )}
        </div>
        {guard.reason && <div style={{ color: 'var(--text-muted)', marginTop: '0.2rem' }}>{guard.reason}</div>}
      </div>
    </div>
  );
};

/**
 * Alert callout shown above the plan when the optimizer collapsed to 0.0U or
 * diverged sharply from the user's clinical ICR on a substantial meal at normal BG.
 */
export const PlanFeasibilityBanner: React.FC<{ feasibility?: PlanFeasibilityInfo | null }> = ({
  feasibility,
}) => {
  if (!feasibility || (!feasibility.infeasible && !feasibility.model_mismatch)) return null;
  const isZero =
    feasibility.code === 'zero_feasible_range' || feasibility.code === 'zero_bolus_large_meal';
  return (
    <div
      role="alert"
      data-testid="plan-feasibility-banner"
      style={{
        display: 'flex',
        gap: '0.5rem',
        alignItems: 'flex-start',
        padding: '0.6rem 0.75rem',
        borderRadius: '10px',
        marginBottom: '0.6rem',
        background: 'var(--status-crit-soft, rgba(239,68,68,0.12))',
        border: '1px solid var(--status-crit-border, rgba(239,68,68,0.4))',
        color: 'var(--text-main)',
        fontSize: '0.82rem',
      }}
    >
      <AlertTriangle size={16} style={{ flexShrink: 0, marginTop: 2, color: 'var(--status-crit, #ef4444)' }} />
      <div style={{ minWidth: 0, flex: 1 }}>
        <strong>
          {isZero ? 'Model Mismatch — Plan Infeasible' : 'Model Mismatch — Extreme ICR Divergence'}
        </strong>
        <div className="tabular-nums">
          Optimizer: {feasibility.recommended_total_u.toFixed(1)} U vs IOB-adjusted ICR Ref:{' '}
          {feasibility.clinical_ref_u.toFixed(1)} U ({Math.round(feasibility.reduction_frac * 100)}% reduction)
        </div>
        {feasibility.reason && (
          <div style={{ color: 'var(--text-muted)', marginTop: '0.2rem' }}>{feasibility.reason}</div>
        )}
      </div>
    </div>
  );
};
