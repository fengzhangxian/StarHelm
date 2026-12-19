// P3 Opt-In Offline Direct Mailbox client for `mobile_client` role.
// Byte-for-byte compatible with Go `internal/sync/crypto.go` (DeriveEpochSubkeys, EncryptObject/DecryptObject),
// `internal/sync/engine.go` (OpChunkEnvelope), `internal/store/sync.go` (SyncOp fields & tombstones),
// and `internal/relay/sync_store.go` (starhelm-sync-v1 Ed25519 request signing).
import { ed25519 } from '@noble/curves/ed25519';
import { sha256 } from '@noble/hashes/sha256';
import { hkdf } from '@noble/hashes/hkdf';
import { gcm } from '@noble/ciphers/aes';
import {
  bytesToHex,
  bytesToUtf8,
  concatBytes,
  decodeB64Url,
  encodeB64Url,
  randomBytes,
  randomToken,
  utf8ToBytes,
} from '../crypto/e2ee.ts';
import type { MobileTaskSummary, MobileWidgetAttachment, OfflineMailboxConfig, TaskStatus } from '../types.ts';

export interface SyncEpochSubkeys {
  opsKey: Uint8Array;
  blobKey: Uint8Array;
  leaseKey: Uint8Array;
  metaKey: Uint8Array;
  credKey: Uint8Array;
}

export interface MailboxObjectEntry {
  key: string;
  size: number;
  etag?: string;
  updatedAt?: string;
}

export interface MobileOfflineOpInput {
  entityType?: string;
  entityKey?: string;
  field: string;
  opKind?: 'set' | 'add' | 'remove';
  value: unknown;
  clientRequestId?: string;
  nowMs?: number;
}

export interface MobileQuickCreateInput {
  title: string;
  description?: string;
  priority?: number;
  status?: TaskStatus;
  startAt?: string;
  dueAt?: string;
  tags?: string[];
  pinned?: boolean;
  sourceLabel?: string;
  entityKey?: string;
  clientRequestId?: string;
  nowMs?: number;
}

/**
 * Wire-compatible with Go `domain.SyncOp` (`internal/domain/sync.go`).
 */
export interface MobileOfflineOpRecord {
  opId: string;
  hlc: string;
  hostId: string;
  entityType: string;
  entityKey: string;
  field: string;
  opKind: 'set' | 'add' | 'remove' | string;
  valueJson: string;
  createdAt: string;
}

/**
 * Wire-compatible with Go `sync.OpChunkEnvelope` (`internal/sync/engine.go`).
 */
export interface OpChunkEnvelope {
  protocolMajor: number;
  protocolMinor: number;
  kind: 'ops' | 'snapshot' | string;
  spaceId: string;
  epoch: number;
  hostId: string;
  createdAt: string;
  ops: MobileOfflineOpRecord[];
}

export interface OfflineMailboxSnapshotResult {
  tasks: MobileTaskSummary[];
  snapshotKeys: string[];
  fetchedAt: number;
}

const MAX_INFLATE_BYTES = 32 * 1024 * 1024;
const WEBDAV_PROPFIND_BODY =
  '<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:getcontentlength/><d:getetag/><d:getlastmodified/></d:prop></d:propfind>';
const WEBDAV_MAX_BFS_DIRS = 512;

function decodeXmlEntities(raw: string): string {
  return raw
    .replace(/&amp;/g, '&')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&apos;/g, "'");
}

/**
 * Derives purpose-separated AES-256 / HMAC subkeys from EpochMasterKey + spaceId + epoch,
 * matching Go `internal/sync/crypto.go#DeriveEpochSubkeys` byte-for-byte.
 */
export function deriveEpochSubkeys(
  epochMasterKey: Uint8Array,
  spaceId: string,
  epoch: number,
): SyncEpochSubkeys {
  if (epochMasterKey.length !== 32) {
    throw new Error(`sync: epoch master key must be 32 bytes, got ${epochMasterKey.length}`);
  }
  const salt = utf8ToBytes(`starhelm-sync-epoch-v1|${spaceId}|${epoch}`);
  const derive = (purpose: string) => hkdf(sha256, epochMasterKey, salt, utf8ToBytes(purpose), 32);
  return {
    opsKey: derive('ops_key'),
    blobKey: derive('blob_key'),
    leaseKey: derive('lease_key'),
    metaKey: derive('meta_key'),
    credKey: derive('cred_key'),
  };
}

/**
 * Builds canonical AES-256-GCM AAD `spaceId||epoch||hostId||objectKey`,
 * matching Go `internal/sync/crypto.go#objectAAD` byte-for-byte.
 */
export function buildSyncObjectAAD(
  spaceId: string,
  epoch: number,
  hostId: string,
  objectKey: string,
): Uint8Array {
  const cleanKey = objectKey.replace(/^\/+/, '');
  return utf8ToBytes(`${spaceId}||${epoch}||${hostId}||${cleanKey}`);
}

/**
 * Encrypts plaintext into Go `EncryptObject` wire format:
 * `[12-byte random nonce][ciphertext + 16-byte GCM tag]` bound to `spaceId||epoch||hostId||objectKey`.
 */
export function encryptSyncObject(
  key: Uint8Array,
  spaceId: string,
  epoch: number,
  hostId: string,
  objectKey: string,
  plaintext: Uint8Array,
  nonceOverride?: Uint8Array,
): Uint8Array {
  const nonce = nonceOverride ? new Uint8Array(nonceOverride) : randomBytes(12);
  if (nonce.length !== 12) {
    throw new Error(`sync: AES-GCM nonce must be 12 bytes, got ${nonce.length}`);
  }
  const aad = buildSyncObjectAAD(spaceId, epoch, hostId, objectKey);
  const sealed = gcm(key, nonce, aad).encrypt(plaintext);
  return concatBytes(nonce, sealed);
}

/**
 * Decrypts ciphertext produced by Go `EncryptObject` or `encryptSyncObject`,
 * enforcing exact AAD binding (`spaceId||epoch||hostId||objectKey`).
 */
export function decryptSyncObject(
  key: Uint8Array,
  spaceId: string,
  epoch: number,
  hostId: string,
  objectKey: string,
  ciphertext: Uint8Array,
): Uint8Array {
  if (ciphertext.length < 12 + 16) {
    throw new Error('sync: ciphertext too short');
  }
  const nonce = ciphertext.subarray(0, 12);
  const body = ciphertext.subarray(12);
  const aad = buildSyncObjectAAD(spaceId, epoch, hostId, objectKey);
  return gcm(key, nonce, aad).decrypt(body);
}

/**
 * Extracts the canonical Relay blind-mailbox signing URI starting from `/v1/sync/spaces/...`,
 * stripping any reverse-proxy subpath prefix (e.g. `https://www.fengzx.net/starhelm-relay`)
 * so mobile signatures match the Relay server and Go `RelayMailbox`.
 */
export function canonicalSyncSignUri(reqUriOrUrl: string): string {
  let uri = String(reqUriOrUrl || '').trim();
  if (/^https?:\/\//i.test(uri)) {
    const parsed = new URL(uri);
    uri = `${parsed.pathname}${parsed.search}`;
  }
  const marker = '/v1/sync/spaces/';
  const idx = uri.indexOf(marker);
  if (idx >= 0) {
    return uri.slice(idx);
  }
  return uri.startsWith('/') ? uri : `/${uri}`;
}

/**
 * Formats canonical Relay blind-mailbox Ed25519 signing payload:
 * `starhelm-sync-v1|<METHOD>|<REQUEST_URI>|<SHA256_HEX_BODY>|<TS_MS>|<NONCE>`
 * matching Go `internal/relay/sync_store.go#SyncAuthMessage` byte-for-byte.
 */
export function buildSyncAuthMessage(
  method: string,
  requestUri: string,
  body: Uint8Array | null | undefined,
  tsMs: number,
  nonce: string,
): Uint8Array {
  const canonicalUri = canonicalSyncSignUri(requestUri);
  const bodyHash = bytesToHex(sha256(body && body.length > 0 ? body : new Uint8Array(0)));
  return utf8ToBytes(`starhelm-sync-v1|${method.toUpperCase()}|${canonicalUri}|${bodyHash}|${tsMs}|${nonce}`);
}

export function signRelaySyncRequest(
  priv: Uint8Array,
  method: string,
  requestUri: string,
  body: Uint8Array | null | undefined,
  tsMs: number,
  nonce: string,
): string {
  const msg = buildSyncAuthMessage(method, requestUri, body, tsMs, nonce);
  return encodeB64Url(ed25519.sign(msg, priv));
}

/**
 * Formats HLC identically to Go `internal/sync/hlc.go#HLC.String`:
 * `<16-hex-physicalMs>-<4-hex-counter>-<hostId>`.
 * Carries 16-bit counter overflow cleanly into physicalMs so HLC stays strictly monotonic.
 */
export function formatHLC(physicalMs: number, counter: number, hostId: string): string {
  let ms = Math.max(0, Math.floor(physicalMs));
  let ctr = Math.max(0, Math.floor(counter));
  if (ctr > 0xffff) {
    ms += Math.floor(ctr / 0x10000);
    ctr = ctr % 0x10000;
  }
  return `${ms.toString(16).padStart(16, '0')}-${ctr.toString(16).padStart(4, '0')}-${hostId.trim()}`;
}

/**
 * Enforces the `mobile_client` write security boundary (Design Doc Section 6.3):
 * mobile may ONLY write encrypted op files under `hosts/<mobileDeviceId>/ops/*.enc`.
 * Writes to `group.json`, `leases/`, `blobs/`, or any other host directory are strictly forbidden.
 */
export function assertMobileWritableKey(mobileDeviceId: string, objectKey: string): string {
  const devId = String(mobileDeviceId || '').trim();
  if (!devId || /[\\/\0]/.test(devId) || devId === '.' || devId === '..') {
    throw new Error('sync: invalid mobileDeviceId');
  }
  const clean = String(objectKey || '').trim().replace(/^\/+/, '');
  if (!clean || clean.includes('\\') || clean.includes('\0') || clean.includes('..')) {
    throw new Error(`sync: rejected unsafe object key "${objectKey}"`);
  }
  if (clean === 'group.json' || clean.startsWith('leases/') || clean.startsWith('blobs/')) {
    throw new Error(`sync: mobile_client is forbidden from writing "${clean}"`);
  }
  const requiredPrefix = `hosts/${devId}/ops/`;
  if (!clean.startsWith(requiredPrefix)) {
    throw new Error(`sync: mobile_client may only write under "${requiredPrefix}", rejected "${clean}"`);
  }
  const filePart = clean.slice(requiredPrefix.length);
  if (!filePart || filePart.includes('/') || !filePart.endsWith('.enc')) {
    throw new Error(`sync: mobile op object key must be a direct .enc file under "${requiredPrefix}"`);
  }
  return clean;
}

