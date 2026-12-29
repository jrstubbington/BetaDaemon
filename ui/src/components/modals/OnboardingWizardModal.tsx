import React, { useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  Check,
  CheckCircle2,
  Droplet,
  HeartPulse,
  Sparkles,
  Syringe,
  User,
  X,
} from 'lucide-react';
import {
  errorMessage,
  fetchAnthropometrics,
  fetchCurrentState,
  fetchLatestSiteChange,
  type AnthropometricsResponse,
} from '../../api';
import type {
  ClinicalSettings,
  CurrentStateResponse,
  PumpProfile,
  SyncStatusResponse,
} from '../../types';
import {
  ONBOARDING_STEPS,
  ONBOARDING_STEP_COUNT,
  evaluateReadiness,
  formatWeightForUnit,
  loadSavedTdi,
  resolveOnboardingKeyAction,
  saveTdi,
  validateQuickProfileDraft,
  type WeightUnit,
} from './onboardingHelpers';

export interface OnboardingWizardModalProps {
  isFirstRun: boolean;
  clinicalSettings: ClinicalSettings;
  syncStatus: SyncStatusResponse | null;
  pumpProfile: PumpProfile;
  initialStep?: number;
  onSaveProfile: (settings: ClinicalSettings) => Promise<ClinicalSettings>;
  onOpenFieldManual: () => void;
  onFinishSetup: () => void;
  onClose: () => void;
  onOpenProfileDevices: () => void;
  onLogFirstReading: () => void;
  onLogSiteChange: () => void;
}

