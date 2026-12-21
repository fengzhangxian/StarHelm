// StarHelm Mobile Transport Client:
// - Multi-path parallel racing (LAN 400ms head-start > Tailscale > Relay) + offline-LAN cached fallback
// - Full E2EE (Ed25519 + X25519 + HKDF-SHA256 + AES-256-GCM) with monotonic WS counters
// - Automatic clock-skew recovery, silent 1-RTT re-handshake, clientRequestId write idempotency
// - 20s WS ping / 10s timeout + AppState foreground 1.5s instant probe + lastSeq replay
import {
  bytesToUtf8,
  computePairProof,
  counterNonce,
  decodeB64Url,
  decryptAesGcm,
  deriveHostId,
  deriveSessionKeys,
  DIR_CLIENT_TO_SERVER,
  DIR_SERVER_TO_CLIENT,
  encodeB64Url,
  encryptAesGcm,
  encryptPairPayload,
  generateX25519Keypair,
  handshakeTranscriptHash,
  pairCodeHash,
  randomBytes,
  randomToken,
  signEdgeAuth,
  signHandshakeRequest,
  signPairRequest,
  utf8ToBytes,
  verifyEd25519,
  x25519SharedSecret,
} from '../crypto/e2ee.ts';
import type {
  ConnectionSnapshot,
  MobileSyncSpaceInfo,
  PairedHostRecord,
  QRPairingPayload,
  RouteCandidate,
  RouteKind,
  SyncExecMode,
} from '../types.ts';

export interface ActiveSession {
  sessionId: string;
  token: string;
  c2sKey: Uint8Array;
  s2cKey: Uint8Array;
  expiresAtMs: number;
  baseUrl: string;
  routeKind: RouteKind;
  bindReqNonce: boolean;
}

export interface WSEventMessage {
  seq: number;
  type: 'event' | 'ping' | 'pong' | 'revoked' | 'resync_required';
  event?: string;
  payload?: unknown;
  data?: unknown;
  tsMs: number;
}

// Anti-downgrade pin: once a host completes an authenticated bindReqNonce=true handshake,
// refuse subsequent handshakes from the same hostId that attempt to strip bindReqNonce.
const pinnedBindReqNonceByHost = new Map<string, boolean>();

export function resetPinnedBindReqNonceForTests(): void {
  pinnedBindReqNonceByHost.clear();
}

export const DEFAULT_CONNECT_RELAY_URL = 'https://www.fengzx.net/starhelm-relay';

export function isReadOnlyRpcAction(action: string): boolean {
  const trimmed = String(action || '').trim();
  if (!trimmed) return false;
  const method = trimmed.startsWith('mobile.') ? trimmed.slice('mobile.'.length) : trimmed;
  return (
    method === 'bootstrap' ||
    method === 'ping' ||
    method === 'health' ||
    method === 'status' ||
    /^(get|list|search|preview)(?:$|[A-Z0-9_.])/.test(method)
  );
}

export interface ConnectClientOptions {
  host: PairedHostRecord;
  devicePub: Uint8Array;
  devicePriv: Uint8Array;
  devicePubB64: string;
  onStatusChange?: (s: ConnectionSnapshot) => void;
  onEvent?: (ev: WSEventMessage) => void;
  onRevoked?: () => void;
  onRoutesUpdated?: (routes: RouteCandidate[]) => void;
  fetchImpl?: typeof fetch;
  wsCtor?: typeof WebSocket;
  wsOpenTimeoutMs?: number;
}