function encodeBasicAuth(user: string, pass: string): string {
  const raw = utf8ToBytes(`${user}:${pass}`);
  const chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  let out = '';
  let i = 0;
  for (; i + 2 < raw.length; i += 3) {
    const n = (raw[i] << 16) | (raw[i + 1] << 8) | raw[i + 2];
    out += chars[(n >>> 18) & 63] + chars[(n >>> 12) & 63] + chars[(n >>> 6) & 63] + chars[n & 63];
  }
  const rem = raw.length - i;
  if (rem === 1) {
    const n = raw[i] << 16;
    out += chars[(n >>> 18) & 63] + chars[(n >>> 12) & 63] + '==';
  } else if (rem === 2) {
    const n = (raw[i] << 16) | (raw[i + 1] << 8);
    out += chars[(n >>> 18) & 63] + chars[(n >>> 12) & 63] + chars[(n >>> 6) & 63] + '=';
  }
  return `Basic ${out}`;
}

// =========================================================================
// Pure-JS RFC 1952 (GZIP) + RFC 1951 (DEFLATE) Inflate Fallback for Hermes
// =========================================================================

interface HuffmanTable {
  counts: Int32Array;
  symbols: Int32Array;
}

const CL_ORDER = new Uint8Array([16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15]);
const LEN_BASE = new Uint16Array([
  3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59, 67, 83, 99, 115, 131, 163, 195, 227, 258,
]);
const LEN_EXTRA = new Uint8Array([
  0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 0,
]);
const DIST_BASE = new Uint16Array([
  1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513, 769, 1025, 1537, 2049, 3073, 4097, 6145,
  8193, 12289, 16385, 24577,
]);
const DIST_EXTRA = new Uint8Array([
  0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13,
]);

function buildHuffman(lengths: Uint8Array, numSymbols: number): HuffmanTable {
  const counts = new Int32Array(16);
  for (let i = 0; i < numSymbols; i++) {
    const len = lengths[i];
    if (len > 15) {
      throw new Error('sync: invalid deflate code length');
    }
    if (len > 0) {
      counts[len]++;
    }
  }
  const offsets = new Int32Array(16);
  let total = 0;
  for (let len = 1; len <= 15; len++) {
    offsets[len] = total;
    total += counts[len];
  }
  const symbols = new Int32Array(total);
  for (let sym = 0; sym < numSymbols; sym++) {
    const len = lengths[sym];
    if (len > 0) {
      symbols[offsets[len]++] = sym;
    }
  }
  return { counts, symbols };
}

let cachedFixedLitTable: HuffmanTable | null = null;
let cachedFixedDistTable: HuffmanTable | null = null;

function getFixedTables(): { lit: HuffmanTable; dist: HuffmanTable } {
  if (!cachedFixedLitTable || !cachedFixedDistTable) {
    const litLens = new Uint8Array(288);
    litLens.fill(8, 0, 144);
    litLens.fill(9, 144, 256);
    litLens.fill(7, 256, 280);
    litLens.fill(8, 280, 288);
    const distLens = new Uint8Array(32);
    distLens.fill(5);
    cachedFixedLitTable = buildHuffman(litLens, 288);
    cachedFixedDistTable = buildHuffman(distLens, 32);
  }
  return { lit: cachedFixedLitTable, dist: cachedFixedDistTable };
}

/**
 * Pure-JS RFC 1952 (GZIP) + RFC 1951 (DEFLATE) decompressor with zero external dependencies.
 * Guarantees Go gzipped snapshots and op chunks decode cleanly on Hermes / React Native.
 */
export function gunzipPure(data: Uint8Array): Uint8Array {
  if (data.length < 18 || data[0] !== 0x1f || data[1] !== 0x8b) {
    throw new Error('sync: invalid gzip magic bytes');
  }

  let out = new Uint8Array(Math.min(MAX_INFLATE_BYTES, Math.max(256, data.length * 4)));
  let outLen = 0;

  const ensureCapacity = (extra: number) => {
    const needed = outLen + extra;
    if (needed > MAX_INFLATE_BYTES) {
      throw new Error('sync: gzip payload exceeds maximum allowed size');
    }
    if (needed <= out.length) return;
    let nextCap = out.length;
    while (nextCap < needed) {
      nextCap = Math.min(MAX_INFLATE_BYTES, nextCap * 2);
    }
    const grown = new Uint8Array(nextCap);
    grown.set(out.subarray(0, outLen));
    out = grown;
  };

  let bytePos = 0;

  while (bytePos < data.length) {
    if (bytePos + 18 > data.length || data[bytePos] !== 0x1f || data[bytePos + 1] !== 0x8b) {
      throw new Error('sync: invalid gzip member header');
    }
    if (data[bytePos + 2] !== 8) {
      throw new Error(`sync: unsupported gzip compression method ${data[bytePos + 2]}`);
    }
    const flg = data[bytePos + 3];
    bytePos += 10;

    if (flg & 0x04) {
      if (bytePos + 2 > data.length) throw new Error('sync: truncated gzip FEXTRA');
      const xlen = data[bytePos] | (data[bytePos + 1] << 8);
      bytePos += 2 + xlen;
    }
    if (flg & 0x08) {
      while (bytePos < data.length && data[bytePos] !== 0) bytePos++;
      bytePos++;
    }
    if (flg & 0x10) {
      while (bytePos < data.length && data[bytePos] !== 0) bytePos++;
      bytePos++;
    }
    if (flg & 0x02) {
      bytePos += 2;
    }
    if (bytePos > data.length) {
      throw new Error('sync: truncated gzip header');
    }

    const memberStartOut = outLen;
    let bitBuf = 0;
    let bitCnt = 0;

    const readBits = (n: number): number => {
      while (bitCnt < n) {
        if (bytePos >= data.length) {
          throw new Error('sync: unexpected EOF in deflate stream');
        }
        bitBuf |= data[bytePos++] << bitCnt;
        bitCnt += 8;
      }
      const val = bitBuf & ((1 << n) - 1);
      bitBuf >>>= n;
      bitCnt -= n;
      return val;
    };

    const alignByte = () => {
      bytePos -= bitCnt >>> 3;
      bitBuf = 0;
      bitCnt = 0;
    };

    const decodeSym = (table: HuffmanTable): number => {
      let code = 0;
      let first = 0;
      let index = 0;
      for (let len = 1; len <= 15; len++) {
        code |= readBits(1);
        const count = table.counts[len];
        if (code - count < first) {
          return table.symbols[index + (code - first)];
        }
        index += count;
        first = (first + count) << 1;
        code <<= 1;
      }
      throw new Error('sync: invalid deflate huffman code');
    };

    let bfinal = 0;
    while (!bfinal) {
      bfinal = readBits(1);
      const btype = readBits(2);
      if (btype === 0) {
        alignByte();
        if (bytePos + 4 > data.length) {
          throw new Error('sync: truncated deflate stored block header');
        }
        const len = data[bytePos] | (data[bytePos + 1] << 8);
        const nlen = data[bytePos + 2] | (data[bytePos + 3] << 8);
        if ((len ^ 0xffff) !== nlen) {
          throw new Error('sync: corrupted deflate stored block length');
        }
        bytePos += 4;
        if (bytePos + len > data.length) {
          throw new Error('sync: truncated deflate stored block data');
        }
        ensureCapacity(len);
        out.set(data.subarray(bytePos, bytePos + len), outLen);
        outLen += len;
        bytePos += len;
      } else if (btype === 1 || btype === 2) {
        let litTable: HuffmanTable;
        let distTable: HuffmanTable;
        if (btype === 1) {
          const fixed = getFixedTables();
          litTable = fixed.lit;
          distTable = fixed.dist;
        } else {
          const hlit = readBits(5) + 257;
          const hdist = readBits(5) + 1;
          const hclen = readBits(4) + 4;
          const clLens = new Uint8Array(19);
          for (let i = 0; i < hclen; i++) {
            clLens[CL_ORDER[i]] = readBits(3);
          }
          const clTable = buildHuffman(clLens, 19);
          const totalLens = hlit + hdist;
          const lengths = new Uint8Array(totalLens);
          let idx = 0;
          while (idx < totalLens) {
            const sym = decodeSym(clTable);
            if (sym < 16) {
              lengths[idx++] = sym;
            } else if (sym === 16) {
              if (idx === 0) throw new Error('sync: invalid deflate repeat code 16');
              const repeat = 3 + readBits(2);
              if (idx + repeat > totalLens) throw new Error('sync: deflate code length overflow');
              const prev = lengths[idx - 1];
              for (let r = 0; r < repeat; r++) lengths[idx++] = prev;
            } else if (sym === 17) {
              const repeat = 3 + readBits(3);
              if (idx + repeat > totalLens) throw new Error('sync: deflate code length overflow');
              idx += repeat;
            } else if (sym === 18) {
              const repeat = 11 + readBits(7);
              if (idx + repeat > totalLens) throw new Error('sync: deflate code length overflow');
              idx += repeat;
            } else {
              throw new Error(`sync: invalid deflate code length symbol ${sym}`);
            }
          }
          litTable = buildHuffman(lengths, hlit);
          distTable = buildHuffman(lengths.subarray(hlit), hdist);
        }

        for (;;) {
          const sym = decodeSym(litTable);
          if (sym < 256) {
            ensureCapacity(1);
            out[outLen++] = sym;
          } else if (sym === 256) {
            break;
          } else if (sym <= 285) {
            const lenIdx = sym - 257;
            const length = LEN_BASE[lenIdx] + (LEN_EXTRA[lenIdx] ? readBits(LEN_EXTRA[lenIdx]) : 0);
            const distSym = decodeSym(distTable);
            if (distSym > 29) {
              throw new Error(`sync: invalid deflate distance symbol ${distSym}`);
            }
            const dist = DIST_BASE[distSym] + (DIST_EXTRA[distSym] ? readBits(DIST_EXTRA[distSym]) : 0);
            if (dist > outLen) {
              throw new Error('sync: invalid deflate back-reference distance');
            }
            ensureCapacity(length);
            for (let i = 0; i < length; i++) {
              out[outLen] = out[outLen - dist];
              outLen++;
            }
          } else {
            throw new Error(`sync: invalid deflate literal/length symbol ${sym}`);
          }
        }
      } else {
        throw new Error(`sync: invalid deflate block type ${btype}`);
      }
    }

    alignByte();
    if (bytePos + 8 > data.length) {
      throw new Error('sync: truncated gzip trailer');
    }
    const expectedSize =
      (data[bytePos + 4] |
        (data[bytePos + 5] << 8) |
        (data[bytePos + 6] << 16) |
        (data[bytePos + 7] << 24)) >>>
      0;
    const actualSize = (outLen - memberStartOut) >>> 0;
    if (expectedSize !== actualSize) {
      throw new Error(`sync: gzip size mismatch (expected ${expectedSize}, got ${actualSize})`);
    }
    bytePos += 8;
  }

  return out.subarray(0, outLen);
}

