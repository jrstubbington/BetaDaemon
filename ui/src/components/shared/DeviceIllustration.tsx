import type { ReactElement } from 'react';
import { actionCurvePoints } from '../../utils/devicesCatalog';

// Inline SVG illustrations for Profile → Devices. Self-contained (no external
// image URLs); colours come from the app's theme variables so they follow the
// dark/teal (and light) palette. All art is decorative (aria-hidden).

const BODY = 'var(--bg-surface)';
const LINE = 'var(--text-muted)';
const ACCENT = 'var(--accent-primary)';
const SOFT = 'var(--accent-primary-soft)';

interface IllustrationProps {
  /** Preset id: pump, formulation or sensor id. */
  id: string;
  width?: number;
}

function Frame({ children, label }: { children: ReactElement | ReactElement[]; label: string }) {
  return (
    <svg
      viewBox="0 0 72 56"
      width="100%"
      height="100%"
      role="img"
      aria-hidden="true"
      focusable="false"
      data-illustration={label}
      style={{ display: 'block' }}
    >
      {children}
    </svg>
  );
}

const stroke = { fill: BODY, stroke: LINE, strokeWidth: 1.5 } as const;

const ART: Record<string, () => ReactElement> = {
  // ── Pumps ──────────────────────────────────────────────
  'omnipod-5': () => (
    <Frame label="omnipod-5">
      <ellipse cx="36" cy="46" rx="22" ry="3" fill={SOFT} />
      <path d="M12 34c0-12 10-20 24-20s24 8 24 20c0 4-3 7-7 7H19c-4 0-7-3-7-7z" {...stroke} />
      <path d="M20 34c0-7 7-12 16-12s16 5 16 12" fill="none" stroke={ACCENT} strokeWidth="1.5" strokeLinecap="round" />
      <circle cx="36" cy="30" r="3" fill={ACCENT} />
      <circle cx="50" cy="35" r="1.6" fill={ACCENT} />
    </Frame>
  ),
  'tandem-t-slim': () => (
    <Frame label="tandem-t-slim">
      <rect x="10" y="6" width="26" height="40" rx="5" {...stroke} />
      <rect x="14" y="10" width="18" height="22" rx="2.5" fill={SOFT} stroke={ACCENT} strokeWidth="1.2" />
      <path d="M17 26l4-5 3 3 5-7" fill="none" stroke={ACCENT} strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
      <circle cx="23" cy="39" r="3" fill="none" stroke={LINE} strokeWidth="1.2" />
      <path d="M36 38c10 0 8-14 16-14s6 14 12 14" fill="none" stroke={LINE} strokeWidth="1.5" strokeLinecap="round" />
      <circle cx="64" cy="38" r="3.2" fill={ACCENT} />
    </Frame>
  ),
  mdi: () => (
    <Frame label="mdi">
      <g transform="rotate(-28 36 28)">
        <rect x="8" y="22" width="14" height="12" rx="3" {...stroke} />
        <rect x="22" y="23" width="30" height="10" rx="2" {...stroke} />
        <rect x="26" y="25.5" width="14" height="5" rx="1" fill={SOFT} stroke={ACCENT} strokeWidth="1" />
        <rect x="52" y="21" width="9" height="14" rx="2.5" fill={ACCENT} stroke="none" />
        <path d="M61 28h8" stroke={LINE} strokeWidth="1.2" strokeLinecap="round" />
      </g>
    </Frame>
  ),
  default: () => (
    <Frame label="default">
      <rect x="12" y="12" width="48" height="32" rx="8" {...stroke} />
      <path d="M36 20v16M28 28h16" stroke={ACCENT} strokeWidth="2.5" strokeLinecap="round" />
    </Frame>
  ),

  // ── CGM sensors ────────────────────────────────────────
  dexcom_g6: () => (
    <Frame label="dexcom_g6">
      <ellipse cx="36" cy="30" rx="26" ry="17" {...stroke} />
      <rect x="25" y="22" width="22" height="16" rx="4" fill={SOFT} stroke={ACCENT} strokeWidth="1.3" />
      <circle cx="36" cy="30" r="2" fill={ACCENT} />
    </Frame>
  ),
  dexcom_g7: () => (
    <Frame label="dexcom_g7">
      <rect x="16" y="14" width="40" height="30" rx="14" {...stroke} />
      <rect x="27" y="22" width="18" height="14" rx="6" fill={SOFT} stroke={ACCENT} strokeWidth="1.3" />
      <circle cx="36" cy="29" r="1.8" fill={ACCENT} />
    </Frame>
  ),
  dexcom_g7_15d: () => (
    <Frame label="dexcom_g7_15d">
      <rect x="16" y="14" width="40" height="30" rx="14" {...stroke} />
      <rect x="27" y="22" width="18" height="14" rx="6" fill={SOFT} stroke={ACCENT} strokeWidth="1.3" />
      <circle cx="36" cy="29" r="1.8" fill={ACCENT} />
    </Frame>
  ),
  libre_2: () => (
    <Frame label="libre_2">
      <circle cx="36" cy="28" r="19" {...stroke} />
      <circle cx="36" cy="28" r="12" fill="none" stroke={ACCENT} strokeWidth="1.3" strokeDasharray="3 3" />
      <circle cx="36" cy="28" r="3.2" fill={ACCENT} />
    </Frame>
  ),
  libre_3: () => (
    <Frame label="libre_3">
      <circle cx="36" cy="28" r="14" {...stroke} />
      <circle cx="36" cy="28" r="8" fill={SOFT} stroke={ACCENT} strokeWidth="1.3" />
      <circle cx="36" cy="28" r="2.2" fill={ACCENT} />
    </Frame>
  ),
  medtronic_guardian: () => (
    <Frame label="medtronic_guardian">
      <path d="M8 34l14-18h28l14 18-14 8H22z" {...stroke} />
      <rect x="27" y="22" width="18" height="12" rx="3" fill={SOFT} stroke={ACCENT} strokeWidth="1.3" />
      <path d="M32 28h8" stroke={ACCENT} strokeWidth="1.6" strokeLinecap="round" />
    </Frame>
  ),
  none: () => (
    <Frame label="none">
      <rect x="8" y="16" width="32" height="26" rx="5" {...stroke} />
      <rect x="12" y="20" width="24" height="9" rx="2" fill={SOFT} stroke={ACCENT} strokeWidth="1.1" />
      <path d="M44 20c5 7 7 11 7 15a7 7 0 0 1-14 0c0-4 2-8 7-15z" fill="var(--status-crit-soft)" stroke="var(--status-crit)" strokeWidth="1.5" />
      <path d="M52 30l14 4" stroke={LINE} strokeWidth="1.2" strokeLinecap="round" />
    </Frame>
  ),
};

