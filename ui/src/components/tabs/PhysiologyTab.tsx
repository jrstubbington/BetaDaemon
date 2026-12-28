import React, { useState } from 'react';
import { Activity, Bell, BookOpen, Cpu, Zap } from 'lucide-react';
import type { PhysiologyResponse } from '../../api';
import type { ClinicalSettings, DeviceSensorMeta, PumpProfile } from '../../types';
import NotificationsPanel from '../shared/NotificationsPanel';
import DevicesPanel from '../shared/DevicesPanel';
import DiscoverConfirmDialog from '../shared/DiscoverConfirmDialog';
import {
  hasClinicalSettingsChanges,
  parsePositiveClinicalDraftField,
  validateClinicalSettingsDraft,
  type ClinicalSettingsDraft,
} from '../../utils/clinicalSettings';

interface PhysiologyTabProps {
  physiologyData: PhysiologyResponse | null;
  isLoading: boolean;
  isCalibrating: boolean;
  isResettingBaseline?: boolean;
  calibrationStatus: string | null;
  onCalibrate: (forcePromote?: boolean) => void;
  onResetBaseline?: () => void;
  onRefresh: () => void;
  clinicalSettings: ClinicalSettings;
  clinicalDraft: ClinicalSettingsDraft;
  isSavingClinicalSettings: boolean;
  clinicalSaveError: string | null;
  clinicalSavedNotice: boolean;
  onClinicalFieldChange: (field: keyof ClinicalSettingsDraft, value: string) => void;
  onSaveClinicalSettings: React.FormEventHandler<HTMLFormElement>;
  onResetClinicalSettings: () => void;
  /** Active pump profile; drives Notifications trigger visibility (MDI site-age). */
  pumpProfile: PumpProfile;
  /** Called with the new active pump profile after a Devices change is saved. */
  onPumpProfileChange?: (profile: PumpProfile) => void;
  /** Called with the new active sensor metadata after a Devices change is saved. */
  onSensorMetaChange?: (sensor: DeviceSensorMeta) => void;
}

type ProfileSection = 'physiology' | 'devices' | 'notifications';

const describeMult = (val: number, lowText: string, highText: string) =>
  val >= 0.98 && val <= 1.02
    ? 'At physiological baseline.'
    : val > 1.02
      ? highText
      : lowText;

