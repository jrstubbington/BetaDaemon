// Pure helpers for Web Push alert preferences (GET/PUT /api/push/preferences).
import { DEFAULT_PUSH_PREFERENCES } from '../api';
import type { PushPreferences } from '../types';

/**
 * Merge a possibly-partial server response over the defaults so staggered
 * deploys (older core without every field) never blank a toggle: unknown/null
 * is not "off".
 */
export function mergePushPreferences(
  served: Partial<PushPreferences> | null | undefined,
): PushPreferences {
  return { ...DEFAULT_PUSH_PREFERENCES, ...(served ?? {}) };
}
