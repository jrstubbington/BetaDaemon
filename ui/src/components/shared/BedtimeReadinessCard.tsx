import React from 'react';
import { Clock, Moon } from 'lucide-react';
import type { BedtimeReadiness } from '../../types';
import {
  formatBedtimeTimestamp,
  isBedtimeReadinessWindow,
  presentBedtimeReadinessStatus,
} from './bedtimeReadinessPresentation';

export interface BedtimeReadinessCardProps {
  readiness?: BedtimeReadiness | null;
  timeZone?: string;
  eveningOnly?: boolean;
  now?: Date;
}

/**
 * Compact "Safe to Sleep?" bedtime readiness card displaying the current
 * green/amber/red status pill, 1-line actionable headline, factor chips,
 * and optional recheck / estimated clear timestamps.
 */
export const BedtimeReadinessCard: React.FC<BedtimeReadinessCardProps> = ({
  readiness,
  timeZone,
  eveningOnly = false,
  now,
}) => {
  if (!readiness) return null;
  if (eveningOnly && !isBedtimeReadinessWindow(now, timeZone)) return null;

  const pres = presentBedtimeReadinessStatus(readiness.status);
  const reasons = Array.isArray(readiness.reasons) ? readiness.reasons.filter(Boolean) : [];
  const recheckTime = formatBedtimeTimestamp(readiness.suggested_recheck_at, timeZone);
  const clearTime = formatBedtimeTimestamp(readiness.estimated_clear_at, timeZone);

  return (
    <section
      className={`bedtime-readiness-card glass-panel ${pres.toneClass}`}
      aria-label="Safe to Sleep bedtime readiness"
    >
      <div className="bedtime-readiness-header">
        <div className="bedtime-readiness-title">
          <Moon size={15} aria-hidden="true" />
          <span>Safe to Sleep?</span>
        </div>
        <span className={`bedtime-status-pill ${pres.toneClass}`}>
          {pres.label}
        </span>
      </div>

      <p className="bedtime-headline">{readiness.headline}</p>

      {reasons.length > 0 && (
        <div className="bedtime-reason-chips">
          {reasons.map((reason, idx) => (
            <span key={`${idx}-${reason}`} className="bedtime-reason-chip tabular-nums">
              {reason}
            </span>
          ))}
        </div>
      )}

      {(recheckTime || clearTime) && (
        <div className="bedtime-timing-row tabular-nums">
          <Clock size={12} aria-hidden="true" />
          {recheckTime && (
            <span className="bedtime-timing-item">
              <span className="bedtime-timing-label">Recheck</span>{' '}
              <strong>{recheckTime}</strong>
            </span>
          )}
          {recheckTime && clearTime && (
            <span className="bedtime-timing-sep" aria-hidden="true">·</span>
          )}
          {clearTime && (
            <span className="bedtime-timing-item">
              <span className="bedtime-timing-label">Est. clear</span>{' '}
              <strong>{clearTime}</strong>
            </span>
          )}
        </div>
      )}
    </section>
  );
};

export default BedtimeReadinessCard;