/**
 * Transparently decompresses gzipped payloads (`0x1f 0x8b`) using:
 * 1) Web Streams `DecompressionStream('gzip')` when available,
 * 2) compact pure-JS RFC 1952/1951 `gunzipPure` fallback for Hermes / React Native.
 * Passes uncompressed JSON bytes through unchanged.
 */
export async function maybeGunzip(data: Uint8Array): Promise<Uint8Array> {
  if (data.length < 2 || data[0] !== 0x1f || data[1] !== 0x8b) {
    return data;
  }
  const g = globalThis as unknown as {
    DecompressionStream?: new (fmt: string) => TransformStream<Uint8Array, Uint8Array>;
    Blob?: typeof Blob;
    Response?: typeof Response;
  };
  if (typeof g.DecompressionStream === 'function' && typeof g.Blob === 'function' && typeof g.Response === 'function') {
    try {
      const stream = new g.Blob([data as BlobPart]).stream().pipeThrough(new g.DecompressionStream('gzip'));
      const buf = await new g.Response(stream).arrayBuffer();
      return new Uint8Array(buf);
    } catch {
      // Fall through to pure-JS inflate
    }
  }
  return gunzipPure(data);
}

/**
 * Compresses payload with gzip when Web Streams `CompressionStream` is available.
 * In Hermes / React Native without `CompressionStream`, writes raw UTF-8 JSON bytes
 * (Go `decryptChunk` transparently accepts both gzipped and uncompressed JSON envelopes).
 */
export async function maybeGzip(data: Uint8Array): Promise<Uint8Array> {
  const g = globalThis as unknown as {
    CompressionStream?: new (fmt: string) => TransformStream<Uint8Array, Uint8Array>;
    Blob?: typeof Blob;
    Response?: typeof Response;
  };
  if (typeof g.CompressionStream === 'function' && typeof g.Blob === 'function' && typeof g.Response === 'function') {
    try {
      const stream = new g.Blob([data as BlobPart]).stream().pipeThrough(new g.CompressionStream('gzip'));
      const buf = await new g.Response(stream).arrayBuffer();
      return new Uint8Array(buf);
    } catch {
      // Fall through to raw JSON bytes
    }
  }
  return data;
}

function extractHostIdFromKey(objectKey: string): string {
  const clean = objectKey.replace(/^\/+/, '');
  const parts = clean.split('/');
  if (parts.length >= 3 && parts[0] === 'hosts') {
    return parts[1];
  }
  return '';
}

/**
 * Extracts the logical snapshot generation key matching Go `internal/sync/engine.go#snapshotGenerationKey`:
 * strips trailing `.enc`, and if the remaining string ends with `_p<digits>`, strips `_p<digits>`.
 */
export function snapshotGenerationKey(key: string): string {
  const base = key.endsWith('.enc') ? key.slice(0, -4) : key;
  const idx = base.lastIndexOf('_p');
  if (idx > 0) {
    const suffix = base.slice(idx + 2);
    if (suffix.length > 0 && /^[0-9]+$/.test(suffix)) {
      return base.slice(0, idx);
    }
  }
  return base;
}

function inferSourceFromSyncKey(syncKey: string): string {
  if (syncKey.startsWith('yunxiao:')) return 'yunxiao';
  if (syncKey.startsWith('dida365:')) return 'dida365';
  if (syncKey.startsWith('dingtalk:')) return 'dingtalk_dida';
  return 'local';
}

function parseHlcTimeIso(hlc: string | undefined): string | undefined {
  if (!hlc) return undefined;
  const dash = hlc.indexOf('-');
  if (dash <= 0) return undefined;
  const hex = hlc.slice(0, dash);
  if (!/^[0-9a-fA-F]+$/.test(hex)) return undefined;
  const ms = Number.parseInt(hex, 16);
  if (!Number.isFinite(ms) || ms <= 0) return undefined;
  return new Date(ms).toISOString();
}

function safeParseJson(raw: string | undefined): unknown {
  if (typeof raw !== 'string') return undefined;
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  try {
    return JSON.parse(trimmed);
  } catch {
    return raw;
  }
}

function isOpChunkEnvelope(obj: unknown): obj is OpChunkEnvelope {
  if (!obj || typeof obj !== 'object') return false;
  const rec = obj as Record<string, unknown>;
  return Array.isArray(rec.ops);
}

function normalizeSnapshotTasks(rawObj: unknown): MobileTaskSummary[] {
  if (!rawObj || typeof rawObj !== 'object') return [];
  const obj = rawObj as Record<string, unknown>;
  const rawTasks = Array.isArray(obj.tasks)
    ? obj.tasks
    : obj.entities && typeof obj.entities === 'object' && Array.isArray((obj.entities as Record<string, unknown>).tasks)
      ? ((obj.entities as Record<string, unknown>).tasks as unknown[])
      : obj.tasks && typeof obj.tasks === 'object'
        ? Object.values(obj.tasks as Record<string, unknown>)
        : [];

  const out: MobileTaskSummary[] = [];
  for (const item of rawTasks) {
    if (!item || typeof item !== 'object') continue;
    const t = item as Record<string, unknown>;
    if (t.manuallyArchived === true) continue;
    const id = String(t.id || t.syncKey || '').trim();
    const title = String(t.title || '').trim();
    if (!id || !title) continue;
    const st = String(t.status || t.st || 'inbox') as TaskStatus;
    const nowIso = new Date().toISOString();
    out.push({
      id,
      title,
      description: typeof t.description === 'string' ? t.description : undefined,
      attachments: Array.isArray(t.attachments) ? (t.attachments as MobileWidgetAttachment[]) : undefined,
      status: st,
      source: String(t.source || 'local'),
      sourceLabel: typeof t.sourceLabel === 'string' ? t.sourceLabel : undefined,
      sourceStatus: typeof t.sourceStatus === 'string' ? t.sourceStatus : undefined,
      sourceAssignee: typeof t.sourceAssignee === 'string' ? t.sourceAssignee : undefined,
      tags: Array.isArray(t.tags) ? t.tags.map(String) : undefined,
      startAt: typeof t.startAt === 'string' ? t.startAt : undefined,
      dueAt: typeof t.dueAt === 'string' ? t.dueAt : typeof t.due === 'string' ? t.due : undefined,
      priority: typeof t.priority === 'number' ? t.priority : 0,
      pinned: Boolean(t.pinned),
      repoName: typeof t.repoName === 'string' ? t.repoName : typeof t.repo === 'string' ? t.repo : undefined,
      stationId: typeof t.stationId === 'string' ? t.stationId : undefined,
      model: typeof t.model === 'string' ? t.model : undefined,
      latestSummary:
        typeof t.latestSummary === 'string'
          ? t.latestSummary
          : typeof t.summary === 'string'
            ? t.summary
            : undefined,
      hasCheckpoint: Boolean(t.hasCheckpoint),
      checkpointId: typeof t.checkpointId === 'string' ? t.checkpointId : undefined,
      checkpointTitle: typeof t.checkpointTitle === 'string' ? t.checkpointTitle : undefined,
      splitCount: typeof t.splitCount === 'number' ? t.splitCount : undefined,
      splitReviewed: typeof t.splitReviewed === 'boolean' ? t.splitReviewed : undefined,
      releaseStage: typeof t.releaseStage === 'string' ? t.releaseStage : undefined,
      releaseDeployMode: typeof t.releaseDeployMode === 'string' ? t.releaseDeployMode : undefined,
      waitingGateStepId: typeof t.waitingGateStepId === 'string' ? t.waitingGateStepId : undefined,
      waitingGateTitle: typeof t.waitingGateTitle === 'string' ? t.waitingGateTitle : undefined,
      syncKey: typeof t.syncKey === 'string' ? t.syncKey : undefined,
      ownerHostId: typeof t.ownerHostId === 'string' ? t.ownerHostId : undefined,
      ownerHostName: typeof t.ownerHostName === 'string' ? t.ownerHostName : undefined,
      targetHostId: typeof t.targetHostId === 'string' ? t.targetHostId : undefined,
      updatedAt: typeof t.updatedAt === 'string' ? t.updatedAt : nowIso,
      createdAt: typeof t.createdAt === 'string' ? t.createdAt : nowIso,
    });
  }
  return out;
}

function inferAttachmentKind(name?: string, mimeType?: string, explicitKind?: string): 'image' | 'file' | string {
  const cleanKind = String(explicitKind || '').trim();
  if (cleanKind) return cleanKind;
  const lowerMime = String(mimeType || '').trim().toLowerCase();
  const lowerName = String(name || '').trim().toLowerCase();
  if (
    lowerMime.startsWith('image/') ||
    lowerName.endsWith('.png') ||
    lowerName.endsWith('.jpg') ||
    lowerName.endsWith('.jpeg') ||
    lowerName.endsWith('.webp') ||
    lowerName.endsWith('.gif')
  ) {
    return 'image';
  }
  return 'file';
}

interface TaskReplayState {
  id: string;
  syncKey: string;
  title: string;
  description?: string;
  baseAttachments?: MobileWidgetAttachment[];
  sourceMediaAttachments?: MobileWidgetAttachment[];
  status: TaskStatus;
  manuallyArchived: boolean;
  source: string;
  sourceLabel?: string;
  sourceStatus?: string;
  sourceAssignee?: string;
  tags: Set<string>;
  startAt?: string;
  dueAt?: string;
  priority: number;
  pinned: boolean;
  repoName?: string;
  stationId?: string;
  model?: string;
  latestSummary?: string;
  hasCheckpoint: boolean;
  checkpointId?: string;
  checkpointTitle?: string;
  splitCount?: number;
  splitReviewed?: boolean;
  releaseStage?: string;
  releaseDeployMode?: string;
  waitingGateStepId?: string;
  waitingGateTitle?: string;
  ownerHostId?: string;
  ownerHostName?: string;
  targetHostId?: string;
  createdAt: string;
  createdAtExplicit: boolean;
  updatedAt: string;
  maxHlc: string;
}

