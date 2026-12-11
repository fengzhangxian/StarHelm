// Cross-language Go <-> TypeScript E2E driver invoked by `internal/connect/cross_e2e_test.go`.
// Uses the REAL Expo Mobile E2EE + Transport code (`src/crypto/e2ee.ts` + `src/transport/client.ts`)
// against a live Go Relay + live Go Desktop Remote Bridge.
import assert from 'node:assert/strict';
import {
  confirmCode6,
  decodeB64Url,
  encodeB64Url,
  generateEd25519Keypair,
  parseQRPairingURI,
} from '../src/crypto/e2ee.ts';
import { ConnectClient, pairWithDesktopQR } from '../src/transport/client.ts';

async function main() {
  const pairUri = process.env.STARHELM_E2E_PAIR_URI || '';
  const relayUrl = process.env.STARHELM_E2E_RELAY_URL || '';
  const triggerEventUrl = process.env.STARHELM_E2E_TRIGGER_URL || '';
  assert.ok(pairUri, 'missing STARHELM_E2E_PAIR_URI');

  const qr = parseQRPairingURI(pairUri);
  // Strip LAN routes to force real 5G-style Relay pairing + Relay E2EE RPC + Relay E2EE WebSocket!
  qr.routes = qr.routes.filter(r => r.kind === 'relay');
  assert.ok(qr.routes.length > 0, 'expected relay route in QR');

  const dev = generateEd25519Keypair();
  const devPubB64 = encodeB64Url(dev.pub);

  // 1) Pair OVER REAL GO RELAY using TypeScript pairWithDesktopQR
  const paired = await pairWithDesktopQR({
    qr,
    devicePub: dev.pub,
    devicePriv: dev.priv,
    devicePubB64: devPubB64,
    deviceName: 'Expo-TS-E2E-Phone',
    platform: 'ios',
  });
  assert.equal(paired.host.hostId, qr.hostId);
  assert.equal(
    paired.confirmCode6,
    confirmCode6(decodeB64Url(qr.hostPubKey), dev.pub, qr.pairCode),
  );

  // 2) Connect OVER REAL GO RELAY with TypeScript ConnectClient
  let receivedScreen = '';
  let revokedTriggered = false;
  const client = new ConnectClient({
    host: { ...paired.host, relayUrl, lastRoutes: qr.routes },
    devicePub: dev.pub,
    devicePriv: dev.priv,
    devicePubB64: devPubB64,
    onEvent: ev => {
      if (ev.event === 'task:screen') {
        const p = ev.payload as { screen?: string };
        receivedScreen = p?.screen || '';
      }
    },
    onRevoked: () => {
      revokedTriggered = true;
    },
  });

  const sess = await client.connect();
  assert.equal(sess.routeKind, 'relay');

  // 3) Call allowlisted mobile RPCs over E2EE + yamux tunnel
  const bs = await client.call<{ hostId: string; codeReviewEnabled: boolean; stations: unknown[] }>(
    'mobile.bootstrap',
    {},
  );
  assert.equal(bs.hostId, qr.hostId);
  assert.equal(bs.codeReviewEnabled, true);
  assert.ok(bs.stations.length >= 1);

  const taskList = await client.call<{ tasks: Array<{ id: string; title: string }> }>(
    'mobile.listTasks',
    {},
  );
  assert.ok(taskList.tasks.length >= 1);

  const created = await client.call<{ id: string }>('mobile.createTask', { title: '手机新建任务' }, { idempotent: true });
  assert.ok(created.id);

  const crList = await client.call<{ items: unknown[] }>('mobile.listCodeReviews', {});
  assert.ok(Array.isArray(crList.items));

  // 4) Forbidden desktop RPC MUST be rejected!
  let forbiddenCaught = false;
  try {
    await client.call('saveSettings', { themeId: 'hacked' });
  } catch (e) {
    forbiddenCaught = String(e).includes('未向移动端开放') || String(e).includes('forbidden');
  }
  assert.equal(forbiddenCaught, true, 'expected saveSettings to be rejected by allowlist');

  // 5) Ask Go harness to broadcast terminal screen events & verify real E2EE WebSocket delivery
  await fetch(`${triggerEventUrl}/emit`);
  for (let i = 0; i < 40 && !receivedScreen; i++) {
    await new Promise(r => setTimeout(r, 50));
  }
  assert.equal(receivedScreen, 'coalesced-final-frame');

  // 6) Ask Go harness to revoke this phone -> verify instant WS revoked callback!
  await fetch(`${triggerEventUrl}/revoke?deviceId=${encodeURIComponent(paired.host.deviceId)}`);
  for (let i = 0; i < 40 && !revokedTriggered; i++) {
    await new Promise(r => setTimeout(r, 50));
  }
  assert.equal(revokedTriggered, true, 'expected instant revoked notification on mobile');

  client.stop();
  console.log(
    'CROSS_E2E_PASS',
    JSON.stringify({
      hostId: bs.hostId,
      routeKind: sess.routeKind,
      tasksCount: taskList.tasks.length,
      createdTaskId: created.id,
      receivedScreen,
      forbiddenCaught,
      revokedTriggered,
    }),
  );
}

main().catch(err => {
  console.error('CROSS_E2E_FAIL:', err);
  process.exit(1);
});
