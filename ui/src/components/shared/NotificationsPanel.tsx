import { type ReactNode, useCallback, useEffect, useState } from 'react';
import { Bell, Moon, Smartphone } from 'lucide-react';
import {
  DEFAULT_PUSH_PREFERENCES,
  errorMessage,
  fetchPushPreferences,
  fetchVapidPublicKey,
  savePushPreferences,
  sendPushTest,
  subscribePush,
  unsubscribePush,
} from '../../api';
import { isPushSupported, urlBase64ToUint8Array } from '../../utils/pushSubscription';
import { siteTrackingEnabled } from '../../utils/pumpProfilePresentation';
import { mergePushPreferences } from '../../utils/pushPreferences';
import type { PumpProfile, PushPreferences } from '../../types';

interface NotificationsPanelProps {
  /** Active pump profile; hides the Site Age Reminder row for MDI. */
  pumpProfile: PumpProfile;
}

/** Preference fields rendered as boolean toggles. */
type BooleanPrefKey =
  | 'bolus_due'
  | 'bg_check_due'
  | 'hypo_risk'
  | 'site_change_due'
  | 'uncertainty_high'
  | 'quiet_hours_enabled'
  | 'hypo_bypass_quiet_hours';

const samePrefs = (a: PushPreferences, b: PushPreferences): boolean =>
  JSON.stringify(a) === JSON.stringify(b);

/**
 * Profile → Notifications: Web Push alert controls (moved here from the old
 * header bell popover). Three sections, all mobile-first (375–412px):
 *   - This Device: browser subscription toggle + Send Test Alert
 *   - Alert Triggers: per-category reminder toggles (server preferences)
 *   - Quiet Hours: window + hypo bypass
 * Alerts are reminders only and never feed dosing.
 */