/**
 * Replays Go / Mobile `SyncOp` records (from `OpChunkEnvelope{kind: "snapshot"}` and `ops/*.enc`)
 * using HLC per-field LWW ordering and tombstone suppression into `MobileTaskSummary[]`.
 */
export function replaySyncOpsToTasks(
  ops: MobileOfflineOpRecord[],
  baseTasks: MobileTaskSummary[] = [],
): MobileTaskSummary[] {
  const aliases = new Map<string, string>();
  const tombstones = new Map<string, string>(); // syncKey -> max deletedHlc ('' if unversioned)

  for (const op of ops) {
    if (!op || typeof op !== 'object') continue;
    if (op.entityType === 'alias') {
      const val = safeParseJson(op.valueJson) as { aliasKey?: string; canonicalKey?: string } | undefined;
      if (val?.aliasKey && val?.canonicalKey) {
        aliases.set(val.aliasKey.trim(), val.canonicalKey.trim());
      }
    }
  }

  const resolveKey = (rawKey: string): string => {
    let cur = String(rawKey || '').trim();
    for (let hop = 0; hop < 8; hop++) {
      const next = aliases.get(cur);
      if (!next || next === cur) break;
      cur = next;
    }
    return cur;
  };

  const recordTombstone = (syncKey: string, hlc: string) => {
    const key = resolveKey(syncKey);
    if (!key) return;
    const prev = tombstones.get(key);
    if (prev === undefined || (hlc && (!prev || hlc > prev))) {
      tombstones.set(key, hlc);
    }
  };

  // Pass 1: collect all task tombstones (both entityType="tombstone" and task field="deleted"|"tombstone")
  for (const op of ops) {
    if (!op || typeof op !== 'object') continue;
    if (op.entityType === 'tombstone') {
      const val = safeParseJson(op.valueJson) as
        | { entityType?: string; syncKey?: string; deletedHlc?: string }
        | undefined;
      let tbEntityType = val?.entityType || '';
      let tbSyncKey = val?.syncKey || '';
      if (!tbEntityType || !tbSyncKey) {
        const keyStr = String(op.entityKey || '');
        const sep = keyStr.indexOf(':');
        if (sep > 0) {
          tbEntityType = tbEntityType || keyStr.slice(0, sep);
          tbSyncKey = tbSyncKey || keyStr.slice(sep + 1);
        }
      }
      if (tbEntityType === 'task' && tbSyncKey) {
        recordTombstone(tbSyncKey, String(val?.deletedHlc || op.hlc || ''));
      }
    } else if (op.entityType === 'task' && (op.field === 'deleted' || op.field === 'tombstone')) {
      const val = safeParseJson(op.valueJson);
      const isDeleted =
        val === true ||
        (val !== null &&
          typeof val === 'object' &&
          (val as Record<string, unknown>).deleted !== false);
      if (isDeleted) {
        const delHlc =
          val && typeof val === 'object' && typeof (val as Record<string, unknown>).deletedHlc === 'string'
            ? String((val as Record<string, unknown>).deletedHlc)
            : String(op.hlc || '');
        recordTombstone(op.entityKey, delHlc);
      }
    }
  }

  // Seed state from any direct-fixture base tasks (fallback compatibility)
  const states = new Map<string, TaskReplayState>();
  for (const t of baseTasks) {
    const key = resolveKey(t.syncKey || t.id);
    if (!key) continue;
    states.set(key, {
      id: t.id || key,
      syncKey: t.syncKey || key,
      title: t.title || '',
      description: t.description,
      baseAttachments: Array.isArray(t.attachments) ? t.attachments : undefined,
      status: t.status || 'inbox',
      manuallyArchived: false,
      source: t.source || inferSourceFromSyncKey(key),
      sourceLabel: t.sourceLabel,
      sourceStatus: t.sourceStatus,
      sourceAssignee: t.sourceAssignee,
      tags: new Set(Array.isArray(t.tags) ? t.tags.map(String).filter(Boolean) : []),
      startAt: t.startAt,
      dueAt: t.dueAt,
      priority: typeof t.priority === 'number' ? t.priority : 0,
      pinned: Boolean(t.pinned),
      repoName: t.repoName,
      stationId: t.stationId,
      model: t.model,
      latestSummary: t.latestSummary,
      hasCheckpoint: Boolean(t.hasCheckpoint),
      checkpointId: t.checkpointId,
      checkpointTitle: t.checkpointTitle,
      splitCount: t.splitCount,
      splitReviewed: t.splitReviewed,
      releaseStage: t.releaseStage,
      releaseDeployMode: t.releaseDeployMode,
      waitingGateStepId: t.waitingGateStepId,
      waitingGateTitle: t.waitingGateTitle,
      ownerHostId: t.ownerHostId,
      ownerHostName: t.ownerHostName,
      targetHostId: t.targetHostId,
      createdAt: t.createdAt || t.updatedAt || new Date().toISOString(),
      createdAtExplicit: Boolean(t.createdAt),
      updatedAt: t.updatedAt || t.createdAt || new Date().toISOString(),
      maxHlc: '',
    });
  }

  // Sort task & blob_ref ops deterministically by HLC ascending (preserving original index as tie-breaker)
  const indexedOps = ops
    .map((op, idx) => ({ op, idx }))
    .filter(
      item =>
        item.op &&
        (item.op.entityType === 'task' || item.op.entityType === 'blob_ref') &&
        item.op.entityKey,
    );

  indexedOps.sort((a, b) => {
    const ha = String(a.op.hlc || '');
    const hb = String(b.op.hlc || '');
    if (ha !== hb) return ha < hb ? -1 : 1;
    return a.idx - b.idx;
  });

  const fieldClocks = new Map<string, string>();
  const blobAttachmentsByTask = new Map<string, Map<string, MobileWidgetAttachment>>();

  for (const { op } of indexedOps) {
    const opHlc = String(op.hlc || '');
    const val = safeParseJson(op.valueJson);

    if (op.entityType === 'blob_ref') {
      const rec = val && typeof val === 'object' ? (val as Record<string, unknown>) : null;
      const rawTaskKey =
        (rec && typeof rec.taskSyncKey === 'string' && rec.taskSyncKey.trim()) || op.entityKey;
      const taskSyncKey = resolveKey(rawTaskKey);
      if (!taskSyncKey) continue;
      if (tombstones.has(taskSyncKey)) {
        const tbHlc = tombstones.get(taskSyncKey)!;
        if (!tbHlc || !opHlc || tbHlc >= opHlc) {
          continue;
        }
      }
      const field = String(op.field || '');
      const attId = String(
        (rec && typeof rec.id === 'string' ? rec.id : '') ||
          (field.startsWith('att:') ? field.slice('att:'.length) : field),
      ).trim();
      if (!attId) continue;

      const blobClockKey = `blob_ref\0${taskSyncKey}\0${attId}`;
      const prevBlobClock = fieldClocks.get(blobClockKey);
      if (prevBlobClock && opHlc && opHlc < prevBlobClock) {
        continue;
      }
      if (opHlc) {
        fieldClocks.set(blobClockKey, opHlc);
      }

      let attMap = blobAttachmentsByTask.get(taskSyncKey);
      if (!attMap) {
        attMap = new Map<string, MobileWidgetAttachment>();
        blobAttachmentsByTask.set(taskSyncKey, attMap);
      }
      if (op.opKind === 'remove') {
        attMap.delete(attId);
      } else {
        const name = String((rec && typeof rec.name === 'string' ? rec.name : '') || attId);
        const mimeType = rec && typeof rec.mimeType === 'string' ? rec.mimeType : undefined;
        const sha = rec && typeof rec.blobSha256 === 'string' ? rec.blobSha256.trim() : '';
        const sizeBytes =
          rec && typeof rec.sizeBytes === 'number' && Number.isFinite(rec.sizeBytes) ? rec.sizeBytes : undefined;
        attMap.set(attId, {
          id: attId,
          name,
          kind: inferAttachmentKind(name, mimeType),
          ...(mimeType ? { mimeType } : {}),
          ...(sha ? { target: `blob:${sha}` } : {}),
          ...(sizeBytes !== undefined ? { sizeBytes } : {}),
        });
      }
      continue;
    }

    const syncKey = resolveKey(op.entityKey);
    if (!syncKey) continue;
    if (op.field === 'deleted' || op.field === 'tombstone') continue;

    if (tombstones.has(syncKey)) {
      const tbHlc = tombstones.get(syncKey)!;
      if (!tbHlc || !opHlc || tbHlc >= opHlc) {
        continue;
      }
    }

    const clockKey = `${syncKey}\0${op.field}`;
    const prevClock = fieldClocks.get(clockKey);
    if (prevClock && opHlc && opHlc < prevClock) {
      continue;
    }
    if (opHlc) {
      fieldClocks.set(clockKey, opHlc);
    }

    const opIso = parseHlcTimeIso(opHlc) || (typeof op.createdAt === 'string' && op.createdAt ? op.createdAt : new Date().toISOString());

    let st = states.get(syncKey);
    if (!st) {
      st = {
        id: syncKey,
        syncKey,
        title: '',
        status: 'inbox',
        manuallyArchived: false,
        source: inferSourceFromSyncKey(syncKey),
        tags: new Set<string>(),
        priority: 0,
        pinned: false,
        hasCheckpoint: false,
        createdAt: opIso,
        createdAtExplicit: false,
        updatedAt: opIso,
        maxHlc: opHlc,
      };
      states.set(syncKey, st);
    }

    if (opHlc && (!st.maxHlc || opHlc > st.maxHlc)) {
      st.maxHlc = opHlc;
    }
    if (opIso > st.updatedAt) {
      st.updatedAt = opIso;
    }
    if (!st.createdAtExplicit && opIso < st.createdAt) {
      st.createdAt = opIso;
    }

    const field = String(op.field || '');

    if (field.startsWith('tags:item:')) {
      const tag = field.slice('tags:item:'.length);
      if (tag) {
        if (op.opKind === 'remove') {
          st.tags.delete(tag);
        } else {
          st.tags.add(tag);
        }
      }
      continue;
    }

    switch (field) {
      case 'title':
        if (typeof val === 'string') st.title = val;
        break;
      case 'description':
        if (typeof val === 'string') st.description = val || undefined;
        break;
      case 'priority':
        if (typeof val === 'number' && Number.isFinite(val)) st.priority = val;
        break;
      case 'source':
        if (typeof val === 'string' && val) st.source = val;
        break;
      case 'source_label':
      case 'sourceLabel':
        if (typeof val === 'string') st.sourceLabel = val || undefined;
        break;
      case 'source_status':
      case 'sourceStatus':
        if (typeof val === 'string') st.sourceStatus = val || undefined;
        break;
      case 'source_assignee':
      case 'sourceAssignee':
        if (typeof val === 'string') st.sourceAssignee = val || undefined;
        break;
      case 'lifecycle_bundle':
        if (val && typeof val === 'object') {
          const lb = val as Record<string, unknown>;
          const nextSt = typeof lb.st === 'string' ? lb.st : typeof lb.status === 'string' ? lb.status : '';
          if (nextSt) st.status = nextSt as TaskStatus;
          st.manuallyArchived = Boolean(lb.manuallyArchived);
        }
        break;
      case 'manually_archived':
      case 'manuallyArchived':
        st.manuallyArchived = Boolean(val);
        break;
      case 'status':
        if (typeof val === 'string' && val) st.status = val as TaskStatus;
        break;
      case 'summary':
      case 'latestSummary':
      case 'latest_summary':
        if (typeof val === 'string') st.latestSummary = val || undefined;
        break;
      case 'tags':
        if (Array.isArray(val)) {
          st.tags = new Set(val.map(String).filter(Boolean));
        }
        break;
      case 'start_at':
      case 'startAt':
        if (typeof val === 'string') st.startAt = val || undefined;
        break;
      case 'due_at':
      case 'dueAt':
      case 'due':
        if (typeof val === 'string') st.dueAt = val || undefined;
        break;
      case 'pinned':
        st.pinned = Boolean(val);
        break;
      case 'repo_label':
      case 'repoName':
      case 'repo':
        if (typeof val === 'string') st.repoName = val || undefined;
        break;
      case 'station_id':
      case 'stationId':
        if (typeof val === 'string') st.stationId = val || undefined;
        break;
      case 'model':
        if (typeof val === 'string') st.model = val || undefined;
        break;
      case 'active_checkpoint': {
        if (op.opKind === 'remove' || !val || typeof val !== 'object') {
          st.hasCheckpoint = false;
          st.checkpointId = undefined;
          st.checkpointTitle = undefined;
        } else {
          const cpPayload = val as {
            checkpoint?: { id?: string; title?: string; resolvedAt?: string | null } | null;
            resolved?: boolean;
            resolvedAt?: string | null;
            id?: string;
            title?: string;
          };
          const cpObj =
            cpPayload.checkpoint && typeof cpPayload.checkpoint === 'object' ? cpPayload.checkpoint : cpPayload;
          const isResolved = Boolean(cpPayload.resolved || cpPayload.resolvedAt || cpObj?.resolvedAt);
          const cpId = typeof cpObj?.id === 'string' ? cpObj.id.trim() : '';
          const cpTitle = typeof cpObj?.title === 'string' ? cpObj.title.trim() : '';
          if (isResolved || (!cpId && !cpTitle)) {
            st.hasCheckpoint = false;
            st.checkpointId = undefined;
            st.checkpointTitle = undefined;
          } else {
            st.hasCheckpoint = true;
            st.checkpointId = cpId || undefined;
            st.checkpointTitle = cpTitle || undefined;
          }
        }
        break;
      }
      case 'source_media':
      case 'sourceMedia':
        if (Array.isArray(val)) {
          st.sourceMediaAttachments = val
            .filter((sm): sm is Record<string, unknown> => Boolean(sm && typeof sm === 'object'))
            .map((sm): MobileWidgetAttachment => {
              const id = String(sm.id || '').trim();
              const name = String(sm.name || id || '附件');
              const mimeType = typeof sm.mimeType === 'string' ? sm.mimeType : '';
              const kind = inferAttachmentKind(name, mimeType, typeof sm.kind === 'string' ? sm.kind : '');
              const localPath = typeof sm.localPath === 'string' ? sm.localPath.trim() : '';
              const remoteUrl = typeof sm.remoteUrl === 'string' ? sm.remoteUrl.trim() : '';
              const target = localPath || remoteUrl || (id ? `source-media:${id}` : '');
              let previewUrl = typeof sm.previewUrl === 'string' ? sm.previewUrl.trim() : '';
              if (!previewUrl && kind === 'image' && /^https?:\/\//i.test(remoteUrl)) {
                previewUrl = remoteUrl;
              }
              if (previewUrl.length > 180000) previewUrl = '';
              const sizeBytes =
                typeof sm.sizeBytes === 'number' && Number.isFinite(sm.sizeBytes) ? sm.sizeBytes : undefined;
              return {
                id,
                name,
                kind,
                ...(mimeType ? { mimeType } : {}),
                ...(target ? { target } : {}),
                ...(previewUrl ? { previewUrl } : {}),
                ...(sizeBytes !== undefined ? { sizeBytes } : {}),
              };
            });
        } else if (val === null) {
          st.sourceMediaAttachments = [];
        }
        break;
      case 'split_children':
      case 'splitChildren':
        if (Array.isArray(val)) {
          st.splitCount = val.length;
        } else if (val === null) {
          st.splitCount = 0;
        }
        break;
      case 'split_reviewed':
      case 'splitReviewed':
        st.splitReviewed = Boolean(val);
        break;
      case 'release':
        if (val && typeof val === 'object') {
          const rel = val as {
            stage?: string;
            deployMode?: string;
            pipelineSteps?: Array<{ id?: string; title?: string; status?: string }>;
          };
          st.releaseStage = typeof rel.stage === 'string' && rel.stage.trim() ? rel.stage.trim() : undefined;
          st.releaseDeployMode =
            typeof rel.deployMode === 'string' && rel.deployMode.trim() ? rel.deployMode.trim() : undefined;
          const waitingStep = Array.isArray(rel.pipelineSteps)
            ? rel.pipelineSteps.find(step => step && step.status === 'waiting_gate')
            : undefined;
          st.waitingGateStepId =
            typeof waitingStep?.id === 'string' && waitingStep.id.trim() ? waitingStep.id.trim() : undefined;
          st.waitingGateTitle =
            typeof waitingStep?.title === 'string' && waitingStep.title.trim() ? waitingStep.title.trim() : undefined;
        } else if (val === null) {
          st.releaseStage = undefined;
          st.releaseDeployMode = undefined;
          st.waitingGateStepId = undefined;
          st.waitingGateTitle = undefined;
        }
        break;
      case 'owner_host_id':
      case 'ownerHostId':
        if (typeof val === 'string') st.ownerHostId = val || undefined;
        break;
      case 'owner_host_name':
      case 'ownerHostName':
        if (typeof val === 'string') st.ownerHostName = val || undefined;
        break;
      case 'target_host_id':
      case 'targetHostId':
        if (typeof val === 'string') st.targetHostId = val || undefined;
        break;
      case 'created_at':
      case 'createdAt':
        if (typeof val === 'string' && val) {
          st.createdAt = val;
          st.createdAtExplicit = true;
        }
        break;
      default:
        // Forward-compatible: ignore unknown future task fields without error
        break;
    }
  }

  const out: MobileTaskSummary[] = [];
  for (const [syncKey, st] of states.entries()) {
    if (st.manuallyArchived) {
      continue;
    }
    if (tombstones.has(syncKey)) {
      const tbHlc = tombstones.get(syncKey)!;
      if (!tbHlc || !st.maxHlc || tbHlc >= st.maxHlc) {
        continue;
      }
    }
    const title = st.title.trim();
    if (!title) continue;

    const blobMap = blobAttachmentsByTask.get(syncKey);
    const hasOpAttachments = Boolean(blobMap || st.sourceMediaAttachments !== undefined);
    let attachments: MobileWidgetAttachment[] | undefined;
    if (hasOpAttachments) {
      const mergedAtts: MobileWidgetAttachment[] = [];
      const seenAttIds = new Set<string>();
      if (blobMap) {
        for (const a of blobMap.values()) {
          if (mergedAtts.length >= 10) break;
          if (a.id) seenAttIds.add(a.id);
          mergedAtts.push(a);
        }
      }
      if (st.sourceMediaAttachments) {
        for (const sm of st.sourceMediaAttachments) {
          if (mergedAtts.length >= 10) break;
          if (sm.id && seenAttIds.has(sm.id)) continue;
          if (sm.id) seenAttIds.add(sm.id);
          mergedAtts.push(sm);
        }
      }
      if (mergedAtts.length > 0) {
        attachments = mergedAtts;
      }
    } else if (st.baseAttachments && st.baseAttachments.length > 0) {
      attachments = st.baseAttachments;
    }

    out.push({
      id: st.id,
      syncKey: st.syncKey,
      title,
      description: st.description,
      ...(attachments ? { attachments } : {}),
      status: st.status,
      source: st.source,
      sourceLabel: st.sourceLabel,
      sourceStatus: st.sourceStatus,
      sourceAssignee: st.sourceAssignee,
      tags: st.tags.size > 0 ? Array.from(st.tags) : undefined,
      startAt: st.startAt,
      dueAt: st.dueAt,
      priority: st.priority,
      pinned: st.pinned,
      repoName: st.repoName,
      stationId: st.stationId,
      model: st.model,
      latestSummary: st.latestSummary,
      ...(st.hasCheckpoint
        ? {
            hasCheckpoint: true,
            ...(st.checkpointId ? { checkpointId: st.checkpointId } : {}),
            ...(st.checkpointTitle ? { checkpointTitle: st.checkpointTitle } : {}),
          }
        : {}),
      ...(typeof st.splitCount === 'number' && st.splitCount > 0 ? { splitCount: st.splitCount } : {}),
      ...(st.splitReviewed ? { splitReviewed: true } : {}),
      ...(st.releaseStage ? { releaseStage: st.releaseStage } : {}),
      ...(st.releaseDeployMode ? { releaseDeployMode: st.releaseDeployMode } : {}),
      ...(st.waitingGateStepId ? { waitingGateStepId: st.waitingGateStepId } : {}),
      ...(st.waitingGateTitle ? { waitingGateTitle: st.waitingGateTitle } : {}),
      ownerHostId: st.ownerHostId,
      ownerHostName: st.ownerHostName,
      targetHostId: st.targetHostId,
      updatedAt: st.updatedAt,
      createdAt: st.createdAt,
    });
  }

  out.sort((a, b) => String(b.updatedAt || '').localeCompare(String(a.updatedAt || '')));
  return out;
}

