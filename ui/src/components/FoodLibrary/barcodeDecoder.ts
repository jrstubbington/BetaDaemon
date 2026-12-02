interface DetectedBarcode {
  rawValue?: string;
}

interface BarcodeDetectorInstance {
  detect: (source: ImageBitmapSource) => Promise<DetectedBarcode[]>;
}

interface BarcodeDetectorConstructor {
  new (options?: { formats?: string[] }): BarcodeDetectorInstance;
}

export function isNativeBarcodeDetectorSupported(): boolean {
  return typeof window !== 'undefined' && 'BarcodeDetector' in window;
}

// EAN-13 L, G, R binary run-length tables (4 modules per digit, summing to 7).
const L_PATTERNS: string[] = [
  '3211', '2221', '2122', '1411', '1132',
  '1231', '1114', '1312', '1213', '3112',
];
const G_PATTERNS: string[] = [
  '1123', '1222', '2212', '1141', '2311',
  '1321', '4111', '2131', '3121', '2113',
];
const R_PATTERNS: string[] = L_PATTERNS; // Same bar/space widths (inverted polarity).

const FIRST_DIGIT_PARITY: Record<string, number> = {
  LLLLLL: 0,
  LLGLGG: 1,
  LLGGLG: 2,
  LLGGGL: 3,
  LGLLGG: 4,
  LGGLLG: 5,
  LGGGLL: 6,
  LGLGLG: 7,
  LGLGGL: 8,
  LGGLGL: 9,
};

function matchDigit(widths: number[], moduleWidth: number, table: string[]): number {
  const scaled = widths.map((w) => Math.round(w / moduleWidth));
  const sum = scaled.reduce((a, b) => a + b, 0);
  if (sum !== 7) {
    // Try direct normalized matching against patterns to tolerate minor blur.
    const total = widths.reduce((a, b) => a + b, 0);
    if (total <= 0) return -1;
    let bestIdx = -1;
    let bestErr = 1.6;
    for (let d = 0; d < 10; d++) {
      const pat = table[d];
      let err = 0;
      for (let k = 0; k < 4; k++) {
        const norm = (widths[k] / total) * 7;
        err += Math.abs(norm - Number(pat[k]));
      }
      if (err < bestErr) {
        bestErr = err;
        bestIdx = d;
      }
    }
    return bestIdx;
  }
  const key = scaled.join('');
  return table.indexOf(key);
}

function validateEAN13Checksum(digits: number[]): boolean {
  if (digits.length !== 13) return false;
  let sum = 0;
  for (let i = 0; i < 12; i++) {
    sum += digits[i] * (i % 2 === 0 ? 1 : 3);
  }
  const check = (10 - (sum % 10)) % 10;
  return check === digits[12];
}

function decodeScanline(gray: Float32Array): string | null {
  const w = gray.length;
  if (w < 95) return null;

  let minL = 255;
  let maxL = 0;
  for (let i = 0; i < w; i++) {
    if (gray[i] < minL) minL = gray[i];
    if (gray[i] > maxL) maxL = gray[i];
  }
  if (maxL - minL < 35) return null; // Too flat / low contrast.

  const threshold = (minL + maxL) * 0.5;
  const runs: { dark: boolean; len: number }[] = [];
  let curDark = gray[0] < threshold;
  let curLen = 1;
  for (let i = 1; i < w; i++) {
    const isDark = gray[i] < threshold;
    if (isDark === curDark) {
      curLen++;
    } else {
      runs.push({ dark: curDark, len: curLen });
      curDark = isDark;
      curLen = 1;
    }
  }
  runs.push({ dark: curDark, len: curLen });

  // EAN-13 has 59 bars/spaces: 3 (start) + 24 (left) + 5 (center) + 24 (right) + 3 (end) = 59.
  if (runs.length < 59) return null;

  for (let i = 0; i <= runs.length - 59; i++) {
    if (!runs[i].dark) continue;
    // Left guard: 1-1-1 dark-light-dark.
    const g0 = runs[i].len;
    const g1 = runs[i + 1].len;
    const g2 = runs[i + 2].len;
    const mod = (g0 + g1 + g2) / 3;
    if (mod < 1) continue;
    if (
      Math.abs(g0 / mod - 1) > 0.55 ||
      Math.abs(g1 / mod - 1) > 0.55 ||
      Math.abs(g2 / mod - 1) > 0.55
    ) {
      continue;
    }

    // Center guard starts at i + 3 + 24 = i + 27 (5 runs: light-dark-light-dark-light).
    const cIdx = i + 27;
    const rIdx = cIdx + 5;
    const eIdx = rIdx + 24;
    if (eIdx + 2 >= runs.length) continue;

    // Verify center guard ratio roughly 1-1-1-1-1.
    const centerOk = [0, 1, 2, 3, 4].every((k) => {
      const ratio = runs[cIdx + k].len / mod;
      return ratio >= 0.45 && ratio <= 1.65;
    });
    if (!centerOk) continue;

    // Decode left 6 digits (L or G).
    let parityKey = '';
    const leftDigits: number[] = [];
    let ok = true;
    for (let d = 0; d < 6; d++) {
      const base = i + 3 + d * 4;
      const widths = [runs[base].len, runs[base + 1].len, runs[base + 2].len, runs[base + 3].len];
      const lMatch = matchDigit(widths, mod, L_PATTERNS);
      if (lMatch >= 0) {
        leftDigits.push(lMatch);
        parityKey += 'L';
      } else {
        const gMatch = matchDigit(widths, mod, G_PATTERNS);
        if (gMatch >= 0) {
          leftDigits.push(gMatch);
          parityKey += 'G';
        } else {
          ok = false;
          break;
        }
      }
    }
    if (!ok) continue;

    const firstDigit = FIRST_DIGIT_PARITY[parityKey];
    if (firstDigit === undefined) continue;

    // Decode right 6 digits (R).
    const rightDigits: number[] = [];
    for (let d = 0; d < 6; d++) {
      const base = rIdx + d * 4;
      const widths = [runs[base].len, runs[base + 1].len, runs[base + 2].len, runs[base + 3].len];
      const rMatch = matchDigit(widths, mod, R_PATTERNS);
      if (rMatch < 0) {
        ok = false;
        break;
      }
      rightDigits.push(rMatch);
    }
    if (!ok) continue;

    const allDigits = [firstDigit, ...leftDigits, ...rightDigits];
    if (validateEAN13Checksum(allDigits)) {
      return allDigits.join('');
    }
  }
  return null;
}