const OnboardingWizardModal: React.FC<OnboardingWizardModalProps> = ({
  isFirstRun,
  clinicalSettings,
  syncStatus,
  pumpProfile,
  initialStep = 0,
  onSaveProfile,
  onOpenFieldManual,
  onFinishSetup,
  onClose,
  onOpenProfileDevices,
  onLogFirstReading,
  onLogSiteChange,
}) => {
  const clampedInitial = Math.max(0, Math.min(ONBOARDING_STEP_COUNT - 1, initialStep));
  const [step, setStep] = useState(clampedInitial);
  const [acknowledged, setAcknowledged] = useState(!isFirstRun);

  // Lazy live readiness enrichment
  const [currentState, setCurrentState] = useState<CurrentStateResponse | null>(null);
  const [latestSiteChangeTs, setLatestSiteChangeTs] = useState<string | null>(null);
  const [anthropometrics, setAnthropometrics] = useState<AnthropometricsResponse | null>(null);

  // Step 2 inline editable form state (pre-filled from clinicalSettings / saved TDI)
  const initialWeightKg =
    clinicalSettings.body_weight_kg && clinicalSettings.body_weight_kg > 0
      ? clinicalSettings.body_weight_kg
      : 81.87;
  const [weightUnit, setWeightUnit] = useState<WeightUnit>('kg');
  const [weightInput, setWeightInput] = useState(() => formatWeightForUnit(initialWeightKg, 'kg'));
  const [tdiInput, setTdiInput] = useState(() => {
    const saved = loadSavedTdi();
    return saved !== null ? String(saved) : '';
  });
  const [icrInput, setIcrInput] = useState(() =>
    clinicalSettings.icr > 0 ? String(Number(clinicalSettings.icr.toFixed(1))) : '',
  );
  const [cfInput, setCfInput] = useState(() =>
    clinicalSettings.cf > 0 ? String(Number(clinicalSettings.cf.toFixed(1))) : '',
  );
  const [hasEditedProfile, setHasEditedProfile] = useState(false);
  const [isSavingProfile, setIsSavingProfile] = useState(false);
  const [profileSaveError, setProfileSaveError] = useState<string | null>(null);
  const [profileSavedAt, setProfileSavedAt] = useState<number | null>(null);
  const [saveAttemptFailedOnce, setSaveAttemptFailedOnce] = useState(false);

  // Sync incoming clinicalSettings into the form if the user hasn't started editing.
  const [prevClinicalKey, setPrevClinicalKey] = useState(
    `${clinicalSettings.body_weight_kg}|${clinicalSettings.icr}|${clinicalSettings.cf}`,
  );
  const nextClinicalKey = `${clinicalSettings.body_weight_kg}|${clinicalSettings.icr}|${clinicalSettings.cf}`;
  if (prevClinicalKey !== nextClinicalKey) {
    setPrevClinicalKey(nextClinicalKey);
    if (!hasEditedProfile) {
      const nextKg =
        clinicalSettings.body_weight_kg && clinicalSettings.body_weight_kg > 0
          ? clinicalSettings.body_weight_kg
          : initialWeightKg;
      setWeightInput(formatWeightForUnit(nextKg, weightUnit));
      setIcrInput(clinicalSettings.icr > 0 ? String(Number(clinicalSettings.icr.toFixed(1))) : '');
      setCfInput(clinicalSettings.cf > 0 ? String(Number(clinicalSettings.cf.toFixed(1))) : '');
    }
  }

  const canAdvanceFromStep0 = acknowledged || !isFirstRun;

  useEffect(() => {
    const controller = new AbortController();
    Promise.allSettled([
      fetchCurrentState(controller.signal),
      fetchLatestSiteChange(controller.signal),
      fetchAnthropometrics(controller.signal),
    ]).then(([stateRes, siteRes, anthroRes]) => {
      if (controller.signal.aborted) return;
      if (stateRes.status === 'fulfilled' && stateRes.value) {
        setCurrentState(stateRes.value);
      }
      if (siteRes.status === 'fulfilled' && siteRes.value?.timestamp) {
        setLatestSiteChangeTs(siteRes.value.timestamp);
      }
      if (anthroRes.status === 'fulfilled' && anthroRes.value) {
        setAnthropometrics(anthroRes.value);
      }
    });
    return () => controller.abort();
  }, []);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null;
      const isFormTarget =
        target !== null &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable);

      if (e.key !== 'Escape' && isFormTarget) return;

      const canStepRight = step === 0 ? canAdvanceFromStep0 : step === 1 ? false : true;
      const action = resolveOnboardingKeyAction(e.key, step, canStepRight);
      if (action === 'close') {
        e.preventDefault();
        onClose();
      } else if (action === 'prev') {
        e.preventDefault();
        setStep((prev) => Math.max(0, prev - 1));
      } else if (action === 'next') {
        e.preventDefault();
        setStep((prev) => Math.min(ONBOARDING_STEP_COUNT - 1, prev + 1));
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [step, canAdvanceFromStep0, onClose]);

  const connections = useMemo(
    () =>
      evaluateReadiness({
        clinicalSettings,
        anthropometrics,
        syncStatus,
        currentState,
        pumpProfile,
        latestSiteChangeTs,
      }),
    [clinicalSettings, anthropometrics, syncStatus, currentState, pumpProfile, latestSiteChangeTs],
  );

  const handleToggleWeightUnit = (nextUnit: WeightUnit) => {
    if (nextUnit === weightUnit) return;
    const raw = Number(weightInput.trim());
    if (weightInput.trim() && Number.isFinite(raw) && raw > 0) {
      const converted = nextUnit === 'lb' ? raw * 2.20462262185 : raw / 2.20462262185;
      setWeightInput(Number(converted.toFixed(1)).toString());
    }
    setWeightUnit(nextUnit);
  };

  const handleSaveAndAdvanceFromStep2 = async () => {
    const validation = validateQuickProfileDraft(
      {
        weight: weightInput,
        weightUnit,
        tdi: tdiInput,
        icr: icrInput,
        cf: cfInput,
      },
      clinicalSettings,
    );
    if (!validation.valid) {
      setProfileSaveError(validation.error);
      return;
    }

    setProfileSaveError(null);
    saveTdi(validation.tdi);

    if (saveAttemptFailedOnce && !hasEditedProfile) {
      setStep(2);
      return;
    }

    setIsSavingProfile(true);
    try {
      await onSaveProfile(validation.settings);
      setProfileSavedAt(Date.now());
      setSaveAttemptFailedOnce(false);
      setHasEditedProfile(false);
      setStep(2);
    } catch (err: unknown) {
      setSaveAttemptFailedOnce(true);
      setProfileSaveError(
        `Could not save to server (${errorMessage(err, 'offline')}). Your changes are kept here — tap Next again to continue.`,
      );
    } finally {
      setIsSavingProfile(false);
    }
  };

  const handleGoToStep = (targetStep: number) => {
    if (targetStep === step) return;
    if (targetStep > 0 && !canAdvanceFromStep0) return;
    setStep(Math.max(0, Math.min(ONBOARDING_STEP_COUNT - 1, targetStep)));
  };

  const activeMeta = ONBOARDING_STEPS[step];

  return (
    <div
      className="modal-backdrop onboarding-backdrop"
      role="dialog"
      aria-modal="true"
      aria-labelledby="onboarding-wizard-title"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="onboarding-modal">
        {/* Header + 3-step progress bar */}
        <div className="onboarding-header">
          <div className="onboarding-header-top">
            <div className="onboarding-brand">
              <div className="onboarding-brand-icon" aria-hidden="true">
                {step === 0 && <Sparkles size={18} />}
                {step === 1 && <User size={18} />}
                {step === 2 && <Droplet size={18} />}
              </div>
              <div>
                <h2 id="onboarding-wizard-title">{activeMeta.title}</h2>
                <span className="onboarding-step-caption">
                  Quick Setup · Step {step + 1} of {ONBOARDING_STEP_COUNT}
                </span>
              </div>
            </div>
            <button
              type="button"
              className="onboarding-close-btn"
              onClick={onClose}
              aria-label="Close setup wizard"
            >
              <X size={18} />
            </button>
          </div>

          <nav className="onboarding-progress" aria-label="Setup steps">
            {ONBOARDING_STEPS.map((meta) => {
              const isActive = meta.index === step;
              const isDone = meta.index < step;
              const locked = meta.index > 0 && !canAdvanceFromStep0;
              return (
                <button
                  key={meta.index}
                  type="button"
                  className={`onboarding-progress-step ${isActive ? 'is-active' : ''} ${isDone ? 'is-done' : ''}`}
                  aria-current={isActive ? 'step' : undefined}
                  disabled={locked}
                  onClick={() => handleGoToStep(meta.index)}
                >
                  <span className="onboarding-progress-track" />
                  <span className="onboarding-progress-label">
                    {meta.index + 1}. {meta.shortLabel}
                  </span>
                </button>
              );
            })}
          </nav>
        </div>

        {/* Body */}
        <div className="onboarding-body">
          {step === 0 && (
            <>
              <p className="onboarding-intro">
                Real meals contain more than carbs. Fat and protein slow digestion and push glucose up hours later—where a single upfront bolus often causes an early dip followed by a late spike.
              </p>

              <div className="onboarding-compare-grid">
                {/* Card A: Standard Carb Ratio */}
                <div className="onboarding-compare-card is-standard">
                  <div className="onboarding-compare-head">
                    <span className="onboarding-compare-title">Standard Carb Ratio</span>
                    <span className="onboarding-compare-sub">Flat upfront</span>
                  </div>
                  <svg
                    className="onboarding-compare-svg"
                    viewBox="0 0 260 112"
                    role="img"
                    aria-label="Standard carb ratio showing an early dip below 70 mg/dL followed by a late spike above 180 mg/dL"
                  >
                    <rect x="30" y="28" width="222" height="50" rx="4" fill="rgba(148,163,184,0.06)" />
                    <line x1="30" y1="28" x2="252" y2="28" stroke="#f59e0b" strokeWidth="1" strokeDasharray="4 4" opacity="0.65" />
                    <line x1="30" y1="78" x2="252" y2="78" stroke="#ef4444" strokeWidth="1.2" strokeDasharray="4 4" opacity="0.8" />
                    <text x="24" y="31" textAnchor="end" fill="#94a3b8" fontSize="9.5" fontFamily="monospace">180</text>
                    <text x="24" y="81" textAnchor="end" fill="#fca5a5" fontSize="9.5" fontFamily="monospace">70</text>
                    {/* Flat upfront bolus bar */}
                    <rect x="44" y="70" width="12" height="32" rx="2" fill="#f59e0b" opacity="0.9" />
                    <text x="44" y="109" fill="#94a3b8" fontSize="8.5" fontFamily="sans-serif">1× bolus</text>
                    {/* Curve: early dip below 70, late spike above 180 */}
                    <path
                      d="M32,56 C52,58 70,96 96,95 C124,94 148,46 184,18 C206,8 228,12 250,24"
                      fill="none"
                      stroke="#f59e0b"
                      strokeWidth="2.6"
                      strokeLinecap="round"
                    />
                    <circle cx="94" cy="95" r="3.5" fill="#ef4444" />
                    <circle cx="204" cy="11" r="3.5" fill="#f59e0b" />
                  </svg>
                  <p className="onboarding-compare-caption">
                    Flat upfront bolus → early dip below 70 and a late fat &amp; protein spike.
                  </p>
                </div>

                {/* Card B: BetaDaemon */}
                <div className="onboarding-compare-card is-better">
                  <div className="onboarding-compare-head">
                    <span className="onboarding-compare-title">BetaDaemon</span>
                    <span className="onboarding-compare-sub">Timed / split</span>
                  </div>
                  <svg
                    className="onboarding-compare-svg"
                    viewBox="0 0 260 112"
                    role="img"
                    aria-label="BetaDaemon timed and split dosing showing a smooth curve staying above the 70 mg/dL safety floor"
                  >
                    <rect x="30" y="28" width="222" height="50" rx="4" fill="rgba(20,184,166,0.10)" />
                    <line x1="30" y1="28" x2="252" y2="28" stroke="#f59e0b" strokeWidth="1" strokeDasharray="4 4" opacity="0.5" />
                    <line x1="30" y1="78" x2="252" y2="78" stroke="#ef4444" strokeWidth="1.2" strokeDasharray="4 4" opacity="0.8" />
                    <text x="24" y="31" textAnchor="end" fill="#94a3b8" fontSize="9.5" fontFamily="monospace">180</text>
                    <text x="24" y="81" textAnchor="end" fill="#fca5a5" fontSize="9.5" fontFamily="monospace">70</text>
                    {/* Timed / split bars */}
                    <rect x="44" y="82" width="10" height="20" rx="2" fill="#14b8a6" opacity="0.95" />
                    <rect x="92" y="88" width="9" height="14" rx="2" fill="#14b8a6" opacity="0.72" />
                    <rect x="116" y="88" width="9" height="14" rx="2" fill="#14b8a6" opacity="0.72" />
                    <rect x="140" y="90" width="9" height="12" rx="2" fill="#14b8a6" opacity="0.58" />
                    <text x="44" y="109" fill="#94a3b8" fontSize="8.5" fontFamily="sans-serif">split wave</text>
                    {/* Smooth in-range curve */}
                    <path
                      d="M32,56 C58,54 88,43 122,42 C158,41 196,47 250,51"
                      fill="none"
                      stroke="#2dd4bf"
                      strokeWidth="2.8"
                      strokeLinecap="round"
                    />
                  </svg>
                  <p className="onboarding-compare-caption">
                    Timed/split dosing → smooth curve staying above the 70 mg/dL safety floor.
                  </p>
                </div>
              </div>

              <div className="onboarding-disclaimer" role="note">
                <div className="onboarding-disclaimer-head">
                  <AlertTriangle size={16} />
                  <span>Research Prototype Disclaimer</span>
                </div>
                <p>
                  BetaDaemon is an experimental research prototype and is <strong>not an FDA-cleared medical device</strong>. Always confirm dosing decisions with your care team and approved pump or CGM tools.
                </p>
                <label className="onboarding-ack-label">
                  <input
                    type="checkbox"
                    checked={acknowledged}
                    onChange={(e) => setAcknowledged(e.target.checked)}
                  />
                  <span>I understand</span>
                </label>
              </div>
              {isFirstRun && !acknowledged && (
                <p className="onboarding-ack-hint">
                  Check &ldquo;I understand&rdquo; above to continue.
                </p>
              )}
            </>
          )}

          {step === 1 && (
            <div className="onboarding-form">
              <p className="onboarding-intro">
                Confirm a few basics so your starting estimates match your body. You can update these anytime in <strong>Profile</strong>.
              </p>

              <div className="onboarding-form-grid">
                <div className="onboarding-field is-full">
                  <label htmlFor="onb-weight">
                    <span>Body Weight</span>
                    <span className="onboarding-optional-tag">Required</span>
                  </label>
                  <div className="onboarding-input-row">
                    <input
                      id="onb-weight"
                      type="number"
                      inputMode="decimal"
                      step="0.1"
                      value={weightInput}
                      onChange={(e) => {
                        setWeightInput(e.target.value);
                        setHasEditedProfile(true);
                        setProfileSaveError(null);
                      }}
                    />
                    <div className="onboarding-unit-toggle" role="group" aria-label="Weight unit">
                      <button
                        type="button"
                        className={`onboarding-unit-btn ${weightUnit === 'kg' ? 'is-active' : ''}`}
                        onClick={() => handleToggleWeightUnit('kg')}
                      >
                        kg
                      </button>
                      <button
                        type="button"
                        className={`onboarding-unit-btn ${weightUnit === 'lb' ? 'is-active' : ''}`}
                        onClick={() => handleToggleWeightUnit('lb')}
                      >
                        lb
                      </button>
                    </div>
                  </div>
                </div>

                <div className="onboarding-field is-full">
                  <label htmlFor="onb-tdi">
                    <span>Total Daily Insulin (TDI, U/day)</span>
                    <span className="onboarding-optional-tag">Optional</span>
                  </label>
                  <input
                    id="onb-tdi"
                    type="number"
                    inputMode="decimal"
                    step="1"
                    placeholder="e.g. 48"
                    value={tdiInput}
                    onChange={(e) => {
                      setTdiInput(e.target.value);
                      setHasEditedProfile(true);
                      setProfileSaveError(null);
                    }}
                  />
                  <span className="onboarding-field-helper">
                    Used to set your Day-0 sensitivity baseline.
                  </span>
                </div>

                <div className="onboarding-field">
                  <label htmlFor="onb-icr">
                    <span>Default ICR (g/U)</span>
                    <span className="onboarding-optional-tag">Optional</span>
                  </label>
                  <input
                    id="onb-icr"
                    type="number"
                    inputMode="decimal"
                    step="0.5"
                    value={icrInput}
                    onChange={(e) => {
                      setIcrInput(e.target.value);
                      setHasEditedProfile(true);
                      setProfileSaveError(null);
                    }}
                  />
                </div>

                <div className="onboarding-field">
                  <label htmlFor="onb-cf">
                    <span>Default CF (mg/dL per U)</span>
                    <span className="onboarding-optional-tag">Optional</span>
                  </label>
                  <input
                    id="onb-cf"
                    type="number"
                    inputMode="decimal"
                    step="1"
                    value={cfInput}
                    onChange={(e) => {
                      setCfInput(e.target.value);
                      setHasEditedProfile(true);
                      setProfileSaveError(null);
                    }}
                  />
                </div>
              </div>

              {profileSaveError && (
                <div className="onboarding-error-box" role="alert">
                  <AlertTriangle size={15} />
                  <span>{profileSaveError}</span>
                </div>
              )}

              <div className="onboarding-save-row">
                {profileSavedAt !== null && !hasEditedProfile && (
                  <span className="onboarding-saved-pill">
                    <Check size={14} /> Saved
                  </span>
                )}
                {saveAttemptFailedOnce && (
                  <button
                    type="button"
                    className="onboarding-shortcut-btn is-secondary"
                    onClick={() => setStep(2)}
                  >
                    Continue without saving
                  </button>
                )}
              </div>
            </div>
          )}

          {step === 2 && (
            <>
              <p className="onboarding-intro">
                Connect what you have today—everything except glucose readings is optional, and you can finish setup anytime.
              </p>

              <div className="onboarding-connect-list">
                {connections.map((card) => (
                  <div
                    key={card.id}
                    className={`onboarding-connect-card is-${card.status}`}
                  >
                    <div className="onboarding-connect-top">
                      <div style={{ minWidth: 0 }}>
                        <div className="onboarding-connect-title">
                          {card.id === 'cgm_stream' && <Droplet size={15} color="var(--accent-primary)" />}
                          {card.id === 'heart_rate' && <HeartPulse size={15} color="var(--accent-primary)" />}
                          {card.id === 'site_changes' && <Syringe size={15} color="var(--status-warn)" />}
                          <span>{card.title}</span>
                        </div>
                        <p className="onboarding-connect-desc">{card.description}</p>
                        {card.subnote && <p className="onboarding-connect-sub">{card.subnote}</p>}
                      </div>
                      <span className={`onboarding-status-badge is-${card.status}`}>
                        {card.badge}
                      </span>
                    </div>

                    {card.id === 'cgm_stream' && (
                      <div className="onboarding-shortcuts">
                        <button
                          type="button"
                          className="onboarding-shortcut-btn"
                          onClick={onLogFirstReading}
                        >
                          Log a Reading
                        </button>
                        <button
                          type="button"
                          className="onboarding-shortcut-btn is-secondary"
                          onClick={onOpenProfileDevices}
                        >
                          Configure Devices
                        </button>
                      </div>
                    )}

                    {card.id === 'heart_rate' && (
                      <div className="onboarding-shortcuts">
                        <button
                          type="button"
                          className="onboarding-shortcut-btn is-secondary"
                          onClick={onOpenProfileDevices}
                        >
                          Device Settings
                        </button>
                      </div>
                    )}

                    {card.id === 'site_changes' && card.badge !== 'Not needed (MDI)' && (
                      <div className="onboarding-shortcuts">
                        <button
                          type="button"
                          className="onboarding-shortcut-btn is-secondary"
                          onClick={onLogSiteChange}
                        >
                          Log Site Change
                        </button>
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </>
          )}
        </div>

        {/* Sticky footer */}
        <div className="onboarding-footer">
          <div className="onboarding-footer-left">
            {step === ONBOARDING_STEP_COUNT - 1 ? (
              <button type="button" className="onboarding-btn-skip" onClick={onFinishSetup}>
                Done
              </button>
            ) : (
              <button type="button" className="onboarding-btn-skip" onClick={onClose}>
                {isFirstRun ? 'Skip for now' : 'Close'}
              </button>
            )}
            <span className="onboarding-kbd-hint">← / → · Esc</span>
          </div>

          <div className="onboarding-footer-right">
            {step > 0 && (
              <button
                type="button"
                className="onboarding-btn-nav"
                onClick={() => setStep((prev) => Math.max(0, prev - 1))}
              >
                <ArrowLeft size={15} />
                <span>Back</span>
              </button>
            )}
            {step === 0 && (
              <button
                type="button"
                className="onboarding-btn-primary"
                disabled={!canAdvanceFromStep0}
                onClick={() => setStep(1)}
              >
                <span>Next</span>
                <ArrowRight size={15} />
              </button>
            )}
            {step === 1 && (
              <button
                type="button"
                className="onboarding-btn-primary"
                disabled={isSavingProfile}
                onClick={handleSaveAndAdvanceFromStep2}
              >
                {isSavingProfile ? (
                  <span>Saving...</span>
                ) : (
                  <>
                    <CheckCircle2 size={15} />
                    <span>Next</span>
                  </>
                )}
              </button>
            )}
            {step === 2 && (
              <button
                type="button"
                className="onboarding-btn-primary"
                onClick={onOpenFieldManual}
              >
                <span>Open Field Manual →</span>
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
};

export default OnboardingWizardModal;