function parseChunkOps(plainText: string): MobileOfflineOpRecord[] {
  const trimmed = plainText.trim();
  if (!trimmed) return [];
  try {
    const parsed = JSON.parse(trimmed) as unknown;
    if (isOpChunkEnvelope(parsed)) {
      return parsed.ops;
    }
    if (parsed && typeof parsed === 'object') {
      const rec = parsed as Partial<MobileOfflineOpRecord>;
      if (rec.entityType && rec.entityKey && rec.field) {
        return [rec as MobileOfflineOpRecord];
      }
    }
    return [];
  } catch {
    // Fallback for legacy NDJSON op chunks
    const out: MobileOfflineOpRecord[] = [];
    const lines = trimmed
      .split(/\r?\n/)
      .map(s => s.trim())
      .filter(Boolean);
    for (const line of lines) {
      const parsed = JSON.parse(line) as unknown;
      if (isOpChunkEnvelope(parsed)) {
        out.push(...parsed.ops);
      } else if (parsed && typeof parsed === 'object') {
        const rec = parsed as Partial<MobileOfflineOpRecord>;
        if (rec.entityType && rec.entityKey && rec.field) {
          out.push(rec as MobileOfflineOpRecord);
        }
      }
    }
    return out;
  }
}

export interface OfflineMailboxClientOptions {
  config: OfflineMailboxConfig;
  devicePriv: Uint8Array;
  devicePub?: Uint8Array;
  devicePubB64?: string;
  fetchImpl?: typeof fetch;
}

