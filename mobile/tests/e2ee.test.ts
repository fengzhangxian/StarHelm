import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  bytesToUtf8,
  computePairProof,
  confirmCode6,
  counterNonce,
  decodeB64Url,
  decryptAesGcm,
  deriveHostId,
  deriveSessionKeys,
  DIR_CLIENT_TO_SERVER,
  encodeB64Url,
  encryptAesGcm,
  encryptPairPayload,
  generateEd25519Keypair,
  generateX25519Keypair,
  handshakeTranscriptHash,
  pairCodeHash,
  parseQRPairingURI,
  signEdgeAuth,
  utf8ToBytes,
  verifyEd25519,
  x25519SharedSecret,
} from '../src/crypto/e2ee.ts';

test('E2EE crypto primitives match protocol invariants', () => {
  const host = generateEd25519Keypair();
  const dev = generateEd25519Keypair();
  const hostId = deriveHostId(host.pub);
  assert.equal(hostId.length, 16);
  assert.equal(deriveHostId(host.pub), hostId);

  const pairCode = 'secret-pair-code-xyz';
  const hash = pairCodeHash(pairCode);
  const proof1 = computePairProof(hash, hostId, encodeB64Url(dev.pub), 1700000000000, 'n1');
  const proof2 = computePairProof(hash, hostId, encodeB64Url(dev.pub), 1700000000000, 'n2');
  assert.notEqual(proof1, proof2);

  const c6 = confirmCode6(host.pub, dev.pub, pairCode);
  assert.match(c6, /^\d{6}$/);

  const sig = signEdgeAuth(dev.priv, hostId, 1700000000000, 'edge-n1');
  assert.equal(
    verifyEd25519(dev.pub, utf8ToBytes(`starhelm-edge-v1|${hostId}|1700000000000|edge-n1`), sig),
    true,
  );

  // X25519 + HKDF directional AES-256-GCM
  const cx = generateX25519Keypair();
  const hx = generateX25519Keypair();
  const s1 = x25519SharedSecret(cx.priv, hx.pub);
  const s2 = x25519SharedSecret(hx.priv, cx.pub);
  assert.deepEqual(s1, s2);

  const th = handshakeTranscriptHash(hostId, host.pub, dev.pub, cx.pub, hx.pub, 1700000000000, 'hs1');
  const { c2sKey, s2cKey } = deriveSessionKeys(s1, th);
  assert.notDeepEqual(c2sKey, s2cKey);

  const plain = utf8ToBytes('hello from StarHelm Mobile');
  const nonce = counterNonce(DIR_CLIENT_TO_SERVER, 42);
  const ct = encryptAesGcm(c2sKey, nonce, plain, utf8ToBytes('aad'));
  const dec = decryptAesGcm(c2sKey, nonce, ct, utf8ToBytes('aad'));
  assert.equal(bytesToUtf8(dec), 'hello from StarHelm Mobile');

  // QR parsing round-trip
  const hostPairX = generateX25519Keypair();
  const encPair = encryptPairPayload(hostPairX.pub, hostId, utf8ToBytes('{"ok":true}'));
  assert.ok(decodeB64Url(encPair.clientXPub).length === 32);

  const qrObj = {
    v: 1,
    hostId,
    hostName: 'Test-PC',
    hostPubKey: encodeB64Url(host.pub),
    pairX25519Pub: encodeB64Url(hostPairX.pub),
    pairCode,
    relayUrl: 'https://connect.starhelm.dev',
    routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:19876', priority: 1 }],
    expiresAtMs: Date.now() + 180000,
  };
  const uri = `starhelm://pair?v=1&d=${encodeB64Url(utf8ToBytes(JSON.stringify(qrObj)))}`;
  const parsed = parseQRPairingURI(uri);
  assert.equal(parsed.hostId, hostId);
  assert.equal(parsed.pairCode, pairCode);
});
