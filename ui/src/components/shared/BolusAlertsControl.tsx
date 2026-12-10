import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Bell, BellOff } from 'lucide-react';
import { fetchVapidPublicKey, sendPushTest, subscribePush, unsubscribePush } from '../../api';
import { isPushSupported, urlBase64ToUint8Array } from '../../utils/pushSubscription';

const errorMessage = (err: unknown, fallback: string): string =>
  err instanceof Error && err.message ? err.message : fallback;

/**
 * Header control for Web Push bolus alerts: toggle (permission + PushManager
 * subscription, posted to /api/push/subscribe) and a "Send Test Alert" button.
 * Alerts are reminders only and never feed dosing.
 */
export default function BolusAlertsControl() {
  const supported = isPushSupported();
  const [open, setOpen] = useState(false);
  const [enabled, setEnabled] = useState(false);
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState('');
  const rootRef = useRef<HTMLDivElement>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);

  // Place the panel below the bell, clamped inside the viewport. Anchoring
  // with absolute right:0 clips off the LEFT edge on narrow screens when the
  // wrapped header puts the bell near the row start, so measure the button and
  // use fixed positioning with a clamped left offset instead.
  const [panelPos, setPanelPos] = useState<{ top: number; left: number } | null>(null);
  useLayoutEffect(() => {
    if (!open || !buttonRef.current) return;
    const place = () => {
      const btn = buttonRef.current;
      if (!btn) return;
      const r = btn.getBoundingClientRect();
      const vw = window.innerWidth;
      const width = Math.min(280, vw - 16);
      const left = Math.min(Math.max(8, r.left), Math.max(8, vw - width - 8));
      setPanelPos({ top: r.bottom + 6, left });
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [open]);

  // Reflect an existing browser subscription on mount (deferred: no sync setState in effect).
  useEffect(() => {
    if (!supported) return;
    let cancelled = false;
    const t = window.setTimeout(() => {
      navigator.serviceWorker.getRegistration('/sw.js')
        .then((reg) => reg?.pushManager.getSubscription())
        .then((sub) => {
          if (!cancelled) setEnabled(Boolean(sub) && Notification.permission === 'granted');
        })
        .catch(() => undefined);
    }, 0);
    return () => {
      cancelled = true;
      window.clearTimeout(t);
    };
  }, [supported]);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener('mousedown', onDown);
    return () => document.removeEventListener('mousedown', onDown);
  }, [open]);

  const enable = useCallback(async () => {
    const permission = await Notification.requestPermission();
    if (permission !== 'granted') throw new Error('Notification permission was not granted.');
    const reg = await navigator.serviceWorker.register('/sw.js');
    await navigator.serviceWorker.ready;
    const key = await fetchVapidPublicKey();
    const sub =
      (await reg.pushManager.getSubscription()) ??
      (await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: urlBase64ToUint8Array(key) }));
    await subscribePush(sub.toJSON());
  }, []);

  const disable = useCallback(async () => {
    const reg = await navigator.serviceWorker.getRegistration('/sw.js');
    const sub = await reg?.pushManager.getSubscription();
    if (sub) {
      await unsubscribePush(sub.endpoint).catch(() => undefined);
      await sub.unsubscribe();
    }
  }, []);

  const onToggle = async () => {
    setBusy(true);
    setStatus('');
    try {
      if (enabled) {
        await disable();
        setEnabled(false);
        setStatus('Bolus alerts off.');
      } else {
        await enable();
        setEnabled(true);
        setStatus('Bolus alerts on.');
      }
    } catch (err) {
      setStatus(errorMessage(err, 'Could not change bolus alerts.'));
    } finally {
      setBusy(false);
    }
  };

  const onTest = async () => {
    setBusy(true);
    setStatus('');
    try {
      const res = await sendPushTest();
      setStatus(res.delivered > 0 ? 'Test alert sent.' : 'No device received the test. Re-enable alerts.');
    } catch (err) {
      setStatus(errorMessage(err, 'Test alert failed.'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div ref={rootRef} style={{ position: 'relative' }}>
      <button
        ref={buttonRef}
        type="button"
        className="header-utility-btn"
        onClick={() => setOpen((v) => !v)}
        title="Bolus alerts"
        aria-label="Bolus alerts"
        aria-expanded={open}
        aria-haspopup="dialog"
        style={{
          // Accessible tap target at 375-412px: the pill padding alone leaves
          // an icon-only button under 36px, so pin the box explicitly.
          minWidth: 36,
          minHeight: 36,
          justifyContent: 'center',
          flexShrink: 0,
        }}
      >
        {enabled ? <Bell size={16} /> : <BellOff size={16} />}
      </button>
      {open && panelPos && (
        <div
          role="dialog"
          aria-label="Bolus alerts"
          style={{
            position: 'fixed',
            top: panelPos.top,
            left: panelPos.left,
            zIndex: 50,
            width: 'min(280px, calc(100vw - 16px))',
            maxHeight: '70vh',
            overflowY: 'auto',
            padding: '0.75rem',
            display: 'flex',
            flexDirection: 'column',
            gap: '0.6rem',
            background: 'var(--bg-inset)',
            border: '1px solid var(--border-color, rgba(255,255,255,0.15))',
            borderRadius: 12,
            fontSize: '0.85rem',
            boxShadow: '0 10px 30px rgba(0,0,0,0.35)',
          }}
        >
          {!supported ? (
            <span>
              Push isn&apos;t available here. On iPhone, add BetaDaemon to the Home Screen (iOS 16.4+) and open it from there.
            </span>
          ) : (
            <>
              <label style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', minHeight: 44 }}>
                <input type="checkbox" checked={enabled} disabled={busy} onChange={() => void onToggle()} />
                Enable Bolus Alerts
              </label>
              <button
                type="button"
                className="header-utility-btn"
                disabled={busy || !enabled}
                onClick={() => void onTest()}
                style={{ minHeight: 44 }}
              >
                Send Test Alert
              </button>
            </>
          )}
          {status && <span role="status">{status}</span>}
        </div>
      )}
    </div>
  );
}