export class OfflineMailboxClient {
  private readonly config: OfflineMailboxConfig;
  private readonly devicePriv: Uint8Array;
  private readonly devicePubB64: string;
  private readonly fetchFn: typeof fetch;
  private readonly masterKey: Uint8Array;
  private readonly subkeys: SyncEpochSubkeys;
  private readonly fallbackOpsKeys = new Map<number, Uint8Array>();
  private readonly ensuredWebdavDirs = new Set<string>();
  private clockOffsetMs = 0;
  private hlcCounter = 0;
  private lastHlcMs = 0;

  constructor(opts: OfflineMailboxClientOptions) {
    if (!opts.config?.enabled) {
      throw new Error('sync: offline mailbox is disabled');
    }
    if (!opts.config.spaceId || !opts.config.baseUrl || !opts.config.epochKeyB64 || !opts.config.mobileDeviceId) {
      throw new Error('sync: incomplete offline mailbox configuration');
    }
    this.config = {
      ...opts.config,
      baseUrl: opts.config.baseUrl.trim().replace(/\/+$/, ''),
      spaceId: opts.config.spaceId.trim(),
      mobileDeviceId: opts.config.mobileDeviceId.trim(),
    };
    this.devicePriv = opts.devicePriv;
    const pub = opts.devicePub || ed25519.getPublicKey(opts.devicePriv);
    this.devicePubB64 = opts.devicePubB64 || encodeB64Url(pub);
    this.fetchFn = opts.fetchImpl || fetch;
    const masterKey = decodeB64Url(this.config.epochKeyB64);
    this.masterKey = masterKey;
    this.subkeys = deriveEpochSubkeys(masterKey, this.config.spaceId, this.config.epoch);
  }

  public getSubkeys(): SyncEpochSubkeys {
    return this.subkeys;
  }

  private nowMs(): number {
    return Date.now() + this.clockOffsetMs;
  }

  /**
   * Advances the Hybrid Logical Clock monotonically.
   * When the 16-bit counter reaches 0xffff, increments `lastHlcMs += 1` and resets `hlcCounter = 0`
   * matching Go `internal/sync/hlc.go#Clock.Next`.
   */
  public nextHlc(nowMs?: number): string {
    const wall = Math.max(0, Math.floor(typeof nowMs === 'number' ? nowMs : this.nowMs()));
    if (wall > this.lastHlcMs) {
      this.lastHlcMs = wall;
      this.hlcCounter = 0;
    } else if (this.hlcCounter >= 0xffff) {
      this.lastHlcMs += 1;
      this.hlcCounter = 0;
    } else {
      this.hlcCounter += 1;
    }
    return formatHLC(this.lastHlcMs, this.hlcCounter, this.config.mobileDeviceId);
  }

  private relayObjectPath(objectKey: string): string {
    const clean = objectKey.replace(/^\/+/, '');
    const encoded = clean
      .split('/')
      .map(seg => encodeURIComponent(seg))
      .join('/');
    return `/v1/sync/spaces/${encodeURIComponent(this.config.spaceId)}/objects/${encoded}`;
  }

  private relayListPath(prefix?: string): string {
    const base = `/v1/sync/spaces/${encodeURIComponent(this.config.spaceId)}/objects`;
    const clean = String(prefix || '').trim().replace(/^\/+/, '');
    return clean ? `${base}?prefix=${encodeURIComponent(clean)}` : base;
  }

  private webdavObjectUrl(objectKey: string): string {
    const clean = objectKey.replace(/^\/+/, '');
    const encoded = clean
      .split('/')
      .map(seg => encodeURIComponent(seg))
      .join('/');
    return `${this.config.baseUrl}/spaces/${encodeURIComponent(this.config.spaceId)}/${encoded}`;
  }

  private async doRelaySigned(
    method: string,
    reqUri: string,
    body?: Uint8Array,
    extraHeaders?: Record<string, string>,
  ): Promise<Response> {
    const canonicalUri = canonicalSyncSignUri(reqUri);
    const fullUrl = `${this.config.baseUrl}${canonicalUri}`;
    for (let attempt = 0; attempt < 2; attempt++) {
      const tsMs = this.nowMs();
      const nonce = randomToken(12);
      // Always sign canonical request URI starting from /v1/sync/spaces/... (even when baseUrl has a subpath!)
      const sig = signRelaySyncRequest(this.devicePriv, method, canonicalUri, body, tsMs, nonce);
      const headers: Record<string, string> = {
        'X-StarHelm-Pub': this.devicePubB64,
        'X-StarHelm-Ts': String(tsMs),
        'X-StarHelm-Nonce': nonce,
        'X-StarHelm-Sig': sig,
        ...(extraHeaders || {}),
      };
      const res = await this.fetchFn(fullUrl, {
        method,
        headers,
        body: body && body.length > 0 ? (body as unknown as BodyInit) : undefined,
      });
      if (res.status === 401 && attempt === 0) {
        const clone = res.clone();
        const errBody = (await clone.json().catch(() => ({}))) as { code?: string; serverTimeMs?: number };
        if (errBody.code === 'clock_skew' && typeof errBody.serverTimeMs === 'number') {
          this.clockOffsetMs = errBody.serverTimeMs - Date.now();
          continue;
        }
      }
      return res;
    }
    throw new Error('sync: relay clock skew retry exhausted');
  }

  private webdavHeaders(extra?: Record<string, string>): Record<string, string> {
    const headers: Record<string, string> = { ...(extra || {}) };
    if (this.config.webdavUsername || this.config.webdavPassword) {
      headers.Authorization = encodeBasicAuth(
        this.config.webdavUsername || '',
        this.config.webdavPassword || '',
      );
    }
    return headers;
  }

  private webdavDirUrl(relDir: string): string {
    const clean = relDir.trim().replace(/^\/+|\/+$/g, '');
    const spaceSeg = encodeURIComponent(this.config.spaceId);
    if (!clean) {
      return `${this.config.baseUrl}/spaces/${spaceSeg}/`;
    }
    const encoded = clean
      .split('/')
      .filter(Boolean)
      .map(seg => encodeURIComponent(seg))
      .join('/');
    return `${this.config.baseUrl}/spaces/${spaceSeg}/${encoded}/`;
  }

  /**
   * Iteratively issues WebDAV `MKCOL` for each path segment under `spaces/<spaceId>/<relDir>`,
   * matching Go `internal/sync/mailbox/webdav.go#ensureDir`, caching ensured directories.
   */
  private async ensureWebdavDir(relDir: string): Promise<void> {
    const cleanRel = relDir.trim().replace(/^\/+|\/+$/g, '');
    const segments: string[] = ['spaces', this.config.spaceId];
    if (cleanRel) {
      for (const seg of cleanRel.split('/')) {
        if (seg) segments.push(seg);
      }
    }
    let cur = '';
    for (const seg of segments) {
      if (!seg) continue;
      cur = cur ? `${cur}/${seg}` : seg;
      if (this.ensuredWebdavDirs.has(cur)) {
        continue;
      }
      const encodedPath = cur
        .split('/')
        .map(part => encodeURIComponent(part))
        .join('/');
      const dirUrl = `${this.config.baseUrl}/${encodedPath}/`;
      const res = await this.fetchFn(dirUrl, {
        method: 'MKCOL',
        headers: this.webdavHeaders(),
      });
      if (
        res.status === 200 ||
        res.status === 201 ||
        res.status === 204 ||
        res.status === 301 ||
        res.status === 405
      ) {
        this.ensuredWebdavDirs.add(cur);
        continue;
      }
      throw new Error(`sync: webdav MKCOL "${cur}" failed (${res.status})`);
    }
  }

  private async webdavPropfindOnce(
    targetUrl: string,
    depth: 'infinity' | '1',
  ): Promise<{ status: number; ok: boolean; text: string }> {
    const res = await this.fetchFn(targetUrl, {
      method: 'PROPFIND',
      headers: this.webdavHeaders({
        Depth: depth,
        'Content-Type': 'application/xml; charset=utf-8',
      }),
      body: WEBDAV_PROPFIND_BODY,
    });
    const text = await res.text();
    return {
      status: res.status,
      ok: res.ok || res.status === 207,
      text,
    };
  }

