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
import type {
  AutomationRule,
  AutomationRun,
  MobilePeerRepoEntry,
  MobilePeerStationInfo,
  MobileSpacePeer,
  MobileTaskSummary,
  MobileWidgetAttachment,
  OfflineMailboxConfig,
  RouteCandidateInput,
  TaskStatus,
  TaskStep,
} from '../types.ts';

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

export interface MailboxSnapshotCursorCache {
  snapshotKeys: string[];
  appliedOpKeys: string[];
  ops: MobileOfflineOpRecord[];
  legacyTasks?: MobileTaskSummary[];
  legacyMemberAliases?: Record<string, string>;
  updatedAt: number;
}

export interface FetchSnapshotTasksOptions {
  concurrency?: number;
  skewMarginMs?: number;
  cache?: MailboxSnapshotCursorCache | null;
  onCacheUpdate?: (nextCache: MailboxSnapshotCursorCache) => void | Promise<void>;
}

export interface OfflineMailboxSnapshotResult {
  tasks: MobileTaskSummary[];
  memberAliases?: Record<string, string>;
  snapshotKeys: string[];
  appliedOpKeys?: string[];
  skippedPreSnapshotOps?: number;
  fetchedAt: number;
}

const DEFAULT_MAILBOX_FETCH_CONCURRENCY = 6;
const DEFAULT_SNAPSHOT_OP_SKEW_MARGIN_MS = 5 * 60 * 1000;
const EPOCH_MS_MIN = 946_684_800_000; // 2000-01-01T00:00:00Z
const EPOCH_MS_MAX = 4_102_444_800_000; // 2100-01-01T00:00:00Z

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
 * Encrypts a content-addressed blob matching Go `internal/sync/engine.go#UploadBlob`:
 * AES-256-GCM `[12-byte nonce][ciphertext + 16-byte tag]` with `AAD = ${spaceId}|blob|${sha256Hex}`.
 */
export function encryptSyncBlob(
  blobKey: Uint8Array,
  spaceId: string,
  sha256Hex: string,
  plaintext: Uint8Array,
  nonceOverride?: Uint8Array,
): Uint8Array {
  const cleanSha = String(sha256Hex || '').trim().toLowerCase();
  const nonce = nonceOverride ? new Uint8Array(nonceOverride) : randomBytes(12);
  if (nonce.length !== 12) {
    throw new Error(`sync: AES-GCM nonce must be 12 bytes, got ${nonce.length}`);
  }
  const aad = utf8ToBytes(`${spaceId}|blob|${cleanSha}`);
  const sealed = gcm(blobKey, nonce, aad).encrypt(plaintext);
  return concatBytes(nonce, sealed);
}

/**
 * Decrypts a content-addressed blob matching Go `internal/sync/engine.go#DownloadBlob`:
 * AES-256-GCM `[12-byte nonce][ciphertext + 16-byte tag]` with `AAD = ${spaceId}|blob|${sha256Hex}`.
 */
export function decryptSyncBlob(
  blobKey: Uint8Array,
  spaceId: string,
  sha256Hex: string,
  ciphertext: Uint8Array,
): Uint8Array {
  if (ciphertext.length < 12 + 16) {
    throw new Error('sync: ciphertext too short');
  }
  const cleanSha = String(sha256Hex || '').trim().toLowerCase();
  const nonce = ciphertext.subarray(0, 12);
  const body = ciphertext.subarray(12);
  const aad = utf8ToBytes(`${spaceId}|blob|${cleanSha}`);
  return gcm(blobKey, nonce, aad).decrypt(body);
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
  fast: Int32Array; // 9-bit primary lookup table: (sym << 5) | len, 0 => length > 9
}