export default function NotificationsPanel({ pumpProfile }: NotificationsPanelProps) {
  const supported = isPushSupported();
  const siteTracking = siteTrackingEnabled(pumpProfile);

  // Server-side alert preferences (draft + last-saved baseline for dirty state).
  const [prefs, setPrefs] = useState<PushPreferences>(DEFAULT_PUSH_PREFERENCES);
  const [savedPrefs, setSavedPrefs] = useState<PushPreferences>(DEFAULT_PUSH_PREFERENCES);
  const [isLoadingPrefs, setIsLoadingPrefs] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [isSaving, setIsSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [savedNotice, setSavedNotice] = useState(false);

  // Per-device browser subscription state (independent of server preferences).
  const [pushEnabled, setPushEnabled] = useState(false);
  const [pushBusy, setPushBusy] = useState(false);
  const [pushStatus, setPushStatus] = useState('');

  // Load preferences once on mount (deferred: no sync setState in effect body).
  useEffect(() => {
    let cancelled = false;
    const t = window.setTimeout(() => {
      fetchPushPreferences()
        .then((served) => {
          if (cancelled) return;
          const merged = mergePushPreferences(served);
          setPrefs(merged);
          setSavedPrefs(merged);
          setIsLoadingPrefs(false);
        })
        .catch((err: unknown) => {
          if (cancelled) return;
          setLoadError(errorMessage(err, 'Could not load notification preferences.'));
          setIsLoadingPrefs(false);
        });
    }, 0);
    return () => {
      cancelled = true;
      window.clearTimeout(t);
    };
  }, []);

  // Reflect an existing browser subscription on mount (deferred, same pattern).
  useEffect(() => {
    if (!supported) return;
    let cancelled = false;
    const t = window.setTimeout(() => {
      navigator.serviceWorker
        .getRegistration('/sw.js')
        .then((reg) => reg?.pushManager.getSubscription())
        .then((sub) => {
          if (!cancelled) setPushEnabled(Boolean(sub) && Notification.permission === 'granted');
        })
        .catch(() => undefined);
    }, 0);
    return () => {
      cancelled = true;
      window.clearTimeout(t);
    };
  }, [supported]);

  const enablePush = useCallback(async () => {
    const permission = await Notification.requestPermission();
    if (permission !== 'granted') throw new Error('Notification permission was not granted.');
    const reg = await navigator.serviceWorker.register('/sw.js');
    await navigator.serviceWorker.ready;
    const key = await fetchVapidPublicKey();
    const sub =
      (await reg.pushManager.getSubscription()) ??
      (await reg.pushManager.subscribe({
        userVisibleOnly: true,
        applicationServerKey: urlBase64ToUint8Array(key),
      }));
    await subscribePush(sub.toJSON());
  }, []);

  const disablePush = useCallback(async () => {
    const reg = await navigator.serviceWorker.getRegistration('/sw.js');
    const sub = await reg?.pushManager.getSubscription();
    if (sub) {
      await unsubscribePush(sub.endpoint).catch(() => undefined);
      await sub.unsubscribe();
    }
  }, []);

  const onDeviceToggle = async () => {
    setPushBusy(true);
    setPushStatus('');
    try {
      if (pushEnabled) {
        await disablePush();
        setPushEnabled(false);
        setPushStatus('Push alerts off for this device.');
      } else {
        await enablePush();
        setPushEnabled(true);
        setPushStatus('Push alerts on for this device.');
      }
    } catch (err) {
      setPushStatus(errorMessage(err, 'Could not change push alerts for this device.'));
    } finally {
      setPushBusy(false);
    }
  };

  const onTestAlert = async () => {
    setPushBusy(true);
    setPushStatus('');
    try {
      const res = await sendPushTest();
      setPushStatus(res.delivered > 0 ? 'Test alert sent.' : 'No device received the test. Re-enable alerts.');
    } catch (err) {
      setPushStatus(errorMessage(err, 'Test alert failed.'));
    } finally {
      setPushBusy(false);
    }
  };

  const setPref = <K extends keyof PushPreferences>(key: K, value: PushPreferences[K]) => {
    setPrefs((prev) => ({ ...prev, [key]: value }));
    setSavedNotice(false);
    setSaveError(null);
  };

  const onSave = async () => {
    setIsSaving(true);
    setSaveError(null);
    setSavedNotice(false);
    try {
      await savePushPreferences(prefs);
      setSavedPrefs(prefs);
      setSavedNotice(true);
    } catch (err) {
      setSaveError(errorMessage(err, 'Could not save notification preferences.'));
    } finally {
      setIsSaving(false);
    }
  };

  const isDirty = !samePrefs(prefs, savedPrefs);

  const triggerRows: ReadonlyArray<{
    key: BooleanPrefKey;
    label: string;
    desc: string;
  }> = [
    { key: 'bolus_due', label: 'Bolus Reminders', desc: 'Follow-up and extended-wave bolus reminders.' },
    { key: 'bg_check_due', label: 'BG Check Due', desc: 'Prompts when a VOI peak or fingerstick check is due.' },
    { key: 'hypo_risk', label: 'Hypo Risk', desc: 'Alerts when the low uncertainty bound approaches hypo range.' },
    // Site-age tracking only applies to pump profiles — hidden for MDI.
    ...(siteTracking
      ? [{ key: 'site_change_due' as const, label: 'Site Age Reminder', desc: 'Infusion-site wear reminders before the site cap.' }]
      : []),
    { key: 'uncertainty_high', label: 'High Uncertainty', desc: 'Nudges when the EnKF forecast cone widens.' },
  ];

  const sectionHeading = (icon: ReactNode, title: string) => (
    <h3
      style={{
        fontSize: '1.05rem',
        margin: '0 0 0.35rem',
        color: 'var(--text-main)',
        fontFamily: 'var(--font-title)',
        display: 'flex',
        alignItems: 'center',
        gap: '0.45rem',
      }}
    >
      {icon}
      {title}
    </h3>
  );

  const toggleRow = (
    label: string,
    desc?: string,
    checked: boolean = false,
    disabled: boolean = false,
    onChange?: (checked: boolean) => void,
    rowKey?: string,
  ) => (
    <label
      key={rowKey}
      style={{
        display: 'flex',
        alignItems: 'flex-start',
        gap: '0.6rem',
        minHeight: 44,
        padding: '0.35rem 0',
        cursor: disabled ? 'default' : 'pointer',
      }}
    >
      <input
        type="checkbox"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange?.(e.target.checked)}
        style={{ marginTop: '0.15rem', width: 18, height: 18, flexShrink: 0 }}
      />
      <span style={{ minWidth: 0 }}>
        <span style={{ display: 'block', fontWeight: 600, color: 'var(--text-main)', fontSize: '0.88rem' }}>{label}</span>
        {desc && (
          <span style={{ display: 'block', fontSize: '0.78rem', color: 'var(--text-muted)', lineHeight: 1.4 }}>{desc}</span>
        )}
      </span>
    </label>
  );

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
      <div>
        <h2
          style={{
            fontFamily: 'var(--font-title)',
            color: 'var(--text-main)',
            fontSize: '1.3rem',
            margin: 0,
            display: 'flex',
            alignItems: 'center',
            gap: '0.6rem',
          }}
        >
          <Bell size={20} style={{ color: 'var(--accent-primary)' }} />
          Notifications
        </h2>
        <span style={{ fontSize: '0.82rem', color: 'var(--text-muted)', marginTop: '0.2rem', display: 'block' }}>
          Web Push alert triggers, device delivery, and quiet hours. Alerts are reminders only and never alter dosing.
        </span>
      </div>

      {loadError && (
        <div
          role="alert"
          style={{
            padding: '0.6rem 0.75rem',
            borderRadius: '8px',
            background: 'var(--status-warn-soft)',
            border: '1px solid var(--status-warn-border)',
            color: 'var(--status-warn)',
            fontSize: '0.8rem',
            fontWeight: 600,
          }}
        >
          Could not load saved preferences — showing defaults. {loadError}
        </div>
      )}

      {/* ── This Device ─────────────────────────────────────── */}
      <section className="inset-panel" style={{ padding: '1.25rem' }} aria-label="This Device">
        {sectionHeading(<Smartphone size={18} style={{ color: 'var(--accent-primary)' }} />, 'This Device')}
        <p style={{ color: 'var(--text-muted)', fontSize: '0.82rem', margin: '0 0 0.85rem', lineHeight: 1.5 }}>
          Web Push delivery for this browser/device. The toggle below only changes this device's subscription.
        </p>
        {!supported ? (
          <span style={{ fontSize: '0.84rem', color: 'var(--text-muted)', lineHeight: 1.5 }}>
            Push isn't available here. On iPhone, add BetaDaemon to the Home Screen (iOS 16.4+) and open it from
            there.
          </span>
        ) : (
          <>
            {toggleRow(
              'Enable Push Alerts on This Device',
              'Grants notification permission and subscribes this browser.',
              pushEnabled,
              pushBusy,
              () => void onDeviceToggle(),
            )}
            <button
              type="button"
              className="btn-secondary"
              disabled={pushBusy || !pushEnabled}
              onClick={() => void onTestAlert()}
              style={{ minHeight: 44, marginTop: '0.35rem' }}
            >
              Send Test Alert
            </button>
          </>
        )}
        {pushStatus && (
          <span role="status" style={{ display: 'block', marginTop: '0.6rem', fontSize: '0.8rem', color: 'var(--text-secondary)' }}>
            {pushStatus}
          </span>
        )}
      </section>

      {/* ── Alert Triggers ──────────────────────────────────── */}
      <section className="inset-panel" style={{ padding: '1.25rem' }} aria-label="Alert Triggers">
        {sectionHeading(<Bell size={18} style={{ color: 'var(--accent-primary)' }} />, 'Alert Triggers')}
        <p style={{ color: 'var(--text-muted)', fontSize: '0.82rem', margin: '0 0 0.6rem', lineHeight: 1.5 }}>
          Choose which reminder categories may send push alerts. {isLoadingPrefs ? 'Loading your saved preferences…' : ''}
        </p>
        <div style={{ display: 'flex', flexDirection: 'column' }}>
          {triggerRows.map((row) =>
            toggleRow(row.label, row.desc, prefs[row.key], isLoadingPrefs, (checked) => setPref(row.key, checked), row.key),
          )}
        </div>
      </section>

      {/* ── Quiet Hours ─────────────────────────────────────── */}
      <section className="inset-panel" style={{ padding: '1.25rem' }} aria-label="Quiet Hours">
        {sectionHeading(<Moon size={18} style={{ color: 'var(--accent-primary)' }} />, 'Quiet Hours')}
        <p style={{ color: 'var(--text-muted)', fontSize: '0.82rem', margin: '0 0 0.6rem', lineHeight: 1.5 }}>
          Suppress non-critical alerts during a daily window (for example, while sleeping).
        </p>
        {toggleRow(
          'Enable Quiet Hours',
          undefined,
          prefs.quiet_hours_enabled,
          isLoadingPrefs,
          (checked) => setPref('quiet_hours_enabled', checked),
        )}
        <div style={{ display: 'flex', gap: '0.75rem', flexWrap: 'wrap', marginTop: '0.35rem' }}>
          <div className="input-group" style={{ marginBottom: 0, flex: '1 1 130px', minWidth: 0 }}>
            <label htmlFor="quiet-start">Start</label>
            <input
              id="quiet-start"
              type="time"
              value={prefs.quiet_start}
              disabled={!prefs.quiet_hours_enabled || isLoadingPrefs}
              onChange={(e) => setPref('quiet_start', e.target.value)}
              style={{ background: 'var(--bg-surface)', minHeight: 44 }}
            />
          </div>
          <div className="input-group" style={{ marginBottom: 0, flex: '1 1 130px', minWidth: 0 }}>
            <label htmlFor="quiet-end">End</label>
            <input
              id="quiet-end"
              type="time"
              value={prefs.quiet_end}
              disabled={!prefs.quiet_hours_enabled || isLoadingPrefs}
              onChange={(e) => setPref('quiet_end', e.target.value)}
              style={{ background: 'var(--bg-surface)', minHeight: 44 }}
            />
          </div>
        </div>
        {toggleRow(
          'Allow hypo risk alerts during quiet hours',
          'Hypo risk is safety-critical: keep it on to stay reachable overnight.',
          prefs.hypo_bypass_quiet_hours,
          isLoadingPrefs || !prefs.quiet_hours_enabled,
          (checked) => setPref('hypo_bypass_quiet_hours', checked),
        )}
      </section>

      {/* ── Save ────────────────────────────────────────────── */}
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.65rem', flexWrap: 'wrap' }}>
        <button
          type="button"
          className="btn-primary"
          onClick={() => void onSave()}
          disabled={!isDirty || isSaving || isLoadingPrefs}
          style={{ minHeight: 44 }}
        >
          {isSaving ? 'Saving...' : 'Save Preferences'}
        </button>
        {isDirty ? (
          <span
            style={{
              padding: '0.18rem 0.55rem',
              borderRadius: '999px',
              fontSize: '0.72rem',
              fontWeight: 700,
              background: 'var(--status-warn-soft)',
              border: '1px solid var(--status-warn-border)',
              color: 'var(--status-warn)',
            }}
          >
            Unsaved changes
          </span>
        ) : savedNotice ? (
          <span
            style={{
              padding: '0.18rem 0.55rem',
              borderRadius: '999px',
              fontSize: '0.72rem',
              fontWeight: 700,
              background: 'var(--status-ok-soft)',
              border: '1px solid var(--status-ok-border)',
              color: 'var(--status-ok)',
            }}
          >
            Saved
          </span>
        ) : null}
      </div>
      {saveError && (
        <div
          role="alert"
          style={{
            padding: '0.6rem 0.75rem',
            borderRadius: '8px',
            background: 'var(--status-crit-soft)',
            border: '1px solid var(--status-crit-border)',
            color: 'var(--status-crit-text)',
            fontSize: '0.8rem',
            fontWeight: 600,
          }}
        >
          {saveError}
        </div>
      )}
    </div>
  );
}
