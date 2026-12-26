import { useSyncExternalStore } from 'react';

export interface TaskScreenSnapshot {
  taskId: string;
  text: string;
  updatedAt: number | undefined;
}

export interface TaskScreenPacket {
  screen?: string;
  delta?: boolean;
  keepLines?: number;
  tail?: string;
  dockOnly?: boolean;
  dockScreen?: string;
}

export interface ChatStreamFrame {
  sessionId: string;
  text: string;
  engine?: string;
}

const EMPTY_TASK_SCREEN: TaskScreenSnapshot = Object.freeze({
  taskId: '',
  text: '',
  updatedAt: undefined,
});

// ---------------------------------------------------------------------------
// Isolated Task Screen Store (mutable line buffer + 300ms throttled join/emit)
// ---------------------------------------------------------------------------

export const MAX_LIVE_SCREEN_LINES = 2000;

let screenSnapshot: TaskScreenSnapshot = EMPTY_TASK_SCREEN;
let screenBufferTaskId = '';
let screenLines: string[] = [];
let screenBaseLineOffset = 0;
let screenPendingFullText: string | null = null;
let screenDirty = false;
let screenLastFlushAt = 0;
let screenFlushTimer: ReturnType<typeof setTimeout> | null = null;
const screenListeners = new Set<() => void>();

function emitTaskScreen(): void {
  screenListeners.forEach(fn => fn());
}

function ingestFullScreenText(text: string): void {
  if (!text) {
    screenLines = [];
    screenBaseLineOffset = 0;
    screenPendingFullText = '';
    return;
  }
  let nlCount = 0;
  let pos = -1;
  while ((pos = text.indexOf('\n', pos + 1)) !== -1) {
    nlCount++;
    if (nlCount >= MAX_LIVE_SCREEN_LINES) break;
  }
  if (nlCount < MAX_LIVE_SCREEN_LINES) {
    screenLines = [];
    screenBaseLineOffset = 0;
    screenPendingFullText = text;
    return;
  }
  const lines = text.split('\n');
  const excess = lines.length - MAX_LIVE_SCREEN_LINES;
  screenLines = excess > 0 ? lines.slice(excess) : lines;
  screenBaseLineOffset = excess > 0 ? excess : 0;
  screenPendingFullText = null;
}

function materializeLinesIfNeeded(): void {
  if (screenPendingFullText !== null) {
    screenLines = screenPendingFullText.length > 0 ? screenPendingFullText.split('\n') : [];
    screenPendingFullText = null;
    if (screenLines.length > MAX_LIVE_SCREEN_LINES) {
      const excess = screenLines.length - MAX_LIVE_SCREEN_LINES;
      screenLines = screenLines.slice(excess);
      screenBaseLineOffset += excess;
    }
  }
}

export function getTaskScreenBaseLineOffset(): number {
  return screenBaseLineOffset;
}

function flushTaskScreenInternal(now = Date.now()): void {
  if (!screenDirty) return;
  const nextText =
    screenPendingFullText !== null ? screenPendingFullText : screenLines.join('\n');
  screenDirty = false;
  screenLastFlushAt = now;
  if (
    screenSnapshot.taskId === screenBufferTaskId &&
    screenSnapshot.text === nextText &&
    screenSnapshot.updatedAt !== undefined
  ) {
    return;
  }
  screenSnapshot = {
    taskId: screenBufferTaskId,
    text: nextText,
    updatedAt: now,
  };
  emitTaskScreen();
}

export function getTaskScreenSnapshot(): TaskScreenSnapshot {
  return screenSnapshot;
}

export function subscribeTaskScreen(listener: () => void): () => void {
  screenListeners.add(listener);
  return () => {
    screenListeners.delete(listener);
  };
}

export function cancelTaskScreenFlush(): void {
  if (screenFlushTimer) {
    clearTimeout(screenFlushTimer);
    screenFlushTimer = null;
  }
}

