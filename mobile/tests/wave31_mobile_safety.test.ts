import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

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

function transpileExprToFn<T>(exprSrc: string, bindings: Record<string, unknown>, filename: string): T {
  const js = ts.transpileModule(`module.exports = (${exprSrc});`, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
    fileName: filename,
  }).outputText;
  const mod = { exports: {} as unknown };
  const sandbox: Record<string, unknown> = {
    module: mod,
    exports: mod.exports,
    Promise,
    Error,
    String,
    Boolean,
    Date,
    ...bindings,
  };
  vm.runInNewContext(js, sandbox, { filename });
  return mod.exports as T;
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

function extractJsxPropExpr(relPath: string, componentName: string, propName: string): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (found) return;
    if (
      (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) &&
      ts.isIdentifier(node.tagName) &&
      node.tagName.text === componentName
    ) {
      for (const attr of node.attributes.properties) {
        if (
          ts.isJsxAttribute(attr) &&
          ts.isIdentifier(attr.name) &&
          attr.name.text === propName &&
          attr.initializer &&
          ts.isJsxExpression(attr.initializer) &&
          attr.initializer.expression
        ) {
          found = src.slice(attr.initializer.expression.getStart(sf), attr.initializer.expression.getEnd());
          return;
        }
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected JSX prop ${componentName}.${propName} in ${relPath}`);
  return found;
}

function findJsxPropBySiblingLabel(
  relPath: string,
  componentName: string,
  labelValue: string,
  targetPropName: string,
): { exprSrc: string; exprNode: import('typescript').Expression; sf: import('typescript').SourceFile } {
  const { src, sf } = parseTsx(relPath);
  let found: { exprSrc: string; exprNode: import('typescript').Expression } | null = null;

  const visit = (node: import('typescript').Node) => {
    if (found) return;
    if (
      (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) &&
      ts.isIdentifier(node.tagName) &&
      node.tagName.text === componentName
    ) {
      let hasLabel = false;
      let propExpr: import('typescript').Expression | null = null;
      for (const attr of node.attributes.properties) {
        if (!ts.isJsxAttribute(attr) || !ts.isIdentifier(attr.name) || !attr.initializer) continue;
        if (attr.name.text === 'label' && ts.isStringLiteral(attr.initializer) && attr.initializer.text === labelValue) {
          hasLabel = true;
        }
        if (
          attr.name.text === targetPropName &&
          ts.isJsxExpression(attr.initializer) &&
          attr.initializer.expression
        ) {
          propExpr = attr.initializer.expression;
        }
      }
      if (hasLabel && propExpr) {
        found = {
          exprSrc: src.slice(propExpr.getStart(sf), propExpr.getEnd()),
          exprNode: propExpr,
        };
        return;
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  const resolved = found as { exprSrc: string; exprNode: import('typescript').Expression } | null;
  assert.ok(resolved, `expected <${componentName} label="${labelValue}" ${targetPropName}={...} /> in ${relPath}`);
  return { exprSrc: resolved.exprSrc, exprNode: resolved.exprNode, sf };
}

async function trackUnhandledRejections(fn: () => Promise<void>): Promise<unknown[]> {
  const unhandled: unknown[] = [];
  const onUnhandled = (reason: unknown) => {
    unhandled.push(reason);
  };
  process.on('unhandledRejection', onUnhandled);
  try {
    await fn();
    await new Promise<void>(resolve => setImmediate(resolve));
  } finally {
    process.off('unhandledRejection', onUnhandled);
  }
  return unhandled;
}

describe('Wave-31 #4 — TaskDetailScreen comment create/edit failure safety', () => {
  it('handleSubmitComment catches rejected onAddComment without unhandled rejection and preserves draft', async () => {
    const exprSrc = extractConstCallbackSource('src/screens/TaskDetailScreen.tsx', 'handleSubmitComment');
    const lastTaskIdRef = { current: 'task-1' };
    let commentInput = 'Important unsent comment draft';
    let replyTarget: { id?: string; author: string; snippet: string } | null = {
      id: 'c-10',
      author: 'Alice',
      snippet: 'original note',
    };
    let commentSubmitting = false;
    let hapticCount = 0;

    const handleSubmitComment = transpileExprToFn<() => Promise<void>>(
      exprSrc,
      {
        task: { id: 'task-1' },
        commentInput,
        online: true,
        commentSubmitting: false,
        onAddComment: async () => {
          throw new Error('RPC timeout');
        },
        replyTarget,
        lastTaskIdRef,
        Keyboard: { dismiss: () => {} },
        commentInputRef: { current: { blur: () => {} } },
        setCommentSubmitting: (v: boolean) => {
          commentSubmitting = v;
        },
        setCommentInput: (v: string) => {
          commentInput = v;
        },
        setReplyTarget: (v: typeof replyTarget) => {
          replyTarget = v;
        },
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: async () => {
            hapticCount++;
          },
        },
      },
      'handleSubmitComment.ts',
    );

    const unhandled = await trackUnhandledRejections(async () => {
      // Simulate real onPress={() => void handleSubmitComment()} call site
      void handleSubmitComment();
      await new Promise<void>(resolve => setImmediate(resolve));
    });

    assert.equal(unhandled.length, 0, 'failed comment submit must never leak unhandled rejection');
    assert.equal(commentInput, 'Important unsent comment draft', 'draft comment text must be preserved on failure');
    assert.deepEqual(
      replyTarget,
      { id: 'c-10', author: 'Alice', snippet: 'original note' },
      'replyTarget must be preserved on failure',
    );
    assert.equal(commentSubmitting, false, 'commentSubmitting spinner must reset in finally');
    assert.equal(hapticCount, 0, 'success haptics must not fire on failure');
  });

  it('handleSubmitComment catches late rejection after task switch without clobbering Task B state', async () => {
    const exprSrc = extractConstCallbackSource('src/screens/TaskDetailScreen.tsx', 'handleSubmitComment');
    const def = createDeferred<void>();
    const lastTaskIdRef = { current: 'task-a' };
    let commentInput = 'Draft A';
    let replyTarget: { id?: string; author: string; snippet: string } | null = null;
    let commentSubmitting = false;

    const handleSubmitComment = transpileExprToFn<() => Promise<void>>(
      exprSrc,
      {
        task: { id: 'task-a' },
        commentInput,
        online: true,
        commentSubmitting: false,
        onAddComment: () => def.promise,
        replyTarget,
        lastTaskIdRef,
        Keyboard: { dismiss: () => {} },
        commentInputRef: { current: { blur: () => {} } },
        setCommentSubmitting: (v: boolean) => {
          commentSubmitting = v;
        },
        setCommentInput: (v: string) => {
          commentInput = v;
        },
        setReplyTarget: (v: typeof replyTarget) => {
          replyTarget = v;
        },
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: async () => {},
        },
      },
      'handleSubmitComment_switch.ts',
    );

    const unhandled = await trackUnhandledRejections(async () => {
      const pending = handleSubmitComment();
      assert.equal(commentSubmitting, true);
      lastTaskIdRef.current = 'task-b';
      commentInput = 'Draft B';
      commentSubmitting = true;
      def.reject(new Error('network lost'));
      await pending;
    });

    assert.equal(unhandled.length, 0);
    assert.equal(commentInput, 'Draft B');
    assert.equal(commentSubmitting, true, 'late Task A failure must not clear Task B submitting state');
  });

  it('handleSaveCommentEdit catches rejected onEditComment without unhandled rejection and preserves edit draft', async () => {
    const exprSrc = extractConstCallbackSource('src/screens/TaskDetailScreen.tsx', 'handleSaveCommentEdit');
    const lastTaskIdRef = { current: 'task-1' };
    let editingCommentId: string | null = 'c-42';
    let editingCommentText = 'Edited comment draft that must survive error';
    let savingCommentEdit = false;
    let hapticCount = 0;

    const handleSaveCommentEdit = transpileExprToFn<() => Promise<void>>(
      exprSrc,
      {
        task: { id: 'task-1' },
        editingCommentId,
        editingCommentText,
        onEditComment: async () => {
          throw new Error('502 bad gateway');
        },
        savingCommentEdit: false,
        lastTaskIdRef,
        Keyboard: { dismiss: () => {} },
        setSavingCommentEdit: (v: boolean) => {
          savingCommentEdit = v;
        },
        setEditingCommentId: (v: string | null) => {
          editingCommentId = v;
        },
        setEditingCommentText: (v: string) => {
          editingCommentText = v;
        },
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: async () => {
            hapticCount++;
          },
        },
      },
      'handleSaveCommentEdit.ts',
    );

    const unhandled = await trackUnhandledRejections(async () => {
      // Simulate real onPress={() => void handleSaveCommentEdit()} call site
      void handleSaveCommentEdit();
      await new Promise<void>(resolve => setImmediate(resolve));
    });

    assert.equal(unhandled.length, 0, 'failed comment edit must never leak unhandled rejection');
    assert.equal(editingCommentId, 'c-42', 'editingCommentId must be preserved on failure');
    assert.equal(
      editingCommentText,
      'Edited comment draft that must survive error',
      'editingCommentText must be preserved on failure',
    );
    assert.equal(savingCommentEdit, false, 'savingCommentEdit spinner must reset in finally');
    assert.equal(hapticCount, 0, 'success haptics must not fire on failure');
  });
});

describe('Wave-31 #5 — App.tsx onLoadScreen offline guard, error handling & stale-task isolation', () => {
  interface RemoteNotice {
    remoteReachable: boolean;
    remoteError?: string;
    remoteHostName?: string;
  }

  function createOnLoadScreenHarness(opts: {
    taskId?: string;
    connState?: string;
    hasClient?: boolean;
    initialLoading?: boolean;
    callSpaceRouted?: (action: string, payload: Record<string, unknown>, ctx?: unknown) => Promise<unknown>;
  }) {
    const onLoadScreenSrc = extractJsxPropExpr('App.tsx', 'TaskDetailScreen', 'onLoadScreen');
    const applyTaskScreenSrc = extractConstCallbackSource('App.tsx', 'applyTaskScreenResponse');

    const taskId = opts.taskId ?? 'task-a';
    const selectedTask = { id: taskId, ownerHostName: 'Office-PC' };
    const selectedTaskRef = { current: selectedTask };
    const selectedTaskIdRef = { current: taskId };
    const clientRef = { current: opts.hasClient === false ? null : { call: async () => ({}) } };
    const connStateRef = { current: opts.connState ?? 'connected' };
    let loadingScreen = opts.initialLoading ?? false;
    const loadingHistory: boolean[] = [];
    let taskScreenRemoteNotice: RemoteNotice | null = null;
    const taskScreenRemoteNoticeRef: { current: RemoteNotice | null } = { current: null };
    const screenFullCalls: Array<{ tid: string; text: string }> = [];
    const rpcCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];

    const setLoadingScreen = (v: boolean) => {
      loadingScreen = v;
      loadingHistory.push(v);
    };
    const setTaskScreenRemoteNotice = (next: RemoteNotice | null) => {
      taskScreenRemoteNotice = next;
      taskScreenRemoteNoticeRef.current = next;
    };
    const setTaskScreenFull = (tid: string, text: string) => {
      screenFullCalls.push({ tid, text });
    };

    const applyTaskScreenResponse = transpileExprToFn<
      (tid: string, res: Record<string, unknown> | null | undefined, options?: { allowEmptyScreen?: boolean }) => void
    >(
      applyTaskScreenSrc,
      {
        selectedTaskIdRef,
        selectedTaskRef,
        taskScreenRemoteNoticeRef,
        setTaskScreenFull,
        setTaskScreenRemoteNotice,
      },
      'applyTaskScreenResponse.ts',
    );

    const onLoadScreen = transpileExprToFn<() => Promise<void>>(
      onLoadScreenSrc,
      {
        selectedTask,
        clientRef,
        connStateRef,
        selectedTaskIdRef,
        setLoadingScreen,
        applyTaskScreenResponse,
        callSpaceRouted: async (action: string, payload: Record<string, unknown>, ctx?: unknown) => {
          rpcCalls.push({ action, payload });
          if (opts.callSpaceRouted) return opts.callSpaceRouted(action, payload, ctx);
          return { screen: '$ ready\n', remoteReachable: true };
        },
      },
      'onLoadScreen.ts',
    );

    return {
      onLoadScreen,
      selectedTaskIdRef,
      connStateRef,
      clientRef,
      rpcCalls,
      screenFullCalls,
      loadingHistory,
      getLoadingScreen: () => loadingScreen,
      getRemoteNotice: () => taskScreenRemoteNotice,
      setRemoteNotice: setTaskScreenRemoteNotice,
    };
  }

  it('returns early when disconnected, sets offline remoteScreenError, and never hangs spinner or calls RPC', async () => {
    const h = createOnLoadScreenHarness({
      connState: 'reconnecting',
      hasClient: true,
      initialLoading: true,
    });

    await h.onLoadScreen();

    assert.equal(h.rpcCalls.length, 0, 'offline guard must not invoke mobile.getTaskScreen RPC');
    assert.equal(h.getLoadingScreen(), false, 'loadingScreen must be cleared immediately when offline');
    assert.equal(h.getRemoteNotice()?.remoteReachable, false);
    assert.equal(
      h.getRemoteNotice()?.remoteError,
      '当前处于离线状态，恢复连接后可查看实时终端',
    );
  });

  it('returns early when clientRef is null, sets offline remoteScreenError, and clears spinner', async () => {
    const h = createOnLoadScreenHarness({
      connState: 'connected',
      hasClient: false,
      initialLoading: true,
    });

    await h.onLoadScreen();

    assert.equal(h.rpcCalls.length, 0);
    assert.equal(h.getLoadingScreen(), false);
    assert.equal(h.getRemoteNotice()?.remoteReachable, false);
    assert.equal(
      h.getRemoteNotice()?.remoteError,
      '当前处于离线状态，恢复连接后可查看实时终端',
    );
  });

  it('catches RPC failure cleanly, surfaces error message in remoteScreenError, and resets loadingScreen', async () => {
    const h = createOnLoadScreenHarness({
      connState: 'connected',
      callSpaceRouted: async () => {
        throw new Error('terminal bridge timeout (15s)');
      },
    });

    const unhandled = await trackUnhandledRejections(async () => {
      void h.onLoadScreen();
      await new Promise<void>(resolve => setImmediate(resolve));
    });

    assert.equal(unhandled.length, 0, 'RPC error in onLoadScreen must not leak unhandled rejection');
    assert.equal(h.rpcCalls.length, 1);
    assert.equal(h.rpcCalls[0].action, 'mobile.getTaskScreen');
    assert.equal(h.getLoadingScreen(), false, 'loadingScreen must reset to false in finally');
    assert.deepEqual(h.loadingHistory, [true, false]);
    assert.equal(h.getRemoteNotice()?.remoteReachable, false);
    assert.equal(h.getRemoteNotice()?.remoteError, 'terminal bridge timeout (15s)');
  });

  it('ignores stale RPC rejection and resolution after switching to another task', async () => {
    const defReject = createDeferred<unknown>();
    const hReject = createOnLoadScreenHarness({
      taskId: 'task-a',
      connState: 'connected',
      callSpaceRouted: () => defReject.promise,
    });

    const unhandled = await trackUnhandledRejections(async () => {
      const p = hReject.onLoadScreen();
      assert.equal(hReject.getLoadingScreen(), true);
      // User switches to task-b while task-a screen request is still in flight
      hReject.selectedTaskIdRef.current = 'task-b';
      hReject.setRemoteNotice(null);
      defReject.reject(new Error('stale task-a error'));
      await p;
    });

    assert.equal(unhandled.length, 0);
    assert.equal(hReject.getRemoteNotice(), null, 'stale task-a error must not overwrite task-b notice');
    assert.equal(
      hReject.getLoadingScreen(),
      true,
      'stale task-a finally must not clobber task-b loadingScreen state',
    );

    const defResolve = createDeferred<unknown>();
    const hResolve = createOnLoadScreenHarness({
      taskId: 'task-a',
      connState: 'connected',
      callSpaceRouted: () => defResolve.promise,
    });
    const p2 = hResolve.onLoadScreen();
    hResolve.selectedTaskIdRef.current = 'task-b';
    defResolve.resolve({ screen: 'stale output from A', remoteReachable: true });
    await p2;

    assert.equal(hResolve.screenFullCalls.length, 0, 'stale task-a screen must not overwrite task-b screen');
  });

  it('loads screen successfully when connected, clears prior offline notice, and resets spinner', async () => {
    const h = createOnLoadScreenHarness({
      taskId: 'task-a',
      connState: 'connected',
      callSpaceRouted: async () => ({ screen: 'build passed\n', remoteReachable: true }),
    });
    h.setRemoteNotice({
      remoteReachable: false,
      remoteError: '当前处于离线状态，恢复连接后可查看实时终端',
    });

    await h.onLoadScreen();

    assert.equal(h.screenFullCalls.length, 1);
    assert.deepEqual(h.screenFullCalls[0], { tid: 'task-a', text: 'build passed\n' });
    assert.equal(h.getRemoteNotice(), null, 'successful screen load must clear prior offline notice');
    assert.equal(h.getLoadingScreen(), false);
  });
});

describe('Wave-31 #6 — SettingsScreen local test notification onPress guard', () => {
  it('wraps triggerLocalAlertNotification in try/catch with Alert.alert("测试提醒失败", ...)', () => {
    const { exprNode, sf } = findJsxPropBySiblingLabel(
      'src/screens/SettingsScreen.tsx',
      'GlassButton',
      '发送本机测试提醒',
      'onPress',
    );

    assert.ok(ts.isArrowFunction(exprNode), 'onPress should be an arrow function');
    assert.ok(ts.isBlock(exprNode.body), 'onPress body should be a block');

    let foundTryWithTriggerAndAlertCatch = false;
    const visit = (node: import('typescript').Node) => {
      if (ts.isTryStatement(node) && node.catchClause) {
        const tryText = node.tryBlock.getText(sf);
        const catchText = node.catchClause.getText(sf);
        if (
          tryText.includes('triggerLocalAlertNotification') &&
          catchText.includes("Alert.alert('测试提醒失败'")
        ) {
          foundTryWithTriggerAndAlertCatch = true;
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(exprNode.body);

    assert.ok(
      foundTryWithTriggerAndAlertCatch,
      'SettingsScreen local test notification onPress must wrap triggerLocalAlertNotification in try/catch calling Alert.alert("测试提醒失败", ...)',
    );
  });

  it('catches rejected triggerLocalAlertNotification at runtime and shows failure Alert with zero unhandled rejections', async () => {
    const { exprSrc } = findJsxPropBySiblingLabel(
      'src/screens/SettingsScreen.tsx',
      'GlassButton',
      '发送本机测试提醒',
      'onPress',
    );

    const alerts: Array<{ title: string; message: string }> = [];
    let shouldFail: Error | string | null = new Error('Expo notifications native module unavailable');
    let returnOk = true;

    const onPress = transpileExprToFn<() => Promise<void>>(
      exprSrc,
      {
        notifPrefs: { enabled: true },
        triggerLocalAlertNotification: async () => {
          if (shouldFail !== null) throw shouldFail;
          return returnOk;
        },
        Alert: {
          alert: (title: string, message: string) => {
            alerts.push({ title, message });
          },
        },
      },
      'settingsTestNotifOnPress.ts',
    );

    const unhandled = await trackUnhandledRejections(async () => {
      void onPress();
      await new Promise<void>(resolve => setImmediate(resolve));
    });

    assert.equal(unhandled.length, 0, 'SettingsScreen test notification failure must not leak unhandled rejection');
    assert.deepEqual(alerts, [
      { title: '测试提醒失败', message: 'Expo notifications native module unavailable' },
    ]);

    alerts.length = 0;
    shouldFail = null;
    returnOk = false;
    await onPress();
    assert.deepEqual(alerts, [
      { title: '未获得通知权限', message: '请在系统设置中允许星舵发送通知与提示音。' },
    ]);
  });
});