/** Mini insulin-action curve: shows the onset ramp and peak for a formulation. */
export function FormulationIllustration({ peakMin, diaMin, id }: { peakMin: number; diaMin: number; id: string }) {
  const W = 72;
  const H = 56;
  const x0 = 6;
  const y0 = 46;
  const pts = actionCurvePoints(peakMin, diaMin);
  const d = pts
    .map(([t, y], i) => `${i === 0 ? 'M' : 'L'}${(x0 + t * (W - 2 * x0)).toFixed(1)} ${(y0 - y * 34).toFixed(1)}`)
    .join(' ');
  const peakX = x0 + (peakMin / diaMin) * (W - 2 * x0);
  return (
    <svg viewBox={`0 0 ${W} ${H}`} width="100%" height="100%" aria-hidden="true" focusable="false" data-illustration={id} style={{ display: 'block' }}>
      <path d={`M${x0} ${y0}H${W - x0}`} stroke={LINE} strokeWidth="1" />
      <path d={`${d} L${W - x0} ${y0} L${x0} ${y0} Z`} fill={SOFT} stroke="none" />
      <path d={d} fill="none" stroke={ACCENT} strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
      <path d={`M${peakX.toFixed(1)} ${y0}V12`} stroke={ACCENT} strokeWidth="1" strokeDasharray="2 2" />
      <circle cx={peakX} cy={12} r="2.4" fill={ACCENT} />
    </svg>
  );
}

/** Decorative illustration for a pump or CGM sensor preset id. */
export default function DeviceIllustration({ id, width = 72 }: IllustrationProps) {
  const art = ART[id] ?? ART.default;
  return <div style={{ width, height: (width * 56) / 72, flexShrink: 0 }}>{art()}</div>;
}