const HUFF_FAST_BITS = 9;
const HUFF_FAST_SIZE = 1 << HUFF_FAST_BITS; // 512
const HUFF_FAST_MASK = HUFF_FAST_SIZE - 1;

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
  const nextCode = new Int32Array(16);
  let total = 0;
  let code = 0;
  for (let len = 1; len <= 15; len++) {
    offsets[len] = total;
    total += counts[len];
    code = (code + counts[len - 1]) << 1;
    nextCode[len] = code;
  }
  const symbols = new Int32Array(total);
  const fast = new Int32Array(HUFF_FAST_SIZE);
  for (let sym = 0; sym < numSymbols; sym++) {
    const len = lengths[sym];
    if (len > 0) {
      symbols[offsets[len]++] = sym;
      const c = nextCode[len]++;
      if (len <= HUFF_FAST_BITS) {
        let rev = 0;
        let tmp = c;
        for (let b = 0; b < len; b++) {
          rev = (rev << 1) | (tmp & 1);
          tmp >>>= 1;
        }
        const entry = (sym << 5) | len;
        const step = 1 << len;
        for (let idx = rev; idx < HUFF_FAST_SIZE; idx += step) {
          fast[idx] = entry;
        }
      }
    }
  }
  return { counts, symbols, fast };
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
export function gunzipPure(data: Uint8Array, maxBytes = MAX_INFLATE_BYTES): Uint8Array {
  if (data.length < 18 || data[0] !== 0x1f || data[1] !== 0x8b) {
    throw new Error('sync: invalid gzip magic bytes');
  }
  const limit = Math.max(1, Math.min(MAX_INFLATE_BYTES, Math.floor(maxBytes)));

  let out = new Uint8Array(Math.min(limit, Math.max(256, data.length * 4)));
  let outLen = 0;

  const ensureCapacity = (extra: number) => {
    const needed = outLen + extra;
    if (needed > limit) {
      throw new Error('sync: gzip payload exceeds maximum allowed size');
    }
    if (needed <= out.length) return;
    let nextCap = out.length;
    while (nextCap < needed) {
      nextCap = Math.min(limit, nextCap * 2);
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
      while (bitCnt <= 16 && bytePos < data.length) {
        bitBuf |= data[bytePos++] << bitCnt;
        bitCnt += 8;
      }
      const entry = table.fast[bitBuf & HUFF_FAST_MASK];
      if (entry !== 0) {
        const len = entry & 31;
        if (bitCnt < len) {
          throw new Error('sync: unexpected EOF in deflate stream');
        }
        bitBuf >>>= len;
        bitCnt -= len;
        return entry >>> 5;
      }
      let code = 0;
      let first = 0;
      let index = 0;
      for (let len = 1; len <= 15; len++) {
        if (bitCnt === 0) {
          if (bytePos >= data.length) {
            throw new Error('sync: unexpected EOF in deflate stream');
          }
          bitBuf = data[bytePos++];
          bitCnt = 8;
        }
        code |= bitBuf & 1;
        bitBuf >>>= 1;
        bitCnt--;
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

        const litFast = litTable.fast;
        const distFast = distTable.fast;
        const dataLen = data.length;
        for (;;) {
          while (bitCnt <= 16 && bytePos < dataLen) {
            bitBuf |= data[bytePos++] << bitCnt;
            bitCnt += 8;
          }
          const litEntry = litFast[bitBuf & HUFF_FAST_MASK];
          let sym: number;
          if (litEntry !== 0) {
            const len = litEntry & 31;
            if (bitCnt < len) {
              throw new Error('sync: unexpected EOF in deflate stream');
            }
            bitBuf >>>= len;
            bitCnt -= len;
            sym = litEntry >>> 5;
          } else {
            sym = decodeSym(litTable);
          }

          if (sym < 256) {
            if (outLen >= out.length) ensureCapacity(1);
            out[outLen++] = sym;
          } else if (sym === 256) {
            break;
          } else if (sym <= 285) {
            const lenIdx = sym - 257;
            const lenExtra = LEN_EXTRA[lenIdx];
            const length = LEN_BASE[lenIdx] + (lenExtra ? readBits(lenExtra) : 0);

            while (bitCnt <= 16 && bytePos < dataLen) {
              bitBuf |= data[bytePos++] << bitCnt;
              bitCnt += 8;
            }
            const distEntry = distFast[bitBuf & HUFF_FAST_MASK];
            let distSym: number;
            if (distEntry !== 0) {
              const dlen = distEntry & 31;
              if (bitCnt < dlen) {
                throw new Error('sync: unexpected EOF in deflate stream');
              }
              bitBuf >>>= dlen;
              bitCnt -= dlen;
              distSym = distEntry >>> 5;
            } else {
              distSym = decodeSym(distTable);
            }
            if (distSym > 29) {
              throw new Error(`sync: invalid deflate distance symbol ${distSym}`);
            }
            const distExtra = DIST_EXTRA[distSym];
            const dist = DIST_BASE[distSym] + (distExtra ? readBits(distExtra) : 0);
            if (dist > outLen) {
              throw new Error('sync: invalid deflate back-reference distance');
            }
            if (outLen + length > out.length) ensureCapacity(length);
            if (dist >= length) {
              out.copyWithin(outLen, outLen - dist, outLen - dist + length);
              outLen += length;
            } else if (dist === 1) {
              out.fill(out[outLen - 1], outLen, outLen + length);
              outLen += length;
            } else {
              let src = outLen - dist;
              const end = outLen + length;
              while (outLen < end) {
                out[outLen++] = out[src++];
              }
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
export async function maybeGunzip(data: Uint8Array, maxBytes = MAX_INFLATE_BYTES): Promise<Uint8Array> {
  if (data.length < 2 || data[0] !== 0x1f || data[1] !== 0x8b) {
    return data;
  }
  const limit = Math.max(1, Math.min(MAX_INFLATE_BYTES, Math.floor(maxBytes)));
  const g = globalThis as unknown as {
    DecompressionStream?: new (fmt: string) => TransformStream<Uint8Array, Uint8Array>;
    Blob?: typeof Blob;
    Response?: typeof Response;
  };
  if (
    limit >= MAX_INFLATE_BYTES &&
    typeof g.DecompressionStream === 'function' &&
    typeof g.Blob === 'function' &&
    typeof g.Response === 'function'
  ) {
    try {
      const stream = new g.Blob([data as BlobPart]).stream().pipeThrough(new g.DecompressionStream('gzip'));
      const buf = await new g.Response(stream).arrayBuffer();
      const out = new Uint8Array(buf);
      if (out.length > limit) {
        throw new Error('sync: gzip payload exceeds maximum allowed size');
      }
      return out;
    } catch (err) {
      if (err instanceof Error && err.message.includes('exceeds maximum allowed size')) {
        throw err;
      }
      // Fall through to pure-JS inflate
    }
  }
  return gunzipPure(data, limit);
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

export interface ParsedSnapshotKey {
  genKey: string;
  partIdx: number;
  totalParts: number;
  hasTotal: boolean;
}

export interface SelectedSnapshotGeneration {
  latestGen: string;
  latestParts: string[];
  latestKey: string;
}

/**
 * Parses a snapshot object key mirroring Go `internal/sync/engine.go#parseSnapshotKey`:
 * - New multi-part format: `..._pNNNofMMM.enc` -> `{ genKey, partIdx, totalParts, hasTotal: true }`
 * - Legacy multi-part format: `..._pNNN.enc` -> `{ genKey, partIdx, totalParts: 0, hasTotal: false }`
 * - Single-part format: `snap_<hlc>.enc` -> `{ genKey, partIdx: 0, totalParts: 1, hasTotal: false }`
 */
export function parseSnapshotKey(objKey: string): ParsedSnapshotKey {
  const base = objKey.endsWith('.enc') ? objKey.slice(0, -4) : objKey;
  const idx = base.lastIndexOf('_p');
  if (idx > 0) {
    const suffix = base.slice(idx + 2);
    const ofIdx = suffix.indexOf('of');
    if (ofIdx > 0) {
      const pStr = suffix.slice(0, ofIdx);
      const tStr = suffix.slice(ofIdx + 2);
      if (/^[0-9]+$/.test(pStr) && /^[0-9]+$/.test(tStr)) {
        const pVal = Number.parseInt(pStr, 10);
        const tVal = Number.parseInt(tStr, 10);
        if (Number.isFinite(pVal) && Number.isFinite(tVal) && pVal >= 0 && tVal > 0 && pVal < tVal) {
          return { genKey: base.slice(0, idx), partIdx: pVal, totalParts: tVal, hasTotal: true };
        }
      }
    }
    if (suffix.length > 0 && /^[0-9]+$/.test(suffix)) {
      const pVal = Number.parseInt(suffix, 10);
      return { genKey: base.slice(0, idx), partIdx: pVal, totalParts: 0, hasTotal: false };
    }
  }
  return { genKey: base, partIdx: 0, totalParts: 1, hasTotal: false };
}

/**
 * Extracts the logical snapshot generation key matching Go `internal/sync/engine.go#snapshotGenerationKey`:
 * strips trailing `.enc` and any `_pNNNofMMM` or `_pNNN` part suffix.
 */
export function snapshotGenerationKey(key: string): string {
  return parseSnapshotKey(key).genKey;
}

/**
 * Groups snapshot keys by generation, discards incomplete multi-part generations (where keys encode
 * `_pNNNofMMM` and any part `0..MMM-1` is missing or totals conflict), and returns the newest complete
 * generation key, its part keys ordered ascending by `partIdx`, and the canonical latest key.
 * Legacy keys without `ofMMM` (single-part `snap_<hlc>.enc` or legacy `_p000.enc`) are treated as complete.
 */
export function selectLatestCompleteSnapshotGen(snapKeys: string[]): SelectedSnapshotGeneration {
  if (!Array.isArray(snapKeys) || snapKeys.length === 0) {
    return { latestGen: '', latestParts: [], latestKey: '' };
  }
  type PartInfo = ParsedSnapshotKey & { key: string };
  const byGen = new Map<string, PartInfo[]>();
  const genOrder: string[] = [];
  const seenKeys = new Set<string>();
  for (const sk of snapKeys) {
    if (!sk || seenKeys.has(sk)) continue;
    seenKeys.add(sk);
    const parsed = parseSnapshotKey(sk);
    let items = byGen.get(parsed.genKey);
    if (!items) {
      items = [];
      byGen.set(parsed.genKey, items);
      genOrder.push(parsed.genKey);
    }
    items.push({ ...parsed, key: sk });
  }
  genOrder.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));

  for (let i = genOrder.length - 1; i >= 0; i--) {
    const gen = genOrder[i];
    const items = byGen.get(gen)!;
    let hasDeclaredTotal = false;
    let expectedTotal = 0;
    let consistent = true;
    const present = new Set<number>();
    for (const it of items) {
      if (it.hasTotal) {
        hasDeclaredTotal = true;
        if (expectedTotal === 0) {
          expectedTotal = it.totalParts;
        } else if (it.totalParts !== expectedTotal) {
          consistent = false;
          break;
        }
        present.add(it.partIdx);
      }
    }
    if (hasDeclaredTotal) {
      if (!consistent || expectedTotal <= 0 || present.size !== expectedTotal) {
        continue;
      }
      let complete = true;
      for (let p = 0; p < expectedTotal; p++) {
        if (!present.has(p)) {
          complete = false;
          break;
        }
      }
      if (!complete) {
        continue;
      }
    }
    items.sort((a, b) => {
      if (a.partIdx !== b.partIdx) return a.partIdx - b.partIdx;
      return a.key < b.key ? -1 : a.key > b.key ? 1 : 0;
    });
    const latestParts = items.map(it => it.key);
    return {
      latestGen: gen,
      latestParts,
      latestKey: latestParts[latestParts.length - 1] || '',
    };
  }
  return { latestGen: '', latestParts: [], latestKey: '' };
}

function parseEpochMsToken(token: string): number | null {
  const clean = token.trim();
  if (!clean) return null;
  if (/^[0-9]+$/.test(clean)) {
    const dec = Number.parseInt(clean, 10);
    if (Number.isFinite(dec) && dec >= EPOCH_MS_MIN && dec <= EPOCH_MS_MAX) {
      return dec;
    }
  }
  if (/^[0-9a-fA-F]+$/.test(clean)) {
    const hex = Number.parseInt(clean, 16);
    if (Number.isFinite(hex) && hex >= EPOCH_MS_MIN && hex <= EPOCH_MS_MAX) {
      return hex;
    }
  }
  return null;
}

/**
 * Extracts the millisecond timestamp prefix from a host snapshot key
 * (`hosts/<hostId>/snapshots/snap_<hlc|ms>[_pNNN[ofMMM]].enc`) or op chunk key
 * (`hosts/<hostId>/ops/<hexMs|decMs>_<rest>.enc`). Returns `null` when unrecognized.
 */
export function extractMailboxObjectTimestampMs(objectKey: string): number | null {
  const clean = String(objectKey || '').replace(/^\/+/, '');
  const snapIdx = clean.indexOf('/snapshots/snap_');
  if (snapIdx >= 0) {
    const gen = snapshotGenerationKey(clean.slice(snapIdx + '/snapshots/snap_'.length));
    const sepIdx = gen.search(/[-_.]/);
    const token = sepIdx > 0 ? gen.slice(0, sepIdx) : gen;
    return parseEpochMsToken(token);
  }
  const opsIdx = clean.indexOf('/ops/');
  if (opsIdx >= 0) {
    const rest = clean.slice(opsIdx + '/ops/'.length).replace(/\.enc$/, '');
    const sepIdx = rest.search(/[-_.]/);
    const token = sepIdx > 0 ? rest.slice(0, sepIdx) : rest;
    return parseEpochMsToken(token);
  }
  return null;
}

async function mapWithConcurrency<T, R>(
  items: readonly T[],
  limit: number,
  worker: (item: T, index: number) => Promise<R>,
): Promise<R[]> {
  if (items.length === 0) return [];
  const results = new Array<R>(items.length);
  let cursor = 0;
  const workerCount = Math.max(1, Math.min(limit, items.length));
  await Promise.all(
    Array.from({ length: workerCount }, async () => {
      while (cursor < items.length) {
        const idx = cursor++;
        results[idx] = await worker(items[idx], idx);
      }
    }),
  );
  return results;
}

function inferSourceFromSyncKey(syncKey: string): string {
  if (syncKey.startsWith('yunxiao:')) return 'yunxiao';
  if (syncKey.startsWith('dida365:')) return 'dida365';
  if (syncKey.startsWith('dingtalk:')) return 'dingtalk_dida';
  return 'local';
}

function parseHlcMs(hlc: string | undefined): number {
  if (!hlc) return 0;
  const dash = hlc.indexOf('-');
  if (dash <= 0) return 0;
  let ms = 0;
  for (let i = 0; i < dash; i++) {
    const c = hlc.charCodeAt(i);
    let d: number;
    if (c >= 48 && c <= 57) d = c - 48;
    else if (c >= 97 && c <= 102) d = c - 87;
    else if (c >= 65 && c <= 70) d = c - 55;
    else return 0;
    ms = ms * 16 + d;
  }
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

function parseHlcTimeIso(hlc: string | undefined): string | undefined {
  const ms = parseHlcMs(hlc);
  return ms > 0 ? new Date(ms).toISOString() : undefined;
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
      starred: Boolean(t.starred),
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
      scheduledDispatchAt: typeof t.scheduledDispatchAt === 'string' ? t.scheduledDispatchAt : undefined,
      screenBlobSha256: typeof t.screenBlobSha256 === 'string' ? t.screenBlobSha256 : undefined,
      stepsBlobSha256: typeof t.stepsBlobSha256 === 'string' ? t.stepsBlobSha256 : undefined,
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
  starred: boolean;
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
  scheduledDispatchAt?: string;
  screenBlobSha256?: string;
  stepsBlobSha256?: string;
  createdAt: string;
  createdAtExplicit: boolean;
  updatedAt: string;
  minHlcMs: number;
  maxHlcMs: number;
  maxHlc: string;
}

/**
 * Compacts raw SyncOp arrays by LWW deduplicating per `(entityType, resolvedEntityKey, field)`
 * and pruning ops superseded by a newer tombstone, keeping persisted cursor caches tiny.
 */
const alreadyCompactedOps = new WeakSet<readonly MobileOfflineOpRecord[]>();

export function compactSyncOps(ops: MobileOfflineOpRecord[]): MobileOfflineOpRecord[] {
  if (!Array.isArray(ops) || ops.length <= 1) return Array.isArray(ops) ? ops : [];
  if (alreadyCompactedOps.has(ops)) return ops;
  const aliases = new Map<string, string>();
  const aliasOps: MobileOfflineOpRecord[] = [];
  for (const op of ops) {
    if (!op || typeof op !== 'object') continue;
    if (op.entityType === 'alias') {
      aliasOps.push(op);
      const val = safeParseJson(op.valueJson) as { aliasKey?: string; canonicalKey?: string } | undefined;
      if (val?.aliasKey && val?.canonicalKey) {
        aliases.set(val.aliasKey.trim(), val.canonicalKey.trim());
      }
    }
  }
  const resolveKey = (rawKey: string): string => {
    let cur = String(rawKey || '').trim();
    if (aliases.size === 0) return cur;
    for (let hop = 0; hop < 8; hop++) {
      const next = aliases.get(cur);
      if (!next || next === cur) break;
      cur = next;
    }
    return cur;
  };

  const tombstones = new Map<string, string>();
  const tombstoneWinner = new Map<string, MobileOfflineOpRecord>();
  const recordTombstone = (syncKey: string, hlc: string, op: MobileOfflineOpRecord) => {
    const key = resolveKey(syncKey);
    if (!key) return;
    const prev = tombstones.get(key);
    if (prev === undefined || (hlc && (!prev || hlc >= prev))) {
      tombstones.set(key, hlc);
      tombstoneWinner.set(key, op);
    }
  };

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
        recordTombstone(tbSyncKey, String(val?.deletedHlc || op.hlc || ''), op);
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
        recordTombstone(op.entityKey, delHlc, op);
      }
    }
  }

  const winningTaskOps = new Map<string, { op: MobileOfflineOpRecord; hlc: string; idx: number }>();
  const winningBlobOps = new Map<string, { op: MobileOfflineOpRecord; hlc: string; idx: number }>();
  const winningSettingsOps = new Map<string, { op: MobileOfflineOpRecord; hlc: string; idx: number }>();

  for (let idx = 0; idx < ops.length; idx++) {
    const op = ops[idx];
    if (!op || typeof op !== 'object' || !op.entityKey) continue;
    const opHlc = String(op.hlc || '');
    if (op.entityType === 'task') {
      if (op.field === 'deleted' || op.field === 'tombstone') continue;
      const syncKey = resolveKey(op.entityKey);
      if (!syncKey) continue;
      const tbHlc = tombstones.get(syncKey);
      if (tbHlc !== undefined && (!tbHlc || !opHlc || tbHlc >= opHlc)) continue;
      const ck = `${syncKey}\0${op.field}`;
      const prev = winningTaskOps.get(ck);
      if (!prev || opHlc > prev.hlc || (opHlc === prev.hlc && idx > prev.idx)) {
        winningTaskOps.set(ck, { op, hlc: opHlc, idx });
      }
    } else if (op.entityType === 'blob_ref') {
      const syncKey = resolveKey(op.entityKey);
      const ck = `${syncKey}\0${op.field}`;
      const prev = winningBlobOps.get(ck);
      if (!prev || opHlc > prev.hlc || (opHlc === prev.hlc && idx > prev.idx)) {
        winningBlobOps.set(ck, { op, hlc: opHlc, idx });
      }
    } else if (op.entityType === 'setting' || op.entityType === 'settings') {
      const ck = `${op.entityKey}\0${op.field}`;
      const prev = winningSettingsOps.get(ck);
      if (!prev || opHlc > prev.hlc || (opHlc === prev.hlc && idx > prev.idx)) {
        winningSettingsOps.set(ck, { op, hlc: opHlc, idx });
      }
    }
  }

  const out: MobileOfflineOpRecord[] = [...aliasOps];
  for (const op of tombstoneWinner.values()) out.push(op);
  for (const entry of winningTaskOps.values()) out.push(entry.op);
  for (const entry of winningBlobOps.values()) out.push(entry.op);
  for (const entry of winningSettingsOps.values()) out.push(entry.op);
  alreadyCompactedOps.add(out);
  return out;
}

const SYNC_MEMBER_ALIAS_PREFIX = 'sync_member_alias:';

function setAliasCaseInsensitive(map: Record<string, string>, hostId: string, customName: string): void {
  const hid = String(hostId || '').trim();
  if (!hid) return;
  const hidLower = hid.toLowerCase();
  for (const existingKey of Object.keys(map)) {
    if (existingKey.toLowerCase() === hidLower) {
      delete map[existingKey];
    }
  }
  const cleanName = String(customName || '').trim();
  if (cleanName) {
    map[hid] = cleanName;
  }
}

function parseMemberAliasMap(raw: unknown): Record<string, string> {
  const out: Record<string, string> = {};
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return out;
  for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
    if (typeof v === 'string') {
      setAliasCaseInsensitive(out, k, v);
    }
  }
  return out;
}

function extractSnapshotMemberAliases(parsed: unknown): Record<string, string> {
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
  const obj = parsed as Record<string, unknown>;
  const settingsObj =
    obj.settings && typeof obj.settings === 'object' && !Array.isArray(obj.settings)
      ? (obj.settings as Record<string, unknown>)
      : null;
  const merged: Record<string, string> = {};
  for (const cand of [
    settingsObj?.syncMemberAliases,
    settingsObj?.memberAliases,
    obj.syncMemberAliases,
    obj.memberAliases,
  ]) {
    const parsedMap = parseMemberAliasMap(cand);
    for (const [k, v] of Object.entries(parsedMap)) {
      setAliasCaseInsensitive(merged, k, v);
    }
  }
  return merged;
}

/**
 * Replays `entityType === 'settings'` ops where `field.startsWith('sync_member_alias:')`
 * (or full-map `syncMemberAliases` / `sync_member_aliases`) using HLC LWW ordering
 * into a `hostId -> customName` alias map. Empty values or `opKind === 'remove'` clear the alias.
 */
export function replaySyncMemberAliases(
  ops: ReadonlyArray<MobileOfflineOpRecord>,
  baseAliases?: Record<string, string> | null,
): Record<string, string> {
  const out = parseMemberAliasMap(baseAliases);
  const aliasOps: Array<{ op: MobileOfflineOpRecord; hlc: string; idx: number }> = [];

  for (let idx = 0; idx < ops.length; idx++) {
    const op = ops[idx];
    if (!op || typeof op !== 'object' || (op.entityType !== 'setting' && op.entityType !== 'settings')) continue;
    const field = String(op.field || '');
    if (
      field.startsWith(SYNC_MEMBER_ALIAS_PREFIX) ||
      field === 'syncMemberAliases' ||
      field === 'sync_member_aliases'
    ) {
      aliasOps.push({ op, hlc: String(op.hlc || ''), idx });
    }
  }

  aliasOps.sort((a, b) => {
    if (a.hlc !== b.hlc) return a.hlc < b.hlc ? -1 : 1;
    return a.idx - b.idx;
  });

  for (const { op } of aliasOps) {
    const field = String(op.field || '');
    const parsedVal = safeParseJson(op.valueJson);
    if (field === 'syncMemberAliases' || field === 'sync_member_aliases') {
      if (op.opKind === 'remove' || parsedVal === null) {
        for (const k of Object.keys(out)) delete out[k];
      } else {
        const nextMap = parseMemberAliasMap(parsedVal);
        for (const [k, v] of Object.entries(nextMap)) {
          setAliasCaseInsensitive(out, k, v);
        }
      }
      continue;
    }
    const targetHostId = field.slice(SYNC_MEMBER_ALIAS_PREFIX.length).trim();
    if (!targetHostId) continue;
    if (op.opKind === 'remove' || parsedVal === null || parsedVal === undefined) {
      setAliasCaseInsensitive(out, targetHostId, '');
      continue;
    }
    let nextName = '';
    if (typeof parsedVal === 'string') {
      nextName = parsedVal.trim();
    } else if (typeof parsedVal === 'object' && !Array.isArray(parsedVal)) {
      const rec = parsedVal as Record<string, unknown>;
      const rawName = rec.customName ?? rec.name ?? rec.alias ?? '';
      nextName = typeof rawName === 'string' ? rawName.trim() : '';
    }
    setAliasCaseInsensitive(out, targetHostId, nextName);
  }

  return out;
}

/**
 * Applies `memberAliases` (`hostId -> customName`) onto a peer list (case-insensitive match),
 * overriding `hostName` and annotating `customName` whenever an alias is set.
 */
export function applyMemberAliasesToPeers<
  T extends Pick<MobileSpacePeer, 'hostId' | 'hostName'> & { customName?: string },
>(peers: ReadonlyArray<T>, memberAliases?: Record<string, string> | null): T[] {
  if (!Array.isArray(peers) || peers.length === 0) return [];
  if (!memberAliases || typeof memberAliases !== 'object') return [...peers];
  const aliasByLower = new Map<string, string>();
  for (const [k, v] of Object.entries(memberAliases)) {
    const kl = String(k || '').trim().toLowerCase();
    const clean = String(v || '').trim();
    if (kl && clean) aliasByLower.set(kl, clean);
  }
  if (aliasByLower.size === 0) return [...peers];
  return peers.map(p => {
    if (!p?.hostId) return p;
    const alias = aliasByLower.get(String(p.hostId).trim().toLowerCase());
    if (!alias) return p;
    return {
      ...p,
      hostName: alias,
      customName: alias,
    };
  });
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

  for (let i = 0; i < ops.length; i++) {
    const op = ops[i];
    if (!op || typeof op !== 'object') continue;
    if (op.entityType === 'alias') {
      const val = safeParseJson(op.valueJson) as { aliasKey?: string; canonicalKey?: string } | undefined;
      if (val?.aliasKey && val?.canonicalKey) {
        aliases.set(val.aliasKey.trim(), val.canonicalKey.trim());
      }
    }
  }

  const hasAliases = aliases.size > 0;
  const resolveKey = (rawKey: string): string => {
    let cur = String(rawKey || '').trim();
    if (!hasAliases) return cur;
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
  for (let i = 0; i < ops.length; i++) {
    const op = ops[i];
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

  const nowIsoFallback = new Date().toISOString();
  // Seed state from any direct-fixture base tasks (fallback compatibility)
  const states = new Map<string, TaskReplayState>();
  for (const t of baseTasks) {
    const key = resolveKey(t.syncKey || t.id);
    if (!key) continue;
    const cIso = t.createdAt || t.updatedAt || nowIsoFallback;
    const uIso = t.updatedAt || t.createdAt || nowIsoFallback;
    const cMs = Date.parse(cIso);
    const uMs = Date.parse(uIso);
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
      starred: Boolean(t.starred),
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
      scheduledDispatchAt: t.scheduledDispatchAt,
      screenBlobSha256: t.screenBlobSha256,
      stepsBlobSha256: t.stepsBlobSha256,
      createdAt: cIso,
      createdAtExplicit: Boolean(t.createdAt),
      updatedAt: uIso,
      minHlcMs: Number.isFinite(cMs) && cMs > 0 ? cMs : 0,
      maxHlcMs: Number.isFinite(uMs) && uMs > 0 ? uMs : 0,
      maxHlc: '',
    });
  }

  // Pass 2: pre-filter dead/tombstoned & LWW-superseded task ops BEFORE calling safeParseJson,
  // while tracking integer minHlcMs/maxHlcMs per task so ISO formatting runs only O(T) times!
  const winningTaskOps = new Map<string, { op: MobileOfflineOpRecord; syncKey: string; hlc: string; idx: number }>();
  const taskBounds = new Map<string, { minMs: number; maxMs: number; maxHlc: string; fallbackIso: string }>();
  const blobOps: Array<{ op: MobileOfflineOpRecord; hlc: string; idx: number }> = [];

  for (let idx = 0; idx < ops.length; idx++) {
    const op = ops[idx];
    if (!op || !op.entityKey) continue;
    const et = op.entityType;
    if (et === 'task') {
      if (op.field === 'deleted' || op.field === 'tombstone') continue;
      const syncKey = resolveKey(op.entityKey);
      if (!syncKey) continue;
      const opHlc = String(op.hlc || '');
      const tbHlc = tombstones.get(syncKey);
      if (tbHlc !== undefined && (!tbHlc || !opHlc || tbHlc >= opHlc)) {
        continue;
      }
      // Track min/max timestamp across all live ops for this task
      let ms = parseHlcMs(opHlc);
      if (ms === 0 && typeof op.createdAt === 'string' && op.createdAt) {
        const parsedMs = Date.parse(op.createdAt);
        if (Number.isFinite(parsedMs) && parsedMs > 0) ms = parsedMs;
      }
      let b = taskBounds.get(syncKey);
      if (!b) {
        b = {
          minMs: ms,
          maxMs: ms,
          maxHlc: opHlc,
          fallbackIso: typeof op.createdAt === 'string' && op.createdAt ? op.createdAt : '',
        };
        taskBounds.set(syncKey, b);
      } else {
        if (ms > 0) {
          if (b.minMs === 0 || ms < b.minMs) b.minMs = ms;
          if (ms > b.maxMs) b.maxMs = ms;
        }
        if (opHlc && (!b.maxHlc || opHlc > b.maxHlc)) {
          b.maxHlc = opHlc;
        }
      }

      const clockKey = `${syncKey}\0${op.field}`;
      const prev = winningTaskOps.get(clockKey);
      if (!prev || opHlc > prev.hlc || (opHlc === prev.hlc && idx > prev.idx)) {
        winningTaskOps.set(clockKey, { op, syncKey, hlc: opHlc, idx });
      }
    } else if (et === 'blob_ref') {
      blobOps.push({ op, hlc: String(op.hlc || ''), idx });
    }
  }

  // Sort ONLY winning ops deterministically by HLC ascending (preserves tags vs tags:item:* and status vs lifecycle_bundle ordering)
  const winners = Array.from(winningTaskOps.values());
  winners.sort((a, b) => {
    if (a.hlc !== b.hlc) return a.hlc < b.hlc ? -1 : 1;
    return a.idx - b.idx;
  });

  const blobAttachmentsByTask = new Map<string, Map<string, MobileWidgetAttachment>>();
  if (blobOps.length > 0) {
    blobOps.sort((a, b) => {
      if (a.hlc !== b.hlc) return a.hlc < b.hlc ? -1 : 1;
      return a.idx - b.idx;
    });
    const blobClocks = new Map<string, string>();
    for (let i = 0; i < blobOps.length; i++) {
      const { op, hlc: opHlc } = blobOps[i];
      const val = safeParseJson(op.valueJson);
      const rec = val && typeof val === 'object' ? (val as Record<string, unknown>) : null;
      const rawTaskKey =
        (rec && typeof rec.taskSyncKey === 'string' && rec.taskSyncKey.trim()) || op.entityKey;
      const taskSyncKey = resolveKey(rawTaskKey);
      if (!taskSyncKey) continue;
      const tbHlc = tombstones.get(taskSyncKey);
      if (tbHlc !== undefined && (!tbHlc || !opHlc || tbHlc >= opHlc)) {
        continue;
      }
      const field = String(op.field || '');
      const attId = String(
        (rec && typeof rec.id === 'string' ? rec.id : '') ||
          (field.startsWith('att:') ? field.slice('att:'.length) : field),
      ).trim();
      if (!attId) continue;

      const blobClockKey = `${taskSyncKey}\0${attId}`;
      const prevBlobClock = blobClocks.get(blobClockKey);
      if (prevBlobClock && opHlc && opHlc < prevBlobClock) {
        continue;
      }
      if (opHlc) {
        blobClocks.set(blobClockKey, opHlc);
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
    }
  }

  for (let i = 0; i < winners.length; i++) {
    const { op, syncKey } = winners[i];

    let st = states.get(syncKey);
    if (!st) {
      const b = taskBounds.get(syncKey);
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
        starred: false,
        hasCheckpoint: false,
        createdAt: b?.fallbackIso || '',
        createdAtExplicit: false,
        updatedAt: b?.fallbackIso || '',
        minHlcMs: b?.minMs || 0,
        maxHlcMs: b?.maxMs || 0,
        maxHlc: b?.maxHlc || '',
      };
      states.set(syncKey, st);
    } else {
      const b = taskBounds.get(syncKey);
      if (b) {
        if (b.maxHlc && (!st.maxHlc || b.maxHlc > st.maxHlc)) {
          st.maxHlc = b.maxHlc;
        }
        if (b.maxMs > st.maxHlcMs) {
          st.maxHlcMs = b.maxMs;
        }
        if (!st.createdAtExplicit && b.minMs > 0 && (st.minHlcMs === 0 || b.minMs < st.minHlcMs)) {
          st.minHlcMs = b.minMs;
        }
      }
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

    const val = safeParseJson(op.valueJson);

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
      case 'starred':
        st.starred = Boolean(val);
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
      case 'scheduled_dispatch_at':
      case 'scheduledDispatchAt':
        if (typeof val === 'string') {
          st.scheduledDispatchAt = val || undefined;
        } else if (val === null) {
          st.scheduledDispatchAt = undefined;
        }
        break;
      case 'screen_blob_sha256':
      case 'screenBlobSha256':
        if (typeof val === 'string') {
          st.screenBlobSha256 = val.trim() || undefined;
        } else if (val === null) {
          st.screenBlobSha256 = undefined;
        }
        break;
      case 'steps_blob_sha256':
      case 'stepsBlobSha256':
        if (typeof val === 'string') {
          st.stepsBlobSha256 = val.trim() || undefined;
        } else if (val === null) {
          st.stepsBlobSha256 = undefined;
        }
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
    if (st.manuallyArchived && !st.starred) {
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
      starred: st.starred,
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
      ...(st.scheduledDispatchAt ? { scheduledDispatchAt: st.scheduledDispatchAt } : {}),
      ...(st.screenBlobSha256 ? { screenBlobSha256: st.screenBlobSha256 } : {}),
      ...(st.stepsBlobSha256 ? { stepsBlobSha256: st.stepsBlobSha256 } : {}),
      updatedAt: st.maxHlcMs > 0 ? new Date(st.maxHlcMs).toISOString() : st.updatedAt || nowIsoFallback,
      createdAt: st.createdAtExplicit
        ? st.createdAt
        : st.minHlcMs > 0
          ? new Date(st.minHlcMs).toISOString()
          : st.createdAt || nowIsoFallback,
    });
  }

  out.sort((a, b) => {
    const ua = a.updatedAt || '';
    const ub = b.updatedAt || '';
    return ub < ua ? -1 : ub > ua ? 1 : 0;
  });
  return out;
}

/**
 * Parses a decrypted `hosts/<hostId>/profile.enc` payload into a normalized `MobileSpacePeer`,
 * preserving cross-device execution capabilities (`maxConcurrency`, `readyStations`, `repoEntries`, `mappedRepos`).
 */
export function parseSyncPeerProfile(rawObj: unknown, fallbackHostId = ''): MobileSpacePeer | null {
  if (!rawObj || typeof rawObj !== 'object') return null;
  const obj = rawObj as Record<string, unknown>;
  const hostId = String(obj.hostId || fallbackHostId || '').trim();
  if (!hostId) return null;
  const customName = typeof obj.customName === 'string' ? obj.customName.trim() : '';
  const hostName = customName || String(obj.hostName || hostId).trim() || hostId;
  const role = typeof obj.role === 'string' && obj.role.trim() ? obj.role.trim() : undefined;
  const hostPubKey = typeof obj.hostPubKey === 'string' ? obj.hostPubKey.trim() : '';
  const activeRuns =
    typeof obj.activeRuns === 'number' && Number.isFinite(obj.activeRuns) && obj.activeRuns >= 0
      ? Math.floor(obj.activeRuns)
      : 0;
  const maxConcurrency =
    typeof obj.maxConcurrency === 'number' && Number.isFinite(obj.maxConcurrency) && obj.maxConcurrency > 0
      ? Math.floor(obj.maxConcurrency)
      : undefined;

  let readyStations: MobilePeerStationInfo[] | undefined;
  if (Array.isArray(obj.readyStations)) {
    const parsedStations: MobilePeerStationInfo[] = [];
    for (const item of obj.readyStations) {
      if (!item || typeof item !== 'object') continue;
      const st = item as Record<string, unknown>;
      const id = String(st.id || '').trim();
      if (!id) continue;
      const name = String(st.name || id).trim() || id;
      const subAgents = Array.isArray(st.subAgents)
        ? st.subAgents.map(s => String(s || '').trim()).filter(Boolean)
        : undefined;
      parsedStations.push({
        id,
        name,
        ...(typeof st.ready === 'boolean' ? { ready: st.ready } : {}),
        ...(typeof st.defaultModel === 'string' && st.defaultModel.trim()
          ? { defaultModel: st.defaultModel.trim() }
          : {}),
        ...(subAgents && subAgents.length > 0 ? { subAgents } : {}),
      });
    }
    readyStations = parsedStations;
  }

  let repoEntries: MobilePeerRepoEntry[] | undefined;
  if (Array.isArray(obj.repoEntries)) {
    const parsedRepos: MobilePeerRepoEntry[] = [];
    for (const item of obj.repoEntries) {
      if (!item || typeof item !== 'object') continue;
      const r = item as Record<string, unknown>;
      const canonicalId = String(r.canonicalId || r.repoCanonicalId || '').trim();
      if (!canonicalId) continue;
      const name = String(r.name || r.repoName || canonicalId).trim() || canonicalId;
      parsedRepos.push({ canonicalId, name });
    }
    repoEntries = parsedRepos;
  }

  const mappedRepos = Array.isArray(obj.mappedRepos)
    ? obj.mappedRepos.map(s => String(s || '').trim()).filter(Boolean)
    : undefined;

  const rawRoutes = Array.isArray(obj.routes)
    ? (obj.routes as RouteCandidateInput[])
    : Array.isArray(obj.connectRoutes)
      ? (obj.connectRoutes as RouteCandidateInput[])
      : [];

  return {
    hostId,
    hostName,
    ...(customName ? { customName } : {}),
    ...(role ? { role } : {}),
    hostPubKey,
    online: Boolean(obj.online),
    ...(typeof obj.connectEnabled === 'boolean' ? { connectEnabled: obj.connectEnabled } : {}),
    ...(typeof obj.mobileConnectEnabled === 'boolean'
      ? { mobileConnectEnabled: obj.mobileConnectEnabled }
      : {}),
    activeRuns,
    ...(maxConcurrency !== undefined ? { maxConcurrency } : {}),
    ...(readyStations !== undefined ? { readyStations } : {}),
    ...(repoEntries !== undefined ? { repoEntries } : {}),
    ...(mappedRepos && mappedRepos.length > 0 ? { mappedRepos } : {}),
    routes: rawRoutes,
    ...(typeof obj.lastHeartbeat === 'string' && obj.lastHeartbeat.trim()
      ? { lastHeartbeat: obj.lastHeartbeat.trim() }
      : {}),
  };
}

/**
 * Normalizes a synced or RPC-provided `AutomationRule`, preserving `runOnHostId` & `repoCanonicalId`.
 */
export function normalizeAutomationRule(rawObj: unknown): AutomationRule | null {
  if (!rawObj || typeof rawObj !== 'object') return null;
  const r = rawObj as Record<string, unknown>;
  const id = String(r.id || r.syncKey || '').trim();
  const name = String(r.name || '').trim();
  if (!id && !name) return null;
  const rawTr = (r.trigger && typeof r.trigger === 'object' ? r.trigger : {}) as Record<string, unknown>;
  const runOnHostId =
    typeof r.runOnHostId === 'string'
      ? r.runOnHostId.trim()
      : typeof r.run_on_host_id === 'string'
        ? r.run_on_host_id.trim()
        : undefined;
  const repoCanonicalId =
    typeof r.repoCanonicalId === 'string'
      ? r.repoCanonicalId.trim()
      : typeof r.repo_canonical_id === 'string'
        ? r.repo_canonical_id.trim()
        : undefined;
  return {
    id,
    ...(typeof r.syncKey === 'string' && r.syncKey.trim() ? { syncKey: r.syncKey.trim() } : {}),
    ...(runOnHostId !== undefined ? { runOnHostId } : {}),
    name,
    description: typeof r.description === 'string' ? r.description : undefined,
    enabled: Boolean(r.enabled),
    trigger: {
      kind: (typeof rawTr.kind === 'string' ? rawTr.kind : 'cron') as AutomationRule['trigger']['kind'],
      cronExpr: typeof rawTr.cronExpr === 'string' ? rawTr.cronExpr : undefined,
      intervalMinutes: typeof rawTr.intervalMinutes === 'number' ? rawTr.intervalMinutes : undefined,
      timeOfDay: typeof rawTr.timeOfDay === 'string' ? rawTr.timeOfDay : undefined,
      weekdays: Array.isArray(rawTr.weekdays) ? rawTr.weekdays.map(Number).filter(Number.isFinite) : undefined,
      eventKind: typeof rawTr.eventKind === 'string' ? rawTr.eventKind : undefined,
    },
    prompt: typeof r.prompt === 'string' ? r.prompt : '',
    stationId: typeof r.stationId === 'string' ? r.stationId : '',
    subAgent: typeof r.subAgent === 'string' ? r.subAgent : undefined,
    model: typeof r.model === 'string' ? r.model : undefined,
    effort: typeof r.effort === 'string' ? r.effort : undefined,
    repoPath: typeof r.repoPath === 'string' ? r.repoPath : undefined,
    ...(repoCanonicalId ? { repoCanonicalId } : {}),
    isCodeTask: Boolean(r.isCodeTask),
    permissionMode: typeof r.permissionMode === 'string' ? r.permissionMode : undefined,
    sandbox: typeof r.sandbox === 'string' ? r.sandbox : undefined,
    autoAccept: typeof r.autoAccept === 'boolean' ? r.autoAccept : undefined,
    skipIfRunning: typeof r.skipIfRunning === 'boolean' ? r.skipIfRunning : undefined,
    maxRetainRuns: typeof r.maxRetainRuns === 'number' ? r.maxRetainRuns : undefined,
    maxRetainDays: typeof r.maxRetainDays === 'number' ? r.maxRetainDays : undefined,
    callbacks: Array.isArray(r.callbacks) ? (r.callbacks as AutomationRule['callbacks']) : undefined,
    lastRunAt: typeof r.lastRunAt === 'string' ? r.lastRunAt : r.lastRunAt === null ? null : undefined,
    nextRunAt: typeof r.nextRunAt === 'string' ? r.nextRunAt : r.nextRunAt === null ? null : undefined,
    lastStatus: typeof r.lastStatus === 'string' ? r.lastStatus : undefined,
    runCount: typeof r.runCount === 'number' ? r.runCount : undefined,
    createdAt: typeof r.createdAt === 'string' ? r.createdAt : undefined,
    updatedAt: typeof r.updatedAt === 'string' ? r.updatedAt : undefined,
  };
}

/**
 * Normalizes a synced or RPC-provided `AutomationRun`, preserving `hostId`.
 */
export function normalizeAutomationRun(rawObj: unknown): AutomationRun | null {
  if (!rawObj || typeof rawObj !== 'object') return null;
  const r = rawObj as Record<string, unknown>;
  const id = String(r.id || '').trim();
  const automationId = String(r.automationId || '').trim();
  if (!id || !automationId) return null;
  const hostId =
    typeof r.hostId === 'string'
      ? r.hostId.trim()
      : typeof r.host_id === 'string'
        ? r.host_id.trim()
        : undefined;
  return {
    id,
    automationId,
    automationName: String(r.automationName || automationId),
    ...(hostId ? { hostId } : {}),
    triggerReason: String(r.triggerReason || ''),
    taskId: typeof r.taskId === 'string' ? r.taskId : undefined,
    status: String(r.status || 'running'),
    startedAt: String(r.startedAt || ''),
    finishedAt: typeof r.finishedAt === 'string' ? r.finishedAt : r.finishedAt === null ? null : undefined,
    durationSec: typeof r.durationSec === 'number' ? r.durationSec : undefined,
    summary: typeof r.summary === 'string' ? r.summary : undefined,
    error: typeof r.error === 'string' ? r.error : undefined,
    callbackResults: Array.isArray(r.callbackResults)
      ? (r.callbackResults as AutomationRun['callbackResults'])
      : undefined,
  };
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

export const DEFAULT_MAILBOX_METADATA_TIMEOUT_MS = 15_000;
export const DEFAULT_MAILBOX_DOWNLOAD_TIMEOUT_MS = 25_000;

/**
 * Issues a fetch with an AbortController and timeout that stay armed through optional
 * response body consumption (`consume`), ensuring mid-body stalls abort cleanly.
 */
export async function fetchWithTimeout(
  fetchFn: typeof fetch,
  url: string,
  init: RequestInit | undefined,
  timeoutMs: number,
): Promise<Response>;
export async function fetchWithTimeout<T>(
  fetchFn: typeof fetch,
  url: string,
  init: RequestInit | undefined,
  timeoutMs: number,
  consume: (res: Response) => Promise<T>,
): Promise<T>;
export async function fetchWithTimeout<T = Response>(
  fetchFn: typeof fetch,
  url: string,
  init: RequestInit | undefined,
  timeoutMs: number,
  consume?: (res: Response) => Promise<T>,
): Promise<T | Response> {
  const effectiveTimeout = Math.max(1, Math.floor(timeoutMs));
  const ctrl = new AbortController();
  const callerSignal = init?.signal;
  const onCallerAbort = () => {
    try {
      ctrl.abort();
    } catch {}
  };
  if (callerSignal) {
    if (callerSignal.aborted) {
      onCallerAbort();
    } else {
      callerSignal.addEventListener('abort', onCallerAbort, { once: true });
    }
  }
  let timer: ReturnType<typeof setTimeout> | null = null;
  const bodyState: { res: Response | null } = { res: null };
  let timedOut = false;
  let settled = false;
  const cancelPendingBody = () => {
    try {
      void bodyState.res?.body?.cancel?.().catch(() => {});
    } catch {}
  };
  const timeoutError = new Error(`sync: mailbox request timeout after ${effectiveTimeout}ms`);
  const timeoutPromise = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      timedOut = true;
      reject(timeoutError);
      try {
        ctrl.abort();
      } catch {}
      cancelPendingBody();
    }, effectiveTimeout);
  });
  const workPromise = (async () => {
    const res = await fetchFn(url, { ...(init || {}), signal: ctrl.signal });
    bodyState.res = res;
    if (!consume) return res as unknown as T;
    const out = await consume(res);
    if (timedOut) {
      throw timeoutError;
    }
    return out;
  })();
  workPromise.catch(() => {});
  try {
    const result = await Promise.race([workPromise, timeoutPromise]);
    settled = true;
    return result;
  } finally {
    if (timer) clearTimeout(timer);
    if (!settled) {
      try {
        ctrl.abort();
      } catch {}
      cancelPendingBody();
    }
    if (callerSignal) {
      callerSignal.removeEventListener('abort', onCallerAbort);
    }
  }
}