export function clearTaskScreen(): void {
  cancelTaskScreenFlush();
  screenBufferTaskId = '';
  screenLines = [];
  screenBaseLineOffset = 0;
  screenPendingFullText = null;
  screenDirty = false;
  screenLastFlushAt = 0;
  if (screenSnapshot !== EMPTY_TASK_SCREEN) {
    screenSnapshot = EMPTY_TASK_SCREEN;
    emitTaskScreen();
  }
}

export function setTaskScreenFull(
  taskId: string,
  text: string,
  updatedAt?: number,
): void {
  cancelTaskScreenFlush();
  screenBufferTaskId = taskId;
  ingestFullScreenText(text);
  screenDirty = false;
  const boundedText =
    screenPendingFullText !== null ? screenPendingFullText : screenLines.join('\n');
  const nextUpdatedAt = updatedAt !== undefined ? updatedAt : boundedText ? Date.now() : undefined;
  screenLastFlushAt = nextUpdatedAt ?? 0;
  if (
    screenSnapshot.taskId === taskId &&
    screenSnapshot.text === boundedText &&
    screenSnapshot.updatedAt === nextUpdatedAt
  ) {
    return;
  }
  screenSnapshot = {
    taskId,
    text: boundedText,
    updatedAt: nextUpdatedAt,
  };
  emitTaskScreen();
}

export function setTaskScreenIfEmpty(
  taskId: string,
  text: string,
  updatedAt?: number,
): void {
  if (!taskId || !text) return;
  const hasExistingForTask =
    screenBufferTaskId === taskId &&
    (screenPendingFullText !== null
      ? screenPendingFullText.length > 0
      : screenLines.length > 0 || (screenSnapshot.taskId === taskId && screenSnapshot.text.length > 0));
  if (hasExistingForTask) return;
  setTaskScreenFull(taskId, text, updatedAt ?? Date.now());
}

/**
 * Ingest a `task:screen` WS packet into the mutable line buffer.
 * - `delta` packets splice `screenLines` in-place (zero full-string split/join per packet)
 *   and only join into a snapshot string on the 300ms flush.
 * - Returns `true` if the packet carried valid live terminal activity.
 */
export function pushTaskScreenPacket(
  taskId: string,
  packet: TaskScreenPacket | undefined,
  opts?: { now?: number; throttleMs?: number },
): boolean {
  if (!taskId || !packet) return false;
  const now = opts?.now ?? Date.now();
  const throttleMs = opts?.throttleMs ?? 300;

  if (screenBufferTaskId !== taskId) {
    cancelTaskScreenFlush();
    screenBufferTaskId = taskId;
    screenLines = [];
    screenBaseLineOffset = 0;
    screenPendingFullText = null;
    screenDirty = false;
    screenLastFlushAt = 0;
  }

  if (typeof packet.screen === 'string' && packet.screen.length > 0) {
    ingestFullScreenText(packet.screen);
    screenDirty = true;
  } else if (
    packet.delta &&
    typeof packet.tail === 'string' &&
    typeof packet.keepLines === 'number'
  ) {
    materializeLinesIfNeeded();
    const safeKeepLines = Math.max(0, packet.keepLines);
    if (safeKeepLines < screenBaseLineOffset) {
      screenLines.length = 0;
      screenBaseLineOffset = safeKeepLines;
    } else {
      const localKeep = Math.max(
        0,
        Math.min(screenLines.length, safeKeepLines - screenBaseLineOffset),
      );
      if (screenLines.length > localKeep) {
        screenLines.length = localKeep;
      }
    }
    if (packet.tail.indexOf('\n') === -1) {
      if (packet.tail.length > 0 || screenLines.length > 0) {
        screenLines.push(packet.tail);
      }
    } else {
      const tailParts = packet.tail.split('\n');
      for (let i = 0; i < tailParts.length; i++) {
        screenLines.push(tailParts[i]);
      }
    }
    if (screenLines.length > MAX_LIVE_SCREEN_LINES) {
      const excess = screenLines.length - MAX_LIVE_SCREEN_LINES;
      screenLines = screenLines.slice(excess);
      screenBaseLineOffset += excess;
    }
    screenDirty = true;
  } else if (
    packet.dockOnly &&
    typeof packet.dockScreen === 'string' &&
    packet.dockScreen.length > 0
  ) {
    if (screenDirty) {
      cancelTaskScreenFlush();
      flushTaskScreenInternal(now);
      return true;
    }
    if (
      screenSnapshot.taskId === taskId &&
      screenSnapshot.text.length > 0 &&
      now - screenLastFlushAt >= 500
    ) {
      screenLastFlushAt = now;
      screenSnapshot = {
        taskId,
        text: screenSnapshot.text,
        updatedAt: now,
      };
      emitTaskScreen();
    }
    return true;
  } else {
    return false;
  }

  const hasBufferedContent =
    screenPendingFullText !== null ? screenPendingFullText.length > 0 : screenLines.length > 0;
  const isFirstContentForTask =
    hasBufferedContent && (screenSnapshot.taskId !== taskId || screenSnapshot.text.length === 0);

  if (isFirstContentForTask || now - screenLastFlushAt >= throttleMs) {
    cancelTaskScreenFlush();
    flushTaskScreenInternal(now);
  } else if (!screenFlushTimer) {
    const capturedTaskId = taskId;
    screenFlushTimer = setTimeout(() => {
      screenFlushTimer = null;
      if (screenBufferTaskId !== capturedTaskId) return;
      flushTaskScreenInternal(Date.now());
    }, throttleMs);
  }

  return true;
}

