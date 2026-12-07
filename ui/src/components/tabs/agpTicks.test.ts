import { describe, expect, it } from 'vitest';
import { AGP_DESKTOP_TICK_BUCKET_STEP, agpTicksForViewport } from './agpTicks';

/** Builds the backend's 5-minute "HH:MM" bucket labels for one full day. */
const fullDayLabels = (): string[] =>
  Array.from({ length: 288 }, (_, i) => {
    const minute = i * 5;
    const h = Math.floor(minute / 60);
    const m = minute % 60;
    return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;
  });

describe('agpTicksForViewport', () => {
  it('keeps the desktop density of one tick every 2 hours', () => {
    const ticks = agpTicksForViewport(false, fullDayLabels());

    expect(ticks).toHaveLength(12);
    expect(ticks[0]).toBe('00:00');
    expect(ticks[1]).toBe('02:00');
    expect(ticks[ticks.length - 1]).toBe('22:00');
    // Matches the previous interval={23} rendering: every 24th bucket.
    expect(ticks).toEqual(
      fullDayLabels().filter((_, i) => i % AGP_DESKTOP_TICK_BUCKET_STEP === 0)
    );
  });

  it('thins mobile ticks to 6-hour boundaries so labels never collide', () => {
    const ticks = agpTicksForViewport(true, fullDayLabels());

    expect(ticks).toEqual(['00:00', '06:00', '12:00', '18:00']);
  });

  it('keeps a closing 24:00 tick on mobile when the axis includes one', () => {
    const ticks = agpTicksForViewport(true, [...fullDayLabels(), '24:00']);

    expect(ticks).toEqual(['00:00', '06:00', '12:00', '18:00', '24:00']);
  });

  it('returns no ticks when there are no labels', () => {
    expect(agpTicksForViewport(true, [])).toEqual([]);
    expect(agpTicksForViewport(false, [])).toEqual([]);
  });
});
