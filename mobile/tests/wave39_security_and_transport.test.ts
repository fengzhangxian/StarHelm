import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { ed25519 } from '@noble/curves/ed25519';
import {
  counterNonce,
  decodeB64Url,
  decryptAesGcm,
  deriveSessionKeys,
  DIR_CLIENT_TO_SERVER,
  DIR_SERVER_TO_CLIENT,
  encodeB64Url,
  encryptAesGcm,
  generateX25519Keypair,
  handshakeTranscriptHash,
  randomBytes,
  utf8ToBytes,
  x25519SharedSecret,
} from '../src/crypto/e2ee.ts';
import { ConnectClient } from '../src/transport/client.ts';
import { THEMES, type ThemePalette } from '../src/theme.ts';
import type { PairedHostRecord } from '../src/types.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function parseTsx(relPath: string): { src: string; sf: import('typescript').SourceFile } {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(
    path.basename(relPath),
    src,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX,
  );
  return { src, sf };
}

function extractFunctionSources(relPath: string, names: string[]): string {
  const { src, sf } = parseTsx(relPath);
  const found = new Map<string, string>();
  const want = new Set(names);

  const visit = (node: import('typescript').Node) => {
    if (ts.isFunctionDeclaration(node) && node.name && want.has(node.name.text)) {
      found.set(node.name.text, src.slice(node.getStart(sf), node.getEnd()));
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);

  for (const name of names) {
    assert.ok(found.has(name), `expected function ${name} in ${relPath}`);
  }
  return names.map(n => found.get(n)!).join('\n\n');
}

function compileModuleExports<T extends Record<string, unknown>>(
  code: string,
  bindings: Record<string, unknown>,
  filename: string,
): T {
  const transpiled = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
    fileName: `${filename}.tsx`,
  });
  const exportsObj: Record<string, unknown> = {};
  const argNames = ['exports', ...Object.keys(bindings)];
  const argValues = [exportsObj, ...Object.values(bindings)];
  const runner = vm.runInNewContext(
    `(function(${argNames.join(', ')}) { ${transpiled.outputText} })`,
    {
      console,
      Date,
      Math,
      JSON,
      Promise,
      Set,
      Map,
      RegExp,
      Error,
      String,
      Number,
      Boolean,
      Array,
      Object,
    },
    { filename: `${filename}.js` },
  ) as (...args: unknown[]) => void;
  runner(...argValues);
  return exportsObj as T;
}