export function useTaskScreen(): TaskScreenSnapshot {
  return useSyncExternalStore(
    subscribeTaskScreen,
    getTaskScreenSnapshot,
    getTaskScreenSnapshot,
  );
}

// ---------------------------------------------------------------------------
// Isolated Chat Stream Store (120ms throttled, never re-renders root App.tsx)
// ---------------------------------------------------------------------------

let chatSnapshot: ChatStreamFrame | null = null;
let chatPendingFrame: ChatStreamFrame | null = null;
let chatLastFlushAt = 0;
let chatFlushTimer: ReturnType<typeof setTimeout> | null = null;
const chatListeners = new Set<() => void>();

function emitChatStream(): void {
  chatListeners.forEach(fn => fn());
}

export function getChatStreamSnapshot(): ChatStreamFrame | null {
  return chatSnapshot;
}

export function subscribeChatStream(listener: () => void): () => void {
  chatListeners.add(listener);
  return () => {
    chatListeners.delete(listener);
  };
}

export function cancelChatStreamFlush(): void {
  if (chatFlushTimer) {
    clearTimeout(chatFlushTimer);
    chatFlushTimer = null;
  }
  chatPendingFrame = null;
}

export function clearChatStream(): void {
  cancelChatStreamFlush();
  chatLastFlushAt = 0;
  if (chatSnapshot !== null) {
    chatSnapshot = null;
    emitChatStream();
  }
}

export function pushChatStreamFrame(
  frame: ChatStreamFrame,
  opts?: { now?: number; throttleMs?: number },
): void {
  const now = opts?.now ?? Date.now();
  const throttleMs = opts?.throttleMs ?? 120;
  chatPendingFrame = frame;

  if (now - chatLastFlushAt >= throttleMs) {
    if (chatFlushTimer) {
      clearTimeout(chatFlushTimer);
      chatFlushTimer = null;
    }
    chatLastFlushAt = now;
    chatPendingFrame = null;
    chatSnapshot = frame;
    emitChatStream();
  } else if (!chatFlushTimer) {
    chatFlushTimer = setTimeout(() => {
      chatFlushTimer = null;
      const pending = chatPendingFrame;
      chatPendingFrame = null;
      if (pending) {
        chatLastFlushAt = Date.now();
        chatSnapshot = pending;
        emitChatStream();
      }
    }, throttleMs);
  }
}

export function useChatStream(): ChatStreamFrame | null {
  return useSyncExternalStore(
    subscribeChatStream,
    getChatStreamSnapshot,
    getChatStreamSnapshot,
  );
}
