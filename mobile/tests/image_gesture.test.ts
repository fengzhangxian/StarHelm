import test from 'node:test';
import assert from 'node:assert/strict';
import {
  clampImagePan,
  computeDoubleTapTransform,
  computePinchTransform,
  getTouchDistance,
  getTouchMidpoint,
  MAX_PINCH_SCALE,
  MIN_PINCH_SCALE,
} from '../src/utils/imageGesture.ts';

test('imageGesture pinch zoom anchors focal point, supports 2-finger pan, and clamps bounds', () => {
  const dist0 = getTouchDistance({ pageX: 100, pageY: 200 }, { pageX: 200, pageY: 200 });
  assert.equal(dist0, 100);
  const mid0 = getTouchMidpoint({ pageX: 100, pageY: 200 }, { pageX: 200, pageY: 200 }, 200, 300);
  assert.deepEqual(mid0, { x: -50, y: -100 });

  // Pinch 2x centered at (+80, 0) from resting 1x -> focal pixel (+80, 0) stays at (+80, 0)
  const res = computePinchTransform(
    { startDist: 100, startScale: 1, startTx: 0, startTy: 0, startMidX: 80, startMidY: 0 },
    200,
    80,
    0,
    400,
    600,
  );
  assert.equal(res.scale, 2);
  assert.equal(res.tx, -80);
  assert.equal(res.ty, 0);

  // Two-finger pan without changing distance moves translation 1:1
  const panned = computePinchTransform(
    { startDist: 100, startScale: 2, startTx: 0, startTy: 0, startMidX: 0, startMidY: 0 },
    100,
    35,
    -20,
    400,
    600,
  );
  assert.equal(panned.scale, 2);
  assert.equal(panned.tx, 35);
  assert.equal(panned.ty, -20);

  // Extreme pinch respects [MIN_PINCH_SCALE, MAX_PINCH_SCALE]
  const zoomedMax = computePinchTransform(
    { startDist: 50, startScale: 2, startTx: 0, startTy: 0, startMidX: 0, startMidY: 0 },
    500,
    0,
    0,
    400,
    600,
  );
  assert.equal(zoomedMax.scale, MAX_PINCH_SCALE);

  const zoomedMin = computePinchTransform(
    { startDist: 200, startScale: 1, startTx: 0, startTy: 0, startMidX: 0, startMidY: 0 },
    40,
    0,
    0,
    400,
    600,
  );
  assert.equal(zoomedMin.scale, MIN_PINCH_SCALE);

  // Clamp keeps translation inside stage bounds
  const clamped = clampImagePan(999, -999, 2, 400, 600, 0);
  assert.deepEqual(clamped, { tx: 200, ty: -300 });

  // Rotated 90° / -90° / 270° swaps effective stage width & height bounds
  assert.deepEqual(clampImagePan(999, -999, 2, 400, 600, 0, 90), { tx: 300, ty: -200 });
  assert.deepEqual(clampImagePan(999, -999, 2, 400, 600, 0, -90), { tx: 300, ty: -200 });
  assert.deepEqual(clampImagePan(999, -999, 2, 400, 600, 0, 180), { tx: 200, ty: -300 });
});

test('imageGesture double-tap zooms into tapped point and resets when already zoomed', () => {
  const zIn = computeDoubleTapTransform(1, 60, -40, 400, 600, 2.5);
  assert.equal(zIn.scale, 2.5);
  assert.equal(zIn.tx, -90);
  assert.equal(zIn.ty, 60);

  const zOut = computeDoubleTapTransform(2.5, 60, -40, 400, 600, 2.5);
  assert.deepEqual(zOut, { scale: 1, tx: 0, ty: 0 });
});