/**
 * Pure-TS fallback EAN-13 / UPC-A decoder sampling horizontal scanlines from a canvas.
 */
export function decodeEAN13FromCanvas(canvas: HTMLCanvasElement): string | null {
  const ctx = canvas.getContext('2d', { willReadFrequently: true });
  if (!ctx || canvas.width < 100 || canvas.height < 40) return null;

  const w = canvas.width;
  const h = canvas.height;
  const imgData = ctx.getImageData(0, 0, w, h).data;
  const gray = new Float32Array(w);

  const scanFractions = [0.5, 0.45, 0.55, 0.4, 0.6];
  for (const frac of scanFractions) {
    const y = Math.floor(h * frac);
    const rowOff = y * w * 4;
    for (let x = 0; x < w; x++) {
      const p = rowOff + x * 4;
      gray[x] = 0.299 * imgData[p] + 0.587 * imgData[p + 1] + 0.114 * imgData[p + 2];
    }
    const decoded = decodeScanline(gray);
    if (decoded) return decoded;
  }
  return null;
}

/**
 * Starts a live camera barcode scanner loop using native BarcodeDetector when available,
 * falling back to pure-TS EAN-13/UPC-A scanline decoding otherwise.
 */
export function createLiveBarcodeScanner(
  videoEl: HTMLVideoElement,
  onDetected: (code: string) => void
): () => void {
  let stopped = false;
  let timerId: number | null = null;
  let lastCandidate = '';
  let candidateHits = 0;

  let nativeDetector: BarcodeDetectorInstance | null = null;
  if (isNativeBarcodeDetectorSupported()) {
    try {
      const Ctor = (window as unknown as { BarcodeDetector: BarcodeDetectorConstructor }).BarcodeDetector;
      nativeDetector = new Ctor({
        formats: ['ean_13', 'ean_8', 'upc_a', 'upc_e', 'code_128', 'code_39'],
      });
    } catch {
      nativeDetector = null;
    }
  }

  const canvas = document.createElement('canvas');

  const reportCode = (raw: string) => {
    const clean = raw.replace(/[\s-]+/g, '').trim();
    if (!clean) return;
    if (clean === lastCandidate) {
      candidateHits++;
    } else {
      lastCandidate = clean;
      candidateHits = 1;
    }
    if (candidateHits >= (nativeDetector ? 1 : 2)) {
      stopped = true;
      onDetected(clean);
    }
  };

  const isHidden = () => typeof document !== 'undefined' && document.hidden;

  const tick = async () => {
    if (stopped || isHidden()) {
      timerId = null;
      return;
    }
    if (videoEl.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA && videoEl.videoWidth > 0) {
      try {
        if (nativeDetector) {
          const hits = await nativeDetector.detect(videoEl);
          if (!stopped && hits.length > 0 && hits[0].rawValue) {
            reportCode(hits[0].rawValue);
          }
        } else {
          canvas.width = videoEl.videoWidth;
          canvas.height = videoEl.videoHeight;
          const ctx = canvas.getContext('2d', { willReadFrequently: true });
          if (ctx) {
            ctx.drawImage(videoEl, 0, 0, canvas.width, canvas.height);
            const code = decodeEAN13FromCanvas(canvas);
            if (!stopped && code) {
              reportCode(code);
            }
          }
        }
      } catch {
        // Ignore transient decode frame errors.
      }
    }
    if (!stopped && !isHidden()) {
      timerId = window.setTimeout(tick, 110);
    } else {
      timerId = null;
    }
  };

  const handleVisibilityChange = () => {
    if (stopped) return;
    if (isHidden()) {
      if (timerId !== null) {
        window.clearTimeout(timerId);
        timerId = null;
      }
    } else if (timerId === null) {
      timerId = window.setTimeout(tick, 50);
    }
  };

  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', handleVisibilityChange);
  }

  if (!isHidden()) {
    timerId = window.setTimeout(tick, 150);
  }

  return () => {
    stopped = true;
    if (timerId !== null) {
      window.clearTimeout(timerId);
      timerId = null;
    }
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    }
    canvas.width = 0;
    canvas.height = 0;
  };
}
