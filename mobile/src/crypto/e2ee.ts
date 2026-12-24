// Wire-compatible E2EE cryptographic layer matching Go `internal/connectproto/crypto.go` byte-for-byte.
// Uses audited pure-JS @noble primitives (works identically in Hermes/Expo, iOS, Android, Web, and Node).
import { ed25519, x25519 } from '@noble/curves/ed25519';
import { sha256 } from '@noble/hashes/sha256';
import { hkdf } from '@noble/hashes/hkdf';
import { hmac } from '@noble/hashes/hmac';
import { gcm } from '@noble/ciphers/aes';
import type { QRPairingPayload } from '../types.ts';

export const DIR_CLIENT_TO_SERVER = 0x01;
export const DIR_SERVER_TO_CLIENT = 0x02;

const nativeEncoder = typeof TextEncoder !== 'undefined' ? new TextEncoder() : null;
const nativeDecoder = typeof TextDecoder !== 'undefined' ? new TextDecoder() : null;

export function utf8ToBytes(s: string): Uint8Array {
  if (nativeEncoder) return nativeEncoder.encode(s);
  const out: number[] = [];
  for (let i = 0; i < s.length; i++) {
    let cp = s.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff && i + 1 < s.length) {
      const lo = s.charCodeAt(i + 1);
      if (lo >= 0xdc00 && lo <= 0xdfff) {
        cp = 0x10000 + ((cp - 0xd800) << 10) + (lo - 0xdc00);
        i++;
      }
    }
    if (cp < 0x80) {
      out.push(cp);
    } else if (cp < 0x800) {
      out.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f));
    } else if (cp < 0x10000) {
      out.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
    } else {
      out.push(
        0xf0 | (cp >> 18),
        0x80 | ((cp >> 12) & 0x3f),
        0x80 | ((cp >> 6) & 0x3f),
        0x80 | (cp & 0x3f),
      );
    }
  }
  return new Uint8Array(out);
}

export function bytesToUtf8Pure(b: Uint8Array): string {
  const CHUNK = 8190;
  const parts: string[] = [];
  const buf: number[] = [];
  let i = 0;
  const len = b.length;
  while (i < len) {
    const c = b[i++];
    if (c < 0x80) {
      buf.push(c);
    } else if ((c & 0xe0) === 0xc0 && i < len) {
      buf.push(((c & 0x1f) << 6) | (b[i++] & 0x3f));
    } else if ((c & 0xf0) === 0xe0 && i + 1 < len) {
      buf.push(((c & 0x0f) << 12) | ((b[i++] & 0x3f) << 6) | (b[i++] & 0x3f));
    } else if ((c & 0xf8) === 0xf0 && i + 2 < len) {
      const cp = ((c & 0x07) << 18) | ((b[i++] & 0x3f) << 12) | ((b[i++] & 0x3f) << 6) | (b[i++] & 0x3f);
      const u = cp - 0x10000;
      buf.push(0xd800 + (u >> 10), 0xdc00 + (u & 0x3ff));
    }
    if (buf.length >= CHUNK) {
      parts.push(String.fromCharCode.apply(null, buf));
      buf.length = 0;
    }
  }
  if (buf.length > 0) {
    parts.push(String.fromCharCode.apply(null, buf));
  }
  return parts.length === 1 ? parts[0] : parts.join('');
}

export function bytesToUtf8(b: Uint8Array): string {
  if (nativeDecoder) return nativeDecoder.decode(b);
  return bytesToUtf8Pure(b);
}

export function concatBytes(...parts: Uint8Array[]): Uint8Array {
  const total = parts.reduce((acc, p) => acc + p.length, 0);
  const out = new Uint8Array(total);
  let off = 0;
  for (const p of parts) {
    out.set(p, off);
    off += p.length;
  }
  return out;
}

export function randomBytes(len: number): Uint8Array {
  const out = new Uint8Array(len);
  const g = globalThis as unknown as { crypto?: { getRandomValues?: (a: Uint8Array) => Uint8Array } };
  if (g.crypto?.getRandomValues) {
    g.crypto.getRandomValues(out);
    return out;
  }
  throw new Error('Secure random generator unavailable');
}