describe('W39-D1: WebView <script> breakout XSS hardening (Mermaid & SVG previews)', () => {
  it('MermaidBlock safeJsonForScript & buildMermaidHtml prevent </script> breakout in inline & fullscreen HTML', () => {
    const fnSrc = extractFunctionSources('src/components/MermaidBlock.tsx', [
      'safeJsonForScript',
      'safeCssValue',
      'buildMermaidHtml',
    ]);
    const mod = compileModuleExports<{
      safeJsonForScript: (val: unknown) => string;
      buildMermaidHtml: (code: string, theme: ThemePalette, fullScreen?: boolean) => string;
    }>(
      fnSrc,
      {
        Platform: { OS: 'android' },
        IOS_BUNDLE_DIR: '',
        getGlobalTypography: () => ({ fontPreset: 'system', fontScale: 100 }),
        resolveCssFontFamily: () => 'sans-serif',
      },
      'mermaid_block_w39',
    );

    const baseDark = Object.values(THEMES).find(t => t.mode === 'dark')!;
    const evilCode = 'graph TD\nA["</script><script>alert(1)</script>&\u2028\u2029"] --> B';
    const evilTheme: ThemePalette = {
      ...baseDark,
      mermaid: {
        ...baseDark.mermaid,
        bg: '#000</script><script>alert(2)</script>',
      },
    };

    for (const fullScreen of [false, true]) {
      const html = mod.buildMermaidHtml(evilCode, evilTheme, fullScreen);
      assert.doesNotMatch(html, /<\/script>\s*<script/i, 'must never allow </script><script breakout');
      assert.equal((html.match(/<script\b/gi) || []).length, 1, 'must have exactly one <script> tag');
      assert.equal((html.match(/<\/script>/gi) || []).length, 1, 'must have exactly one </script> tag');

      const scriptMatch = html.match(/<script>([\s\S]*?)<\/script>/i);
      assert.ok(scriptMatch, 'expected single inline script block');
      const scriptBody = scriptMatch[1];
      assert.ok(!scriptBody.includes('\u2028') && !scriptBody.includes('\u2029'), 'must escape U+2028/U+2029');
      assert.ok(scriptBody.includes('\\u003c/script\\u003e\\u003cscript\\u003e'), 'must unicode-escape angle brackets');

      // Ensure the generated JS inside <script> parses cleanly and decodes back to the exact original code
      let capturedCode = '';
      let capturedConfig: Record<string, unknown> | null = null;
      const sandbox = {
        window: {
          mermaid: {
            initialize(cfg: Record<string, unknown>) {
              capturedConfig = cfg;
            },
            render(_id: string, c: string) {
              capturedCode = c;
              return Promise.resolve({ svg: '<svg/>' });
            },
          },
          ReactNativeWebView: { postMessage() {} },
        },
        document: {
          getElementById: () => ({
            style: {},
            textContent: '',
            innerHTML: '',
            scrollHeight: 120,
            querySelector: () => null,
          }),
          createElement: () => ({}),
          head: { appendChild() {} },
        },
        setTimeout: () => 0,
      };
      vm.runInNewContext(scriptBody, sandbox, { filename: 'mermaid_inline_eval.js' });
      assert.equal(capturedCode, evilCode, 'decoded Mermaid code must round-trip losslessly');
      assert.ok(capturedConfig, 'mermaid.initialize must run cleanly');
    }
  });

  it('MarkdownView & FilePreviewModal buildSvgPreviewHtml escape HTML attrs, omit <script>, and block unsafe schemes', () => {
    const targets = [
      'src/components/MarkdownView.tsx',
      'src/components/FilePreviewModal.tsx',
    ] as const;

    for (const relPath of targets) {
      const fnSrc = extractFunctionSources(relPath, [
        'escapeHtmlAttr',
        'isAllowedSvgPreviewUri',
        'buildSvgPreviewHtml',
      ]);
      const mod = compileModuleExports<{
        buildSvgPreviewHtml: (uri: string, bg: string) => string;
      }>(fnSrc, {}, path.basename(relPath, '.tsx'));

      // Allowed: data:image/svg+xml
      const dataSvgHtml = mod.buildSvgPreviewHtml('data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=', '#111111');
      assert.doesNotMatch(dataSvgHtml, /<script\b/i, `${relPath}: must not emit <script>`);
      assert.match(dataSvgHtml, /<img src="data:image\/svg\+xml;base64,PHN2Zz48L3N2Zz4=" alt="SVG"\/>/);

      // Allowed: https/http/file with attribute-breakout payload
      const breakoutUri = 'https://example.com/a.svg?x="><script>alert(1)</script>&y=\'1\'';
      const breakoutHtml = mod.buildSvgPreviewHtml(breakoutUri, '#111111');
      assert.doesNotMatch(breakoutHtml, /<script\b/i, `${relPath}: breakout URI must not create <script>`);
      assert.doesNotMatch(breakoutHtml, /<\/script>/i, `${relPath}: breakout URI must not emit </script>`);
      assert.ok(
        breakoutHtml.includes('&quot;&gt;&lt;script&gt;alert(1)&lt;/script&gt;&amp;y=&#39;1&#39;'),
        `${relPath}: must HTML-attribute-escape & " ' < >`,
      );

      const fileHtml = mod.buildSvgPreviewHtml('file:///tmp/diagram.svg', '#ffffff');
      assert.doesNotMatch(fileHtml, /<script\b/i);
      assert.match(fileHtml, /<img src="file:\/\/\/tmp\/diagram\.svg"/);

      const httpHtml = mod.buildSvgPreviewHtml('http://127.0.0.1:8080/icon.svg', '#ffffff');
      assert.doesNotMatch(httpHtml, /<script\b/i);
      assert.match(httpHtml, /<img src="http:\/\/127\.0\.0\.1:8080\/icon\.svg"/);

      // Blocked schemes: javascript:, vbscript:, data:text/html, malformed data:image/svg+xml
      const blockedUris = [
        'javascript:alert(1)',
        '  JaVaScRiPt:alert(1)',
        'vbscript:msgbox(1)',
        'data:text/html,<script>alert(1)</script>',
        'data:image/svg+xml</script><script>alert(1)</script>',
        '',
      ];
      for (const bad of blockedUris) {
        const html = mod.buildSvgPreviewHtml(bad, '#000000');
        assert.doesNotMatch(html, /<script\b/i, `${relPath}: blocked URI must not emit <script>`);
        assert.doesNotMatch(html, /<img\b/i, `${relPath}: blocked URI (${bad}) must not emit <img>`);
        assert.doesNotMatch(html, /javascript:/i, `${relPath}: blocked URI must not reflect javascript:`);
        assert.match(html, /不支持预览该图片地址/, `${relPath}: blocked URI must render fallback text`);
      }
    }
  });

  it('MarkdownView and FilePreviewModal disable JS on SVG preview WebViews and keep FilePreviewModal hardened', () => {
    const mdSrc = readMobileFile('src/components/MarkdownView.tsx');
    const svgViewBlock = mdSrc.match(/<NativeSvgWebView[\s\S]*?\/>/);
    assert.ok(svgViewBlock, 'expected <NativeSvgWebView ... /> in MarkdownView.tsx');
    assert.match(svgViewBlock[0], /javaScriptEnabled=\{false\}/);

    const modalSrc = readMobileFile('src/components/FilePreviewModal.tsx');
    const modalSvgBlock = modalSrc.match(/\{isSvgWebView && NativeWebView \?\s*\(\s*<NativeWebView[\s\S]*?\/>/);
    assert.ok(modalSvgBlock, 'expected SVG <NativeWebView ... /> in FilePreviewModal.tsx');
    assert.match(modalSvgBlock[0], /buildSvgPreviewHtml\(payload\.dataUrl,\s*theme\.bg\)/);
    assert.match(modalSvgBlock[0], /javaScriptEnabled=\{false\}/);
    // Keep Wave-29 invariant: allowUniversalAccessFromFileURLs stays removed (defaults to false)
    assert.doesNotMatch(modalSrc, /allowUniversalAccessFromFileURLs/);
  });
});

class ControlledWebSocket {
  static instances: ControlledWebSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  url: string;
  sentFrames: string[] = [];
  onSend?: (ws: ControlledWebSocket, raw: string) => void;

  constructor(url: string) {
    this.url = url;
    ControlledWebSocket.instances.push(this);
    setTimeout(() => {
      if (this.readyState === 0) {
        this.readyState = 1;
        this.onopen?.();
      }
    }, 5);
  }

  send(data: string) {
    this.sentFrames.push(data);
    this.onSend?.(this, data);
  }

  close() {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.onclose?.();
  }
}

describe('W39-D2: ConnectClient local-clock expiresAtMs & sendProbePing shortest-deadline protection', () => {
  it('converts server-clock expiresAtMs to local clock when phone is 2h ahead and reuses session on call() & onForegroundResume()', async () => {
    ControlledWebSocket.instances = [];
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-w39-clock';
    const skewMs = -2 * 3600_000; // desktop is 2h behind phone (phone is 2h ahead)

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Desktop-Skew',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-skew-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'lan', baseUrl: 'http://192.168.1.99:9900', priority: 1 }],
    };

    let handshakeCount = 0;
    let rpcCount = 0;
    let activeS2cKey: Uint8Array | null = null;
    let activeC2sKey: Uint8Array | null = null;
    let activeSessionId = '';
    let s2cSeq = 0;

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(
          JSON.stringify({
            online: true,
            routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.99:9900', priority: 1 }],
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
          bindReqNonce?: boolean;
        };
        const serverNow = Date.now() + skewMs;
        const hostX = generateX25519Keypair();
        const clientXPub = decodeB64Url(req.clientXPub);
        const bindReqNonce = Boolean(req.bindReqNonce);
        const th = handshakeTranscriptHash(
          hostId,
          hostPub,
          devPub,
          clientXPub,
          hostX.pub,
          req.tsMs,
          req.nonce,
          bindReqNonce,
        );
        const shared = x25519SharedSecret(hostX.priv, clientXPub);
        const keys = deriveSessionKeys(shared, th);
        activeC2sKey = keys.c2sKey;
        activeS2cKey = keys.s2cKey;
        activeSessionId = `sess-clock-${handshakeCount}`;
        const hostSignature = encodeB64Url(ed25519.sign(th, hostPriv));
        return new Response(
          JSON.stringify({
            sessionId: activeSessionId,
            token: `tok-${handshakeCount}`,
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature,
            serverTimeMs: serverNow,
            expiresAtMs: serverNow + 3600_000,
            bindReqNonce,
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/api/rpc')) {
        rpcCount++;
        const req = JSON.parse(String(init?.body || '{}')) as {
          sessionId: string;
          tsMs: number;
          nonce: string;
          ciphertext: string;
        };
        assert.equal(req.sessionId, activeSessionId);
        // Phone should send server-aligned tsMs (within ~5s of Date.now() + skewMs)
        const serverNow = Date.now() + skewMs;
        assert.ok(Math.abs(req.tsMs - serverNow) < 5000, `RPC tsMs should align with server clock, diff=${req.tsMs - serverNow}`);

        const reqAad = utf8ToBytes(`${req.sessionId}|${req.tsMs}`);
        const reqPlain = decryptAesGcm(activeC2sKey!, decodeB64Url(req.nonce), decodeB64Url(req.ciphertext), reqAad);
        const parsedReq = JSON.parse(new TextDecoder().decode(reqPlain)) as { action: string };

        const respNonce = randomBytes(12);
        const respTsMs = Date.now() + skewMs;
        const respAad = utf8ToBytes(`${req.sessionId}|${respTsMs}|${req.nonce}`);
        const respPlain = utf8ToBytes(JSON.stringify({ ok: true, data: { echo: parsedReq.action } }));
        const respCt = encryptAesGcm(activeS2cKey!, respNonce, respPlain, respAad);
        return new Response(
          JSON.stringify({
            sessionId: req.sessionId,
            tsMs: respTsMs,
            nonce: encodeB64Url(respNonce),
            ciphertext: encodeB64Url(respCt),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('not found', { status: 404 });
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      wsCtor: ControlledWebSocket as unknown as typeof WebSocket,
    });

    try {
      const beforeMs = Date.now();
      const sess = await client.connect();
      const afterMs = Date.now();

      assert.equal(handshakeCount, 1);
      // Local expiresAtMs must be ~now + 3600_000 (NOT server's now - 2h + 1h = now - 1h!)
      assert.ok(
        sess.expiresAtMs >= beforeMs + 3600_000 - 5000 && sess.expiresAtMs <= afterMs + 3600_000 + 5000,
        `expected local expiresAtMs ~now+3600s, got delta=${sess.expiresAtMs - afterMs}`,
      );
      assert.ok(
        Math.abs(client.getClockOffsetMs() - skewMs) < 5000,
        `expected clockOffsetMs ~-2h, got ${client.getClockOffsetMs()}`,
      );

      // Subsequent RPC call must reuse the existing session without re-handshaking
      const res = await client.call<{ echo: string }>('mobile.snapshot');
      assert.equal(res.echo, 'mobile.snapshot');
      assert.equal(handshakeCount, 1, 'call() must reuse local-clock session without re-handshaking');
      assert.equal(rpcCount, 1);

      // Wait for ControlledWebSocket to finish async open (5ms) so WS is live before foreground resume
      await new Promise(r => setTimeout(r, 20));
      // Hook WS to answer ping with an encrypted pong
      const ws = ControlledWebSocket.instances[ControlledWebSocket.instances.length - 1];
      assert.ok(ws && ws.readyState === 1, 'expected open WebSocket');
      ws.onSend = (sock, raw) => {
        const frame = JSON.parse(raw) as { seq: number; ciphertext: string };
        const pt = decryptAesGcm(
          activeC2sKey!,
          counterNonce(DIR_CLIENT_TO_SERVER, frame.seq),
          decodeB64Url(frame.ciphertext),
          utf8ToBytes(activeSessionId),
        );
        const msg = JSON.parse(new TextDecoder().decode(pt)) as { type: string };
        if (msg.type === 'ping') {
          s2cSeq++;
          const pongCt = encryptAesGcm(
            activeS2cKey!,
            counterNonce(DIR_SERVER_TO_CLIENT, s2cSeq),
            utf8ToBytes(JSON.stringify({ seq: 0, type: 'pong', tsMs: Date.now() + skewMs })),
            utf8ToBytes(activeSessionId),
          );
          setTimeout(() => {
            sock.onmessage?.({ data: JSON.stringify({ seq: s2cSeq, ciphertext: encodeB64Url(pongCt) }) });
          }, 5);
        }
      };

      const resumed = await client.onForegroundResume();
      assert.equal(resumed, true);
      assert.equal(handshakeCount, 1, 'onForegroundResume() must probe live WS without re-handshaking');
    } finally {
      client.stop();
    }
  });

  it('sendProbePing preserves an active shorter deadline when a longer heartbeat ping arrives', async () => {
    ControlledWebSocket.instances = [];
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-w39-probe';

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Desktop-Probe',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-probe-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'lan', baseUrl: 'http://192.168.1.98:9900', priority: 1 }],
    };

    let handshakeCount = 0;
    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(
          JSON.stringify({
            online: true,
            routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.98:9900', priority: 1 }],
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
          bindReqNonce?: boolean;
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
          Boolean(req.bindReqNonce),
        );
        return new Response(
          JSON.stringify({
            sessionId: `sess-probe-${handshakeCount}`,
            token: `tok-${handshakeCount}`,
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature: encodeB64Url(ed25519.sign(th, hostPriv)),
            serverTimeMs: Date.now(),
            expiresAtMs: Date.now() + 3600_000,
            bindReqNonce: Boolean(req.bindReqNonce),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('not found', { status: 404 });
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      wsCtor: ControlledWebSocket as unknown as typeof WebSocket,
    });

    type PrivateClient = {
      sendProbePing: (timeoutMs: number) => Promise<boolean>;
      pongDeadlineMs: number;
      pongTimeout: ReturnType<typeof setTimeout> | null;
    };
    const priv = client as unknown as PrivateClient;

    try {
      await client.connect();
      // Wait for ControlledWebSocket to finish its async open (5ms)
      await new Promise(r => setTimeout(r, 20));
      assert.equal(priv.pongDeadlineMs, 0);

      // 1. Call sendProbePing(2500) followed immediately by sendProbePing(10000):
      //    deadline must stay near ~2500ms, NOT be clobbered to ~10000ms.
      const t0 = Date.now();
      const p2500 = priv.sendProbePing(2500);
      const deadlineAfter2500 = priv.pongDeadlineMs;
      assert.ok(deadlineAfter2500 >= t0 + 2400 && deadlineAfter2500 <= t0 + 2800);

      const p10000 = priv.sendProbePing(10_000);
      assert.equal(
        priv.pongDeadlineMs,
        deadlineAfter2500,
        'longer 10s heartbeat ping must not extend active 2500ms probe deadline',
      );

      // 2. Now call a shorter 120ms probe: it MUST replace the 2500ms deadline and fire quickly
      const tShort = Date.now();
      const pShort = priv.sendProbePing(120);
      assert.ok(
        priv.pongDeadlineMs < deadlineAfter2500 && priv.pongDeadlineMs <= tShort + 250,
        'shorter probe must tighten an active longer deadline',
      );

      const results = await Promise.all([p2500, p10000, pShort]);
      const elapsed = Date.now() - tShort;
      assert.deepEqual(results, [false, false, false]);
      assert.ok(elapsed < 1200, `shorter probe should time out promptly, took ${elapsed}ms`);
      assert.equal(priv.pongDeadlineMs, 0, 'pongDeadlineMs must reset to 0 after timeout/close');
    } finally {
      client.stop();
    }
  });
});

describe('W39-D3: InlinePreviewImage .catch() guards on resolveImageUri', () => {
  it('clears loading and sets failed=true without unhandled rejection on initial load & retry rejections', async () => {
    const fnSrc = extractFunctionSources('src/components/MarkdownView.tsx', [
      'isSvgImageUri',
      'InlinePreviewImage',
    ]);

    const unhandled: unknown[] = [];
    const onUnhandled = (reason: unknown) => unhandled.push(reason);
    process.on('unhandledRejection', onUnhandled);

    try {
      // Minimal React harness capturing hooks and rendered props for InlinePreviewImage
      const runHarness = (
        resolveImageUri: (...args: unknown[]) => Promise<string | null>,
        target: string,
      ) => {
        const states: unknown[] = [];
        const refs: Array<{ current: unknown }> = [];
        const effects: Array<() => void | (() => void)> = [];
        const cleanups: Array<() => void> = [];
        let stateIdx = 0;
        let refIdx = 0;
        let lastTree: unknown = null;

        const ReactStub = {
          createElement(type: unknown, props: Record<string, unknown> | null, ...children: unknown[]) {
            return { type, props: props || {}, children };
          },
        };

        const mod = compileModuleExports<{
          InlinePreviewImage: (props: Record<string, unknown>) => unknown;
        }>(
          fnSrc,
          {
            React: ReactStub,
            useState(init: unknown) {
              const i = stateIdx++;
              if (i >= states.length) states[i] = typeof init === 'function' ? (init as () => unknown)() : init;
              const setter = (val: unknown) => {
                states[i] = typeof val === 'function' ? (val as (p: unknown) => unknown)(states[i]) : val;
              };
              return [states[i], setter];
            },
            useRef(init: unknown) {
              const i = refIdx++;
              if (i >= refs.length) refs[i] = { current: init };
              return refs[i];
            },
            useEffect(cb: () => void | (() => void)) {
              effects.push(cb);
            },
            usePreviewActions: () => ({
              resolveImageUri,
              openImagePreview: () => {},
              online: true,
            }),
            NativeSvgWebView: null,
            buildSvgPreviewHtml: () => '',
            Pressable: 'Pressable',
            View: 'View',
            Image: 'Image',
            Text: 'Text',
            ActivityIndicator: 'ActivityIndicator',
            Ionicons: 'Ionicons',
            styles: { imgCard: {}, imgPlaceholder: {}, imgView: {} },
          },
          'inline_preview_image_w39',
        );

        const darkTheme = Object.values(THEMES).find(t => t.mode === 'dark')!;
        const render = () => {
          stateIdx = 0;
          refIdx = 0;
          effects.length = 0;
          lastTree = mod.InlinePreviewImage({ theme: darkTheme, target, alt: 'demo' });
          return lastTree;
        };

        const runEffects = () => {
          for (const eff of effects) {
            const c = eff();
            if (typeof c === 'function') cleanups.push(c);
          }
        };

        const unmount = () => {
          while (cleanups.length) cleanups.pop()?.();
        };

        // State order in InlinePreviewImage: [0]=uri, [1]=loading, [2]=failed, [3]=proxyTried, [4]=aspectRatio
        return {
          render,
          runEffects,
          unmount,
          getState: () => ({
            uri: states[0] as string | null,
            loading: states[1] as boolean,
            failed: states[2] as boolean,
            proxyTried: states[3] as boolean,
          }),
        };
      };

      const flush = () => new Promise<void>(r => setTimeout(r, 20));

      // Case 1: Initial resolveImageUri rejects -> loading=false, failed=true, uri=null, zero unhandledRejection
      {
        const h = runHarness(() => Promise.reject(new Error('rpc timeout')), 'docs/diagram.png');
        h.render();
        h.runEffects();
        assert.equal(h.getState().loading, true);
        await flush();
        assert.deepEqual(
          { uri: h.getState().uri, loading: h.getState().loading, failed: h.getState().failed },
          { uri: null, loading: false, failed: true },
        );
      }

      // Case 2: Initial resolveImageUri rejects AFTER unmount -> state untouched, zero unhandledRejection
      {
        let rejectLater!: (err: Error) => void;
        const h = runHarness(
          () =>
            new Promise<string | null>((_res, rej) => {
              rejectLater = rej;
            }),
          'docs/later.png',
        );
        h.render();
        h.runEffects();
        h.unmount();
        rejectLater(new Error('unmounted rejection'));
        await flush();
        assert.equal(h.getState().failed, false, 'must not call setFailed after unmount');
      }

      // Case 3: Initial HTTPS load succeeds, then <Image onError={handleImgError}> triggers proxy retry which rejects
      {
        let callIdx = 0;
        const h = runHarness(() => {
          callIdx++;
          if (callIdx === 1) return Promise.resolve('https://cdn.example.com/pic.png');
          return Promise.reject(new Error('proxy fetch failed'));
        }, 'https://cdn.example.com/pic.png');
        h.render();
        h.runEffects();
        await flush();
        assert.equal(h.getState().uri, 'https://cdn.example.com/pic.png');
        assert.equal(h.getState().loading, false);
        assert.equal(h.getState().failed, false);

        // Re-render to get <Image onError={handleImgError}>
        const tree = h.render() as { children: Array<{ type: string; props: { onError?: () => void } }> };
        const imgNode = tree.children.find(c => c && typeof c === 'object' && c.type === 'Image');
        assert.ok(imgNode?.props.onError, 'expected Image node with onError handler');
        imgNode.props.onError();
        assert.equal(h.getState().loading, true);
        assert.equal(h.getState().proxyTried, true);

        await flush();
        assert.deepEqual(
          { uri: h.getState().uri, loading: h.getState().loading, failed: h.getState().failed },
          { uri: null, loading: false, failed: true },
        );
      }

      assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled.length}`);
    } finally {
      process.off('unhandledRejection', onUnhandled);
    }
  });
});
