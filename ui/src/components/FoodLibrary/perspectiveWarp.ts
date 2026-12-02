export interface Point2D {
  x: number;
  y: number;
}

// Ordered: Top-Left, Top-Right, Bottom-Right, Bottom-Left (in natural image pixels).
export type QuadCorners = [Point2D, Point2D, Point2D, Point2D];

export interface WarpedImageResult {
  blob: Blob;
  dataUrl: string;
  width: number;
  height: number;
}

/**
 * Solves an 8x8 linear system A * x = b via Gaussian elimination with partial pivoting.
 */
function solveLinear8x8(A: number[][], b: number[]): number[] | null {
  const n = 8;
  const M = A.map((row, idx) => [...row, b[idx]]);

  for (let col = 0; col < n; col++) {
    let pivotRow = col;
    let maxVal = Math.abs(M[col][col]);
    for (let r = col + 1; r < n; r++) {
      const v = Math.abs(M[r][col]);
      if (v > maxVal) {
        maxVal = v;
        pivotRow = r;
      }
    }
    if (maxVal < 1e-9) {
      return null;
    }
    if (pivotRow !== col) {
      const tmp = M[col];
      M[col] = M[pivotRow];
      M[pivotRow] = tmp;
    }

    const pivot = M[col][col];
    for (let c = col; c <= n; c++) {
      M[col][c] /= pivot;
    }
    for (let r = 0; r < n; r++) {
      if (r === col) continue;
      const factor = M[r][col];
      if (factor === 0) continue;
      for (let c = col; c <= n; c++) {
        M[r][c] -= factor * M[col][c];
      }
    }
  }

  return M.map((row) => row[n]);
}

/**
 * Computes the 3x3 projective homography matrix H mapping dstPts -> srcPts
 * (stored row-major as length-9 array with h[8] = 1).
 */
export function solveHomography(dstPts: QuadCorners, srcPts: QuadCorners): number[] | null {
  const A: number[][] = [];
  const b: number[] = [];

  for (let i = 0; i < 4; i++) {
    const dx = dstPts[i].x;
    const dy = dstPts[i].y;
    const sx = srcPts[i].x;
    const sy = srcPts[i].y;

    A.push([dx, dy, 1, 0, 0, 0, -sx * dx, -sx * dy]);
    b.push(sx);

    A.push([0, 0, 0, dx, dy, 1, -sy * dx, -sy * dy]);
    b.push(sy);
  }

  const h = solveLinear8x8(A, b);
  if (!h) return null;
  return [...h, 1];
}

function dist(a: Point2D, b: Point2D): number {
  return Math.hypot(b.x - a.x, b.y - a.y);
}

function canvasToJPEG(canvas: HTMLCanvasElement, quality = 0.9): Promise<WarpedImageResult> {
  return new Promise((resolve, reject) => {
    const width = canvas.width;
    const height = canvas.height;
    const dataUrl = canvas.toDataURL('image/jpeg', quality);
    canvas.toBlob(
      (blob) => {
        canvas.width = 0;
        canvas.height = 0;
        if (!blob) {
          reject(new Error('Failed to encode JPEG image'));
          return;
        }
        resolve({
          blob,
          dataUrl,
          width,
          height,
        });
      },
      'image/jpeg',
      quality
    );
  });
}

/**
 * Performs a pure-TypeScript 4-point projective warp on an HTMLCanvasElement,
 * outputting a straightened full-color JPEG (no grayscale or thresholding).
 */
