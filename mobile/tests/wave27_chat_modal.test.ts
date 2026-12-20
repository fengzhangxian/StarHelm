import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import type {
  ChatMessage,
  ChatQueuedMessage,
  ChatReference,
  ChatSession,
  ChatSessionDetail,
} from '../src/types.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const CHAT_MODAL_REL = 'src/components/ChatModal.tsx';

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function parseTsx(relPath: string): { src: string; sf: import('typescript').SourceFile } {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(path.basename(relPath), src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  return { src, sf };
}

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T | PromiseLike<T>) => void;
  reject: (reason?: unknown) => void;
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function extractConstCallbackSource(relPath: string, varName: string): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (found) return;
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === varName &&
      node.initializer
    ) {
      let expr: import('typescript').Expression = node.initializer;
      if (
        ts.isCallExpression(expr) &&
        ts.isIdentifier(expr.expression) &&
        expr.expression.text === 'useCallback' &&
        expr.arguments.length >= 1
      ) {
        expr = expr.arguments[0];
      }
      found = src.slice(expr.getStart(sf), expr.getEnd());
      return;
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected const ${varName} in ${relPath}`);
  return found;
}

function makeSession(id: string, overrides: Partial<ChatSession> = {}): ChatSession {
  return {
    id,
    title: overrides.title ?? `Session ${id}`,
    includeWorkspaceCtx: overrides.includeWorkspaceCtx ?? true,
    createdAt: '2026-12-20T00:00:00Z',
    updatedAt: '2026-12-20T00:00:00Z',
    ...overrides,
  };
}

function makeMessage(id: string, sessionId: string, content: string): ChatMessage {
  return {
    id,
    sessionId,
    role: 'user',
    content,
    createdAt: '2026-12-20T00:00:00Z',
  };
}

function makeQueued(id: string, content: string): ChatQueuedMessage {
  return {
    id,
    content,
    createdAt: '2026-12-20T00:00:00Z',
  };
}

interface PendingImageFixture {
  id: string;
  name: string;
  mimeType: string;
  dataBase64: string;
  previewUri: string;
}

interface AlertCall {
  title: string;
  message?: string;
  buttons?: Array<{ text?: string; style?: string; onPress?: () => void }>;
}

interface ChatModalCallbacks {
  onListSessions: () => Promise<ChatSession[]>;
  onGetSession: (id: string) => Promise<ChatSessionDetail>;
  onDeleteSession: (id: string) => Promise<void>;
  onSendMessage: (
    req: Record<string, unknown>,
  ) => Promise<{ session?: ChatSession; userMessage?: ChatMessage; queued?: boolean }>;
  onUpdateQueuedMessage?: (sessionId: string, queuedId: string, content: string) => Promise<ChatSession>;
  onRemoveQueuedMessage?: (sessionId: string, queuedId: string) => Promise<ChatSession>;
  onReorderQueuedMessages?: (sessionId: string, orderedIds: string[]) => Promise<ChatSession>;
  onClearQueuedMessages?: (sessionId: string) => Promise<ChatSession>;
  onSendQueuedNow?: (
    sessionId: string,
    queuedId: string,
  ) => Promise<{ session?: ChatSession; userMessage?: ChatMessage }>;
}

interface ChatModalHarness {
  mountedRef: { current: boolean };
  activeIdRef: { current: string };
  detailReqSeqRef: { current: number };
  listReqSeqRef: { current: number };
  sendingRef: { current: boolean };
  queueOpInFlightRef: { current: boolean };
  nearBottomRef: { current: boolean };
  alerts: AlertCall[];
  getState: () => {
    sessions: ChatSession[];
    activeId: string;
    detail: ChatSessionDetail | null;
    input: string;
    sending: boolean;
    pendingRefs: ChatReference[];
    pendingImgs: PendingImageFixture[];
    queuedMessages: ChatQueuedMessage[];
    editingQueuedId: string;
    editingQueuedText: string;
  };
  setState: (patch: {
    online?: boolean;
    sessions?: ChatSession[];
    activeId?: string;
    detail?: ChatSessionDetail | null;
    input?: string;
    sending?: boolean;
    isRunning?: boolean;
    pendingRefs?: ChatReference[];
    pendingImgs?: PendingImageFixture[];
    queuedMessages?: ChatQueuedMessage[];
    editingQueuedId?: string;
    editingQueuedText?: string;
    syncSendingClosure?: boolean;
  }) => void;
  fetchDetailSafe: (id: string) => Promise<void>;
  refreshSessions: (autoPickFirst: boolean) => Promise<void>;
  handleNewChat: () => void;
  handleSend: (overrideText?: string, queueMode?: 'now' | 'queue') => Promise<void>;
  handleSaveQueuedEdit: (qid: string) => Promise<void>;
  handleMoveQueued: (qid: string, delta: -1 | 1) => Promise<void>;
  handleRemoveQueued: (qid: string) => Promise<void>;
  handleClearQueued: () => Promise<void>;
  handleSendQueuedNow: (qid: string) => Promise<void>;
  handleConfirmDeleteSession: (sess: ChatSession) => void;
}

function createChatModalHarness(callbacks: Partial<ChatModalCallbacks> = {}): ChatModalHarness {
  const names = [
    'fetchDetailSafe',
    'refreshSessions',
    'handleNewChat',
    'handleSend',
    'applyQueueSession',
    'handleSaveQueuedEdit',
    'handleMoveQueued',
    'handleRemoveQueued',
    'handleClearQueued',
    'handleSendQueuedNow',
    'handleConfirmDeleteSession',
  ] as const;

  const extractedDecls = names
    .map(name => `const ${name} = ${extractConstCallbackSource(CHAT_MODAL_REL, name)};`)
    .join('\n\n');

  const source = `
    let online = true;
    let sessions = [];
    let activeId = '';
    let detail = null;
    let input = '';
    let sending = false;
    let isRunning = false;
    let pendingRefs = [];
    let pendingImgs = [];
    let queuedMessages = [];
    let editingQueuedId = '';
    let editingQueuedText = '';
    let renamingId = '';
    let sessionsSheetOpen = false;
    let loadError = null;
    let syncSendingClosure = true;
    let currentMeta = {
      id: '',
      title: '新对话',
      stationId: '',
      repoPath: '',
      includeWorkspaceCtx: true,
    };

    const setSessions = (next) => {
      sessions = typeof next === 'function' ? next(sessions) : next;
    };
    const setActiveId = (next) => {
      activeId = typeof next === 'function' ? next(activeId) : next;
    };
    const setDetail = (next) => {
      detail = typeof next === 'function' ? next(detail) : next;
      if (detail && detail.session && Array.isArray(detail.session.queuedMessages)) {
        queuedMessages = detail.session.queuedMessages;
      }
    };
    const setInput = (next) => {
      input = typeof next === 'function' ? next(input) : next;
    };
    const setLoadError = (next) => {
      loadError = typeof next === 'function' ? next(loadError) : next;
    };
    const setSending = (next) => {
      if (!syncSendingClosure) return;
      sending = typeof next === 'function' ? next(sending) : next;
    };
    const setPendingRefs = (next) => {
      pendingRefs = typeof next === 'function' ? next(pendingRefs) : next;
    };
    const setPendingImgs = (next) => {
      pendingImgs = typeof next === 'function' ? next(pendingImgs) : next;
    };
    const setRenamingId = (next) => {
      renamingId = typeof next === 'function' ? next(renamingId) : next;
    };
    const setSessionsSheetOpen = (next) => {
      sessionsSheetOpen = typeof next === 'function' ? next(sessionsSheetOpen) : next;
    };
    const setEditingQueuedId = (next) => {
      editingQueuedId = typeof next === 'function' ? next(editingQueuedId) : next;
    };
    const setEditingQueuedText = (next) => {
      editingQueuedText = typeof next === 'function' ? next(editingQueuedText) : next;
    };

    ${extractedDecls}

    exports.harness = {
      getState: () => ({
        sessions,
        activeId,
        detail,
        input,
        sending,
        pendingRefs,
        pendingImgs,
        queuedMessages,
        editingQueuedId,
        editingQueuedText,
      }),
      setState: (patch) => {
        if ('online' in patch && patch.online !== undefined) online = patch.online;
        if ('sessions' in patch && patch.sessions !== undefined) sessions = patch.sessions;
        if ('activeId' in patch && patch.activeId !== undefined) {
          activeId = patch.activeId;
          activeIdRef.current = patch.activeId;
        }
        if ('detail' in patch) detail = patch.detail ?? null;
        if ('input' in patch && patch.input !== undefined) input = patch.input;
        if ('sending' in patch && patch.sending !== undefined) sending = patch.sending;
        if ('isRunning' in patch && patch.isRunning !== undefined) isRunning = patch.isRunning;
        if ('pendingRefs' in patch && patch.pendingRefs !== undefined) pendingRefs = patch.pendingRefs;
        if ('pendingImgs' in patch && patch.pendingImgs !== undefined) pendingImgs = patch.pendingImgs;
        if ('queuedMessages' in patch && patch.queuedMessages !== undefined) queuedMessages = patch.queuedMessages;
        if ('editingQueuedId' in patch && patch.editingQueuedId !== undefined) editingQueuedId = patch.editingQueuedId;
        if ('editingQueuedText' in patch && patch.editingQueuedText !== undefined) editingQueuedText = patch.editingQueuedText;
        if ('syncSendingClosure' in patch && patch.syncSendingClosure !== undefined) {
          syncSendingClosure = patch.syncSendingClosure;
        }
      },
      fetchDetailSafe,
      refreshSessions,
      handleNewChat,
      handleSend,
      handleSaveQueuedEdit,
      handleMoveQueued,
      handleRemoveQueued,
      handleClearQueued,
      handleSendQueuedNow,
      handleConfirmDeleteSession,
    };
  `;

  const transpiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  });

  const mountedRef = { current: true };
  const activeIdRef = { current: '' };
  const detailReqSeqRef = { current: 0 };
  const listReqSeqRef = { current: 0 };
  const sendingRef = { current: false };
  const queueOpInFlightRef = { current: false };
  const nearBottomRef = { current: true };
  const alerts: AlertCall[] = [];

  const callbacksRef = {
    current: {
      onListSessions: callbacks.onListSessions ?? (async () => []),
      onGetSession:
        callbacks.onGetSession ??
        (async (id: string) => ({ session: makeSession(id), messages: [] })),
      onDeleteSession: callbacks.onDeleteSession ?? (async () => {}),
      onSendMessage: callbacks.onSendMessage ?? (async () => ({})),
      onUpdateQueuedMessage: callbacks.onUpdateQueuedMessage,
      onRemoveQueuedMessage: callbacks.onRemoveQueuedMessage,
      onReorderQueuedMessages: callbacks.onReorderQueuedMessages,
      onClearQueuedMessages: callbacks.onClearQueuedMessages,
      onSendQueuedNow: callbacks.onSendQueuedNow,
    },
  };

  const Haptics = {
    selectionAsync: async () => {},
  };

  const Alert = {
    alert: (title: string, message?: string, buttons?: AlertCall['buttons']) => {
      alerts.push({ title, message, buttons });
    },
  };

  const mod: { exports: { harness?: Omit<ChatModalHarness, 'mountedRef' | 'activeIdRef' | 'detailReqSeqRef' | 'listReqSeqRef' | 'sendingRef' | 'queueOpInFlightRef' | 'nearBottomRef' | 'alerts'> } } = {
    exports: {},
  };

  const runner = vm.runInThisContext(
    `(function(exports, mountedRef, activeIdRef, detailReqSeqRef, listReqSeqRef, sendingRef, queueOpInFlightRef, nearBottomRef, callbacksRef, Haptics, Alert) {\n${transpiled.outputText}\n})`,
    { filename: 'ChatModal.wave27.harness.cjs' },
  ) as (...args: unknown[]) => void;

  runner(
    mod.exports,
    mountedRef,
    activeIdRef,
    detailReqSeqRef,
    listReqSeqRef,
    sendingRef,
    queueOpInFlightRef,
    nearBottomRef,
    callbacksRef,
    Haptics,
    Alert,
  );

  assert.ok(mod.exports.harness, 'ChatModal harness must compile');
  return {
    mountedRef,
    activeIdRef,
    detailReqSeqRef,
    listReqSeqRef,
    sendingRef,
    queueOpInFlightRef,
    nearBottomRef,
    alerts,
    ...mod.exports.harness,
  };
}

describe('Wave-27 P1 #6: ChatModal session-list sequence guard, double-send & queue safety', () => {
  it('discards stale in-flight refreshSessions so background eventTick cannot wipe a newly created chat', async () => {
    const staleList = createDeferred<ChatSession[]>();
    const postSendList = createDeferred<ChatSession[]>();
    let listCall = 0;

    const oldSess = makeSession('sess-old');
    const newSess = makeSession('sess-new', { title: 'Brand New Chat' });
    const userMsg = makeMessage('msg-1', 'sess-new', 'hello wave 27');

    const h = createChatModalHarness({
      onListSessions: () => {
        listCall++;
        return listCall === 1 ? staleList.promise : postSendList.promise;
      },
      onGetSession: async id => ({
        session: id === 'sess-new' ? newSess : oldSess,
        messages: id === 'sess-new' ? [userMsg] : [],
      }),
      onSendMessage: async () => ({ session: newSess, userMessage: userMsg }),
    });

    // 1. Background eventTick triggers refreshSessions(false) before send
    const staleRefreshPromise = h.refreshSessions(false);
    assert.equal(listCall, 1);

    // 2. User sends first message in blank chat, creating sess-new
    await h.handleSend('hello wave 27');
    assert.equal(h.activeIdRef.current, 'sess-new');
    assert.equal(h.getState().activeId, 'sess-new');
    assert.equal(h.getState().detail?.session.id, 'sess-new');
    assert.equal(listCall, 2);

    // 3. Stale pre-send list resolves WITHOUT sess-new — MUST be discarded, never wiping activeId/detail!
    staleList.resolve([oldSess]);
    await staleRefreshPromise;

    assert.equal(h.activeIdRef.current, 'sess-new', 'stale refresh must not clear newly created activeId');
    assert.equal(h.getState().activeId, 'sess-new');
    assert.equal(h.getState().detail?.session.id, 'sess-new', 'stale refresh must not wipe detail to null');
    assert.ok(
      h.getState().sessions.some(s => s.id === 'sess-new'),
      'stale refresh must not overwrite optimistic new session',
    );

    // 4. Fresh post-send list settles normally
    postSendList.resolve([newSess, oldSess]);
    await new Promise(r => setImmediate(r));
    assert.equal(h.activeIdRef.current, 'sess-new');
    assert.equal(h.getState().sessions.length, 2);
  });

  it('discards refreshSessions started while onSendMessage was in flight before new session settled', async () => {
    const midFlightRefresh = createDeferred<ChatSession[]>();
    const postSendRefresh = createDeferred<ChatSession[]>();
    const sendDeferred = createDeferred<{ session?: ChatSession; userMessage?: ChatMessage }>();
    let listCall = 0;

    const oldSess = makeSession('sess-old');
    const newSess = makeSession('sess-created-mid');
    const userMsg = makeMessage('msg-mid', newSess.id, 'created mid-flight');

    const h = createChatModalHarness({
      onListSessions: () => {
        listCall++;
        return listCall === 1 ? midFlightRefresh.promise : postSendRefresh.promise;
      },
      onSendMessage: () => sendDeferred.promise,
      onGetSession: async id => ({ session: makeSession(id), messages: [userMsg] }),
    });

    // User initiates send from blank chat
    const sendPromise = h.handleSend('created mid-flight');

    // Background eventTick kicks off refreshSessions while onSendMessage is still awaiting server response
    const midRefreshPromise = h.refreshSessions(false);
    assert.equal(listCall, 1);

    // Server returns new session (handleSend bumps listReqSeqRef again and starts fresh refreshSessions)
    sendDeferred.resolve({ session: newSess, userMessage: userMsg });
    await sendPromise;
    assert.equal(h.activeIdRef.current, newSess.id);

    // Mid-flight refresh resolves late with stale list missing newSess — MUST be discarded
    midFlightRefresh.resolve([oldSess]);
    await midRefreshPromise;

    assert.equal(h.activeIdRef.current, newSess.id);
    assert.equal(h.getState().detail?.session.id, newSess.id);

    postSendRefresh.resolve([newSess, oldSess]);
    await new Promise(r => setImmediate(r));
    assert.equal(h.activeIdRef.current, newSess.id);
  });

  it('discards stale initial refreshSessions(true) after handleNewChat() so blank draft is not hijacked to list[0]', async () => {
    const initList = createDeferred<ChatSession[]>();
    let getDetailCalls = 0;

    const h = createChatModalHarness({
      onListSessions: () => initList.promise,
      onGetSession: async id => {
        getDetailCalls++;
        return { session: makeSession(id), messages: [] };
      },
    });

    const initPromise = h.refreshSessions(true);
    // User explicitly taps "New Chat" while initial list is still in flight
    h.handleNewChat();

    // Initial list returns existing sessions
    initList.resolve([makeSession('sess-1'), makeSession('sess-2')]);
    await initPromise;

    assert.equal(h.activeIdRef.current, '', 'handleNewChat blank draft must not be hijacked back to list[0]');
    assert.equal(h.getState().activeId, '');
    assert.equal(h.getState().detail, null);
    assert.equal(getDetailCalls, 0, 'stale refresh must not fetch detail for list[0]');
  });

  it('invalidates stale refreshSessions on unmount and on handleConfirmDeleteSession', async () => {
    // Part A: unmount discards in-flight refreshSessions
    const unmountList = createDeferred<ChatSession[]>();
    const hUnmount = createChatModalHarness({
      onListSessions: () => unmountList.promise,
    });
    const pUnmount = hUnmount.refreshSessions(true);
    hUnmount.mountedRef.current = false;
    unmountList.resolve([makeSession('sess-after-unmount')]);
    await pUnmount;
    assert.equal(hUnmount.activeIdRef.current, '');
    assert.equal(hUnmount.getState().sessions.length, 0);

    // Part B: handleConfirmDeleteSession invalidates earlier in-flight refresh and guards its own post-delete list
    const staleBeforeDelete = createDeferred<ChatSession[]>();
    const postDeleteList = createDeferred<ChatSession[]>();
    let listCalls = 0;
    const sess1 = makeSession('sess-del-1');
    const sess2 = makeSession('sess-keep-2');

    const hDel = createChatModalHarness({
      onListSessions: () => {
        listCalls++;
        return listCalls === 1 ? staleBeforeDelete.promise : postDeleteList.promise;
      },
      onDeleteSession: async () => {},
    });
    hDel.setState({ sessions: [sess1, sess2], activeId: sess1.id, detail: { session: sess1, messages: [] } });

    const staleRefresh = hDel.refreshSessions(false);
    hDel.handleConfirmDeleteSession(sess1);
    const confirmBtn = hDel.alerts[0]?.buttons?.find(b => b.style === 'destructive');
    assert.ok(confirmBtn?.onPress, 'delete confirmation button must exist');
    confirmBtn.onPress();

    // Wait microtasks for onDeleteSession to resolve and start postDeleteList
    await new Promise(r => setImmediate(r));
    assert.equal(hDel.activeIdRef.current, '', 'deleted active session must be cleared');
    assert.equal(hDel.getState().detail, null);

    // Stale pre-delete refresh resolves late with deleted sess1 still present — must be discarded
    staleBeforeDelete.resolve([sess1, sess2]);
    await staleRefresh;
    assert.equal(hDel.activeIdRef.current, '');

    // If user clicks New Chat while post-delete list is in flight, even post-delete list is discarded
    hDel.handleNewChat();
    const seqAfterNewChat = hDel.listReqSeqRef.current;
    postDeleteList.resolve([sess2]);
    await new Promise(r => setImmediate(r));
    assert.equal(hDel.listReqSeqRef.current, seqAfterNewChat);
    // Sessions remained untouched after handleNewChat bumped seq
    assert.equal(hDel.getState().sessions.length, 2);
  });

  it('blocks rapid double-taps in handleSend synchronously via sendingRef (even before React re-renders sending=true)', async () => {
    const send1 = createDeferred<{ session?: ChatSession; userMessage?: ChatMessage }>();
    const send2 = createDeferred<{ session?: ChatSession; userMessage?: ChatMessage }>();
    const sentPayloads: Array<Record<string, unknown>> = [];

    const h = createChatModalHarness({
      onSendMessage: req => {
        sentPayloads.push(req);
        return sentPayloads.length === 1 ? send1.promise : send2.promise;
      },
      onListSessions: async () => [makeSession('sess-starter')],
      onGetSession: async id => ({ session: makeSession(id), messages: [] }),
    });
    // Simulate React state not yet re-rendered between two same-frame taps on a starter chip
    h.setState({ syncSendingClosure: false, sending: false });

    const p1 = h.handleSend('盘点今日待办');
    const p2 = h.handleSend('盘点今日待办');
    const p3 = h.handleSend('盘点今日待办');

    assert.equal(h.sendingRef.current, true, 'sendingRef must be synchronously true during in-flight send');
    assert.equal(sentPayloads.length, 1, 'rapid double-tap must fire onSendMessage only once');

    send1.resolve({ session: makeSession('sess-starter') });
    await Promise.all([p1, p2, p3]);
    assert.equal(h.sendingRef.current, false, 'sendingRef must reset in finally after settle');

    // Subsequent send succeeds after lock is released (and also resets after rejection)
    const p4 = h.handleSend('second message');
    assert.equal(sentPayloads.length, 2);
    send2.reject(new Error('network down'));
    await p4;
    assert.equal(h.sendingRef.current, false, 'sendingRef must reset in finally after error');
  });

  it('restores composer draft on send failure ONLY when still on sentSessionId (prevents cross-session clobber)', async () => {
    const refA: ChatReference = { kind: 'task', id: 'T-1', label: 'Task A' };
    const imgA: PendingImageFixture = {
      id: 'img-a',
      name: 'a.png',
      mimeType: 'image/png',
      dataBase64: 'data:image/png;base64,AAAA',
      previewUri: 'file:///a.png',
    };

    // Case 1: User stays on sessA when send fails -> draft IS restored
    const failSame = createDeferred<never>();
    const hSame = createChatModalHarness({
      onSendMessage: () => failSame.promise,
    });
    hSame.setState({
      activeId: 'sess-A',
      input: 'draft for A',
      pendingRefs: [refA],
      pendingImgs: [imgA],
    });
    const pSame = hSame.handleSend();
    assert.equal(hSame.getState().input, '');
    failSame.reject(new Error('timeout'));
    await pSame;

    assert.equal(hSame.getState().input, 'draft for A', 'same-session failure should restore input');
    assert.equal(hSame.getState().pendingRefs.length, 1, 'same-session failure should restore pendingRefs');
    assert.equal(hSame.getState().pendingImgs.length, 1, 'same-session failure should restore pendingImgs');

    // Case 2: User switches to sessB while sessA send is in flight -> sessA failure MUST NOT clobber sessB composer
    const failCross = createDeferred<never>();
    const hCross = createChatModalHarness({
      onSendMessage: () => failCross.promise,
    });
    hCross.setState({
      activeId: 'sess-A',
      input: 'draft for A',
      pendingRefs: [refA],
      pendingImgs: [imgA],
    });
    const pCross = hCross.handleSend();

    // User switches to sess-B and types a completely different draft
    hCross.setState({
      activeId: 'sess-B',
      input: 'draft for B',
      pendingRefs: [],
      pendingImgs: [],
    });

    failCross.reject(new Error('timeout on A'));
    await pCross;

    assert.equal(hCross.getState().input, 'draft for B', 'cross-session failure must NOT clobber sess-B input');
    assert.equal(hCross.getState().pendingRefs.length, 0, 'cross-session failure must NOT inject sess-A refs into sess-B');
    assert.equal(hCross.getState().pendingImgs.length, 0, 'cross-session failure must NOT inject sess-A imgs into sess-B');
  });

  it('serializes queue actions synchronously with queueOpInFlightRef across send-now, move, remove, clear, and error recovery', async () => {
    const q1 = makeQueued('q1', 'first');
    const q2 = makeQueued('q2', 'second');
    const sess = makeSession('sess-q', { queuedMessages: [q1, q2] });

    const sendNowDeferred = createDeferred<{ session?: ChatSession; userMessage?: ChatMessage }>();
    const reorderDeferred = createDeferred<ChatSession>();
    const removeDeferred = createDeferred<ChatSession>();
    const clearDeferred = createDeferred<ChatSession>();

    let sendNowCalls = 0;
    let reorderCalls = 0;
    let removeCalls = 0;
    let clearCalls = 0;

    const h = createChatModalHarness({
      onSendQueuedNow: () => {
        sendNowCalls++;
        return sendNowDeferred.promise;
      },
      onReorderQueuedMessages: () => {
        reorderCalls++;
        return reorderDeferred.promise;
      },
      onRemoveQueuedMessage: () => {
        removeCalls++;
        return removeDeferred.promise;
      },
      onClearQueuedMessages: () => {
        clearCalls++;
        return clearDeferred.promise;
      },
      onListSessions: async () => [sess],
      onGetSession: async () => ({ session: sess, messages: [] }),
    });
    h.setState({
      activeId: sess.id,
      sessions: [sess],
      detail: { session: sess, messages: [] },
      queuedMessages: [q1, q2],
    });

    // 1. Rapid taps on handleSendQueuedNow + concurrent move/remove/clear all blocked while send-now is in flight
    const pSend1 = h.handleSendQueuedNow('q1');
    const pSend2 = h.handleSendQueuedNow('q1');
    const pMoveBlocked = h.handleMoveQueued('q2', -1);
    const pRemoveBlocked = h.handleRemoveQueued('q2');
    const pClearBlocked = h.handleClearQueued();

    assert.equal(h.queueOpInFlightRef.current, true);
    assert.equal(sendNowCalls, 1, 'double-tap on handleSendQueuedNow must fire only once');
    assert.equal(reorderCalls, 0, 'concurrent move must be blocked while send-now is in flight');
    assert.equal(removeCalls, 0, 'concurrent remove must be blocked while send-now is in flight');
    assert.equal(clearCalls, 0, 'concurrent clear must be blocked while send-now is in flight');

    sendNowDeferred.resolve({ session: makeSession(sess.id, { queuedMessages: [q2] }) });
    await Promise.all([pSend1, pSend2, pMoveBlocked, pRemoveBlocked, pClearBlocked]);
    assert.equal(h.queueOpInFlightRef.current, false, 'queueOpInFlightRef must reset after send-now resolves');

    // 2. Restore two queued items & verify rapid double-tap on handleMoveQueued
    h.setState({ queuedMessages: [q1, q2] });
    const pMove1 = h.handleMoveQueued('q2', -1);
    const pMove2 = h.handleMoveQueued('q2', -1);
    assert.equal(reorderCalls, 1, 'rapid double-tap on handleMoveQueued must fire only once');
    reorderDeferred.reject(new Error('reorder failed'));
    await Promise.all([pMove1, pMove2]);
    assert.equal(h.queueOpInFlightRef.current, false, 'queueOpInFlightRef must reset in finally after reorder error');

    // 3. Rapid double-tap on handleRemoveQueued
    const pRem1 = h.handleRemoveQueued('q1');
    const pRem2 = h.handleRemoveQueued('q1');
    assert.equal(removeCalls, 1, 'rapid double-tap on handleRemoveQueued must fire only once');
    removeDeferred.resolve(makeSession(sess.id, { queuedMessages: [q2] }));
    await Promise.all([pRem1, pRem2]);
    assert.equal(h.queueOpInFlightRef.current, false);

    // 4. Rapid double-tap on handleClearQueued
    const pClr1 = h.handleClearQueued();
    const pClr2 = h.handleClearQueued();
    assert.equal(clearCalls, 1, 'rapid double-tap on handleClearQueued must fire only once');
    clearDeferred.reject(new Error('clear failed'));
    await Promise.all([pClr1, pClr2]);
    assert.equal(h.queueOpInFlightRef.current, false, 'queueOpInFlightRef must reset in finally after clear error');
  });

  it('enforces Wave-27 structural invariants in ChatModal.tsx', () => {
    const src = readMobileFile(CHAT_MODAL_REL);

    assert.match(src, /const\s+listReqSeqRef\s*=\s*useRef\(0\)/, 'listReqSeqRef must be declared');
    assert.match(src, /const\s+mountedRef\s*=\s*useRef\(true\)/, 'mountedRef must be declared');
    assert.match(src, /const\s+sendingRef\s*=\s*useRef\(false\)/, 'sendingRef must be declared');
    assert.match(src, /const\s+queueOpInFlightRef\s*=\s*useRef\(false\)/, 'queueOpInFlightRef must be declared');

    // refreshSessions must capture monotonic seq and discard stale/unmounted responses
    const refreshBody = extractConstCallbackSource(CHAT_MODAL_REL, 'refreshSessions');
    assert.match(refreshBody, /const\s+seq\s*=\s*\+\+listReqSeqRef\.current/);
    assert.match(refreshBody, /if\s*\(\s*!mountedRef\.current\s*\|\|\s*seq\s*!==\s*listReqSeqRef\.current\s*\)\s*return/);

    // handleNewChat must advance listReqSeqRef
    const newChatBody = extractConstCallbackSource(CHAT_MODAL_REL, 'handleNewChat');
    assert.match(newChatBody, /listReqSeqRef\.current\+\+/);

    // handleSend must guard with sendingRef, advance listReqSeqRef, isolate catch restore by sentSessionId, and reset sendingRef in finally
    const sendBody = extractConstCallbackSource(CHAT_MODAL_REL, 'handleSend');
    assert.match(sendBody, /sendingRef\.current/);
    assert.match(sendBody, /sendingRef\.current\s*=\s*true/);
    assert.match(sendBody, /const\s+sentSessionId\s*=\s*activeIdRef\.current/);
    assert.match(sendBody, /listReqSeqRef\.current\+\+/);
    assert.match(sendBody, /activeIdRef\.current\s*===\s*sentSessionId/);
    assert.match(sendBody, /finally\s*\{[\s\S]*?sendingRef\.current\s*=\s*false/);

    // handleConfirmDeleteSession must advance listReqSeqRef and guard its post-delete list refresh
    const delBody = extractConstCallbackSource(CHAT_MODAL_REL, 'handleConfirmDeleteSession');
    assert.match(delBody, /listReqSeqRef\.current/);
    assert.match(delBody, /seq\s*!==\s*listReqSeqRef\.current/);

    // All 4 queue handlers must guard with queueOpInFlightRef in try/finally
    for (const fnName of [
      'handleSendQueuedNow',
      'handleMoveQueued',
      'handleRemoveQueued',
      'handleClearQueued',
    ]) {
      const body = extractConstCallbackSource(CHAT_MODAL_REL, fnName);
      assert.match(body, /queueOpInFlightRef\.current/, `${fnName} must check queueOpInFlightRef`);
      assert.match(body, /queueOpInFlightRef\.current\s*=\s*true/, `${fnName} must acquire queueOpInFlightRef`);
      assert.match(
        body,
        /finally\s*\{[\s\S]*?queueOpInFlightRef\.current\s*=\s*false/,
        `${fnName} must release queueOpInFlightRef in finally`,
      );
    }

    // Starter chips Pressable must also respect sendingRef / disabled={sending}
    assert.match(src, /STARTER_PROMPTS\.map[\s\S]*?disabled=\{sending\}[\s\S]*?if\s*\(sendingRef\.current\)\s*return/);
  });
});
