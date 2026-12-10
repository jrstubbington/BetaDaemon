import { describe, expect, it } from 'vitest';
import { urlBase64ToUint8Array } from './pushSubscription';

describe('urlBase64ToUint8Array', () => {
  it('decodes url-safe base64 without padding', () => {
    // bytes [251, 255, 191] -> "-_-_" url-safe form is "-_-_"; check known vector
    expect(Array.from(urlBase64ToUint8Array('-_-_'))).toEqual([251, 255, 191]);
  });
  it('restores missing padding', () => {
    expect(Array.from(urlBase64ToUint8Array('aGk'))).toEqual([104, 105]);
  });
});