  private parseWebdavMultistatus(
    xml: string,
    filterPrefix: string,
    currentDir: string,
  ): { files: MailboxObjectEntry[]; subdirs: string[] } {
    let basePath = `/spaces/${this.config.spaceId}/`;
    try {
      const parsed = new URL(this.config.baseUrl);
      const p = parsed.pathname.replace(/\/+$/, '');
      basePath = `${p}/spaces/${this.config.spaceId}/`;
    } catch {
      // Keep default marker
    }
    const fallbackMarker = `/spaces/${this.config.spaceId}/`;

    const files: MailboxObjectEntry[] = [];
    const subdirs: string[] = [];
    const responseRegex = /<(?:[a-zA-Z0-9_-]+:)?response\b[^>]*>([\s\S]*?)<\/(?:[a-zA-Z0-9_-]+:)?response>/gi;
    let rMatch: RegExpExecArray | null;
    while ((rMatch = responseRegex.exec(xml)) !== null) {
      const respXml = rMatch[1];
      const hrefMatch = /<(?:[a-zA-Z0-9_-]+:)?href\b[^>]*>([^<]+)<\/(?:[a-zA-Z0-9_-]+:)?href>/i.exec(respXml);
      if (!hrefMatch) continue;

      let hrefPath = decodeXmlEntities(hrefMatch[1].trim());
      if (/^https?:\/\//i.test(hrefPath)) {
        try {
          hrefPath = new URL(hrefPath).pathname;
        } catch {
          // Keep raw hrefPath
        }
      }
      try {
        hrefPath = decodeURIComponent(hrefPath);
      } catch {
        // Keep raw hrefPath if percent-encoding is malformed
      }

      let marker = basePath;
      let idx = hrefPath.indexOf(basePath);
      if (idx < 0 && fallbackMarker !== basePath) {
        marker = fallbackMarker;
        idx = hrefPath.indexOf(fallbackMarker);
      }
      if (idx < 0) continue;

      const rawRel = hrefPath.slice(idx + marker.length);
      const hasTrailingSlash = rawRel.endsWith('/');
      const relKey = rawRel.replace(/^\/+|\/+$/g, '');

      const propstatRegex = /<(?:[a-zA-Z0-9_-]+:)?propstat\b[^>]*>([\s\S]*?)<\/(?:[a-zA-Z0-9_-]+:)?propstat>/gi;
      let isDir = false;
      let size = 0;
      let etag: string | undefined;
      let updatedAt: string | undefined;
      let matchedPropstat = false;

      let psMatch: RegExpExecArray | null;
      while ((psMatch = propstatRegex.exec(respXml)) !== null) {
        matchedPropstat = true;
        const psBody = psMatch[1];
        const statusMatch = /<(?:[a-zA-Z0-9_-]+:)?status\b[^>]*>([^<]*)<\/(?:[a-zA-Z0-9_-]+:)?status>/i.exec(psBody);
        if (statusMatch && !statusMatch[1].includes('200')) {
          continue;
        }
        const rtMatch =
          /<(?:[a-zA-Z0-9_-]+:)?resourcetype\b([^>]*)>([\s\S]*?)<\/(?:[a-zA-Z0-9_-]+:)?resourcetype>/i.exec(psBody);
        if (rtMatch && !rtMatch[1].trimEnd().endsWith('/') && /<(?:[a-zA-Z0-9_-]+:)?collection\b/i.test(rtMatch[2])) {
          isDir = true;
        }
        const lenMatch =
          /<(?:[a-zA-Z0-9_-]+:)?getcontentlength\b[^>]*>\s*(\d+)\s*<\/(?:[a-zA-Z0-9_-]+:)?getcontentlength>/i.exec(
            psBody,
          );
        if (lenMatch) {
          const parsedLen = Number.parseInt(lenMatch[1], 10);
          if (Number.isFinite(parsedLen) && parsedLen >= 0) {
            size = parsedLen;
          }
        }
        const etagMatch = /<(?:[a-zA-Z0-9_-]+:)?getetag\b[^>]*>([^<]*)<\/(?:[a-zA-Z0-9_-]+:)?getetag>/i.exec(psBody);
        if (etagMatch) {
          const cleanEtag = decodeXmlEntities(etagMatch[1]).trim().replace(/^W\//i, '').replace(/^"|"$/g, '');
          if (cleanEtag) etag = cleanEtag;
        }
        const modMatch =
          /<(?:[a-zA-Z0-9_-]+:)?getlastmodified\b[^>]*>([^<]*)<\/(?:[a-zA-Z0-9_-]+:)?getlastmodified>/i.exec(psBody);
        if (modMatch) {
          const modStr = decodeXmlEntities(modMatch[1]).trim();
          if (modStr) updatedAt = modStr;
        }
      }
      if (!matchedPropstat) {
        const rtMatch =
          /<(?:[a-zA-Z0-9_-]+:)?resourcetype\b([^>]*)>([\s\S]*?)<\/(?:[a-zA-Z0-9_-]+:)?resourcetype>/i.exec(respXml);
        if (
          (rtMatch && !rtMatch[1].trimEnd().endsWith('/') && /<(?:[a-zA-Z0-9_-]+:)?collection\b/i.test(rtMatch[2])) ||
          hasTrailingSlash
        ) {
          isDir = true;
        }
      } else if (hasTrailingSlash) {
        isDir = true;
      }

      if (isDir) {
        if (relKey && relKey !== currentDir && (!filterPrefix || relKey.startsWith(filterPrefix))) {
          subdirs.push(relKey);
        }
        continue;
      }
      if (!relKey) continue;
      if (filterPrefix && !relKey.startsWith(filterPrefix)) continue;

      const entry: MailboxObjectEntry = { key: relKey, size };
      if (etag) entry.etag = etag;
      if (updatedAt) entry.updatedAt = updatedAt;
      files.push(entry);
    }

    return { files, subdirs };
  }

  public async listObjects(prefix = ''): Promise<MailboxObjectEntry[]> {
    if (this.config.mailboxKind === 'webdav') {
      const p = prefix.trim().replace(/^\/+|\/+$/g, '');
      const targetUrl = this.webdavDirUrl(p);
      const initial = await this.webdavPropfindOnce(targetUrl, 'infinity');
      if (initial.status === 404) {
        return [];
      }

      const out: MailboxObjectEntry[] = [];
      const seenFiles = new Set<string>();
      const pushFile = (entry: MailboxObjectEntry) => {
        if (!seenFiles.has(entry.key)) {
          seenFiles.add(entry.key);
          out.push(entry);
        }
      };

      if (initial.ok) {
        const { files } = this.parseWebdavMultistatus(initial.text, p, p);
        for (const f of files) {
          pushFile(f);
        }
      } else if (initial.status === 400 || initial.status === 403 || initial.status === 501) {
        // Fallback for WebDAV servers (e.g. Nextcloud/Nginx/Apache) that forbid Depth: infinity.
        const queue: string[] = [p];
        const visited = new Set<string>([p]);
        while (queue.length > 0 && visited.size <= WEBDAV_MAX_BFS_DIRS) {
          const curDir = queue.shift()!;
          const dirUrl = this.webdavDirUrl(curDir);
          const step = await this.webdavPropfindOnce(dirUrl, '1');
          if (step.status === 404) {
            continue;
          }
          if (!step.ok) {
            throw new Error(`sync: webdav list (depth=1) failed (${step.status})`);
          }
          const { files, subdirs } = this.parseWebdavMultistatus(step.text, p, curDir);
          for (const f of files) {
            pushFile(f);
          }
          for (const sd of subdirs) {
            if (!visited.has(sd) && visited.size < WEBDAV_MAX_BFS_DIRS) {
              visited.add(sd);
              queue.push(sd);
            }
          }
        }
      } else {
        throw new Error(`sync: webdav list failed (${initial.status})`);
      }

      out.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
      return out;
    }

    const reqUri = this.relayListPath(prefix);
    const res = await this.doRelaySigned('GET', reqUri);
    if (!res.ok) {
      throw new Error(`sync: relay list failed (${res.status})`);
    }
    const json = (await res.json()) as { objects?: MailboxObjectEntry[] };
    return Array.isArray(json.objects) ? json.objects : [];
  }

  public async getObject(objectKey: string): Promise<{ data: Uint8Array; etag: string }> {
    const clean = objectKey.replace(/^\/+/, '');
    const res =
      this.config.mailboxKind === 'webdav'
        ? await this.fetchFn(this.webdavObjectUrl(clean), {
            method: 'GET',
            headers: this.webdavHeaders(),
          })
        : await this.doRelaySigned('GET', this.relayObjectPath(clean));
    if (!res.ok) {
      throw new Error(`sync: get object "${clean}" failed (${res.status})`);
    }
    const buf = await res.arrayBuffer();
    const etag = (res.headers.get('etag') || '').replace(/^"|"$/g, '');
    return { data: new Uint8Array(buf), etag };
  }

  public decryptHostObject(hostId: string, objectKey: string, ciphertext: Uint8Array): Uint8Array {
    let primaryErr: unknown;
    try {
      return decryptSyncObject(
        this.subkeys.opsKey,
        this.config.spaceId,
        this.config.epoch,
        hostId,
        objectKey,
        ciphertext,
      );
    } catch (err) {
      primaryErr = err;
    }
    if (this.masterKey.length === 32 && this.config.epoch > 1) {
      const minEpoch = Math.max(1, this.config.epoch - 8);
      for (let ep = this.config.epoch - 1; ep >= minEpoch; ep--) {
        let opsKey = this.fallbackOpsKeys.get(ep);
        if (!opsKey) {
          opsKey = deriveEpochSubkeys(this.masterKey, this.config.spaceId, ep).opsKey;
          this.fallbackOpsKeys.set(ep, opsKey);
        }
        try {
          return decryptSyncObject(opsKey, this.config.spaceId, ep, hostId, objectKey, ciphertext);
        } catch {
          // Try earlier same-key epoch
        }
      }
    }
    throw primaryErr instanceof Error
      ? primaryErr
      : new Error(`sync: decrypt host object "${objectKey}" failed at epoch ${this.config.epoch}`);
  }

  /**
   * Low-level upload strictly restricted to `hosts/<mobileDeviceId>/ops/*.enc`.
   * Rejects `group.json`, `leases/`, or any foreign host prefix before issuing any network request.
   */
  public async putMobileObject(objectKey: string, encryptedPayload: Uint8Array): Promise<string> {
    const safeKey = assertMobileWritableKey(this.config.mobileDeviceId, objectKey);
    if (this.config.mailboxKind === 'webdav') {
      const lastSlash = safeKey.lastIndexOf('/');
      const parentDir = lastSlash > 0 ? safeKey.slice(0, lastSlash) : '';
      await this.ensureWebdavDir(parentDir);
    }
    const res =
      this.config.mailboxKind === 'webdav'
        ? await this.fetchFn(this.webdavObjectUrl(safeKey), {
            method: 'PUT',
            headers: this.webdavHeaders({ 'Content-Type': 'application/octet-stream' }),
            body: encryptedPayload as unknown as BodyInit,
          })
        : await this.doRelaySigned('PUT', this.relayObjectPath(safeKey), encryptedPayload, {
            'Content-Type': 'application/octet-stream',
          });
    if (!res.ok) {
      throw new Error(`sync: put mobile op "${safeKey}" failed (${res.status})`);
    }
    return (res.headers.get('etag') || '').replace(/^"|"$/g, '');
  }

  /**
   * Reads latest encrypted host snapshots (`OpChunkEnvelope{kind: "snapshot"}` or legacy `{tasks: [...]}`)
   * and tails incremental `ops/*.enc` chunks across ALL hosts in the space, replaying task ops and tombstones
   * into up-to-date `MobileTaskSummary[]` offline.
   */
  public async fetchSnapshotTasks(): Promise<OfflineMailboxSnapshotResult> {
    const entries = await this.listObjects('hosts/');
    const snapshotsByHost = new Map<string, string[]>();
    const opsByHost = new Map<string, string[]>();

    for (const e of entries) {
      const key = String(e.key || '').replace(/^\/+/, '');
      const hostId = extractHostIdFromKey(key);
      if (!hostId) continue;
      if (key.startsWith(`hosts/${hostId}/snapshots/snap_`) && key.endsWith('.enc')) {
        const list = snapshotsByHost.get(hostId) || [];
        if (!list.includes(key)) {
          list.push(key);
        }
        snapshotsByHost.set(hostId, list);
      } else if (key.startsWith(`hosts/${hostId}/ops/`) && key.endsWith('.enc')) {
        const list = opsByHost.get(hostId) || [];
        if (!list.includes(key)) {
          list.push(key);
        }
        opsByHost.set(hostId, list);
      }
    }

    const legacyMerged = new Map<string, MobileTaskSummary>();
    const collectedOps: MobileOfflineOpRecord[] = [];
    const snapshotKeys: string[] = [];

    for (const [hostId, snapKeys] of snapshotsByHost.entries()) {
      if (snapKeys.length === 0) continue;
      snapKeys.sort();
      const latestGen = snapshotGenerationKey(snapKeys[snapKeys.length - 1]);
      for (const snapKey of snapKeys) {
        if (snapshotGenerationKey(snapKey) !== latestGen) {
          continue;
        }
        try {
          const { data } = await this.getObject(snapKey);
          const plainBytes = await maybeGunzip(this.decryptHostObject(hostId, snapKey, data));
          const parsed = JSON.parse(bytesToUtf8(plainBytes)) as unknown;
          if (isOpChunkEnvelope(parsed)) {
            collectedOps.push(...parsed.ops);
            snapshotKeys.push(snapKey);
          } else {
            const tasks = normalizeSnapshotTasks(parsed);
            snapshotKeys.push(snapKey);
            for (const t of tasks) {
              const mergeKey = t.syncKey || t.id;
              const prev = legacyMerged.get(mergeKey);
              if (!prev || String(t.updatedAt || '') >= String(prev.updatedAt || '')) {
                legacyMerged.set(mergeKey, t);
              }
            }
          }
        } catch {
          // Ignore unreadable or mismatched-epoch snapshot from another host
        }
      }
    }

    for (const [hostId, opKeys] of opsByHost.entries()) {
      opKeys.sort();
      for (const opKey of opKeys) {
        try {
          const { data } = await this.getObject(opKey);
          const plainBytes = await maybeGunzip(this.decryptHostObject(hostId, opKey, data));
          const ops = parseChunkOps(bytesToUtf8(plainBytes));
          if (ops.length > 0) {
            collectedOps.push(...ops);
          }
        } catch {
          // Ignore unreadable or mismatched-epoch op chunk
        }
      }
    }

    const tasks = replaySyncOpsToTasks(collectedOps, Array.from(legacyMerged.values()));
    return {
      tasks,
      snapshotKeys,
      fetchedAt: Date.now(),
    };
  }

  /**
   * Backwards-compatible alias for `fetchSnapshotTasks()`.
   */
  public async fetchLatestTasksFromSnapshots(): Promise<OfflineMailboxSnapshotResult> {
    return this.fetchSnapshotTasks();
  }

  /**
   * Appends a batch of Go-compatible `SyncOp` records inside a single `OpChunkEnvelope{kind: "ops"}`
   * strictly under `hosts/<mobileDeviceId>/ops/<ts>_<rand>.enc`.
   */
  public async appendMobileOps(
    inputs: MobileOfflineOpInput[],
    nowMsOverride?: number,
  ): Promise<{
    objectKey: string;
    opIds: string[];
    hlc: string;
    etag: string;
    envelope: OpChunkEnvelope;
  }> {
    if (!Array.isArray(inputs) || inputs.length === 0) {
      throw new Error('sync: appendMobileOps requires at least one op');
    }
    const baseNowMs = typeof nowMsOverride === 'number' ? nowMsOverride : this.nowMs();
    const ops: MobileOfflineOpRecord[] = [];
    let lastHlc = '';

    for (const input of inputs) {
      const opNowMs = typeof input.nowMs === 'number' ? input.nowMs : baseNowMs;
      const hlc = this.nextHlc(opNowMs);
      lastHlc = hlc;
      const opId = `mobop_${opNowMs}_${randomToken(6)}`;
      const entityKey = (input.entityKey || '').trim() || `local:mob_${opNowMs}_${randomToken(5)}`;
      ops.push({
        opId,
        hlc,
        hostId: this.config.mobileDeviceId,
        entityType: input.entityType || 'task',
        entityKey,
        field: input.field,
        opKind: input.opKind || 'set',
        valueJson: input.value === undefined ? 'null' : JSON.stringify(input.value),
        createdAt: new Date(opNowMs).toISOString(),
      });
    }

    const envelope: OpChunkEnvelope = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'ops',
      spaceId: this.config.spaceId,
      epoch: this.config.epoch,
      hostId: this.config.mobileDeviceId,
      createdAt: new Date(baseNowMs).toISOString(),
      ops,
    };

    const tsPad = String(Math.max(0, Math.floor(baseNowMs))).padStart(16, '0');
    const objectKey = assertMobileWritableKey(
      this.config.mobileDeviceId,
      `hosts/${this.config.mobileDeviceId}/ops/${tsPad}_${randomToken(4)}.enc`,
    );
    const rawJson = utf8ToBytes(JSON.stringify(envelope));
    const payloadBytes = await maybeGzip(rawJson);
    const encrypted = encryptSyncObject(
      this.subkeys.opsKey,
      this.config.spaceId,
      this.config.epoch,
      this.config.mobileDeviceId,
      objectKey,
      payloadBytes,
    );
    const etag = await this.putMobileObject(objectKey, encrypted);
    return {
      objectKey,
      opIds: ops.map(o => o.opId),
      hlc: lastHlc,
      etag,
      envelope,
    };
  }