export async function warpPerspectiveToJPEG(
  img: HTMLImageElement,
  corners: QuadCorners,
  maxDim = 1280
): Promise<WarpedImageResult> {
  const srcW = img.naturalWidth || img.width;
  const srcH = img.naturalHeight || img.height;
  if (srcW <= 0 || srcH <= 0) {
    throw new Error('Image has invalid dimensions');
  }

  const [tl, tr, br, bl] = corners;
  const rawOutW = Math.max(dist(tl, tr), dist(bl, br), 32);
  const rawOutH = Math.max(dist(tl, bl), dist(tr, br), 32);

  let outW = Math.round(rawOutW);
  let outH = Math.round(rawOutH);
  if (outW > maxDim || outH > maxDim) {
    const scale = maxDim / Math.max(outW, outH);
    outW = Math.max(1, Math.round(outW * scale));
    outH = Math.max(1, Math.round(outH * scale));
  }

  const srcCanvas = document.createElement('canvas');
  srcCanvas.width = srcW;
  srcCanvas.height = srcH;
  const srcCtx = srcCanvas.getContext('2d');
  if (!srcCtx) throw new Error('Unable to create source 2D canvas context');
  srcCtx.drawImage(img, 0, 0, srcW, srcH);
  const srcData = srcCtx.getImageData(0, 0, srcW, srcH).data;
  srcCanvas.width = 0;
  srcCanvas.height = 0;

  const dstQuad: QuadCorners = [
    { x: 0, y: 0 },
    { x: outW - 1, y: 0 },
    { x: outW - 1, y: outH - 1 },
    { x: 0, y: outH - 1 },
  ];
  const H = solveHomography(dstQuad, corners);
  if (!H) {
    throw new Error('Selected corners are degenerate; please adjust the 4 handles.');
  }

  const dstCanvas = document.createElement('canvas');
  dstCanvas.width = outW;
  dstCanvas.height = outH;
  const dstCtx = dstCanvas.getContext('2d');
  if (!dstCtx) throw new Error('Unable to create destination 2D canvas context');
  const dstImgData = dstCtx.createImageData(outW, outH);
  const dstData = dstImgData.data;

  const [h0, h1, h2, h3, h4, h5, h6, h7, h8] = H;
  const maxSrcX = srcW - 1;
  const maxSrcY = srcH - 1;

  for (let y = 0; y < outH; y++) {
    const rowBase = y * outW * 4;
    const h1y = h1 * y + h2;
    const h4y = h4 * y + h5;
    const h7y = h7 * y + h8;

    for (let x = 0; x < outW; x++) {
      const w = h6 * x + h7y;
      if (Math.abs(w) < 1e-8) continue;

      const sx = (h0 * x + h1y) / w;
      const sy = (h3 * x + h4y) / w;
      const idx = rowBase + x * 4;

      if (sx < 0 || sy < 0 || sx > maxSrcX || sy > maxSrcY) {
        dstData[idx] = 255;
        dstData[idx + 1] = 255;
        dstData[idx + 2] = 255;
        dstData[idx + 3] = 255;
        continue;
      }

      const x0 = Math.floor(sx);
      const y0 = Math.floor(sy);
      const x1 = x0 < maxSrcX ? x0 + 1 : maxSrcX;
      const y1 = y0 < maxSrcY ? y0 + 1 : maxSrcY;
      const wx = sx - x0;
      const wy = sy - y0;

      const i00 = (y0 * srcW + x0) * 4;
      const i10 = (y0 * srcW + x1) * 4;
      const i01 = (y1 * srcW + x0) * 4;
      const i11 = (y1 * srcW + x1) * 4;

      const w00 = (1 - wx) * (1 - wy);
      const w10 = wx * (1 - wy);
      const w01 = (1 - wx) * wy;
      const w11 = wx * wy;

      dstData[idx] = Math.round(srcData[i00] * w00 + srcData[i10] * w10 + srcData[i01] * w01 + srcData[i11] * w11);
      dstData[idx + 1] = Math.round(srcData[i00 + 1] * w00 + srcData[i10 + 1] * w10 + srcData[i01 + 1] * w01 + srcData[i11 + 1] * w11);
      dstData[idx + 2] = Math.round(srcData[i00 + 2] * w00 + srcData[i10 + 2] * w10 + srcData[i01 + 2] * w01 + srcData[i11 + 2] * w11);
      dstData[idx + 3] = 255;
    }
  }

  dstCtx.putImageData(dstImgData, 0, 0);
  return canvasToJPEG(dstCanvas, 0.9);
}

/**
 * Exports the full uncropped image proportionally downscaled to maxDim in full color.
 */
export async function exportFullColorImageToJPEG(
  img: HTMLImageElement,
  maxDim = 1280
): Promise<WarpedImageResult> {
  const srcW = img.naturalWidth || img.width;
  const srcH = img.naturalHeight || img.height;
  if (srcW <= 0 || srcH <= 0) {
    throw new Error('Image has invalid dimensions');
  }

  let outW = srcW;
  let outH = srcH;
  if (outW > maxDim || outH > maxDim) {
    const scale = maxDim / Math.max(outW, outH);
    outW = Math.max(1, Math.round(outW * scale));
    outH = Math.max(1, Math.round(outH * scale));
  }

  const canvas = document.createElement('canvas');
  canvas.width = outW;
  canvas.height = outH;
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('Unable to create 2D canvas context');
  ctx.drawImage(img, 0, 0, outW, outH);
  return canvasToJPEG(canvas, 0.9);
}