export interface OfflineMailboxClientOptions {
  config: OfflineMailboxConfig;
  devicePriv: Uint8Array;
  devicePub?: Uint8Array;
  devicePubB64?: string;
  fetchImpl?: typeof fetch;
  metadataTimeoutMs?: number;
  downloadTimeoutMs?: number;
}

export class OfflineMailboxClient {
  private readonly config: OfflineMailboxConfig;
  private readonly devicePriv: Uint8Array;
  private readonly devicePubB64: string;
  private readonly fetchFn: typeof fetch;
  private readonly metadataTimeoutMs: number;
  private readonly downloadTimeoutMs: number;
  private readonly masterKey: Uint8Array;
  private readonly subkeys: SyncEpochSubkeys;
  private readonly fallbackOpsKeys = new Map<number, Uint8Array>();
  private readonly fallbackBlobKeys = new Map<number, Uint8Array>();
  private readonly ensuredWebdavDirs = new Set<string>();
  private clockOffsetMs = 0;
  private hlcCounter = 0;
  private lastHlcMs = 0;
  private lastChunkMs = 0;
  private lastMemberAliases: Record<string, string> = {};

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
    this.metadataTimeoutMs =
      typeof opts.metadataTimeoutMs === 'number' && Number.isFinite(opts.metadataTimeoutMs) && opts.metadataTimeoutMs > 0
        ? Math.floor(opts.metadataTimeoutMs)
        : DEFAULT_MAILBOX_METADATA_TIMEOUT_MS;
    this.downloadTimeoutMs =
      typeof opts.downloadTimeoutMs === 'number' && Number.isFinite(opts.downloadTimeoutMs) && opts.downloadTimeoutMs > 0
        ? Math.floor(opts.downloadTimeoutMs)
        : DEFAULT_MAILBOX_DOWNLOAD_TIMEOUT_MS;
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