const PhysiologyTab: React.FC<PhysiologyTabProps> = ({
  physiologyData,
  isLoading,
  isCalibrating,
  isResettingBaseline = false,
  calibrationStatus,
  onCalibrate,
  onResetBaseline,
  onRefresh,
  clinicalSettings,
  clinicalDraft,
  isSavingClinicalSettings,
  clinicalSaveError,
  clinicalSavedNotice,
  onClinicalFieldChange,
  onSaveClinicalSettings,
  onResetClinicalSettings,
  pumpProfile,
  onPumpProfileChange,
  onSensorMetaChange,
}) => {
  // Profile sub-tab navigation: the physiology/calibration content shares the
  // Profile view with the Notifications (Web Push) controls that previously
  // lived in the header bell popover.
  const [section, setSection] = useState<ProfileSection>('physiology');
  // Safety guard: Discover Physiology Now needs an explicit confirmation.
  const [confirmDiscover, setConfirmDiscover] = useState(false);
  // Safety guard: Reset to Baseline demotes active champion multipliers.
  const [confirmReset, setConfirmReset] = useState(false);
  // Force Recalibrate: replace a stale Champion with the fitted Challenger (bounds still enforced).
  const [forceRecalibrate, setForceRecalibrate] = useState(false);

  return (
  <div className="custom-scroll" style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, overflowY: 'auto', gap: '1.25rem', paddingRight: '4px' }}>
    <div className="tab-nav" role="tablist" aria-label="Profile sections">
      <button
        type="button"
        role="tab"
        aria-selected={section === 'physiology'}
        className={`tab-btn ${section === 'physiology' ? 'active' : ''}`}
        onClick={() => setSection('physiology')}
        style={{ flexDirection: 'row', gap: '0.35rem', minHeight: 44 }}
      >
        <Activity size={15} />
        <span>Physiology</span>
      </button>
      <button
        type="button"
        role="tab"
        aria-selected={section === 'devices'}
        className={`tab-btn ${section === 'devices' ? 'active' : ''}`}
        onClick={() => setSection('devices')}
        style={{ flexDirection: 'row', gap: '0.35rem', minHeight: 44 }}
      >
        <Cpu size={15} />
        <span>Devices</span>
      </button>
      <button
        type="button"
        role="tab"
        aria-selected={section === 'notifications'}
        className={`tab-btn ${section === 'notifications' ? 'active' : ''}`}
        onClick={() => setSection('notifications')}
        style={{ flexDirection: 'row', gap: '0.35rem', minHeight: 44 }}
      >
        <Bell size={15} />
        <span>Notifications</span>
      </button>
    </div>
    {section === 'notifications' ? (
      <NotificationsPanel pumpProfile={pumpProfile} />
    ) : section === 'devices' ? (
      <DevicesPanel
        pumpProfile={pumpProfile}
        onPumpProfileChange={onPumpProfileChange}
        onSensorMetaChange={onSensorMetaChange}
      />
    ) : (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem' }}>
    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', borderBottom: '1px solid var(--border-subtle)', paddingBottom: '1rem', gap: '0.75rem', flexWrap: 'wrap' }}>
      <div>
        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)', fontSize: '1.45rem', margin: 0, display: 'flex', alignItems: 'center', gap: '0.6rem' }}>
          <Activity size={22} style={{ color: 'var(--accent-primary)' }} />
          Physiological &amp; Clinical Profile
        </h2>
        <span style={{ fontSize: '0.82rem', color: 'var(--text-muted)', marginTop: '0.2rem', display: 'block' }}>
          Personalized metabolic constants derived via System Identification alongside your clinical parameters.
        </span>
      </div>
      <div style={{ display: 'flex', gap: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
        {physiologyData && (
          <span
            style={{
              padding: '0.3rem 0.7rem',
              borderRadius: '999px',
              fontSize: '0.74rem',
              fontWeight: 700,
              background: physiologyData.is_calibrated ? 'var(--status-ok-soft)' : 'var(--status-warn-soft)',
              border: physiologyData.is_calibrated ? '1px solid var(--status-ok-border)' : '1px solid var(--status-warn-border)',
              color: physiologyData.is_calibrated ? 'var(--status-ok)' : 'var(--status-warn)',
            }}
          >
            {physiologyData.is_calibrated ? 'MAP-Calibrated' : 'Population Baseline'}
          </span>
        )}
        <label style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', minHeight: 44, fontSize: '0.85rem' }}>
          <input
            type="checkbox"
            checked={forceRecalibrate}
            onChange={(e) => setForceRecalibrate(e.target.checked)}
            disabled={isCalibrating}
          />
          Force Recalibrate
        </label>
        <button
          type="button"
          className="btn-secondary"
          onClick={() => setConfirmDiscover(true)}
          disabled={isCalibrating || isResettingBaseline}
          style={{ minHeight: 44 }}
        >
          {isCalibrating ? 'Discovering...' : 'Discover Physiology Now'}
        </button>
        <button
          type="button"
          className="btn-secondary"
          onClick={() => {
            if (onResetBaseline) setConfirmReset(true);
          }}
          disabled={!onResetBaseline || isCalibrating || isResettingBaseline || (physiologyData != null && !physiologyData.is_calibrated)}
          style={{ minHeight: 44 }}
        >
          {isResettingBaseline ? 'Resetting...' : 'Reset to Baseline'}
        </button>
        <button type="button" className="btn-primary" onClick={onRefresh} disabled={isLoading}>
          {isLoading ? 'Refreshing...' : 'Refresh Multipliers'}
        </button>
      </div>
    </div>

    {calibrationStatus && (
      <div
        className="inset-panel tabular-nums"
        style={{
          borderColor: 'var(--status-ok-border)',
          background: 'var(--status-ok-soft)',
          fontSize: '0.84rem',
          color: 'var(--text-main)',
        }}
      >
        {calibrationStatus}
      </div>
    )}

    {isLoading || !physiologyData ? (
      <div style={{ padding: '4rem', textAlign: 'center', color: 'var(--text-muted)', fontSize: '1rem' }}>
        <div className="loader-spinner" style={{ margin: '0 auto 1rem' }}></div>
        Loading your physiological model...
      </div>
    ) : (
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 300px), 1fr))', gap: '1.25rem', alignItems: 'start' }}>
        {/* Left Column: Physiological Model Parameters */}
        <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem', gridColumn: 'span 1' }}>
          <div className="inset-panel" style={{ padding: '1.25rem' }}>
            <h3 style={{ fontSize: '1.1rem', marginBottom: '0.4rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)', display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
              <Zap size={18} style={{ color: 'var(--accent-primary)' }} />
              Identified Model Multipliers &amp; Discovered Ratios
            </h3>
            <p style={{ color: 'var(--text-muted)', fontSize: '0.84rem', marginBottom: '1.15rem', lineHeight: 1.55 }}>
              BetaDaemon&apos;s 6D biphasic MAP CMA-ES optimizer calibrates insulin sensitivity, gastric emptying, hepatic output, and subcutaneous absorption against your real history, then simulates your ODEs to discover emergent CF and ICR.
            </p>

            {/* Highlight Cards: Model-Discovered CF and ICR */}
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: '0.85rem', marginBottom: '1rem' }}>
              <div className="stat-card highlight" style={{ background: 'var(--bg-surface)' }}>
                <span className="stat-label">Discovered Correction Factor (CF)</span>
                <div className="stat-value" style={{ fontSize: '1.75rem', margin: '0.3rem 0', color: 'var(--accent-primary)' }}>
                  ~{Math.round(physiologyData.discovered_cf || 0)} mg/dL / U
                </div>
                <div className="tabular-nums" style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                  Expected 5h glucose drop per 1U bolus (Peak action ~{physiologyData.peak_action_min || 60} min).
                </div>
              </div>

              <div className="stat-card" style={{ background: 'var(--bg-surface)', borderColor: 'var(--status-info-border)' }}>
                <span className="stat-label">Discovered Carb Ratio (ICR)</span>
                <div className="stat-value" style={{ fontSize: '1.75rem', margin: '0.3rem 0', color: 'var(--status-info)' }}>
                  1 : {Math.round(physiologyData.discovered_icr || 0)}g
                </div>
                <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                  Grams of carbohydrate covered cleanly by 1U rapid insulin over 5 hours.
                </div>
              </div>
            </div>

            {(() => {
              const ktrVal = physiologyData.ktr_multiplier ?? 1.0;
              const bioVal = physiologyData.carb_bioavailability_multiplier ?? 1.0;
              const km0Val = physiologyData.km0_multiplier ?? 1.0;
              const aDawnVal = physiologyData.a_dawn ?? 0.20;
              const aFotfVal = physiologyData.a_fotf ?? 0.40;
              return (
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(210px, 1fr))', gap: '0.75rem' }}>
                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">Insulin Sensitivity</span>
                    <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{physiologyData.insulin_sensitivity_multiplier.toFixed(2)}x</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      {describeMult(physiologyData.insulin_sensitivity_multiplier, 'More resistant to insulin than average.', 'More sensitive to insulin than average.')}
                    </div>
                  </div>

                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">Gastric Emptying</span>
                    <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{physiologyData.gastric_emptying_multiplier.toFixed(2)}x</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      {describeMult(physiologyData.gastric_emptying_multiplier, 'Digestion and carb absorption slower than average.', 'Digestion and carb absorption faster than average.')}
                    </div>
                  </div>

                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">Hepatic EGP (Liver)</span>
                    <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{physiologyData.egp_multiplier.toFixed(2)}x</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      {describeMult(physiologyData.egp_multiplier, 'Lower baseline liver glucose output than average.', 'Higher baseline liver glucose output than average.')}
                    </div>
                  </div>

                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">SubQ Absorption (Ktr)</span>
                    <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{ktrVal.toFixed(2)}x</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      {describeMult(ktrVal, 'Subcutaneous insulin absorbs more slowly into plasma.', 'Subcutaneous insulin enters circulation faster than average.')}
                    </div>
                  </div>

                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">Carb Bioavailability</span>
                    <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{bioVal.toFixed(2)}x</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      {describeMult(bioVal, 'Carbs have a weaker glycemic impact than average.', 'Carbs have a stronger glycemic impact than average.')}
                    </div>
                  </div>

                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">Glucose Disposal (Km0)</span>
                    <div className="stat-value" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>{km0Val.toFixed(2)}x</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      {describeMult(km0Val, 'Cells dispose of glucose more efficiently at normal ranges.', 'Cells dispose of glucose less efficiently at normal ranges.')}
                    </div>
                  </div>

                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">Dawn Phenomenon (A_dawn)</span>
                    <div className="stat-value tabular-nums" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>+{Math.round(aDawnVal * 100)}%</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      Peak circadian EGP_glyc surge centered at 06:30 local time (bounds 0–50%).
                    </div>
                  </div>

                  <div className="stat-card" style={{ background: 'var(--bg-surface)' }}>
                    <span className="stat-label">Feet-on-the-Floor (A_fotf)</span>
                    <div className="stat-value tabular-nums" style={{ fontSize: '1.55rem', margin: '0.3rem 0' }}>+{Math.round(aFotfVal * 100)}%</div>
                    <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>
                      Wake-triggered cortisol EGP_glyc pulse peaking 45 min after wake (bounds 0–45%).
                    </div>
                  </div>
                </div>
              );
            })()}

            {/* Coherence Gauge */}
            {physiologyData.coherence && (() => {
              const coh = physiologyData.coherence;
              const score = coh.score;
              const gaugeColor = score >= 85 ? 'var(--status-ok)' : score >= 65 ? 'var(--status-warn)' : 'var(--status-crit)';
              const radius = 54;
              const circumference = 2 * Math.PI * radius;
              const progress = (score / 100) * circumference;
              return (
                <div style={{ marginTop: '1.25rem', paddingTop: '1.15rem', borderTop: '1px solid var(--border-subtle)' }}>
                  <h4 style={{ fontSize: '0.95rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)', marginBottom: '0.85rem', display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
                    <Activity size={16} style={{ color: gaugeColor }} />
                    Model Coherence
                  </h4>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '1.5rem' }}>
                    <div style={{ position: 'relative', width: '106px', height: '106px', flexShrink: 0 }}>
                      <svg width="106" height="106" viewBox="0 0 130 130" style={{ transform: 'rotate(-90deg)' }}>
                        <circle cx="65" cy="65" r={radius} fill="none" stroke="var(--border-subtle)" strokeWidth="8" />
                        <circle cx="65" cy="65" r={radius} fill="none" stroke={gaugeColor} strokeWidth="8" strokeLinecap="round" strokeDasharray={`${progress} ${circumference}`} style={{ transition: 'stroke-dasharray 0.6s ease-out' }} />
                      </svg>
                      <div style={{ position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%, -50%)', textAlign: 'center' }}>
                        <div className="tabular-nums" style={{ fontSize: '1.45rem', fontWeight: 700, color: gaugeColor, fontFamily: 'var(--font-mono)' }}>{score.toFixed(0)}</div>
                        <div style={{ fontSize: '0.62rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.05em' }}>/ 100</div>
                      </div>
                    </div>
                    <div style={{ flex: 1 }}>
                      <div style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', padding: '0.2rem 0.65rem', borderRadius: '999px', background: 'var(--bg-surface)', border: '1px solid var(--border-subtle)', color: gaugeColor, fontSize: '0.76rem', fontWeight: 700, marginBottom: '0.45rem' }}>
                        {coh.rating}
                      </div>
                      <p style={{ color: 'var(--text-muted)', fontSize: '0.82rem', lineHeight: 1.5, margin: 0 }}>
                        {score >= 85 ? 'All identified parameters are within clinically expected ranges. The model is physiologically plausible.' : score >= 65 ? 'Some parameters have drifted from clinical norms. Predictions remain usable but may lose accuracy in edge cases.' : 'Multiple parameters have diverged significantly from expected values. Model predictions may be unreliable.'}
                      </p>
                    </div>
                  </div>

                  {coh.flags && coh.flags.length > 0 && (
                    <div style={{ marginTop: '0.85rem', display: 'flex', flexDirection: 'column', gap: '0.45rem' }}>
                      {coh.flags.map((flag) => (
                        <div key={flag.name} style={{ padding: '0.65rem 0.85rem', borderRadius: '8px', background: flag.severity === 'critical' ? 'var(--status-crit-soft)' : 'var(--status-warn-soft)', border: `1px solid ${flag.severity === 'critical' ? 'var(--status-crit-border)' : 'var(--status-warn-border)'}`, fontSize: '0.8rem' }}>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginBottom: '0.2rem' }}>
                            <span style={{ fontWeight: 700, color: flag.severity === 'critical' ? 'var(--status-crit-text)' : 'var(--status-warn)', textTransform: 'uppercase', fontSize: '0.68rem', letterSpacing: '0.04em' }}>{flag.severity}</span>
                            <span style={{ color: 'var(--text-main)', fontWeight: 600 }}>{flag.name}</span>
                          </div>
                          <div style={{ color: 'var(--text-secondary)', lineHeight: 1.4 }}>{flag.note}</div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              );
            })()}
          </div>
        </div>

        {/* Right Column: Clinical Parameters */}
        <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
          <form onSubmit={onSaveClinicalSettings} className="inset-panel" style={{ padding: '1.25rem' }}>
            {(() => {
              const isClinicalDirty = hasClinicalSettingsChanges(clinicalDraft, clinicalSettings);
              const validation = validateClinicalSettingsDraft(clinicalDraft);
              const previewICR = parsePositiveClinicalDraftField(clinicalDraft.icr) ?? clinicalSettings.icr;
              const previewCF = parsePositiveClinicalDraftField(clinicalDraft.cf) ?? clinicalSettings.cf;

              return (
                <>
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: '0.6rem', flexWrap: 'wrap', marginBottom: '0.4rem' }}>
                    <h3 style={{ fontSize: '1.1rem', margin: 0, color: 'var(--text-main)', fontFamily: 'var(--font-title)', display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
                      <BookOpen size={18} style={{ color: 'var(--accent-primary)' }} />
                      Clinical Parameters
                    </h3>
                    {isClinicalDirty ? (
                      <span style={{ padding: '0.18rem 0.55rem', borderRadius: '999px', fontSize: '0.72rem', fontWeight: 700, background: 'var(--status-warn-soft)', border: '1px solid var(--status-warn-border)', color: 'var(--status-warn)' }}>
                        Unsaved changes
                      </span>
                    ) : clinicalSavedNotice ? (
                      <span style={{ padding: '0.18rem 0.55rem', borderRadius: '999px', fontSize: '0.72rem', fontWeight: 700, background: 'var(--status-ok-soft)', border: '1px solid var(--status-ok-border)', color: 'var(--status-ok)' }}>
                        Saved
                      </span>
                    ) : null}
                  </div>
                  <p style={{ color: 'var(--text-muted)', fontSize: '0.84rem', marginBottom: '1.15rem', lineHeight: 1.5 }}>
                    Your established clinical settings used for reference alongside model predictions and on the Endo Report.
                  </p>

                  <div style={{ display: 'flex', flexDirection: 'column', gap: '1.05rem' }}>
                    <div className="input-group" style={{ marginBottom: 0 }}>
                      <label htmlFor="clinical-icr">Insulin-to-Carb Ratio (ICR)</label>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                        <input
                          id="clinical-icr"
                          type="number"
                          step="0.5"
                          min="1"
                          max="100"
                          value={clinicalDraft.icr}
                          style={{ width: '96px', background: 'var(--bg-surface)' }}
                          onChange={(e) => onClinicalFieldChange('icr', e.target.value)}
                        />
                        <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                          g/U (1U covers {previewICR}g carbs)
                        </span>
                      </div>
                    </div>

                    <div className="input-group" style={{ marginBottom: 0 }}>
                      <label htmlFor="clinical-cf">Correction Factor (ISF)</label>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                        <input
                          id="clinical-cf"
                          type="number"
                          step="1"
                          min="1"
                          max="400"
                          value={clinicalDraft.cf}
                          style={{ width: '96px', background: 'var(--bg-surface)' }}
                          onChange={(e) => onClinicalFieldChange('cf', e.target.value)}
                        />
                        <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                          mg/dL/U (1U drops BG by {previewCF} mg/dL)
                        </span>
                      </div>
                    </div>

                    <div className="input-group" style={{ marginBottom: 0 }}>
                      <label htmlFor="clinical-target-bg">Target Glucose</label>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                        <input
                          id="clinical-target-bg"
                          type="number"
                          step="5"
                          min="70"
                          max="180"
                          value={clinicalDraft.target_bg}
                          style={{ width: '96px', background: 'var(--bg-surface)' }}
                          onChange={(e) => onClinicalFieldChange('target_bg', e.target.value)}
                        />
                        <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                          mg/dL (optimal steady-state target)
                        </span>
                      </div>
                    </div>

                    <div className="input-group" style={{ marginBottom: 0 }}>
                      <label htmlFor="clinical-max-auto-basal">Max Auto-Basal Rate</label>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                        <input
                          id="clinical-max-auto-basal"
                          type="number"
                          step="0.1"
                          min="0.5"
                          max="15"
                          value={clinicalDraft.max_auto_basal_rate}
                          style={{ width: '96px', background: 'var(--bg-surface)' }}
                          onChange={(e) => onClinicalFieldChange('max_auto_basal_rate', e.target.value)}
                        />
                        <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                          U/hr (Omnipod 5 SmartAdjust ceiling)
                        </span>
                      </div>
                    </div>

                    <div className="input-group" style={{ marginBottom: 0 }}>
                      <label htmlFor="clinical-body-weight">Body Weight</label>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
                        <input
                          id="clinical-body-weight"
                          type="number"
                          step="0.1"
                          min="30"
                          max="250"
                          value={clinicalDraft.body_weight_kg}
                          style={{ width: '96px', background: 'var(--bg-surface)' }}
                          onChange={(e) => onClinicalFieldChange('body_weight_kg', e.target.value)}
                        />
                        <span className="tabular-nums" style={{ fontSize: '0.84rem', color: 'var(--text-muted)' }}>
                          kg (used for glucose distribution volume V_G)
                        </span>
                      </div>
                    </div>
                  </div>

                  {(!validation.valid || clinicalSaveError) && (
                    <div
                      role="alert"
                      style={{
                        marginTop: '0.95rem',
                        padding: '0.6rem 0.75rem',
                        borderRadius: '8px',
                        background: 'var(--status-crit-soft)',
                        border: '1px solid var(--status-crit-border)',
                        color: 'var(--status-crit-text)',
                        fontSize: '0.8rem',
                        fontWeight: 600,
                      }}
                    >
                      {clinicalSaveError || (!validation.valid ? validation.error : '')}
                    </div>
                  )}

                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.65rem', flexWrap: 'wrap', marginTop: '1.15rem' }}>
                    <button
                      type="submit"
                      className="btn-primary"
                      disabled={!isClinicalDirty || !validation.valid || isSavingClinicalSettings}
                    >
                      {isSavingClinicalSettings ? 'Saving...' : 'Save Parameters'}
                    </button>
                    {isClinicalDirty && (
                      <button
                        type="button"
                        className="btn-secondary"
                        onClick={onResetClinicalSettings}
                        disabled={isSavingClinicalSettings}
                      >
                        Reset
                      </button>
                    )}
                  </div>
                </>
              );
            })()}
          </form>
        </div>
      </div>
    )}
    </div>
    )}
    <DiscoverConfirmDialog
      open={confirmDiscover}
      onCancel={() => setConfirmDiscover(false)}
      onConfirm={() => {
        setConfirmDiscover(false);
        if (forceRecalibrate) {
          onCalibrate(true);
          setForceRecalibrate(false);
        } else {
          onCalibrate();
        }
      }}
    />
    {confirmReset && (
      <div
        role="presentation"
        onClick={() => setConfirmReset(false)}
        style={{ position: 'fixed', inset: 0, zIndex: 1000, display: 'flex', alignItems: 'center', justifyContent: 'center', padding: '1rem', background: 'rgba(2, 6, 23, 0.6)' }}
      >
        <div
          role="alertdialog"
          aria-modal="true"
          aria-labelledby="reset-baseline-title"
          aria-describedby="reset-baseline-desc"
          onClick={(e) => e.stopPropagation()}
          style={{ width: '100%', maxWidth: 420, boxSizing: 'border-box', padding: '1.1rem', borderRadius: '14px', background: 'var(--bg-elevated)', border: '1px solid var(--border-strong)', display: 'flex', flexDirection: 'column', gap: '0.75rem' }}
        >
          <h3 id="reset-baseline-title" style={{ margin: 0, fontSize: '1.05rem', color: 'var(--text-main)' }}>
            Reset to Population Baseline?
          </h3>
          <p id="reset-baseline-desc" style={{ margin: 0, fontSize: '0.86rem', lineHeight: 1.45, color: 'var(--text-secondary)' }}>
            This demotes the active calibrated champion so forecasts and dosing immediately return to neutral 1.0× multipliers. Historical calibration rows are kept in the database.
          </p>
          <div style={{ display: 'flex', gap: '0.6rem', justifyContent: 'flex-end', flexWrap: 'wrap' }}>
            <button type="button" className="btn-secondary" onClick={() => setConfirmReset(false)} style={{ minHeight: 44, flex: '1 1 120px' }}>
              Cancel
            </button>
            <button
              type="button"
              className="btn-primary"
              onClick={() => {
                setConfirmReset(false);
                onResetBaseline?.();
              }}
              style={{ minHeight: 44, flex: '1 1 120px' }}
            >
              Confirm Reset
            </button>
          </div>
        </div>
      </div>
    )}
  </div>
  );
};

export default PhysiologyTab;
