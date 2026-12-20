import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { ed25519 } from '@noble/curves/ed25519';
import {
  decodeB64Url,
  deriveHostId,
  deriveSessionKeys,
  encodeB64Url,
  encryptAesGcm,
  generateEd25519Keypair,
  generateX25519Keypair,
  handshakeTranscriptHash,
  parseQRPairingURI,
  randomBytes,
  utf8ToBytes,
  verifyEd25519,
  x25519SharedSecret,
} from '../src/crypto/e2ee.ts';
import {
  ConnectClient,
  fetchWithTimeout as clientFetchWithTimeout,
  pairWithDesktopQR,
} from '../src/transport/client.ts';
import {
  fetchWithTimeout as mailboxFetchWithTimeout,
  OfflineMailboxClient,
} from '../src/transport/mailboxSync.ts';
import type { PairedHostRecord, QRPairingPayload } from '../src/types.ts';

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function makeValidQRPayload() {
  const host = generateEd25519Keypair();
  const hostPairX = generateX25519Keypair();
  const hostId = deriveHostId(host.pub);
  const payload: QRPairingPayload = {
    v: 1,
    hostId,
    hostName: 'Wave26-Desktop',
    hostPubKey: encodeB64Url(host.pub),
    pairX25519Pub: encodeB64Url(hostPairX.pub),
    pairCode: 'pair-secret-wave26',
    requireCode6: true,
    relayUrl: 'https://relay.example.test',
    routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.50:19876', priority: 1 }],
    expiresAtMs: Date.now() + 180_000,
  };
  return { host, hostPairX, hostId, payload };
}

function encodeQR(obj: Record<string, unknown>): string {
  return encodeB64Url(utf8ToBytes(JSON.stringify(obj)));
}

