export interface TouchPoint {
  pageX: number;
  pageY: number;
}

export interface PinchAnchor {
  startDist: number;
  startScale: number;
  startTx: number;
  startTy: number;
  startMidX: number;
  startMidY: number;
}

export interface TransformState {
  scale: number;
  tx: number;
  ty: number;
}

export const MIN_PINCH_SCALE = 0.75;
export const MAX_PINCH_SCALE = 6;
export const DOUBLE_TAP_SCALE = 2.5;

export function getTouchDistance(a: TouchPoint, b: TouchPoint): number {
  return Math.hypot(a.pageX - b.pageX, a.pageY - b.pageY);
}

export function getTouchMidpoint(
  a: TouchPoint,
  b: TouchPoint,
  centerX: number,
  centerY: number,
): { x: number; y: number } {
  return {
    x: (a.pageX + b.pageX) / 2 - centerX,
    y: (a.pageY + b.pageY) / 2 - centerY,
  };
}

/**
 * Clamp translation so the zoomed image stays reachable while allowing gentle edge breathing room.
 */
export function clampImagePan(
  tx: number,
  ty: number,
  scale: number,
  stageW: number,
  stageH: number,
  overscroll = 48,
  rotationDeg = 0,
): { tx: number; ty: number } {
  const effectiveScale = Math.max(1, scale);
  const swapped = Math.abs(Math.round(rotationDeg)) % 180 === 90;
  const effW = swapped ? stageH : stageW;
  const effH = swapped ? stageW : stageH;
  const maxX = (effW * (effectiveScale - 1)) / 2 + (effectiveScale > 1.01 ? overscroll : 0);
  const maxY = (effH * (effectiveScale - 1)) / 2 + (effectiveScale > 1.01 ? overscroll : 0);
  return {
    tx: Math.max(-maxX, Math.min(maxX, tx)),
    ty: Math.max(-maxY, Math.min(maxY, ty)),
  };
}

/**
 * Compute next scale & translation during a two-finger pinch gesture so the pixel under
 * the two fingers stays anchored while also supporting simultaneous two-finger panning.
 */
export function computePinchTransform(
  anchor: PinchAnchor,
  currentDist: number,
  currentMidX: number,
  currentMidY: number,
  stageW: number,
  stageH: number,
  rotationDeg = 0,
): TransformState {
  if (anchor.startDist <= 1 || currentDist <= 0) {
    return { scale: anchor.startScale, tx: anchor.startTx, ty: anchor.startTy };
  }
  const rawScale = anchor.startScale * (currentDist / anchor.startDist);
  const nextScale = Math.max(MIN_PINCH_SCALE, Math.min(MAX_PINCH_SCALE, rawScale));
  const ratio = nextScale / anchor.startScale;
  const rawTx = currentMidX - (anchor.startMidX - anchor.startTx) * ratio;
  const rawTy = currentMidY - (anchor.startMidY - anchor.startTy) * ratio;
  const clamped = clampImagePan(rawTx, rawTy, nextScale, stageW, stageH, 80, rotationDeg);
  return { scale: nextScale, tx: clamped.tx, ty: clamped.ty };
}

/**
 * Compute target transform for double-tap zoom centered at the tapped point.
 */
export function computeDoubleTapTransform(
  currentScale: number,
  tapOffsetX: number,
  tapOffsetY: number,
  stageW: number,
  stageH: number,
  zoomScale = DOUBLE_TAP_SCALE,
  rotationDeg = 0,
): TransformState {
  if (currentScale > 1.3) {
    return { scale: 1, tx: 0, ty: 0 };
  }
  const rawTx = -tapOffsetX * (zoomScale - 1);
  const rawTy = -tapOffsetY * (zoomScale - 1);
  const clamped = clampImagePan(rawTx, rawTy, zoomScale, stageW, stageH, 0, rotationDeg);
  return { scale: zoomScale, tx: clamped.tx, ty: clamped.ty };
}
