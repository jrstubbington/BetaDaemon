// Shared presentation constants for the observational heart-rate overlays
// (Dashboard, History, Pinned Case Studies).
//
// HR is DISPLAY-ONLY telemetry: missing/absent samples must stay null — never
// 0, never summed, never interpolated across gaps, never projected into
// future predictions. Every HR line renders with connectNulls={false} so
// gaps stay visible, and every overlay defaults to OFF.
export const HEART_RATE_COLOR = '#fb7185';
export const HEART_RATE_STROKE_WIDTH = 1.25;
export const HEART_RATE_SERIES_NAME = 'Heart Rate';
export const HEART_RATE_DATA_KEY = 'heart_rate_bpm';
export const HEART_RATE_Y_AXIS_ID = 'hr';

// Formats a bpm sample for tooltips; null/absent renders as an em dash,
// never 0.
export const formatHeartRateBpm = (bpm: number | null | undefined): string =>
  typeof bpm === 'number' && Number.isFinite(bpm) ? `${Math.round(bpm)} bpm` : '—';
