import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Clock,
  Cpu,
  Database,
  HardDrive,
  RefreshCw,
  Syringe,
  WifiOff,
} from 'lucide-react';
import { fetchEnKFResiduals, fetchMLStatus, isAbortError } from '../../api';
import type {
  EnKFResidualBreakdownResponse,
  MLStatusResponse,
  ResidualBucketStats,
} from '../../types';
import {
  formatMetricMgdl,
  formatSignedResidual,
  formatStatusTimestamp,
  mlSidecarBadge,
  residualColorFor,
  residualToneFor,
  sparseNoticeText,
} from './enkfResidualsHelpers';

interface EnKFResidualsTabProps {
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const ResidualBucketCard: React.FC<{
  bucket: ResidualBucketStats;
  titleOverride?: string;
  subtitleOverride?: string;
}> = ({ bucket, titleOverride, subtitleOverride }) => {
  const tone = residualToneFor(bucket.mean_residual_mgdl, bucket.n);
  const color = residualColorFor(tone);
  const title = titleOverride ?? bucket.label;
  const sub = subtitleOverride ?? bucket.sublabel;

  return (
    <div className={`research-residual-card tone-${tone}`}>
      <div className="research-residual-card-head">
        <div className="research-residual-card-title-wrap">
          <span className="research-residual-card-title">{title}</span>
          {sub && <span className="research-residual-card-sub">{sub}</span>}
        </div>
        <div className="research-residual-badges">
          <span className="research-n-pill tabular-nums">n={bucket.n}</span>
          {bucket.n > 0 && bucket.low_sample && (
            <span className="research-low-n-pill" title="Low sample size (n < 5)">
              low n
            </span>
          )}
        </div>
      </div>

      {bucket.n === 0 ? (
        <div className="research-residual-empty">
          <span className="research-residual-value muted tabular-nums">—</span>
          <span className="research-residual-empty-note">No observations</span>
        </div>
      ) : (
        <div className="research-residual-metrics">
          <div className="research-residual-primary">
            <span className="research-residual-value tabular-nums" style={{ color }}>
              {formatSignedResidual(bucket.mean_residual_mgdl)}
            </span>
            <span className="research-residual-unit">mg/dL</span>
          </div>
          <div className="research-residual-secondary tabular-nums">
            <span>RMSE {formatMetricMgdl(bucket.rmse_mgdl)}</span>
            {bucket.mae_mgdl != null && <span>MAE {formatMetricMgdl(bucket.mae_mgdl)}</span>}
          </div>
        </div>
      )}
    </div>
  );
};

export const ResidualLSTMStatusCard: React.FC<{
  status: MLStatusResponse | null;
  loading?: boolean;
}> = ({ status, loading = false }) => {
  if (!status) {
    return (
      <section className="glass-panel endo-section ml-status-card" aria-label="Residual LSTM Status">
        <div className="ml-status-header">
          <div className="ml-status-title-row">
            <Cpu size={16} color="var(--accent-primary)" />
            <h3 className="ml-status-title">Residual LSTM Status</h3>
          </div>
          <span className="ml-status-pill tone-warn">
            {loading ? 'Checking…' : 'Unavailable'}
          </span>
        </div>
        <p className="endo-muted-small" style={{ margin: '0.35rem 0 0' }}>
          {loading
            ? 'Probing ML sidecar and counting buffered continuous CGM training windows…'
            : 'ML status unavailable.'}
        </p>
      </section>
    );
  }

  const badge = mlSidecarBadge(status);
  const checkpointDir = status.model_dir || '/data/models';
  const checkpointLabel = status.checkpoint_exists
    ? status.model_loaded
      ? 'Loaded'
      : 'Saved (unloaded)'
    : 'No checkpoint';

  return (
    <section className="glass-panel endo-section ml-status-card" aria-label="Residual LSTM Status">
      <div className="ml-status-header">
        <div className="ml-status-title-row">
          <Cpu size={16} color="var(--accent-primary)" />
          <h3 className="ml-status-title">Residual LSTM Status</h3>
        </div>
        <span className={`ml-status-pill tone-${badge.tone}`}>
          {badge.tone === 'offline' ? (
            <WifiOff size={12} />
          ) : badge.tone === 'ok' ? (
            <CheckCircle2 size={12} />
          ) : (
            <AlertTriangle size={12} />
          )}
          <span>{badge.label}</span>
        </span>
      </div>

      <div className="ml-status-grid">
        <div className="ml-status-cell">
          <span className="ml-status-label">
            <Activity size={12} /> Sidecar Health
          </span>
          <strong className="ml-status-value">
            {status.sidecar_reachable ? 'Healthy (:8000)' : 'Unreachable'}
          </strong>
          <span className="ml-status-meta">
            {status.sidecar_reachable
              ? status.model_loaded
                ? 'Weights active for hybrid forecasts'
                : 'Running fresh/untrained weights'
              : status.sidecar_error || 'Sidecar offline — ODE forecasts unaffected'}
          </span>
        </div>

        <div className="ml-status-cell">
          <span className="ml-status-label">
            <Database size={12} /> Buffered Windows ({status.lookback_days}d)
          </span>
          <strong className="ml-status-value tabular-nums">
            {status.eligible_training_windows}
            <span className="ml-status-value-sub"> / min {status.min_windows_to_train}</span>
          </strong>
          <span className="ml-status-meta tabular-nums">
            {status.eligible_training_windows >= status.min_windows_to_train
              ? 'Ready for autonomous 8h-window training'
              : `Longest streak: ${status.longest_continuous_hours.toFixed(1)}h (needs 8h continuous)`}
          </span>
        </div>

        <div className="ml-status-cell">
          <span className="ml-status-label">
            <HardDrive size={12} /> Checkpoint Persistence
          </span>
          <strong className="ml-status-value">{checkpointLabel}</strong>
          <span className="ml-status-meta ml-status-path">
            {checkpointDir}
            {status.checkpoint_updated_at
              ? ` · ${formatStatusTimestamp(status.checkpoint_updated_at)}`
              : ''}
          </span>
        </div>

        <div className="ml-status-cell">
          <span className="ml-status-label">
            <Clock size={12} /> Last Trained
          </span>
          <strong className="ml-status-value">
            {formatStatusTimestamp(status.last_trained_at)}
          </strong>
          <span className="ml-status-meta">
            {status.last_trained_at
              ? 'Autonomous 24h cycle'
              : status.checkpoint_updated_at
              ? 'No train run since sidecar start'
              : 'Waiting for first 8h CGM batch'}
          </span>
        </div>
      </div>
    </section>
  );
};

export const EnKFResidualBreakdownContent: React.FC<{
  data: EnKFResidualBreakdownResponse;
}> = ({ data }) => {
  const notice = sparseNoticeText(data);
  const overallTone = residualToneFor(data.overall.mean_residual_mgdl, data.overall.n);
  const overallColor = residualColorFor(overallTone);

  return (
    <div className="research-residuals-sections">
      {notice && (
        <div className="research-sparse-banner" role="status">
          <AlertTriangle size={16} style={{ flexShrink: 0 }} />
          <span>{notice}</span>
        </div>
      )}

      {/* Overall Summary & Sign Legend */}
      <section className="glass-panel endo-section" aria-label="Overall EnKF Residuals">
        <div className="research-overall-row">
          <div className="research-overall-stat">
            <span className="endo-muted-small">Mean Residual (Actual − Predicted)</span>
            <div className="research-overall-hero">
              <strong className="tabular-nums" style={{ color: overallColor }}>
                {formatSignedResidual(data.overall.mean_residual_mgdl)}
              </strong>
              <span>mg/dL</span>
            </div>
          </div>

          <div className="research-overall-kpis">
            <div className="research-mini-kpi">
              <span className="endo-muted-small">RMSE</span>
              <strong className="tabular-nums">
                {formatMetricMgdl(data.overall.rmse_mgdl)} mg/dL
              </strong>
            </div>
            <div className="research-mini-kpi">
              <span className="endo-muted-small">Observations</span>
              <strong className="tabular-nums">
                {data.total_observations}
                {data.excluded_count > 0 ? ` (${data.excluded_count} excl.)` : ''}
              </strong>
            </div>
            <div className="research-mini-kpi">
              <span className="endo-muted-small">CGM Coverage</span>
              <strong className="tabular-nums">{data.cgm_coverage_pct.toFixed(1)}%</strong>
            </div>
          </div>
        </div>

        <div className="research-legend-row">
          <span className="research-legend-item">
            <span className="research-legend-dot" style={{ background: '#ef4444' }} />
            + Actual &gt; Pred (under-predicted / resistance)
          </span>
          <span className="research-legend-item">
            <span className="research-legend-dot" style={{ background: '#10b981' }} />
            ±6 mg/dL well-calibrated
          </span>
          <span className="research-legend-item">
            <span className="research-legend-dot" style={{ background: '#0ea5e9' }} />
            − Actual &lt; Pred (over-predicted / extra sensitivity)
          </span>
        </div>
      </section>

      {/* 1. Bolus Size & Post-Bolus Timing */}
      <section className="glass-panel endo-section" aria-label="Bolus Size and Post-Bolus Timing Residuals">
        <div className="endo-panel-heading">
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.42rem' }}>
            <Syringe size={16} color="var(--accent-primary)" />
            Bolus Size &amp; Post-Bolus Timing
          </span>
          <span className="endo-muted-small">
            Early (0–90m hepatic EGP) vs. Mid-to-Late (90–240m peripheral)
          </span>
        </div>

        <div className="research-bolus-matrix">
          {data.by_bolus_size_timing.map((row) => (
            <div key={row.size_key} className="research-bolus-row">
              <div className="research-bolus-tier">{row.size_label}</div>
              <div className="research-bolus-cells">
                <ResidualBucketCard
                  bucket={row.early}
                  titleOverride="Early"
                  subtitleOverride="0–90m"
                />
                <ResidualBucketCard
                  bucket={row.mid_late}
                  titleOverride="Mid-to-Late"
                  subtitleOverride="90–240m"
                />
              </div>
            </div>
          ))}
        </div>
      </section>

      {/* 2. Time of Day */}
      <section className="glass-panel endo-section" aria-label="Time of Day Residuals">
        <div className="endo-panel-heading">
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.42rem' }}>
            <Clock size={16} color="var(--accent-primary)" />
            Time of Day
          </span>
          <span className="endo-muted-small">Local 6-hour clock blocks</span>
        </div>

        <div className="research-tod-grid">
          {data.by_time_of_day.map((bucket) => (
            <ResidualBucketCard key={bucket.key} bucket={bucket} />
          ))}
        </div>
      </section>

      {/* 3. Pod / Site Age */}
      <section className="glass-panel endo-section" aria-label="Pod and Site Age Residuals">
        <div className="endo-panel-heading">
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.42rem' }}>
            <Activity size={16} color="var(--accent-primary)" />
            Pod / Site Age
          </span>
          <span className="endo-muted-small">
            Hours since last site change
            {data.unattributed_pod_age > 0
              ? ` · ${data.unattributed_pod_age} unattributed`
              : ''}
          </span>
        </div>

        <div className="research-site-grid">
          {data.by_pod_site_age.map((bucket) => (
            <ResidualBucketCard key={bucket.key} bucket={bucket} />
          ))}
        </div>
      </section>
    </div>
  );
};

const EnKFResidualsTab: React.FC<EnKFResidualsTabProps> = ({ showNotification }) => {
  const [days, setDays] = useState<number>(14);
  const [residuals, setResiduals] = useState<EnKFResidualBreakdownResponse | null>(null);
  const [mlStatus, setMLStatus] = useState<MLStatusResponse | null>(null);
  const [loading, setLoading] = useState<boolean>(false);
  const abortRef = useRef<AbortController | null>(null);

  const loadAll = useCallback(
    async (signal?: AbortSignal) => {
      const controller = signal ? null : new AbortController();
      if (controller) {
        abortRef.current?.abort();
        abortRef.current = controller;
      }
      const activeSignal = signal ?? controller!.signal;
      setLoading(true);
      try {
        const [resData, mlData] = await Promise.all([
          fetchEnKFResiduals(days, activeSignal),
          fetchMLStatus(activeSignal),
        ]);
        if (!activeSignal.aborted) {
          setResiduals(resData);
          setMLStatus(mlData);
        }
      } catch (err: unknown) {
        if (!isAbortError(err) && !activeSignal.aborted) {
          showNotification('Failed to load EnKF residual diagnostics', 'error');
        }
      } finally {
        if (!activeSignal.aborted) {
          setLoading(false);
        }
      }
    },
    [days, showNotification]
  );

  useEffect(() => {
    const controller = new AbortController();
    const run = async () => {
      await loadAll(controller.signal);
    };
    void run();
    return () => {
      controller.abort();
      abortRef.current?.abort();
    };
  }, [loadAll]);

  return (
    <div className="custom-scroll research-residuals-page">
      <div className="endo-header">
        <div>
          <h2 className="endo-title">EnKF Residual Breakdown</h2>
          <p className="endo-subtitle">
            Read-only out-of-sample filter residuals (actual − predicted) &amp; Residual LSTM pipeline status
          </p>
        </div>

        <div className="research-residuals-controls">
          <select
            value={days}
            onChange={(e) => setDays(Number(e.target.value))}
            aria-label="Residual breakdown lookback days"
            className="research-days-select"
          >
            <option value={7}>7 Days</option>
            <option value={14}>14 Days</option>
            <option value={30}>30 Days</option>
            <option value={60}>60 Days</option>
            <option value={90}>90 Days</option>
          </select>
          <button
            type="button"
            className="btn-secondary research-refresh-btn"
            onClick={() => loadAll()}
            disabled={loading}
          >
            <RefreshCw size={13} />
            <span>{loading ? 'Loading…' : 'Refresh'}</span>
          </button>
        </div>
      </div>

      <ResidualLSTMStatusCard status={mlStatus} loading={loading && !mlStatus} />

      {residuals ? (
        <EnKFResidualBreakdownContent data={residuals} />
      ) : (
        <div className="glass-panel endo-section">
          <p className="endo-muted-small" style={{ margin: 0 }}>
            {loading
              ? 'Replaying causal EnKF filter across lookback window…'
              : 'No residual breakdown loaded yet.'}
          </p>
        </div>
      )}
    </div>
  );
};

export default EnKFResidualsTab;