describe('Wave-26 P1 #2: QR pairing parser, self-certifying hostId binding & scanner lifecycle', () => {
  it('extracts d= safely when hostId= precedes d= in query string without false-matching hostId', () => {
    const { hostId, payload } = makeValidQRPayload();
    const dParam = encodeQR(payload as unknown as Record<string, unknown>);

    // Previously `s.indexOf('d=')` matched the trailing `d=` inside `hostId=abc`!
    const uriWithHostIdFirst = `starhelm://pair?hostId=abc&d=${dParam}#ignored-fragment`;
    const parsed1 = parseQRPairingURI(uriWithHostIdFirst);
    assert.equal(parsed1.hostId, hostId);
    assert.equal(parsed1.pairCode, payload.pairCode);
    assert.equal(parsed1.hostPubKey, payload.hostPubKey);

    // Also works when `d=` is the very first query parameter followed by extra params
    const uriWithDFirst = `starhelm://pair?d=${dParam}&v=1&extra=ok`;
    const parsed2 = parseQRPairingURI(uriWithDFirst);
    assert.equal(parsed2.hostId, hostId);

    // Rejects URIs that only contain `hostId=...` and no real `d=` query parameter
    assert.throws(() => parseQRPairingURI('starhelm://pair?hostId=abc'), /无效/);
    // Rejects `d=` hidden inside the URL fragment after `#`
    assert.throws(() => parseQRPairingURI(`starhelm://pair?hostId=abc#&d=${dParam}`), /无效/);
  });

  it('rejects missing/non-string required fields, non-32-byte keys, and mismatched hostId', () => {
    const { host, payload } = makeValidQRPayload();

    // Missing / whitespace / non-string required fields
    for (const field of ['hostId', 'hostPubKey', 'pairX25519Pub', 'pairCode'] as const) {
      const badEmpty = { ...payload, [field]: '   ' };
      assert.throws(
        () => parseQRPairingURI(`starhelm://pair?v=1&d=${encodeQR(badEmpty)}`),
        /缺少关键字段/,
      );
      const badType = { ...payload, [field]: 12345 };
      assert.throws(
        () => parseQRPairingURI(`starhelm://pair?v=1&d=${encodeQR(badType)}`),
        /缺少关键字段/,
      );
    }

    // Non-32-byte hostPubKey (16 bytes and 33 bytes)
    const shortPub = randomBytes(16);
    const shortPubQR = {
      ...payload,
      hostId: deriveHostId(shortPub),
      hostPubKey: encodeB64Url(shortPub),
    };
    assert.throws(
      () => parseQRPairingURI(`starhelm://pair?v=1&d=${encodeQR(shortPubQR)}`),
      /长度无效/,
    );

    const longPub = randomBytes(33);
    const longPubQR = {
      ...payload,
      hostId: deriveHostId(longPub),
      hostPubKey: encodeB64Url(longPub),
    };
    assert.throws(
      () => parseQRPairingURI(`starhelm://pair?v=1&d=${encodeQR(longPubQR)}`),
      /长度无效/,
    );

    // Non-32-byte pairX25519Pub
    const badXPubQR = {
      ...payload,
      pairX25519Pub: encodeB64Url(randomBytes(24)),
    };
    assert.throws(
      () => parseQRPairingURI(`starhelm://pair?v=1&d=${encodeQR(badXPubQR)}`),
      /长度无效/,
    );

    // Invalid base64url characters in key
    const corruptB64QR = {
      ...payload,
      hostPubKey: '!!!not-valid-base64!!!',
    };
    assert.throws(
      () => parseQRPairingURI(`starhelm://pair?v=1&d=${encodeQR(corruptB64QR)}`),
      /格式无效/,
    );

    // Self-certifying hostId mismatch (valid 32-byte pubkey, forged hostId)
    const otherHost = generateEd25519Keypair();
    const forgedHostId = deriveHostId(otherHost.pub);
    assert.notEqual(forgedHostId, deriveHostId(host.pub));
    const mismatchedQR = {
      ...payload,
      hostId: forgedHostId,
    };
    assert.throws(
      () => parseQRPairingURI(`starhelm://pair?v=1&d=${encodeQR(mismatchedQR)}`),
      /不匹配/,
    );
  });

  it('pairWithDesktopQR defensively rejects non-32-byte keys and mismatched hostId before network IO', async () => {
    const dev = generateEd25519Keypair();
    const { payload } = makeValidQRPayload();
    let fetchCalls = 0;
    const guardFetch: typeof fetch = async () => {
      fetchCalls++;
      return new Response('{}', { status: 200 });
    };

    const otherHost = generateEd25519Keypair();
    await assert.rejects(
      () =>
        pairWithDesktopQR({
          qr: { ...payload, hostId: deriveHostId(otherHost.pub) },
          devicePub: dev.pub,
          devicePriv: dev.priv,
          devicePubB64: encodeB64Url(dev.pub),
          deviceName: 'TestPhone',
          platform: 'ios',
          fetchImpl: guardFetch,
        }),
      /不匹配/,
    );

    await assert.rejects(
      () =>
        pairWithDesktopQR({
          qr: { ...payload, pairX25519Pub: encodeB64Url(randomBytes(16)) },
          devicePub: dev.pub,
          devicePriv: dev.priv,
          devicePubB64: encodeB64Url(dev.pub),
          deviceName: 'TestPhone',
          platform: 'ios',
          fetchImpl: guardFetch,
        }),
      /长度无效/,
    );

    assert.equal(fetchCalls, 0, 'invalid QR payload must fail before issuing any fetch');
  });

  it('PairScannerScreen keeps confirmCode6 inside try/catch/finally and guards async settlement with pairGenRef', () => {
    const screenPath = path.join(MOBILE_ROOT, 'src', 'screens', 'PairScannerScreen.tsx');
    const src = fs.readFileSync(screenPath, 'utf8');

    // pairGenRef must be declared and incremented on reset, cancel/back, and unmount
    assert.match(src, /const pairGenRef = useRef\(0\);/);
    assert.match(src, /const myGen = \+\+pairGenRef\.current;/);
    assert.match(src, /pairGenRef\.current \+= 1;/);
    assert.match(src, /pairGenRef\.current !== myGen/);
    assert.match(src, /if \(pairGenRef\.current === myGen\)/);

    // confirmCode6(decodeB64Url(qr.hostPubKey), ...) must appear AFTER the `try {` guarding onPair(qr)
    const handlePayloadStart = src.indexOf('const handlePayload = async');
    assert.ok(handlePayloadStart >= 0, 'handlePayload must exist');
    const handlePayloadEnd = src.indexOf('const scanTranslateY =', handlePayloadStart);
    assert.ok(handlePayloadEnd > handlePayloadStart, 'handlePayload body must be bounded');
    const body = src.slice(handlePayloadStart, handlePayloadEnd);

    const setBusyIdx = body.indexOf('setBusy(true);');
    const pairTryIdx = body.indexOf('try {', setBusyIdx);
    const confirmIdx = body.indexOf('confirmCode6(decodeB64Url(qr.hostPubKey)');
    const awaitPairIdx = body.indexOf('await onPair(qr);');
    const catchIdx = body.indexOf('catch (e)', pairTryIdx);
    const finallyIdx = body.indexOf('finally {', catchIdx);

    assert.ok(setBusyIdx >= 0 && pairTryIdx > setBusyIdx, 'try block must follow setBusy(true)');
    assert.ok(
      confirmIdx > pairTryIdx && confirmIdx < awaitPairIdx,
      'confirmCode6 must be inside the try block before await onPair(qr)',
    );
    assert.ok(catchIdx > awaitPairIdx && finallyIdx > catchIdx, 'try/catch/finally structure must be intact');

    // After await onPair(qr), stale generation must return early before success haptics
    const afterAwait = body.slice(awaitPairIdx, catchIdx);
    assert.match(afterAwait, /if \(pairGenRef\.current !== myGen/);

    // resetScanner must bump pairGenRef so cancelling "取消配对" invalidates any in-flight 120s onPair promise
    const resetStart = src.indexOf('const resetScanner = () => {');
    const resetEnd = src.indexOf('};', resetStart);
    const resetBody = src.slice(resetStart, resetEnd);
    assert.match(resetBody, /pairGenRef\.current \+= 1;/);
  });
});

describe('Wave-26 P1 #3: Negotiated request-nonce AAD binding on encrypted HTTP RPC responses', () => {
  function setupRpcHarness(opts: {
    desktopSupportsBindReqNonce: boolean;
    replayFirstResponseOnSecondCall?: boolean;
    tamperResponseSessionId?: string;
  }) {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const devPubB64 = encodeB64Url(devPub);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = deriveHostId(hostPub);

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Wave26-PC',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-wave26',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
    };

    let sawBindReqNonceInRequest = false;
    let handshakeSigValid = false;
    let sessionKeys: { c2sKey: Uint8Array; s2cKey: Uint8Array } | null = null;
    let rpcCallIndex = 0;
    let firstEncryptedResponseBody = '';

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(JSON.stringify({ online: true, routes: host.lastRoutes }), { status: 200 });
      }
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      if (url.endsWith('/api/handshake')) {
        const req = JSON.parse(String(init?.body || '{}')) as {
          hostId: string;
          devicePubKey: string;
          clientXPub: string;
          tsMs: number;
          nonce: string;
          signature: string;
          bindReqNonce?: boolean;
        };
        sawBindReqNonceInRequest = req.bindReqNonce === true;
        // Verify Ed25519 handshake transcript remains backward-compatible (no bindReqNonce in sig msg)
        const expectedMsg = utf8ToBytes(
          `starhelm-hs-req-v1|${req.hostId}|${req.devicePubKey}|${req.clientXPub}|${req.tsMs}|${req.nonce}`,
        );
        handshakeSigValid = verifyEd25519(devPub, expectedMsg, req.signature);
        assert.equal(handshakeSigValid, true, 'handshake Ed25519 signature must stay backward-compatible');

        const hostX = generateX25519Keypair();
        const th = handshakeTranscriptHash(
          hostId,
          hostPub,
          devPub,
          decodeB64Url(req.clientXPub),
          hostX.pub,
          req.tsMs,
          req.nonce,
          opts.desktopSupportsBindReqNonce,
        );
        const shared = x25519SharedSecret(hostX.priv, decodeB64Url(req.clientXPub));
        sessionKeys = deriveSessionKeys(shared, th);
        const hostSignature = encodeB64Url(ed25519.sign(th, hostPriv));
        return new Response(
          JSON.stringify({
            sessionId: 'sess-wave26',
            token: 'tok-wave26',
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature,
            expiresAtMs: Date.now() + 3600_000,
            ...(opts.desktopSupportsBindReqNonce ? { bindReqNonce: true } : {}),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/api/rpc')) {
        rpcCallIndex++;
        const reqEnv = JSON.parse(String(init?.body || '{}')) as {
          sessionId: string;
          tsMs: number;
          nonce: string;
          ciphertext: string;
        };
        if (opts.replayFirstResponseOnSecondCall && rpcCallIndex === 2) {
          return new Response(firstEncryptedResponseBody, {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          });
        }
        assert.ok(sessionKeys, 'session keys must be established');
        const respTs = Date.now();
        const respNonce = randomBytes(12);
        const outSid = opts.tamperResponseSessionId ?? reqEnv.sessionId;
        const aadStr = opts.desktopSupportsBindReqNonce
          ? `${outSid}|${respTs}|${reqEnv.nonce}`
          : `${outSid}|${respTs}`;
        const ct = encryptAesGcm(
          sessionKeys.s2cKey,
          respNonce,
          utf8ToBytes(JSON.stringify({ ok: true, data: { call: rpcCallIndex } })),
          utf8ToBytes(aadStr),
        );
        const bodyStr = JSON.stringify({
          sessionId: outSid,
          tsMs: respTs,
          nonce: encodeB64Url(respNonce),
          ciphertext: encodeB64Url(ct),
        });
        if (rpcCallIndex === 1) {
          firstEncryptedResponseBody = bodyStr;
        }
        return new Response(bodyStr, {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      return new Response('not found', { status: 404 });
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: devPubB64,
      fetchImpl: mockFetch,
    });

    return {
      client,
      getSawBindReqNonce: () => sawBindReqNonceInRequest,
    };
  }

  it('negotiates bindReqNonce: true, decrypts bound response AAD, and rejects replayed response from previous nonce', async () => {
    const { client, getSawBindReqNonce } = setupRpcHarness({
      desktopSupportsBindReqNonce: true,
      replayFirstResponseOnSecondCall: true,
    });
    try {
      const sess = await client.connect();
      assert.equal(getSawBindReqNonce(), true, 'HandshakeRequest must advertise bindReqNonce: true');
      assert.equal(sess.bindReqNonce, true, 'ActiveSession must record bindReqNonce: true');

      // First call succeeds with request-nonce-bound AAD
      const res1 = await client.call<{ call: number }>('mobile.ping', {});
      assert.equal(res1.call, 1);

      // Second call receives the exact encrypted envelope from call #1 -> MUST fail GCM verification!
      await assert.rejects(() => client.call('mobile.ping', {}));
    } finally {
      client.stop();
    }
  });

  it('rejects encrypted RPC response whose envelope sessionId does not match active session', async () => {
    const { client } = setupRpcHarness({
      desktopSupportsBindReqNonce: true,
      tamperResponseSessionId: 'sess-other',
    });
    try {
      await client.connect();
      await assert.rejects(() => client.call('mobile.ping', {}), /会话标识不匹配/);
    } finally {
      client.stop();
    }
  });

  it('remains 100% backward-compatible with legacy desktops returning bindReqNonce: false / omitted', async () => {
    const { client, getSawBindReqNonce } = setupRpcHarness({
      desktopSupportsBindReqNonce: false,
    });
    try {
      const sess = await client.connect();
      assert.equal(getSawBindReqNonce(), true);
      assert.equal(sess.bindReqNonce, false);

      const res = await client.call<{ call: number }>('mobile.ping', {});
      assert.equal(res.call, 1);
    } finally {
      client.stop();
    }
  });
});

describe('Wave-26 P1 #8: Zero unhandledRejection on fetchWithTimeout timeout & non-2xx body cancel', () => {
  async function assertZeroUnhandledRejections(fn: () => Promise<void>) {
    const unhandled: unknown[] = [];
    const onUnhandled = (reason: unknown) => {
      unhandled.push(reason);
    };
    process.on('unhandledRejection', onUnhandled);
    try {
      await fn();
      // Give timers and microtasks time to flush any late abort rejections
      await new Promise(r => setTimeout(r, 80));
      assert.equal(
        unhandled.length,
        0,
        `expected 0 unhandledRejection events, got ${unhandled.length}: ${String(unhandled[0])}`,
      );
    } finally {
      process.off('unhandledRejection', onUnhandled);
    }
  }

  it('client.fetchWithTimeout emits zero unhandledRejection when timing out during fetch or body read', async () => {
    await assertZeroUnhandledRejections(async () => {
      // Case 1: fetch rejects asynchronously AFTER abort fires on timeout
      const lateRejectFetch: typeof fetch = (_url, init) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => {
            setTimeout(() => reject(new Error('late fetch abort error')), 10);
          });
        });

      await assert.rejects(
        () => clientFetchWithTimeout(lateRejectFetch, 'https://example.test/api/rpc', { method: 'POST' }, 20),
        /超时/,
      );

      // Case 2: headers arrive immediately, then body consume() rejects late after timeout
      const lateBodyRejectFetch: typeof fetch = async (_url, init) =>
        ({
          ok: true,
          status: 200,
          headers: new Headers(),
          body: { cancel: async () => {} },
          json: () =>
            new Promise((_resolve, reject) => {
              init?.signal?.addEventListener('abort', () => {
                setTimeout(() => reject(new Error('late body abort error')), 10);
              });
            }),
        }) as unknown as Response;

      await assert.rejects(
        () =>
          clientFetchWithTimeout(
            lateBodyRejectFetch,
            'https://example.test/api/rpc',
            { method: 'POST' },
            20,
            res => res.json(),
          ),
        /超时/,
      );
    });
  });

  it('mailboxSync.fetchWithTimeout emits zero unhandledRejection when timing out during fetch or body read', async () => {
    await assertZeroUnhandledRejections(async () => {
      // Case 1: fetch rejects late after abort
      const lateRejectFetch: typeof fetch = (_url, init) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => {
            setTimeout(() => reject(new Error('late mailbox fetch abort')), 10);
          });
        });

      await assert.rejects(
        () => mailboxFetchWithTimeout(lateRejectFetch, 'https://dav.example.test/obj', { method: 'GET' }, 20),
        /timeout/i,
      );

      // Case 2: consume() rejects late after abort
      const lateBodyRejectFetch: typeof fetch = async (_url, init) =>
        ({
          ok: true,
          status: 200,
          headers: new Headers(),
          body: { cancel: async () => {} },
          arrayBuffer: () =>
            new Promise((_resolve, reject) => {
              init?.signal?.addEventListener('abort', () => {
                setTimeout(() => reject(new Error('late mailbox body abort')), 10);
              });
            }),
        }) as unknown as Response;

      await assert.rejects(
        () =>
          mailboxFetchWithTimeout(
            lateBodyRejectFetch,
            'https://dav.example.test/obj',
            { method: 'GET' },
            20,
            res => res.arrayBuffer(),
          ),
        /timeout/i,
      );
    });
  });

  it('OfflineMailboxClient cancels response body on non-2xx MKCOL and PUT errors before throwing', async () => {
    const dev = generateEd25519Keypair();
    const mobileDeviceId = deriveHostId(dev.pub);
    const baseCfg = {
      enabled: true,
      mailboxKind: 'webdav' as const,
      spaceId: 'space-w26',
      baseUrl: 'https://dav.example.test/dav',
      username: 'u',
      password: 'p',
      epoch: 1,
      epochKeyB64: encodeB64Url(randomBytes(32)),
      mobileDeviceId,
    };

    // 1) Non-2xx MKCOL error must cancel body before throwing
    let mkcolCancelCalls = 0;
    const mkcolErrClient = new OfflineMailboxClient({
      config: baseCfg,
      devicePriv: dev.priv,
      devicePub: dev.pub,
      fetchImpl: (async () =>
        ({
          ok: false,
          status: 500,
          headers: new Headers(),
          body: {
            cancel: async () => {
              mkcolCancelCalls++;
            },
          },
        }) as unknown as Response) as typeof fetch,
    });
    await assert.rejects(
      () => mkcolErrClient.putMobileObject(`hosts/${mobileDeviceId}/ops/op_1.enc`, new Uint8Array([1, 2, 3])),
      /MKCOL.*500/,
    );
    assert.equal(mkcolCancelCalls, 1, 'non-2xx MKCOL response body must be cancelled before throwing');

    // 2) Non-2xx PUT error must cancel body before throwing
    let putCancelCalls = 0;
    const putErrClient = new OfflineMailboxClient({
      config: baseCfg,
      devicePriv: dev.priv,
      devicePub: dev.pub,
      fetchImpl: (async (_url, init) => {
        const method = String(init?.method || 'GET').toUpperCase();
        if (method === 'MKCOL') {
          return {
            ok: true,
            status: 201,
            headers: new Headers(),
            body: { cancel: async () => {} },
          } as unknown as Response;
        }
        return {
          ok: false,
          status: 507,
          headers: new Headers(),
          body: {
            cancel: async () => {
              putCancelCalls++;
            },
          },
        } as unknown as Response;
      }) as typeof fetch,
    });
    await assert.rejects(
      () => putErrClient.putMobileObject(`hosts/${mobileDeviceId}/ops/op_2.enc`, new Uint8Array([4, 5, 6])),
      /put mobile op.*507/,
    );
    assert.equal(putCancelCalls, 1, 'non-2xx PUT response body must be cancelled before throwing');
  });
});