export function randomToken(byteLen = 16): string {
  return encodeB64Url(randomBytes(byteLen));
}

const B64_CHARS = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
const B64_DECODE_TABLE = (() => {
  const table = new Int16Array(128).fill(-1);
  const std = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  for (let i = 0; i < std.length; i++) table[std.charCodeAt(i)] = i;
  // Support URL-safe alphabet directly to avoid 3 full-string regex copies per decode
  table[45] = 62; // '-'
  table[95] = 63; // '_'
  return table;
})();

export function encodeB64Url(bytes: Uint8Array): string {
  const len = bytes.length;
  if (len === 0) return '';
  const BLOCK = 16383; // multiple of 3 (5461 triplets -> ~21.8KB chunk)
  const parts: string[] = [];
  let i = 0;
  while (i < len) {
    const end = Math.min(len, i + BLOCK);
    let chunk = '';
    for (; i + 2 < end; i += 3) {
      const n = (bytes[i] << 16) | (bytes[i + 1] << 8) | bytes[i + 2];
      chunk +=
        B64_CHARS[(n >>> 18) & 63] +
        B64_CHARS[(n >>> 12) & 63] +
        B64_CHARS[(n >>> 6) & 63] +
        B64_CHARS[n & 63];
    }
    if (chunk) parts.push(chunk);
    if (end === len) break;
  }
  const rem = len - i;
  if (rem === 1) {
    const n = bytes[i] << 16;
    parts.push(B64_CHARS[(n >>> 18) & 63] + B64_CHARS[(n >>> 12) & 63]);
  } else if (rem === 2) {
    const n = (bytes[i] << 16) | (bytes[i + 1] << 8);
    parts.push(
      B64_CHARS[(n >>> 18) & 63] +
        B64_CHARS[(n >>> 12) & 63] +
        B64_CHARS[(n >>> 6) & 63],
    );
  }
  return parts.length === 1 ? parts[0] : parts.join('');
}

export function decodeB64Url(str: string): Uint8Array {
  const table = B64_DECODE_TABLE;
  let start = 0;
  let end = str.length;
  while (start < end && str.charCodeAt(start) <= 32) start++;
  while (end > start && (str.charCodeAt(end - 1) <= 32 || str.charCodeAt(end - 1) === 61)) end--;

  const outLen = Math.floor(((end - start) * 3) / 4);
  const out = new Uint8Array(outLen);
  let p = 0;
  let buf = 0;
  let bits = 0;
  for (let i = start; i < end; i++) {
    const code = str.charCodeAt(i);
    if (code >= 128 || table[code] < 0) throw new Error('Invalid base64 character');
    buf = (buf << 6) | table[code];
    bits += 6;
    if (bits >= 8) {
      bits -= 8;
      out[p++] = (buf >>> bits) & 0xff;
    }
  }
  return p === outLen ? out : out.subarray(0, p);
}

export function bytesToHex(bytes: Uint8Array): string {
  let out = '';
  for (let i = 0; i < bytes.length; i++) {
    out += bytes[i].toString(16).padStart(2, '0');
  }
  return out;
}