export async function fetchWithTimeout(
  fetchFn: typeof fetch,
  url: string,
  init: RequestInit,
  timeoutMs: number,
): Promise<Response>;
export async function fetchWithTimeout<T>(
  fetchFn: typeof fetch,
  url: string,
  init: RequestInit,
  timeoutMs: number,
  consume: (res: Response) => Promise<T>,
): Promise<T>;
export async function fetchWithTimeout<T = Response>(
  fetchFn: typeof fetch,
  url: string,
  init: RequestInit,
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
  let t: ReturnType<typeof setTimeout> | null = null;
  const bodyState: { res: Response | null } = { res: null };
  let timedOut = false;
  let settled = false;
  const cancelPendingBody = () => {
    try {
      void bodyState.res?.body?.cancel?.().catch(() => {});
    } catch {}
  };
  const timeoutError = new Error('请求超时');
  const timeoutPromise = new Promise<never>((_, reject) => {
    t = setTimeout(() => {
      timedOut = true;
      reject(timeoutError);
      try {
        ctrl.abort();
      } catch {}
      cancelPendingBody();
    }, effectiveTimeout);
  });
  const workPromise = (async () => {
    const res = await fetchFn(url, { ...init, signal: ctrl.signal });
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
    const out = await Promise.race([workPromise, timeoutPromise]);
    settled = true;
    return out;
  } finally {
    if (t) clearTimeout(t);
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

export interface PairResult {
  host: PairedHostRecord;
  confirmCode6: string;
}

export async function pairWithDesktopQR(params: {
  qr: QRPairingPayload;
  devicePub: Uint8Array;
  devicePriv: Uint8Array;
  devicePubB64: string;
  deviceName: string;
  platform: 'ios' | 'android' | 'web';
  fetchImpl?: typeof fetch;
}): Promise<PairResult> {
  const fetchFn = params.fetchImpl || fetch;
  const { qr, devicePriv, devicePubB64 } = params;
  if (
    !qr ||
    typeof qr.hostId !== 'string' ||
    !qr.hostId.trim() ||
    typeof qr.hostPubKey !== 'string' ||
    !qr.hostPubKey.trim() ||
    typeof qr.pairX25519Pub !== 'string' ||
    !qr.pairX25519Pub.trim() ||
    typeof qr.pairCode !== 'string' ||
    !qr.pairCode.trim()
  ) {
    throw new Error('配对信息缺少关键字段');
  }
  const hostPubBytes = decodeB64Url(qr.hostPubKey);
  const hostPairXPub = decodeB64Url(qr.pairX25519Pub);
  if (hostPubBytes.length !== 32 || hostPairXPub.length !== 32) {
    throw new Error('配对公钥长度无效');
  }
  if (deriveHostId(hostPubBytes) !== qr.hostId) {
    throw new Error('配对主机标识与公钥不匹配');
  }
  const pHash = pairCodeHash(qr.pairCode);

  const candidates = [...(qr.routes || [])].sort(
    (a, b) => (a.priority ?? 9) - (b.priority ?? 9),
  );
  if (!candidates.some(c => c.kind === 'relay') && qr.relayUrl) {
    candidates.push({
      kind: 'relay',
      baseUrl: `${qr.relayUrl.replace(/\/+$/, '')}/h/${qr.hostId}`,
      priority: 3,
    });
  }

  const attemptRoute = async (route: RouteCandidate, delayMs: number): Promise<PairResult> => {
    if (delayMs > 0) {
      await new Promise(r => setTimeout(r, delayMs));
    }
    let clockOffsetMs = 0;
    const reqTimeout = qr.requireCode6
      ? 120_000
      : route.kind === 'lan' || route.kind === 'tailscale'
        ? 2800
        : 12_000;

    for (let attempt = 0; attempt < 2; attempt++) {
      const tsMs = Date.now() + clockOffsetMs;
      const nonce = randomToken(12);
      const pairBody = {
        pairCode: qr.pairCode,
        deviceName: params.deviceName,
        platform: params.platform,
        devicePubKey: devicePubB64,
        clientXPub: '',
        tsMs,
        nonce,
        signature: '',
      };

      const ephem = generateX25519Keypair();
      pairBody.clientXPub = encodeB64Url(ephem.pub);
      pairBody.signature = signPairRequest(
        devicePriv,
        qr.hostId,
        qr.pairCode,
        devicePubB64,
        pairBody.clientXPub,
        tsMs,
        nonce,
      );
      const encrypted = encryptPairPayload(
        hostPairXPub,
        qr.hostId,
        utf8ToBytes(JSON.stringify(pairBody)),
        ephem,
      );

      const headers: Record<string, string> = {
        'Content-Type': 'application/json',
      };
      if (route.kind === 'relay') {
        const edgeNonce = randomToken(12);
        headers['X-StarHelm-Device-Pub'] = devicePubB64;
        headers['X-StarHelm-Ts'] = String(tsMs);
        headers['X-StarHelm-Nonce'] = edgeNonce;
        headers['X-StarHelm-Pair-Proof'] = computePairProof(
          pHash,
          qr.hostId,
          devicePubB64,
          tsMs,
          edgeNonce,
        );
      }

      const { status, ok, data } = await fetchWithTimeout(
        fetchFn,
        `${route.baseUrl.replace(/\/+$/, '')}/pair`,
        {
          method: 'POST',
          headers,
          body: JSON.stringify({
            hostId: qr.hostId,
            devicePubKey: devicePubB64,
            clientXPub: encrypted.clientXPub,
            nonce: encrypted.nonce,
            ciphertext: encrypted.ciphertext,
          }),
        },
        reqTimeout,
        async res => {
          const json = (await res.json().catch(() => ({}))) as {
            status?: string;
            deviceId?: string;
            hostId?: string;
            hostName?: string;
            hostPubKey?: string;
            confirmCode6?: string;
            hostSignature?: string;
            code?: string;
            serverTimeMs?: number;
            error?: string;
          };
          return { status: res.status, ok: res.ok, data: json };
        },
      );

      if (status === 401 && data.code === 'clock_skew' && typeof data.serverTimeMs === 'number' && attempt === 0) {
        clockOffsetMs = data.serverTimeMs - Date.now();
        continue;
      }
      if (!ok || data.status !== 'paired' || !data.deviceId) {
        throw new Error(data.error || `配对失败 (HTTP ${status})`);
      }
      const okMsg = utf8ToBytes(
        `starhelm-pair-ok-v1|${qr.hostId}|${devicePubB64}|${data.deviceId}|${data.confirmCode6 || ''}`,
      );
      if (!data.hostSignature || !verifyEd25519(hostPubBytes, okMsg, data.hostSignature)) {
        throw new Error('桌面端身份签名校验失败，已中止配对');
      }
      return {
        host: {
          hostId: qr.hostId,
          hostName: data.hostName || qr.hostName || 'StarHelm 电脑',
          hostPubKey: qr.hostPubKey,
          deviceId: data.deviceId,
          relayUrl: qr.relayUrl || '',
          lastRoutes: candidates,
          lastConnectedAt: Date.now(),
        },
        confirmCode6: data.confirmCode6 || '',
      };
    }
    throw new Error('配对超时，请刷新电脑端二维码后重试');
  };

  // Race routes in parallel (give LAN a brief 350ms head-start over Relay) so dead virtual NICs never stall pairing.
  const hasLocal = candidates.some(c => c.kind === 'lan' || c.kind === 'tailscale');
  return new Promise<PairResult>((resolve, reject) => {
    let settled = false;
    let remaining = candidates.length;
    let lastErr = '无法连接桌面端，请确认电脑已开启移动连接';
    if (remaining === 0) {
      reject(new Error(lastErr));
      return;
    }
    for (const route of candidates) {
      const delay = hasLocal && route.kind === 'relay' ? 350 : 0;
      attemptRoute(route, delay)
        .then(result => {
          if (!settled) {
            settled = true;
            resolve(result);
          }
        })
        .catch(e => {
          if (!settled) {
            const msg = e instanceof Error ? e.message : String(e);
            if (msg) lastErr = msg;
            remaining--;
            if (remaining <= 0) {
              settled = true;
              reject(new Error(lastErr));
            }
          }
        });
    }
  });
}

export class ConnectClient {
  private host: PairedHostRecord;
  private readonly devicePub: Uint8Array;
  private readonly devicePriv: Uint8Array;
  private readonly devicePubB64: string;
  private readonly hostPubBytes: Uint8Array;
  private readonly fetchFn: typeof fetch;
  private readonly wsCtor: typeof WebSocket;
  private readonly wsOpenTimeoutMs: number;
  private readonly onStatusChange?: (s: ConnectionSnapshot) => void;
  private readonly onEvent?: (ev: WSEventMessage) => void;
  private readonly onRevoked?: () => void;
  private readonly onRoutesUpdated?: (routes: RouteCandidate[]) => void;

  private session: ActiveSession | null = null;
  private closedSessionIds = new Set<string>();
  private wsSessionId = '';
  private clockOffsetMs = 0;
  private ws: WebSocket | null = null;
  private c2sSeq = 0;
  private lastS2CSeq = 0;
  private lastEventSeq = 0;
  private openTimeout: ReturnType<typeof setTimeout> | null = null;
  private pingTimer: ReturnType<typeof setInterval> | null = null;
  private pongTimeout: ReturnType<typeof setTimeout> | null = null;
  private pongDeadlineMs = 0;
  private pendingPongResolvers: Array<(ok: boolean) => void> = [];
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private reconnectAttempts = 0;
  private stopped = false;
  private connectingPromise: Promise<ActiveSession> | null = null;
  private connectingStartedAtMs = 0;
  private connectAttemptGen = 0;
  private status: ConnectionSnapshot = { state: 'disconnected' };

  constructor(opts: ConnectClientOptions) {
    this.host = opts.host;
    this.devicePub = opts.devicePub;
    this.devicePriv = opts.devicePriv;
    this.devicePubB64 = opts.devicePubB64;
    this.hostPubBytes = decodeB64Url(opts.host.hostPubKey);
    this.fetchFn = opts.fetchImpl || fetch;
    this.wsCtor = opts.wsCtor || WebSocket;
    this.wsOpenTimeoutMs =
      typeof opts.wsOpenTimeoutMs === 'number' && opts.wsOpenTimeoutMs > 0
        ? Math.floor(opts.wsOpenTimeoutMs)
        : 10_000;
    this.onStatusChange = opts.onStatusChange;
    this.onEvent = opts.onEvent;
    this.onRevoked = opts.onRevoked;
    this.onRoutesUpdated = opts.onRoutesUpdated;
  }

  public getStatus(): ConnectionSnapshot {
    return this.status;
  }

  public getClockOffsetMs(): number {
    return this.clockOffsetMs;
  }

  public updateHost(next: PairedHostRecord): void {
    this.host = next;
  }

  private setStatus(next: ConnectionSnapshot): void {
    this.status = next;
    this.onStatusChange?.(next);
  }

  private nowMs(): number {
    return Date.now() + this.clockOffsetMs;
  }

  private markSessionClosed(sessionId?: string | null): void {
    const sid = String(sessionId || '').trim();
    if (!sid) return;
    this.closedSessionIds.add(sid);
    if (this.closedSessionIds.size > 32) {
      const oldest = this.closedSessionIds.values().next().value;
      if (oldest) this.closedSessionIds.delete(oldest);
    }
  }

  private buildEdgeHeaders(routeKind: RouteKind): Record<string, string> {
    if (routeKind !== 'relay') return {};
    const tsMs = this.nowMs();
    const nonce = randomToken(12);
    return {
      'X-StarHelm-Device-Pub': this.devicePubB64,
      'X-StarHelm-Ts': String(tsMs),
      'X-StarHelm-Nonce': nonce,
      'X-StarHelm-Sig': signEdgeAuth(this.devicePriv, this.host.hostId, tsMs, nonce),
    };
  }

  private effectiveRelayUrl(): string {
    return (this.host.relayUrl || DEFAULT_CONNECT_RELAY_URL).trim().replace(/\/+$/, '');
  }

  private async fetchRelayRoutes(signal?: AbortSignal): Promise<RouteCandidate[]> {
    const relayUrl = this.effectiveRelayUrl();
    if (!relayUrl || signal?.aborted) return [];
    for (let attempt = 0; attempt < 2; attempt++) {
      if (signal?.aborted) return [];
      try {
        const { status, ok, data } = await fetchWithTimeout(
          this.fetchFn,
          `${relayUrl}/v1/hosts/${this.host.hostId}/routes`,
          { method: 'GET', headers: this.buildEdgeHeaders('relay'), signal },
          4000,
          async res => {
            const json = (await res.json().catch(() => ({}))) as {
              online?: boolean;
              routes?: RouteCandidate[];
              code?: string;
              serverTimeMs?: number;
            };
            return { status: res.status, ok: res.ok, data: json };
          },
        );
        if (signal?.aborted) return [];
        if (status === 401 && data.code === 'clock_skew' && typeof data.serverTimeMs === 'number' && attempt === 0) {
          this.clockOffsetMs = data.serverTimeMs - Date.now();
          continue;
        }
        if (status === 403) {
          // Never wipe local pairing on a Relay edge 403 alone (e.g. desktop restart sync_state race or transient edge error);
          // only authoritative Desktop handshake (`device_revoked`) or E2EE WS `revoked` event may revoke pairing.
          return [];
        }
        if (ok && data.online && Array.isArray(data.routes)) {
          this.onRoutesUpdated?.(data.routes);
          return data.routes;
        }
        return [];
      } catch {
        return [];
      }
    }
    return [];
  }

  private async probeRoute(
    route: RouteCandidate,
    signal?: AbortSignal,
  ): Promise<{ route: RouteCandidate; latencyMs: number }> {
    if (signal?.aborted) throw new Error('route probe aborted');
    const t0 = Date.now();
    const headers = this.buildEdgeHeaders(route.kind);
    const probe = await fetchWithTimeout(
      this.fetchFn,
      `${route.baseUrl.replace(/\/+$/, '')}/health`,
      { method: 'GET', headers, signal },
      route.kind === 'lan' ? 1800 : 3500,
      async res => {
        if (res.status === 401) {
          const data = (await res.json().catch(() => ({}))) as { code?: string; serverTimeMs?: number };
          return { status: res.status, ok: res.ok, data };
        }
        return { status: res.status, ok: res.ok, data: null as { code?: string; serverTimeMs?: number } | null };
      },
    );
    if (probe.status === 401 && probe.data) {
      if (probe.data.code === 'clock_skew' && typeof probe.data.serverTimeMs === 'number') {
        if (signal?.aborted) throw new Error('route probe aborted');
        this.clockOffsetMs = probe.data.serverTimeMs - Date.now();
        const res2 = await fetchWithTimeout(
          this.fetchFn,
          `${route.baseUrl.replace(/\/+$/, '')}/health`,
          { method: 'GET', headers: this.buildEdgeHeaders(route.kind), signal },
          3000,
        );
        if (!res2.ok) throw new Error(`HTTP ${res2.status}`);
        return { route, latencyMs: Date.now() - t0 };
      }
    }
    if (!probe.ok) throw new Error(`HTTP ${probe.status}`);
    return { route, latencyMs: Date.now() - t0 };
  }

  /**
   * Races candidate routes with a 400ms LAN priority head-start so local/Tailscale direct paths win
   * whenever reachable, while seamlessly falling back to Relay on 4G/5G or isolated Wi-Fi.
   * Cached LAN routes in `host.lastRoutes` are probed immediately in parallel with `fetchRelayRoutes()`
   * so offline LAN environments never stall waiting for an unreachable relay to time out.
   */
  public async selectBestRoute(): Promise<{ route: RouteCandidate; latencyMs: number }> {
    const startedAt = Date.now();
    const routeKey = (r: RouteCandidate) => `${r.kind}|${r.baseUrl.replace(/\/+$/, '')}`;
    let routeSelected = false;
    const controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    const signal = controller?.signal;
    const markSelected = () => {
      if (routeSelected) return;
      routeSelected = true;
      try {
        controller?.abort();
      } catch {}
    };

    const raceList = (list: RouteCandidate[]) =>
      new Promise<{ route: RouteCandidate; latencyMs: number }>((resolve, reject) => {
        if (routeSelected || signal?.aborted) {
          reject(new Error('route already selected'));
          return;
        }
        if (list.length === 0) {
          reject(new Error('no routes'));
          return;
        }
        let fails = 0;
        for (const r of list) {
          this.probeRoute(r, signal)
            .then(resolve)
            .catch(() => {
              fails++;
              if (fails >= list.length) reject(new Error('all probes failed'));
            });
        }
      });

    // Probe cached LAN routes immediately in parallel with fetching relay routes
    const cachedLanRoutes: RouteCandidate[] = [];
    const cachedLanKeys = new Set<string>();
    for (const r of this.host.lastRoutes || []) {
      if (r.kind !== 'lan' || !r.baseUrl) continue;
      const k = routeKey(r);
      if (cachedLanKeys.has(k)) continue;
      cachedLanKeys.add(k);
      cachedLanRoutes.push(r);
    }

    const relayRoutesPromise = this.fetchRelayRoutes(signal);
    const cachedLanPromise = cachedLanRoutes.length > 0 ? raceList(cachedLanRoutes) : null;
    let cachedLanDone = cachedLanPromise === null;
    if (cachedLanPromise) {
      cachedLanPromise.then(
        () => {
          cachedLanDone = true;
          markSelected();
        },
        () => {
          cachedLanDone = true;
        },
      );
    }

    const discoveredPromise = (async (): Promise<{ route: RouteCandidate; latencyMs: number }> => {
      const relayRoutes = await relayRoutesPromise;
      if (routeSelected || signal?.aborted) {
        throw new Error('route already selected');
      }
      const merged: RouteCandidate[] = [];
      const seen = new Set<string>();
      const add = (r: RouteCandidate) => {
        const key = routeKey(r);
        if (!r.baseUrl || seen.has(key)) return;
        seen.add(key);
        merged.push(r);
      };
      for (const r of relayRoutes) add(r);
      for (const r of this.host.lastRoutes || []) add(r);
      const effRelay = this.effectiveRelayUrl();
      if (effRelay) {
        add({
          kind: 'relay',
          baseUrl: `${effRelay}/h/${this.host.hostId}`,
          priority: 3,
        });
      }

      const extraLanRoutes = merged.filter(r => r.kind === 'lan' && !cachedLanKeys.has(routeKey(r)));
      const otherRoutes = merged.filter(r => r.kind !== 'lan');
      const hasAnyLan = cachedLanRoutes.length > 0 || extraLanRoutes.length > 0;

      const extraLanPromise = extraLanRoutes.length > 0 ? raceList(extraLanRoutes) : null;
      if (extraLanPromise) {
        extraLanPromise.then(
          () => {
            markSelected();
          },
          () => {},
        );
      }

      if (otherRoutes.length === 0) {
        if (extraLanPromise) return await extraLanPromise;
        throw new Error('no additional routes');
      }

      if (!hasAnyLan) {
        return await raceList(otherRoutes);
      }

      // Give LAN routes a 400ms head-start from selectBestRoute() start; start non-LAN immediately if all LAN probes fail earlier
      const waitForOtherStart = new Promise<void>((resolve, reject) => {
        if (routeSelected || signal?.aborted) {
          reject(new Error('route already selected'));
          return;
        }
        const remainingMs = Math.max(0, 400 - (Date.now() - startedAt));
        if (remainingMs === 0 || (cachedLanDone && !extraLanPromise)) {
          resolve();
          return;
        }
        let settled = false;
        let t: ReturnType<typeof setTimeout> | null = null;
        const cleanup = () => {
          if (t) {
            clearTimeout(t);
            t = null;
          }
          signal?.removeEventListener('abort', onAbort);
        };
        const onAbort = () => {
          if (settled) return;
          settled = true;
          cleanup();
          reject(new Error('route already selected'));
        };
        const done = () => {
          if (settled) return;
          settled = true;
          cleanup();
          if (routeSelected || signal?.aborted) {
            reject(new Error('route already selected'));
            return;
          }
          resolve();
        };
        signal?.addEventListener('abort', onAbort, { once: true });
        t = setTimeout(done, remainingMs);
        const lanPending: Promise<unknown>[] = [];
        if (cachedLanPromise) lanPending.push(cachedLanPromise);
        if (extraLanPromise) lanPending.push(extraLanPromise);
        if (lanPending.length > 0) {
          Promise.allSettled(lanPending).then(results => {
            if (routeSelected || signal?.aborted) {
              onAbort();
            } else if (results.every(r => r.status === 'rejected')) {
              done();
            }
          });
        }
      });

      const delayedOthers = waitForOtherStart.then(() => {
        if (routeSelected || signal?.aborted) {
          throw new Error('route already selected');
        }
        return raceList(otherRoutes);
      });
      if (extraLanPromise) {
        return await Promise.any([extraLanPromise, delayedOthers]);
      }
      return await delayedOthers;
    })();

    const winner = cachedLanPromise
      ? await Promise.any([cachedLanPromise, discoveredPromise])
      : await discoveredPromise;
    markSelected();
    return winner;
  }

  public async connect(opts?: { silent?: boolean; force?: boolean }): Promise<ActiveSession> {
    this.stopped = false;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    const staleInFlight =
      this.connectingPromise !== null &&
      Date.now() - this.connectingStartedAtMs > 15_000;
    if (this.connectingPromise && !opts?.force && !staleInFlight) {
      return this.connectingPromise;
    }

    const gen = ++this.connectAttemptGen;
    if (opts?.force || staleInFlight) {
      this.reconnectAttempts = 0;
      this.session = null;
      this.closeWebSocketOnly();
    }
    this.connectingStartedAtMs = Date.now();

    const attemptPromise = (async () => {
      if (!(opts?.silent && this.status.state === 'offline')) {
        this.setStatus({ ...this.status, state: 'connecting', error: undefined });
      }
      try {
        const { route, latencyMs } = await this.selectBestRoute();
        if (this.stopped || gen !== this.connectAttemptGen) {
          throw new Error('连接尝试已被取消');
        }
        const sess = await this.performHandshake(route);
        if (this.stopped || gen !== this.connectAttemptGen) {
          throw new Error('连接尝试已被取消');
        }
        this.session = sess;
        this.reconnectAttempts = 0;
        this.setStatus({
          state: 'connected',
          routeKind: route.kind,
          baseUrl: route.baseUrl,
          latencyMs,
          lastSyncedAt: Date.now(),
        });
        this.openWebSocket(sess);
        return sess;
      } catch (err) {
        if (!this.stopped && gen === this.connectAttemptGen) {
          const msg = err instanceof Error ? err.message : String(err);
          this.setStatus({
            ...this.status,
            state: 'offline',
            error: msg,
          });
          this.scheduleReconnect();
        }
        throw err;
      } finally {
        if (gen === this.connectAttemptGen) {
          this.connectingPromise = null;
          this.connectingStartedAtMs = 0;
        }
      }
    })();

    this.connectingPromise = attemptPromise;
    return attemptPromise;
  }

  private async performHandshake(route: RouteCandidate): Promise<ActiveSession> {
    for (let attempt = 0; attempt < 2; attempt++) {
      const clientX = generateX25519Keypair();
      const clientXPubB64 = encodeB64Url(clientX.pub);
      const tsMs = this.nowMs();
      const nonce = randomToken(12);
      const sig = signHandshakeRequest(
        this.devicePriv,
        this.host.hostId,
        this.devicePubB64,
        clientXPubB64,
        tsMs,
        nonce,
      );
      const { status, ok, data } = await fetchWithTimeout(
        this.fetchFn,
        `${route.baseUrl.replace(/\/+$/, '')}/api/handshake`,
        {
          method: 'POST',
          headers: {
            'Content-Type': 'application/json',
            ...this.buildEdgeHeaders(route.kind),
          },
          body: JSON.stringify({
            hostId: this.host.hostId,
            devicePubKey: this.devicePubB64,
            clientXPub: clientXPubB64,
            tsMs,
            nonce,
            signature: sig,
            bindReqNonce: true,
          }),
        },
        8000,
        async res => {
          const json = (await res.json().catch(() => ({}))) as {
            sessionId?: string;
            token?: string;
            hostXPub?: string;
            hostSignature?: string;
            expiresAtMs?: number;
            serverTimeMs?: number;
            bindReqNonce?: boolean;
            code?: string;
            error?: string;
          };
          return { status: res.status, ok: res.ok, data: json };
        },
      );
      if (status === 401 && data.code === 'clock_skew' && typeof data.serverTimeMs === 'number' && attempt === 0) {
        this.clockOffsetMs = data.serverTimeMs - Date.now();
        continue;
      }
      if (status === 403 && data.code === 'device_revoked') {
        const revokedMsg = '当前手机授权已被电脑端吊销';
        this.stop();
        this.setStatus({
          ...this.status,
          state: 'offline',
          error: revokedMsg,
        });
        this.onRevoked?.();
        throw new Error(revokedMsg);
      }
      if (!ok || !data.sessionId || !data.token || !data.hostXPub || !data.hostSignature) {
        throw new Error(data.error || `握手失败 (HTTP ${status})`);
      }

      const negotiatedBindReqNonce = Boolean(data.bindReqNonce);
      if (pinnedBindReqNonceByHost.get(this.host.hostId) === true && !negotiatedBindReqNonce) {
        throw new Error('检测到握手降级 (bindReqNonce downgrade)：桌面端已启用 bindReqNonce，拒绝降级连接');
      }

      const hostXPub = decodeB64Url(data.hostXPub);
      const th = handshakeTranscriptHash(
        this.host.hostId,
        this.hostPubBytes,
        this.devicePub,
        clientX.pub,
        hostXPub,
        tsMs,
        nonce,
        negotiatedBindReqNonce,
      );
      if (!verifyEd25519(this.hostPubBytes, th, data.hostSignature)) {
        throw new Error('桌面端握手签名校验失败');
      }
      if (negotiatedBindReqNonce) {
        pinnedBindReqNonceByHost.set(this.host.hostId, true);
      }
      const nowMs = Date.now();
      if (typeof data.serverTimeMs === 'number' && data.serverTimeMs > 0) {
        this.clockOffsetMs = data.serverTimeMs - nowMs;
      }
      const localExpiresAtMs =
        data.expiresAtMs && data.serverTimeMs && data.expiresAtMs > data.serverTimeMs
          ? nowMs + (data.expiresAtMs - data.serverTimeMs)
          : data.expiresAtMs
            ? data.expiresAtMs - this.clockOffsetMs
            : nowMs + 3600_000;
      const shared = x25519SharedSecret(clientX.priv, hostXPub);
      const { c2sKey, s2cKey } = deriveSessionKeys(shared, th);
      return {
        sessionId: data.sessionId,
        token: data.token,
        c2sKey,
        s2cKey,
        expiresAtMs: localExpiresAtMs,
        baseUrl: route.baseUrl.replace(/\/+$/, ''),
        routeKind: route.kind,
        bindReqNonce: negotiatedBindReqNonce,
      };
    }
    throw new Error('握手超时');
  }

  /**
   * Executes an E2EE-encrypted mobile RPC call. Automatically performs silent 1-RTT re-handshake
   * on 401 session_expired, invalidates dead sessions with 1-shot route failover on transport/gateway
   * failures for read-only or idempotent calls, and auto-attaches clientRequestId for write idempotency.
   */
  public async call<T = unknown>(
    action: string,
    payload: Record<string, unknown> = {},
    opts?: {
      idempotent?: boolean;
      clientRequestId?: string;
      timeoutMs?: number;
      signal?: AbortSignal;
    },
  ): Promise<T> {
    const clientRequestId =
      opts?.clientRequestId || (opts?.idempotent ? `req_${randomToken(10)}` : undefined);
    const canFailoverRetry =
      Boolean(clientRequestId) || opts?.idempotent === true || isReadOnlyRpcAction(action);

    let clockRetried = false;
    let rekeyRetried = false;

    const invalidateDeadSession = (deadSessionId: string): void => {
      this.markSessionClosed(deadSessionId);
      if (this.session?.sessionId === deadSessionId) {
        this.session = null;
        this.closeWebSocketOnly();
      } else if (this.wsSessionId === deadSessionId) {
        this.closeWebSocketOnly();
      }
    };

    for (let attempt = 0; attempt < 3; attempt++) {
      if (opts?.signal?.aborted) {
        const reason = opts.signal.reason;
        throw reason instanceof Error
          ? reason
          : Object.assign(new Error('请求已取消'), { name: 'AbortError' });
      }
      let sess = this.session;
      if (!sess || Date.now() >= sess.expiresAtMs - 15_000 || this.closedSessionIds.has(sess.sessionId)) {
        // Coalesce concurrent 401 rekeys onto this.connectingPromise when session is already null;
        // only force a new connect when this.session still points to the stale/closed session object.
        const needsForce = Boolean(sess && this.session?.sessionId === sess.sessionId);
        sess = await this.connect(needsForce ? { force: true } : undefined);
      }
      const tsMs = this.nowMs();
      const nonce = randomBytes(12);
      const reqNonceB64 = encodeB64Url(nonce);
      const aad = utf8ToBytes(`${sess.sessionId}|${tsMs}`);
      const plain = utf8ToBytes(
        JSON.stringify({
          action,
          payload,
          ...(clientRequestId ? { clientRequestId } : {}),
        }),
      );
      const ct = encryptAesGcm(sess.c2sKey, nonce, plain, aad);

      let status: number;
      let env: {
        sessionId?: string;
        tsMs?: number;
        nonce?: string;
        ciphertext?: string;
        code?: string;
        serverTimeMs?: number;
        error?: string;
      };
      try {
        ({ status, env } = await fetchWithTimeout(
          this.fetchFn,
          `${sess.baseUrl}/api/rpc`,
          {
            method: 'POST',
            headers: {
              'Content-Type': 'application/json',
              Authorization: `Bearer ${sess.token}`,
              ...this.buildEdgeHeaders(sess.routeKind),
            },
            body: JSON.stringify({
              sessionId: sess.sessionId,
              tsMs,
              nonce: reqNonceB64,
              ciphertext: encodeB64Url(ct),
            }),
            signal: opts?.signal,
          },
          opts?.timeoutMs || 25_000,
          async res => {
            const json = (await res.json().catch(() => ({}))) as {
              sessionId?: string;
              tsMs?: number;
              nonce?: string;
              ciphertext?: string;
              code?: string;
              serverTimeMs?: number;
              error?: string;
            };
            return { status: res.status, env: json };
          },
        ));
      } catch (err) {
        if (opts?.signal?.aborted) {
          throw err;
        }
        invalidateDeadSession(sess.sessionId);
        if (canFailoverRetry && !rekeyRetried) {
          rekeyRetried = true;
          continue;
        }
        throw err;
      }

      if (status === 401) {
        if (env.code === 'clock_skew' && typeof env.serverTimeMs === 'number' && !clockRetried) {
          this.clockOffsetMs = env.serverTimeMs - Date.now();
          clockRetried = true;
          continue;
        }
        // On session_rekey_required / session_expired / any auth rejection:
        // invalidate this sessionId permanently so neither /api/rpc nor /ws can ever reuse it,
        // without clobbering a fresher session already established by a sibling RPC.
        invalidateDeadSession(sess.sessionId);
        if (!rekeyRetried) {
          rekeyRetried = true;
          continue;
        }
        throw new Error(env.error || env.code || '会话续期失败，请重试');
      }

      if (!env.ciphertext || !env.nonce || typeof env.tsMs !== 'number') {
        if (status === 502 || status === 503 || status === 504) {
          invalidateDeadSession(sess.sessionId);
          if (canFailoverRetry && !rekeyRetried) {
            rekeyRetried = true;
            continue;
          }
        }
        throw new Error(env.error || `请求失败 (HTTP ${status})`);
      }
      if (env.sessionId !== sess.sessionId) {
        throw new Error('响应会话标识不匹配');
      }
      const respAAD = utf8ToBytes(
        sess.bindReqNonce
          ? `${env.sessionId}|${env.tsMs}|${reqNonceB64}`
          : `${env.sessionId}|${env.tsMs}`,
      );
      const respPlain = decryptAesGcm(
        sess.s2cKey,
        decodeB64Url(env.nonce),
        decodeB64Url(env.ciphertext),
        respAAD,
      );
      const rpcResp = JSON.parse(bytesToUtf8(respPlain)) as {
        ok: boolean;
        data?: T;
        error?: string;
        code?: string;
      };
      if (!rpcResp.ok) {
        throw new Error(rpcResp.error || rpcResp.code || '请求失败');
      }
      return rpcResp.data as T;
    }
    throw new Error('会话续期失败，请重试');
  }

  public async setSyncPreferredExecHost(hostId: string): Promise<{
    ok?: boolean;
    preferredExecHostId?: string;
    preferredExecHostOnline?: boolean;
    syncSpace?: MobileSyncSpaceInfo;
  }> {
    return this.call<{
      ok?: boolean;
      preferredExecHostId?: string;
      preferredExecHostOnline?: boolean;
      syncSpace?: MobileSyncSpaceInfo;
    }>('setSyncPreferredExecHost', { hostId });
  }

  public async setSyncExecPolicy(
    mode: SyncExecMode,
    hostOrder: string[],
  ): Promise<{
    ok?: boolean;
    execMode?: string;
    execHostOrder?: string[];
    activeExecHostId?: string;
    preferredExecHostId?: string;
    preferredExecHostOnline?: boolean;
    syncSpace?: MobileSyncSpaceInfo;
  }> {
    return this.call<{
      ok?: boolean;
      execMode?: string;
      execHostOrder?: string[];
      activeExecHostId?: string;
      preferredExecHostId?: string;
      preferredExecHostOnline?: boolean;
      syncSpace?: MobileSyncSpaceInfo;
    }>('setSyncExecPolicy', { mode, hostOrder });
  }

  private openWebSocket(sess: ActiveSession): void {
    if (this.closedSessionIds.has(sess.sessionId)) {
      if (this.session?.sessionId === sess.sessionId) {
        this.session = null;
      }
      if (!this.stopped) {
        this.setStatus({ ...this.status, state: 'offline' });
        this.scheduleReconnect();
      }
      return;
    }
    this.closeWebSocketOnly();
    this.c2sSeq = 0;
    this.lastS2CSeq = 0;
    this.wsSessionId = sess.sessionId;

    let wsUrl = `${sess.baseUrl.replace(/^http/, 'ws')}/ws?sid=${encodeURIComponent(sess.sessionId)}&token=${encodeURIComponent(sess.token)}&lastSeq=${this.lastEventSeq}`;
    if (sess.routeKind === 'relay') {
      const tsMs = this.nowMs();
      const nonce = randomToken(12);
      const sig = signEdgeAuth(this.devicePriv, this.host.hostId, tsMs, nonce);
      wsUrl += `&dp=${encodeURIComponent(this.devicePubB64)}&ts=${tsMs}&nonce=${encodeURIComponent(nonce)}&sig=${encodeURIComponent(sig)}`;
    }

    const ws = new this.wsCtor(wsUrl);
    this.ws = ws;
    if (this.openTimeout) {
      clearTimeout(this.openTimeout);
      this.openTimeout = null;
    }
    this.openTimeout = setTimeout(() => {
      this.openTimeout = null;
      if (this.stopped || this.ws !== ws) return;
      if (ws.readyState === 0) {
        this.markSessionClosed(sess.sessionId);
        if (this.session?.sessionId === sess.sessionId) {
          this.session = null;
        }
        this.closeWebSocketOnly();
        this.setStatus({ ...this.status, state: 'offline' });
        this.scheduleReconnect();
      }
    }, this.wsOpenTimeoutMs);

    ws.onopen = () => {
      if (this.stopped || this.ws !== ws) return;
      if (this.openTimeout) {
        clearTimeout(this.openTimeout);
        this.openTimeout = null;
      }
      this.reconnectAttempts = 0;
      this.startHeartbeat();
    };
    ws.onmessage = msgEv => {
      if (this.stopped || this.ws !== ws) return;
      let ev: WSEventMessage;
      try {
        const frame = JSON.parse(String(msgEv.data)) as { seq: number; ciphertext: string };
        if (typeof frame.seq !== 'number' || frame.seq <= this.lastS2CSeq) {
          ws.close();
          return;
        }
        this.lastS2CSeq = frame.seq;
        const pt = decryptAesGcm(
          sess.s2cKey,
          counterNonce(DIR_SERVER_TO_CLIENT, frame.seq),
          decodeB64Url(frame.ciphertext),
          utf8ToBytes(sess.sessionId),
        );
        ev = JSON.parse(bytesToUtf8(pt)) as WSEventMessage;
        if (ev.type === 'pong') {
          if (this.pongTimeout) {
            clearTimeout(this.pongTimeout);
            this.pongTimeout = null;
          }
          this.pongDeadlineMs = 0;
          this.resolvePendingPongs(true);
          return;
        }
        if (ev.type === 'ping') {
          this.sendWS({ seq: 0, type: 'pong', tsMs: this.nowMs() });
          return;
        }
        if (ev.type === 'revoked') {
          this.stop();
          this.onRevoked?.();
          return;
        }
      } catch {
        ws.close();
        return;
      }
      // Never tear down a healthy E2EE WebSocket if a UI listener throws synchronously.
      if (ev.seq && this.lastEventSeq > 0 && ev.seq > this.lastEventSeq + 1 && ev.type !== 'resync_required') {
        const expected = this.lastEventSeq + 1;
        try {
          this.onEvent?.({
            type: 'resync_required',
            seq: ev.seq,
            data: { reason: 'seq_gap', expected, got: ev.seq },
            tsMs: ev.tsMs || this.nowMs(),
          });
        } catch {}
      }
      if (ev.seq && ev.seq > this.lastEventSeq) {
        this.lastEventSeq = ev.seq;
      }
      try {
        this.onEvent?.(ev);
      } catch {}
    };
    ws.onclose = () => {
      if (this.ws !== ws) return;
      if (this.openTimeout) {
        clearTimeout(this.openTimeout);
        this.openTimeout = null;
      }
      this.markSessionClosed(sess.sessionId);
      this.ws = null;
      this.wsSessionId = '';
      if (this.session?.sessionId === sess.sessionId) {
        this.session = null;
      }
      this.clearHeartbeat();
      this.resolvePendingPongs(false);
      if (!this.stopped) {
        this.setStatus({ ...this.status, state: 'offline' });
        this.scheduleReconnect();
      }
    };
    ws.onerror = () => {
      try {
        ws.close();
      } catch {}
    };
  }

  private resolvePendingPongs(ok: boolean): void {
    if (this.pendingPongResolvers.length === 0) return;
    const waiters = this.pendingPongResolvers;
    this.pendingPongResolvers = [];
    for (const resolve of waiters) {
      try {
        resolve(ok);
      } catch {}
    }
  }

  private sendWS(ev: WSEventMessage): boolean {
    const ws = this.ws;
    const sess = this.session;
    if (!ws || !sess || ws.readyState !== 1) return false;
    this.c2sSeq++;
    const ct = encryptAesGcm(
      sess.c2sKey,
      counterNonce(DIR_CLIENT_TO_SERVER, this.c2sSeq),
      utf8ToBytes(JSON.stringify(ev)),
      utf8ToBytes(sess.sessionId),
    );
    try {
      ws.send(JSON.stringify({ seq: this.c2sSeq, ciphertext: encodeB64Url(ct) }));
      return true;
    } catch {
      return false;
    }
  }

  private startHeartbeat(): void {
    this.clearHeartbeat();
    this.pingTimer = setInterval(() => {
      void this.sendProbePing(10_000);
    }, 20_000);
  }

  private sendProbePing(timeoutMs: number): Promise<boolean> {
    if (this.stopped) return Promise.resolve(false);
    const targetWs = this.ws;
    if (!targetWs || targetWs.readyState !== 1) {
      this.connect().catch(() => {});
      return Promise.resolve(false);
    }
    const sent = this.sendWS({ seq: 0, type: 'ping', tsMs: this.nowMs() });
    if (!sent) {
      this.markSessionClosed(this.session?.sessionId || this.wsSessionId);
      this.session = null;
      this.closeWebSocketOnly();
      this.connect({ force: true }).catch(() => {});
      return Promise.resolve(false);
    }
    return new Promise<boolean>(resolve => {
      this.pendingPongResolvers.push(resolve);
      const nextDeadlineMs = Date.now() + timeoutMs;
      if (!this.pongTimeout || nextDeadlineMs < this.pongDeadlineMs) {
        if (this.pongTimeout) clearTimeout(this.pongTimeout);
        this.pongDeadlineMs = nextDeadlineMs;
        const timer = setTimeout(() => {
          if (this.pongTimeout === timer) {
            this.pongTimeout = null;
            this.pongDeadlineMs = 0;
          }
          if (this.stopped || this.ws !== targetWs) {
            resolve(false);
            return;
          }
          this.markSessionClosed(this.session?.sessionId || this.wsSessionId);
          this.session = null;
          this.closeWebSocketOnly();
          this.connect({ force: true }).catch(() => {});
        }, timeoutMs);
        this.pongTimeout = timer;
      }
    });
  }

  /**
   * Called immediately when mobile returns to foreground (AppState -> active):
   * forces reconnect if disconnected or session is expiring, or fires an immediate
   * health ping. Resolves `true` once live (pong received or reconnect succeeded)
   * and `false` if disconnected/reconnecting failed.
   */
  public async onForegroundResume(): Promise<boolean> {
    if (this.stopped) return false;
    if (
      !this.ws ||
      this.ws.readyState !== 1 ||
      !this.session ||
      Date.now() >= this.session.expiresAtMs - 15_000
    ) {
      try {
        await this.connect({ silent: true, force: true });
        return !this.stopped && this.status.state === 'connected';
      } catch {
        return false;
      }
    }
    const timeoutMs = this.status.routeKind === 'lan' ? 2500 : 4500;
    const pongOk = await this.sendProbePing(timeoutMs);
    if (pongOk) return true;
    if (this.connectingPromise && !this.stopped) {
      try {
        await this.connectingPromise;
        return !this.stopped && this.status.state === 'connected';
      } catch {
        return false;
      }
    }
    return false;
  }

  private clearHeartbeat(): void {
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
    if (this.pongTimeout) {
      clearTimeout(this.pongTimeout);
      this.pongTimeout = null;
    }
    this.pongDeadlineMs = 0;
  }

  private closeWebSocketOnly(): void {
    if (this.openTimeout) {
      clearTimeout(this.openTimeout);
      this.openTimeout = null;
    }
    this.clearHeartbeat();
    this.resolvePendingPongs(false);
    if (this.wsSessionId) {
      this.markSessionClosed(this.wsSessionId);
      this.wsSessionId = '';
    }
    if (this.ws) {
      try {
        this.ws.onopen = null;
        this.ws.onmessage = null;
        this.ws.onerror = null;
        this.ws.onclose = null;
        this.ws.close();
      } catch {}
      this.ws = null;
    }
  }

  private scheduleReconnect(): void {
    if (this.stopped || this.reconnectTimer) return;
    const baseDelayMs = Math.min(30_000, 3000 * Math.pow(2, Math.min(this.reconnectAttempts, 3)));
    const jitterFactor = 0.75 + Math.random() * 0.5; // ±25% random jitter
    const delayMs = Math.max(500, Math.round(baseDelayMs * jitterFactor));
    this.reconnectAttempts++;
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      if (!this.stopped) {
        this.connect({ silent: true }).catch(() => {});
      }
    }, delayMs);
  }

  public stop(): void {
    this.stopped = true;
    this.connectAttemptGen++;
    this.connectingPromise = null;
    this.connectingStartedAtMs = 0;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    this.closeWebSocketOnly();
    this.session = null;
  }
}
