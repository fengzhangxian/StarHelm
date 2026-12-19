import test from 'node:test';
import assert from 'node:assert/strict';
import { ed25519 } from '@noble/curves/ed25519';
import {
  encodeB64Url,
  generateX25519Keypair,
  handshakeTranscriptHash,
  decodeB64Url,
} from '../src/crypto/e2ee.ts';
import { ConnectClient } from '../src/transport/client.ts';
import type { ConnectionSnapshot, PairedHostRecord } from '../src/types.ts';

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  url: string;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
    setTimeout(() => {
      if (this.readyState === 0) {
        this.readyState = 1;
        this.onopen?.();
      }
    }, 5);
  }

  send(_data: string) {}
  close() {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.onclose?.();
  }
}

test('ConnectClient force reconnect supersedes hung fetch and recovers after host restart', async () => {
  FakeWebSocket.instances = [];
  const devPriv = ed25519.utils.randomPrivateKey();
  const devPub = ed25519.getPublicKey(devPriv);
  const hostPriv = ed25519.utils.randomPrivateKey();
  const hostPub = ed25519.getPublicKey(hostPriv);
  const hostId = 'host-reconnect-test';

  const host: PairedHostRecord = {
    hostId,
    hostName: 'Company-PC',
    hostPubKey: encodeB64Url(hostPub),
    deviceId: 'dev-1',
    relayUrl: 'https://relay.example.test',
    lastRoutes: [{ kind: 'relay', baseUrl: 'https://relay.example.test/h/' + hostId, priority: 3 }],
  };

  let stallFirstAttempt = true;
  let handshakeCount = 0;

  const mockFetch: typeof fetch = async (input, init) => {
    const url = String(input);
    if (stallFirstAttempt) {
      // Simulate Android OkHttp ignoring AbortController on a wedged socket.
      return await new Promise<Response>(() => {});
    }
    if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
      return new Response(
        JSON.stringify({
          online: true,
          routes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    }
    if (url.endsWith('/health')) {
      return new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    }
    if (url.endsWith('/api/handshake')) {
      handshakeCount++;
      const req = JSON.parse(String(init?.body || '{}')) as {
        clientXPub: string;
        tsMs: number;
        nonce: string;
      };
      const hostX = generateX25519Keypair();
      const th = handshakeTranscriptHash(
        hostId,
        hostPub,
        devPub,
        decodeB64Url(req.clientXPub),
        hostX.pub,
        req.tsMs,
        req.nonce,
      );
      const hostSignature = encodeB64Url(ed25519.sign(th, hostPriv));
      return new Response(
        JSON.stringify({
          sessionId: `sess-${handshakeCount}`,
          token: `tok-${handshakeCount}`,
          hostXPub: encodeB64Url(hostX.pub),
          hostSignature,
          expiresAtMs: Date.now() + 3600_000,
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    }
    return new Response('not found', { status: 404 });
  };

  const statuses: ConnectionSnapshot[] = [];
  const client = new ConnectClient({
    host,
    devicePub: devPub,
    devicePriv: devPriv,
    devicePubB64: encodeB64Url(devPub),
    fetchImpl: mockFetch,
    wsCtor: FakeWebSocket as unknown as typeof WebSocket,
    onStatusChange: s => statuses.push(s),
  });

  // Start an attempt that gets wedged (never resolves on its own until timeout)
  const wedged = client.connect().catch(() => null);
  await new Promise(r => setTimeout(r, 25));

  // Host comes back online; user taps "重新探测连接" -> connect({ force: true }) must NOT wait on wedged promise!
  stallFirstAttempt = false;
  const sess1 = await client.connect({ force: true });
  assert.equal(sess1.sessionId, 'sess-1');
  assert.equal(client.getStatus().state, 'connected');

  // Simulate desktop restart closing the active WS -> status flips offline and stale session is cleared
  const ws1 = FakeWebSocket.instances[0];
  assert.ok(ws1, 'expected initial WebSocket');
  ws1.close();
  assert.equal(client.getStatus().state, 'offline');

  // Force reconnect immediately re-handshakes with a fresh session
  const sess2 = await client.connect({ force: true });
  assert.equal(sess2.sessionId, 'sess-2');
  assert.equal(client.getStatus().state, 'connected');

  // Closing an older superseded socket must NOT knock the newer live connection offline
  ws1.onclose?.();
  assert.equal(client.getStatus().state, 'connected');

  client.stop();
  await wedged;
});