export function hexToBytes(hex: string): Uint8Array {
  const clean = hex.trim();
  const out = new Uint8Array(clean.length / 2);
  for (let i = 0; i < out.length; i++) {
    out[i] = parseInt(clean.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

const B32_ALPHA = 'abcdefghijklmnopqrstuvwxyz234567';

export function deriveHostId(hostPub: Uint8Array): string {
  const sum = sha256(hostPub);
  let bits = 0;
  let val = 0;
  let out = '';
  for (let i = 0; i < sum.length && out.length < 16; i++) {
    val = (val << 8) | sum[i];
    bits += 8;
    while (bits >= 5 && out.length < 16) {
      bits -= 5;
      out += B32_ALPHA[(val >>> bits) & 31];
    }
  }
  return out;
}

export function pubKeyFingerprint(pub: Uint8Array): string {
  return bytesToHex(sha256(pub));
}

export function generateEd25519Keypair(): { pub: Uint8Array; priv: Uint8Array } {
  const priv = randomBytes(32);
  const pub = ed25519.getPublicKey(priv);
  return { pub, priv };
}

export function generateX25519Keypair(): { pub: Uint8Array; priv: Uint8Array } {
  const priv = randomBytes(32);
  const pub = x25519.getPublicKey(priv);
  return { pub, priv };
}

export function pairCodeHash(pairCode: string): string {
  return bytesToHex(sha256(utf8ToBytes(pairCode.trim())));
}

export function computePairProof(
  pairCodeHashHex: string,
  hostId: string,
  devicePubB64: string,
  tsMs: number,
  nonce: string,
): string {
  const key = hexToBytes(pairCodeHashHex);
  const msg = utf8ToBytes(`starhelm-pair|${hostId}|${devicePubB64}|${tsMs}|${nonce}`);
  return encodeB64Url(hmac(sha256, key, msg));
}

export function confirmCode6(hostPub: Uint8Array, devicePub: Uint8Array, pairCode: string): string {
  const sum = sha256(
    concatBytes(utf8ToBytes('starhelm-confirm-v1|'), hostPub, devicePub, utf8ToBytes(pairCode.trim())),
  );
  const v = (((sum[0] << 24) | (sum[1] << 16) | (sum[2] << 8) | sum[3]) >>> 0) % 1_000_000;
  return String(v).padStart(6, '0');
}

export function signEdgeAuth(priv: Uint8Array, hostId: string, tsMs: number, nonce: string): string {
  const msg = utf8ToBytes(`starhelm-edge-v1|${hostId}|${tsMs}|${nonce}`);
  return encodeB64Url(ed25519.sign(msg, priv));
}

export function signPairRequest(
  priv: Uint8Array,
  hostId: string,
  pairCode: string,
  devicePubB64: string,
  clientXPubB64: string,
  tsMs: number,
  nonce: string,
): string {
  const msg = utf8ToBytes(
    `starhelm-pair-v1|${hostId}|${pairCode}|${devicePubB64}|${clientXPubB64}|${tsMs}|${nonce}`,
  );
  return encodeB64Url(ed25519.sign(msg, priv));
}

export function signHandshakeRequest(
  priv: Uint8Array,
  hostId: string,
  devicePubB64: string,
  clientXPubB64: string,
  tsMs: number,
  nonce: string,
): string {
  const msg = utf8ToBytes(
    `starhelm-hs-req-v1|${hostId}|${devicePubB64}|${clientXPubB64}|${tsMs}|${nonce}`,
  );
  return encodeB64Url(ed25519.sign(msg, priv));
}

export function verifyEd25519(pub: Uint8Array, msg: Uint8Array, sigB64: string): boolean {
  try {
    const sig = decodeB64Url(sigB64);
    if (sig.length !== 64) return false;
    return ed25519.verify(sig, msg, pub);
  } catch {
    return false;
  }
}

export function handshakeTranscriptHash(
  hostId: string,
  hostPub: Uint8Array,
  devicePub: Uint8Array,
  clientXPub: Uint8Array,
  hostXPub: Uint8Array,
  tsMs: number,
  nonce: string,
  bindReqNonce?: boolean,
): Uint8Array {
  const suffix = bindReqNonce === true ? `|${tsMs}|${nonce}|bindReqNonce=1` : `|${tsMs}|${nonce}`;
  return sha256(
    concatBytes(
      utf8ToBytes(`starhelm-hs-v1|${hostId}|`),
      hostPub,
      devicePub,
      clientXPub,
      hostXPub,
      utf8ToBytes(suffix),
    ),
  );
}

export function deriveSessionKeys(
  sharedSecret: Uint8Array,
  transcriptHash: Uint8Array,
): { c2sKey: Uint8Array; s2cKey: Uint8Array } {
  const c2sKey = hkdf(sha256, sharedSecret, transcriptHash, utf8ToBytes('starhelm-e2ee-c2s-v1'), 32);
  const s2cKey = hkdf(sha256, sharedSecret, transcriptHash, utf8ToBytes('starhelm-e2ee-s2c-v1'), 32);
  return { c2sKey, s2cKey };
}

export function counterNonce(dir: number, seq: number): Uint8Array {
  const out = new Uint8Array(12);
  out[0] = dir & 0xff;
  const hi = Math.floor(seq / 0x100000000);
  const lo = seq >>> 0;
  const dv = new DataView(out.buffer);
  dv.setUint32(4, hi, false);
  dv.setUint32(8, lo, false);
  return out;
}

export function encryptAesGcm(
  key: Uint8Array,
  nonce: Uint8Array,
  plaintext: Uint8Array,
  aad?: Uint8Array,
): Uint8Array {
  return gcm(key, nonce, aad).encrypt(plaintext);
}

export function decryptAesGcm(
  key: Uint8Array,
  nonce: Uint8Array,
  ciphertext: Uint8Array,
  aad?: Uint8Array,
): Uint8Array {
  return gcm(key, nonce, aad).decrypt(ciphertext);
}

export function encryptPairPayload(
  hostPairXPub: Uint8Array,
  hostId: string,
  plaintext: Uint8Array,
  ephemKeypair?: { pub: Uint8Array; priv: Uint8Array },
): { clientXPub: string; nonce: string; ciphertext: string } {
  const ephem = ephemKeypair || generateX25519Keypair();
  const shared = x25519.getSharedSecret(ephem.priv, hostPairXPub);
  const salt = sha256(
    concatBytes(utf8ToBytes(`starhelm-pair-e2ee-v1|${hostId}|`), ephem.pub, hostPairXPub),
  );
  const key = hkdf(sha256, shared, salt, utf8ToBytes('starhelm-pair-key-v1'), 32);
  const nonce = randomBytes(12);
  const ct = encryptAesGcm(key, nonce, plaintext, utf8ToBytes(hostId));
  return {
    clientXPub: encodeB64Url(ephem.pub),
    nonce: encodeB64Url(nonce),
    ciphertext: encodeB64Url(ct),
  };
}

export function x25519SharedSecret(priv: Uint8Array, peerPub: Uint8Array): Uint8Array {
  return x25519.getSharedSecret(priv, peerPub);
}

export function parseQRPairingURI(raw: string): QRPairingPayload {
  const s = raw.trim();
  let jsonStr = s;
  if (s.startsWith('starhelm://')) {
    const qIdx = s.indexOf('?');
    if (qIdx < 0) throw new Error('无效的星舵配对二维码');
    const hashIdx = s.indexOf('#', qIdx);
    const qs = hashIdx >= 0 ? s.slice(qIdx + 1, hashIdx) : s.slice(qIdx + 1);
    const m = qs.match(/(?:^|[?&])d=([^&#]+)/);
    if (!m) throw new Error('无效的星舵配对二维码');
    jsonStr = bytesToUtf8(decodeB64Url(decodeURIComponent(m[1])));
  }
  const parsed = JSON.parse(jsonStr) as QRPairingPayload;
  if (
    !parsed ||
    typeof parsed !== 'object' ||
    typeof parsed.hostId !== 'string' ||
    !parsed.hostId.trim() ||
    typeof parsed.hostPubKey !== 'string' ||
    !parsed.hostPubKey.trim() ||
    typeof parsed.pairCode !== 'string' ||
    !parsed.pairCode.trim() ||
    typeof parsed.pairX25519Pub !== 'string' ||
    !parsed.pairX25519Pub.trim()
  ) {
    throw new Error('配对二维码缺少关键字段');
  }
  let hostPubBytes: Uint8Array;
  let pairX25519PubBytes: Uint8Array;
  try {
    hostPubBytes = decodeB64Url(parsed.hostPubKey);
    pairX25519PubBytes = decodeB64Url(parsed.pairX25519Pub);
  } catch {
    throw new Error('配对二维码公钥格式无效');
  }
  if (hostPubBytes.length !== 32 || pairX25519PubBytes.length !== 32) {
    throw new Error('配对二维码公钥长度无效');
  }
  if (deriveHostId(hostPubBytes) !== parsed.hostId) {
    throw new Error('配对二维码主机标识与公钥不匹配');
  }
  return parsed;
}