  /**
   * Appends a single Go-compatible `SyncOp` wrapped in an `OpChunkEnvelope{kind: "ops"}`
   * strictly into `hosts/<mobileDeviceId>/ops/<ts>_<rand>.enc`.
   */
  public async appendMobileOp(input: MobileOfflineOpInput): Promise<{
    objectKey: string;
    opId: string;
    hlc: string;
    entityKey: string;
    etag: string;
  }> {
    const nowMs = typeof input.nowMs === 'number' ? input.nowMs : this.nowMs();
    const res = await this.appendMobileOps([input], nowMs);
    return {
      objectKey: res.objectKey,
      opId: res.opIds[0],
      hlc: res.hlc,
      entityKey: res.envelope.ops[0].entityKey,
      etag: res.etag,
    };
  }

  /**
   * Creates a new offline task using standard Go-compatible `SyncOp` fields
   * (`title`, `description`, `priority`, `source`, `lifecycle_bundle` with `st`, `created_at`,
   * plus optional `due_at`, `pinned`, `source_label`, `tags:item:*`) inside a single `OpChunkEnvelope{kind: "ops"}`.
   */
  public async quickCreateTaskOffline(input: MobileQuickCreateInput): Promise<{
    objectKey: string;
    entityKey: string;
    opIds: string[];
    hlc: string;
    etag: string;
    envelope: OpChunkEnvelope;
  }> {
    const title = String(input.title || '').trim();
    if (!title) {
      throw new Error('sync: quickCreateTaskOffline requires a non-empty title');
    }
    const nowMs = typeof input.nowMs === 'number' ? input.nowMs : this.nowMs();
    const safeClientReq = String(input.clientRequestId || '')
      .trim()
      .replace(/[^A-Za-z0-9._-]/g, '');
    const entityKey =
      (input.entityKey || '').trim() ||
      (safeClientReq ? `local:mob_${safeClientReq}` : `local:mob_${nowMs}_${randomToken(5)}`);
    const createdAtIso = new Date(nowMs).toISOString();
    const status: TaskStatus = input.status || 'inbox';

    const ops: MobileOfflineOpInput[] = [
      { entityType: 'task', entityKey, field: 'title', opKind: 'set', value: title, nowMs },
      {
        entityType: 'task',
        entityKey,
        field: 'description',
        opKind: 'set',
        value: typeof input.description === 'string' ? input.description : '',
        nowMs,
      },
      {
        entityType: 'task',
        entityKey,
        field: 'priority',
        opKind: 'set',
        value: typeof input.priority === 'number' && Number.isFinite(input.priority) ? input.priority : 0,
        nowMs,
      },
      { entityType: 'task', entityKey, field: 'source', opKind: 'set', value: 'local', nowMs },
      {
        entityType: 'task',
        entityKey,
        field: 'lifecycle_bundle',
        opKind: 'set',
        value: { st: status },
        nowMs,
      },
      { entityType: 'task', entityKey, field: 'created_at', opKind: 'set', value: createdAtIso, nowMs },
    ];

    if (typeof input.startAt === 'string' && input.startAt.trim()) {
      ops.push({ entityType: 'task', entityKey, field: 'start_at', opKind: 'set', value: input.startAt.trim(), nowMs });
    }
    if (typeof input.dueAt === 'string' && input.dueAt.trim()) {
      ops.push({ entityType: 'task', entityKey, field: 'due_at', opKind: 'set', value: input.dueAt.trim(), nowMs });
    }
    if (typeof input.pinned === 'boolean') {
      ops.push({ entityType: 'task', entityKey, field: 'pinned', opKind: 'set', value: input.pinned, nowMs });
    }
    if (typeof input.sourceLabel === 'string' && input.sourceLabel.trim()) {
      ops.push({
        entityType: 'task',
        entityKey,
        field: 'source_label',
        opKind: 'set',
        value: input.sourceLabel.trim(),
        nowMs,
      });
    }
    if (Array.isArray(input.tags)) {
      for (const rawTag of input.tags) {
        const tag = String(rawTag || '').trim();
        if (tag) {
          ops.push({ entityType: 'task', entityKey, field: `tags:item:${tag}`, opKind: 'add', value: tag, nowMs });
        }
      }
    }

    const res = await this.appendMobileOps(ops, nowMs);
    return {
      objectKey: res.objectKey,
      entityKey,
      opIds: res.opIds,
      hlc: res.hlc,
      etag: res.etag,
      envelope: res.envelope,
    };
  }
}
