import React, { useEffect, useRef, useState } from 'react';
import { RotateCcw, Check, Maximize2, X } from 'lucide-react';
import {
  exportFullColorImageToJPEG,
  warpPerspectiveToJPEG,
  type Point2D,
  type QuadCorners,
  type WarpedImageResult,
} from './perspectiveWarp';
import { errorMessage } from '../../api';

interface PerspectiveCropperProps {
  imageUrl: string;
  title: string;
  onCancel: () => void;
  onConfirm: (result: WarpedImageResult) => void;
}

const CORNER_LABELS = ['TL', 'TR', 'BR', 'BL'];

function makeDefaultCorners(w: number, h: number): QuadCorners {
  const mx = w * 0.08;
  const my = h * 0.08;
  return [
    { x: mx, y: my },
    { x: w - mx, y: my },
    { x: w - mx, y: h - my },
    { x: mx, y: h - my },
  ];
}

const PerspectiveCropper: React.FC<PerspectiveCropperProps> = ({
  imageUrl,
  title,
  onCancel,
  onConfirm,
}) => {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const imgRef = useRef<HTMLImageElement | null>(null);
  const [imgSize, setImgSize] = useState<{ w: number; h: number } | null>(null);
  const [corners, setCorners] = useState<QuadCorners | null>(null);
  const [activeCorner, setActiveCorner] = useState<number | null>(null);
  const [processing, setProcessing] = useState(false);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    const img = new Image();
    img.onload = () => {
      if (cancelled) return;
      imgRef.current = img;
      const w = img.naturalWidth || img.width;
      const h = img.naturalHeight || img.height;
      setImgSize({ w, h });
      setCorners(makeDefaultCorners(w, h));
      setErrorMsg(null);
    };
    img.onerror = () => {
      if (!cancelled) {
        setErrorMsg('Unable to decode selected image file.');
      }
    };
    img.src = imageUrl;
    return () => {
      cancelled = true;
      img.onload = null;
      img.onerror = null;
      imgRef.current = null;
    };
  }, [imageUrl]);

  useEffect(() => {
    const canvas = canvasRef.current;
    const img = imgRef.current;
    if (!canvas || !img || !imgSize || !corners) return;

    const maxDisplayW = 720;
    const maxDisplayH = 440;
    const scale = Math.min(maxDisplayW / imgSize.w, maxDisplayH / imgSize.h, 1);
    const dispW = Math.max(120, Math.round(imgSize.w * scale));
    const dispH = Math.max(120, Math.round(imgSize.h * scale));

    if (canvas.width !== dispW || canvas.height !== dispH) {
      canvas.width = dispW;
      canvas.height = dispH;
    }

    const ctx = canvas.getContext('2d');
    if (!ctx) return;

    ctx.clearRect(0, 0, dispW, dispH);
    ctx.drawImage(img, 0, 0, dispW, dispH);

    const pts = corners.map((c) => ({ x: c.x * scale, y: c.y * scale }));

    // Darken region outside the selected quad using even-odd fill rule.
    ctx.save();
    ctx.fillStyle = 'rgba(7, 11, 18, 0.56)';
    ctx.beginPath();
    ctx.rect(0, 0, dispW, dispH);
    ctx.moveTo(pts[0].x, pts[0].y);
    ctx.lineTo(pts[1].x, pts[1].y);
    ctx.lineTo(pts[2].x, pts[2].y);
    ctx.lineTo(pts[3].x, pts[3].y);
    ctx.closePath();
    ctx.fill('evenodd');
    ctx.restore();

    // Quad outline.
    ctx.save();
    ctx.strokeStyle = '#14b8a6';
    ctx.lineWidth = 2.2;
    ctx.beginPath();
    ctx.moveTo(pts[0].x, pts[0].y);
    ctx.lineTo(pts[1].x, pts[1].y);
    ctx.lineTo(pts[2].x, pts[2].y);
    ctx.lineTo(pts[3].x, pts[3].y);
    ctx.closePath();
    ctx.stroke();
    ctx.restore();

    // Draggable handles.
    pts.forEach((pt, idx) => {
      ctx.save();
      ctx.beginPath();
      ctx.arc(pt.x, pt.y, activeCorner === idx ? 12 : 10, 0, Math.PI * 2);
      ctx.fillStyle = activeCorner === idx ? '#2dd4bf' : '#0f766e';
      ctx.fill();
      ctx.lineWidth = 2;
      ctx.strokeStyle = '#f8fafc';
      ctx.stroke();

      ctx.fillStyle = '#ffffff';
      ctx.font = '700 9px Inter, sans-serif';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(CORNER_LABELS[idx], pt.x, pt.y + 0.5);
      ctx.restore();
    });
  }, [imgSize, corners, activeCorner]);

  const toNaturalCoords = (clientX: number, clientY: number): Point2D | null => {
    const canvas = canvasRef.current;
    if (!canvas || !imgSize) return null;
    const rect = canvas.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return null;
    const x = ((clientX - rect.left) / rect.width) * imgSize.w;
    const y = ((clientY - rect.top) / rect.height) * imgSize.h;
    return {
      x: Math.max(0, Math.min(imgSize.w, x)),
      y: Math.max(0, Math.min(imgSize.h, y)),
    };
  };

  const handlePointerDown = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (!corners || !imgSize || !canvasRef.current) return;
    const pt = toNaturalCoords(e.clientX, e.clientY);
    if (!pt) return;

    const rect = canvasRef.current.getBoundingClientRect();
    const hitRadius = (28 / Math.max(rect.width, 1)) * imgSize.w;

    let nearestIdx = -1;
    let nearestDist = Infinity;
    corners.forEach((c, idx) => {
      const d = Math.hypot(c.x - pt.x, c.y - pt.y);
      if (d < nearestDist) {
        nearestDist = d;
        nearestIdx = idx;
      }
    });

    if (nearestIdx >= 0 && nearestDist <= hitRadius) {
      setActiveCorner(nearestIdx);
      e.currentTarget.setPointerCapture(e.pointerId);
    }
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (activeCorner === null || !corners) return;
    const pt = toNaturalCoords(e.clientX, e.clientY);
    if (!pt) return;

    const updated: QuadCorners = [...corners] as QuadCorners;
    updated[activeCorner] = pt;
    setCorners(updated);
  };

  const handlePointerUp = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (activeCorner !== null) {
      try {
        e.currentTarget.releasePointerCapture(e.pointerId);
      } catch {
        // ignore if already released
      }
      setActiveCorner(null);
    }
  };

  const handleApplyCrop = async () => {
    if (!imgRef.current || !corners) return;
    setProcessing(true);
    setErrorMsg(null);
    try {
      const res = await warpPerspectiveToJPEG(imgRef.current, corners, 1280);
      onConfirm(res);
    } catch (err: unknown) {
      setErrorMsg(errorMessage(err, 'Perspective warp failed.'));
    } finally {
      setProcessing(false);
    }
  };

  const handleUseFullImage = async () => {
    if (!imgRef.current) return;
    setProcessing(true);
    setErrorMsg(null);
    try {
      const res = await exportFullColorImageToJPEG(imgRef.current, 1280);
      onConfirm(res);
    } catch (err: unknown) {
      setErrorMsg(errorMessage(err, 'Failed to prepare full image.'));
    } finally {
      setProcessing(false);
    }
  };

  return (
    <div className="cropper-overlay" role="dialog" aria-modal="true" aria-label={title}>
      <div className="cropper-card">
        <div className="modal-header" style={{ marginBottom: '0.6rem' }}>
          <div>
            <h3 style={{ margin: 0, fontFamily: 'var(--font-title)', fontSize: '1.05rem' }}>{title}</h3>
            <p style={{ margin: '0.15rem 0 0', fontSize: '0.78rem', color: 'var(--text-muted)' }}>
              Drag the 4 corners around the label to straighten it in full color, or bypass with Use Full Image.
            </p>
          </div>
          <button type="button" className="modal-close" onClick={onCancel} aria-label="Cancel crop">
            <X size={18} />
          </button>
        </div>

        {errorMsg && <div className="foodlib-alert-error">{errorMsg}</div>}

        <div className="cropper-canvas-wrap">
          <canvas
            ref={canvasRef}
            className="cropper-canvas"
            onPointerDown={handlePointerDown}
            onPointerMove={handlePointerMove}
            onPointerUp={handlePointerUp}
            onPointerCancel={handlePointerUp}
          />
        </div>

        <div className="cropper-actions">
          <button
            type="button"
            className="btn-ghost"
            disabled={!imgSize || processing}
            onClick={() => imgSize && setCorners(makeDefaultCorners(imgSize.w, imgSize.h))}
          >
            <RotateCcw size={14} /> Reset Corners
          </button>

          <div style={{ display: 'flex', gap: '0.55rem', flexWrap: 'wrap' }}>
            <button
              type="button"
              className="btn-secondary"
              disabled={!imgSize || processing}
              onClick={handleUseFullImage}
            >
              <Maximize2 size={14} /> Use Full Image
            </button>
            <button
              type="button"
              className="primary"
              disabled={!imgSize || !corners || processing}
              onClick={handleApplyCrop}
            >
              <Check size={14} /> {processing ? 'Straightening…' : 'Apply Crop'}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
};

export default PerspectiveCropper;