  private fetchWithTimeout(
    url: string,
    init: RequestInit | undefined,
    timeoutMs: number,
  ): Promise<Response>;
  private fetchWithTimeout<T>(
    url: string,
    init: RequestInit | undefined,
    timeoutMs: number,
    consume: (res: Response) => Promise<T>,
  ): Promise<T>;
  private fetchWithTimeout<T = Response>(
    url: string,
    init: RequestInit | undefined,
    timeoutMs: number,
    consume?: (res: Response) => Promise<T>,
  ): Promise<T | Response> {
    if (consume) {
      return fetchWithTimeout(this.fetchFn, url, init, timeoutMs, consume);
    }
    return fetchWithTimeout(this.fetchFn, url, init, timeoutMs);
  }

  private doRelaySigned(
    method: string,
    reqUri: string,
    body?: Uint8Array,
    extraHeaders?: Record<string, string>,
    timeoutMs?: number,
  ): Promise<Response>;
  private doRelaySigned<T>(
    method: string,
    reqUri: string,
    body: Uint8Array | undefined,
    extraHeaders: Record<string, string> | undefined,
    timeoutMs: number,
    consume: (res: Response) => Promise<T>,
  ): Promise<T>;
  private async doRelaySigned<T = Response>(
    method: string,
    reqUri: string,
    body?: Uint8Array,
    extraHeaders?: Record<string, string>,
    timeoutMs: number = this.metadataTimeoutMs,
    consume?: (res: Response) => Promise<T>,
  ): Promise<T | Response> {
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
      const outcome = await this.fetchWithTimeout(
        fullUrl,
        {
          method,
          headers,
          body: body && body.length > 0 ? (body as unknown as BodyInit) : undefined,
        },
        timeoutMs,
        async res => {
          if (res.status === 401 && attempt === 0) {
            const clone = typeof res.clone === 'function' ? res.clone() : res;
            const errBody = (await clone.json().catch(() => ({}))) as {
              code?: string;
              serverTimeMs?: number;
            };
            if (errBody.code === 'clock_skew' && typeof errBody.serverTimeMs === 'number') {
              return { retryClockSkew: true as const, serverTimeMs: errBody.serverTimeMs };
            }
          }
          const value = consume ? await consume(res) : (res as unknown as T);
          return { retryClockSkew: false as const, value };
        },
      );
      if (outcome.retryClockSkew) {
        this.clockOffsetMs = outcome.serverTimeMs - Date.now();
        continue;
      }
      return outcome.value;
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
      const res = await this.fetchWithTimeout(
        dirUrl,
        {
          method: 'MKCOL',
          headers: this.webdavHeaders(),
        },
        this.metadataTimeoutMs,
      );
      if (
        res.status === 200 ||
        res.status === 201 ||
        res.status === 204 ||
        res.status === 301 ||
        res.status === 405
      ) {
        res.body?.cancel?.().catch(() => {});
        this.ensuredWebdavDirs.add(cur);
        continue;
      }
      res.body?.cancel?.().catch(() => {});
      throw new Error(`sync: webdav MKCOL "${cur}" failed (${res.status})`);
    }
  }

  private async webdavPropfindOnce(
    targetUrl: string,
    depth: 'infinity' | '1',
  ): Promise<{ status: number; ok: boolean; text: string }> {
    return this.fetchWithTimeout(
      targetUrl,
      {
        method: 'PROPFIND',
        headers: this.webdavHeaders({
          Depth: depth,
          'Content-Type': 'application/xml; charset=utf-8',
        }),
        body: WEBDAV_PROPFIND_BODY,
      },
      this.metadataTimeoutMs,
      async res => {
        const text = await res.text();
        return {
          status: res.status,
          ok: res.ok || res.status === 207,
          text,
        };
      },
    );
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
            if (!visited.has(sd)) {
              if (visited.size >= WEBDAV_MAX_BFS_DIRS) {
                throw new Error('WebDAV 目录数量超过上限，停止截断同步');
              }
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
    const json = await this.doRelaySigned(
      'GET',
      reqUri,
      undefined,
      undefined,
      this.metadataTimeoutMs,
      async res => {
        if (!res.ok) {
          throw new Error(`sync: relay list failed (${res.status})`);
        }
        return (await res.json()) as { objects?: MailboxObjectEntry[] };
      },
    );
    return Array.isArray(json.objects) ? json.objects : [];
  }

  public async getObject(objectKey: string): Promise<{ data: Uint8Array; etag: string }> {
    const clean = objectKey.replace(/^\/+/, '');
    const consumeObject = async (res: Response): Promise<{ data: Uint8Array; etag: string }> => {
      if (!res.ok) {
        throw new Error(`sync: get object "${clean}" failed (${res.status})`);
      }
      const buf = await res.arrayBuffer();
      const etag = (res.headers.get('etag') || '').replace(/^"|"$/g, '');
      return { data: new Uint8Array(buf), etag };
    };
    return this.config.mailboxKind === 'webdav'
      ? this.fetchWithTimeout(
          this.webdavObjectUrl(clean),
          {
            method: 'GET',
            headers: this.webdavHeaders(),
          },
          this.downloadTimeoutMs,
          consumeObject,
        )
      : this.doRelaySigned(
          'GET',
          this.relayObjectPath(clean),
          undefined,
          undefined,
          this.downloadTimeoutMs,
          consumeObject,
        );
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

  private decryptBlobCiphertext(sha256Hex: string, objectKey: string, ciphertext: Uint8Array): Uint8Array {
    let primaryErr: unknown;
    try {
      return decryptSyncBlob(this.subkeys.blobKey, this.config.spaceId, sha256Hex, ciphertext);
    } catch (err) {
      primaryErr = err;
    }
    try {
      return decryptSyncObject(
        this.subkeys.blobKey,
        this.config.spaceId,
        this.config.epoch,
        'blob',
        objectKey,
        ciphertext,
      );
    } catch {
      // Fall through to epoch lookback
    }
    if (this.masterKey.length === 32 && this.config.epoch > 1) {
      const minEpoch = Math.max(1, this.config.epoch - 8);
      for (let ep = this.config.epoch - 1; ep >= minEpoch; ep--) {
        let blobKey = this.fallbackBlobKeys.get(ep);
        if (!blobKey) {
          blobKey = deriveEpochSubkeys(this.masterKey, this.config.spaceId, ep).blobKey;
          this.fallbackBlobKeys.set(ep, blobKey);
        }
        try {
          return decryptSyncBlob(blobKey, this.config.spaceId, sha256Hex, ciphertext);
        } catch {
          // Try EncryptObject AAD format for same epoch
        }
        try {
          return decryptSyncObject(blobKey, this.config.spaceId, ep, 'blob', objectKey, ciphertext);
        } catch {
          // Try earlier same-key epoch
        }
      }
    }
    throw primaryErr instanceof Error
      ? primaryErr
      : new Error(`sync: decrypt blob "${sha256Hex}" failed at epoch ${this.config.epoch}`);
  }

  /**
   * Downloads and decrypts a content-addressed blob (`blobs/<sha256>.enc`) using `subkeys.blobKey`,
   * verifies its SHA-256 digest before decompression, and transparently gunzips when gzip magic
   * (`0x1f 0x8b`) is present (unless `opts.gunzip === false`). Returns `null` for invalid hashes or 404.
   */
  public async downloadBlob(
    sha256Hex: string,
    opts?: { gunzip?: boolean; maxBytes?: number },
  ): Promise<Uint8Array | null> {
    const cleanSha = String(sha256Hex || '').trim().toLowerCase();
    if (!/^[0-9a-f]{64}$/.test(cleanSha)) {
      return null;
    }
    const objectKey = `blobs/${cleanSha}.enc`;
    let ciphertext: Uint8Array;
    try {
      const res = await this.getObject(objectKey);
      ciphertext = res.data;
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      if (/\(404\)/.test(msg)) {
        return null;
      }
      throw err;
    }
    if (!ciphertext || ciphertext.length < 28) {
      return null;
    }
    const decrypted = this.decryptBlobCiphertext(cleanSha, objectKey, ciphertext);
    const actualSha = bytesToHex(sha256(decrypted));
    if (actualSha !== cleanSha) {
      throw new Error(`sync: decrypted blob sha256 mismatch: want ${cleanSha} got ${actualSha}`);
    }
    const maxBytes =
      typeof opts?.maxBytes === 'number' && Number.isFinite(opts.maxBytes) && opts.maxBytes > 0
        ? Math.floor(opts.maxBytes)
        : MAX_INFLATE_BYTES;
    const shouldGunzip = opts?.gunzip !== false;
    if (shouldGunzip && decrypted.length >= 2 && decrypted[0] === 0x1f && decrypted[1] === 0x8b) {
      const inflated = await maybeGunzip(decrypted, maxBytes);
      if (inflated.length > maxBytes) {
        throw new Error('sync: blob exceeds maxBytes limit');
      }
      return inflated;
    }
    if (decrypted.length > maxBytes) {
      throw new Error('sync: blob exceeds maxBytes limit');
    }
    return decrypted;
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
        ? await this.fetchWithTimeout(
            this.webdavObjectUrl(safeKey),
            {
              method: 'PUT',
              headers: this.webdavHeaders({ 'Content-Type': 'application/octet-stream' }),
              body: encryptedPayload as unknown as BodyInit,
            },
            this.metadataTimeoutMs,
          )
        : await this.doRelaySigned(
            'PUT',
            this.relayObjectPath(safeKey),
            encryptedPayload,
            { 'Content-Type': 'application/octet-stream' },
            this.metadataTimeoutMs,
          );
    if (!res.ok) {
      res.body?.cancel?.().catch(() => {});
      throw new Error(`sync: put mobile op "${safeKey}" failed (${res.status})`);
    }
    const etag = (res.headers.get('etag') || '').replace(/^"|"$/g, '');
    res.body?.cancel?.().catch(() => {});
    return etag;
  }

  /**
   * Reads latest encrypted host snapshots (`OpChunkEnvelope{kind: "snapshot"}` or legacy `{tasks: [...]}`)
   * and tails incremental `ops/*.enc` chunks across ALL hosts in the space, skipping pre-snapshot chunks
   * (with a 5-minute skew margin), fetching with bounded concurrency (default 6), and supporting optional
   * cursor caching so offline widget/app refreshes finish quickly.
   */
  public async fetchSnapshotTasks(
    opts?: FetchSnapshotTasksOptions,
  ): Promise<OfflineMailboxSnapshotResult> {
    const concurrency = Math.max(1, Math.min(16, opts?.concurrency ?? DEFAULT_MAILBOX_FETCH_CONCURRENCY));
    const skewMarginMs = Math.max(0, opts?.skewMarginMs ?? DEFAULT_SNAPSHOT_OP_SKEW_MARGIN_MS);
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

    const latestSnapTasks: Array<{ hostId: string; snapKey: string; genMs: number | null }> = [];
    const expectedPartsByHost = new Map<string, number>();
    for (const [hostId, snapKeys] of snapshotsByHost.entries()) {
      if (snapKeys.length === 0) continue;
      const { latestParts } = selectLatestCompleteSnapshotGen(snapKeys);
      if (latestParts.length === 0) continue;
      expectedPartsByHost.set(hostId, latestParts.length);
      for (const snapKey of latestParts) {
        latestSnapTasks.push({
          hostId,
          snapKey,
          genMs: extractMailboxObjectTimestampMs(snapKey),
        });
      }
    }

    const expectedSnapKeysSorted = latestSnapTasks.map(t => t.snapKey).sort();
    const cachedSnapKeysSorted = Array.isArray(opts?.cache?.snapshotKeys)
      ? [...opts.cache.snapshotKeys].sort()
      : null;
    const canReuseCache =
      Boolean(opts?.cache && cachedSnapKeysSorted) &&
      cachedSnapKeysSorted!.length === expectedSnapKeysSorted.length &&
      cachedSnapKeysSorted!.every((k, i) => k === expectedSnapKeysSorted[i]);

    const legacyMerged = new Map<string, MobileTaskSummary>();
    const legacyAliases: Record<string, string> = {};
    const collectedOps: MobileOfflineOpRecord[] = [];
    const snapshotKeys: string[] = [];
    const appliedSnapMsByHost = new Map<string, number>();
    const appliedOpKeysSet = new Set<string>();

    if (canReuseCache && opts?.cache) {
      collectedOps.push(...(opts.cache.ops || []));
      for (const k of opts.cache.appliedOpKeys || []) {
        appliedOpKeysSet.add(k);
      }
      for (const t of opts.cache.legacyTasks || []) {
        const mergeKey = t.syncKey || t.id;
        legacyMerged.set(mergeKey, t);
      }
      if (opts.cache.legacyMemberAliases) {
        for (const [k, v] of Object.entries(parseMemberAliasMap(opts.cache.legacyMemberAliases))) {
          setAliasCaseInsensitive(legacyAliases, k, v);
        }
      }
      for (const item of latestSnapTasks) {
        snapshotKeys.push(item.snapKey);
        if (item.genMs !== null) {
          const prev = appliedSnapMsByHost.get(item.hostId);
          if (prev === undefined || item.genMs > prev) {
            appliedSnapMsByHost.set(item.hostId, item.genMs);
          }
        }
      }
    } else {
      const snapResults = await mapWithConcurrency(latestSnapTasks, concurrency, async item => {
        try {
          const { data } = await this.getObject(item.snapKey);
          const plainBytes = await maybeGunzip(this.decryptHostObject(item.hostId, item.snapKey, data));
          const parsed = JSON.parse(bytesToUtf8(plainBytes)) as unknown;
          return { item, parsed, error: null as unknown };
        } catch (err) {
          return { item, parsed: null as unknown, error: err };
        }
      });

      const succeededCountByHost = new Map<string, number>();
      const failedHosts = new Set<string>();
      let firstSnapError: unknown = null;

      for (const res of snapResults) {
        if (res.error !== null || res.parsed === null) {
          failedHosts.add(res.item.hostId);
          if (firstSnapError === null) firstSnapError = res.error;
        } else {
          succeededCountByHost.set(
            res.item.hostId,
            (succeededCountByHost.get(res.item.hostId) || 0) + 1,
          );
        }
      }

      for (const [hostId, expectedCount] of expectedPartsByHost.entries()) {
        if ((succeededCountByHost.get(hostId) || 0) < expectedCount) {
          failedHosts.add(hostId);
        }
      }

      if (latestSnapTasks.length > 0 && failedHosts.size >= expectedPartsByHost.size) {
        const detail =
          firstSnapError instanceof Error
            ? firstSnapError.message
            : firstSnapError
              ? String(firstSnapError)
              : 'snapshot download or decrypt failed';
        throw new Error(`sync: all host snapshots failed (${detail})`);
      }

      for (const res of snapResults) {
        if (res.error !== null || res.parsed === null) continue;
        const { item, parsed } = res;
        if (failedHosts.has(item.hostId)) continue;
        let effectiveSnapMs = item.genMs;
        if (isOpChunkEnvelope(parsed)) {
          collectedOps.push(...parsed.ops);
          snapshotKeys.push(item.snapKey);
          if (effectiveSnapMs === null && parsed.createdAt) {
            const parsedMs = Date.parse(parsed.createdAt);
            if (Number.isFinite(parsedMs) && parsedMs >= EPOCH_MS_MIN) {
              effectiveSnapMs = parsedMs;
            }
          }
        } else {
          const snapAliases = extractSnapshotMemberAliases(parsed);
          for (const [k, v] of Object.entries(snapAliases)) {
            setAliasCaseInsensitive(legacyAliases, k, v);
          }
          const tasks = normalizeSnapshotTasks(parsed);
          snapshotKeys.push(item.snapKey);
          for (const t of tasks) {
            const mergeKey = t.syncKey || t.id;
            const prev = legacyMerged.get(mergeKey);
            if (!prev || String(t.updatedAt || '') >= String(prev.updatedAt || '')) {
              legacyMerged.set(mergeKey, t);
            }
          }
        }
        if (effectiveSnapMs !== null) {
          const prev = appliedSnapMsByHost.get(item.hostId);
          if (prev === undefined || effectiveSnapMs > prev) {
            appliedSnapMsByHost.set(item.hostId, effectiveSnapMs);
          }
        }
      }
    }

    const opDownloads: Array<{ hostId: string; opKey: string }> = [];
    let skippedPreSnapshotOps = 0;

    for (const [hostId, opKeys] of opsByHost.entries()) {
      opKeys.sort();
      const hostSnapMs = appliedSnapMsByHost.get(hostId);
      for (const opKey of opKeys) {
        if (appliedOpKeysSet.has(opKey)) {
          continue;
        }
        if (typeof hostSnapMs === 'number') {
          const opMs = extractMailboxObjectTimestampMs(opKey);
          if (opMs !== null && opMs < hostSnapMs - skewMarginMs) {
            skippedPreSnapshotOps++;
            continue;
          }
        }
        opDownloads.push({ hostId, opKey });
      }
    }

    const opResults = await mapWithConcurrency(opDownloads, concurrency, async item => {
      try {
        const { data } = await this.getObject(item.opKey);
        const plainBytes = await maybeGunzip(this.decryptHostObject(item.hostId, item.opKey, data));
        const ops = parseChunkOps(bytesToUtf8(plainBytes));
        return { opKey: item.opKey, ops };
      } catch {
        // Ignore unreadable or mismatched-epoch op chunk
        return null;
      }
    });

    for (const res of opResults) {
      if (!res) continue;
      appliedOpKeysSet.add(res.opKey);
      if (res.ops.length > 0) {
        collectedOps.push(...res.ops);
      }
    }

    const fetchedAt = Date.now();
    const tasks = replaySyncOpsToTasks(collectedOps, Array.from(legacyMerged.values()));
    const memberAliases = replaySyncMemberAliases(collectedOps, legacyAliases);
    this.lastMemberAliases = memberAliases;
    const appliedOpKeys = Array.from(appliedOpKeysSet).sort();

    if (opts?.onCacheUpdate && !(canReuseCache && opDownloads.length === 0)) {
      await opts.onCacheUpdate({
        snapshotKeys: [...snapshotKeys].sort(),
        appliedOpKeys,
        ops: compactSyncOps(collectedOps),
        legacyTasks: legacyMerged.size > 0 ? Array.from(legacyMerged.values()) : undefined,
        legacyMemberAliases: Object.keys(legacyAliases).length > 0 ? legacyAliases : undefined,
        updatedAt: fetchedAt,
      });
    }

    return {
      tasks,
      memberAliases,
      snapshotKeys,
      appliedOpKeys,
      skippedPreSnapshotOps,
      fetchedAt,
    };
  }

  /**
   * Decrypts `hosts/<hostId>/profile.enc` entries from the mailbox into normalized `MobileSpacePeer[]`
   * preserving `maxConcurrency`, `readyStations`, `repoEntries`, and `mappedRepos`,
   * and applies known `memberAliases` (`opts.memberAliases` or latest replayed aliases) onto `hostName`.
   */
  public async fetchPeerProfiles(opts?: {
    concurrency?: number;
    memberAliases?: Record<string, string> | null;
  }): Promise<MobileSpacePeer[]> {
    const concurrency = Math.max(1, Math.min(16, opts?.concurrency ?? DEFAULT_MAILBOX_FETCH_CONCURRENCY));
    const entries = await this.listObjects('hosts/');
    const profileTargets: Array<{ hostId: string; key: string }> = [];
    const seen = new Set<string>();
    for (const e of entries) {
      const key = String(e.key || '').replace(/^\/+/, '');
      const hostId = extractHostIdFromKey(key);
      if (!hostId || key !== `hosts/${hostId}/profile.enc` || seen.has(hostId)) continue;
      seen.add(hostId);
      profileTargets.push({ hostId, key });
    }
    const results = await mapWithConcurrency(profileTargets, concurrency, async item => {
      try {
        const { data } = await this.getObject(item.key);
        const plainBytes = await maybeGunzip(this.decryptHostObject(item.hostId, item.key, data));
        const parsed = JSON.parse(bytesToUtf8(plainBytes)) as unknown;
        return parseSyncPeerProfile(parsed, item.hostId);
      } catch {
        return null;
      }
    });
    const peers = results.filter((p): p is MobileSpacePeer => Boolean(p));
    const aliases = opts?.memberAliases !== undefined ? opts.memberAliases : this.lastMemberAliases;
    return applyMemberAliasesToPeers(peers, aliases);
  }

  /**
   * Backwards-compatible alias for `fetchSnapshotTasks()`.
   */
  public async fetchLatestTasksFromSnapshots(
    opts?: FetchSnapshotTasksOptions,
  ): Promise<OfflineMailboxSnapshotResult> {
    return this.fetchSnapshotTasks(opts);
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

    const safeBaseMs = Number.isFinite(baseNowMs) ? Math.floor(baseNowMs) : 0;
    const chunkMs = Math.max(safeBaseMs, this.lastChunkMs + 1);
    this.lastChunkMs = chunkMs;
    const tsPad = String(chunkMs).padStart(16, '0');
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

/**
 * Hydrates a task's terminal screen (`screenBlobSha256`) and execution steps (`stepsBlobSha256`)
 * directly from the E2EE blind mailbox so users can inspect task outputs when all desktop PCs are offline.
 */
export async function hydrateTaskBlobsFromMailbox(
  mailbox: Pick<OfflineMailboxClient, 'downloadBlob'>,
  refs: { screenBlobSha256?: string; stepsBlobSha256?: string },
  opts?: { maxBytes?: number },
): Promise<{ liveScreen?: string; steps?: TaskStep[] }> {
  const screenSha = String(refs.screenBlobSha256 || '').trim().toLowerCase();
  const stepsSha = String(refs.stepsBlobSha256 || '').trim().toLowerCase();
  const maxBytes = opts?.maxBytes ?? 4 * 1024 * 1024;
  if (!screenSha && !stepsSha) return {};

  const [screenBytes, stepsBytes] = await Promise.all([
    screenSha ? mailbox.downloadBlob(screenSha, { gunzip: true, maxBytes }).catch(() => null) : Promise.resolve(null),
    stepsSha ? mailbox.downloadBlob(stepsSha, { gunzip: true, maxBytes }).catch(() => null) : Promise.resolve(null),
  ]);

  const out: { liveScreen?: string; steps?: TaskStep[] } = {};
  if (screenBytes && screenBytes.length > 0) {
    const text = bytesToUtf8(screenBytes);
    if (text) out.liveScreen = text;
  }
  if (stepsBytes && stepsBytes.length > 0) {
    try {
      const parsed = JSON.parse(bytesToUtf8(stepsBytes)) as unknown;
      if (Array.isArray(parsed) && parsed.length > 0) {
        out.steps = parsed as TaskStep[];
      }
    } catch {
      // Ignore malformed steps JSON
    }
  }
  return out;
}
