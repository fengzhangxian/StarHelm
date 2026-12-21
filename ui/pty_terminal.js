// StarHelm Native xterm.js Terminal Manager (ConPTY / Unix PTY + LRU instance pool)
// Keeps up to 4 live xterm.Terminal instances warm across task switches and 实时终端 <-> 对话流 view toggles!
(() => {
  'use strict';

  const MAX_POOL = 4;
  const pool = new Map(); // taskId -> entry
  let activeTaskId = '';
  let subscribed = false;

  function b64ToBytes(b64) {
    if (!b64) return new Uint8Array(0);
    const bin = atob(b64);
    const len = bin.length;
    const out = new Uint8Array(len);
    for (let i = 0; i < len; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  function currentXtermTheme() {
    const isLight = document.documentElement.dataset.mode === 'light';
    if (isLight) {
      let accent = '#2563eb';
      let accentRgb = '37, 99, 235';
      try {
        const cs = getComputedStyle(document.documentElement);
        const a = cs.getPropertyValue('--accent').trim();
        const rgb = cs.getPropertyValue('--accent-rgb').trim();
        if (a) accent = a;
        if (rgb) accentRgb = rgb;
      } catch {}
      return {
        background: '#00000000',
        foreground: '#1e293b',
        cursor: accent,
        cursorAccent: '#ffffff',
        selectionBackground: `rgba(${accentRgb}, 0.20)`,
        black: '#1e293b',
        red: '#dc2626',
        green: '#059669',
        yellow: '#b45309',
        blue: '#2563eb',
        magenta: '#7c3aed',
        cyan: '#0284c7',
        white: '#475569',
        brightBlack: '#475569',
        brightRed: '#b91c1c',
        brightGreen: '#047857',
        brightYellow: '#92400e',
        brightBlue: '#1d4ed8',
        brightMagenta: '#6d28d9',
        brightCyan: '#0369a1',
        brightWhite: '#0f172a',
      };
    }
    return {
      background: '#00000000',
      foreground: '#e5ecf6',
      cursor: '#7dd3fc',
      cursorAccent: '#0d111a',
      selectionBackground: 'rgba(96, 165, 250, 0.32)',
      black: '#1a2130',
      red: '#f87171',
      green: '#4ade80',
      yellow: '#facc15',
      blue: '#60a5fa',
      magenta: '#c084fc',
      cyan: '#22d3ee',
      white: '#dbe4f0',
      brightBlack: '#6b7a94',
      brightRed: '#fca5a5',
      brightGreen: '#86efac',
      brightYellow: '#fde047',
      brightBlue: '#93c5fd',
      brightMagenta: '#d8b4fe',
      brightCyan: '#67e8f9',
      brightWhite: '#f8fafc',
    };
  }

  let _cachedMonoFont = '';
  function resolveMonoFont(forceRefresh) {
    if (!forceRefresh && _cachedMonoFont) return _cachedMonoFont;
    try {
      const v = getComputedStyle(document.documentElement).getPropertyValue('--font-mono').trim();
      if (v) {
        _cachedMonoFont = v;
        return v;
      }
    } catch (_) {}
    _cachedMonoFont = '"SF Mono", Menlo, "JetBrains Mono", "Cascadia Code", Consolas, "PingFang SC", "Microsoft YaHei", monospace';
    return _cachedMonoFont;
  }

  function callBackendSafe(action, payload) {
    if (typeof window.starhelmCall === 'function') {
      return window.starhelmCall(action, payload);
    }
    return Promise.reject(new Error('bridge unavailable'));
  }

  function notifyStatusIfActive(entry, live, info) {
    if (!entry || entry.taskId !== activeTaskId || !entry.hostEl?.isConnected) return;
    if (typeof entry.onStatus === 'function') {
      entry.onStatus(live, info);
    }
  }

  function applyChunk(entry, msg) {
    if (msg.reset) {
      entry.term.reset();
      entry.seq = 0;
      entry.offlineRendered = '';
    }
    if (typeof msg.seq === 'number' && msg.seq > 0) {
      if (msg.seq < entry.seq) {
        // Brand-new PTY spawned with reset RingBuffer (e.g. after --resume / restart): resync full snapshot!
        hydrateFromBackend(entry, true);
        return;
      }
      if (msg.seq === entry.seq) return;
      entry.seq = msg.seq;
    }
    entry.live = true;
    if (msg.data) {
      const bytes = b64ToBytes(msg.data);
      if (bytes.length) entry.term.write(bytes);
    }
    notifyStatusIfActive(entry, true);
  }

  function ensureSubscribed() {
    if (subscribed) return;
    if (typeof window.starhelmOnPty !== 'function') return;
    subscribed = true;
    window.starhelmOnPty((msg) => {
      if (!msg || !msg.taskId) return;
      const entry = pool.get(msg.taskId);
      if (!entry) return;
      // Skip parsing live ANSI bytes for detached background pooled terminals; mark dirty so remount resyncs cleanly.
      if (entry.taskId !== activeTaskId || !entry.hostEl?.isConnected) {
        entry.needsResync = true;
        return;
      }
      if (entry.hydrating) {
        // Buffer live chunks arriving while ptyAttach / chunked replay is in flight so initial replay is never interleaved!
        if (entry.pendingOverflow || entry.pendingChunks.length >= 512) {
          entry.pendingOverflow = true;
        } else {
          entry.pendingChunks.push(msg);
        }
        return;
      }
      applyChunk(entry, msg);
    });
  }

  function touchLRU(taskId, entry) {
    pool.delete(taskId);
    pool.set(taskId, entry);
    while (pool.size > MAX_POOL) {
      const oldestKey = pool.keys().next().value;
      if (!oldestKey || oldestKey === activeTaskId) break;
      const victim = pool.get(oldestKey);
      pool.delete(oldestKey);
      disposeEntry(victim);
    }
  }

  function saveScrollPos(entry) {
    if (!entry || !entry.opened) return;
    try {
      const buf = entry.term.buffer.active;
      entry.savedYdisp = buf.viewportY;
      entry.savedAtBottom = buf.viewportY >= buf.baseY - 1;
    } catch (_) {}
  }

  function restoreScrollPos(entry) {
    if (!entry || !entry.opened || !entry.hostEl?.isConnected) return;
    requestAnimationFrame(() => {
      if (!entry.hostEl?.isConnected) return;
      try {
        if (entry.savedAtBottom !== false) {
          entry.term.scrollToBottom();
        } else if (typeof entry.savedYdisp === 'number') {
          entry.term.scrollToLine(entry.savedYdisp);
        }
        entry.term.refresh(0, Math.max(0, entry.term.rows - 1));
      } catch (_) {}
    });
  }

  function detachEntry(entry) {
    if (!entry) return;
    saveScrollPos(entry);
    if (entry.hydrating) {
      entry.needsResync = true;
      entry.hydrating = false;
      entry.pendingChunks = [];
      entry.pendingOverflow = false;
      entry.hydrateGen++;
    }
    entry.onStatus = null;
    entry.onToast = null;
    if (entry.resizeTimer) {
      clearTimeout(entry.resizeTimer);
      entry.resizeTimer = 0;
    }
    if (entry.resizeRaf) {
      cancelAnimationFrame(entry.resizeRaf);
      entry.resizeRaf = 0;
    }
    if (entry.resizeObs) {
      try { entry.resizeObs.disconnect(); } catch (_) {}
      entry.resizeObs = null;
    }
    if (entry.hostEl && entry.hostEl.parentNode) {
      entry.hostEl.parentNode.removeChild(entry.hostEl);
    }
    entry.mountedIn = null;
  }

  function disposeEntry(entry) {
    if (!entry) return;
    detachEntry(entry);
    try { entry.term.dispose(); } catch (_) {}
  }

  function createEntry(taskId) {
    const TerminalCtor = window.Terminal;
    if (typeof TerminalCtor !== 'function') return null;

    const hostEl = document.createElement('div');
    hostEl.className = 'xterm-host';
    hostEl.dataset.ptyTask = taskId;

    const term = new TerminalCtor({
      fontFamily: resolveMonoFont(),
      fontSize: 13,
      lineHeight: 1.32,
      cursorBlink: true,
      cursorStyle: 'bar',
      scrollback: 5000,
      convertEol: false,
      allowTransparency: true,
      allowProposedApi: true,
      macOptionIsMeta: true,
      rightClickSelectsWord: false,
      theme: currentXtermTheme(),
    });

    const fitAddon = window.FitAddon?.FitAddon ? new window.FitAddon.FitAddon() : null;
    if (fitAddon) term.loadAddon(fitAddon);

    if (window.WebLinksAddon?.WebLinksAddon) {
      const linksAddon = new window.WebLinksAddon.WebLinksAddon((_ev, uri) => {
        if (uri) callBackendSafe('openExternalURL', { url: uri }).catch(() => {});
      });
      term.loadAddon(linksAddon);
    }

    if (window.Unicode11Addon?.Unicode11Addon) {
      try {
        const u11 = new window.Unicode11Addon.Unicode11Addon();
        term.loadAddon(u11);
        term.unicode.activeVersion = '11';
      } catch (_) {}
    }

    const entry = {
      taskId,
      term,
      fitAddon,
      hostEl,
      opened: false,
      seq: 0,
      live: false,
      hydrating: false,
      hydrated: false,
      needsResync: false,
      hydrateGen: 0,
      pendingChunks: [],
      pendingOverflow: false,
      offlineRendered: '',
      mountedIn: null,
      resizeObs: null,
      resizeTimer: 0,
      resizeRaf: 0,
      lastCols: 0,
      lastRows: 0,
      savedAtBottom: true,
      savedYdisp: 0,
      onStatus: null,
      onToast: null,
    };

    const copySelectionText = (sel) => {
      if (!sel) return Promise.resolve();
      return callBackendSafe('copyText', { text: sel })
        .catch(() => (navigator.clipboard?.writeText ? navigator.clipboard.writeText(sel) : Promise.reject()));
    };
    const readClipboardText = () => {
      return callBackendSafe('readClipboardText')
        .then((res) => (res && typeof res.text === 'string' ? res.text : ''))
        .catch(() => (navigator.clipboard?.readText ? navigator.clipboard.readText() : ''));
    };

    // Smart Ctrl+C / Cmd+C (copy if selection exists, else SIGINT on Ctrl+C only) & Ctrl+V / Cmd+V (native paste -> xterm handlePasteEvent)
    term.attachCustomKeyEventHandler((ev) => {
      if (ev.type !== 'keydown') return true;
      const ctrlOrMeta = ev.ctrlKey || ev.metaKey;
      if (ctrlOrMeta && !ev.altKey && (ev.key === 'c' || ev.key === 'C')) {
        if (term.hasSelection()) {
          const sel = term.getSelection();
          if (sel) {
            copySelectionText(sel).then(() => {
              term.clearSelection();
              if (typeof entry.onToast === 'function') entry.onToast('已复制终端选中文本');
            }).catch(() => {});
          }
          return false;
        }
        // On macOS, Cmd+C without selection must not send SIGINT; only Ctrl+C interrupts.
        // Also never send SIGINT on Ctrl+Shift+C (standard terminal copy shortcut) when nothing is selected.
        if ((ev.metaKey && !ev.ctrlKey) || ev.shiftKey) return false;
        return true; // let xterm send \x03 SIGINT
      }
      if (ctrlOrMeta && !ev.altKey && (ev.key === 'v' || ev.key === 'V')) {
        // Return false so xterm does NOT emit raw \x16; browser fires native paste event which xterm's
        // built-in handlePasteEvent routes via term.paste() with exact DECSET 2004 bracketed-paste awareness!
        return false;
      }
      return true;
    });

    // Right-click: copy selection if any, else paste clipboard via xterm's bracketed-paste-aware term.paste()
    hostEl.addEventListener('contextmenu', (ev) => {
      ev.preventDefault();
      if (term.hasSelection()) {
        const sel = term.getSelection();
        if (sel) {
          copySelectionText(sel).then(() => {
            term.clearSelection();
            if (typeof entry.onToast === 'function') entry.onToast('已复制终端选中文本');
          }).catch(() => {});
        }
      } else if (entry.live) {
        readClipboardText().then((txt) => {
          if (txt && entry.live && entry.opened && entry.hostEl?.isConnected) entry.term.paste(txt);
        }).catch(() => {});
      }
    });

    term.onData((data) => {
      if (!data) return;
      if (!entry.live) {
        const now = Date.now();
        if (!entry._lastDormantProbe || now - entry._lastDormantProbe > 1200) {
          entry._lastDormantProbe = now;
          hydrateFromBackend(entry, false).then(() => {
            if (entry.live) {
              callBackendSafe('ptyInput', { taskId, data })
                .then((res) => { if (res?.task) window.__starhelmApplyTaskDelta?.(res.task, res.stateVersion); })
                .catch(() => {});
            } else if (typeof entry.onToast === 'function' && (data === '\r' || data.trim().length > 0)) {
              entry.onToast('原生终端已休眠，请使用下方快捷输入框发送消息以自动续接会话');
            }
          });
        }
        return;
      }
      callBackendSafe('ptyInput', { taskId, data })
        .then((res) => {
          if (res?.task) window.__starhelmApplyTaskDelta?.(res.task, res.stateVersion);
        })
        .catch(() => {
          // Guard against rapid-typing IPC/toast storm: only flip & re-hydrate once when transitioning live -> dormant!
          if (!entry.live) return;
          entry.live = false;
          notifyStatusIfActive(entry, false, { live: false });
          hydrateFromBackend(entry, false);
          const now = Date.now();
          if (typeof entry.onToast === 'function' && (!entry._lastDeadToast || now - entry._lastDeadToast > 1500)) {
            entry._lastDeadToast = now;
            entry.onToast('终端会话已休眠，请通过下方快捷输入框发送指令自动续接');
          }
        });
    });

    return entry;
  }

  function scheduleFit(entry, immediate) {
    if (!entry || !entry.fitAddon || !entry.opened) return;
    const doFit = () => {
      entry.resizeTimer = 0;
      entry.resizeRaf = 0;
      if (!entry.hostEl.isConnected || entry.hostEl.offsetWidth < 40 || entry.hostEl.offsetHeight < 40) return;
      try {
        entry.fitAddon.fit();
        const cols = entry.term.cols;
        const rows = entry.term.rows;
        if (entry.live && cols >= 20 && rows >= 6 && (cols !== entry.lastCols || rows !== entry.lastRows)) {
          entry.lastCols = cols;
          entry.lastRows = rows;
          callBackendSafe('ptyResize', { taskId: entry.taskId, cols, rows }).catch(() => {});
        }
      } catch (_) {}
    };
    if (entry.resizeTimer) {
      clearTimeout(entry.resizeTimer);
      entry.resizeTimer = 0;
    }
    if (entry.resizeRaf) {
      cancelAnimationFrame(entry.resizeRaf);
      entry.resizeRaf = 0;
    }
    if (immediate) {
      entry.resizeRaf = requestAnimationFrame(doFit);
    } else {
      entry.resizeTimer = setTimeout(doFit, 60);
    }
  }

  // Write large replay snapshots in 24 KiB frame-paced slices so xterm.js never stalls the WebView2 main thread.
  function writeBytesChunked(entry, bytes, gen, onDone) {
    const abortDetached = () => {
      if (entry.hydrateGen === gen && !entry.hostEl?.isConnected) {
        entry.hydrating = false;
        entry.needsResync = true;
        entry.pendingChunks = [];
        entry.pendingOverflow = false;
        return true;
      }
      return false;
    };
    const CHUNK = 24 * 1024;
    if (!bytes || !bytes.length) {
      if (abortDetached()) return;
      if (entry.hydrateGen === gen) onDone();
      return;
    }
    if (abortDetached()) return;
    if (bytes.length <= CHUNK) {
      entry.term.write(bytes, () => {
        if (entry.hydrateGen !== gen) return;
        if (abortDetached()) return;
        onDone();
      });
      return;
    }
    let offset = 0;
    const step = () => {
      if (entry.hydrateGen !== gen) return;
      if (abortDetached()) return;
      const end = Math.min(bytes.length, offset + CHUNK);
      const slice = bytes.subarray(offset, end);
      offset = end;
      entry.term.write(slice, () => {
        if (entry.hydrateGen !== gen) return;
        if (abortDetached()) return;
        if (offset < bytes.length) {
          requestAnimationFrame(step);
        } else {
          onDone();
        }
      });
    };
    step();
  }

  function hydrateFromBackend(entry, forceSnapshot, resyncDepth = 0) {
    if (!entry) return Promise.resolve();
    const gen = ++entry.hydrateGen;
    entry.hydrating = true;
    entry.pendingChunks = [];
    entry.pendingOverflow = false;
    return callBackendSafe('ptyAttach', { taskId: entry.taskId })
      .then((info) => {
        if (entry.hydrateGen !== gen) return;
        entry.hydrated = true;
        entry.needsResync = false;
        if (!info) {
          entry.hydrating = false;
          return;
        }
        entry.live = Boolean(info.live);
        const finishLive = () => {
          if (entry.hydrateGen !== gen) return;
          entry.hydrating = false;
          entry.lastCols = info.cols || 0;
          entry.lastRows = info.rows || 0;
          const overflowed = Boolean(entry.pendingOverflow);
          const queued = entry.pendingChunks;
          entry.pendingChunks = [];
          entry.pendingOverflow = false;
          const needsResync = overflowed || queued.some(
            (ch) => ch && (ch.reset === true || (typeof ch.seq === 'number' && ch.seq < entry.seq))
          );
          if (needsResync) {
            if (entry.hostEl?.isConnected) {
              if (resyncDepth < 3) {
                hydrateFromBackend(entry, true, resyncDepth + 1);
                return;
              }
            } else {
              entry.needsResync = true;
              return;
            }
          }
          for (const ch of queued) {
            if (ch && (ch.reset === true || typeof ch.seq !== 'number' || ch.seq > entry.seq)) {
              applyChunk(entry, ch);
            }
          }
          scheduleFit(entry, true);
          notifyStatusIfActive(entry, entry.live, info);
        };
        if (info.live) {
          const needReplay = Boolean(forceSnapshot) || (info.seq !== entry.seq) || Boolean(entry.offlineRendered);
          if (info.snapshotB64 && needReplay) {
            entry.term.reset();
            entry.offlineRendered = '';
            const bytes = b64ToBytes(info.snapshotB64);
            writeBytesChunked(entry, bytes, gen, () => {
              entry.seq = info.seq || 0;
              finishLive();
            });
            return;
          }
          if (typeof info.seq === 'number') {
            entry.seq = info.seq;
          }
          finishLive();
          return;
        }
        entry.lastCols = 0;
        entry.lastRows = 0;
        entry.seq = 0;
        const finishOffline = () => {
          if (entry.hydrateGen !== gen) return;
          entry.hydrating = false;
          if (entry.pendingChunks.length > 0 || entry.pendingOverflow) {
            entry.pendingChunks = [];
            entry.pendingOverflow = false;
            if (entry.hostEl?.isConnected) {
              if (resyncDepth < 3) hydrateFromBackend(entry, true, resyncDepth + 1);
            } else {
              entry.needsResync = true;
            }
            return;
          }
          notifyStatusIfActive(entry, entry.live, info);
        };
        if (info.plainScreen && info.plainScreen !== entry.offlineRendered) {
          entry.term.reset();
          entry.offlineRendered = info.plainScreen;
          const maxRule = Math.max(20, (entry.term.cols || 80) - 2);
          const normalized = info.plainScreen.replace(/\r?\n/g, '\n').split('\n').map((ln) => {
            const tr = ln.trim();
            if (tr.length > maxRule && /^[-─━═]+$/.test(tr)) return tr[0].repeat(maxRule);
            return ln;
          }).join('\r\n');
          if (normalized.length > 24 * 1024 && typeof TextEncoder === 'function') {
            const bytes = new TextEncoder().encode(normalized);
            if (!bytes.length) {
              finishOffline();
              return;
            }
            writeBytesChunked(entry, bytes, gen, finishOffline);
            return;
          }
          entry.term.write(normalized);
        }
        finishOffline();
      })
      .catch(() => {
        if (entry.hydrateGen === gen) {
          entry.hydrating = false;
          entry.pendingChunks = [];
          entry.pendingOverflow = false;
        }
      });
  }

  function unmountAll() {
    for (const entry of pool.values()) {
      detachEntry(entry);
    }
  }

  function mount(taskId, containerEl, opts = {}) {
    if (!taskId || !containerEl) return;
    ensureSubscribed();
    activeTaskId = taskId;

    // Detach any other mounted terminal without destroying it
    for (const entry of pool.values()) {
      if (entry.taskId !== taskId && entry.hostEl && entry.hostEl.parentNode) {
        detachEntry(entry);
      }
    }

    let entry = pool.get(taskId);
    const isFresh = !entry;
    if (!entry) {
      entry = createEntry(taskId);
      if (!entry) return;
    }
    entry.onStatus = opts.onStatus || null;
    entry.onToast = opts.onToast || null;
    touchLRU(taskId, entry);

    const reattached = entry.opened && entry.hostEl.parentNode !== containerEl;
    if (entry.hostEl.parentNode !== containerEl) {
      containerEl.innerHTML = '';
      containerEl.appendChild(entry.hostEl);
      entry.mountedIn = containerEl;
    }

    const curMode = document.documentElement.dataset.mode || 'dark';
    const curThId = document.documentElement.dataset.theme || '';
    if (!entry.opened) {
      entry.term.open(entry.hostEl);
      entry.opened = true;
      entry.appliedThemeSig = `${curMode}|${curThId}|${resolveMonoFont(false)}`;
    } else {
      const font = resolveMonoFont(false);
      const themeSig = `${curMode}|${curThId}|${font}`;
      if (entry.appliedThemeSig !== themeSig) {
        entry.term.options.theme = currentXtermTheme();
        entry.term.options.fontFamily = font;
        entry.appliedThemeSig = themeSig;
      }
      if (reattached) restoreScrollPos(entry);
    }

    if (entry.resizeObs) {
      try { entry.resizeObs.disconnect(); } catch (_) {}
    }
    if (typeof ResizeObserver === 'function') {
      entry.resizeObs = new ResizeObserver(() => scheduleFit(entry, false));
      entry.resizeObs.observe(containerEl);
    }

    scheduleFit(entry, true);
    hydrateFromBackend(entry, isFresh || !entry.hydrated || Boolean(entry.needsResync));
  }

  function syncTheme() {
    const theme = currentXtermTheme();
    const font = resolveMonoFont(true);
    const mode = document.documentElement.dataset.mode || 'dark';
    const thId = document.documentElement.dataset.theme || '';
    const themeSig = `${mode}|${thId}|${font}`;
    for (const entry of pool.values()) {
      try {
        entry.term.options.allowTransparency = true;
        entry.term.options.theme = theme;
        entry.term.options.fontFamily = font;
        entry.appliedThemeSig = themeSig;
      } catch (_) {}
    }
  }

  function reattachActive() {
    if (!activeTaskId) return;
    const entry = pool.get(activeTaskId);
    if (entry && entry.hostEl && entry.hostEl.isConnected) {
      // Only replay RingBuffer if backend seq advanced while hidden (or entry was marked dirty); avoid 512 KiB re-parse on every Alt+Tab!
      hydrateFromBackend(entry, Boolean(entry.needsResync));
    }
  }

  function sendRaw(taskId, data) {
    if (!taskId || !data) return Promise.resolve();
    const entry = pool.get(taskId);
    return callBackendSafe('ptyInput', { taskId, data })
      .then((res) => {
        if (res?.task) window.__starhelmApplyTaskDelta?.(res.task, res.stateVersion);
        return res;
      })
      .catch((err) => {
        if (entry) {
          entry.live = false;
          notifyStatusIfActive(entry, false, { live: false });
          hydrateFromBackend(entry, false);
        }
        return Promise.reject(err);
      });
  }

  function focus(taskId) {
    const entry = pool.get(taskId || activeTaskId);
    if (entry && entry.opened) {
      try { entry.term.focus(); } catch (_) {}
    }
  }

  function getPlainText(taskId) {
    const entry = pool.get(taskId || activeTaskId);
    if (!entry || !entry.opened) return '';
    try {
      const buf = entry.term.buffer.active;
      const lines = [];
      for (let i = 0; i < buf.length; i++) {
        const line = buf.getLine(i);
        if (line) lines.push(line.translateToString(true));
      }
      while (lines.length && !lines[lines.length - 1].trim()) lines.pop();
      return lines.join('\n');
    } catch (_) {
      return '';
    }
  }

  function isLive(taskId) {
    const entry = pool.get(taskId || activeTaskId);
    return Boolean(entry && entry.live);
  }

  function getSelection(taskId) {
    const entry = pool.get(taskId || activeTaskId);
    if (!entry || !entry.opened || !entry.term) return '';
    try {
      return entry.term.hasSelection() ? String(entry.term.getSelection() || '') : '';
    } catch (_) {
      return '';
    }
  }

  function clearSelection(taskId) {
    const entry = pool.get(taskId || activeTaskId);
    if (!entry || !entry.opened || !entry.term) return;
    try { entry.term.clearSelection(); } catch (_) {}
  }

  function pasteText(taskId, text) {
    const entry = pool.get(taskId || activeTaskId);
    if (!entry || !entry.opened || !entry.live || !entry.term || !text) return false;
    try {
      entry.term.focus();
      entry.term.paste(String(text));
      return true;
    } catch (_) {
      return false;
    }
  }

  window.StarHelmPTY = {
    mount,
    unmountAll,
    syncTheme,
    reattachActive,
    sendRaw,
    focus,
    getPlainText,
    isLive,
    getSelection,
    clearSelection,
    pasteText,
  };
})();
