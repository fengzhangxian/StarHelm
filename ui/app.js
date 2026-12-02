(() => {
  const THEMES = [
    // 深色系 (20 套)
    { id: 'carbon-slate',     name: '碳灰靛蓝', mode: 'dark',  bg: '#12141a', rail: '#181b23', c: '#4466ee' },
    { id: 'graphite-ice',     name: '石墨晴蓝', mode: 'dark',  bg: '#0d1622', rail: '#121e2e', c: '#38bdf8' },
    { id: 'obsidian-mono',    name: '黑曜单色', mode: 'dark',  bg: '#0a0a0c', rail: '#101013', c: '#e2e5ec' },
    { id: 'charcoal-amber',   name: '炭黑琥珀', mode: 'dark',  bg: '#1a1410', rail: '#231b15', c: '#f0a33a' },
    { id: 'nord-steel',       name: '北欧冷钢', mode: 'dark',  bg: '#1e2533', rail: '#252e40', c: '#7cc4fa' },
    { id: 'pine-dark',        name: '深松墨绿', mode: 'dark',  bg: '#0d1c17', rail: '#12261f', c: '#34d399' },
    { id: 'plum-carbon',      name: '烟紫深灰', mode: 'dark',  bg: '#1a1426', rail: '#231b33', c: '#a78bfa' },
    { id: 'tokyo-night',      name: '东京夜蓝', mode: 'dark',  bg: '#141724', rail: '#1a1e30', c: '#7aa2f7' },
    { id: 'catppuccin-mocha', name: '摩卡可可', mode: 'dark',  bg: '#181825', rail: '#1e1e2e', c: '#b4befe' },
    { id: 'dracula-velvet',   name: '德古拉紫', mode: 'dark',  bg: '#1b1c28', rail: '#232536', c: '#bd93f9' },
    { id: 'gruvbox-warm',     name: '复古陶褐', mode: 'dark',  bg: '#1d1a17', rail: '#26221e', c: '#fabd2f' },
    { id: 'rose-pine',        name: '玫瑰暮松', mode: 'dark',  bg: '#191724', rail: '#211e30', c: '#ebbcba' },
    { id: 'monokai-pro',      name: '摩登青柠', mode: 'dark',  bg: '#1c1b1f', rail: '#25232a', c: '#a9dc76' },
    { id: 'kanagawa-wave',    name: '浮世海浪', mode: 'dark',  bg: '#16161d', rail: '#1f1f2a', c: '#7fb4ca' },
    { id: 'midnight-ocean',   name: '午夜深海', mode: 'dark',  bg: '#0b1623', rail: '#102033', c: '#22d3ee' },
    { id: 'crimson-ink',      name: '绯红墨韵', mode: 'dark',  bg: '#1c1216', rail: '#271920', c: '#fb7185' },
    { id: 'copper-forge',     name: '熔铜古韵', mode: 'dark',  bg: '#1c1512', rail: '#261d18', c: '#fb923c' },
    { id: 'everforest-dark',  name: '常青苔藓', mode: 'dark',  bg: '#1b221e', rail: '#232c27', c: '#a7c080' },
    { id: 'cyber-teal',       name: '赛博青影', mode: 'dark',  bg: '#0c171b', rail: '#112127', c: '#2dd4bf' },
    { id: 'slate-sakura',     name: '暮樱青灰', mode: 'dark',  bg: '#181820', rail: '#21212c', c: '#f472b6' },
    // 浅色系 (12 套)
    { id: 'porcelain',        name: '极简瓷白', mode: 'light', bg: '#ffffff', rail: '#f2f5fa', c: '#2563eb' },
    { id: 'mica-cool',        name: '云母浅蓝', mode: 'light', bg: '#ecf4fc', rail: '#e0ecf8', c: '#0374b5' },
    { id: 'paper-warm',       name: '暖纸米白', mode: 'light', bg: '#f8f2e8', rail: '#efe6d8', c: '#b45309' },
    { id: 'silver-mono',      name: '银灰纯素', mode: 'light', bg: '#f1f3f6', rail: '#e6e9ef', c: '#1f242d' },
    { id: 'sage-light',       name: '青灰薄雾', mode: 'light', bg: '#ecf5f0', rail: '#dfede5', c: '#0f766e' },
    { id: 'catppuccin-latte', name: '拿铁柔光', mode: 'light', bg: '#eff1f5', rail: '#e6e9ef', c: '#1e66f5' },
    { id: 'solarized-cream',  name: '晨曦羊皮', mode: 'light', bg: '#fdf6e3', rail: '#f3ebd4', c: '#0e7490' },
    { id: 'rose-dawn',        name: '玫瑰晨曦', mode: 'light', bg: '#faf4f5', rail: '#f2e8ea', c: '#be123c' },
    { id: 'lavender-mist',    name: '薰衣浅雾', mode: 'light', bg: '#f4f2fc', rail: '#eae6f7', c: '#6d28d9' },
    { id: 'matcha-milk',      name: '抹茶奶绿', mode: 'light', bg: '#f2f7f0', rail: '#e6efe3', c: '#15803d' },
    { id: 'nord-snow',        name: '北欧雪岚', mode: 'light', bg: '#eef2f8', rail: '#e2e8f2', c: '#2b5b9e' },
    { id: 'sandstone-light',  name: '砂岩暖灰', mode: 'light', bg: '#f4f0ea', rail: '#eae4db', c: '#c2410c' },
  ];

  const ui = {
    snap: null,
    selectedId: '',
    activePanel: 'tasks',
    canvasMode: 'focus',
    rawView: false,
    streamViewByTask: {}, // taskId -> 'term' | 'steps' | 'raw'
    matrixViewByTask: {}, // taskId -> 'term' | 'chat'
    matrixKeysOpen: new Set(), // taskIds with shortcut drawer open in Matrix
    lastMatrixSig: '',
    matrixMaxTaskId: '',
    matrixDensity: (() => { try { return localStorage.getItem('starhelm_matrix_density') === 'compact' ? 'compact' : 'comfortable'; } catch (_) { return 'comfortable'; } })(),
    inspectorCollapsed: (() => { try { return localStorage.getItem('starhelm_insp_collapsed') === '1'; } catch (_) { return false; } })(),
    reviewDrawerPref: {}, // taskId -> true (forced open) | false (forced collapsed)
    extrasOpenByTask: {}, // taskId -> true (bottom requirement/media/comments drawer expanded)
    termHistAutoLoaded: new Set(), // taskIds whose Orca scrollback history was auto-backfilled once
    termExpanded: false,
    termShortcutsOpen: false,
    ptyQuickBarByTask: {},
    termHistory: [],
    termHistIdx: -1,
    slashMenuIdx: 0,
    slashMenuItems: [],
    slashActiveInput: null,
    localSkills: [], // Dynamically discovered installed local skills (/weekly-report, etc.)
    openWorklogs: new Set(), // taskId:blockIdx keys toggled open by user
    srcFilter: 'all',
    catFilter: 'all',
    timeFilter: 'all',
    prioFilter: 'all',
    reqFilter: 'all',
    quickDueOnly: false,
    quickPinnedOnly: false,
    lastQuickPillsSig: '',
    attThumbCache: {},
    sortBy: 'default',
    sortDir: 'desc',
    sortPanelOpen: false,
    filterPanelOpen: false,
    searchQuery: '',
    showHistory: false,
    dashDays: 7,
    dashStats: null,
    dashLoading: false,
    dashError: '',
    dashSeq: 0,
    dashLastFetchedAt: 0,
    lastDashSig: '',
    lastNavRailSig: '',
    appInfo: null,
    updateInfo: null,
    updateChecking: false,
    updateError: '',
    updateInstalling: false,
    updateProgress: null,
    stationUpdatesChecking: false,
    stationUpdatesAutoChecked: false,
    stationActionBusy: {},
    bootStartedAt: performance.now(),
    bootDismissed: false,
    batchChecked: [],
    pfOrder: [],
    pfBay: 'claude',
    pfStrategy: 'merge',
    pushArmedId: '',
    drafts: {}, // Preserve unsaved reply/writeback drafts across theme & live snapshot refreshes (§5.3 / I2!)
    dockPreviewOpen: false,
    attachTextTaskId: '',
    attachTextRefreshPf: false,
    settingsTab: 'dida',
    settingsDraft: null,
    editTaskId: '',
    editTaskMeta: null,
    closeTaskId: '',
    lastDarkTheme: 'carbon-slate',
    lastLightTheme: 'porcelain',
    freshIds: new Set(),
    animatedIncomingIds: new Map(), // taskId -> timestamp to dedupe fly-in across SSE + toast
    knownTaskIds: null, // Set of previously seen task IDs for detecting newly arrived inbox tasks
    lastSidebarSig: '', // Fingerprint of sidebar state+tasks to skip no-op re-renders
    lastSidebarStructSig: '', // Fingerprint excluding selectedId (enables 0-reflow surgical selection toggle)
    lastSidebarCoreSig: '', // Fingerprint excluding inbox additions (enables surgical fly-in DOM insert)
    lastSidebarInboxIds: [], // Ordered inbox task IDs from previous sidebar render
    lastPillsSig: '',
    lastFilterOptSig: '',
    lastFocusSig: '',
    deferredSidebarRender: false,
    appendModal: { targetId: '', mode: 'picker', selectedIds: [] },
    removeModal: { targetId: '', subtaskId: '' },
    recentAppendedSubIds: new Set(),
    composerStaged: {}, // taskId -> [{ name, mimeType, dataBase64, previewUrl }]
    cpModalTaskId: '',
    cpSelectedOpts: [],
    cpStaged: [],
    cpDismissed: new Set(),
    cpRiskArmed: false,
    dtReplyTaskId: '',
    dtReplyMode: 'group',
    dtReplyStyle: 'professional',
    dtReplyTargetId: '',
    dtReplyCtx: null,
    dtReplyMentions: [],
    dtReplyAtAll: false,
    dtReplyGroupMembers: [],
    dtReplyDrafts: {}, // taskId -> { originalText, polishedText, polishedEngine, activeVersion, currentText, style, customPrompt, ... }
    dtPolishInFlight: {}, // taskId -> seq
    dtDir: null,
    dtDirLoading: false,
    dtTargetFiltering: false,
    dtCtxSeq: 0,
    dtMemberSeq: 0,
    dwsStatus: null,
    taskMetaCache: {},
    taskMetaLoading: new Set(),
    editingComment: null, // { taskId, commentId, content }
    replyingComment: null, // { taskId, commentId, author, snippet }
    cmtSourceMain: false, // false = WYSIWYG preview mode (default), true = raw Markdown source mode
    cmtSourceEdit: false,
    yxStatusesCatalog: null, // Cached live Yunxiao workflow statuses for multi-select chips
    yxStatusesLoading: false,
    deletingCommentId: '',
    delCmtTimer: 0,
    mediaPreviewCache: {}, // "taskId:mediaId" -> { dataUrl, localPath, name }
    mediaPreviewOrder: [], // bounded FIFO keys (max 30)
    mediaPreviewPending: new Set(),
    lbMeta: null, // { localPath, taskId, mediaId }
    dwsInstalling: false,
    dwsLoggingIn: false,
    appearanceSig: '',
    snapSeq: 0,
    saveSeq: 0,
    lbSeq: 0,
    polishSeq: 0,
    metaSeq: {},
    sbSearchTimer: 0,
    inlinePopSeq: 0,
    cmtSortDesc: localStorage.getItem('starhelm_cmt_sort') !== 'asc',
    dispatchSubmitting: false,
    cpSubmitting: false,
    inFlightActions: new Set(),
    imeComposing: false,
    deferredRenderAll: false,
    mediaPreviewFailed: new Set(),
    mediaFullOrder: [],
    cpSelectedByTask: {},
    cpStagedByTask: {},
    termSendQueue: {},
    tuiKeySeq: {},
    inlinePatchQueue: {},
    dtGroupSeq: 0,
    dtSending: false,
    closeTaskSeq: 0,
    ctxMenuSeq: 0,
    ctxMenuTaskId: '',
    ctxMenuBatchIds: [],
    showOlderHistory: false,
    showArchived: false,
    lastCheckedInboxId: '',
    termCompactMode: localStorage.getItem('starhelm_term_compact') === '1',
    topModalZ: 94,
  };
  function closeFloatingPopovers() {
    try { closeInlinePop(); } catch {}
    try { closeTaskCtxMenu(); } catch {}
    try { closeMentionMenu(); } catch {}
    try { closeTermSlashMenu(); } catch {}
    try { hideMdHoverTip(); } catch {}
    try { hidePathActPop(); } catch {}
  }
  function openModalLayer(el) {
    if (!el) return;
    closeFloatingPopovers();
    const prevActive = document.activeElement;
    if (prevActive && prevActive !== document.body && !el.contains(prevActive)) {
      try { prevActive.blur(); } catch {}
    }
    const openOthers = [...document.querySelectorAll('.modal-layer.open')].filter(m => m !== el);
    el.classList.toggle('is-stacked-modal', openOthers.length > 0);
    const maxZ = openOthers.reduce((mx, m) => Math.max(mx, parseInt(m.style.zIndex || getComputedStyle(m).zIndex || '94', 10) || 94), 94);
    ui.topModalZ = Math.min(130, maxZ + 1);
    el.style.zIndex = String(ui.topModalZ);
    el.classList.add('open');
    document.body.classList.add('has-open-modal');
  }
  function closeModalLayer(el) {
    if (!el) return;
    if (typeof closeDateTimePicker === 'function') closeDateTimePicker();
    el.classList.remove('open', 'is-stacked-modal');
    el.style.zIndex = '';
    const remaining = [...document.querySelectorAll('.modal-layer.open')];
    document.body.classList.toggle('has-open-modal', remaining.length > 0);
    ui.topModalZ = remaining.reduce((mx, m) => Math.max(mx, parseInt(m.style.zIndex || getComputedStyle(m).zIndex || '94', 10) || 94), 94);
  }
  function getTopOpenModal() {
    const open = [...document.querySelectorAll('.modal-layer.open')];
    if (!open.length) return null;
    open.sort((a, b) => {
      const za = parseInt(a.style.zIndex || getComputedStyle(a).zIndex || '90', 10) || 90;
      const zb = parseInt(b.style.zIndex || getComputedStyle(b).zIndex || '90', 10) || 90;
      return za - zb;
    });
    return open[open.length - 1];
  }
  document.addEventListener('compositionstart', () => { ui.imeComposing = true; }, true);
  const flushDeferredRenderIfIdle = () => {
    if (!ui.deferredRenderAll || !ui.snap || ui.imeComposing || isInlineTextEditing()) return;
    ui.deferredRenderAll = false;
    requestAnimationFrame(() => {
      if (ui.imeComposing || isInlineTextEditing()) {
        ui.deferredRenderAll = true;
        return;
      }
      const fs = captureFocusState();
      saveDrafts();
      renderAll(true);
      restoreFocusState(fs);
    });
  };
  const clearImeAndFlush = e => {
    if (!ui.imeComposing) return;
    ui.imeComposing = false;
    if (e?.type === 'compositionend') {
      syncComposerInput(e.target || document.activeElement);
    }
    flushDeferredRenderIfIdle();
  };
  document.addEventListener('compositionend', clearImeAndFlush, true);
  window.addEventListener('blur', clearImeAndFlush);
  const isInlineTextEditing = () => {
    if (ui.imeComposing) {
      const ae = document.activeElement;
      if (!ae || ae === document.body) ui.imeComposing = false;
      else return true;
    }
    if (document.querySelector('.inline-title-input:not([data-saving="1"]), .inline-kv-ta:not([data-saving="1"])')) return true;
    const ae = document.activeElement;
    const aid = ae?.id || '';
    if (aid === 'termCmdInput' || aid === 'steerInput') {
      return Boolean((ae.value || '').length > 0);
    }
    return aid === 'liveModel' || aid === 'liveEffort' || aid === 'liveMode' || aid === 'liveSandbox' ||
      aid === 'rwStationSel' || aid === 'rwFeedbackInput' || aid === 'taskCommentWysiwyg' || aid === 'cmtEditWysiwyg' ||
      aid === 'taskCommentInput' || aid === 'cmtEditInput' || aid === 'cpAnswerInput' || aid === 'wbEditInput';
  };
  const formatLocalYMD = d => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
  const SRC_STATUS_ZH = {
    undone: '未完成', completed: '已完成', abandoned: '已放弃',
    inbox: '待派发', queued: '排队中', running: '执行中',
    checkpoint: '待决策', review: '待验收', done: '已完成',
    cancelled: '已中止', failed: '异常', archived: '已归档',
  };
  const formatSourceStatus = (raw, t) => {
    const s = String(raw || '').trim();
    if (s) return SRC_STATUS_ZH[s.toLowerCase()] || s;
    if (t?.source === 'local') return ST_LBL[t.st] || '待派发';
    return '未完成';
  };

  const $ = s => document.querySelector(s);
  const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;' }[c]));
  const safeImgSrc = u => {
    const s = String(u || '').trim();
    if (/^data:image\/(png|jpe?g|gif|webp|bmp);base64,[A-Za-z0-9+/=\s]+$/i.test(s)) return s;
    if (/^https?:\/\/[^\s"'<>]+$/i.test(s)) return s;
    return '';
  };
  function cacheMediaPreview(key, val) {
    if (!key || !val) return;
    // Cap multi-MB full-res lightbox previews separately (max 4) so they never bloat heap or evict thumbnails!
    const isFull = key.endsWith(':full');
    const order = isFull ? ui.mediaFullOrder : ui.mediaPreviewOrder;
    const limit = isFull ? 4 : 36;
    const idx = order.indexOf(key);
    if (idx >= 0) order.splice(idx, 1);
    order.push(key);
    while (order.length > limit) {
      const oldKey = order.shift();
      delete ui.mediaPreviewCache[oldKey];
    }
    ui.mediaPreviewCache[key] = val;
  }
  const fmt = sec => `${String(Math.floor((sec||0)/60)).padStart(2,'0')}:${String((sec||0)%60).padStart(2,'0')}`;
  const fmtBytes = b => !b ? '' : b < 1024 ? `${b} B` : b < 1048576 ? `${(b/1024).toFixed(1)} KB` : `${(b/1048576).toFixed(1)} MB`;
  const parseCode = s => esc(s).replace(/`([^`]+)`/g, '<code class="inline-code">$1</code>');

  // Lightweight, XSS-safe Markdown Renderer (headings, bold/italic/strike, nested lists, code blocks, tables, hr, links, in-place images)
  const unescHtml = s => String(s ?? '').replace(/&(amp|lt|gt|quot|#39);/g, (_, k) => ({ amp: '&', lt: '<', gt: '>', quot: '"', '#39': "'" }[k]));
  const BRAND_JS_RE = /^(?:node|next|nuxt|vue|react|nest|express|three|d3|chart|alpine|htmx|bun|deno|vite|electron|solid|angular|ember|backbone|moment|day|lodash|axios|socket|require|system|reveal|mermaid|pdf|prism|highlight)\.js$/i;
  const LOCAL_IMG_EXT_RE = /\.(?:png|jpe?g|webp|gif|bmp|svg|ico)$/i;
  const LOCAL_FILE_EXT_RE = /\.(?:png|jpe?g|webp|gif|bmp|svg|ico|pdf|docx?|xlsx?|pptx?|csv|txt|log|md|mdx|go|js|cjs|mjs|ts|tsx|jsx|py|java|kt|dart|vue|svelte|css|scss|less|html|htm|json|yaml|yml|toml|xml|sql|sh|bash|ps1|bat|cmd|iss|rs|rb|c|cc|cpp|h|hpp|cs|php|swift|gradle|properties|ini|conf|env)$/i;
  const BARE_FILE_PATH_RE = /(^|[\s(（\[「『：:,，>*])((?:file:\/\/\/[^\s<)"'\]」』*]+|(?:[A-Za-z]:[\\/]|\/(?:Users|home|opt|var|tmp|mnt|Volumes)\/)[^\s<)"'\]」』<>|*?]+|[A-Za-z0-9_.\u4e00-\u9fa5-]+[\\/][A-Za-z0-9_.\/\\\u4e00-\u9fa5-]+\.[A-Za-z0-9]{1,10}|[A-Za-z0-9_-]+\.(?:png|jpe?g|webp|gif|bmp|svg|pdf|docx?|xlsx?|pptx?|csv|md|go|js|cjs|mjs|ts|tsx|jsx|py|java|kt|dart|vue|css|html|json|yaml|yml|sql|sh|ps1|iss|rs|rb))(?:#L?\d+(?:-L?\d+)?|:\d+(?::\d+|-\d+)?)?)(?![A-Za-z0-9_])/g;

  function parseLocalFileRef(raw) {
    let decoded = String(raw || '').replace(/^file:\/\/\//i, '').trim();
    try { decoded = decodeURIComponent(decoded); } catch {}
    const mLine = decoded.match(/(#L?\d+(?:-L?\d+)?|:\d+(?::\d+|-\d+)?)$/);
    const linePart = mLine ? mLine[1].replace(/^[:#]/, '') : '';
    const filePart = mLine ? decoded.slice(0, -mLine[1].length) : decoded;
    const baseName = filePart.split(/[\\/]/).pop() || filePart;
    const isImg = LOCAL_IMG_EXT_RE.test(filePart);
    return { filePart, linePart, baseName, isImg };
  }

  function isLikelyLocalFilePath(raw) {
    const s = String(raw || '').trim();
    if (!s || s.length > 260 || /\s|[;|&$`<>]/.test(s) || /^https?:\/\//i.test(s)) return false;
    const { filePart } = parseLocalFileRef(s);
    if (!LOCAL_FILE_EXT_RE.test(filePart)) return false;
    if (!/[\\/]/.test(filePart) && BRAND_JS_RE.test(filePart)) return false;
    return /[\\/]/.test(filePart) || /^[A-Za-z0-9_-]+\.[A-Za-z0-9]{1,10}$/.test(filePart);
  }

  const PILL_FILE_ICO = '<svg class="md-pill-ico" width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9.5 2H4a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h8a1 1 0 0 0 1-1V5.5L9.5 2Z"/><path d="M9.5 2v3.5H13"/></svg>';
  const PILL_IMG_ICO = '<svg class="md-pill-ico" width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="2.5" width="12" height="11" rx="1.5"/><circle cx="6" cy="6.2" r="1.1"/><path d="m14 11-3.2-3.2L6 13.5"/></svg>';
  function buildLocalFilePillHTML(rawHref, label, taskId) {
    const { filePart, linePart, baseName, isImg } = parseLocalFileRef(rawHref);
    const shortLbl = linePart ? `${baseName}:${linePart}` : (label && label.length <= 44 && !/[\\/]/.test(label) ? label : baseName);
    const fullTip = linePart ? `${filePart}:${linePart}` : filePart;
    const tidAttr = taskId ? ` data-file-task="${esc(taskId)}"` : '';
    if (isImg) {
      return `<button type="button" class="md-file-pill is-img" data-open-local-image="${esc(filePart)}"${tidAttr} title="${esc(fullTip)}（点击预览图片）">${PILL_IMG_ICO}<span>${esc(shortLbl)}</span></button>`;
    }
    return `<button type="button" class="md-file-pill" data-open-local-file="${esc(filePart)}"${tidAttr} title="${esc(fullTip)}（点击打开本地文件）">${PILL_FILE_ICO}<span>${esc(shortLbl)}</span></button>`;
  }

  function renderMdInline(raw, taskId, opts) {
    const scopedTid = taskId || ui.selectedId || '';
    const isPlain = Boolean(opts?.plain);
    let s = esc(raw);
    const codeTokens = [];
    const codeRaw = [];
    s = s.replace(/`([^`\n]+)`/g, (_, code) => {
      const unescCode = unescHtml(code);
      codeRaw.push(unescCode);
      if (!isPlain && isLikelyLocalFilePath(unescCode)) {
        const idx = codeTokens.push(buildLocalFilePillHTML(unescCode, unescCode, scopedTid)) - 1;
        return `\u0000CODE${idx}\u0000`;
      }
      const idx = codeTokens.push(`<code class="md-code">${code}</code>`) - 1;
      return `\u0000CODE${idx}\u0000`;
    });
    const restoreCodeRaw = str => unescHtml(String(str || '').replace(/\u0000CODE(\d+)\u0000/g, (_, i) => esc(codeRaw[Number(i)] ?? '')));
    // Inline images ![alt](url or local/file path) -> strictly linear O(N) non-backtracking regex!
    const imgTokens = [];
    s = s.replace(/!\[([^\]]{0,240})\]\(([^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)/g, (full, alt, rawTarget) => {
      if (!rawTarget) return full;
      const cleanAltRaw = restoreCodeRaw(alt) || '图片';
      const cleanAlt = esc(cleanAltRaw);
      const target = restoreCodeRaw(rawTarget);
      const safeTargetAttr = esc(target);
      let html;
      if (/^(?:https?:|dingtalk-media:)\/\//i.test(target)) {
        const needsProxy = /^dingtalk-media:\/\//i.test(target) || /devops\.aliyun\.com|fileIdentifier=|dida365\.com|ticktick\.com|aliyuncs\.com/i.test(target);
        if (needsProxy) {
          const key = `${scopedTid}:${target}`;
          const cached = ui.mediaPreviewCache[key];
          const src = safeImgSrc(cached?.dataUrl || '');
          html = `<span class="md-img-wrap" data-open-inline-url="${safeTargetAttr}" data-inline-alt="${cleanAlt}" data-inline-task="${esc(scopedTid)}" title="点击放大查看（支持缩放/旋转/拖动）"><img data-inline-img="${safeTargetAttr}" src="${esc(src)}" alt="${cleanAlt}" style="${src ? '' : 'display:none'}" /><span class="md-img-loading" style="${src ? 'display:none' : ''}">${ICONS.image}<span>加载图片中...</span></span><span class="md-img-cap"><span>${cleanAlt}</span><span>点击放大</span></span></span>`;
        } else {
          const safeU = esc(safeImgSrc(target));
          html = safeU
            ? `<span class="md-img-wrap" data-lb-src="${safeU}" data-lb-title="${cleanAlt}" title="点击放大查看（支持缩放/旋转/拖动）"><img src="${safeU}" alt="${cleanAlt}" /><span class="md-img-loading" style="display:none">${ICONS.image}<span>图片加载失败</span></span><span class="md-img-cap"><span>${cleanAlt}</span><span>点击放大</span></span></span>`
            : cleanAlt;
        }
      } else {
        const { filePart, baseName } = parseLocalFileRef(target);
        const key = `local:${scopedTid}:${filePart}`;
        const cached = ui.mediaPreviewCache[key];
        const src = safeImgSrc(cached?.dataUrl || '');
        const cap = restoreCodeRaw(alt) || baseName || '本地图片';
        html = `<span class="md-img-wrap" data-open-local-image="${esc(filePart)}" data-inline-local-path="${esc(filePart)}" data-inline-alt="${esc(cap)}" data-file-task="${esc(scopedTid)}" title="点击放大查看本地图片：${esc(filePart)}"><img data-inline-local-img="${esc(filePart)}" src="${esc(src)}" alt="${esc(cap)}" style="${src ? '' : 'display:none'}" /><span class="md-img-loading" style="${src ? 'display:none' : ''}">${ICONS.image}<span>加载本地图片…</span></span><span class="md-img-cap"><span>${esc(cap)}</span><span>点击放大 / 系统打开</span></span></span>`;
      }
      const idx = imgTokens.push(html) - 1;
      return `\u0000IMG${idx}\u0000`;
    });
    // Render DingTalk inline resource tokens:
    // - Images (`[图片消息](mediaId=@...)`) -> actual inline clickable image preview (opens Lightbox)
    // - Videos / Files / Audio (`[视频消息](mediaId=@...)`, `[文件消息](fileId=...)`) -> clickable local-open button (downloads real file & opens with OS default player/app)
    if (!isPlain) {
      s = s.replace(/\[([^\]]*)\]\(\s*(mediaId|fileId)\s*=\s*([^)\s]+)\s*\)/g, (_, rawLbl, idType, rawResId) => {
        const lbl = restoreCodeRaw(rawLbl).trim();
        const resId = restoreCodeRaw(rawResId).trim();
        if (!resId) return lbl || '[附件]';
        const lowLbl = lbl.toLowerCase();
        const isImg = idType === 'mediaId' && (lbl.includes('图片') || lowLbl.includes('image') || /\.(png|jpe?g|gif|webp|bmp|svg|heic|heif|avif)$/i.test(lowLbl));
        if (isImg) {
          const targetUrl = `dingtalk-media://${resId}`;
          const key = `${scopedTid}:${targetUrl}`;
          const cached = ui.mediaPreviewCache[key];
          const src = safeImgSrc(cached?.dataUrl || '');
          const safeTargetAttr = esc(targetUrl);
          const html = `<span class="md-img-wrap" data-open-inline-url="${safeTargetAttr}" data-inline-alt="钉钉图片" data-inline-task="${esc(scopedTid)}" title="点击放大查看钉钉原图（支持缩放/旋转/拖动）"><img data-inline-img="${safeTargetAttr}" src="${esc(src)}" alt="钉钉图片" style="${src ? '' : 'display:none'}" /><span class="md-img-loading" style="${src ? 'display:none' : ''}">${ICONS.image}<span>提取钉钉图片中...</span></span><span class="md-img-cap"><span>钉钉图片</span><span>点击放大</span></span></span>`;
          const idx = imgTokens.push(html) - 1;
          return `\u0000IMG${idx}\u0000`;
        }
        const isVideo = lbl.includes('视频') || lowLbl.includes('video') || /\.(mp4|mov|mkv|avi|webm|m4v|flv|wmv)$/i.test(lowLbl);
        const isAudio = lbl.includes('语音') || lowLbl.includes('audio') || lowLbl.includes('voice') || /\.(mp3|wav|m4a|amr|ogg|aac|flac)$/i.test(lowLbl);
        const icon = isVideo ? '🎬' : isAudio ? '🎵' : '📄';
        const cleanLabel = (lbl && !/^\[(图片|视频|文件|语音)消息\]$/.test(lbl) && lbl !== '图片消息' && lbl !== '视频消息' && lbl !== '文件消息' && lbl !== '语音消息')
          ? lbl
          : (isVideo ? '钉钉视频 · 点击用本地播放器打开' : isAudio ? '钉钉语音 · 点击用本地播放器打开' : '钉钉文件 · 点击用本地工具打开');
        const mediaRef = `dingtalk-file://${idType}:${resId}`;
        const html = `<button type="button" class="md-file-pill" data-open-source-media="${esc(mediaRef)}" data-sm-task="${esc(scopedTid)}" title="提取真实文件并用本地默认应用打开">${icon} ${esc(cleanLabel)}</button>`;
        const idx = imgTokens.push(html) - 1;
        return `\u0000IMG${idx}\u0000`;
      });
      // Also render plain dws file token `[文件] filename.ext fileId: xxx` as a clickable local-open file button (fast-path + linear regex)
      if (s.includes('fileId')) {
        s = s.replace(/\[(?:文件|附件)\][ \t]+([^\r\n\s](?:[^\r\n]{0,180}?[^\r\n\s])?)[ \t]+fileId[:：=][ \t]*([A-Za-z0-9@$_=+/\-.]+)/g, (_, rawName, rawId) => {
          const fname = restoreCodeRaw(rawName).trim();
          const fid = restoreCodeRaw(rawId).trim().replace(/[.,;。，；)\]]+$/, '');
          if (!fid) return fname || '[文件]';
          const isVideo = /\.(mp4|mov|mkv|avi|webm|m4v|flv|wmv)$/i.test(fname);
          const isAudio = /\.(mp3|wav|m4a|amr|ogg|aac|flac)$/i.test(fname);
          const icon = isVideo ? '🎬' : isAudio ? '🎵' : '📄';
          const mediaRef = `dingtalk-file://fileId:${fid}`;
          const html = `<button type="button" class="md-file-pill" data-open-source-media="${esc(mediaRef)}" data-sm-task="${esc(scopedTid)}" title="提取真实文件并用本地默认应用打开">${icon} ${esc(fname)}</button>`;
          const idx = imgTokens.push(html) - 1;
          return `\u0000IMG${idx}\u0000`;
        });
      }
      // Also render plain dws media token `[图片|视频|语音] ... mediaId: xxx` (fast-path + linear regex)
      if (s.includes('mediaId')) {
        s = s.replace(/\[(图片|视频|语音)(?:消息)?\][ \t]*(?:([^\r\n\s](?:[^\r\n]{0,120}?[^\r\n\s])?)[ \t]+)?mediaId[:：=][ \t]*([A-Za-z0-9@$_=+/\-.]+)/g, (_, kindLbl, rawExtra, rawId) => {
          const mid = restoreCodeRaw(rawId).trim().replace(/[.,;。，；)\]]+$/, '');
          if (!mid) return `[${kindLbl}]`;
          if (kindLbl === '图片') {
            const targetUrl = `dingtalk-media://${mid}`;
            const key = `${scopedTid}:${targetUrl}`;
            const cached = ui.mediaPreviewCache[key];
            const src = safeImgSrc(cached?.dataUrl || '');
            const html = `<span class="md-img-wrap" data-open-inline-url="${esc(targetUrl)}" data-inline-alt="钉钉图片" data-inline-task="${esc(scopedTid)}" title="点击放大查看钉钉原图（支持缩放/旋转/拖动）"><img data-inline-img="${esc(targetUrl)}" src="${esc(src)}" alt="钉钉图片" style="${src ? '' : 'display:none'}" /><span class="md-img-loading" style="${src ? 'display:none' : ''}">${ICONS.image}<span>提取钉钉图片中...</span></span><span class="md-img-cap"><span>钉钉图片</span><span>点击放大</span></span></span>`;
            const idx = imgTokens.push(html) - 1;
            return `\u0000IMG${idx}\u0000`;
          }
          const icon = kindLbl === '视频' ? '🎬' : '🎵';
          const lbl = restoreCodeRaw(rawExtra || '').trim() || (kindLbl === '视频' ? '钉钉视频 · 点击用本地播放器打开' : '钉钉语音 · 点击用本地播放器打开');
          const mediaRef = `dingtalk-file://mediaId:${mid}`;
          const html = `<button type="button" class="md-file-pill" data-open-source-media="${esc(mediaRef)}" data-sm-task="${esc(scopedTid)}" title="提取真实文件并用本地默认应用打开">${icon} ${esc(lbl)}</button>`;
          const idx = imgTokens.push(html) - 1;
          return `\u0000IMG${idx}\u0000`;
        });
      }
    }
    // Tokenize Markdown links [label](file:///... or local path) -> sleek clickable file/image pills (strictly linear O(N) regex)
    const linkTokens = [];
    if (!isPlain) {
      s = s.replace(/\[([^\]]{1,240})\]\((file:\/\/\/[^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)/g, (_, lbl, rawHref) => {
        const idx = linkTokens.push(buildLocalFilePillHTML(restoreCodeRaw(rawHref), restoreCodeRaw(lbl), scopedTid)) - 1;
        return `\u0000LINK${idx}\u0000`;
      });
    }
    // Tokenize Markdown links [label](https://...) BEFORE bare URL linking so nested <a> tags can never happen
    s = s.replace(/\[([^\]]{1,240})\]\((https?:\/\/[^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)/g, (_, lbl, url) => {
      const cleanUrl = esc(restoreCodeRaw(url));
      const idx = linkTokens.push(`<a class="md-link" href="#" data-open-url="${cleanUrl}">${lbl}</a>`) - 1;
      return `\u0000LINK${idx}\u0000`;
    });
    // Local Markdown links [label](D:\...\foo.md or docs/guide.md)
    if (!isPlain) {
      s = s.replace(/\[([^\]]{1,240})\]\(([^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)/g, (full, lbl, href) => {
        if (!href) return full;
        const unescHref = restoreCodeRaw(href);
        if (!isLikelyLocalFilePath(unescHref)) return full;
        const idx = linkTokens.push(buildLocalFilePillHTML(unescHref, restoreCodeRaw(lbl), scopedTid)) - 1;
        return `\u0000LINK${idx}\u0000`;
      });
    }
    // Safely render inline <br> / <br/> tags BEFORE bare URL and file-path linking so URLs never swallow <br>!
    s = s.replace(/&lt;br\s*\/?&gt;/gi, '<br />');
    // Bare https:// links (not already tokenized)
    s = s.replace(/(^|[\s(>：:])((?:https?:\/\/)[^\s<)"'\u0000]+)/g, (_, pre, url) => {
      const cleanUrl = esc(restoreCodeRaw(url));
      const idx = linkTokens.push(`<a class="md-link" href="#" data-open-url="${cleanUrl}">${cleanUrl}</a>`) - 1;
      return `${pre}\u0000LINK${idx}\u0000`;
    });
    // Bare local file & image paths in prose (D:\repo\shot.png, community/tag.java:66, docs/plan.md)
    if (!isPlain) {
      s = s.replace(BARE_FILE_PATH_RE, (full, pre, candidate) => {
        if (candidate.includes('\u0000')) return full;
        const unescCand = unescHtml(candidate);
        if (!isLikelyLocalFilePath(unescCand)) return full;
        const idx = linkTokens.push(buildLocalFilePillHTML(unescCand, unescCand, scopedTid)) - 1;
        return `${pre}\u0000LINK${idx}\u0000`;
      });
    }
    // Bold, Italic, Strikethrough
    s = s.replace(/\*\*([^*\n]+?)\*\*/g, '<strong>$1</strong>');
    s = s.replace(/__([^_\n]+?)__/g, '<strong>$1</strong>');
    s = s.replace(/~~([^~\n]+?)~~/g, '<del>$1</del>');
    s = s.replace(/(^|[^*])\*([^*\n]+?)\*(?!\*)/g, '$1<em>$2</em>');
    // Highlight @mentions (skip email addresses like a@b.com by requiring boundary before @)
    s = s.replace(/(^|[\s(>：:，,。；;（])(@[\u4e00-\u9fa5A-Za-z0-9_.\-]{1,24})/g, '$1<span class="md-mention">$2</span>');
    s = s.replace(/\u0000LINK(\d+)\u0000/g, (_, i) => linkTokens[Number(i)] || '');
    s = s.replace(/\u0000IMG(\d+)\u0000/g, (_, i) => imgTokens[Number(i)] || '');
    s = s.replace(/\u0000CODE(\d+)\u0000/g, (_, i) => codeTokens[Number(i)] || '');
    return s;
  }

  function hydrateInlineImages(root = document) {
    const scope = (root && typeof root.querySelectorAll === 'function') ? root : document;
    scope.querySelectorAll('.md-img-wrap[data-open-inline-url]').forEach(wrap => {
      const img = wrap.querySelector('img[data-inline-img]');
      if (img && img.dataset.hydrated === '1' && img.getAttribute('src')) return;
      const rawUrl = wrap.dataset.openInlineUrl;
      const taskId = wrap.dataset.inlineTask || wrap.closest('.m-pane')?.dataset?.zoom || ui.selectedId;
      if (!rawUrl || !taskId) return;
      const key = `${taskId}:${rawUrl}`;
      const ph = wrap.querySelector('.md-img-loading');
      if (ui.mediaPreviewCache[key]?.dataUrl) {
        const s = safeImgSrc(ui.mediaPreviewCache[key].dataUrl);
        if (img && s) { img.src = s; img.style.display = 'block'; img.dataset.hydrated = '1'; }
        if (ph) ph.style.display = 'none';
        return;
      }
      if (ui.mediaPreviewPending.has(key)) return;
      if (ui.mediaPreviewFailed.has(key)) {
        const span = ph?.querySelector('span');
        if (span) span.textContent = '加载失败，点击重试';
        return;
      }
      ui.mediaPreviewPending.add(key);
      callBackend('previewInlineImage', { taskId, url: rawUrl, thumb: true })
        .then(res => {
          ui.mediaPreviewPending.delete(key);
          const s = safeImgSrc(res?.dataUrl || '');
          if (s) {
            ui.mediaPreviewFailed.delete(key);
            cacheMediaPreview(key, res);
            document.querySelectorAll('.md-img-wrap[data-open-inline-url]').forEach(w => {
              const wTid = w.dataset.inlineTask || w.closest('.m-pane')?.dataset?.zoom || ui.selectedId;
              if (w.dataset.openInlineUrl !== rawUrl || wTid !== taskId) return;
              const im = w.querySelector('img[data-inline-img]');
              const ld = w.querySelector('.md-img-loading');
              if (im) { im.src = s; im.style.display = 'block'; im.dataset.hydrated = '1'; }
              if (ld) ld.style.display = 'none';
            });
          } else {
            ui.mediaPreviewFailed.add(key);
            const span = ph?.querySelector('span');
            if (span) span.textContent = '加载失败，点击重试';
          }
        })
        .catch(() => {
          ui.mediaPreviewPending.delete(key);
          ui.mediaPreviewFailed.add(key);
          const span = ph?.querySelector('span');
          if (span) span.textContent = '加载失败，点击重试';
        });
    });
    // Also hydrate inline local images ![alt](D:\...\img.png or docs/shot.png) using fast cached thumbnails!
    scope.querySelectorAll('.md-img-wrap[data-inline-local-path]').forEach(wrap => {
      const img = wrap.querySelector('img[data-inline-local-img]');
      if (img && img.dataset.hydrated === '1' && img.getAttribute('src')) return;
      const localPath = wrap.dataset.inlineLocalPath;
      const taskId = wrap.dataset.fileTask || wrap.closest('.m-pane')?.dataset?.zoom || ui.selectedId;
      if (!localPath) return;
      const key = `local:${taskId}:${localPath}`;
      const ph = wrap.querySelector('.md-img-loading');
      if (ui.mediaPreviewCache[key]?.dataUrl) {
        const s = safeImgSrc(ui.mediaPreviewCache[key].dataUrl);
        if (img && s) { img.src = s; img.style.display = 'block'; img.dataset.hydrated = '1'; }
        if (ph) ph.style.display = 'none';
        return;
      }
      if (ui.mediaPreviewPending.has(key) || ui.mediaPreviewFailed.has(key)) return;
      ui.mediaPreviewPending.add(key);
      callBackend('previewLocalImage', { path: localPath, taskId, thumb: true })
        .then(res => {
          ui.mediaPreviewPending.delete(key);
          const s = safeImgSrc(res?.dataUrl || '');
          if (s) {
            ui.mediaPreviewFailed.delete(key);
            cacheMediaPreview(key, res);
            document.querySelectorAll('.md-img-wrap[data-inline-local-path]').forEach(w => {
              const wTid = w.dataset.fileTask || w.closest('.m-pane')?.dataset?.zoom || ui.selectedId;
              if (w.dataset.inlineLocalPath !== localPath || wTid !== taskId) return;
              const im = w.querySelector('img[data-inline-local-img]');
              const ld = w.querySelector('.md-img-loading');
              if (im) { im.src = s; im.style.display = 'block'; im.dataset.hydrated = '1'; }
              if (ld) ld.style.display = 'none';
            });
          } else {
            ui.mediaPreviewFailed.add(key);
            const span = ph?.querySelector('span');
            if (span) span.textContent = '图片未找到，点击尝试打开';
          }
        })
        .catch(() => {
          ui.mediaPreviewPending.delete(key);
          ui.mediaPreviewFailed.add(key);
          const span = ph?.querySelector('span');
          if (span) span.textContent = '图片未找到，点击尝试打开';
        });
    });
  }

  function stripMdPlain(rawText) {
    let str = String(rawText ?? '')
      .replace(/\r\n/g, '\n')
      .replace(/```[\s\S]*?```/g, ' [代码] ')
      .replace(/<br\s*\/?>/gi, ' ')
      .replace(/\[([^\]]{0,240})\]\(\s*(?:mediaId|fileId)\s*=\s*[^)\s]+\s*\)/g, (_, l) => l ? `[${l.replace(/消息$/, '')}]` : '[附件]');
    if (str.includes('fileId')) {
      str = str.replace(/\[(?:文件|附件)\][ \t]+([^\r\n\s](?:[^\r\n]{0,180}?[^\r\n\s])?)[ \t]+fileId[:：=][ \t]*\S+/g, '[文件: $1]');
    }
    if (str.includes('mediaId')) {
      str = str.replace(/\[(图片|视频|语音)(?:消息)?\][ \t]*(?:[^\r\n\s](?:[^\r\n]{0,120}?[^\r\n\s])?[ \t]+)?mediaId[:：=][ \t]*\S+/g, '[$1]');
    }
    return str
      .replace(/\[([^\]]{1,240})\]\((?:https?:\/\/|file:\/\/\/)[^)\s]+\)/g, '$1')
      .replace(/(^|\n)[ \t]*[-─━═]{3,}[ \t]*(?=\n|$)/g, ' ')
      .replace(/(^|\n)[ \t]*\|?(?:[ \t]*:?-{2,}:?[ \t]*\|)+(?:[ \t]*:?-{2,}:?[ \t]*)?\|?[ \t]*(?=\n|$)/g, ' ')
      .replace(/(^|\n)\s*#{1,6}\s+/g, '$1')
      .replace(/\s+#{1,6}\s+/g, ' ')
      .replace(/(^|\n)\s*[-*•>]\s+/g, '$1')
      .replace(/\*\*([^*]+)\*\*/g, '$1')
      .replace(/`([^`]+)`/g, '$1')
      .replace(/\s*\|\s*/g, ' · ')
      .replace(/\s+/g, ' ')
      .trim();
  }

  function isMdTableSepLine(line) {
    const tr = String(line || '').trim();
    return Boolean(tr && tr.includes('|') && tr.includes('-') && /^[\s|:-]+$/.test(tr));
  }

  // Gently recover block structure for legacy single-line flattened summaries saved before multiline preservation
  function normalizeFlattenedMarkdown(src) {
    if (!src || src.includes('\n')) return src;
    if (!/(?:^|\s)(?:#{1,6}\s|---\s)/.test(src)) return src;
    return src
      .replace(/\s+---\s+/g, '\n\n---\n\n')
      .replace(/\s+(#{1,6}\s+)/g, '\n\n$1')
      .replace(/^(#{1,6}\s+[^\s]{1,24})\s{2,}(.+)$/, '$1\n\n$2')
      .replace(/\s+-\s+(?=[`*A-Za-z\u4e00-\u9fa5])/g, '\n- ');
  }

  function renderMarkdown(rawText, taskId, opts) {
    const src = normalizeFlattenedMarkdown(String(rawText ?? '').replace(/\r\n/g, '\n'));
    if (!src.trim()) return '';
    const isPlain = Boolean(opts?.plain);
    const inline = s => renderMdInline(s, taskId, opts);
    const lines = src.split('\n');
    const out = [];
    let i = 0;
    while (i < lines.length) {
      const ln = lines[i];
      const trim = ln.trim();
      if (!trim) { i++; continue; }

      // Fenced code block ``` (plain <pre> in WYSIWYG editors; T3 header + copy button in read views)
      if (trim.startsWith('```')) {
        const lang = trim.slice(3).trim().replace(/[^a-zA-Z0-9_+#.-]/g, '');
        const buf = [];
        i++;
        while (i < lines.length && !lines[i].trim().startsWith('```')) {
          buf.push(lines[i]);
          i++;
        }
        if (i < lines.length) i++;
        const codeTxt = buf.join('\n');
        if (isPlain) {
          out.push(`<pre class="md-pre"${lang ? ` data-lang="${esc(lang)}"` : ''}><code>${esc(codeTxt)}</code></pre>`);
        } else {
          out.push(`<div class="t3-code-wrap"><div class="t3-code-hd"><span>${esc(lang || 'text')}</span><button type="button" class="t3-code-copy" data-copy-code="1">复制代码</button></div><pre class="md-pre"${lang ? ` data-lang="${esc(lang)}"` : ''}><code>${esc(codeTxt)}</code></pre></div>`);
        }
        continue;
      }

      // Horizontal rule --- or ***
      if (/^([-*_])\1{2,}$/.test(trim)) {
        out.push('<hr />');
        i++;
        continue;
      }

      // Headings # .. ######
      const hm = trim.match(/^(#{1,6})\s+(.+)$/);
      if (hm) {
        const lvl = hm[1].length;
        out.push(`<h${lvl}>${inline(hm[2].trim())}</h${lvl}>`);
        i++;
        continue;
      }

      // Blockquote >
      if (trim.startsWith('>')) {
        const bq = [];
        while (i < lines.length && lines[i].trim().startsWith('>')) {
          bq.push(lines[i].trim().replace(/^>\s?/, ''));
          i++;
        }
        out.push(`<blockquote>${bq.map(inline).join('<br />')}</blockquote>`);
        continue;
      }

      // Markdown table
      if (trim.includes('|') && i + 1 < lines.length && isMdTableSepLine(lines[i + 1])) {
        const splitRow = r => r.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map(c => c.trim());
        const headers = splitRow(ln);
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].trim().includes('|') && lines[i].trim() !== '') {
          rows.push(splitRow(lines[i]));
          i++;
        }
        out.push(`<div class="md-table-wrap"><table class="md-table"><thead><tr>${headers.map(h => `<th>${inline(h)}</th>`).join('')}</tr></thead><tbody>${rows.map(r => `<tr>${headers.map((_, ci) => `<td>${inline(r[ci] || '')}</td>`).join('')}</tr>`).join('')}</tbody></table></div>`);
        continue;
      }

      // Ordered or unordered list (supports -, *, +, • and indented sub-bullets inside both OL & UL!)
      const isOL = s => /^\s*\d+\.\s+/.test(s);
      const isUL = s => /^\s*[-*+•]\s+/.test(s);
      const indentOf = s => (s.match(/^(\s*)/)?.[1] || '').replace(/\t/g, '  ').length;
      if (isOL(ln) || isUL(ln)) {
        const rootTag = isOL(ln) ? 'ol' : 'ul';
        const baseIndent = indentOf(ln);
        const items = [];
        while (i < lines.length) {
          const cur = lines[i];
          if (!cur.trim()) break;
          const ind = indentOf(cur);
          if (rootTag === 'ol' && isOL(cur) && ind <= baseIndent + 1) {
            items.push({ text: cur.replace(/^\s*\d+\.\s+/, ''), sub: [] });
            i++;
          } else if (rootTag === 'ol' && isUL(cur) && items.length) {
            items[items.length - 1].sub.push(cur.replace(/^\s*[-*+•]\s+/, ''));
            i++;
          } else if (rootTag === 'ul' && isUL(cur) && ind > baseIndent + 1 && items.length) {
            items[items.length - 1].sub.push(cur.replace(/^\s*[-*+•]\s+/, ''));
            i++;
          } else if (rootTag === 'ul' && isUL(cur)) {
            items.push({ text: cur.replace(/^\s*[-*+•]\s+/, ''), sub: [] });
            i++;
          } else {
            break;
          }
        }
        const renderListItem = txt => {
          const mChk = txt.match(/^\[([ xX])\]\s+([\s\S]+)$/);
          if (mChk) {
            const done = mChk[1].toLowerCase() === 'x';
            return `<span class="md-chk${done ? ' is-done' : ''}">${done ? '☑' : '☐'}</span>${inline(mChk[2])}`;
          }
          return inline(txt);
        };
        const htmlItems = items.map(it => {
          const subHtml = it.sub.length ? `<ul>${it.sub.map(sub => `<li>${renderListItem(sub)}</li>`).join('')}</ul>` : '';
          return `<li>${renderListItem(it.text)}${subHtml}</li>`;
        }).join('');
        out.push(`<${rootTag}>${htmlItems}</${rootTag}>`);
        continue;
      }

      // Paragraph (accumulate consecutive plain lines)
      const para = [];
      while (i < lines.length) {
        const cur = lines[i];
        const ct = cur.trim();
        if (!ct || ct.startsWith('```') || /^([-*_])\1{2,}$/.test(ct) || /^(#{1,6})\s+/.test(ct) || ct.startsWith('>') || isOL(cur) || isUL(cur) || (ct.includes('|') && i + 1 < lines.length && isMdTableSepLine(lines[i + 1]))) break;
        para.push(inline(ct));
        i++;
      }
      if (para.length) out.push(`<p>${para.join('<br />')}</p>`);
    }
    return `<div class="md-body">${out.join('')}</div>`;
  }

  async function callBackend(action, payload) {
    if (typeof window.starhelmCall !== 'function') {
      throw new Error('后端桥接未就绪（请在 StarHelm 桌面端中运行）');
    }
    return await window.starhelmCall(action, payload ?? null);
  }

  function humanizeErrorText(raw) {
    const text = String(raw || '').trim();
    if (!text) return '';
    const hasTechNoise = /mcp tool |The MCP server |API error \(\d+\)|errorCode:|Suggestion:|context deadline exceeded|dial tcp |connection refused|no such host|rpc error:|status code \d{3}/i.test(text);
    if (!hasTechNoise) return text;
    const cleanOne = part => {
      let s = String(part || '').trim();
      if (!s) return '';
      // Preserve optional leading task title prefix like "操作失败：【11.30新增】xxx: ..."
      let prefix = '';
      const techIdx = s.search(/(?:关闭前)?(?:发表云效评论失败|云效工作项流转[^:：]*失败|mcp tool |The MCP server |Yunxiao API error|API error \(\d+\)|context deadline exceeded|dial tcp )/i);
      if (techIdx > 0) {
        prefix = s.slice(0, techIdx).replace(/[:：\s]+$/, '').trim();
      }
      const low = s.toLowerCase();
      let reason = '';
      if (/已进回收站|回收站/.test(s)) reason = '该工作项在原平台已进回收站，无法继续更新';
      else if (/已删除|工作项不存在|work ?item not found|not_found/i.test(s)) reason = '原平台中未找到该条目（可能已被删除）';
      else if (/context deadline exceeded|timed? out/i.test(low)) reason = '请求超时，请稍后重试';
      else if (/connection refused|no such host|dial tcp|network|eof/i.test(low)) reason = '网络连接异常，请检查网络后重试';
      else if (/401|unauthorized|invalid token|token expired/i.test(low)) reason = '登录凭证已失效，请在设置中重新配置授权';
      else if (/403|forbidden|无权限/i.test(s)) reason = '当前账号无权操作该条目';
      else if (/429|rate limit|too many requests/i.test(low)) reason = '请求过于频繁，请稍后再试';
      else {
        const apiMatch = s.match(/API error \(\d+\):\s*([^\n]+)/i);
        if (apiMatch && apiMatch[1]) {
          reason = apiMatch[1]
            .replace(/\s*(?:errorCode|Suggestion):.*$/i, '')
            .replace(/^操作失败[，,：:\s]*/, '')
            .replace(/[。！!]+$/, '')
            .trim();
        }
        if (!reason || /mcp tool|couldn't run|errorCode|Suggestion/i.test(reason)) {
          reason = '远端同步失败，请稍后重试';
        }
      }
      return prefix ? `${prefix}：${reason}` : reason;
    };
    const parts = text.split(/[；;](?=\s*[^:\n]{1,60}[:：])/).map(cleanOne).filter(Boolean);
    return [...new Set(parts)].join('；') || '操作暂时失败，请稍后重试';
  }

  function toast(msg, kindOrOpts) {
    document.querySelectorAll('.toast').forEach(x => x.remove());
    const opts = (kindOrOpts && typeof kindOrOpts === 'object') ? kindOrOpts : { kind: kindOrOpts || '' };
    const el = document.createElement('div');
    const hasUndo = typeof opts.onUndo === 'function';
    el.className = 'toast' + (opts.kind === 'warn' ? ' is-warn' : '') + (hasUndo ? ' has-undo' : '');
    const msgSpan = document.createElement('span');
    msgSpan.className = 'toast-msg';
    msgSpan.textContent = humanizeErrorText(msg);
    el.appendChild(msgSpan);
    let closed = false;
    let timer = 0;
    const dismiss = () => {
      if (closed) return;
      closed = true;
      clearTimeout(timer);
      el.style.opacity = '0';
      el.style.transition = 'opacity .18s';
      setTimeout(() => el.remove(), 180);
    };
    if (hasUndo) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'toast-undo-btn';
      btn.textContent = opts.undoLabel || '撤销';
      btn.onclick = async ev => {
        ev.stopPropagation();
        if (btn.disabled) return;
        btn.disabled = true;
        btn.textContent = '撤销中...';
        clearTimeout(timer);
        try {
          await opts.onUndo();
        } catch (err) {
          toast('撤销失败：' + (err?.message || err), 'warn');
          return;
        }
        dismiss();
      };
      el.appendChild(btn);
    }
    document.body.appendChild(el);
    const dur = Number(opts.durationMs) > 0 ? Number(opts.durationMs) : (hasUndo ? 5500 : (opts.kind === 'warn' ? 3200 : 2400));
    timer = setTimeout(dismiss, dur);
  }

  async function runGuardedAction(key, btn, fn, loadingLabel) {
    if (ui.inFlightActions.has(key)) return;
    ui.inFlightActions.add(key);
    const prevDisabled = btn ? btn.disabled : false;
    const prevHTML = (btn && loadingLabel) ? btn.innerHTML : null;
    if (btn) {
      btn.disabled = true;
      if (loadingLabel) {
        btn.classList.add('is-loading');
        btn.innerHTML = `<span class="btn-spin" aria-hidden="true"></span><span>${esc(loadingLabel)}</span>`;
      }
    }
    try {
      return await fn();
    } finally {
      ui.inFlightActions.delete(key);
      if (btn && btn.isConnected) {
        btn.disabled = prevDisabled;
        if (prevHTML !== null) {
          btn.classList.remove('is-loading');
          btn.innerHTML = prevHTML;
        }
      }
    }
  }

  function resolveTheme(cfg) {
    const sysLight = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches;
    let th = THEMES.find(t => t.id === cfg?.themeId) || THEMES[0];
    const mode = cfg?.colorMode || 'dark';
    const wantMode = mode === 'system' ? (sysLight ? 'light' : 'dark') : mode;
    if (th.mode !== wantMode) {
      const remembered = wantMode === 'light' ? ui.lastLightTheme : ui.lastDarkTheme;
      th = THEMES.find(t => t.id === remembered && t.mode === wantMode)
        || THEMES.find(t => t.mode === wantMode)
        || th;
    }
    return th;
  }

  function parseHexRgb(hex) {
    const h = String(hex || '').trim();
    if (!/^#[0-9a-fA-F]{6}$/.test(h)) return [68, 102, 238];
    return [parseInt(h.slice(1, 3), 16), parseInt(h.slice(3, 5), 16), parseInt(h.slice(5, 7), 16)];
  }
  function relLumRgb(r, g, b) {
    const lin = c => {
      const s = c / 255;
      return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
    };
    return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
  }
  function contrastRatioRgb(rgbA, rgbB) {
    const l1 = relLumRgb(rgbA[0], rgbA[1], rgbA[2]);
    const l2 = relLumRgb(rgbB[0], rgbB[1], rgbB[2]);
    const hi = Math.max(l1, l2), lo = Math.min(l1, l2);
    return (hi + 0.05) / (lo + 0.05);
  }
  function ensureAccentTextContrast(hex, bgRgbStr, isLight, minRatio = 5.2) {
    const fg = parseHexRgb(hex);
    const bgParts = String(bgRgbStr || (isLight ? '248,250,253' : '30,34,44')).split(',').map(n => Number(n.trim()) || 0);
    const bg = bgParts.length >= 3 ? bgParts : (isLight ? [248, 250, 253] : [30, 34, 44]);
    if (contrastRatioRgb(fg, bg) >= minRatio) {
      return { hex, rgb: `${fg[0]},${fg[1]},${fg[2]}` };
    }
    const target = isLight ? [15, 23, 42] : [255, 255, 255];
    for (let step = 1; step <= 24; step++) {
      const t = step / 24;
      const cur = [
        Math.round(fg[0] + (target[0] - fg[0]) * t),
        Math.round(fg[1] + (target[1] - fg[1]) * t),
        Math.round(fg[2] + (target[2] - fg[2]) * t),
      ];
      if (contrastRatioRgb(cur, bg) >= minRatio || step === 24) {
        const outHex = '#' + cur.map(v => v.toString(16).padStart(2, '0')).join('');
        return { hex: outHex, rgb: `${cur[0]},${cur[1]},${cur[2]}` };
      }
    }
    return { hex, rgb: `${fg[0]},${fg[1]},${fg[2]}` };
  }
  function contrastFg(hex) {
    const rgb = parseHexRgb(hex);
    return contrastRatioRgb(rgb, [0, 0, 0]) > contrastRatioRgb(rgb, [255, 255, 255]) ? '#000000' : '#ffffff';
  }

  const THEME_TOKENS = {
    'carbon-slate':     { bgRgb:'18,20,26',    railRgb:'24,27,35',    panelRgb:'21,24,31',    elevRgb:'30,34,44',    accent:'#4466ee', accentText:'#7c9cff', accentRgb:'68,102,238',  accentFg:'#ffffff', glow:'0.11', t1:'#edf0f7', t2:'#aab3c5', t3:'#8791a8', line:'rgba(205,218,248,0.11)', lineHi:'rgba(205,218,248,0.20)', hover:'rgba(255,255,255,0.055)', sel:'rgba(68,102,238,0.16)' },
    'graphite-ice':     { bgRgb:'13,22,34',    railRgb:'18,30,46',    panelRgb:'16,26,40',    elevRgb:'23,37,56',    accent:'#38bdf8', accentRgb:'56,189,248',  accentFg:'#071724', glow:'0.13', t1:'#e9f4ff', t2:'#9dbdd9', t3:'#7ca0c4', line:'rgba(148,210,255,0.12)', lineHi:'rgba(148,210,255,0.22)', hover:'rgba(148,210,255,0.06)', sel:'rgba(56,189,248,0.17)' },
    'obsidian-mono':    { bgRgb:'10,10,12',    railRgb:'16,16,19',    panelRgb:'13,13,16',    elevRgb:'23,23,27',    accent:'#e2e5ec', accentRgb:'226,229,236', accentFg:'#0d0e11', glow:'0.06', t1:'#f2f3f5', t2:'#a6aab3', t3:'#858a96', line:'rgba(255,255,255,0.10)', lineHi:'rgba(255,255,255,0.19)', hover:'rgba(255,255,255,0.055)', sel:'rgba(255,255,255,0.12)' },
    'charcoal-amber':   { bgRgb:'26,20,16',    railRgb:'35,27,21',    panelRgb:'31,24,19',    elevRgb:'43,34,27',    accent:'#f0a33a', accentRgb:'240,163,58',  accentFg:'#1a1207', glow:'0.13', t1:'#f5efe6', t2:'#cab8a3', t3:'#a6927a', line:'rgba(255,214,158,0.12)', lineHi:'rgba(255,214,158,0.22)', hover:'rgba(255,214,158,0.06)', sel:'rgba(240,163,58,0.17)' },
    'nord-steel':       { bgRgb:'30,37,51',    railRgb:'37,46,64',    panelRgb:'34,42,58',    elevRgb:'44,54,74',    accent:'#7cc4fa', accentRgb:'124,196,250', accentFg:'#0d1624', glow:'0.13', t1:'#eaf1fa', t2:'#b0c2dc', t3:'#93a9ca', line:'rgba(176,206,245,0.13)', lineHi:'rgba(176,206,245,0.24)', hover:'rgba(176,206,245,0.06)', sel:'rgba(124,196,250,0.18)' },
    'pine-dark':        { bgRgb:'13,28,23',    railRgb:'18,38,31',    panelRgb:'16,33,27',    elevRgb:'23,47,39',    accent:'#34d399', accentRgb:'52,211,153',  accentFg:'#061a12', glow:'0.13', t1:'#e8f6f0', t2:'#9ec4b1', t3:'#7aa690', line:'rgba(134,239,192,0.12)', lineHi:'rgba(134,239,192,0.22)', hover:'rgba(134,239,192,0.06)', sel:'rgba(52,211,153,0.17)' },
    'plum-carbon':      { bgRgb:'26,20,38',    railRgb:'35,27,51',    panelRgb:'31,24,45',    elevRgb:'43,34,63',    accent:'#a78bfa', accentRgb:'167,139,250', accentFg:'#150c26', glow:'0.14', t1:'#f1edfb', t2:'#bfb2de', t3:'#9e8ec7', line:'rgba(196,175,255,0.13)', lineHi:'rgba(196,175,255,0.24)', hover:'rgba(196,175,255,0.06)', sel:'rgba(167,139,250,0.18)' },
    'tokyo-night':      { bgRgb:'20,23,36',    railRgb:'26,30,48',    panelRgb:'23,27,42',    elevRgb:'32,37,58',    accent:'#7aa2f7', accentRgb:'122,162,247', accentFg:'#0b1224', glow:'0.14', t1:'#e4ebff', t2:'#a3b3d9', t3:'#8394be', line:'rgba(154,182,255,0.12)', lineHi:'rgba(154,182,255,0.23)', hover:'rgba(154,182,255,0.06)', sel:'rgba(122,162,247,0.18)' },
    'catppuccin-mocha': { bgRgb:'24,24,37',    railRgb:'30,30,46',    panelRgb:'27,27,41',    elevRgb:'39,39,58',    accent:'#b4befe', accentRgb:'180,190,254', accentFg:'#11111b', glow:'0.12', t1:'#cdd6f4', t2:'#a6adc8', t3:'#8c93b0', line:'rgba(180,190,254,0.12)', lineHi:'rgba(180,190,254,0.22)', hover:'rgba(180,190,254,0.06)', sel:'rgba(180,190,254,0.17)' },
    'dracula-velvet':   { bgRgb:'27,28,40',    railRgb:'35,37,54',    panelRgb:'31,33,47',    elevRgb:'43,45,66',    accent:'#bd93f9', accentRgb:'189,147,249', accentFg:'#140f24', glow:'0.14', t1:'#f4f5fc', t2:'#b5b8d4', t3:'#9196ba', line:'rgba(189,147,249,0.13)', lineHi:'rgba(189,147,249,0.24)', hover:'rgba(189,147,249,0.06)', sel:'rgba(189,147,249,0.18)' },
    'gruvbox-warm':     { bgRgb:'29,26,23',    railRgb:'38,34,30',    panelRgb:'34,30,27',    elevRgb:'48,43,38',    accent:'#fabd2f', accentRgb:'250,189,47',  accentFg:'#1c1506', glow:'0.12', t1:'#f3e8d2', t2:'#cbbca4', t3:'#a6967f', line:'rgba(250,210,140,0.12)', lineHi:'rgba(250,210,140,0.22)', hover:'rgba(250,210,140,0.06)', sel:'rgba(250,189,47,0.17)' },
    'rose-pine':        { bgRgb:'25,23,36',    railRgb:'33,30,48',    panelRgb:'29,26,42',    elevRgb:'41,37,58',    accent:'#ebbcba', accentRgb:'235,188,186', accentFg:'#191216', glow:'0.12', t1:'#e8e5f7', t2:'#b2acc9', t3:'#908aa8', line:'rgba(235,188,186,0.12)', lineHi:'rgba(235,188,186,0.22)', hover:'rgba(235,188,186,0.06)', sel:'rgba(235,188,186,0.16)' },
    'monokai-pro':      { bgRgb:'28,27,31',    railRgb:'37,35,42',    panelRgb:'33,31,37',    elevRgb:'46,44,52',    accent:'#a9dc76', accentRgb:'169,220,118', accentFg:'#111a08', glow:'0.11', t1:'#f5f4f8', t2:'#bab7c4', t3:'#9591a3', line:'rgba(255,255,255,0.11)', lineHi:'rgba(255,255,255,0.21)', hover:'rgba(255,255,255,0.055)', sel:'rgba(169,220,118,0.16)' },
    'kanagawa-wave':    { bgRgb:'22,22,29',    railRgb:'31,31,42',    panelRgb:'27,27,36',    elevRgb:'39,39,53',    accent:'#7fb4ca', accentRgb:'127,180,202', accentFg:'#0a151c', glow:'0.13', t1:'#e6e3d3', t2:'#b4b2a5', t3:'#908e84', line:'rgba(163,203,222,0.12)', lineHi:'rgba(163,203,222,0.22)', hover:'rgba(163,203,222,0.06)', sel:'rgba(127,180,202,0.17)' },
    'midnight-ocean':   { bgRgb:'11,22,35',    railRgb:'16,32,51',    panelRgb:'14,27,43',    elevRgb:'21,40,62',    accent:'#22d3ee', accentRgb:'34,211,238',  accentFg:'#041a1f', glow:'0.14', t1:'#e6f7fc', t2:'#95c4d6', t3:'#74a5b8', line:'rgba(103,232,249,0.12)', lineHi:'rgba(103,232,249,0.23)', hover:'rgba(103,232,249,0.06)', sel:'rgba(34,211,238,0.17)' },
    'crimson-ink':      { bgRgb:'28,18,22',    railRgb:'39,25,32',    panelRgb:'34,22,27',    elevRgb:'49,31,39',    accent:'#fb7185', accentRgb:'251,113,133', accentFg:'#22060c', glow:'0.13', t1:'#f8ecf0', t2:'#cab0b9', t3:'#a68a94', line:'rgba(251,164,178,0.12)', lineHi:'rgba(251,164,178,0.23)', hover:'rgba(251,164,178,0.06)', sel:'rgba(251,113,133,0.17)' },
    'copper-forge':     { bgRgb:'28,21,18',    railRgb:'38,29,24',    panelRgb:'33,25,21',    elevRgb:'48,36,30',    accent:'#fb923c', accentRgb:'251,146,60',  accentFg:'#210e03', glow:'0.13', t1:'#f7efe9', t2:'#ccb8ab', t3:'#a89184', line:'rgba(253,186,116,0.12)', lineHi:'rgba(253,186,116,0.22)', hover:'rgba(253,186,116,0.06)', sel:'rgba(251,146,60,0.17)' },
    'everforest-dark':  { bgRgb:'27,34,30',    railRgb:'35,44,39',    panelRgb:'31,39,34',    elevRgb:'43,54,48',    accent:'#a7c080', accentRgb:'167,192,128', accentFg:'#11180b', glow:'0.12', t1:'#ebe6d6', t2:'#b6b9a8', t3:'#929886', line:'rgba(186,214,158,0.12)', lineHi:'rgba(186,214,158,0.22)', hover:'rgba(186,214,158,0.06)', sel:'rgba(167,192,128,0.17)' },
    'cyber-teal':       { bgRgb:'12,23,27',    railRgb:'17,33,39',    panelRgb:'15,28,33',    elevRgb:'22,41,49',    accent:'#2dd4bf', accentRgb:'45,212,191',  accentFg:'#041b17', glow:'0.14', t1:'#e6faf7', t2:'#95c7c0', t3:'#73a69f', line:'rgba(94,234,212,0.12)',  lineHi:'rgba(94,234,212,0.23)',  hover:'rgba(94,234,212,0.06)',  sel:'rgba(45,212,191,0.17)' },
    'slate-sakura':     { bgRgb:'24,24,32',    railRgb:'33,33,44',    panelRgb:'29,29,38',    elevRgb:'42,42,56',    accent:'#f472b6', accentRgb:'244,114,182', accentFg:'#210815', glow:'0.13', t1:'#f5eef5', t2:'#bfb2c6', t3:'#9c8da5', line:'rgba(249,168,212,0.12)', lineHi:'rgba(249,168,212,0.23)', hover:'rgba(249,168,212,0.06)', sel:'rgba(244,114,182,0.17)' },
    'porcelain':        { bgRgb:'255,255,255', railRgb:'242,245,250', panelRgb:'248,250,253', elevRgb:'255,255,255', accent:'#2563eb', accentRgb:'37,99,235',   accentFg:'#ffffff', glow:'0.08', t1:'#141821', t2:'#434c5e', t3:'#59657a', line:'rgba(15,23,42,0.12)',    lineHi:'rgba(15,23,42,0.22)',    hover:'rgba(15,23,42,0.05)',    sel:'rgba(37,99,235,0.11)' },
    'mica-cool':        { bgRgb:'236,244,252', railRgb:'224,236,248', panelRgb:'231,240,250', elevRgb:'247,251,255', accent:'#0374b5', accentRgb:'3,116,181',   accentFg:'#ffffff', glow:'0.11', t1:'#102033', t2:'#39536e', t3:'#526e8a', line:'rgba(14,74,126,0.13)',   lineHi:'rgba(14,74,126,0.23)',   hover:'rgba(14,74,126,0.055)',  sel:'rgba(3,116,181,0.13)' },
    'paper-warm':       { bgRgb:'248,242,232', railRgb:'239,230,216', panelRgb:'244,237,225', elevRgb:'253,249,242', accent:'#b45309', accentRgb:'180,83,9',    accentFg:'#ffffff', glow:'0.11', t1:'#291e14', t2:'#5b4836', t3:'#66513e', line:'rgba(120,74,30,0.14)',   lineHi:'rgba(120,74,30,0.24)',   hover:'rgba(120,74,30,0.055)',  sel:'rgba(180,83,9,0.13)' },
    'silver-mono':      { bgRgb:'241,243,246', railRgb:'230,233,239', panelRgb:'236,238,243', elevRgb:'250,251,253', accent:'#1f242d', accentRgb:'31,36,45',    accentFg:'#ffffff', glow:'0.05', t1:'#16191f', t2:'#454c59', t3:'#5c6473', line:'rgba(24,28,36,0.12)',    lineHi:'rgba(24,28,36,0.22)',    hover:'rgba(24,28,36,0.05)',    sel:'rgba(31,36,45,0.10)' },
    'sage-light':       { bgRgb:'236,245,240', railRgb:'223,237,229', panelRgb:'230,241,235', elevRgb:'247,252,249', accent:'#0f766e', accentRgb:'15,118,110',  accentFg:'#ffffff', glow:'0.11', t1:'#102620', t2:'#36594e', t3:'#4d7267', line:'rgba(15,94,76,0.13)',    lineHi:'rgba(15,94,76,0.23)',    hover:'rgba(15,94,76,0.055)',   sel:'rgba(15,118,110,0.13)' },
    'catppuccin-latte': { bgRgb:'239,241,245', railRgb:'230,233,239', panelRgb:'235,238,243', elevRgb:'250,251,253', accent:'#1e66f5', accentRgb:'30,102,245',  accentFg:'#ffffff', glow:'0.09', t1:'#26293d', t2:'#4c4f69', t3:'#5c5f77', line:'rgba(76,79,105,0.13)',   lineHi:'rgba(76,79,105,0.23)',   hover:'rgba(76,79,105,0.055)',  sel:'rgba(30,102,245,0.12)' },
    'solarized-cream':  { bgRgb:'253,246,227', railRgb:'243,235,212', panelRgb:'248,241,220', elevRgb:'255,250,237', accent:'#0e7490', accentRgb:'14,116,144',  accentFg:'#ffffff', glow:'0.10', t1:'#1f2d30', t2:'#495c60', t3:'#5a6d72', line:'rgba(88,110,117,0.15)',  lineHi:'rgba(88,110,117,0.25)',  hover:'rgba(88,110,117,0.06)',  sel:'rgba(14,116,144,0.12)' },
    'rose-dawn':        { bgRgb:'250,244,245', railRgb:'242,232,234', panelRgb:'246,238,240', elevRgb:'255,250,251', accent:'#be123c', accentRgb:'190,18,60',   accentFg:'#ffffff', glow:'0.10', t1:'#2b171d', t2:'#5f3e48', t3:'#6e4d57', line:'rgba(136,19,55,0.13)',   lineHi:'rgba(136,19,55,0.23)',   hover:'rgba(136,19,55,0.055)',  sel:'rgba(190,18,60,0.12)' },
    'lavender-mist':    { bgRgb:'244,242,252', railRgb:'234,230,247', panelRgb:'239,236,250', elevRgb:'251,250,255', accent:'#6d28d9', accentRgb:'109,40,217',  accentFg:'#ffffff', glow:'0.10', t1:'#1f1633', t2:'#4c3d6b', t3:'#5e4f7d', line:'rgba(91,33,182,0.13)',   lineHi:'rgba(91,33,182,0.23)',   hover:'rgba(91,33,182,0.055)',  sel:'rgba(109,40,217,0.12)' },
    'matcha-milk':      { bgRgb:'242,247,240', railRgb:'230,239,227', panelRgb:'236,243,234', elevRgb:'249,252,248', accent:'#15803d', accentRgb:'21,128,61',   accentFg:'#ffffff', glow:'0.10', t1:'#16261a', t2:'#3c5943', t3:'#4d6b54', line:'rgba(21,100,48,0.13)',   lineHi:'rgba(21,100,48,0.23)',   hover:'rgba(21,100,48,0.055)',  sel:'rgba(21,128,61,0.12)' },
    'nord-snow':        { bgRgb:'238,242,248', railRgb:'226,232,242', panelRgb:'232,237,245', elevRgb:'248,250,253', accent:'#2b5b9e', accentRgb:'43,91,158',   accentFg:'#ffffff', glow:'0.09', t1:'#182232', t2:'#3e4f68', t3:'#51637e', line:'rgba(46,66,98,0.13)',    lineHi:'rgba(46,66,98,0.23)',    hover:'rgba(46,66,98,0.055)',   sel:'rgba(43,91,158,0.12)' },
    'sandstone-light':  { bgRgb:'244,240,234', railRgb:'234,228,219', panelRgb:'239,234,227', elevRgb:'251,249,245', accent:'#c2410c', accentRgb:'194,65,12',   accentFg:'#ffffff', glow:'0.10', t1:'#291d16', t2:'#5c473b', t3:'#6b5649', line:'rgba(124,62,32,0.14)',   lineHi:'rgba(124,62,32,0.24)',   hover:'rgba(124,62,32,0.055)',  sel:'rgba(194,65,12,0.12)' },
  };

  const FONT_PRESETS = {
    modern: {
      sans: '"Noto Sans SC", "MiSans", "HarmonyOS Sans SC", "PingFang SC", "Segoe UI Variable Text", "Microsoft YaHei UI", system-ui, sans-serif',
      mono: '"JetBrains Mono", "Cascadia Code", "Noto Sans SC", "Microsoft YaHei UI", Consolas, monospace',
    },
    yahei: {
      sans: '"Microsoft YaHei UI", "Segoe UI Variable Text", "Microsoft YaHei", system-ui, sans-serif',
      mono: '"JetBrains Mono", "Cascadia Code", "Microsoft YaHei UI", Consolas, monospace',
    },
    serif: {
      sans: '"Noto Serif SC", "Source Han Serif SC", "Segoe UI Variable Text", Georgia, serif',
      mono: '"JetBrains Mono", "Cascadia Code", "Noto Serif SC", Consolas, monospace',
    },
    mono: {
      sans: '"JetBrains Mono", "Noto Sans SC", "Cascadia Code", "Microsoft YaHei UI", Consolas, monospace',
      mono: '"JetBrains Mono", "Cascadia Code", "Noto Sans SC", "Microsoft YaHei UI", Consolas, monospace',
    },
    pure_mono: {
      sans: '"JetBrains Mono", "Noto Sans SC", "Cascadia Code", "Microsoft YaHei UI", Consolas, monospace',
      mono: '"JetBrains Mono", "Cascadia Code", "Noto Sans SC", "Microsoft YaHei UI", Consolas, monospace',
    },
  };

  const ICONS = {
    edit:    '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>',
    clip:    '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="m21.44 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg>',
    ext:     '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/></svg>',
    folder:  '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.93a2 2 0 0 1-1.66-.9l-.82-1.2A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>',
    arrow:   '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12h14"/><path d="m13 6 6 6-6 6"/></svg>',
    reply:    '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>',
    calendar: '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="18" rx="2"/><path d="M16 2v4M8 2v4M3 10h18"/></svg>',
    check:   '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 6 9 17l-5-5"/></svg>',
    image:   '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><rect width="18" height="18" x="3" y="3" rx="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21"/></svg>',
  };

  const ST_LBL = { inbox: '待派发', queued: '排队中', running: '执行中', needs_me: '待拍板', paused: '已暂停', review: '待验收', done: '已完成', failed: '异常中断', cancelled: '已中止', archived: '已归档' };
  const MODE_LBL = { autonomous_local: '自主执行（跳过审批）', editable: '半自动可改（高危卡点）', readonly: '只读规划' };
  const EFFORT_LBL = { '': '默认', low: '低 (low)', medium: '中 (medium)', high: '高 (high)', xhigh: '极高 (xhigh)', max: '最大 (max)' };
  const SANDBOX_LBL = { '': '跟随模式', off: '关闭', on: '强制开启' };
  const WB_LBL = { none: '未回写', pending: '回写中', succeeded: '已回写', failed: '回写失败' };
  function isImageAttachment(a) {
    if (!a) return false;
    if (String(a.mimeType || '').toLowerCase().startsWith('image/')) return true;
    return /\.(png|jpe?g|gif|webp|bmp)$/i.test(String(a.name || ''));
  }
  function srcBadge(t) {
    if (t.source === 'dingtalk_dida') {
      const sub = [t.sourceRequester, t.sourceChannel || t.dingTalkCat || t.sourceProject].filter(Boolean).join(' · ') || '钉钉待办';
      return { cls: 's-dt', tag: '钉', sub };
    }
    if (t.source === 'yunxiao') {
      const ch = t.sourceChannel || (t.srcLbl || '').replace(/^云效\s*[·・]?\s*/, '') || '云效';
      const sub = [t.sourceRequester, ch].filter(Boolean).join(' · ');
      return { cls: 's-yx', tag: '云', sub };
    }
    if (t.source === 'dida365') {
      const ch = t.sourceChannel || t.sourceProject || (t.srcLbl || '').replace(/^滴答清单\s*[·・]?\s*/, '') || '滴答';
      const sub = [ch, t.sourceRequester].filter(Boolean).join(' · ');
      return { cls: 's-dd', tag: '滴', sub };
    }
    return { cls: '', tag: '本', sub: t.sourceAssignee ? `本地 · ${t.sourceAssignee}` : '本地任务' };
  }

  function setThemeStyleSheet(cssText) {
    const old = document.getElementById('starhelmThemeSheet');
    if (old) old.remove();
    const el = document.createElement('style');
    el.id = 'starhelmThemeSheet';
    el.textContent = cssText;
    document.head.appendChild(el);
  }

  function applyAppearance(cfg) {
    if (!cfg) return;
    const th = resolveTheme(cfg);
    const rawPreset = cfg.fontPreset === 'pure_mono' ? 'mono' : cfg.fontPreset;
    const fontPreset = FONT_PRESETS[rawPreset] ? rawPreset : 'modern';
    const sig = JSON.stringify([
      th.id, th.mode, fontPreset, Number(cfg.fontScale) || 100,
      cfg.customAccent || '', Boolean(cfg.glassEnabled),
      cfg.blurStrength || 'standard', cfg.glassOpacity ?? 72, cfg.motionLevel || 'full'
    ]);
    if (sig === ui.appearanceSig && document.getElementById('starhelmThemeSheet')) return;
    ui.appearanceSig = sig;
    if (th.mode === 'light') ui.lastLightTheme = th.id;
    else ui.lastDarkTheme = th.id;
    const root = document.documentElement;
    // Clear inline boot-splash overrides so dynamic theme & custom accent switches always take immediate effect!
    root.style.removeProperty('--accent');
    root.style.removeProperty('--boot-bg');
    const rawOp = typeof cfg.glassOpacity === 'number' ? cfg.glassOpacity : 72;
    const glassEnabled = Boolean(cfg.glassEnabled && (cfg.blurStrength || 'standard') !== 'off');
    root.dataset.theme = th.id;
    root.dataset.mode = th.mode;
    root.dataset.fontPreset = fontPreset;
    root.dataset.blur = (glassEnabled && rawOp < 96) ? (cfg.blurStrength || 'standard') : 'off';
    const prevMotion = root.dataset.motion;
    root.dataset.motion = cfg.motionLevel || 'full';
    if (prevMotion && prevMotion !== root.dataset.motion && ui.canvasMode === 'matrix') {
      scheduleMatrixLinks();
    }

    const tk = THEME_TOKENS[th.id] || THEME_TOKENS['carbon-slate'];
    const fontPair = FONT_PRESETS[fontPreset] || FONT_PRESETS.modern;
    const fontSans = fontPair.sans;
    const fontMono = fontPair.mono;
    const scaleNum = [92, 100, 108, 116].includes(Number(cfg.fontScale)) ? Number(cfg.fontScale) : 100;

    let accentHex = tk.accent, accentText = tk.accentText || tk.accent, accentRgb = tk.accentRgb, accentFg = tk.accentFg, selRgba = tk.sel;
    if (cfg.customAccent && /^#[0-9a-fA-F]{6}$/.test(cfg.customAccent)) {
      accentHex = cfg.customAccent;
      accentText = cfg.customAccent;
      accentRgb = `${parseInt(accentHex.slice(1,3),16)},${parseInt(accentHex.slice(3,5),16)},${parseInt(accentHex.slice(5,7),16)}`;
      accentFg = contrastFg(accentHex);
      selRgba = `rgba(${accentRgb}, ${th.mode === 'light' ? '0.13' : '0.17'})`;
    }
    const baseBgParts = String(th.mode === 'light' ? tk.railRgb : tk.elevRgb).split(',').map(n => Number(n.trim()) || 0);
    const accParts = String(accentRgb).split(',').map(n => Number(n.trim()) || 0);
    const softA = th.mode === 'light' ? 0.14 : 0.18;
    const worstSoftBgRgb = [0, 1, 2].map(i => Math.round(baseBgParts[i] * (1 - softA) + accParts[i] * softA)).join(',');
    const safeAccentText = ensureAccentTextContrast(accentText, worstSoftBgRgb, th.mode === 'light', 4.7);
    accentText = safeAccentText.hex;
    const scrollThumbRgb = safeAccentText.rgb;
    try {
      localStorage.setItem('starhelm_boot_theme', th.id);
      localStorage.setItem('starhelm_boot_mode', th.mode);
      localStorage.setItem('starhelm_boot_motion', cfg.motionLevel || 'full');
      localStorage.setItem('starhelm_boot_accent', accentHex);
      localStorage.setItem('starhelm_boot_bg', `rgb(${tk.bgRgb})`);
    } catch {}

    const op = glassEnabled ? Math.max(0, Math.min(100, rawOp)) / 100 : 1;
    const isLight = th.mode === 'light';
    const lowGlass = glassEnabled && rawOp < 45;

    // Smooth perceptual curve: honors low-opacity glass sliders faithfully (e.g. 26% -> genuinely translucent
    // Windows 11 DWM Acrylic frosted glass across sidebar, center stage, live terminal, and inspector alike!).
    const pStage = Math.pow(op, isLight ? 0.42 : 0.56);
    const pChrome = Math.pow(op, isLight ? 0.40 : 0.52);
    const stageOp = glassEnabled ? (op === 0 ? (isLight ? 0.18 : 0.14) : pStage) : 1;
    const chromeOp = glassEnabled ? (op === 0 ? 0.08 : Math.min(1, pChrome * 0.92 + 0.06)) : 1;
    const stageHiOp = glassEnabled ? (op === 0 ? 0.06 : Math.min(1, pStage * 0.88 + 0.06)) : 1;
    const cardOp = glassEnabled ? (op === 0 ? (isLight ? 0.22 : 0.12) : Math.min(1, pChrome * 0.68 + (isLight ? 0.20 : 0.10))) : 0.94;
    const outOp = glassEnabled ? (op === 0 ? (isLight ? 0.26 : 0.14) : Math.min(1, pChrome * 0.64 + (isLight ? 0.24 : 0.14))) : 0.96;
    const subOp = glassEnabled ? (op === 0 ? (isLight ? 0.16 : 0.08) : Math.min(1, pChrome * 0.56 + (isLight ? 0.20 : 0.10))) : 0.88;
    const inputOp = glassEnabled ? (op === 0 ? (isLight ? 0.20 : 0.12) : Math.min(1, pChrome * 0.60 + (isLight ? 0.22 : 0.12))) : 0.94;
    const modalOp = glassEnabled ? (op === 0 ? (isLight ? 0.68 : 0.62) : Math.min(1, pChrome * 0.30 + (isLight ? 0.68 : 0.64))) : 1;
    const barOp = glassEnabled ? (op === 0 ? 0.06 : Math.min(1, pChrome * 0.84 + 0.06)) : 0.96;
    // Live Terminal sits directly inside .main-stage (which already carries surfStage over Windows 11 DWM Acrylic):
    // keep .term-shell fully transparent in dark glass mode (ZERO double-stacking and ZERO nested backdrop-filter!)
    // so the exact same global opacity & DWM frosted glass shine straight through the terminal!
    const termRgb = isLight ? '15,20,30' : tk.bgRgb;
    // Scale Light Mode terminal opacity smoothly with glassOpacity while keeping dark surface WCAG AA >= 4.5:1 even at 0% glass
    const termShellOp = glassEnabled
      ? (isLight ? Math.min(0.96, pStage * 0.06 + 0.90) : 0.00)
      : (isLight ? 0.96 : 0.98);
    const matrixPaneOp = glassEnabled
      ? (isLight ? (op === 0 ? 0.14 : Math.min(0.42, pStage * 0.30 + 0.08)) : (op === 0 ? 0.04 : Math.min(0.22, pStage * 0.16)))
      : 1;
    // Lightweight child tint for panels nested inside .main-stage so they never double-stack to opaque bands!
    const panelTintOp = glassEnabled
      ? (op === 0 ? 0.05 : Math.min(0.28, pChrome * 0.22 + 0.04))
      : 0.96;
    const lightRowOp = glassEnabled ? Math.min(0.86, pChrome * 0.48 + 0.34) : 0.86;
    const lightRowHoverOp = glassEnabled ? Math.min(0.96, lightRowOp + 0.14) : 0.98;
    const termChromeOp = glassEnabled ? (isLight ? Math.min(0.24, pStage * 0.16 + 0.08) : (op === 0 ? 0.03 : Math.min(0.16, pStage * 0.12 + 0.02))) : (isLight ? 0.94 : 0.14);
    const termInputOp = glassEnabled ? (isLight ? Math.min(0.32, pStage * 0.20 + 0.12) : (op === 0 ? 0.05 : Math.min(0.22, pStage * 0.16 + 0.03))) : (isLight ? 0.96 : 0.24);
    const termPanelOp = glassEnabled ? (isLight ? Math.min(0.96, pChrome * 0.05 + 0.91) : (op === 0 ? 0.14 : Math.min(0.56, pChrome * 0.42 + 0.10))) : 0.95;
    const termSubOp = glassEnabled ? (isLight ? Math.min(0.28, pChrome * 0.18 + 0.08) : (op === 0 ? 0.04 : Math.min(0.24, pChrome * 0.18 + 0.04))) : 0.55;
    const blurStrength = cfg.blurStrength || 'standard';
    // Skip expensive CSS backdrop-filter compositing at near-opaque (>=96%) slider values
    const blurCss = (!glassEnabled || rawOp >= 96)
      ? 'none'
      : blurStrength === 'rich'
        ? 'blur(28px) saturate(1.18)'
        : blurStrength === 'soft'
          ? 'blur(10px)'
          : 'blur(18px) saturate(1.12)';
    const glowA = Number(tk.glow) || 0.11;

    // Crisp boosted contrast text & borders at low opacity (zero smudgy text-shadow!)
    const t1 = lowGlass ? (isLight ? '#0d111a' : '#f4f8ff') : tk.t1;
    const t2 = lowGlass ? (isLight ? '#242d3e' : '#d2ddf0') : tk.t2;
    const t3 = lowGlass ? (isLight ? '#404c61' : '#a8b8d2') : tk.t3;
    const lineC = lowGlass ? (isLight ? 'rgba(15,23,42,0.17)' : 'rgba(215,232,255,0.17)') : tk.line;
    const lineHiC = lowGlass ? (isLight ? 'rgba(15,23,42,0.28)' : 'rgba(215,232,255,0.28)') : tk.lineHi;
    const textShadow = 'none';

    const surfRail = `rgba(${tk.railRgb}, ${chromeOp.toFixed(3)})`;
    const surfStage = `rgba(${tk.bgRgb}, ${stageOp.toFixed(3)})`;
    const surfStageHi = `rgba(${tk.bgRgb}, ${matrixPaneOp.toFixed(3)})`;
    const surfPanel = `rgba(${tk.panelRgb}, ${chromeOp.toFixed(3)})`;
    const surfPanelTint = `rgba(${tk.panelRgb}, ${panelTintOp.toFixed(3)})`;
    const surfBar = `rgba(${tk.panelRgb}, ${barOp.toFixed(3)})`;
    const surfModal = `rgba(${tk.elevRgb}, ${modalOp.toFixed(3)})`;
    const surfNav = `rgba(${tk.railRgb}, ${(glassEnabled ? 0.24 : 0.94).toFixed(3)})`;
    const surfModalFt = `rgba(${tk.panelRgb}, ${(glassEnabled ? 0.22 : 0.96).toFixed(3)})`;
    const surfCard = `rgba(${tk.panelRgb}, ${cardOp.toFixed(3)})`;
    const surfOut = `rgba(${tk.elevRgb}, ${outOp.toFixed(3)})`;
    const surfSub = `rgba(${tk.bgRgb}, ${subOp.toFixed(3)})`;
    const surfInput = `rgba(${tk.bgRgb}, ${inputOp.toFixed(3)})`;
    const surfTermShell = `rgba(${termRgb}, ${termShellOp.toFixed(3)})`;
    const surfTermChrome = `rgba(${termRgb}, ${termChromeOp.toFixed(3)})`;
    const surfTermInput = `rgba(${termRgb}, ${termInputOp.toFixed(3)})`;
    const surfTermPanel = `rgba(${isLight ? '18,23,34' : tk.panelRgb}, ${termPanelOp.toFixed(3)})`;
    const surfTermSub = `rgba(${termRgb}, ${termSubOp.toFixed(3)})`;
    const surfSolid = `rgb(${tk.elevRgb})`;
    const appGlow = `radial-gradient(920px 440px at 14% 0%, rgba(${accentRgb}, ${glowA.toFixed(3)}), transparent 66%), radial-gradient(760px 380px at 90% 100%, rgba(${accentRgb}, ${(glowA * 0.65).toFixed(3)}), transparent 68%)`;
    const accentSoft = `rgba(${accentRgb}, ${isLight ? '0.14' : '0.18'})`;
    const accentBorder = `rgba(${accentRgb}, ${isLight ? '0.34' : '0.38'})`;
    const accentTopLine = `rgba(${accentRgb}, ${isLight ? '0.26' : '0.32'})`;

    // Re-inserting a concrete <style> sheet with (0,3,0) specificity beats static :root[data-theme] (0,2,0)
    // and clears Blink/WebView2's MatchedPropertiesCache so EVERY static & open-modal element updates immediately!
    setThemeStyleSheet(`:root, :root[data-theme="${th.id}"][data-mode="${th.mode}"] {
  color-scheme: ${th.mode};
  --font-sans: ${fontSans};
  --font-mono: ${fontMono};
  --font-scale: ${(scaleNum / 100).toFixed(2)};
  --bg-rgb: ${tk.bgRgb};
  --rail-rgb: ${tk.railRgb};
  --panel-rgb: ${tk.panelRgb};
  --elev-rgb: ${tk.elevRgb};
  --text-1: ${t1};
  --text-2: ${t2};
  --text-3: ${t3};
  --text-shadow-glass: ${textShadow};
  --line: ${lineC};
  --line-hi: ${lineHiC};
  --hover-rgba: ${tk.hover};
  --sel-rgba: ${selRgba};
  --accent: ${accentHex};
  --accent-text: ${accentText};
  --accent-rgb: ${accentRgb};
  --accent-fg: ${accentFg};
  --glow-alpha: ${tk.glow};
  --glass-opacity: ${stageOp.toFixed(3)};
  --stage-opacity: ${stageOp.toFixed(3)};
  --chrome-opacity: ${chromeOp.toFixed(3)};
  --card-opacity: ${cardOp.toFixed(3)};
  --modal-opacity: ${modalOp.toFixed(3)};
  --bar-opacity: ${barOp.toFixed(3)};
  --surf-rail: ${surfRail};
  --surf-stage: ${surfStage};
  --surf-stage-hi: ${surfStageHi};
  --surf-panel: ${surfPanel};
  --surf-panel-tint: ${surfPanelTint};
  --surf-bar: ${surfBar};
  --surf-modal: ${surfModal};
  --surf-nav: ${surfNav};
  --surf-modal-ft: ${surfModalFt};
  --surf-card: ${surfCard};
  --surf-out: ${surfOut};
  --surf-sub: ${surfSub};
  --surf-input: ${surfInput};
  --surf-term-shell: ${surfTermShell};
  --surf-term-chrome: ${surfTermChrome};
  --surf-term-input: ${surfTermInput};
  --surf-term-panel: ${surfTermPanel};
  --surf-term-sub: ${surfTermSub};
  --surf-elev-solid: ${surfSolid};
  --app-glow: ${appGlow};
  --accent-soft: ${accentSoft};
  --accent-border: ${accentBorder};
  --accent-top-line: ${accentTopLine};
  --scroll-thumb: rgba(${scrollThumbRgb}, 0.28);
  --scroll-thumb-hi: rgba(${scrollThumbRgb}, 0.48);${isLight ? `
  --row-bg: rgba(255, 255, 255, ${lightRowOp.toFixed(3)});
  --row-bg-hover: rgba(255, 255, 255, ${lightRowHoverOp.toFixed(3)});` : ''}
}
html, body { color: ${t1}; font-family: ${fontSans}; text-shadow: ${textShadow}; }
.app-shell { background: ${appGlow}; }
.titlebar, .nav-rail, .sidebar, .statusbar { background: ${surfRail}; border-color: ${lineC}; }
.titlebar { box-shadow: inset 0 1px 0 ${accentTopLine}; }
.main-stage { background: ${surfStage}; }
.session-bar { background: ${surfBar}; }
.inspector, .composer-bar, .inbox-dispatch-dock, .review-dock, .m-pane-hd, .m-chat-dock { background: ${surfPanelTint}; }
.m-pane { background: ${surfStageHi}; }
.term-shell, .m-pane-body.is-term${isLight ? ', .term-dock.is-matrix' : ''} { background: ${surfTermShell}; backdrop-filter: none; }
.term-hd, .term-dock, .term-status-bar { background: ${surfTermChrome}; }
.term-prompt-box, .term-keys-bar { background: ${surfTermInput}; }
.term-table-block { background: ${surfTermSub}; }
.term-tui-panel, .t3-code-wrap { background: ${surfTermPanel}; }
.action-card { background: ${surfCard}; }
.modal-box, .md-hover-tip, .term-slash-menu, .inline-pop, .mention-popover { background: ${surfModal}; backdrop-filter: ${blurCss}; }
.dock-sheet, .toast, .incoming-toast, .scroll-bottom-btn, .df-card { background: rgba(${tk.elevRgb}, ${(glassEnabled ? 0.94 : 0.98).toFixed(3)}); backdrop-filter: none; }
.settings-nav { background: ${surfNav}; }
.modal-ft, .it-ft { background: ${surfModalFt}; }
.step-tool, .kv-table, .raw-log, .ws-bay, .qbay-card, .comment-card, .prov-pill, .cp-opt-item, .staged-chip, .media-img-card, .media-file-card, .dash-kpi-card, .dash-card, .about-hero, .about-upd-card { background: ${surfCard}; }
.step-out { background: ${surfOut}; }
.step-think, .step-diff, .pf-brief, .ord-item, .probe-card, .ws-rig, .ws-live-box, .ws-hatch, .prov-strip, .dws-status-bar, .dt-group-results, .cp-ctx-box, .cp-drop-zone, .media-img-box, .md-body blockquote, .md-body > pre.md-pre, .md-body table.md-table th, .dash-chart-tip, .dash-bar-track, .about-kv-item, .about-notes-box { background: ${surfSub}; }
.md-body .t3-code-wrap pre.md-pre { background: transparent; }
.cmd-trigger, .seg-native, .sb-search, .sb-ico-btn:not(.active):not(:hover), .sb-sort-opt:not(.active), .sb-dir-btn, .sb-mini-sel, .composer-box, .native-input, .native-ta, .native-sel, .md-editor-shell { background: ${surfInput}; }
.native-sel option, .sb-mini-sel option { background-color: ${surfSolid}; color: ${t1}; }`);
    window.StarHelmPTY?.syncTheme();
  }

  function saveDrafts() {
    const steer = $('#steerInput');
    if (steer && ui.selectedId) ui.drafts['steer:' + ui.selectedId] = steer.value;
    const termInp = $('#termCmdInput');
    if (termInp && ui.selectedId) ui.drafts['term:' + ui.selectedId] = termInp.value;
    const cpInp = $('#cpAnswerInput');
    if (cpInp && ui.selectedId) ui.drafts['cp:' + ui.selectedId] = cpInp.value;
    const wbInp = $('#wbEditInput');
    if (wbInp && ui.selectedId) {
      if (wbInp.value !== wbInp.defaultValue || ('wb:' + ui.selectedId) in ui.drafts) {
        ui.drafts['wb:' + ui.selectedId] = wbInp.value;
      }
    }
    const rwInp = $('#rwFeedbackInput');
    if (rwInp && ui.selectedId) ui.drafts['rw:' + ui.selectedId] = rwInp.value;
    const cmtInp = $('#taskCommentInput');
    const cmtWys = $('#taskCommentWysiwyg');
    if (ui.selectedId) {
      if (cmtInp) ui.drafts['cmt:' + ui.selectedId] = cmtInp.value;
      else if (cmtWys) ui.drafts['cmt:' + ui.selectedId] = htmlToMarkdown(cmtWys);
    }
    const edInp = $('#cmtEditInput');
    const edWys = $('#cmtEditWysiwyg');
    if (ui.editingComment) {
      if (edInp) ui.editingComment.content = edInp.value;
      else if (edWys) ui.editingComment.content = htmlToMarkdown(edWys);
    }
    const cpMInp = $('#cpModalAnswer');
    if (cpMInp && ui.cpModalTaskId) ui.drafts['cpmodal:' + ui.cpModalTaskId] = cpMInp.value;
    document.querySelectorAll('#matrixWrap [data-m-term-input]').forEach(el => {
      if (el.dataset.mTermInput) ui.drafts['mterm:' + el.dataset.mTermInput] = el.value;
    });
    document.querySelectorAll('#matrixWrap [data-m-chat-input]').forEach(el => {
      if (el.dataset.mChatInput) ui.drafts['mchat:' + el.dataset.mChatInput] = el.value;
    });
  }

  function captureFocusState() {
    const el = document.activeElement;
    if (!el || !el.closest('#mainStage')) return null;
    if (el.closest?.('#xtermMount')) {
      const tid = $('#termShell')?.dataset?.termTask || ui.selectedId;
      if (tid) return { key: { by: 'xterm', val: tid }, start: null, end: null };
    }
    const key = el.id
      ? { by: 'id', val: el.id }
      : el.dataset?.mTermInput
        ? { by: 'mterm', val: el.dataset.mTermInput }
        : el.dataset?.mChatInput
          ? { by: 'mchat', val: el.dataset.mChatInput }
          : null;
    if (!key) return null;
    return {
      key,
      start: typeof el.selectionStart === 'number' ? el.selectionStart : null,
      end: typeof el.selectionEnd === 'number' ? el.selectionEnd : null,
    };
  }

  function restoreFocusState(st) {
    if (!st || !st.key) return;
    if (st.key.by === 'xterm') {
      window.StarHelmPTY?.focus(st.key.val);
      return;
    }
    let el = null;
    if (st.key.by === 'id') el = document.getElementById(st.key.val);
    else if (st.key.by === 'mterm') el = document.querySelector(`#mainStage [data-m-term-input="${CSS.escape(st.key.val)}"]`);
    else if (st.key.by === 'mchat') el = document.querySelector(`#mainStage [data-m-chat-input="${CSS.escape(st.key.val)}"]`);
    if (!el) return;
    if (el.tagName === 'TEXTAREA') autoGrowTextarea(el);
    // Never call setSelectionRange() on an already-focused element (aborts active CJK IME composition mid-word!)
    if (document.activeElement === el) return;
    el.focus({ preventScroll: true });
    if (!ui.imeComposing && st.start !== null && typeof el.setSelectionRange === 'function') {
      try { el.setSelectionRange(st.start, st.end ?? st.start); } catch {}
    }
  }

  function setSnapshot(snap) {
    if (!snap) return;
    // Monotonic bump so any older in-flight refreshSnapshot() never overwrites direct RPC results.
    // Do NOT cancel a pending SSE refreshTimer here so slow RPCs (e.g. saveSettings) never swallow newer state:changed events!
    ui.snapSeq++;
    const sv = Number(snap.stateVersion || 0);
    if (sv > (ui.appliedStateVersion || 0)) ui.appliedStateVersion = sv;
    const prevTasks = ui.snap?.tasks || [];
    const newlyArrivedInbox = [];
    if (ui.knownTaskIds instanceof Set) {
      for (const t of (snap.tasks || [])) {
        if (!ui.knownTaskIds.has(t.id) && t.st === 'inbox') {
          newlyArrivedInbox.push(t.id);
        }
      }
    }
    const taskById = new Map((snap.tasks || []).map(t => [t.id, t]));
    ui.knownTaskIds = new Set(taskById.keys());
    // Prune stale per-task caches, cap taskMetaCache LRU to 40, and clean archived drafts
    for (const tid of Object.keys(ui.taskMetaCache)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.taskMetaCache[tid];
    }
    const metaKeys = Object.keys(ui.taskMetaCache);
    while (metaKeys.length > 40) {
      const oldest = metaKeys.shift();
      if (oldest && oldest !== ui.selectedId) delete ui.taskMetaCache[oldest];
    }
    for (const tid of Object.keys(ui.metaSeq)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.metaSeq[tid];
    }
    for (const tid of Object.keys(ui.composerStaged)) {
      const tk = taskById.get(tid);
      // Keep staged follow-up attachments while task is in `review`, clear on inbox/terminal states!
      if (!tk || tk.st === 'inbox' || tk.st === 'done' || tk.st === 'cancelled' || tk.st === 'archived') {
        delete ui.composerStaged[tid];
      }
    }
    for (const tid of Object.keys(ui.cpStagedByTask)) {
      const tk = taskById.get(tid);
      if (!tk || !tk.activeCheckpoint) {
        delete ui.cpStagedByTask[tid];
      }
    }
    for (const tid of Object.keys(ui.cpSelectedByTask)) {
      const tk = taskById.get(tid);
      if (!tk || !tk.activeCheckpoint) {
        delete ui.cpSelectedByTask[tid];
      }
    }
    for (const tid of Object.keys(ui.tuiKeySeq)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.tuiKeySeq[tid];
    }
    for (const tid of Object.keys(ui.termSendQueue)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.termSendQueue[tid];
    }
    for (const tid of Object.keys(ui.inlinePatchQueue)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.inlinePatchQueue[tid];
    }
    if (ui.scrollStickMap) {
      for (const k of Object.keys(ui.scrollStickMap)) {
        const parts = k.split(':');
        const tid = parts[1] || '';
        if (tid && !ui.knownTaskIds.has(tid)) delete ui.scrollStickMap[k];
      }
    }
    if (ui.ptyQuickBarByTask) {
      for (const tid of Object.keys(ui.ptyQuickBarByTask)) {
        if (!ui.knownTaskIds.has(tid)) delete ui.ptyQuickBarByTask[tid];
      }
    }
    const focusState = captureFocusState();
    saveDrafts();
    for (const k of Object.keys(ui.drafts)) {
      const sep = k.indexOf(':');
      if (sep > 0) {
        const prefix = k.slice(0, sep);
        const tid = k.slice(sep + 1);
        const tk = taskById.get(tid);
        if (!tk) {
          delete ui.drafts[k];
        } else if (prefix === 'wb' && tk.st !== 'review' && tk.st !== 'done') {
          delete ui.drafts[k];
        } else if ((prefix === 'rwst' || prefix === 'rvst') && tk.st !== 'review') {
          delete ui.drafts[k];
        } else if (prefix === 'livecfg' && (tk.st === 'inbox' || tk.st === 'review' || tk.st === 'failed' || tk.st === 'done' || tk.st === 'archived' || tk.st === 'cancelled')) {
          delete ui.drafts[k];
        } else if ((prefix === 'steer' || prefix === 'cp' || prefix === 'cpmodal' || prefix === 'rw' || prefix === 'term' || prefix === 'mterm' || prefix === 'mchat') && (tk.st === 'inbox' || tk.st === 'done' || tk.st === 'archived' || tk.st === 'cancelled')) {
          delete ui.drafts[k];
        }
      }
    }
    for (const tid of [...ui.cpDismissed]) {
      const tk = taskById.get(tid);
      if (!tk || (tk.st !== 'needs_me' && tk.st !== 'paused')) ui.cpDismissed.delete(tid);
    }
    for (const k of [...ui.openWorklogs]) {
      const tid = k.split(':')[0];
      if (!ui.knownTaskIds.has(tid)) ui.openWorklogs.delete(k);
    }
    for (const tid of [...ui.termHistAutoLoaded]) {
      if (!ui.knownTaskIds.has(tid)) ui.termHistAutoLoaded.delete(tid);
    }
    for (const tid of [...ui.matrixKeysOpen]) {
      if (!ui.knownTaskIds.has(tid)) ui.matrixKeysOpen.delete(tid);
    }
    for (const tid of Object.keys(ui.reviewDrawerPref)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.reviewDrawerPref[tid];
    }
    for (const tid of Object.keys(ui.extrasOpenByTask)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.extrasOpenByTask[tid];
    }
    for (const tid of Object.keys(ui.streamViewByTask)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.streamViewByTask[tid];
    }
    for (const tid of Object.keys(ui.matrixViewByTask)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.matrixViewByTask[tid];
    }
    // When a task's sourceMedia updates (e.g. background DingTalk prefetch finishes), clear prior failed preview keys
    // so inline images and thumbnails automatically retry & hydrate without requiring a manual click!
    const prevMediaSig = new Map();
    for (const pt of prevTasks) {
      prevMediaSig.set(pt.id, (pt.sourceMedia || []).map(m => `${m.id}:${m.localPath ? 1 : 0}:${m.remoteId || ''}`).join(','));
    }
    for (const nt of (snap.tasks || [])) {
      const curSig = (nt.sourceMedia || []).map(m => `${m.id}:${m.localPath ? 1 : 0}:${m.remoteId || ''}`).join(',');
      if (prevMediaSig.get(nt.id) !== curSig) {
        const prefix = `${nt.id}:`;
        for (const fk of [...ui.mediaPreviewFailed]) {
          if (fk.startsWith(prefix)) ui.mediaPreviewFailed.delete(fk);
        }
      }
    }
    if (ui.mediaPreviewFailed.size > 200) ui.mediaPreviewFailed.clear();
    if (newlyArrivedInbox.length) {
      newlyArrivedInbox.forEach(id => ui.freshIds.add(id));
      setTimeout(() => {
        newlyArrivedInbox.forEach(id => {
          ui.freshIds.delete(id);
          const el = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(id)}"]`);
          if (el) el.classList.remove('is-fresh');
        });
      }, 1700);
    }

    const hadPrevSnap = Boolean(ui.snap);
    ui.snap = snap;
    applyAppearance(snap.settings);
    if (!ui.selectedId || !snap.tasks.some(t => t.id === ui.selectedId)) {
      const pref = snap.tasks.find(t => t.st === 'needs_me' || t.st === 'review' || t.st === 'running') || snap.tasks.find(t => t.st !== 'archived');
      ui.selectedId = pref ? pref.id : '';
    }
    ui.batchChecked = ui.batchChecked.filter(id => snap.tasks.some(t => t.id === id && t.st === 'inbox'));
    renderAll(prevTasks.length > 0);
    restoreFocusState(focusState);
    // Note: Parabolic fly-in + neighbor jostle + "duang" sound are owned exclusively by explicit `tasks:incoming`
    // events from the Go scheduler (with `soundPlayed` coordination), preventing phantom/duplicate sounds on
    // cold-start initial sync, CreateLocalTask, or tray-restore snapshot refreshes!

    // Sync open #checkpointModal if the underlying task was aborted, closed, resolved externally,
    // OR if its activeCheckpoint prompt/options were refined from the live terminal screen!
    if ($('#checkpointModal')?.classList.contains('open') && ui.cpModalTaskId) {
      const curCpTask = taskById.get(ui.cpModalTaskId);
      if (!curCpTask || !curCpTask.activeCheckpoint || (curCpTask.st !== 'needs_me' && curCpTask.st !== 'paused')) {
        const nextWaiting = (snap.tasks || []).find(x => (x.st === 'needs_me' || x.st === 'paused') && x.activeCheckpoint);
        if (nextWaiting) {
          openCheckpointModal(nextWaiting.id);
        } else {
          ui.cpModalTaskId = '';
          closeModalLayer($('#checkpointModal'));
        }
      } else {
        const prevCpTask = prevTasks.find(x => x.id === ui.cpModalTaskId);
        const prevCpSig = prevCpTask?.activeCheckpoint ? JSON.stringify([prevCpTask.activeCheckpoint.id, prevCpTask.activeCheckpoint.title, prevCpTask.activeCheckpoint.prompt, prevCpTask.activeCheckpoint.options || []]) : '';
        const curCpSig = JSON.stringify([curCpTask.activeCheckpoint.id, curCpTask.activeCheckpoint.title, curCpTask.activeCheckpoint.prompt, curCpTask.activeCheckpoint.options || []]);
        if (prevCpSig !== curCpSig) {
          $('#cpModalTitle').textContent = curCpTask.activeCheckpoint.title || '智能体需要你拍板';
          // Drop stale selections that are no longer in the updated real option list
          const validOpts = new Set(curCpTask.activeCheckpoint.options || []);
          if (Array.isArray(ui.cpSelectedByTask[curCpTask.id])) {
            ui.cpSelectedByTask[curCpTask.id] = ui.cpSelectedByTask[curCpTask.id].filter(x => validOpts.has(x));
          }
          renderCheckpointModalBody(true);
        }
      }
    }
  }

  function dismissBootSplash(statusText) {
    if (ui.bootDismissed) return;
    ui.bootDismissed = true;
    const el = $('#bootSplash');
    if (!el) return;
    const st = $('#bootStatusTxt');
    if (st && statusText) st.textContent = statusText;
    const motion = document.documentElement.dataset.motion || 'full';
    const minShowMs = motion === 'off' ? 0 : (motion === 'reduced' ? 280 : 880);
    const elapsed = performance.now() - (ui.bootStartedAt || 0);
    const waitMs = Math.max(0, minShowMs - elapsed);
    setTimeout(() => {
      el.classList.add('is-ready');
      setTimeout(() => {
        el.classList.add('is-leaving');
        setTimeout(() => { if (el.isConnected) el.remove(); }, motion === 'off' ? 20 : 440);
      }, motion === 'off' ? 0 : 180);
    }, waitMs);
  }

  let _snapInFlight = false;
  let _snapDirty = false;
  let _lastVisRefreshAt = 0;

  function triggerVisibilityCatchUp() {
    const now = performance.now();
    if (now - _lastVisRefreshAt < 250) return;
    _lastVisRefreshAt = now;
    clearTimeout(refreshTimer);
    refreshTimer = null;
    refreshSnapshot();
  }

  async function refreshSnapshot() {
    refreshTimer = null;
    if (_snapInFlight) {
      _snapDirty = true;
      return;
    }
    _snapInFlight = true;
    _snapDirty = false;
    const seq = ++ui.snapSeq;
    const sseAtStart = ui.sseSeq || 0;
    try {
      const snap = await callBackend('snapshot');
      if (seq !== ui.snapSeq) {
        if ((ui.sseSeq || 0) > (ui.appliedSseSeq || 0)) {
          _snapDirty = true;
        }
        return;
      }
      ui.appliedSseSeq = Math.max(ui.appliedSseSeq || 0, sseAtStart);
      if (refreshTimer && (ui.sseSeq || 0) === sseAtStart) {
        clearTimeout(refreshTimer);
        refreshTimer = null;
      }
      setSnapshot(snap);
      const readyCnt = (snap?.stations || []).filter(s => s.ready).length;
      const bootElapsed = performance.now() - (ui.bootStartedAt || 0);
      if (snap?.startupRecovering && !ui.bootDismissed && bootElapsed < 6500) {
        const stEl = $('#bootStatusTxt');
        if (stEl) stEl.textContent = '正在快速恢复并对齐任务状态…';
        if (!ui._bootRecoverTimer) {
          ui._bootRecoverTimer = setTimeout(() => {
            ui._bootRecoverTimer = 0;
            if (!ui.bootDismissed) refreshSnapshot();
          }, 350);
        }
      } else {
        if (ui._bootRecoverTimer) {
          clearTimeout(ui._bootRecoverTimer);
          ui._bootRecoverTimer = 0;
        }
        dismissBootSplash(`已就绪 · ${readyCnt} 个本地工位在线`);
      }
    } catch (err) {
      console.error(err);
      if (!ui.snap) {
        dismissBootSplash('后端连接失败');
        const stg = $('#mainStage');
        if (stg) {
          stg.innerHTML = `<div class="empty-stage"><div class="action-card err" style="max-width:440px;text-align:left"><h4><i class="s-dot err"></i>无法连接到星舵本地服务</h4><p>${esc(err?.message || String(err || '初始化超时'))}</p><div style="display:flex;gap:8px;margin-top:4px"><button class="btn primary" id="btnRetryInitialSnap">重新连接</button></div></div></div>`;
        }
      } else {
        dismissBootSplash('连接初始化完成');
      }
    } finally {
      _snapInFlight = false;
      if (_snapDirty || ((ui.sseSeq || 0) > (ui.appliedSseSeq || 0))) {
        _snapDirty = false;
        if (!refreshTimer && document.documentElement.dataset.winHidden !== 'true') {
          refreshTimer = setTimeout(refreshSnapshot, 180);
        }
      }
    }
  }

  function computeMatrixSig(list) {
    const activeMax = (ui.matrixMaxTaskId && list.some(t => t.id === ui.matrixMaxTaskId)) ? ui.matrixMaxTaskId : '';
    return `${ui.matrixDensity || 'comfortable'}::${activeMax}::` + list.map(t => `${t.id}:${t.st}:${t.stalled ? 1 : 0}:${t.bay}:${t.bayName || ''}:${t.title || ''}:${t.repo || ''}:${t.sessionId || ''}:${t.liveScreen ? 1 : 0}:${getMatrixPaneView(t)}:${t.activeCheckpoint?.id || ''}`).join('|');
  }

  function computeSelectedTaskSig(t) {
    if (!t) return '';
    const cmtList = taskCommentsList(t);
    const mediaList = taskSourceMediaList(t);
    const cmtSig = cmtList.map(c => `${c.id}:${(c.content || '').length}:${(c.content || '').slice(-16)}`).join('|');
    const stSig = (ui.snap?.stations || []).map(s => `${s.id}:${s.ready ? 1 : 0}:${s.showInDock ? 1 : 0}:${s.ver || ''}:${s.name || ''}:${s.role || ''}:${s.capabilityNote || ''}:${s.launchMode || ''}`).join(',');
    const attSig = (t.attachments || []).map(a => `${a.id}:${a.delivered ? 1 : 0}`).join(',');
    const fileSig = (t.files || []).map(f => `${f.name}:${f.add || ''}:${f.del || ''}`).join('|');
    const mediaSig = mediaList.map(m => `${m.id}:${m.localPath ? 1 : 0}:${m.remoteId || ''}`).join(',');
    const subSig = (t.subtasks || []).map(s => `${s.id}:${s.title || ''}:${s.done ? 1 : 0}:${s.isHost ? 1 : 0}`).join('|');
    const lastStep = t.steps?.length ? t.steps[t.steps.length - 1] : null;
    const view = getTaskStreamView(t);
    const isLiveTermView = view === 'term';
    // Omit liveScreen content (and step/running-summary churn in live terminal view) from structural Focus sig
    // so streaming frames and background milestone steps patch #termScreenBody in-place without tearing down #mainStage!
    return JSON.stringify([
      t.id, t.st, t.title, t.description, t.priority, t.due, t.startAt, t.progress,
      t.sourceStatus, t.sourceAssignee, t.sourceRequester, t.sourceChannel, t.sourceCreatedAt,
      t.sourceChanged ? 1 : 0, t.sourceUpdateMsg || '',
      t.extraNotes, t.phase, t.stalled, t.writebackStatus, t.writebackError || '', t.lastError || '',
      t.bay || '', t.bayName || '', t.sessionId || '', t.detachable ? 1 : 0,
      t.workspacePath || '', t.repo || '', t.branchName || '',
      t.mode || '', t.model || '', t.effort || '', t.sandbox || '',
      (isLiveTermView && t.st === 'running') ? '' : t.summary, t.verifyResult, fileSig,
      cmtSig, mediaSig, attSig, subSig, stSig,
      isLiveTermView ? 0 : (t.steps?.length || 0),
      isLiveTermView ? '' : (lastStep ? `${lastStep.id || ''}:${lastStep.ts || ''}:${lastStep.title || ''}` : ''),
      t.liveScreen ? 1 : 0,
      isStationNativePTY(t.bay) ? 1 : 0,
      hasNativeTermScreen(t) ? 1 : 0,
      view,
      t.activeCheckpoint ? `${t.activeCheckpoint.id || ''}:${t.activeCheckpoint.prompt || ''}:${(t.activeCheckpoint.options || []).join('|')}` : '', t.tags?.join(',') || ''
    ]);
  }

  // Extensible Multi-Panel Registry (Built-in Core Panels + Future Plugin Panels)
  const CORE_PANEL_IDS = new Set(['tasks', 'focus', 'matrix', 'dashboard']);
  const PANEL_REGISTRY = [
    {
      id: 'tasks',
      canvasMode: 'focus',
      label: '任务',
      title: '任务收件箱与聚焦实况 (Ctrl+1)',
      group: 'core',
      hasTaskSidebar: true,
      icon: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="16" rx="2"/><path d="M8 10h8M8 14h5"/></svg>',
      badge: snap => {
        const cnt = (snap?.tasks || []).filter(t => t.st === 'needs_me' || t.st === 'paused' || t.st === 'review').length;
        return cnt > 0 ? { count: cnt, tone: 'warn' } : null;
      },
    },
    {
      id: 'matrix',
      canvasMode: 'matrix',
      label: '盯盘',
      title: '多智能体并排实时盯盘 (Ctrl+2)',
      group: 'core',
      hasTaskSidebar: true,
      icon: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="8" height="8" rx="1.5"/><rect x="13" y="3" width="8" height="8" rx="1.5"/><rect x="3" y="13" width="8" height="8" rx="1.5"/><rect x="13" y="13" width="8" height="8" rx="1.5"/></svg>',
      badge: snap => {
        const cnt = getMatrixTasks(snap).length;
        return cnt > 0 ? { count: cnt, tone: 'accent' } : null;
      },
    },
    {
      id: 'dashboard',
      canvasMode: 'dashboard',
      label: '看板',
      title: '任务统计、趋势与工位耗时看板 (Ctrl+3)',
      group: 'core',
      hasTaskSidebar: false,
      icon: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 3v18h18"/><rect x="7" y="12" width="3" height="6" rx="0.8"/><rect x="12" y="8" width="3" height="10" rx="0.8"/><rect x="17" y="5" width="3" height="13" rx="0.8"/></svg>',
      badge: () => null,
    },
  ];

  const SAFE_SVG_TAGS = new Set(['svg', 'g', 'path', 'circle', 'rect', 'line', 'polyline', 'polygon', 'ellipse']);
  const SAFE_SVG_ATTRS = new Set([
    'viewbox', 'width', 'height', 'fill', 'stroke', 'stroke-width', 'stroke-linecap', 'stroke-linejoin',
    'stroke-dasharray', 'stroke-opacity', 'fill-opacity', 'opacity', 'd', 'cx', 'cy', 'r', 'rx', 'ry',
    'x', 'y', 'x1', 'y1', 'x2', 'y2', 'points', 'transform'
  ]);
  function sanitizePanelIcon(raw) {
    const fallback = '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="M9 12h6M12 9v6"/></svg>';
    const s = String(raw || '').trim();
    if (!s) return fallback;
    if (/^<svg[\s>]/i.test(s) && typeof DOMParser === 'function') {
      try {
        const doc = new DOMParser().parseFromString(s, 'image/svg+xml');
        const root = doc.documentElement;
        if (!root || root.tagName.toLowerCase() !== 'svg' || doc.querySelector('parsererror')) return fallback;
        const cleanNode = node => {
          const tag = node.tagName.toLowerCase();
          if (!SAFE_SVG_TAGS.has(tag)) return '';
          const attrs = [];
          for (const attr of [...node.attributes]) {
            const name = attr.name.toLowerCase();
            if (!SAFE_SVG_ATTRS.has(name)) continue;
            const val = String(attr.value || '').trim();
            if (/javascript:|data:|expression\(|url\(/i.test(val)) continue;
            const outName = name === 'viewbox' ? 'viewBox' : name;
            attrs.push(`${outName}="${esc(val)}"`);
          }
          const children = [...node.children].map(cleanNode).join('');
          return `<${tag}${attrs.length ? ' ' + attrs.join(' ') : ''}>${children}</${tag}>`;
        };
        return cleanNode(root) || fallback;
      } catch {
        return fallback;
      }
    }
    return `<span style="font-size:14px;line-height:1">${esc(s.slice(0, 4))}</span>`;
  }

  function getActivePanel() {
    return PANEL_REGISTRY.find(p => p.id === ui.activePanel) || PANEL_REGISTRY[0];
  }

  function renderNavRail() {
    const coreHost = $('#navRailCore');
    const sepEl = $('#navRailPluginSep');
    const pluginHost = $('#navRailPlugins');
    if (!coreHost || !pluginHost) return;

    const stations = ui.snap?.stations || [];
    const readyCnt = stations.filter(s => s.ready).length;
    const dockDotCls = readyCnt > 0 ? 'ok' : (stations.length > 0 ? 'warn' : 'muted');

    const items = PANEL_REGISTRY.map(p => {
      let b = null;
      try { b = typeof p.badge === 'function' ? p.badge(ui.snap) : null; } catch {}
      const cnt = b && Number(b.count) > 0 ? Number(b.count) : 0;
      const tone = b?.tone === 'warn' ? 'warn' : '';
      return { p, cnt, tone };
    });

    const sig = [
      ui.activePanel,
      dockDotCls,
      readyCnt,
      stations.length,
      items.map(x => `${x.p.id}:${x.p.group}:${x.p.label}:${x.cnt}:${x.tone}`).join(','),
    ].join('|');
    if (sig === ui.lastNavRailSig) return;
    ui.lastNavRailSig = sig;

    const btnHTML = ({ p, cnt, tone }) => {
      const active = p.id === ui.activePanel;
      const badgeHTML = cnt > 0 ? `<span class="nav-rail-badge ${tone}">${cnt > 99 ? '99+' : cnt}</span>` : '';
      return `<button class="nav-rail-btn ${active ? 'active' : ''}" type="button" data-panel="${esc(p.id)}" title="${esc(p.title || p.label)}" aria-current="${active ? 'page' : 'false'}">
        <span class="nav-rail-ico-wrap">${p.icon}${badgeHTML}</span>
        <span class="nav-rail-lbl">${esc(p.label)}</span>
      </button>`;
    };

    const coreItems = items.filter(x => x.p.group === 'core');
    const pluginItems = items.filter(x => x.p.group !== 'core');
    coreHost.innerHTML = coreItems.map(btnHTML).join('');
    if (sepEl) sepEl.style.display = pluginItems.length ? '' : 'none';
    pluginHost.innerHTML = pluginItems.map(btnHTML).join('');

    const dockDot = $('#railDockDot');
    if (dockDot) dockDot.className = `nav-rail-dot ${dockDotCls}`;
    const dockBtn = $('#btnRailDock');
    if (dockBtn) dockBtn.title = `本地智能体工位（${readyCnt}/${stations.length} 在线）`;
  }

  function closeSidebarPopovers() {
    if (!ui.sortPanelOpen && !ui.filterPanelOpen) return;
    ui.sortPanelOpen = false;
    ui.filterPanelOpen = false;
    $('#sbSortPanel')?.classList.remove('open');
    $('#sbFilterPanel')?.classList.remove('open');
    const hasCustomSort = ui.sortBy !== 'default' || ui.sortDir !== 'desc';
    $('#btnSbSortToggle')?.classList.toggle('active', hasCustomSort);
    const activeCnt = [ui.timeFilter !== 'all', ui.prioFilter !== 'all', ui.reqFilter !== 'all', ui.catFilter !== 'all'].filter(Boolean).length;
    $('#btnSbFilterToggle')?.classList.toggle('active', activeCnt > 0);
    if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
  }

  function activatePanel(panelId) {
    const mapped = panelId === 'focus' ? 'tasks' : panelId;
    const panel = PANEL_REGISTRY.find(p => p.id === mapped) || PANEL_REGISTRY[0];
    if (!panel) return;
    closeMentionMenu();
    closeInlinePop();
    closeDateTimePicker();
    closeTermSlashMenu();
    hideMdHoverTip();
    if (ui.dockPreviewOpen) closeDockOverlay();
    saveDrafts();
    closeSidebarPopovers();
    ui.activePanel = panel.id;
    ui.canvasMode = panel.canvasMode || panel.id;
    if (panel.id !== 'tasks') notifyBackendFocusTask('', false);
    if (panel.id !== 'matrix') clearMatrixConnectors();
    if (panel.id === 'dashboard') {
      ui.lastDashSig = '';
      loadDashboardStats(Boolean(ui.dashStats));
    }
    try { panel.onActivate?.(ui.snap); } catch (err) { console.error(err); }
    renderAll(false);
  }

  window.starhelmPanels = {
    register(def) {
      if (!def || !def.id || !def.label) throw new Error('Panel requires id and label');
      const id = String(def.id).trim();
      if (!id || CORE_PANEL_IDS.has(id)) throw new Error(`Reserved panel id: ${id}`);
      const entry = {
        id,
        canvasMode: id,
        label: String(def.label).trim().slice(0, 4),
        title: String(def.title || def.label).trim(),
        group: 'plugin',
        hasTaskSidebar: Boolean(def.hasTaskSidebar),
        icon: sanitizePanelIcon(def.icon),
        badge: typeof def.badge === 'function' ? def.badge : null,
        render: typeof def.render === 'function' ? def.render : null,
        onActivate: typeof def.onActivate === 'function' ? def.onActivate : null,
      };
      const idx = PANEL_REGISTRY.findIndex(p => p.id === id);
      if (idx >= 0) PANEL_REGISTRY[idx] = entry;
      else PANEL_REGISTRY.push(entry);
      ui.lastNavRailSig = '';
      renderNavRail();
      if (ui.activePanel === id) renderAll(false);
      return id;
    },
    unregister(id) {
      if (!id || CORE_PANEL_IDS.has(id)) return false;
      const idx = PANEL_REGISTRY.findIndex(p => p.id === id);
      if (idx === -1) return false;
      PANEL_REGISTRY.splice(idx, 1);
      ui.lastNavRailSig = '';
      if (ui.activePanel === id) {
        activatePanel('tasks');
      } else {
        renderNavRail();
      }
      return true;
    },
    list() {
      return PANEL_REGISTRY.map(p => ({ id: p.id, label: p.label, group: p.group, hasTaskSidebar: p.hasTaskSidebar }));
    },
    activate(id) {
      activatePanel(id);
    },
  };

  function renderAll(isIncrementalRefresh) {
    if (!ui.snap) return;
    const { usedSlots, maxSlots, stations, sources, settings, inDnd, retentionDue } = ui.snap;
    $('#topSlotTxt').textContent = `${usedSlots}/${maxSlots}`;
    const pillHost = $('#topStatusPills');
    if (pillHost) {
      const allT = ui.snap.tasks || [];
      const firstCp = allT.find(t => t.st === 'needs_me' || t.st === 'paused');
      const cpCnt = allT.filter(t => t.st === 'needs_me' || t.st === 'paused').length;
      const firstRev = allT.find(t => t.st === 'review');
      const revCnt = allT.filter(t => t.st === 'review').length;
      const sig = `${cpCnt}:${firstCp?.id || ''}|${revCnt}:${firstRev?.id || ''}`;
      if (pillHost.dataset.sig !== sig) {
        pillHost.dataset.sig = sig;
        pillHost.innerHTML = [
          cpCnt ? `<button type="button" class="tb-stat-pill is-warn" data-jump-task="${esc(firstCp.id)}" title="有 ${cpCnt} 条任务需要你拍板（点击直达）"><i class="s-dot warn pulse"></i>${cpCnt} 卡点</button>` : '',
          revCnt ? `<button type="button" class="tb-stat-pill is-ok" data-jump-task="${esc(firstRev.id)}" title="有 ${revCnt} 条任务等待验收（点击直达）"><i class="s-dot ok"></i>${revCnt} 待验收</button>` : ''
        ].join('');
      }
    }
    renderNavRail();

    const curPanel = getActivePanel();
    const wsEl = $('#workspace');
    if (wsEl) wsEl.classList.toggle('no-task-sidebar', !curPanel.hasTaskSidebar);

    const readyCnt = (stations || []).filter(s => s.ready).length;
    const dockReadyHtml = `<i class="s-dot ${readyCnt ? 'ok' : 'warn'}" style="margin-right:6px"></i>${readyCnt}/${(stations||[]).length} 个工位在线 · 拖起或点选派发`;
    const dockReadyEl = $('#dockReadyTxt');
    if (dockReadyEl && dockReadyEl.dataset.sig !== dockReadyHtml) {
      dockReadyEl.dataset.sig = dockReadyHtml;
      dockReadyEl.innerHTML = dockReadyHtml;
    }

    // Bottom status bar source health (click any source indicator to jump directly to its Settings tab!)
    const srcHtml = (sources || []).map(src => {
      const dot = src.ready ? 'ok' : 'err';
      const ts = src.lastSuccessAt ? ` · 最近成功 ${new Date(src.lastSuccessAt).toTimeString().slice(0, 8)}` : '';
      const title = (src.detail || src.reason || '') + ts + '（点击打开配置）';
      const tab = src.id === 'dida365' ? 'dida' : src.id === 'yunxiao' ? 'yunxiao' : 'dingtalk';
      return `<button class="st-btn" data-open-stab="${tab}" title="${esc(title)}" style="display:inline-flex;align-items:center;gap:5px"><i class="s-dot ${dot}"></i>${esc(src.name)}</button>`;
    }).join('');
    const srcEl = $('#sbSourceStatus');
    if (srcEl && srcEl.dataset.sig !== srcHtml) {
      srcEl.dataset.sig = srcHtml;
      srcEl.innerHTML = srcHtml;
    }
    const isoMap = { hard_deny: '硬禁写入', prompt_gate: '卡点拦截', full_isolation: '完全隔离' };
    $('#sbIsoStatus').textContent = `写隔离：${isoMap[settings.isolationPolicy] || '硬禁写入'}`;
    $('#sbDndStatus').style.display = inDnd ? 'inline-flex' : 'none';
    const retBtn = $('#sbRetentionBtn');
    if (retentionDue > 0) {
      retBtn.style.display = 'inline-block';
      retBtn.textContent = `清理 ${retentionDue} 个过期目录`;
    } else {
      retBtn.style.display = 'none';
    }

    if (curPanel.hasTaskSidebar) {
      if (drag.active) ui.deferredSidebarRender = true;
      else renderSidebar();
    }

    if (curPanel.id === 'matrix') {
      ui.lastFocusSig = '';
      const mList = getMatrixTasks();
      const nextMSig = computeMatrixSig(mList);
      if (!isIncrementalRefresh || (nextMSig !== ui.lastMatrixSig || !$('#matrixWrap'))) {
        if (isIncrementalRefresh && ui.imeComposing) {
          ui.deferredRenderAll = true;
        } else {
          ui.lastMatrixSig = nextMSig;
          renderMatrix();
        }
      } else {
        mList.forEach(t => syncMatrixPaneInPlace(t));
      }
    } else if (curPanel.id === 'tasks') {
      ui.lastMatrixSig = '';
      clearMatrixConnectors();
      const cur = (ui.snap.tasks || []).find(x => x.id === ui.selectedId);
      const view = cur ? getTaskStreamView(cur) : '';
      const nextFocusSig = `${ui.canvasMode}|${ui.rawView}|${view}|${computeSelectedTaskSig(cur)}`;
      if (!isIncrementalRefresh || nextFocusSig !== ui.lastFocusSig) {
        if (isIncrementalRefresh && isInlineTextEditing()) {
          ui.deferredRenderAll = true;
        } else {
          ui.lastFocusSig = nextFocusSig;
          renderFocus();
        }
      } else if (cur && view === 'term' && $('#termScreenBody')) {
        syncFocusTerminalInPlace(cur, false);
      }
    } else if (curPanel.id === 'dashboard') {
      clearMatrixConnectors();
      ui.lastFocusSig = '';
      if (!isIncrementalRefresh || !$('#dashWrap')) {
        renderDashboard();
      }
      if (isIncrementalRefresh) {
        const elapsed = Date.now() - ui.dashLastFetchedAt;
        if (elapsed > 1500) {
          clearTimeout(ui.dashRefreshTimer);
          ui.dashRefreshTimer = 0;
          loadDashboardStats(true);
        } else if (!ui.dashRefreshTimer) {
          ui.dashRefreshTimer = setTimeout(() => {
            ui.dashRefreshTimer = 0;
            if (ui.activePanel === 'dashboard') loadDashboardStats(true);
          }, Math.max(120, 1520 - elapsed));
        }
      }
    } else {
      clearMatrixConnectors();
      ui.lastFocusSig = '';
      window.StarHelmPTY?.unmountAll();
      const stage = $('#mainStage');
      if (stage) {
        if (typeof curPanel.render === 'function') {
          try {
            curPanel.render(stage, ui.snap);
          } catch (err) {
            stage.innerHTML = `<div class="dash-wrap"><div class="dash-card"><div class="dash-empty">插件面板「${esc(curPanel.label)}」渲染异常：${esc(err?.message || err)}</div></div></div>`;
          }
        } else {
          stage.innerHTML = `<div class="dash-wrap"><div class="dash-card"><div class="dash-empty">插件面板「${esc(curPanel.label)}」尚未提供渲染内容</div></div></div>`;
        }
      }
    }
    // Refresh Settings modal status dots without clobbering unsaved fields or user typing
    if ($('#settingsModal').classList.contains('open') && !(document.activeElement && document.activeElement.closest('#settingsModal'))) {
      captureActiveSettingsTab();
      renderSettingsModal();
    }
    if (ui.dockPreviewOpen && !drag.active && $('#dockOverlay')?.classList.contains('open')) {
      const dockSig = computeDockOverlaySig();
      if (dockSig !== ui._lastDockOverlaySig) {
        ui._lastDockOverlaySig = dockSig;
        const prevSheetScroll = $('#dockOverlay .dock-sheet')?.scrollTop || 0;
        openDockOverlay([], true);
        const nextSheet = $('#dockOverlay .dock-sheet');
        if (nextSheet && prevSheetScroll > 0) nextSheet.scrollTop = prevSheetScroll;
      }
    } else {
      ui._lastDockOverlaySig = '';
    }
    if ($('#dispatchModal')?.classList.contains('open')) {
      const activeInDispatch = document.activeElement && document.activeElement.closest('#dispatchModal');
      const dispSig = computeDispatchModalSig();
      if (dispSig !== ui._lastDispatchModalSig && !(activeInDispatch && (activeInDispatch.id === 'pfRepo' || activeInDispatch.id === 'pfModel'))) {
        ui._lastDispatchModalSig = dispSig;
        renderDispatchModal();
      }
    } else {
      ui._lastDispatchModalSig = '';
    }
    if ($('#dingTalkReplyModal')?.classList.contains('open') && $('#dtPolishEngineSel')) {
      const engSel = $('#dtPolishEngineSel');
      if (document.activeElement !== engSel) {
        const curVal = engSel.value;
        const nextHtml = buildAIEngineOptionsHtml(ui.snap?.settings || {}, ui.snap?.stations || [], curVal, '默认 AI 引擎');
        if (engSel.dataset.sig !== nextHtml) {
          engSel.dataset.sig = nextHtml;
          engSel.innerHTML = nextHtml;
          engSel.value = [...engSel.options].some(o => o.value === curVal) ? curVal : '';
        }
      }
    } else if ($('#dtPolishEngineSel')) {
      delete $('#dtPolishEngineSel').dataset.sig;
    }
    if ($('#appendSubtaskModal')?.classList.contains('open')) {
      const target = (ui.snap?.tasks || []).find(x => x.id === ui.appendModal.targetId);
      if (!target || !isAppendableTask(target)) {
        closeModalLayer($('#appendSubtaskModal'));
        toast('目标任务状态已变化，已关闭追加弹窗');
      } else {
        renderAppendModalState();
      }
    }
    if ($('#removeSubtaskModal')?.classList.contains('open')) {
      const target = (ui.snap?.tasks || []).find(x => x.id === ui.removeModal.targetId);
      const stillHas = target && isAppendableTask(target) &&
        (target.subtasks || []).some(s => String(s.id || s.taskId || '') === ui.removeModal.subtaskId);
      if (!stillHas) {
        closeModalLayer($('#removeSubtaskModal'));
        toast('目标任务或子项状态已变化，已关闭移出弹窗');
      } else {
        syncRemoveSubtaskModalState(target);
      }
    }
  }

  function computeDockOverlaySig() {
    const selTask = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId && x.st === 'inbox');
    return [
      ui.snap?.usedSlots, ui.snap?.maxSlots, ui.selectedId, selTask ? `${selTask.st}:${selTask.title || ''}` : '',
      Array.isArray(ui.batchChecked) ? ui.batchChecked.length : 0,
      ...(ui.snap?.stations || []).map(s => `${s.id}:${s.ready ? 1 : 0}:${s.showInDock !== false ? 1 : 0}:${s.ver || ''}:${s.name || ''}:${s.role || ''}:${s.capabilityNote || s.effectivePath || ''}:${s.launchMode || ''}`),
      ...(ui.snap?.tasks || []).filter(x => x.st === 'running' || x.st === 'needs_me' || x.st === 'queued').map(x => `${x.id}:${x.bay}:${x.st}:${x.phase || ''}:${x.title || ''}`),
    ].join('|');
  }

  function computeDispatchModalSig() {
    return [
      ui.pfBay, ui.pfStrategy, (ui.pfOrder || []).join(','), ui.snap?.settings?.defaultWorkspace || '',
      ...(ui.snap?.settings?.repos || []).map(r => `${r.path || ''}:${r.isGit ? 1 : 0}`),
      ...(ui.snap?.stations || []).map(s => `${s.id}:${s.ready ? 1 : 0}:${s.ver || ''}:${s.name || ''}:${s.reason || ''}:${(s.availableModels || []).join(',')}`),
      ...(ui.pfOrder || []).map(tid => {
        const tk = (ui.snap?.tasks || []).find(x => x.id === tid);
        return `${tid}:${tk?.title || ''}:${tk?.sourceStatus || ''}:${(tk?.description || '').length}:${(tk?.attachments || []).map(a => a.id).join(',')}:${(tk?.sourceMedia || []).map(m => m.id).join(',')}`;
      }),
    ].join('|');
  }

  const _taskTimeMsCache = new Map();
  let _taskTimeMsCacheDay = '';
  function parseTaskTimeMs(str, fallbackIso) {
    const s = String(str || '').trim();
    const fbStr = String(fallbackIso || '');
    const now = new Date();
    const dayKey = `${now.getFullYear()}-${now.getMonth()}-${now.getDate()}`;
    if (dayKey !== _taskTimeMsCacheDay) {
      _taskTimeMsCache.clear();
      _taskTimeMsCacheDay = dayKey;
    }
    const cacheKey = `${s}\u0000${fbStr}`;
    const cached = _taskTimeMsCache.get(cacheKey);
    if (cached !== undefined) return cached;
    const dayMs = 86400000;
    let res = 0;
    if (s) {
      const mRel = s.match(/^(今日|今天|明日|明天|昨日|昨天)(?:\s*(\d{1,2}):(\d{2}))?/);
      if (mRel) {
        const d = new Date(now.getFullYear(), now.getMonth(), now.getDate(), Number(mRel[2] || 9), Number(mRel[3] || 0), 0, 0);
        if (mRel[1] === '明日' || mRel[1] === '明天') d.setTime(d.getTime() + dayMs);
        else if (mRel[1] === '昨日' || mRel[1] === '昨天') d.setTime(d.getTime() - dayMs);
        res = d.getTime();
      } else {
        const mFull = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2}))?/);
        if (mFull) {
          res = new Date(Number(mFull[1]), Number(mFull[2]) - 1, Number(mFull[3]), Number(mFull[4] || 0), Number(mFull[5] || 0), 0, 0).getTime();
        } else {
          const mShort = s.match(/^(\d{1,2})-(\d{1,2})(?:\s*(\d{1,2}):(\d{2}))?/);
          if (mShort) {
            let yr = now.getFullYear();
            const cand = new Date(yr, Number(mShort[1]) - 1, Number(mShort[2]), Number(mShort[3] || 0), Number(mShort[4] || 0), 0, 0);
            if (fbStr) {
              const fb = Date.parse(fbStr);
              if (!Number.isNaN(fb)) {
                const fbY = new Date(fb).getFullYear();
                if (Math.abs(fbY - yr) <= 1 && Math.abs(cand.getTime() - fb) > 180 * dayMs) {
                  cand.setFullYear(fbY);
                }
              }
            } else if (cand.getTime() - now.getTime() > dayMs) {
              cand.setFullYear(yr - 1);
            }
            res = cand.getTime();
          } else {
            const parsed = Date.parse(s);
            if (!Number.isNaN(parsed)) res = parsed;
          }
        }
      }
    }
    if (!res && fbStr) {
      const fb = Date.parse(fbStr);
      if (!Number.isNaN(fb)) res = fb;
    }
    if (_taskTimeMsCache.size > 1200) _taskTimeMsCache.clear();
    _taskTimeMsCache.set(cacheKey, res);
    return res;
  }

  function taskCreatedMs(t) {
    return parseTaskTimeMs(t.sourceCreatedAt, t.createdAt);
  }
  function taskDueMs(t) {
    return parseTaskTimeMs(t.due, '');
  }
  function taskCategoryText(t) {
    return String(t.dingTalkCat || t.sourceCategory || t.sourceProject || '').trim();
  }

  function getConnectedSourceKeys() {
    const tasks = ui.snap?.tasks || [];
    const srcs = ui.snap?.sources || [];
    const hasReady = id => srcs.some(s => s.id === id && s.ready);
    const hasTask = kind => tasks.some(t => t.source === kind);
    const defs = [
      { key: 'dingtalk_dida', label: '钉钉', show: hasReady('dingtalk_t3') || hasTask('dingtalk_dida') },
      { key: 'dida365',       label: '滴答', show: hasReady('dida365') || hasTask('dida365') },
      { key: 'yunxiao',       label: '云效', show: hasReady('yunxiao') || hasTask('yunxiao') },
      { key: 'local',         label: '本地', show: hasTask('local') },
    ];
    return defs.filter(d => d.show);
  }

  function renderSidebarSourcePills() {
    const host = $('#sbSrcPills');
    if (!host) return;
    const avail = getConnectedSourceKeys();
    if (ui.srcFilter !== 'all' && !avail.some(a => a.key === ui.srcFilter)) {
      ui.srcFilter = 'all';
    }
    const visTasks = (ui.snap?.tasks || []).filter(t => t.st !== 'archived' && (ui.showHistory || (t.st !== 'done' && t.st !== 'failed' && t.st !== 'cancelled')));
    const counts = { all: visTasks.length };
    visTasks.forEach(t => { counts[t.source] = (counts[t.source] || 0) + 1; });

    const sig = ui.srcFilter + '|' + (ui.showHistory ? 1 : 0) + '|' + counts.all + '|' + avail.map(a => `${a.key}:${counts[a.key] || 0}`).join(',');
    if (sig === ui.lastPillsSig) return;
    ui.lastPillsSig = sig;
    if (avail.length === 0) {
      host.innerHTML = '';
      return;
    }
    const items = [{ key: 'all', label: '全部' }, ...avail];
    host.innerHTML = items.map(it => {
      const cnt = counts[it.key] || 0;
      return `<button class="${ui.srcFilter === it.key ? 'active' : ''}" data-sf="${it.key}"><span>${it.label}</span><span class="sb-src-cnt">${cnt}</span></button>`;
    }).join('');
  }

  function isTaskDueOrOverdue(t, endOfToday) {
    if (!t || t.st === 'done' || t.st === 'cancelled' || t.st === 'archived') return false;
    const dMs = taskDueMs(t);
    return (dMs > 0 && dMs < endOfToday) || String(t.due || '').includes('今日');
  }

  function renderSidebarQuickPills() {
    const host = $('#sbQuickPills');
    if (!host) return;
    const now = new Date();
    const endOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() + 86400000;
    const tasks = (ui.snap?.tasks || []).filter(t => t.st !== 'archived' && (ui.srcFilter === 'all' || t.source === ui.srcFilter));
    let dueCnt = 0;
    let pinCnt = 0;
    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      if (isTaskDueOrOverdue(t, endOfToday)) dueCnt++;
      if (t.pinned) pinCnt++;
    }
    const sig = `${ui.quickDueOnly ? 1 : 0}|${ui.quickPinnedOnly ? 1 : 0}|${dueCnt}|${pinCnt}`;
    if (sig === ui.lastQuickPillsSig) return;
    ui.lastQuickPillsSig = sig;
    const dueBtn = host.querySelector('[data-quick-view="due"]');
    const pinBtn = host.querySelector('[data-quick-view="pinned"]');
    const dueCntEl = $('#sbQuickDueCnt');
    const pinCntEl = $('#sbQuickPinCnt');
    if (dueCntEl) dueCntEl.textContent = String(dueCnt);
    if (pinCntEl) pinCntEl.textContent = String(pinCnt);
    if (dueBtn) {
      dueBtn.classList.toggle('active', Boolean(ui.quickDueOnly));
      dueBtn.classList.toggle('has-items', dueCnt > 0);
    }
    if (pinBtn) {
      pinBtn.classList.toggle('active', Boolean(ui.quickPinnedOnly));
      pinBtn.classList.toggle('has-items', pinCnt > 0);
    }
  }

  function syncSidebarFilterOptions(allTasks) {
    const nonArchived = allTasks.filter(t => t.st !== 'archived');
    const scopeTasks = ui.srcFilter === 'all' ? nonArchived : nonArchived.filter(t => t.source === ui.srcFilter);
    const reqCounts = new Map();
    const catCounts = new Map();
    scopeTasks.forEach(t => {
      const r = String(t.sourceRequester || '').trim();
      if (r) reqCounts.set(r, (reqCounts.get(r) || 0) + 1);
      const c = taskCategoryText(t);
      if (c) catCounts.set(c, (catCounts.get(c) || 0) + 1);
    });
    const reqs = [...reqCounts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], 'zh-CN'));
    const cats = [...catCounts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], 'zh-CN'));
    if (ui.reqFilter !== 'all' && !reqCounts.has(ui.reqFilter)) ui.reqFilter = 'all';
    if (ui.catFilter !== 'all' && !catCounts.has(ui.catFilter)) ui.catFilter = 'all';

    const optSig = JSON.stringify([reqs, cats, ui.reqFilter, ui.catFilter]);
    if (optSig !== ui.lastFilterOptSig) {
      ui.lastFilterOptSig = optSig;
      const reqSel = $('#sbReqFilter');
      if (reqSel) {
        reqSel.innerHTML = `<option value="all">全部提出人 (${reqs.length})</option>` +
          reqs.map(([name, cnt]) => `<option value="${esc(name)}">${esc(name)} (${cnt})</option>`).join('');
        reqSel.value = ui.reqFilter;
      }
      const catSel = $('#sbCatFilter');
      if (catSel) {
        catSel.innerHTML = `<option value="all">全部类型 (${cats.length})</option>` +
          cats.map(([name, cnt]) => `<option value="${esc(name)}">${esc(name)} (${cnt})</option>`).join('');
        catSel.value = ui.catFilter;
      }
    }
    // Sync sort popover + filter panel states
    if ($('#sbTimeFilter')) $('#sbTimeFilter').value = ui.timeFilter;
    if ($('#sbPrioFilter')) $('#sbPrioFilter').value = ui.prioFilter;
    const dirBtn = $('#btnSbSortDir');
    if (dirBtn) dirBtn.textContent = ui.sortDir === 'asc' ? '↑ 升序' : '↓ 降序';
    $('#sbSortGrid')?.querySelectorAll('[data-sort-by]').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.sortBy === ui.sortBy);
    });
    const hasCustomSort = ui.sortBy !== 'default' || ui.sortDir !== 'desc';
    const sortDot = $('#sbSortDot');
    if (sortDot) sortDot.style.display = hasCustomSort ? 'block' : 'none';
    const sortToggleBtn = $('#btnSbSortToggle');
    if (sortToggleBtn) sortToggleBtn.classList.toggle('active', ui.sortPanelOpen || hasCustomSort);
    if ($('#sbSortPanel')) $('#sbSortPanel').classList.toggle('open', ui.sortPanelOpen);

    if ($('#sbShowArchived')) $('#sbShowArchived').checked = Boolean(ui.showArchived);
    const clrBtn = $('#btnClearSbSearch');
    if (clrBtn) clrBtn.style.display = ui.searchQuery ? 'inline-flex' : 'none';
    const activeCnt = [ui.timeFilter !== 'all', ui.prioFilter !== 'all', ui.reqFilter !== 'all', ui.catFilter !== 'all', ui.showArchived].filter(Boolean).length;
    const badge = $('#sbFilterBadge');
    const toggleBtn = $('#btnSbFilterToggle');
    if (badge) { badge.textContent = String(activeCnt); badge.style.display = activeCnt > 0 ? 'inline-flex' : 'none'; }
    if (toggleBtn) toggleBtn.classList.toggle('active', ui.filterPanelOpen || activeCnt > 0);
    if ($('#sbFilterPanel')) $('#sbFilterPanel').classList.toggle('open', ui.filterPanelOpen);
  }

  function matchSidebarFilter(t) {
    if (ui.srcFilter !== 'all' && t.source !== ui.srcFilter) return false;
    if (ui.quickPinnedOnly && !t.pinned) return false;
    if (ui.quickDueOnly) {
      const now = new Date();
      const endOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() + 86400000;
      if (!isTaskDueOrOverdue(t, endOfToday)) return false;
    }
    if (ui.catFilter !== 'all' && taskCategoryText(t) !== ui.catFilter) return false;
    if (ui.reqFilter !== 'all' && String(t.sourceRequester || '').trim() !== ui.reqFilter) return false;
    if (ui.prioFilter !== 'all') {
      const p = Number(t.priority || 0);
      const want = Number(ui.prioFilter);
      if (want === 5 && p < 4) return false;
      if (want === 3 && (p < 2 || p > 3)) return false;
      if (want === 1 && p !== 1) return false;
      if (want === 0 && p !== 0) return false;
    }
    if (ui.timeFilter !== 'all') {
      const now = new Date();
      const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
      const endOfToday = startOfToday + 86400000;
      const cMs = taskCreatedMs(t);
      const dMs = taskDueMs(t);
      const refMs = cMs || dMs;
      if (ui.timeFilter === 'today') {
        const isDueToday = String(t.due || '').includes('今日') || (dMs >= startOfToday && dMs < endOfToday);
        const isCreatedToday = String(t.sourceCreatedAt || '').includes('今日') || (cMs >= startOfToday && cMs < endOfToday);
        if (!isDueToday && !isCreatedToday) return false;
      } else if (ui.timeFilter === '3d') {
        if (!refMs || refMs < startOfToday - 2 * 86400000) return false;
      } else if (ui.timeFilter === '7d') {
        if (!refMs || refMs < startOfToday - 6 * 86400000) return false;
      } else if (ui.timeFilter === 'overdue') {
        if (!dMs || dMs >= endOfToday) return false;
      } else if (ui.timeFilter === 'has_due') {
        if (!String(t.due || '').trim()) return false;
      }
    }
    const q = ui.searchQuery.trim().toLowerCase();
    if (q) {
      const hay = [
        t.title, t.description, t.srcLbl, t.sourceRequester, t.sourceChannel,
        t.sourceAssignee, t.sourceProject, t.sourceCategory, t.sourceStatus,
        ...(t.tags || [])
      ].join(' ').toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  }

  function cleanLegacyWritebackText(raw) {
    return String(raw || '').replace(/#{1,6}\s*/g, '').replace(/\*\*([^*]+)\*\*/g, '$1').replace(/`([^`]+)`/g, '$1').replace(/\s{2,}/g, ' ');
  }

  function hasUnsentDraft(t) {
    if (!t || !t.id) return false;
    const tid = t.id;
    const keys = ['steer:', 'term:', 'cmt:', 'cp:', 'rw:'];
    for (const k of keys) {
      if (String(ui.drafts[k + tid] || '').trim()) return true;
    }
    const wb = ui.drafts['wb:' + tid];
    if (typeof wb === 'string' && wb.trim()) {
      const origRaw = String(t.wb || '').trim();
      const origClean = cleanLegacyWritebackText(t.wb || '').trim();
      if (wb.trim() !== origRaw && wb.trim() !== origClean) return true;
    }
    return false;
  }

  function sortSidebarTasks(list) {
    const dir = ui.sortDir === 'asc' ? 1 : -1;
    const tieBreak = (a, b) => {
      const ca = Date.parse(a.createdAt || '') || 0;
      const cb = Date.parse(b.createdAt || '') || 0;
      if (ca !== cb) return (ca - cb) * dir;
      return String(a.id || '').localeCompare(String(b.id || ''));
    };
    return [...list].sort((a, b) => {
      const pinDiff = (b.pinned ? 1 : 0) - (a.pinned ? 1 : 0);
      if (pinDiff !== 0) return pinDiff;
      if (ui.sortBy === 'priority') {
        const diff = (a.priority || 0) - (b.priority || 0);
        if (diff !== 0) return diff * dir;
        const cDiff = taskCreatedMs(b) - taskCreatedMs(a);
        return cDiff !== 0 ? cDiff : tieBreak(a, b);
      }
      if (ui.sortBy === 'time_created') {
        const ta = taskCreatedMs(a), tb = taskCreatedMs(b);
        if (ta !== tb) return (ta - tb) * dir;
        const pDiff = (b.priority || 0) - (a.priority || 0);
        return pDiff !== 0 ? pDiff : tieBreak(a, b);
      }
      if (ui.sortBy === 'time_due') {
        const da = taskDueMs(a), db = taskDueMs(b);
        if (da && !db) return -1;
        if (!da && db) return 1;
        if (da !== db) return (da - db) * dir;
        const pDiff = (b.priority || 0) - (a.priority || 0);
        return pDiff !== 0 ? pDiff : tieBreak(a, b);
      }
      if (ui.sortBy === 'requester') {
        const ra = String(a.sourceRequester || 'zzz').trim();
        const rb = String(b.sourceRequester || 'zzz').trim();
        if (ra === 'zzz' && rb !== 'zzz') return 1;
        if (rb === 'zzz' && ra !== 'zzz') return -1;
        const cmp = ra.localeCompare(rb, 'zh-CN');
        if (cmp !== 0) return cmp * dir;
        const cDiff = taskCreatedMs(b) - taskCreatedMs(a);
        return cDiff !== 0 ? cDiff : tieBreak(a, b);
      }
      if (ui.sortBy === 'title') {
        const cmp = String(a.title || '').localeCompare(String(b.title || ''), 'zh-CN') * dir;
        return cmp !== 0 ? cmp : tieBreak(a, b);
      }
      const pDiff = (a.priority || 0) - (b.priority || 0);
      if (pDiff !== 0) return pDiff * dir;
      const da = taskDueMs(a), db = taskDueMs(b);
      if (da && !db) return -1;
      if (!da && db) return 1;
      if (da !== db) return (da - db) * (dir === -1 ? 1 : -1);
      const cDiff = (taskCreatedMs(a) - taskCreatedMs(b)) * dir;
      return cDiff !== 0 ? cDiff : tieBreak(a, b);
    });
  }

  function isAppendableTask(t) {
    if (!t || t.parentBatchId) return false;
    return t.st === 'running' || t.st === 'queued' || t.st === 'needs_me' || t.st === 'paused' || t.st === 'review';
  }

  function isTerminalStatusOption(sid, sname) {
    const sidKey = String(sid || '').trim().toLowerCase();
    const snameKey = String(sname || '').trim().toLowerCase();
    return sidKey === 'done' || sidKey === 'completed' || sidKey === 'cancelled' || sidKey === 'abandoned'
      || snameKey === '已完成' || snameKey === '已修复' || snameKey === '开发完成'
      || snameKey === '已关闭' || snameKey === '已中止' || snameKey === '已取消'
      || snameKey === '暂不修复' || snameKey === '已放弃';
  }

  function sidebarTaskDigest(t) {
    // Omit rapidly churning step/phase text from structural digest so agent progress patches
    // [data-sub] in place instead of wiping and rebuilding #sbScroll.innerHTML on every update!
    const subSig = (t.subtasks || []).map(s => `${s.id}:${s.done ? 1 : 0}`).join(',');
    return [
      t.id, t.st, t.pinned ? 1 : 0, hasUnsentDraft(t) ? 1 : 0, t.title, t.source, t.srcLbl, t.sourceRequester, t.sourceChannel,
      t.sourceProject, t.sourceCategory, t.dingTalkCat, t.priority, t.due, t.sourceCreatedAt,
      t.bayName, t.stalled ? 1 : 0, t.writebackStatus, t.queueOrder, subSig
    ].join('\u001f');
  }

  function cleanSidebarStepTitle(steps, fallback) {
    if (Array.isArray(steps) && steps.length) {
      for (let i = steps.length - 1; i >= 0; i--) {
        const st = steps[i];
        const raw = String(st?.title || '').trim();
        if (!raw) continue;
        if (/^\[(?:附件已暂存|新增只读附件|系统|系统提示)\]/.test(raw)) continue;
        if (typeof isLegacySystemNotice === 'function' && isLegacySystemNotice(raw)) continue;
        // Never let transient Orca/desktop reconnect or reopen system notices mask the AI's actual summary/progress!
        if (st?.kind === 'SYSTEM' && /^(?:检测到 Orca 终端|检测到桌面端正在继续执行|Orca 终端画面|已重连 |启动失败：)/.test(raw)) continue;
        const plain = stripMdPlain(raw);
        if (plain) return plain;
      }
    }
    return fallback;
  }

  function taskFinishedMs(t) {
    const raw = t?.completedAt || t?.updatedAt || '';
    const ms = raw ? Date.parse(raw) : NaN;
    return Number.isFinite(ms) ? ms : 0;
  }

  function renderSidebar() {
    if (!ui.snap) return;
    const tasks = ui.snap.tasks || [];
    renderSidebarSourcePills();
    renderSidebarQuickPills();
    syncSidebarFilterOptions(tasks);

    const attn    = sortSidebarTasks(tasks.filter(t => (t.st === 'needs_me' || t.st === 'paused' || t.st === 'review') && matchSidebarFilter(t)));
    const active  = tasks.filter(t => (t.st === 'running' || t.st === 'queued') && matchSidebarFilter(t));
    const inbox   = sortSidebarTasks(tasks.filter(t => t.st === 'inbox' && matchSidebarFilter(t)));
    const history = sortSidebarTasks(tasks.filter(t => (t.st === 'done' || t.st === 'failed' || t.st === 'cancelled') && matchSidebarFilter(t)));
    const showArchSection = ui.showArchived || ui.searchQuery.trim() !== '';
    const archived = showArchSection ? sortSidebarTasks(tasks.filter(t => t.st === 'archived' && matchSidebarFilter(t))) : [];

    // Fingerprint guard: if periodic sync returned identical visible sidebar data & UI state, skip ALL DOM mutations!
    // Exclude ui.canvasMode and ui.selectedId from uiStructPart so clicking tasks or switching Tasks <-> Matrix <-> Dashboard
    // reuses existing DOM nodes via zero-reflow surgical .selected toggling instead of wiping #sbScroll.innerHTML.
    const uiStructPart = [
      ui.srcFilter, ui.catFilter, ui.timeFilter,
      ui.prioFilter, ui.reqFilter, ui.quickDueOnly ? 1 : 0, ui.quickPinnedOnly ? 1 : 0,
      ui.sortBy, ui.sortDir, ui.searchQuery,
      ui.showHistory ? 1 : 0, ui.showOlderHistory ? 1 : 0, ui.showArchived ? 1 : 0, ui.batchChecked.join(',')
    ].join('|');
    const uiStatePart = `${ui.canvasMode}|${ui.selectedId}|${uiStructPart}`;
    const listsDigest = [
      attn.map(sidebarTaskDigest).join('\n'),
      active.map(sidebarTaskDigest).join('\n'),
      history.map(sidebarTaskDigest).join('\n'),
      archived.map(sidebarTaskDigest).join('\n'),
      `dws:${ui.snap.settings?.dingTalkMode || 'native_dws'}:${ui.snap.dwsStatus?.ready ? 1 : 0}:${ui.snap.dwsStatus?.needsAuth ? 1 : 0}:${ui.snap.dwsStatus?.transientError ? 1 : 0}:${ui.snap.dwsStatus?.path ? 1 : 0}:${ui.dwsOnboardDismissed ? 1 : 0}:${ui.dwsInstalling ? 1 : 0}:${ui.dwsLoggingIn ? 1 : 0}`
    ].join('##');
    const inboxDigest = inbox.map(sidebarTaskDigest).join('\n');
    const corePart = uiStatePart + '||' + listsDigest;
    const structSig = uiStructPart + '||' + listsDigest + '##' + inboxDigest;
    const fullSig = corePart + '##' + inboxDigest;
    if (fullSig === ui.lastSidebarSig) return;

    // Zero-reflow surgical update: when sidebar row structure is unchanged, toggle .selected and patch
    // [data-sub] subtitles in place without wiping #sbScroll.innerHTML (prevents hover loss & paint jank).
    const sbWrapEl = $('#sbScroll');
    if (structSig === ui.lastSidebarStructSig && sbWrapEl?.querySelector('.row-item[data-select]')) {
      const wantSel = ui.canvasMode === 'focus' ? ui.selectedId : '';
      sbWrapEl.querySelectorAll('.row-item.selected').forEach(el => {
        if (el.dataset.select !== wantSel) el.classList.remove('selected');
      });
      if (wantSel) {
        sbWrapEl.querySelector(`.row-item[data-select="${CSS.escape(wantSel)}"]`)?.classList.add('selected');
      }
      for (const list of [attn, active]) {
        for (let i = 0; i < list.length; i++) {
          const t = list[i];
          const subEl = sbWrapEl.querySelector(`[data-sub="${CSS.escape(t.id)}"]`);
          if (!subEl) continue;
          const b = srcBadge(t);
          const nextSub = `${t.bayName || b.sub} · ${cleanSidebarStepTitle(t.steps, t.phase || ST_LBL[t.st] || t.st)}`;
          if (subEl.textContent !== nextSub) subEl.textContent = nextSub;
        }
      }
      ui.lastSidebarSig = fullSig;
      ui.lastSidebarCoreSig = corePart;
      if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
      return;
    }

    const nonArchTotal = tasks.filter(t => t.st !== 'archived').length;
    const totalMatched = attn.length + active.length + inbox.length + history.length;
    const sumEl = $('#sbFilterSummary');
    if (sumEl) {
      sumEl.textContent = totalMatched === nonArchTotal && !archived.length
        ? `共 ${nonArchTotal} 条任务`
        : `已筛出 ${totalMatched}${archived.length ? `+${archived.length}归档` : ''} / ${nonArchTotal} 条`;
    }

    const nowDate = new Date();
    const startOfToday = new Date(nowDate.getFullYear(), nowDate.getMonth(), nowDate.getDate()).getTime();
    const endOfToday = startOfToday + 86400000;
    const histCutoffMs = Date.now() - 7 * 86400000;

    const queuedList = active.filter(x => x.st === 'queued');
    const queuedIndexMap = new Map(queuedList.map((x, idx) => [x.id, idx]));
    const rowHTML = (t, animDelayMs) => {
      const sel = t.id === ui.selectedId && ui.canvasMode === 'focus' ? 'selected' : '';
      const chkIdx = ui.batchChecked.indexOf(t.id);
      const checked = chkIdx !== -1;
      const dotCls = t.st === 'needs_me' ? 'warn pulse' : t.st === 'paused' ? 'warn' : t.st === 'review' ? 'ok' : t.st === 'running' ? (t.stalled ? 'warn pulse' : 'run pulse') : t.st === 'failed' ? 'err' : 'muted';
      const rightTxt = t.st === 'needs_me' ? '卡点' : t.st === 'paused' ? '已暂停' : t.st === 'review' ? '待验收' : t.st === 'queued' ? '排队'
        : t.st === 'running' ? (t.stalled ? '停滞' : fmt(t.sec))
        : t.st === 'failed' ? '失败' : t.st === 'cancelled' ? '已取消' : t.st === 'archived' ? '已归档' : t.st === 'done' ? (t.writebackStatus === 'failed' ? '回写失败' : '完成')
        : (t.due || t.sourceCreatedAt || '');
      const b = srcBadge(t);
      const fallbackPhase = t.phase || ST_LBL[t.st] || t.st;
      const subTxt = t.st === 'inbox' ? b.sub : `${t.bayName || b.sub} · ${cleanSidebarStepTitle(t.steps, fallbackPhase)}`;
      const dMs = t.st === 'inbox' ? taskDueMs(t) : 0;
      const isOverdue = t.st === 'inbox' && dMs > 0 && dMs < startOfToday;
      const isToday = t.st === 'inbox' && !isOverdue && (String(rightTxt).includes('今日') || (dMs >= startOfToday && dMs < endOfToday));
      const lead = t.st === 'inbox'
        ? `<button class="chk-box ${checked ? 'on' : ''}" data-chk="${esc(t.id)}" title="勾选批量派发（支持 Shift 连选 / Ctrl 多选）">${checked ? chkIdx + 1 : ''}</button>`
        : `<i class="s-dot ${dotCls}"></i>`;
      const qIdx = t.st === 'queued' ? (queuedIndexMap.get(t.id) ?? -1) : -1;
      const qControls = qIdx !== -1 && queuedList.length > 1
        ? `<span style="display:inline-flex;gap:2px;margin-left:4px"><button class="sb-mini-act" data-qup="${esc(t.id)}" ${qIdx === 0 ? 'disabled' : ''} title="排队前移" style="padding:0 3px">↑</button><button class="sb-mini-act" data-qdn="${esc(t.id)}" ${qIdx === queuedList.length - 1 ? 'disabled' : ''} title="排队后移" style="padding:0 3px">↓</button></span>`
        : '';
      const prioCls = t.priority >= 4 ? 'p-hi' : t.priority >= 2 ? 'p-md' : t.priority === 1 ? 'p-lo' : '';
      const prioLbl = t.priority >= 4 ? '高优先级' : t.priority >= 2 ? '中优先级' : t.priority === 1 ? '低优先级' : '无优先级';
      const prioDot = t.st !== 'archived'
        ? `<button type="button" class="ri-prio-btn${prioCls ? '' : ' is-empty'}" data-quick-prio-btn="${esc(t.id)}" title="${prioLbl}（点击快捷修改优先级）"><i class="ri-prio-dot ${prioCls || 'p-none'}"></i></button>`
        : (prioCls ? `<i class="ri-prio-dot ${prioCls}" title="${prioLbl}"></i>` : '');
      const isUrgentCp = t.st === 'needs_me';
      const isFresh = ui.freshIds.has(t.id);
      const hasDraft = hasUnsentDraft(t);
      const delayStyle = isFresh && animDelayMs ? ` style="animation-delay:${animDelayMs}ms"` : '';
      const hoverActs = t.st !== 'archived' ? `
        <span class="ri-hover-acts">
          <button type="button" class="ri-hov-btn is-due" data-quick-due-btn="${esc(t.id)}" title="${t.due ? '快捷修改截止时间（当前：' + esc(t.due) + '）' : '快捷设置截止时间'}">${ICONS.calendar}</button>
          <button type="button" class="ri-hov-btn${t.pinned ? ' is-on' : ''}" data-pin-task="${esc(t.id)}" title="${t.pinned ? '取消置顶' : '置顶到最前'}">★</button>
          ${t.st === 'inbox' ? `<button type="button" class="ri-hov-btn is-run" data-quick-run="${esc(t.id)}" title="按默认工位与工作目录一键直跑 (Shift+Enter)">▶</button>` : ''}
        </span>` : '';
      const canAppendTo = isAppendableTask(t);
      const subCnt = Array.isArray(t.subtasks) ? t.subtasks.length : 0;
      const rightTimeHtml = t.st === 'inbox'
        ? (rightTxt
            ? `<button type="button" class="ri-time is-quick-due ${isOverdue ? 'is-overdue' : isToday ? 'is-today' : ''}" data-quick-due-btn="${esc(t.id)}" title="${isOverdue ? '已逾期：' + esc(rightTxt) + '（点击快捷修改）' : isToday ? '今日截止（点击快捷修改）' : esc(rightTxt) + '（点击快捷修改）'}">${isOverdue ? '逾期 ' : ''}${esc(rightTxt)}</button>`
            : `<button type="button" class="ri-time is-quick-due is-empty-due" data-quick-due-btn="${esc(t.id)}" title="点击快捷设置截止时间">设截止</button>`)
        : (rightTxt
            ? `<span class="ri-time ${isOverdue ? 'is-overdue' : isToday ? 'is-today' : ''}" title="${isOverdue ? '已逾期：' + esc(rightTxt) : isToday ? '今日截止' : esc(rightTxt)}" ${t.st === 'running' ? `data-tm="${esc(t.id)}"` : ''} style="${t.st === 'needs_me' || t.stalled ? 'color:var(--warn)' : t.st === 'review' ? 'color:var(--ok)' : (t.st === 'failed' || t.writebackStatus === 'failed') ? 'color:var(--danger)' : ''}">${isOverdue ? '逾期 ' : ''}${esc(rightTxt)}${qControls}</span>`
            : '');
      return `
        <div class="row-item ${sel} ${checked ? 'is-checked' : ''} ${t.pinned ? 'is-pinned' : ''} ${isUrgentCp ? 'is-urgent-cp' : ''} ${t.st === 'archived' ? 'is-archived' : ''} ${isFresh ? 'is-fresh' : ''}"${delayStyle} ${t.st === 'inbox' ? `data-drag="${esc(t.id)}"` : ''} ${canAppendTo ? `data-append-target="${esc(t.id)}"` : ''} data-select="${esc(t.id)}">
          <div class="ri-top">
            <div class="ri-left">${lead}<span class="ri-title" title="${esc(t.title)}">${t.pinned ? '<span class="ri-pin-ico" title="已置顶">★ </span>' : ''}${esc(t.title)}</span>${subCnt > 0 ? `<span class="ri-sub-cnt" title="当前执行清单含 ${subCnt} 项">×${subCnt}</span>` : ''}</div>
            <span class="ri-top-r">${hasDraft ? '<span class="ri-draft-tag" title="有未发送的草稿">草稿</span>' : ''}${hoverActs}</span>
          </div>
          <div class="ri-meta">
            <span class="ri-meta-l">${prioDot}<span class="ri-src-pill ${b.cls}">${b.tag}</span><span class="ri-sub" data-sub="${esc(t.id)}">${esc(subTxt)}</span></span>
            ${rightTimeHtml}
          </div>
          ${canAppendTo ? `<div class="ri-append-badge">＋ 松手追加到此会话</div>` : ''}
        </div>`;
    };

    // Surgical fly-in insertion: when ONLY new inbox tasks arrived (existing rows unchanged), insert ONLY the new nodes with FLIP slide + fly-in!
    const inboxGroup = $('#sbInboxGroup');
    const prevIds = ui.lastSidebarInboxIds || [];
    const prevSet = new Set(prevIds);
    const nextIds = inbox.map(t => t.id);
    const nextSet = new Set(nextIds);
    const addedTasks = inbox.filter(t => !prevSet.has(t.id));
    const existingPreserved = prevIds.length > 0 && addedTasks.length > 0
      && nextIds.length === prevIds.length + addedTasks.length
      && prevIds.every(id => nextSet.has(id));

    if (inboxGroup && corePart === ui.lastSidebarCoreSig && existingPreserved) {
      const existingRows = [...inboxGroup.querySelectorAll('.row-item[data-select]')];
      const existingById = new Map(existingRows.map(el => [el.dataset.select, el]));
      const allExistingInDom = prevIds.every(id => existingById.has(id));
      if (allExistingInDom) {
        const beforeRects = new Map();
        existingRows.forEach(el => beforeRects.set(el, el.getBoundingClientRect().top));

        const emptyHint = inboxGroup.querySelector('[data-inbox-empty]');
        if (emptyHint) emptyHint.remove();
        const cntEl = $('#sbInboxCnt');
        if (cntEl) cntEl.textContent = String(inbox.length);

        let stagger = 0;
        const insertedFreshNodes = [];
        inbox.forEach((t, idx) => {
          if (prevSet.has(t.id)) return;
          const tmp = document.createElement('div');
          tmp.innerHTML = rowHTML(t, stagger * 70).trim();
          const node = tmp.firstElementChild;
          if (node) {
            node.classList.add('is-fresh');
            if (stagger > 0 && !node.style.animationDelay) node.style.animationDelay = `${stagger * 70}ms`;
            insertedFreshNodes.push(node);
          }
          stagger++;
          let refNode = null;
          for (let j = idx + 1; j < inbox.length; j++) {
            const cand = existingById.get(inbox[j].id);
            if (cand) { refNode = cand; break; }
          }
          if (refNode) inboxGroup.insertBefore(node, refNode);
          else inboxGroup.appendChild(node);
          existingById.set(t.id, node);
        });
        ui.freshIds.clear();
        if (insertedFreshNodes.length) {
          setTimeout(() => {
            insertedFreshNodes.forEach(n => { n.classList.remove('is-fresh'); n.style.animationDelay = ''; });
          }, 1400);
        }

        // Smooth FLIP slide-down using interrupt-safe WAAPI (only when motion=full; avoids single-rAF snap & timer races)
        if ((document.documentElement.dataset.motion || 'full') === 'full') {
          const deltas = [];
          existingRows.forEach(el => {
            const oldTop = beforeRects.get(el);
            const dy = oldTop - el.getBoundingClientRect().top;
            if (Math.abs(dy) > 1) deltas.push([el, dy]);
          });
          deltas.forEach(([el, dy]) => {
            if (typeof el.animate === 'function') {
              el.animate(
                [{ transform: `translate3d(0, ${dy}px, 0)` }, { transform: 'translate3d(0, 0, 0)' }],
                { duration: 300, easing: 'cubic-bezier(0.22, 1, 0.36, 1)' }
              );
            }
          });
        }

        ui.lastSidebarSig = fullSig;
        ui.lastSidebarStructSig = structSig;
        ui.lastSidebarCoreSig = corePart;
        ui.lastSidebarInboxIds = nextIds;
        if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
        return;
      }
    }

    ui.lastSidebarSig = fullSig;
    ui.lastSidebarStructSig = structSig;
    ui.lastSidebarCoreSig = corePart;
    ui.lastSidebarInboxIds = nextIds;

    const allChecked = inbox.length > 0 && inbox.every(t => ui.batchChecked.includes(t.id));
    $('#sbScroll').classList.toggle('has-batch', ui.batchChecked.length > 0);
    const dwsSt = ui.snap?.dwsStatus || null;
    const needDwsSetup = (ui.snap?.settings?.dingTalkMode || 'native_dws') === 'native_dws'
      && dwsSt && !dwsSt.checking && !dwsSt.ready && !dwsSt.transientError
      && (!dwsSt.path || dwsSt.needsAuth) && !ui.dwsOnboardDismissed;
    const dwsBannerHTML = needDwsSetup ? `
      <div id="dtOnboardBanner" style="margin:2px 2px 8px;padding:9px 10px;border-radius:10px;background:color-mix(in srgb,var(--accent) 12%,var(--surf-card));border:1px solid color-mix(in srgb,var(--accent) 32%,var(--line));display:flex;flex-direction:column;gap:6px">
        <div style="display:flex;justify-content:space-between;align-items:center;gap:6px">
          <strong style="font-size:12px;color:var(--text-1)">${dwsSt.path ? '钉钉尚未扫码授权' : '首次使用 · 需安装钉钉组件'}</strong>
          <button class="icon-btn" type="button" id="btnDismissDwsBanner" style="width:18px;height:18px;font-size:10px" title="稍后在设置里配置">✕</button>
        </div>
        <div style="font-size:11px;color:var(--text-2);line-height:1.45">${dwsSt.path ? '点击下方打开浏览器扫码授权钉钉，完成后立即自动收消息建待办。' : '当前电脑尚未安装 dws 组件，点击下方自动下载安装并触发扫码登录。'}</div>
        <div style="display:flex;gap:6px">
          ${dwsSt.path
            ? `<button class="btn primary" type="button" id="btnQuickLoginDWS" ${ui.dwsLoggingIn ? 'disabled' : ''} style="flex:1;height:26px;font-size:11.5px;justify-content:center;text-align:center">${ui.dwsLoggingIn ? '等待浏览器扫码...' : '去扫码登录钉钉'}</button>`
            : `<button class="btn primary" type="button" id="btnQuickInstallLoginDWS" ${ui.dwsInstalling ? 'disabled' : ''} style="flex:1;height:26px;font-size:11.5px;justify-content:center;text-align:center">${ui.dwsInstalling ? '正在下载安装...' : '一键安装并扫码'}</button>`}
          <button class="btn" type="button" data-open-stab="dingtalk" style="height:26px;padding:0 8px;font-size:11px">设置</button>
        </div>
      </div>` : '';
    const recentHistory = [];
    const olderHistory = [];
    for (const t of history) {
      if (t.writebackStatus === 'failed' || t.writebackStatus === 'pending') {
        recentHistory.push(t);
      } else {
        const fm = taskFinishedMs(t);
        if (!fm || fm >= histCutoffMs) recentHistory.push(t);
        else olderHistory.push(t);
      }
    }
    const shownHistory = ui.showOlderHistory ? history : recentHistory;
    const archivableHistCnt = history.filter(t => !(t.st === 'done' && (t.writebackStatus === 'pending' || t.writebackStatus === 'failed'))).length;
    const hasAnyFilter = Boolean(ui.searchQuery.trim() || ui.timeFilter !== 'all' || ui.prioFilter !== 'all' || ui.reqFilter !== 'all' || ui.catFilter !== 'all' || ui.srcFilter !== 'all' || ui.showArchived || ui.quickDueOnly || ui.quickPinnedOnly);
    const activeFilterStrip = hasAnyFilter ? `
      <div class="sb-active-filter-bar">
        <span>已筛选：${totalMatched}${archived.length ? ` + ${archived.length} 归档` : ''} 条</span>
        <button class="sb-mini-act" id="btnSbQuickReset" type="button">重置筛选</button>
      </div>` : '';

    const sbScrollEl = $('#sbScroll');
    const prevScrollTop = sbScrollEl ? sbScrollEl.scrollTop : 0;
    let freshStagger = 0;
    sbScrollEl.innerHTML = `
      ${dwsBannerHTML}
      ${activeFilterStrip}
      ${attn.length ? `<div class="sb-group"><div class="sb-group-hd"><span class="sb-group-hd-l">需要你确认 <span class="sb-cnt">${attn.length}</span></span></div>${attn.map(t => rowHTML(t, 0)).join('')}</div>` : ''}
      ${active.length ? `<div class="sb-group"><div class="sb-group-hd"><span class="sb-group-hd-l">执行与排队 <span class="sb-cnt">${active.length}</span></span></div>${active.map(t => rowHTML(t, 0)).join('')}</div>` : ''}
      <div class="sb-group" id="sbInboxGroup">
        <div class="sb-group-hd">
          <span class="sb-group-hd-l">待派发 <span class="sb-cnt" id="sbInboxCnt">${inbox.length}</span></span>
          ${inbox.length > 1 ? `<button class="sb-mini-act" id="btnSelectAllInbox">${allChecked ? '取消多选' : '全选打包'}</button>` : ''}
        </div>
        ${inbox.length ? inbox.map(t => rowHTML(t, ui.freshIds.has(t.id) ? (freshStagger++) * 70 : 0)).join('') : `<div data-inbox-empty="1" style="padding:5px 10px;font-size:11.5px;color:var(--text-3)">收件箱已清空（点顶部 + 可新建临时任务）</div>`}
      </div>
      ${history.length ? `
        <div class="sb-group">
          <div class="sb-group-hd">
            <span class="sb-group-hd-l">已完成与异常 <span class="sb-cnt">${history.length}</span></span>
            <div style="display:flex;align-items:center;gap:4px">
              ${archivableHistCnt > 0 ? `<button class="sb-mini-act" id="btnArchiveAllHistory" title="一键归档全部已完成/异常记录（保留回写失败项）">归档全部</button>` : ''}
              <button class="sb-mini-act" id="btnToggleHistory">${ui.showHistory ? '收起' : '展开'}</button>
            </div>
          </div>
          ${ui.showHistory ? (
            shownHistory.map(t => rowHTML(t, 0)).join('') +
            (olderHistory.length > 0
              ? `<button type="button" class="sb-hist-more" id="btnShowOlderHistory">${ui.showOlderHistory ? '仅显示近 7 天' : `显示 7 天前更早记录 (${olderHistory.length})`}</button>`
              : '')
          ) : ''}
        </div>` : ''}
      ${archived.length ? `
        <div class="sb-group">
          <div class="sb-group-hd">
            <span class="sb-group-hd-l">已归档 <span class="sb-cnt">${archived.length}</span></span>
            <span style="font-size:10.5px;color:var(--text-3)">右键可恢复</span>
          </div>
          ${archived.map(t => rowHTML(t, 0)).join('')}
        </div>` : ''}`;
    if (sbScrollEl && prevScrollTop > 0) sbScrollEl.scrollTop = prevScrollTop;

    const host = $('#batchPillHost');
    if (ui.batchChecked.length >= 2) {
      host.innerHTML = `
        <div class="batch-drag-bar" data-drag-batch="1" title="按住向右拖起，进入工位坞并补充说明">
          <div class="batch-drag-top">
            <strong><span class="batch-cnt">${ui.batchChecked.length}</span><span>已选 · 拖起派发</span></strong>
            <button class="icon-btn" id="btnClearBatch" style="width:20px;height:20px;font-size:10.5px" title="取消多选">✕</button>
          </div>
          <div class="batch-drag-acts">
            <button class="btn primary" id="btnOpenBatchNow">派发</button>
            <button class="btn" id="btnBatchDue" title="批量修改所选任务的截止时间">截止时间</button>
            <button class="btn" id="btnBatchPrio" title="批量设置所选任务的优先级">优先级</button>
          </div>
        </div>`;
    } else {
      host.innerHTML = '';
    }
    if (ui.freshIds.size > 0) {
      const renderedFresh = [...ui.freshIds];
      ui.freshIds.clear();
      setTimeout(() => {
        renderedFresh.forEach(id => {
          const el = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(id)}"]`);
          if (el) { el.classList.remove('is-fresh'); el.style.animationDelay = ''; }
        });
      }, 1400);
    }
    if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
  }

  const STEP_KIND_ZH = {
    THINK: '思考',
    TOOL: '工具',
    CMD: '命令',
    EDIT: '修改',
    OUT: '输出',
    SYSTEM: '系统',
    USER: '追问',
  };

  function stepKindClass(kind) {
    const k = String(kind || '').toUpperCase();
    if (k === 'TOOL') return 'is-tool';
    if (k === 'CMD') return 'is-cmd';
    if (k === 'EDIT') return 'is-edit';
    if (k === 'THINK') return 'is-think';
    if (k === 'OUT') return 'is-out';
    if (k === 'USER') return 'is-user';
    return 'is-sys';
  }

  const NATIVE_PTY_STATIONS = new Set(['claude', 'codex', 'agy', 'cursor', 'deepseek_harness']);

  function isStationNativePTY(bay) {
    if (!bay || !NATIVE_PTY_STATIONS.has(bay)) return false;
    const ov = ui.snap?.settings?.stationOverrides?.[bay] || {};
    const st = (ui.snap?.stations || []).find(s => s.id === bay);
    const lm = String(ov.launchMode || st?.launchMode || '').trim().toLowerCase();
    if (bay === 'codex') {
      return lm === '' || lm === 'pty' || lm === 'desktop' || lm === 'cli';
    }
    return lm === '' || lm === 'pty';
  }

  function hasNativeTermScreen(t) {
    if (!t) return false;
    if (isStationNativePTY(t.bay) && t.st !== 'inbox') return true;
    const isOrcaChat = t.bay === 'orca' && String(t.sessionId || '').startsWith('orca_session_id:');
    if (t.bay === 'orca' && !isOrcaChat && t.st !== 'inbox') return true;
    return Boolean(String(t.liveScreen || '').trim());
  }

  function getTaskStreamView(t) {
    if (!t) return ui.rawView ? 'raw' : 'steps';
    const override = ui.streamViewByTask[t.id];
    if (override) {
      if (override === 'term' && !hasNativeTermScreen(t)) return ui.rawView ? 'raw' : 'steps';
      return override;
    }
    if (ui.rawView) return 'raw';
    if (hasNativeTermScreen(t)) return 'term';
    return 'steps';
  }

  const TERM_SLASH_COMMANDS = [
    { cmd: '/help',        desc: '查看所有可用命令与快捷键说明' },
    { cmd: '/skills',      desc: '浏览和管理 Agent 技能（Skills）' },
    { cmd: '/compact',     desc: '压缩当前会话上下文，释放 Token 空间' },
    { cmd: '/clear',       desc: '清空当前对话上下文并开始新话题' },
    { cmd: '/model',       desc: '切换当前会话模型与推理强度' },
    { cmd: '/cs',          desc: '在代码库中快速搜索符号、类与文件' },
    { cmd: '/plan',        desc: '进入分步规划模式，先出方案再动手' },
    { cmd: '/review',      desc: '对当前代码改动执行严格代码审查' },
    { cmd: '/status',      desc: '查看当前会话状态、上下文占比与配额' },
    { cmd: '/mcp',         desc: '查看与管理当前挂载的 MCP 工具服务' },
    { cmd: '/resume',      desc: '列出并恢复历史会话记录' },
    { cmd: '/cost',        desc: '统计本次会话的 Token 与费用消耗' },
    { cmd: '/init',        desc: '初始化或生成项目级规则说明文件' },
    { cmd: '/permissions', desc: '查看或调整终端与工具审批权限策略' },
    { cmd: '/doctor',      desc: '诊断当前 CLI 运行环境与配置问题' },
    { cmd: '/goal',        desc: '设定持续推进直至彻底达成的长期目标' },
    { cmd: '/learn',       desc: '把本次排错经验或规范沉淀为持久规则' },
  ];

  function isPowerlineStatusLine(line) {
    const s = stripAnsiPlain(line);
    if (/[\uE0B0-\uE0B7]/.test(s)) return true;
    if (s.length <= 160 && /(?:剩余\s*[│|]|重置:|\/\d+(?:\.\d+)?[KM]\s*\(\d+(?:\.\d+)?%\))/.test(s)) return true;
    return false;
  }

  function isTermHintOrModeLine(line) {
    const s = stripAnsiPlain(line).trim();
    if (!s || s.length > 120) return false;
    // Never peel interactive TUI modal keyboard footers (/mcp, /model, /resume) out of mainLines!
    if (isTuiKeyboardFooter(s)) return false;
    const low = s.toLowerCase();
    if (low.includes('esc to cancel') || low.includes('esc to interrupt') || low.includes('? for shortcuts') || low.includes('ctrl+c to') || low.includes('bypass permissions') || low.includes('shift+tab')) return true;
    if (/^(?:auto|plan|default|request-review|ask|accept edits)\s*·/i.test(s)) return true;
    if (/subagent\(s\)/i.test(s) && !/^[\s│|]*●\s*Agent\(/i.test(s)) return true;
    return false;
  }

  function isTermActivityLine(line) {
    const s = stripAnsiPlain(line).trim();
    if (!s || s.length > 120 || /。/.test(s)) return false;
    if (/^[└╰│|]?\s*tip:/i.test(s)) return true;
    // Exclude Markdown bullets (`•`, `*`) and colons (`:`) from spinner glyphs so real list items are never peeled out!
    if (/^[\s│|]*[●○·✶✻✽✢✳◐◑◒◓⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏\u2800-\u28FF]+\s*(?:working|thinking|reading|writing|running|searching|analyzing|planning|messaging|calling|invoking|executing|fetching|generating|connecting)\b/i.test(s)) return true;
    if (/^[\s│|]*[●○·✶✻✽✢✳◐◑◒◓⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏\u2800-\u28FF]+\s+\S.{0,80}\((?:\d+h\s*)?(?:\d+m\s*)?\d+s\b/i.test(s)) return true;
    if (/^(?:working|thinking|reading file|writing file|running|calling mcp tool|calling tool|generating)\s*(?:·|\.{2,}|…)/i.test(s)) return true;
    if (/^[\s│|]*●\s*Agent\(/i.test(s) || /^>\s*\|\s*●\s*Agent\(/i.test(s)) return true;
    if (/^[●○]\s*(?:\[\d{2}:\d{2}:\d{2}\]\s*)?(?:\d+m\s*)?\d+s\s+timer\s+running\b/i.test(s)) return true;
    return false;
  }

  function isTermFooterLine(line) {
    return isPowerlineStatusLine(line) || isTermHintOrModeLine(line) || isTermActivityLine(line);
  }

  function isTermRuleLine(line) {
    const s = stripAnsiPlain(line).trim();
    return s.length >= 6 && /^[-─━═_]+$/.test(s);
  }
  function isFullWidthTermRuleLine(line) {
    const s = stripAnsiPlain(line).trim();
    return s.length >= 20 && /^[─━═]+$/.test(s);
  }

  function classifyPowerlinePill(txt) {
    const s = txt.trim();
    if (/(?:\/\d+(?:\.\d+)?[KM]|\(\d+(?:\.\d+)?%\)|>200k|💾)/i.test(s)) return 'is-ctx';
    if (/(?:📅|\d+d\s+\d+h|\d+d\b)/.test(s)) return 'is-q2';
    if (/(?:⏳|剩余|重置:)/.test(s)) return 'is-q1';
    return 'is-model';
  }

  function extractPowerlinePills(lines) {
    const rawPills = [];
    for (const rawLn of lines) {
      const ln = stripAnsiPlain(rawLn);
      // Extract explicit \uE0B6 ... \uE0B4 pill segments first
      const segs = [];
      const re = /[\uE0B6\uE0B2]([^\uE0B4\uE0B0\uE0B6\uE0B2]+)[\uE0B4\uE0B0]/g;
      let m;
      while ((m = re.exec(ln)) !== null) {
        const clean = m[1].replace(/[\uE0B0-\uE0B7]/g, '').trim();
        if (clean) segs.push(clean);
      }
      if (segs.length) {
        segs.forEach(t => rawPills.push({ text: t, cls: classifyPowerlinePill(t) }));
      } else {
        const stripped = ln.replace(/[\uE0B0-\uE0B7]/g, '').trim();
        if (stripped) {
          stripped.split(/\s{3,}/).map(x => x.trim()).filter(Boolean).forEach(t => {
            rawPills.push({ text: t, cls: classifyPowerlinePill(t) });
          });
        }
      }
    }
    if (!rawPills.length) return [];
    // Organize into clean 2-row native layout: Row 1 = [model, ctx], Row 2 = [q1, q2]
    const row1 = [];
    const row2 = [];
    for (const p of rawPills) {
      if (p.cls === 'is-model' || p.cls === 'is-ctx') row1.push(p);
      else row2.push(p);
    }
    const rows = [];
    if (row1.length) rows.push(row1);
    if (row2.length) rows.push(row2);
    return rows;
  }

  function applyAnsiSafeBackspaces(ln) {
    // Tokenize ANSI escapes vs Unicode code points in strictly O(N) time (no O(N^2) Array.splice).
    const tokRe = /\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-9:;<=>?]*[ -/]*[@-~]|\x1b[()#%][A-Za-z0-9]|\x1b[=>M78c]|./gu;
    const out = [];
    const visIndices = [];
    let m;
    while ((m = tokRe.exec(ln)) !== null) {
      const tk = m[0];
      if (tk === '\b') {
        if (visIndices.length) out[visIndices.pop()] = '';
      } else {
        const idx = out.length;
        out.push(tk);
        if (tk.charCodeAt(0) !== 0x1b) visIndices.push(idx);
      }
    }
    return out.join('');
  }

  function collapseTerminalCR(screen) {
    const normalized = String(screen || '').replace(/\r\n/g, '\n');
    const lines = normalized.split('\n');
    for (let i = 0; i < lines.length; i++) {
      let ln = lines[i];
      if (ln.includes('\r')) {
        // Keep the final non-empty CR progress-bar frame (stripping \x1b[2K / \x1b[0?K erase-in-line codes)
        // so ANSI SGR codes, emojis, and shorter final frames never corrupt or leave stale suffix garbage.
        const segs = ln.split('\r');
        let last = '';
        for (const seg of segs) {
          const cleaned = seg.replace(/\x1b\[[0-2]?K/g, '');
          if (stripAnsiPlain(cleaned).trim() !== '') last = cleaned;
        }
        ln = last;
      }
      if (ln.includes('\b')) {
        ln = applyAnsiSafeBackspaces(ln);
      }
      // Strip stray non-printable C0 controls while preserving \t, \x07 (OSC BEL terminator), and \x1b (ESC)
      // Also strip orphan trailing ConPTY powerline caps (e.g. "▸ Thought ...    \uE0B4") without touching pure powerline status bars
      let cleanedLn = ln.replace(/[\x00-\x06\x08\x0B\x0C\x0E-\x1A\x1C-\x1F\x7F]/g, '');
      if (/\s{6,}[\uE0B0-\uE0B7]+\s*$/.test(cleanedLn) && !/^\s*[\uE0B0-\uE0B7]/.test(stripAnsiPlain(cleanedLn))) {
        cleanedLn = cleanedLn.replace(/\s{6,}[\uE0B0-\uE0B7]+\s*$/, '');
      }
      lines[i] = cleanedLn;
    }
    return lines;
  }

  function parseNativeTermDock(screen) {
    const rawLines = collapseTerminalCR(screen);
    while (rawLines.length && !stripAnsiPlain(rawLines[rawLines.length - 1]).trim()) rawLines.pop();

    const pillLines = [];
    const hintLines = [];
    const activityLines = [];

    // Phase 1: peel bottom Powerline statusline pills & hint/mode lines below the prompt box
    while (rawLines.length) {
      const tr = stripAnsiPlain(rawLines[rawLines.length - 1]).trim();
      if (!tr) { rawLines.pop(); continue; }
      if (isPowerlineStatusLine(tr)) { pillLines.unshift(rawLines.pop()); continue; }
      if (isTermActivityLine(tr)) { activityLines.unshift(tr); rawLines.pop(); continue; }
      if (isTermHintOrModeLine(tr)) { hintLines.unshift(stripAnsiPlain(rawLines.pop()).trim()); continue; }
      break;
    }

    // Phase 2: peel bottom hairline divider + CLI live input box (empty `>` OR unsent multi-line draft
    // enclosed between two full-width horizontal rules directly above the status bar) + top hairline divider
    let peeledPromptBox = false;
    if (pillLines.length || hintLines.length || rawLines.length) {
      let idx = rawLines.length - 1;
      while (idx >= 0 && !stripAnsiPlain(rawLines[idx]).trim()) idx--;
      if (idx >= 0 && isTermRuleLine(rawLines[idx])) {
        // Check for rule + empty '>' + rule pattern first
        let pIdx = idx - 1;
        while (pIdx >= 0 && !stripAnsiPlain(rawLines[pIdx]).trim()) pIdx--;
        if (pIdx >= 0 && /^[>❯]\s*$/.test(stripAnsiPlain(rawLines[pIdx]).trim())) {
          let topRuleIdx = pIdx - 1;
          while (topRuleIdx >= 0 && !stripAnsiPlain(rawLines[topRuleIdx]).trim()) topRuleIdx--;
          rawLines.length = (topRuleIdx >= 0 && isTermRuleLine(rawLines[topRuleIdx])) ? topRuleIdx : pIdx;
          peeledPromptBox = true;
        } else if (isFullWidthTermRuleLine(rawLines[idx]) && (pillLines.length || hintLines.length)) {
          // Check for live CLI input box containing unsent draft text between two full-width rules (`─── / > draft... / ───`)
          let topRuleIdx = -1;
          const scanMin = Math.max(0, idx - 24);
          for (let j = idx - 1; j >= scanMin; j--) {
            if (isFullWidthTermRuleLine(rawLines[j])) {
              topRuleIdx = j;
              break;
            }
          }
          let isLiveInputBox = false;
          if (topRuleIdx >= 0) {
            let firstInner = -1;
            let nonEmptyInner = 0;
            let hasNonDraftOutput = false;
            for (let k = topRuleIdx + 1; k < idx; k++) {
              const trInner = stripAnsiPlain(rawLines[k]).trim();
              if (!trInner) continue;
              nonEmptyInner++;
              if (firstInner < 0) {
                firstInner = k;
                if (!/^[>❯](?:\s|$)/.test(trInner)) {
                  hasNonDraftOutput = true;
                  break;
                }
              }
              if (/^(?:●\s+(?:Ran|Read|Called|Used|Explored|Edited|Created|Wrote)\b|[▸○]\s+Thought\b|#{1,6}\s|`{3,}|~{3,})/.test(trInner)) {
                hasNonDraftOutput = true;
                break;
              }
            }
            if (firstInner >= 0 && nonEmptyInner <= 12 && !hasNonDraftOutput) {
              isLiveInputBox = true;
            }
          }
          if (isLiveInputBox) {
            rawLines.length = topRuleIdx;
            peeledPromptBox = true;
          } else if (pillLines.length || hintLines.length) {
            rawLines.length = idx;
            peeledPromptBox = true;
          }
        } else if (pillLines.length || hintLines.length) {
          rawLines.length = idx;
          peeledPromptBox = true;
        }
      } else if ((pillLines.length || hintLines.length) && idx >= 0 && /^[>❯]\s*$/.test(stripAnsiPlain(rawLines[idx]).trim())) {
        let topRuleIdx = idx - 1;
        while (topRuleIdx >= 0 && !stripAnsiPlain(rawLines[topRuleIdx]).trim()) topRuleIdx--;
        rawLines.length = (topRuleIdx >= 0 && isTermRuleLine(rawLines[topRuleIdx])) ? topRuleIdx : idx;
        peeledPromptBox = true;
      }
    }

    // Phase 3: peel live activity / spinner / tip / subagent lines immediately above the prompt box
    while (rawLines.length) {
      const tr = stripAnsiPlain(rawLines[rawLines.length - 1]).trim();
      if (!tr) { rawLines.pop(); continue; }
      if (isTermActivityLine(tr)) {
        activityLines.unshift(tr);
        rawLines.pop();
        continue;
      }
      if ((peeledPromptBox || activityLines.length) && isTermRuleLine(tr)) {
        rawLines.pop();
        continue;
      }
      break;
    }
    while (rawLines.length && !stripAnsiPlain(rawLines[rawLines.length - 1]).trim()) rawLines.pop();

    // Parse hintLeft & hintRight cleanly (handles both wide single-line and wrapped 2-line layouts)
    let hintLeft = '';
    let hintRight = '';
    for (const hl of hintLines) {
      const parts = hl.trim().split(/\s{3,}/).map(x => x.trim()).filter(Boolean);
      if (parts.length >= 2) {
        hintLeft = hintLeft || parts[0];
        hintRight = hintRight || parts[parts.length - 1];
      } else if (parts.length === 1) {
        const p = parts[0];
        if (/^(?:esc\b|\?\s*for|ctrl\+|shift\+)/i.test(p)) hintLeft = hintLeft || p;
        else hintRight = hintRight ? `${hintRight} · ${p}` : p;
      }
    }
    const pillRows = extractPowerlinePills(pillLines);
    const footerSummary = activityLines.filter(l => !/^[└╰│|]?\s*tip:/i.test(l)).slice(-1)[0]
      || [hintLeft, hintRight].filter(Boolean).join(' · ')
      || (pillRows[0]?.map(p => p.text).join(' · ') || '');

    return {
      mainLines: rawLines,
      activityLines,
      hintLeft,
      hintRight,
      pillRows,
      footerText: footerSummary,
    };
  }

  function splitTermScreen(screen) {
    const d = parseNativeTermDock(screen);
    return {
      mainLines: d.mainLines,
      footerLines: [...d.activityLines, d.hintLeft, d.hintRight].filter(Boolean),
    };
  }

  function linkifyTermEscaped(escapedStr) {
    return escapedStr.replace(/https?:\/\/[^\s<>")'\]]+/g, url => {
      const clean = url.replace(/[.,;:]+$/, '');
      const trail = url.slice(clean.length);
      return `<span class="t-link" data-open-url="${clean}">${clean}</span>${trail}`;
    });
  }

  // Full ANSI SGR (16-color, 256-color, 24-bit TrueColor, bold/dim/italic/underline/inverse) -> HTML
  // Foreground black/bright-black raised for >=4.5:1 legibility on dark terminal surfaces; BG retains true dark swatches.
  const ANSI_16_FG = [
    '#98a4ba', '#f87171', '#34d399', '#fbbf24', '#60a5fa', '#c084fc', '#22d3ee', '#d8dee9',
    '#9aa6bc', '#f87171', '#4ade80', '#fde047', '#93c5fd', '#d8b4fe', '#67e8f9', '#f8fafc',
  ];
  const ANSI_16_BG = [
    '#1e222a', '#b91c1c', '#047857', '#b45309', '#1d4ed8', '#7e22ce', '#0e7490', '#475569',
    '#334155', '#dc2626', '#059669', '#d97706', '#2563eb', '#9333ea', '#0891b2', '#64748b',
  ];
  function ansi256Color(n, isBg) {
    const idx = Number(n);
    if (idx < 0 || idx > 255 || Number.isNaN(idx)) return '';
    if (idx < 16) return isBg ? ANSI_16_BG[idx] : ANSI_16_FG[idx];
    if (idx >= 232) {
      const g = 8 + (idx - 232) * 10;
      return `rgb(${g},${g},${g})`;
    }
    const c = idx - 16;
    const lv = [0, 95, 135, 175, 215, 255];
    const r = lv[Math.floor(c / 36) % 6];
    const g = lv[Math.floor(c / 6) % 6];
    const b = lv[c % 6];
    return `rgb(${r},${g},${b})`;
  }
  function boostDarkTermFg(colorStr) {
    const m = String(colorStr || '').match(/^rgb\((\d+),(\d+),(\d+)\)$/);
    if (!m) return colorStr;
    let r = Number(m[1]), g = Number(m[2]), b = Number(m[3]);
    const lum = 0.299 * r + 0.587 * g + 0.114 * b;
    if (lum >= 68) return colorStr;
    // Gently lift very dark ANSI foreground colors so they remain legible on dark terminal surfaces
    const lift = Math.round(78 - lum);
    r = Math.min(220, r + lift);
    g = Math.min(224, g + lift);
    b = Math.min(232, b + lift);
    return `rgb(${r},${g},${b})`;
  }

  const TERM_ESCAPED_URL_RE = /(https?:\/\/(?:(?!&(?:quot|#39|lt|gt);)[^\s<>")'\]`])+)/g;
  function stripUrlTrail(url) {
    // Strip trailing punctuation without breaking valid HTML entities such as &amp;
    return url.replace(/(?:(?<!&amp);|[.,:!?。，；：！？])+$/, '');
  }

  function linkifyAnsiSegment(rawText) {
    // Linkify URLs AND local file/image paths inside ANSI segments without injecting <span> inside attributes
    const tokens = [];
    const stash = html => `\u0000ATOK${tokens.push(html) - 1}\u0000`;
    let s = esc(rawText);
    s = s.replace(TERM_ESCAPED_URL_RE, url => {
      const clean = stripUrlTrail(url);
      const trail = url.slice(clean.length);
      return stash(`<span class="t-link" data-open-url="${clean}">${clean}</span>`) + trail;
    });
    s = s.replace(BARE_FILE_PATH_RE, (full, pre, candidate) => {
      if (candidate.includes('\u0000') || candidate.startsWith('http')) return full;
      const unescCand = unescHtml(candidate);
      if (!isLikelyLocalFilePath(unescCand)) return full;
      const { filePart, isImg } = parseLocalFileRef(unescCand);
      const html = isImg
        ? `<button type="button" class="t-path is-clickable is-img" data-open-local-image="${esc(filePart)}" title="点击预览图片：${esc(filePart)}">${PILL_IMG_ICO}<span>${candidate}</span></button>`
        : `<button type="button" class="t-path is-clickable" data-open-local-file="${esc(filePart)}" title="点击打开文件：${esc(filePart)}">${candidate}</button>`;
      return `${pre}${stash(html)}`;
    });
    return s.replace(/\u0000ATOK(\d+)\u0000/g, (_, i) => tokens[Number(i)] || '');
  }

  function ansiToTermHTML(rawLine) {
    // Preserve OSC 8 hyperlinks while stripping other OSC / 2-byte ESC charset sequences cleanly
    const clean = String(rawLine ?? '')
      .replace(/\x1b\](?!8;)[^\x07\x1b]*(?:\x07|\x1b\\)/g, '')
      .replace(/\x1b[()#%][A-Za-z0-9]|\x1b[=>M78c]/g, '');
    const re = /\x1b\]8;[^;\x07\x1b]*;([^\x07\x1b]*)(?:\x07|\x1b\\)|\x1b\[([0-9:;<=>?]*)([ -/]*[@-~])/g;
    let out = '';
    let lastIdx = 0;
    const st = { fg: '', bg: '', bold: false, dim: false, italic: false, underline: false, strike: false, inv: false, linkUrl: '' };
    const applySgrPart = part => {
      if (part.includes(':')) {
        // Colon-separated modern SGR (e.g. 38:2::r:g:b, 38:5:n, 48:2:r:g:b)
        const sub = part.split(':').map(x => (x === '' ? -1 : Number(x)));
        const head = sub[0];
        if ((head === 38 || head === 48) && sub[1] === 5 && sub.length >= 3 && sub[2] >= 0) {
          const col = ansi256Color(sub[2], head === 48);
          if (head === 38) st.fg = col; else st.bg = col;
        } else if ((head === 38 || head === 48) && sub[1] === 2) {
          const offset = sub.length >= 6 ? 3 : 2; // optional colorspace id slot
          if (sub.length >= offset + 3) {
            const r = Math.max(0, Math.min(255, sub[offset] || 0));
            const g = Math.max(0, Math.min(255, sub[offset + 1] || 0));
            const b = Math.max(0, Math.min(255, sub[offset + 2] || 0));
            const col = `rgb(${r},${g},${b})`;
            if (head === 38) st.fg = col; else st.bg = col;
          }
        } else if (head === 4) {
          st.underline = sub[1] !== 0;
        }
        return true;
      }
      return false;
    };
    const emitText = txt => {
      if (!txt) return;
      const safeTxt = txt.replace(/[\x1b\x07]/g, '');
      if (!safeTxt) return;
      let htmlTxt;
      if (st.linkUrl) {
        if (/^https?:\/\//i.test(st.linkUrl)) {
          htmlTxt = `<span class="t-link" data-open-url="${esc(st.linkUrl)}">${esc(safeTxt)}</span>`;
        } else if (/^file:\/\/\//i.test(st.linkUrl)) {
          const { filePart, isImg } = parseLocalFileRef(st.linkUrl);
          htmlTxt = isImg
            ? `<button type="button" class="t-path is-clickable is-img" data-open-local-image="${esc(filePart)}" title="点击预览图片：${esc(filePart)}">${PILL_IMG_ICO}<span>${esc(safeTxt)}</span></button>`
            : `<button type="button" class="t-path is-clickable" data-open-local-file="${esc(filePart)}" title="点击打开文件：${esc(filePart)}">${esc(safeTxt)}</button>`;
        } else {
          htmlTxt = linkifyAnsiSegment(safeTxt);
        }
      } else {
        htmlTxt = linkifyAnsiSegment(safeTxt);
      }
      const styles = [];
      let fg = st.inv ? (st.bg || '#11141b') : st.fg;
      const bg = st.inv ? (st.fg || '#dce3ee') : st.bg;
      if (fg && !bg) fg = boostDarkTermFg(fg);
      if (fg) styles.push(`color:${fg}`);
      if (bg) styles.push(`background:${bg};border-radius:2px`);
      if (st.bold) styles.push('font-weight:700');
      if (st.dim) styles.push('opacity:0.65');
      if (st.italic) styles.push('font-style:italic');
      if (st.underline && st.strike) styles.push('text-decoration:underline line-through');
      else if (st.underline) styles.push('text-decoration:underline');
      else if (st.strike) styles.push('text-decoration:line-through');
      out += styles.length ? `<span style="${styles.join(';')}">${htmlTxt}</span>` : htmlTxt;
    };
    let m;
    while ((m = re.exec(clean)) !== null) {
      emitText(clean.slice(lastIdx, m.index));
      lastIdx = re.lastIndex;
      if (m[1] !== undefined) {
        // OSC 8 hyperlink open/close
        const href = m[1].trim();
        st.linkUrl = /^(?:https?:\/\/|file:\/\/\/)/i.test(href) ? href : '';
        continue;
      }
      if (m[3] !== 'm') continue;
      const rawParts = m[2] ? m[2].split(';') : ['0'];
      for (let i = 0; i < rawParts.length; i++) {
        if (applySgrPart(rawParts[i])) continue;
        const c = Number(rawParts[i] || 0);
        if (Number.isNaN(c)) continue;
        if (c === 0) { st.fg = ''; st.bg = ''; st.bold = false; st.dim = false; st.italic = false; st.underline = false; st.strike = false; st.inv = false; }
        else if (c === 1) st.bold = true;
        else if (c === 2) st.dim = true;
        else if (c === 3) st.italic = true;
        else if (c === 4) st.underline = true;
        else if (c === 7) st.inv = true;
        else if (c === 9) st.strike = true;
        else if (c === 22) { st.bold = false; st.dim = false; }
        else if (c === 23) st.italic = false;
        else if (c === 24) st.underline = false;
        else if (c === 27) st.inv = false;
        else if (c === 29) st.strike = false;
        else if (c >= 30 && c <= 37) st.fg = ANSI_16_FG[c - 30];
        else if (c >= 90 && c <= 97) st.fg = ANSI_16_FG[c - 90 + 8];
        else if (c === 39) st.fg = '';
        else if (c >= 40 && c <= 47) st.bg = ANSI_16_BG[c - 40];
        else if (c >= 100 && c <= 107) st.bg = ANSI_16_BG[c - 100 + 8];
        else if (c === 49) st.bg = '';
        else if ((c === 38 || c === 48) && Number(rawParts[i + 1]) === 5 && i + 2 < rawParts.length) {
          const col = ansi256Color(Number(rawParts[i + 2]), c === 48);
          if (c === 38) st.fg = col; else st.bg = col;
          i += 2;
        } else if ((c === 38 || c === 48) && Number(rawParts[i + 1]) === 2 && i + 4 < rawParts.length) {
          const r = Math.max(0, Math.min(255, Number(rawParts[i + 2]) || 0));
          const g = Math.max(0, Math.min(255, Number(rawParts[i + 3]) || 0));
          const b = Math.max(0, Math.min(255, Number(rawParts[i + 4]) || 0));
          const col = `rgb(${r},${g},${b})`;
          if (c === 38) st.fg = col; else st.bg = col;
          i += 4;
        }
      }
    }
    emitText(clean.slice(lastIdx));
    return out;
  }

  function highlightTermInline(escapedStr, highlightParens) {
    // Tokenize inline code, Markdown links, URLs, HTTP methods, and file paths BEFORE bold/status/parens
    // so regexes can NEVER inject <span> tags inside HTML attributes or break links inside backticks!
    const tokens = [];
    const stash = html => `\u0000TTOK${tokens.push(html) - 1}\u0000`;
    const formatLinkLabel = rawLbl => {
      let l = String(rawLbl || '').trim();
      if (l.length >= 2 && l.startsWith('`') && l.endsWith('`') && !l.slice(1, -1).includes('`')) {
        l = l.slice(1, -1);
      }
      return l.replace(/\*\*((?:(?!\*\*)[^\n])+?)\*\*/g, '<strong class="t-strong">$1</strong>');
    };
    // 1. Stash inline backtick code spans that are NOT part of a Markdown link label (`[`foo`](url)`),
    //    so `` `[foo](https://a.com)` `` stays literal code instead of getting linkified inside backticks!
    let s = String(escapedStr || '').replace(/`([^`\n]{1,320})`(?!\]\()/g, (_, code) => {
      const unescCode = unescHtml(code);
      if (isLikelyLocalFilePath(unescCode)) {
        const { filePart, isImg } = parseLocalFileRef(unescCode);
        return stash(isImg
          ? `<button type="button" class="t-path is-clickable is-img" data-open-local-image="${esc(filePart)}" title="点击预览图片：${esc(filePart)}">${PILL_IMG_ICO}<span>${code}</span></button>`
          : `<button type="button" class="t-path is-clickable" data-open-local-file="${esc(filePart)}" title="点击打开文件：${esc(filePart)}">${PILL_FILE_ICO}<span>${code}</span></button>`);
      }
      return stash(`<span class="t-code">${code}</span>`);
    });
    // 2. Markdown links: [label](file:///...), [label](https://...), or [label](local/path.ext) (supports 1-level parens in paths)
    s = s.replace(/\[([^\]\n]{1,180})\]\(((?:[^()\s\n]+|\([^()\s\n]*\))+)\)/g, (full, lbl, href) => {
      const unescHref = unescHtml(href);
      const cleanLbl = formatLinkLabel(lbl);
      if (/^file:\/\/\//i.test(unescHref) || isLikelyLocalFilePath(unescHref)) {
        const { filePart, isImg } = parseLocalFileRef(unescHref);
        return stash(isImg
          ? `<button type="button" class="t-path is-clickable is-img" data-open-local-image="${esc(filePart)}" title="点击预览图片：${esc(filePart)}">${PILL_IMG_ICO}<span>${cleanLbl}</span></button>`
          : `<button type="button" class="t-path is-clickable" data-open-local-file="${esc(filePart)}" title="点击打开文件：${esc(filePart)}">${PILL_FILE_ICO}<span>${cleanLbl}</span></button>`);
      }
      if (/^https?:\/\//i.test(unescHref)) {
        return stash(`<span class="t-link" data-open-url="${href}">${cleanLbl}</span>`);
      }
      return full;
    });
    // 3. Plain HTTP(S) URLs (stop before escaped HTML quote/angle entities & keep &amp; intact)
    s = s.replace(TERM_ESCAPED_URL_RE, url => {
      const cleanUrl = stripUrlTrail(url);
      const trail = url.slice(cleanUrl.length);
      return stash(`<span class="t-link" data-open-url="${cleanUrl}">${cleanUrl}</span>`) + trail;
    });
    // 3.5. Safe HTML line break tags (<br> / <br/>) inside terminal tables & markdown prose (outside backtick code!)
    s = s.replace(/&lt;br\s*\/?&gt;/gi, () => stash('<br>'));
    // 4. HTTP method + path (e.g., PUT /v1/works/...)
    s = s.replace(/\b(GET|POST|PUT|PATCH|DELETE)\s+(\/[^\s)）\]"'\u0000]+)/g, (_, m, p) => stash(`<span class="t-http">${m}</span> <span class="t-path">${p}</span>`));
    // 5. Clickable local file & image paths (relative or absolute, including CJK dirs & :line-line)
    s = s.replace(BARE_FILE_PATH_RE, (full, pre, candidate) => {
      if (candidate.includes('\u0000') || candidate.startsWith('http')) return full;
      const unescCand = unescHtml(candidate);
      if (!isLikelyLocalFilePath(unescCand)) return full;
      const { filePart, isImg } = parseLocalFileRef(unescCand);
      const html = isImg
        ? `<button type="button" class="t-path is-clickable is-img" data-open-local-image="${esc(filePart)}" title="点击预览图片：${esc(filePart)}">${PILL_IMG_ICO}<span>${candidate}</span></button>`
        : `<button type="button" class="t-path is-clickable" data-open-local-file="${esc(filePart)}" title="点击打开文件：${esc(filePart)}">${candidate}</button>`;
      return `${pre}${stash(html)}`;
    });
    // 6. Markdown bold (**text** — allowing inner single `*`), strikethrough (~~text~~), and italic (*text*)
    //    Stash tags so highlightParens can NEVER wrap across HTML tag boundaries!
    s = s.replace(/\*\*((?:(?!\*\*)[^\n])+?)\*\*/g, (_, bold) => stash(`<strong class="t-strong">${bold.trim()}</strong>`));
    s = s.replace(/~~([^~\n]+?)~~/g, (_, del) => stash(`<del class="t-strike">${del}</del>`));
    s = s.replace(/(^|[\s(（\[「『:：,，])\*([^\s*\n](?:[^*\n]*?[^\s*\n])?)\*(?=[\s)）\]」』.,;:!?。，；：！？]|$)/g, (_, pre, em) => `${pre}${stash(`<em>${em}</em>`)}`);
    // 7. Status badges (safe: URLs & file paths are already tokenized!)
    s = s.replace(/\b(PASS|PASSED|SUCCESS|OK)\b/g, (_, w) => stash(`<span class="t-badge-ok">${w}</span>`));
    s = s.replace(/\b(FAIL|FAILED|ERROR|EXCEPTION)\b/g, (_, w) => stash(`<span class="t-badge-err">${w}</span>`));
    s = s.replace(/\b(WARN|WARNING)\b/g, (_, w) => stash(`<span class="t-badge-warn">${w}</span>`));
    if (highlightParens) {
      s = s.replace(/(\([^)\u0000]*\))/g, '<span class="t-arg">$1</span>');
    }
    return s.replace(/\u0000TTOK(\d+)\u0000/g, (_, i) => tokens[Number(i)] || '');
  }

  function formatTermLineHTML(rawLine) {
    let line = String(rawLine ?? '');
    // Strip trivial reset-only ANSI sequences (`\x1b[0m` / `\x1b[m`) so Markdown rendering isn't bypassed!
    if (line.includes('\x1b') && !/\x1b(?:\[(?!0?m)|[^\[])/.test(line)) {
      line = line.replace(/\x1b\[0?m/g, '');
    }
    const plain = stripAnsiPlain(line);
    const tr = plain.trim();
    if (!tr) return '<div class="term-line is-blank"></div>';
    if (isTermRuleLine(tr) || /^(?:[-*_]\s*){3,}$/.test(tr)) return '<div class="term-line t-rule"></div>';
    // Labeled horizontal divider lines (e.g. "───── Conversation compacted ─────") — render as single responsive flex rule!
    const mRuleLbl = tr.match(/^[-─━═]{3,}\s+([^─━═\r\n]{1,90}?)\s+[-─━═]{3,}$/);
    if (mRuleLbl && !/[┼╪╬┬┴│|]/.test(tr)) {
      return `<div class="term-line t-rule-label"><span>${highlightTermInline(esc(mRuleLbl[1].trim()))}</span></div>`;
    }
    if (line.includes('\x1b')) {
      const ansiHtml = ansiToTermHTML(line);
      // Apply subtle semantic row tint even on ANSI-colored diff lines for instant visual scanning
      if (/^@@\s+-\d+/.test(tr)) return `<div class="term-line t-diff-hunk">${ansiHtml}</div>`;
      if (/^diff --git\s/.test(tr)) return `<div class="term-line t-diff-file">${ansiHtml}</div>`;
      return `<div class="term-line">${ansiHtml}</div>`;
    }

    // Pixel-art CLI banner lines (strict space delimiter avoids ReDoS on long Unicode progress bars!)
    const mBanner = line.match(/^(\s*[▄▀█▌▐░▒▓■□]+(?: [▄▀█▌▐░▒▓■□]+)*)(\s{2,})(.*)$/);
    if (mBanner) {
      const [, art, gap, meta] = mBanner;
      const isTitle = /antigravity|claude|codex|cursor|deepseek|orca|cli/i.test(meta);
      return `<div class="term-line"><span class="t-logo">${esc(art)}</span>${esc(gap)}<span class="${isTitle ? 't-banner-title' : 't-banner-meta'}">${esc(meta)}</span></div>`;
    }
    if (/^[▄▀█▌▐░▒▓\s]+$/.test(line) && /[▄▀█]/.test(line)) {
      return `<div class="term-line"><span class="t-logo">${esc(line)}</span></div>`;
    }

    // Completed milestone bullet: ● Explored 4 files (...) / ● Used ... / ● Ran ...
    const mOk = line.match(/^(\s*)([●✓✔])\s+([A-Za-z][A-Za-z0-9_/-]*|\S+)(\s*.*)$/);
    if (mOk) {
      const [, indent, sym, verb, rest] = mOk;
      const isAsciiVerb = /^[A-Za-z][A-Za-z0-9_/-]*$/.test(verb);
      const isToolLine = isAsciiVerb && /^(explored|ran|called|used|read|searched|edited|wrote|listed|checked|created|updated|deleted|fetched|found|grepped|viewed|opened|running|bash|edit|write|glob|grep|task|agent)$/i.test(verb);
      const bodyHtml = isAsciiVerb
        ? `<span class="t-verb">${esc(verb)}</span>${highlightTermInline(esc(rest), true)}`
        : highlightTermInline(esc(verb + rest), true);
      return `<div class="term-line${isToolLine ? ' t-tool-line' : ''}">${esc(indent)}<span class="t-dot-ok">${esc(sym)}</span>${bodyHtml}</div>`;
    }

    // Failed or warning milestone bullet: ✗ / ✘ / ✖ / ⚠
    const mErrSym = line.match(/^(\s*)([✗✘✖×⚠])\s+(\S+)(\s*.*)$/);
    if (mErrSym) {
      const [, indent, sym, verb, rest] = mErrSym;
      const isWarn = sym === '⚠';
      const isAsciiVerb = /^[A-Za-z][A-Za-z0-9_/-]*$/.test(verb);
      const bodyHtml = isAsciiVerb
        ? `<span class="${isWarn ? 't-verb' : 't-badge-err'}">${esc(verb)}</span>${highlightTermInline(esc(rest), true)}`
        : highlightTermInline(esc(verb + rest), true);
      return `<div class="term-line ${isWarn ? 't-warn-line' : 't-err-line'}">${esc(indent)}<span class="${isWarn ? 't-dot-warn' : 't-dot-err'}">${esc(sym)}</span>${bodyHtml}</div>`;
    }

    // Active / thought hollow bullet: ○ Exploring 1 file (...) / ○ Thought for 1m 13s (...)
    const mRun = line.match(/^(\s*)([○◯◌◐◑◒◓⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷])\s+([A-Za-z][A-Za-z0-9_/-]*|\S+)(\s*.*)$/);
    if (mRun) {
      const [, indent, sym, verb, rest] = mRun;
      const isAsciiVerb = /^[A-Za-z][A-Za-z0-9_/-]*$/.test(verb);
      const isThought = isAsciiVerb && /^thought$/i.test(verb);
      const dotCls = isThought ? 't-dot-info' : 't-dot-run';
      const verbCls = isThought ? 't-verb is-think' : 't-verb';
      const bodyHtml = isAsciiVerb
        ? `<span class="${verbCls}">${esc(verb)}</span>${highlightTermInline(esc(rest), true)}`
        : highlightTermInline(esc(verb + rest), true);
      return `<div class="term-line ${isThought ? 't-thought-line' : 't-tool-line'}">${esc(indent)}<span class="${dotCls}">${esc(sym)}</span>${bodyHtml}</div>`;
    }

    // Collapsed thought toggle line: ▸ Thought for 15s, 826 tokens / ▾ Thought ...
    const mThoughtToggle = line.match(/^(\s*)([▸▾▶▼])\s+(Thought\b.*)$/i);
    if (mThoughtToggle) {
      return `<div class="term-line t-thought-toggle">${esc(mThoughtToggle[1])}<span class="t-thought-arrow">${esc(mThoughtToggle[2])}</span>${esc(mThoughtToggle[3])}</div>`;
    }

    // Directory tree lines: ├── src/, │   └── app.js, └── README.md
    const mTree = line.match(/^(\s*(?:[│]\s+)*[├└╰]──\s+)(.+)$/);
    if (mTree) {
      return `<div class="term-line t-tree-line"><span class="t-tree-branch">${esc(mTree[1])}</span>${highlightTermInline(esc(mTree[2]))}</div>`;
    }

    // Tree sub-note / Claude Code ⎿ tool result / └ / ╰ command feedback line
    const mSubNote = line.match(/^(\s*)([└╰⎿]\s+)(.+)$/);
    if (mSubNote) {
      return `<div class="term-line t-subnote">${esc(mSubNote[1])}<span class="t-tree-branch">${esc(mSubNote[2])}</span>${highlightTermInline(esc(mSubNote[3]))}</div>`;
    }

    // Single-gutter indented tool output line: "  │  some output" (distinct from multi-column tables)
    const mGutter = line.match(/^(\s*)([│┃])(\s+)(.*)$/);
    if (mGutter && !mGutter[4].includes('│') && !mGutter[4].includes('┃')) {
      const body = mGutter[4];
      const mNumDiff = body.match(/^(\d+)\s+([+-])(\s.*)$/);
      if (mNumDiff) {
        const isAdd = mNumDiff[2] === '+';
        return `<div class="term-line ${isAdd ? 't-add' : 't-del'}">${esc(mGutter[1])}<span class="t-tree-branch">${esc(mGutter[2])}</span>${esc(mGutter[3])}<span class="t-diff-ln">${esc(mNumDiff[1])}</span> ${esc(mNumDiff[2] + mNumDiff[3])}</div>`;
      }
      return `<div class="term-line t-gutter-line">${esc(mGutter[1])}<span class="t-tree-branch">${esc(mGutter[2])}</span>${esc(mGutter[3])}${highlightTermInline(esc(body))}</div>`;
    }

    // Collapsed action summary: ... 36 more actions (...) ...
    if (/^(?:\.\.\.|…)\s*\d+\s+(?:more|lines?)\b/i.test(tr)) {
      return `<div class="term-line t-muted">${esc(line)}</div>`;
    }

    // Diff file headers & hunk headers (git diff / Claude Code / Codex patch preview)
    if (/^diff --git\s/.test(line) || /^(?:---|\+\+\+)\s+[ab]\//.test(line)) {
      return `<div class="term-line t-diff-file">${highlightTermInline(esc(line))}</div>`;
    }
    if (/^@@\s+-\d+(?:,\d+)?\s+\+\d+(?:,\d+)?\s+@@/.test(line)) {
      return `<div class="term-line t-diff-hunk">${esc(line)}</div>`;
    }

    // Numbered inline diff lines emitted by Claude Code / Codex: "  42 +  const x = 1;" or "  42 -  const x = 0;"
    const mNumDiffPlain = line.match(/^(\s*)(\d+)(\s+)([+-])(\s.*)$/);
    if (mNumDiffPlain) {
      const isAdd = mNumDiffPlain[4] === '+';
      return `<div class="term-line ${isAdd ? 't-add' : 't-del'}">${esc(mNumDiffPlain[1])}<span class="t-diff-ln">${esc(mNumDiffPlain[2])}</span>${esc(mNumDiffPlain[3] + mNumDiffPlain[4] + mNumDiffPlain[5])}</div>`;
    }

    // Markdown headings inside transcript/terminal replies (e.g. "  #### 1. 根本原因...")
    const mHead = line.match(/^(\s*)(#{1,6})\s+(.+)$/);
    if (mHead) {
      const lvl = Math.min(4, mHead[2].length);
      return `<div class="term-line t-md-h t-md-h${lvl}">${esc(mHead[1])}${highlightTermInline(esc(mHead[3]))}</div>`;
    }

    // Markdown blockquotes inside assistant replies:
    // - indented `  > ...` OR column-0 `> ` starting with inline code/bold/alert/nested quote (not a plain user prompt)
    const mQuote = line.match(/^(\s{2,})>\s+(.*)$/);
    if (mQuote) {
      return `<div class="term-line t-md-quote">${esc(mQuote[1])}${highlightTermInline(esc(mQuote[2]))}</div>`;
    }
    const mMdQuote0 = line.match(/^>\s+((?:`|\*\*|\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]|>).*)$/);
    if (mMdQuote0) {
      return `<div class="term-line t-md-quote">${highlightTermInline(esc(mMdQuote0[1]))}</div>`;
    }

    // User prompt echo: > title / ❯ prompt
    if (/^[>❯]\s+\S/.test(tr)) {
      return `<div class="term-line t-prompt">${highlightTermInline(esc(line))}</div>`;
    }

    // Markdown task list checkboxes (- [x] / - [ ])
    const mChk = line.match(/^(\s*)[-*]\s+\[([ xX])\]\s+(.*)$/);
    if (mChk) {
      const done = mChk[2].toLowerCase() === 'x';
      return `<div class="term-line">${esc(mChk[1])}<span class="md-chk${done ? ' is-done' : ''}">${done ? '☑' : '☐'}</span>${highlightTermInline(esc(mChk[3]))}</div>`;
    }

    // Numbered list line inside terminal output (e.g. "  1. 登录后同步...")
    const mNum = line.match(/^(\s*)(\d+\.)(\s+)(.*)$/);
    if (mNum) {
      return `<div class="term-line">${esc(mNum[1])}<span class="t-num">${esc(mNum[2])}</span>${esc(mNum[3])}${highlightTermInline(esc(mNum[4]))}</div>`;
    }

    // Bullet point inside terminal output ("• ...", "- ...", "* ...") — handled BEFORE diff lines so Markdown lists never turn red!
    const mBul = line.match(/^(\s*)([•])(\s+)(.*)$/);
    if (mBul) {
      return `<div class="term-line">${esc(mBul[1])}<span class="t-bullet">${esc(mBul[2])}</span>${esc(mBul[3])}${highlightTermInline(esc(mBul[4]))}</div>`;
    }
    const mMdBul = line.match(/^(\s*)([-*]) (\S.*)$/);
    if (mMdBul) {
      return `<div class="term-line">${esc(mMdBul[1])}<span class="t-bullet">•</span> ${highlightTermInline(esc(mMdBul[3]))}</div>`;
    }

    // Unified diff lines (skip single-space `- ` prose bullets handled above)
    if (/^\+[^+]/.test(line)) return `<div class="term-line t-add">${esc(line)}</div>`;
    if (/^-[^-\s]/.test(line) || /^-\s{2,}/.test(line)) return `<div class="term-line t-del">${esc(line)}</div>`;

    // Structured log prefix (e.g. "[12:34:56] INFO ..." or "2026-12-01 05:20:00 ERROR ...")
    const mLog = line.match(/^(\s*(?:\[?\d{2,4}[-/:]\d{2}[-/:]\d{2}(?:[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?)?\]?\s+))(\[?(?:INFO|DEBUG|TRACE|WARN|WARNING|ERROR|FATAL)\]?)(\s+.*)$/i);
    if (mLog) {
      const lvlUp = mLog[2].toUpperCase();
      const lvlCls = /ERR|FATAL/.test(lvlUp) ? 't-badge-err' : /WARN/.test(lvlUp) ? 't-badge-warn' : /DEBUG|TRACE/.test(lvlUp) ? 't-muted' : 't-log-info';
      return `<div class="term-line"><span class="t-log-ts">${esc(mLog[1])}</span><span class="${lvlCls}">${esc(mLog[2])}</span>${highlightTermInline(esc(mLog[3]))}</div>`;
    }

    return `<div class="term-line">${highlightTermInline(esc(line))}</div>`;
  }

  function renderTermActivityHTML(activityLines, isRunning) {
    const list = Array.isArray(activityLines) ? activityLines.filter(Boolean) : [];
    if (!list.length) {
      return isRunning ? `<div class="term-act-line is-quiet"><span class="term-act-dot">●</span>实时输出中…</div>` : '';
    }
    // Always render a single primary activity line so #termActivityBar keeps a rock-steady 28px height
    // and never bounces #termScreenBody / #termPromptBox up and down during streaming!
    const primary = list.filter(l => !/^[└╰│|]?\s*tip:/i.test(l)).slice(-1)[0] || list[list.length - 1];
    const cls = /^[└╰│|]?\s*tip:/i.test(primary) ? 'is-tip' : /Agent\(/.test(primary) ? 'is-agent' : 'is-spin';
    let inner = highlightTermInline(esc(primary));
    inner = inner.replace(/^(\s*)([●•·*✶✻✽✢✳])(\s+)/, '$1<span class="term-act-dot">$2</span>$3');
    return `<div class="term-act-line ${cls}">${inner}</div>`;
  }

  function renderTermPillsHTML(pillRows) {
    if (!pillRows || !pillRows.length) return '';
    return pillRows.map(row => `<div class="term-pl-row">${row.map(p => {
      const inner = esc(p.text).replace(/\s*[│|]\s*/g, '<span class="term-pl-sep">│</span>');
      return `<span class="term-pl-pill ${p.cls}">${inner}</span>`;
    }).join('')}</div>`).join('');
  }

  function stripAnsiPlain(s) {
    return String(s || '')
      .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, '')
      .replace(/\x1b\[[0-9:;<=>?]*[ -/]*[@-~]/g, '')
      .replace(/\x1b[()#%][A-Za-z0-9]|\x1b[=>M78c]/g, '')
      .replace(/[\x1b\x07]/g, '');
  }

  function isTermTableBorderLine(plain) {
    const tr = plain.trim();
    return /^[┌╭╔└╰╚][-─━═┬┴╦╩┼+]+[┐╮╗┘╯╝]$/.test(tr);
  }

  function isTermTableSepLine(plain) {
    const tr = plain.trim();
    if (!tr) return false;
    if (/^[├╠|│]?[-─━═+┼╪╬├┤╠╣┬┴:|│\s]+[┤╣|│]?$/.test(tr) && /[-─━═]{2,}/.test(tr) && /[+┼╪╬|│]/.test(tr)) {
      return true;
    }
    return false;
  }

  // Detect single-column framed callout boxes (╭─ Title ──╮ ... │ ... │ ... ╰────╯)
  // so welcome banners, warnings, and summary cards render as crisp responsive cards instead of raw pre overflow!
  function parseTermBoxTopBorder(plain) {
    const tr = plain.trim();
    if (tr.length < 6 || tr.length > 260) return null;
    const first = tr[0];
    const last = tr[tr.length - 1];
    if ((first !== '┌' && first !== '╭' && first !== '╔') || (last !== '┐' && last !== '╮' && last !== '╗')) return null;
    if (/[┬╦]/.test(tr)) return null; // multi-column table top border
    const inner = tr.slice(1, -1);
    const m = inner.match(/^([-─━═]+)(?:[ \t]+([^─━═┌╭╔┐╮╗┬╦]{1,72}?)[ \t]+([-─━═]*))?$/);
    if (!m) return null;
    const totalBar = (m[1] || '').length + (m[3] || '').length;
    if (totalBar < 4) return null;
    return { title: (m[2] || '').trim(), double: first === '╔' };
  }
  function isTermBoxBottomBorder(plain) {
    const tr = plain.trim();
    return /^[└╰╚][-─━═]{4,}[┘╯╝]$/.test(tr) && !/[┴╩]/.test(tr);
  }
  function isTermBoxSideLine(plain) {
    const tr = plain.trim();
    return (tr.startsWith('│') && tr.endsWith('│') && tr.length >= 2) ||
      (tr.startsWith('║') && tr.endsWith('║') && tr.length >= 2);
  }
  function extractTermBoxBlock(seg, startIdx) {
    const topMeta = parseTermBoxTopBorder(stripAnsiPlain(seg[startIdx] || ''));
    if (!topMeta) return null;
    const innerLines = [];
    let endIdx = -1;
    let maxScan = Math.min(seg.length, startIdx + 80);
    for (let j = startIdx + 1; j < maxScan; j++) {
      const p = stripAnsiPlain(seg[j] || '');
      if (isTermBoxBottomBorder(p)) {
        endIdx = j;
        break;
      }
      if (!isTermBoxSideLine(p)) return null;
      // Reject multi-column inner separator/pipe rows (those belong to tables!)
      const insidePlain = p.trim().slice(1, -1);
      if (/[┼╪╬┬┴]/.test(insidePlain) || insidePlain.includes('║') || (insidePlain.includes('│') && !/^\s*│[^│]*$/.test(insidePlain))) {
        return null;
      }
      // Strip outer box frame while preserving inner content's ANSI foreground/bold styling (supports colon SGR!)
      const rawLine = String(seg[j] || '');
      const strippedOuter = rawLine
        .replace(/^\s*(?:\x1b\[[0-9:;]*m)*[│║](?:\x1b\[0?m)* ?/, '')
        .replace(/ ?(?:\x1b\[[0-9:;]*m)*[│║](?:\x1b\[[0-9:;]*m)*\s*$/, '');
      innerLines.push(strippedOuter.replace(/\s+$/, ''));
    }
    if (endIdx < 0 || !innerLines.some(l => stripAnsiPlain(l).trim())) return null;
    return { title: topMeta.title, innerLines, nextIdx: endIdx + 1 };
  }
  function renderTermBoxBlockHTML(box) {
    // Trim leading/trailing blank lines inside the framed box
    const lines = [...box.innerLines];
    while (lines.length && !stripAnsiPlain(lines[0]).trim()) lines.shift();
    while (lines.length && !stripAnsiPlain(lines[lines.length - 1]).trim()) lines.pop();
    const isWarn = /warn|caution|注意|警告|权限|permission/i.test(box.title);
    const isErr = /error|fail|错误|失败/i.test(box.title);
    const tone = isErr ? ' is-err' : isWarn ? ' is-warn' : '';
    const hdHtml = box.title ? `<div class="term-callout-hd">${highlightTermInline(esc(box.title))}</div>` : '';
    const bodyHtml = lines.map(formatTermLineCached).join('');
    return `<div class="term-callout-box${tone}">${hdHtml}<div class="term-callout-body">${bodyHtml}</div></div>`;
  }

  const termTableCache = new Map();
  function isTermAsciiTableLine(line, inTable) {
    if (!line || !/[│|┌╭╔└╰╚├╠─━═]/.test(line)) return false;
    const plain = stripAnsiPlain(line);
    const tr = plain.trim();
    if (!tr) return false;
    if (isTermTableBorderLine(plain) || isTermTableSepLine(plain)) return true;
    // Exclude prompts, milestones, and genuine directory trees (which use ├── / └── / ╰── branch connectors).
    if (/^[>❯●○✓✔✗✘✖×⚠▸▾▶▼└╰⎿]/.test(tr)) return false;
    if (/^[│├└╰]──/.test(tr) || /^[│](?:\s+[│])*\s+[├└╰]──/.test(tr)) return false;
    // Exclude Markdown bullets / numbered lists with incidental pipes (e.g. `- a | b`, `1. foo | bar`) unless pipe-enclosed!
    if (!inTable && /^(?:[-*•]|\d+\.)\s/.test(tr) && !/^\|.+\|$/.test(tr) && !/^│.+│$/.test(tr)) return false;
    // Single-left-gutter quote/tool output (`  │  output`) without inner column pipes is NOT a table start,
    // but inside an active table a wrapped continuation row (`      │ col2 wrap`) MUST stay in the table!
    if (!inTable && /^[│┃]\s+[^│┃|]+$/.test(tr)) return false;
    // Box-drawing vertical bar (at least 1 internal column separator or wrapped continuation starting with │)
    if (/[│]/.test(plain)) return true;
    if (/^\|.+\|$/.test(tr)) return true;
    if ((plain.match(/\s\|\s/g) || []).length >= (inTable ? 1 : 2)) return true;
    if (inTable && /^\|/.test(tr)) return true;
    return false;
  }

  function joinTermCellLines(prev, next) {
    const a = String(prev || '').trim();
    const b = String(next || '').trim();
    if (!a) return b;
    if (!b) return a;
    const lastCh = a[a.length - 1];
    const firstCh = b[0];
    const isCJK = ch => /[\u4e00-\u9fff\u3000-\u303f\uff00-\uffef]/.test(ch);
    if (isCJK(lastCh) && isCJK(firstCh)) return a + b;
    if ((isCJK(lastCh) && /^[“‘"']/.test(firstCh)) || (/[”’]/.test(lastCh) && isCJK(firstCh))) return a + b;
    if (/[-_/\\(（\[「『“‘]/.test(lastCh) || /^[)）\]」』”’,，.。;；:：、]/.test(firstCh)) return a + b;
    return a + ' ' + b;
  }

  function splitTermTableRow(plain, stripOuter) {
    let s = plain.trim();
    if (stripOuter) {
      if (s.startsWith('│') || s.startsWith('|')) s = s.slice(1);
      if (s.endsWith('│') || s.endsWith('|')) s = s.slice(0, -1);
    }
    const delim = s.includes('│') ? '│' : '|';
    // Split respecting balanced inline backtick spans (`a | b`) and escaped pipes (\|)
    const cells = [];
    let cur = '';
    let inTick = false;
    for (let i = 0; i < s.length; i++) {
      const ch = s[i];
      if (ch === '\\' && i + 1 < s.length && s[i + 1] === delim) {
        cur += delim;
        i++;
        continue;
      }
      if (ch === '`') {
        if (inTick || s.indexOf('`', i + 1) > i) {
          inTick = !inTick;
        }
        cur += ch;
        continue;
      }
      if (!inTick && ch === delim) {
        cells.push(cur.trim());
        cur = '';
        continue;
      }
      cur += ch;
    }
    cells.push(cur.trim());
    return cells;
  }

  function detectTermTableAligns(sepPlain, colCount, bodyRows) {
    const aligns = Array(colCount).fill('left');
    const sepTrim = sepPlain.trim().replace(/^[├╠|│]/, '').replace(/[┤╣|│]$/, '');
    const segs = sepTrim.split(/[+┼╪╬|│]/).map(x => x.trim()).filter(x => /[-─━═]/.test(x));
    for (let c = 0; c < Math.min(colCount, segs.length); c++) {
      const sg = segs[c];
      if (sg.startsWith(':') && sg.endsWith(':')) aligns[c] = 'center';
      else if (sg.endsWith(':')) aligns[c] = 'right';
    }
    // Auto-right-align pure numeric / metric columns (counts, durations, percentages, diffs) for crisp tabular scanning
    const numRe = /^(?:[-+]?\d[\d,.]*(?:\s*(?:%|ms|s|m|h|KB|MB|GB|B|px|条|个|次|行))?|\+\d+\/-\d+|-)$/;
    for (let c = 1; c < colCount; c++) {
      if (aligns[c] !== 'left') continue;
      const vals = bodyRows.map(r => (r[c] || '').trim()).filter(Boolean);
      if (vals.length >= 2 && vals.every(v => numRe.test(v))) {
        aligns[c] = 'num';
      }
    }
    return aligns;
  }

  function renderTermTableBlockHTML(rawLines) {
    const cacheKey = rawLines.join('\n');
    const canCache = cacheKey.length <= 32768;
    const cached = canCache ? termTableCache.get(cacheKey) : undefined;
    if (cached !== undefined) return cached;
    const saveCache = html => {
      if (!canCache) return html;
      if (termTableCache.size >= 128) {
        termTableCache.delete(termTableCache.keys().next().value);
      }
      termTableCache.set(cacheKey, html);
      return html;
    };
    const renderFallback = () => {
      const hasBoxChars = rawLines.some(l => /[┌╭╔└╰╚├╠┼╪╬]/.test(l));
      const inner = rawLines.map(formatTermLineCached).join('');
      return saveCache(hasBoxChars ? `<div class="term-table-block is-raw-fallback">${inner}</div>` : inner);
    };
    let plains = rawLines.map(stripAnsiPlain);
    // Strip shared CLI left gutter (`│ post_id | String | ...`) when rows mix outer `│` with inner Markdown `|`
    const nonEmptyPlains = plains.filter(p => p.trim());
    if (nonEmptyPlains.length >= 2 &&
        nonEmptyPlains.every(p => /^\s*[│┃]\s+/.test(p) && !/[│┃]\s*$/.test(p)) &&
        nonEmptyPlains.some(p => p.includes('|'))) {
      plains = plains.map(p => p.replace(/^\s*[│┃]\s+/, ''));
    }
    // Find first header-body separator line
    const sepIdx = plains.findIndex(p => isTermTableSepLine(p));
    const hasExplicitSep = sepIdx >= 1 && sepIdx < plains.length - 1;
    const dataPlains = plains.filter(p => !isTermTableBorderLine(p) && !isTermTableSepLine(p) && p.trim());
    if (dataPlains.length < 2) {
      return renderFallback();
    }
    const enclosedCnt = dataPlains.filter(p => {
      const tr = p.trim();
      return (tr.startsWith('│') && tr.endsWith('│')) || (tr.startsWith('|') && tr.endsWith('|'));
    }).length;
    const stripOuter = enclosedCnt * 2 >= dataPlains.length;

    // Support both standard separator tables (header / ───┼─── / body) AND separator-less aligned box-pipe
    // tables (e.g. when CLI omits or scrolls off the divider row, leaving >=2 consistent │-delimited rows).
    let colCount = 0;
    let headerEndIdx = sepIdx;
    let bodyStartIdx = sepIdx + 1;
    if (hasExplicitSep) {
      const sepTrim = plains[sepIdx].trim().replace(/^[├╠|│]/, '').replace(/[┤╣|│]$/, '');
      const sepCols = sepTrim.split(/[+┼╪╬|│]/).filter(x => /[-─━═]/.test(x)).length;
      const firstHeaderCells = splitTermTableRow(dataPlains[0], stripOuter);
      colCount = sepCols >= 2 ? sepCols : firstHeaderCells.length;
    } else {
      const isBoxPipe = dataPlains.every(p => p.includes('│'));
      const splitRows = dataPlains.map(p => splitTermTableRow(p, stripOuter));
      const c0 = splitRows[0].length;
      const minCols = isBoxPipe ? 2 : 3;
      const matchingFullRows = splitRows.filter(r => r.length === c0).length;
      const allBounded = splitRows.every(r => r.length >= 1 && r.length <= c0);
      if (c0 < minCols || matchingFullRows < 2 || !allBounded) {
        return renderFallback();
      }
      colCount = c0;
      const firstDataIdx = plains.findIndex(p => !isTermTableBorderLine(p) && !isTermTableSepLine(p) && p.trim());
      headerEndIdx = firstDataIdx + 1;
      bodyStartIdx = firstDataIdx + 1;
    }
    if (colCount < 2) {
      return renderFallback();
    }

    const normCells = cells => {
      if (cells.length === colCount) return cells;
      if (cells.length > colCount) {
        return [...cells.slice(0, colCount - 1), cells.slice(colCount - 1).join(' | ')];
      }
      return [...cells, ...Array(colCount - cells.length).fill('')];
    };

    // Merge all header lines before headerEndIdx
    const headerCells = Array(colCount).fill('');
    for (let i = 0; i < headerEndIdx; i++) {
      if (isTermTableBorderLine(plains[i]) || isTermTableSepLine(plains[i])) continue;
      const cells = normCells(splitTermTableRow(plains[i], stripOuter));
      for (let c = 0; c < colCount; c++) {
        headerCells[c] = joinTermCellLines(headerCells[c], cells[c]);
      }
    }
    if (!headerCells.some(Boolean)) {
      return saveCache(`<div class="term-table-block is-raw-fallback">${rawLines.map(formatTermLineCached).join('')}</div>`);
    }

    // Parse body rows & merge multi-line wrapped continuation rows cleanly!
    const bodyRows = [];
    let forceNewRow = true;
    for (let i = bodyStartIdx; i < plains.length; i++) {
      const p = plains[i];
      if (isTermTableBorderLine(p)) continue;
      if (isTermTableSepLine(p)) {
        forceNewRow = true;
        continue;
      }
      const cells = normCells(splitTermTableRow(p, stripOuter));
      if (!cells.some(Boolean)) continue;

      const hasCol0 = Boolean(cells[0]);
      const hasOtherCols = cells.slice(1).some(Boolean);
      const isCol0WrapOnly = hasCol0 && !hasOtherCols && bodyRows.length > 0 && (
        /^[a-z0-9)）\]」』,，.。、]/.test(cells[0]) ||
        ((bodyRows[bodyRows.length - 1][0].match(/[（(「『]/g) || []).length > (bodyRows[bodyRows.length - 1][0].match(/[）)」』]/g) || []).length)
      );

      if (forceNewRow || bodyRows.length === 0 || (hasCol0 && !isCol0WrapOnly)) {
        bodyRows.push(cells);
        forceNewRow = false;
      } else {
        const prev = bodyRows[bodyRows.length - 1];
        for (let c = 0; c < colCount; c++) {
          if (cells[c]) prev[c] = joinTermCellLines(prev[c], cells[c]);
        }
      }
    }
    if (!bodyRows.length) {
      return saveCache(rawLines.map(formatTermLineCached).join(''));
    }

    const aligns = detectTermTableAligns(hasExplicitSep ? plains[sepIdx] : '', colCount, bodyRows);
    const alignCls = c => aligns[c] === 'num' ? ' class="is-num"' : aligns[c] === 'right' ? ' class="is-right"' : aligns[c] === 'center' ? ' class="is-center"' : '';
    const headHtml = `<thead><tr>${headerCells.map((c, idx) => `<th${alignCls(idx)}>${highlightTermInline(esc(c))}</th>`).join('')}</tr></thead>`;
    const bodyHtml = `<tbody>${bodyRows.map(r => `<tr>${r.map((c, idx) => `<td${alignCls(idx)}>${highlightTermInline(esc(c))}</td>`).join('')}</tr>`).join('')}</tbody>`;
    return saveCache(`<div class="term-table-block"><table class="term-table">${headHtml}${bodyHtml}</table></div>`);
  }

  // Fast FNV-1a 32-bit string hash (replaces storing 100KB full scrollback inside DOM data-main-sig attributes!)
  function fastHashStr(str) {
    let h = 0x811c9dc5;
    for (let i = 0; i < str.length; i++) {
      h ^= str.charCodeAt(i);
      h = Math.imul(h, 0x01000193);
    }
    return `${str.length}:${(h >>> 0).toString(36)}`;
  }

  // True LRU line HTML cache (4000 entries) so multi-pane 35ms streaming stays O(1) on unchanged lines!
  const termLineHtmlCache = new Map();
  function formatTermLineCached(rawLine) {
    const key = String(rawLine ?? '');
    if (key.length > 4096) return formatTermLineHTML(key);
    const hit = termLineHtmlCache.get(key);
    if (hit !== undefined) {
      termLineHtmlCache.delete(key);
      termLineHtmlCache.set(key, hit);
      return hit;
    }
    const html = formatTermLineHTML(key);
    if (termLineHtmlCache.size >= 4000) {
      let n = 0;
      for (const k of termLineHtmlCache.keys()) {
        termLineHtmlCache.delete(k);
        if (++n >= 600) break;
      }
    }
    termLineHtmlCache.set(key, html);
    return html;
  }

  function isTuiKeyboardFooter(tr) {
    if (!tr) return false;
    return /^Keyboard:\s*/i.test(tr) ||
      (/(?:↑\/↓|↑↓|←\/→)/.test(tr) && /(?:enter|select|view|toggle|esc|navigate|move|page|cancel|close|tab)/i.test(tr)) ||
      (/(?:Enter to select|Enter to confirm|Enter to view|Space to toggle|Esc to cancel|Esc to close|Esc to go back|Press Esc to)/i.test(tr) && tr.length < 160);
  }

  function isTuiMetaRow(tr) {
    if (!tr) return false;
    return /\b\d+\s+steps?\b/i.test(tr) ||
      /\b(?:just now|\d+[smhdw]\s+ago|\d+\s+(?:sec|min|hour|day|week)s?\s+ago)\b/i.test(tr);
  }

  const TUI_MODAL_HEADING_RE = /^(?:MCP Servers|Configure MCP Servers|Manage MCP servers|Select(?: a)? Model|Models|Skills|Hooks|Extensions|Permissions|Agents|Resume(?: Session| Conversation)?|Conversations|Settings|Help|Shortcuts)$/i;
  const TUI_MCP_ROW_RE = /^(\s*)(?:([>❯▸›])\s+)?([✓✔✗✘×○●⊘⚠⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷])\s+([A-Za-z0-9._:@/-]+)(.*)$/;
  const TUI_MCP_GROUP_RE = /^(?:Configured|Plugins|Global|Project|User|Local|Workspace|Builtin|Shared|Extensions|Marketplace)\b(?:\s*\([^)]+\))?$/i;
  const TUI_ACTION_BAR_RE = /^[ \t]{2,}(?:(?:\[[A-Za-z][A-Za-z0-9_-]*(?: [A-Za-z0-9_-]+){0,3}\]|[A-Za-z][A-Za-z0-9_-]*(?: [A-Za-z0-9_-]+){0,3})(?:[ \t]{2,}|$)){1,6}$/;

  function extractTermTUIPanel(lines) {
    if (!lines || lines.length < 3) return null;
    let ftIdx = -1;
    let nonEmptySeen = 0;
    for (let k = lines.length - 1; k >= Math.max(0, lines.length - 14); k--) {
      const tr = stripAnsiPlain(lines[k]).trim();
      if (!tr) continue;
      if (isTuiKeyboardFooter(tr)) { ftIdx = k; break; }
      if (/^\[\d+-\d+\s+of\s+\d+\s+items?\]$/i.test(tr) || isTermRuleLine(tr)) continue;
      nonEmptySeen++;
      if (nonEmptySeen > 3) break;
    }
    // Fallback: if an explicit MCP Servers heading + >=2 MCP server rows sit near the bottom even when footer scrolled off, keep rendering it!
    let synthesizedFooter = false;
    if (ftIdx < 2) {
      let headIdx = -1;
      let mcpRowCnt = 0;
      for (let k = lines.length - 1; k >= Math.max(0, lines.length - 48); k--) {
        const rawP = stripAnsiPlain(lines[k]);
        const tr = rawP.trim();
        if (!tr) continue;
        const mRow = rawP.match(TUI_MCP_ROW_RE);
        if (mRow && !/^(?:Explored|Ran|Read|Called|Used|Edited|Wrote|Searched|Thought|Running|Listed|Created|Updated|Deleted)$/i.test(mRow[4])) {
          mcpRowCnt++;
        }
        if (/^(?:MCP Servers|Configure MCP Servers|Manage MCP servers)$/i.test(tr)) { headIdx = k; break; }
      }
      if (headIdx >= 0 && mcpRowCnt >= 2) {
        ftIdx = lines.length - 1;
        synthesizedFooter = true;
      } else {
        return null;
      }
    }

    let startIdx = Math.max(0, ftIdx - 120);
    let trimAboveTo = -1;
    const minScan = Math.max(0, ftIdx - 120);
    for (let k = ftIdx - 1; k >= minScan; k--) {
      const tr = stripAnsiPlain(lines[k]).trim();
      if (!tr) continue;
      if (TUI_MODAL_HEADING_RE.test(tr)) {
        startIdx = k;
        let a = k - 1;
        while (a >= 0 && !stripAnsiPlain(lines[a]).trim()) a--;
        trimAboveTo = a + 1;
        break;
      }
      if (isTermRuleLine(tr)) {
        startIdx = k + 1;
        let a = k - 1;
        while (a >= 0 && !stripAnsiPlain(lines[a]).trim()) a--;
        if (a >= 0 && /^[>❯]\s*$/.test(stripAnsiPlain(lines[a]).trim())) {
          a--;
          while (a >= 0 && !stripAnsiPlain(lines[a]).trim()) a--;
          if (a >= 0 && isTermRuleLine(stripAnsiPlain(lines[a]).trim())) a--;
        }
        trimAboveTo = a + 1;
        break;
      }
      if (/^[>❯]\s*$/.test(tr) && k < ftIdx - 2) {
        startIdx = k + 1;
        trimAboveTo = k;
        break;
      }
      // Hard stop at clear non-modal banner/conversation lines so prior chat is never swallowed into a modal panel!
      if (/[▄▀█]{3,}/.test(tr) ||
          /^(?:Auto mode:|Welcome to the |Bypass permissions|Plan mode:)/i.test(tr) ||
          /^[●○▸▾▶▼]\s+(?:Thought|Explored|Ran|Used|Called|Read|Edited|Wrote|Searched|Running)\b/i.test(tr)) {
        startIdx = k + 1;
        while (startIdx < ftIdx && !stripAnsiPlain(lines[startIdx]).trim()) startIdx++;
        trimAboveTo = k + 1;
        break;
      }
    }
    const panelLines = lines.slice(startIdx, ftIdx + 1).map(stripAnsiPlain);
    if (synthesizedFooter) {
      panelLines.push('Keyboard: ↑/↓ navigate  Enter select  Esc go back');
    }
    const hasPickerCue = panelLines.some(l => /^\s*[>❯▸›]\s+\S/.test(l)) ||
      panelLines.some(l => /\(tab to cycle\)|^\[\d+-\d+\s+of\s+\d+/i.test(l.trim())) ||
      panelLines.some(l => TUI_MODAL_HEADING_RE.test(l.trim())) ||
      panelLines.some(l => TUI_MCP_ROW_RE.test(l));
    if (!hasPickerCue) return null;

    const beforeLines = trimAboveTo >= 0 ? lines.slice(0, trimAboveTo) : lines.slice(0, startIdx);
    const afterLines = lines.slice(ftIdx + 1);
    return { beforeLines, panelLines, afterLines };
  }

  function renderTermTUIFooterHTML(footerRaw) {
    const ftClean = String(footerRaw || '').replace(/^Keyboard:\s*/i, '');
    const kbdPairs = ftClean.split(/\s{2,}/).map(x => x.trim()).filter(Boolean);
    const mapKbdAct = k => {
      const kl = k.toLowerCase();
      if (kl === '↑/↓' || kl === '↑↓') return 'down';
      if (kl === '←/→' || kl === '←→') return 'right';
      if (kl === 'enter') return 'enter';
      if (kl === 'tab') return 'tab';
      if (kl === 'esc') return 'esc';
      return '';
    };
    return kbdPairs.map(pair => {
      const m = pair.match(/^(\S+)\s+(.+)$/);
      if (!m) return `<span class="term-tui-kbd">${esc(pair)}</span>`;
      const act = mapKbdAct(m[1]);
      return `<button type="button" class="term-tui-kbd"${act ? ` data-tui-kbd="${act}"` : ''}><kbd>${esc(m[1])}</kbd><span>${esc(m[2])}</span></button>`;
    }).join('');
  }

  function parseTuiActionBar(raw) {
    if (!raw || !raw.includes('[') || !TUI_ACTION_BAR_RE.test(raw)) return null;
    const toks = raw.trim().split(/\s{2,}/).map(x => x.trim()).filter(Boolean);
    if (!toks.length) return null;
    let activeIdx = -1;
    const actions = toks.map((tk, idx) => {
      const m = tk.match(/^\[([^\]]+)\]$/);
      if (m) {
        activeIdx = idx;
        return { label: m[1].trim(), active: true };
      }
      return { label: tk, active: false };
    });
    if (activeIdx < 0) return null;
    return { actions, activeIdx };
  }

  function parseMcpServerDetail(restRaw) {
    let rest = String(restRaw || '').trim();
    const badges = [];
    // Extract leading bracketed tags such as [Authed], [Auth Needed], [Disabled]
    while (rest) {
      const bm = rest.match(/^\[([^\]]+)\]\s*/);
      if (!bm) break;
      const lbl = bm[1].trim();
      const low = lbl.toLowerCase();
      const cls = /auth needed|expired|unauth|error|fail/.test(low)
        ? 'is-warn'
        : /authed|connected|ready|ok/.test(low)
          ? 'is-ok'
          : /disab|off/.test(low)
            ? 'is-off'
            : '';
      badges.push({ label: lbl, cls });
      rest = rest.slice(bm[0].length).trim();
    }
    let tools = '';
    let error = '';
    let stateText = '';
    if (/^Tools:\s*/i.test(rest)) {
      tools = rest.replace(/^Tools:\s*/i, '').trim();
    } else if (/^error:\s*/i.test(rest)) {
      error = rest.replace(/^error:\s*/i, '').trim();
    } else if (/^(?:initializing|connecting|loading|restarting|authenticating)/i.test(rest)) {
      stateText = rest;
      badges.push({ label: rest, cls: 'is-init' });
    } else if (/^(?:disabled|disconnected|stopped)\b/i.test(rest)) {
      stateText = rest;
      badges.push({ label: rest, cls: 'is-off' });
    } else if (rest) {
      tools = rest;
    }
    return { badges, tools, error, stateText };
  }

  function renderMcpTUIPanelHTML(panelLines) {
    const footerRaw = panelLines[panelLines.length - 1].trim();
    const inner = panelLines.slice(0, -1);

    let titleText = 'MCP Servers';
    const entries = []; // { kind: 'group', label, path } | { kind: 'server', idx, selected, icon, statusCls, name, badges, tools, error, actions }
    let serverCount = 0;
    let lastServer = null;

    for (let i = 0; i < inner.length; i++) {
      const raw = inner[i];
      const tr = raw.trim();
      if (!tr) continue;

      if (entries.length === 0 && /^(?:MCP Servers|Configure MCP Servers|Manage MCP servers)$/i.test(tr)) {
        titleText = tr;
        continue;
      }

      // Expanded inline action bar directly below a selected server (e.g. "    [Restart]   Disable")
      const actBar = parseTuiActionBar(raw);
      if (actBar && lastServer) {
        entries.forEach(e => { if (e.kind === 'server') e.selected = false; });
        lastServer.actions = actBar;
        lastServer.selected = true;
        continue;
      }

      // Section group header (e.g. "Configured (~\.gemini\config\mcp_config.json)", "Plugins (~\.gemini\config\plugins)")
      const leadSpaces = (raw.match(/^(\s*)/)?.[1] || '').length;
      if (leadSpaces <= 1 && !/^[>❯▸›✓✔✗✘×○●⊘⚠⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷]/.test(tr) &&
          (TUI_MCP_GROUP_RE.test(tr) || /^[A-Z][A-Za-z0-9 _-]{1,28}\s*\([^)]+\)$/.test(tr))) {
        const gm = tr.match(/^([^(]+?)(?:\s*\(([^)]+)\))?$/);
        entries.push({
          kind: 'group',
          label: (gm?.[1] || tr).trim(),
          path: (gm?.[2] || '').trim(),
        });
        lastServer = null;
        continue;
      }

      // Standard MCP server row: optional cursor (`>`), status icon (`✓`/`✗`/`⣾`/`○`), name, detail
      const mRow = raw.match(TUI_MCP_ROW_RE);
      if (mRow) {
        const [, , ptr, icon, name, rest] = mRow;
        const selected = Boolean(ptr);
        const isOk = icon === '✓' || icon === '✔' || icon === '●';
        const isErr = icon === '✗' || icon === '✘' || icon === '×' || icon === '⚠';
        const isInit = /[\u2800-\u28FF]/.test(icon);
        const statusCls = isOk ? 'is-ok' : isErr ? 'is-err' : isInit ? 'is-init' : 'is-off';
        const detail = parseMcpServerDetail(rest);
        const item = {
          kind: 'server',
          idx: serverCount++,
          selected,
          icon: isInit ? '◌' : icon,
          statusCls,
          name,
          badges: detail.badges,
          tools: detail.tools,
          error: detail.error,
          actions: null,
        };
        entries.push(item);
        lastServer = item;
        continue;
      }

      // Fallback selectable row without icon (e.g., ">  some-server  disabled" or ">  + Add server")
      const mPlainSel = raw.match(/^(\s*)([>❯▸›])\s+(\S+)(.*)$/);
      if (mPlainSel) {
        const [, , , name, rest] = mPlainSel;
        const detail = parseMcpServerDetail(rest);
        const item = {
          kind: 'server',
          idx: serverCount++,
          selected: true,
          icon: '•',
          statusCls: 'is-off',
          name,
          badges: detail.badges,
          tools: detail.tools,
          error: detail.error,
          actions: null,
        };
        entries.push(item);
        lastServer = item;
        continue;
      }

      // Wrapped continuation of the preceding server's error message or Tools list (never create bogus items!)
      if (lastServer) {
        if (lastServer.error) {
          lastServer.error = joinTermCellLines(lastServer.error, tr);
        } else if (lastServer.tools) {
          lastServer.tools = joinTermCellLines(lastServer.tools, tr);
        } else if (/^error:/i.test(tr) || lastServer.statusCls === 'is-err') {
          lastServer.error = joinTermCellLines(lastServer.error, tr.replace(/^error:\s*/i, ''));
        } else {
          lastServer.tools = joinTermCellLines(lastServer.tools, tr);
        }
      }
    }

    const servers = entries.filter(e => e.kind === 'server');
    const selIdx = Math.max(0, servers.findIndex(s => s.selected));
    if (servers.length && !servers.some(s => s.selected)) {
      servers[0].selected = true;
    }

    const okCnt = servers.filter(s => s.statusCls === 'is-ok').length;
    const errCnt = servers.filter(s => s.statusCls === 'is-err').length;
    const initCnt = servers.filter(s => s.statusCls === 'is-init').length;
    const statsParts = [];
    if (servers.length) statsParts.push(`<span class="term-tui-mcp-stat">${servers.length} 个服务</span>`);
    if (okCnt) statsParts.push(`<span class="term-tui-mcp-stat is-ok">${okCnt} 已连接</span>`);
    if (initCnt) statsParts.push(`<span class="term-tui-mcp-stat is-init">${initCnt} 启动中</span>`);
    if (errCnt) statsParts.push(`<span class="term-tui-mcp-stat is-err">${errCnt} 异常</span>`);

    const bodyHtml = entries.map(ent => {
      if (ent.kind === 'group') {
        return `<div class="term-tui-group"><span class="term-tui-group-lbl">${esc(ent.label)}</span>${ent.path ? `<span class="term-tui-group-path">${esc(ent.path)}</span>` : ''}</div>`;
      }
      const badgeHtml = ent.badges.map(b => `<span class="term-tui-mcp-badge ${b.cls}">${esc(b.label)}</span>`).join('');
      const toolsHtml = ent.tools
        ? `<div class="term-tui-mcp-tools"><span class="term-tui-mcp-k">Tools</span><span>${esc(ent.tools)}</span></div>`
        : '';
      const errHtml = ent.error
        ? `<div class="term-tui-mcp-err">${esc(ent.error)}</div>`
        : '';
      const actionsHtml = ent.actions
        ? `<div class="term-tui-actions">${ent.actions.actions.map((a, aIdx) => {
            const delta = aIdx - ent.actions.activeIdx;
            const isDanger = /disable|remove|delete|disconnect/i.test(a.label);
            return `<button type="button" class="term-tui-act-btn${a.active ? ' is-active' : ''}${isDanger ? ' is-danger' : ''}" data-tui-act-delta="${delta}">${esc(a.label)}</button>`;
          }).join('')}</div>`
        : '';
      return `<div class="term-tui-mcp-row">
        <button type="button" class="term-tui-item${ent.selected ? ' is-selected' : ''}" data-tui-pick-idx="${ent.idx}" data-tui-cur-idx="${selIdx}" title="点击定位，双击展开操作">
          <div class="term-tui-mcp-head">
            <span class="term-tui-ptr">${ent.selected ? '›' : ''}</span>
            <span class="term-tui-mcp-st ${ent.statusCls}">${esc(ent.icon)}</span>
            <span class="term-tui-mcp-name">${esc(ent.name)}</span>
            ${badgeHtml}
          </div>
          ${toolsHtml}
          ${errHtml}
        </button>
        ${actionsHtml}
      </div>`;
    }).join('');

    return `<div class="term-tui-panel is-mcp" data-tui-sel-idx="${selIdx}">
      <div class="term-tui-hd">
        <span class="term-tui-title">${esc(titleText)}</span>
        <div class="term-tui-mcp-stats">${statsParts.join('')}</div>
      </div>
      <div class="term-tui-list">${bodyHtml}</div>
      <div class="term-tui-ft">${renderTermTUIFooterHTML(footerRaw)}</div>
    </div>`;
  }

  function renderTermTUIPanelHTML(panelLines) {
    const isMcp = panelLines.some(l => /^(?:MCP Servers|Configure MCP Servers|Manage MCP servers)$/i.test(l.trim())) ||
      panelLines.filter(l => TUI_MCP_ROW_RE.test(l) && /(?:Tools:|initializing\.\.\.|error:|\[Auth)/i.test(l)).length >= 2;
    if (isMcp) {
      return renderMcpTUIPanelHTML(panelLines);
    }

    const footerRaw = panelLines[panelLines.length - 1].trim();
    const inner = panelLines.slice(0, -1);

    let tabsHtml = '';
    let titleText = '';
    let searchText = '';
    let pagerText = '';
    const items = [];
    let headerDone = false;

    for (let i = 0; i < inner.length; i++) {
      const raw = inner[i];
      const tr = raw.trim();
      if (!tr) continue;
      if (/^\[\d+-\d+\s+of\s+\d+\s+items?\]$/i.test(tr)) {
        pagerText = tr;
        continue;
      }
      if (!headerDone && /\(tab to cycle\)/i.test(tr)) {
        const beforeParen = tr.replace(/\(tab to cycle\)/i, '').trim();
        const tabNames = beforeParen.split(/\s{2,}/).filter(Boolean);
        tabsHtml = `<div class="term-tui-tabs">${tabNames.map((nm, ti) =>
          `<button type="button" class="term-tui-tab${ti === 0 ? ' is-active' : ''}" data-tui-kbd="tab">${esc(nm)}</button>`
        ).join('')}<span class="term-tui-tab-hint">(tab to cycle)</span></div>`;
        continue;
      }
      if (!headerDone && /^(?:Type to search|Search\b|Filter\b)/i.test(tr)) {
        searchText = tr;
        headerDone = true;
        continue;
      }
      if (!headerDone && items.length === 0 && !/^[>❯]\s+/.test(tr) && !isTuiMetaRow(tr) && tr.length <= 48 && !/\[CURRENT\]/i.test(tr)) {
        if (!titleText) {
          titleText = tr;
          continue;
        }
      }
      headerDone = true;

      if (items.length > 0 && isTuiMetaRow(tr) && !/^[>❯]\s+/.test(tr)) {
        const parts = tr.split(/\s{2,}/).map(x => x.trim()).filter(Boolean);
        items[items.length - 1].meta.push(...parts);
        continue;
      }
      const leadSpaces = (raw.match(/^(\s*)/)?.[1] || '').length;
      if (items.length > 0 && leadSpaces >= 4 && !/^[>❯●○]\s+/.test(tr) && !/\[CURRENT\]/.test(tr) && !/^\d+\.\s/.test(tr) && items[items.length - 1].rawLead < leadSpaces - 1) {
        items[items.length - 1].meta.push(tr);
        continue;
      }

      const selected = /^[>❯]\s+/.test(tr);
      const label = selected ? tr.replace(/^[>❯]\s+/, '') : tr;
      items.push({ selected, label, meta: [], rawLead: leadSpaces });
    }

    const selIdx = Math.max(0, items.findIndex(it => it.selected));
    const listHtml = items.map((it, idx) => {
      const hasCur = /\[CURRENT\]/i.test(it.label);
      const cleanLbl = it.label.replace(/\[CURRENT\]\s*/i, '').trim();
      const metaHtml = it.meta.length
        ? `<div class="term-tui-meta">${it.meta.map((m, mi) => {
            const isRepo = mi === 0 && it.meta.length >= 2 && !/\d+\s+steps?|ago|just now/i.test(m);
            return `<span class="term-tui-meta-chip${isRepo ? ' is-repo' : ''}">${esc(m)}</span>`;
          }).join('')}</div>`
        : '';
      return `<button type="button" class="term-tui-item${it.selected ? ' is-selected' : ''}" data-tui-pick-idx="${idx}" data-tui-cur-idx="${selIdx}" title="点击定位，双击回车选中">
        <div class="term-tui-item-main">
          <span class="term-tui-ptr">${it.selected ? '›' : ''}</span>
          ${hasCur ? '<span class="term-tui-cur">CURRENT</span>' : ''}
          <span>${esc(cleanLbl)}</span>
        </div>
        ${metaHtml}
      </button>`;
    }).join('');

    const hdHtml = (tabsHtml || titleText)
      ? `<div class="term-tui-hd">${titleText ? `<span class="term-tui-title">${esc(titleText)}</span>` : ''}${tabsHtml}</div>`
      : '';
    return `<div class="term-tui-panel" data-tui-sel-idx="${selIdx}">
      ${hdHtml}
      ${searchText ? `<div class="term-tui-search">${esc(searchText)}</div>` : ''}
      <div class="term-tui-list">${listHtml}</div>
      ${pagerText ? `<div class="term-tui-pager">${esc(pagerText)}</div>` : ''}
      <div class="term-tui-ft">${renderTermTUIFooterHTML(footerRaw)}</div>
    </div>`;
  }

  function renderTermCodeBlockHTML(lang, rawCodeLines, isUnclosed) {
    // Strip ANSI escapes inside fenced code blocks & dedent common leading spaces from indented CLI replies
    const cleanLines = rawCodeLines.map(l => stripAnsiPlain(l));
    let minIndent = Infinity;
    for (const ln of cleanLines) {
      if (!ln.trim()) continue;
      const lead = (ln.match(/^(\s*)/)?.[1] || '').length;
      if (lead < minIndent) minIndent = lead;
    }
    const dedented = (minIndent > 0 && minIndent < Infinity)
      ? cleanLines.map(ln => (ln.trim() ? ln.slice(minIndent) : ''))
      : cleanLines;
    const isDiff = /^(?:diff|patch)$/i.test(lang);
    const bodyHtml = isDiff
      ? dedented.map(ln => {
          if (/^@@\s/.test(ln)) return `<span class="t-code-diff-hunk">${esc(ln)}</span>`;
          if (/^\+(?!\+\+)/.test(ln)) return `<span class="t-code-diff-add">${esc(ln)}</span>`;
          if (/^-(?!--)/.test(ln)) return `<span class="t-code-diff-del">${esc(ln)}</span>`;
          return esc(ln);
        }).join('\n')
      : esc(dedented.join('\n'));
    const langLbl = lang || (isDiff ? 'diff' : 'code');
    return `<div class="term-code-block"><div class="term-code-hd"><span class="term-code-lang">${esc(langLbl)}${isUnclosed ? ' · 输出中' : ''}</span><button type="button" class="term-code-copy" data-copy-code="1">复制代码</button></div><pre class="term-code-pre">${bodyHtml}</pre></div>`;
  }

  function isTermPromptStartLine(rawLine) {
    const line = String(rawLine ?? '');
    if (line.includes('\x1b')) return false;
    const tr = line.trim();
    if (!/^[>❯]\s+\S/.test(tr)) return false;
    // Exclude indented Markdown blockquotes and column-0 Markdown blockquotes (`> **`, `` > ` ``, `> [!NOTE]`, `> >`)
    if (/^\s{2,}>\s+/.test(line)) return false;
    if (/^>\s+(?:`|\*\*|\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]|>)/.test(line)) return false;
    return true;
  }

  function isTermPromptContinuationLine(rawLine) {
    const line = String(rawLine ?? '');
    if (line.includes('\x1b')) return false;
    // Real CLI multi-line / wrapped user prompts align under the text after `> ` (2-4 leading spaces).
    // Reject column-0 assistant paragraphs and deeper indented sub-bullets (e.g. "      • 场景：...").
    if (!/^ {2,4}\S/.test(line)) return false;
    const tr = line.trim();
    if (!tr) return false;
    if (isTermRuleLine(tr) || /^(?:[-*_]\s*){3,}$/.test(tr)) return false;
    if (/^[-─━═]{3,}\s+/.test(tr)) return false;
    if (/^[>❯]\s/.test(tr) || /^[>❯]$/.test(tr)) return false;
    // Stop at any assistant/tool/bullet/status/structural markers so replies are never absorbed into user prompt highlight!
    if (/^[●•▪◦✓✔✗✘✖×⚠○◯◌◐◑◒◓\u2800-\u28FF▸▾▶▼└╰⎿├]/.test(tr)) return false;
    if (/^[┌╭╔└╰╚│║]/.test(tr) || isTermAsciiTableLine(line, false)) return false;
    if (/^\s*(?:`{3,}|~{3,})/.test(line) || /^diff --git\s|^@@\s+-\d+/.test(tr)) return false;
    if (/^(?:Statusline Error|Tip:|Auto mode:|Plan mode:|Bypass permissions|Welcome to\b)/i.test(tr)) return false;
    if (/[▄▀█]{3,}/.test(tr)) return false;
    return true;
  }

  function isTermPromptBoundaryLine(rawLine) {
    const plain = stripAnsiPlain(rawLine || '');
    const tr = plain.trim();
    if (!tr) return true;
    if (isTermRuleLine(tr) || /^[>❯](?:\s|$)/.test(tr)) return true;
    if (/^[●✓✔✗✘✖×⚠○◯◌◐◑◒◓\u2800-\u28FF▸▾▶▼└╰⎿├]/.test(tr)) return true;
    if (/^[\uE0B0-\uE0B7]/.test(tr)) return true;
    return false;
  }

  function isTermFenceAutoCloseBoundary(rawLine, fenceIndent, codeLinesCount) {
    const plain = stripAnsiPlain(rawLine || '');
    const tr = plain.trim();
    if (!tr) return false;
    if (isFullWidthTermRuleLine(plain)) return true;
    if (/^[\uE0B0-\uE0B7]/.test(tr)) return true;
    if (/^[>❯]\s+\S/.test(tr) && !/^\s{2,}>/.test(plain)) return true;
    if (/^[●○✓✔✗✘✖×⚠▸▾▶▼]\s+(?:Thought|Explored|Ran|Used|Called|Read|Edited|Wrote|Searched|Listed|Created|Updated|Deleted|Agent)\b/i.test(tr)) return true;
    // If an indented Markdown fence (`     ```java`) was sliced mid-block before TUI prose/bullets resumed (`• ...`, `3. ...`), stop before the bullet!
    if (fenceIndent >= 2 && codeLinesCount >= 1 && (/^[•]\s+\S/.test(tr) || (/^\s{0,2}\d+\.\s+[\u4e00-\u9fff]/.test(plain)))) {
      return true;
    }
    return false;
  }

  function renderTermQuoteBlockHTML(quoteInnerLines) {
    const body = quoteInnerLines.map(ln => {
      const tr = ln.trim();
      if (!tr) return '<div class="term-quote-gap"></div>';
      const mBul = ln.match(/^(\s*)([-*•])\s+(.*)$/);
      if (mBul) {
        return `<div class="term-quote-line">${esc(mBul[1])}<span class="t-bullet">•</span> ${highlightTermInline(esc(mBul[3]))}</div>`;
      }
      const mNum = ln.match(/^(\s*)(\d+\.)\s+(.*)$/);
      if (mNum) {
        return `<div class="term-quote-line">${esc(mNum[1])}<span class="t-num">${esc(mNum[2])}</span> ${highlightTermInline(esc(mNum[3]))}</div>`;
      }
      return `<div class="term-quote-line">${highlightTermInline(esc(ln))}</div>`;
    }).join('');
    return `<div class="term-quote-block">${body}</div>`;
  }

  function renderTermMainLinesHTML(lines, isRunning) {
    const tui = extractTermTUIPanel(lines);
    const renderPlainRun = seg => {
      // Collapse consecutive blinking `●`/`○`/spinner active tool/timer redraws (and trailing ConPTY garbage after `(ctrl+o to expand)`)
      const deduped = [];
      let lastBlinkKey = '';
      let lastBlinkIdx = -1;
      for (let k = 0; k < seg.length; k++) {
        let rawLine = String(seg[k] || '');
        const pLine = stripAnsiPlain(rawLine);
        const expIdx = pLine.indexOf('(ctrl+o to expand)');
        if (expIdx >= 0 && pLine.slice(expIdx + 18).trim() !== '') {
          const rawPos = rawLine.indexOf('(ctrl+o to expand)');
          if (rawPos >= 0) rawLine = rawLine.slice(0, rawPos + 18);
        }
        const trLine = stripAnsiPlain(rawLine).trim();
        if (/^[●○◯◌◐◑◒◓⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷✶✻✽✢✳]\s+\S/.test(trLine)) {
          // Normalize ticking elapsed-time suffixes (`(12s)` / `for 12s, 400 tokens`) so timer redraws collapse cleanly!
          const bKey = trLine.slice(1).trim()
            .replace(/\s*\((?:\d+h\s*)?(?:\d+m\s*)?\d+(?:\.\d+)?s[^)]*\)\s*$/i, '')
            .replace(/\bfor\s+(?:\d+m\s*)?\d+(?:\.\d+)?s(?:,\s*\d+\s*tokens)?\s*$/i, '')
            .trim();
          if (bKey && bKey === lastBlinkKey && lastBlinkIdx >= 0) {
            while (deduped.length - 1 > lastBlinkIdx) {
              const tailT = stripAnsiPlain(deduped[deduped.length - 1] || '').trim();
              if (!tailT || tailT === '●' || tailT === '○') deduped.pop();
              else break;
            }
            if (trLine.startsWith('● ') || !stripAnsiPlain(deduped[lastBlinkIdx] || '').trim().startsWith('● ')) {
              deduped[lastBlinkIdx] = rawLine;
            }
            continue;
          }
          lastBlinkKey = bKey;
          lastBlinkIdx = deduped.length;
          deduped.push(rawLine);
          continue;
        }
        if (!trLine || trLine === '●' || trLine === '○') {
          deduped.push(rawLine);
          continue;
        }
        lastBlinkKey = '';
        lastBlinkIdx = -1;
        deduped.push(rawLine);
      }
      seg = deduped;
      // Collapse excessive consecutive blank lines (>1) for crisp visual rhythm
      const out = [];
      let i = 0;
      let blankRun = 0;
      while (i < seg.length) {
        const plainCur = stripAnsiPlain(seg[i] || '');
        const trCur = plainCur.trim();
        if (!trCur) {
          blankRun++;
          if (blankRun <= 1 && out.length > 0) {
            out.push('<div class="term-line is-blank"></div>');
          }
          i++;
          continue;
        }
        // Skip stray mid-stream ConPTY Powerline statusline rows (e.g. "\uE0B6 🤖 Gemini ... \uE0B4" or orphan "\uE0B4")
        if (/^[\uE0B0-\uE0B7\s]+$/.test(trCur) || (/^[\uE0B0-\uE0B7]/.test(trCur) && isPowerlineStatusLine(trCur))) {
          i++;
          continue;
        }
        blankRun = 0;

        // 1. Fenced code blocks (``` / ```` / ~~~) — with boundary auto-close so an unclosed fence
        //    from a mid-stream frame or spliced transcript can NEVER swallow the rest of the conversation!
        const fenceOpen = plainCur.match(/^(\s*)(`{3,}|~{3,})([A-Za-z0-9_.+-]*)(?:\s+[^\r\n`~]*)?\s*$/);
        if (fenceOpen) {
          const fenceIndent = fenceOpen[1].length;
          const fenceChar = fenceOpen[2][0];
          const fenceLen = fenceOpen[2].length;
          const lang = fenceOpen[3] || '';
          const closeRe = new RegExp(`^\\s*${fenceChar === '~' ? '~' : '`'}{${fenceLen},}\\s*$`);
          const codeLines = [];
          i++;
          let closed = false;
          let hitBoundary = false;
          while (i < seg.length) {
            if (closeRe.test(stripAnsiPlain(seg[i] || ''))) {
              closed = true;
              i++;
              break;
            }
            if (isTermFenceAutoCloseBoundary(seg[i], fenceIndent, codeLines.length)) {
              hitBoundary = true;
              break;
            }
            codeLines.push(String(seg[i] || ''));
            i++;
          }
          if (hitBoundary) {
            while (codeLines.length && !stripAnsiPlain(codeLines[codeLines.length - 1]).trim()) codeLines.pop();
          }
          // Skip orphaned closing fence (` ``` ` with no lang & no code before a turn boundary)
          if (!closed && !lang && codeLines.length === 0) {
            continue;
          }
          const showStreaming = !closed && !hitBoundary && Boolean(isRunning) && i >= seg.length;
          out.push(renderTermCodeBlockHTML(lang, codeLines, showStreaming));
          continue;
        }

        // 2. Single-column framed Unicode box cards (╭─ Title ──╮ ... │ ... │ ... ╰───╯)
        const box = extractTermBoxBlock(seg, i);
        if (box) {
          out.push(renderTermBoxBlockHTML(box));
          i = box.nextIdx;
          continue;
        }

        // 3. Multi-column ASCII / Unicode / Markdown tables
        if (isTermAsciiTableLine(seg[i], false)) {
          const tbl = [seg[i]];
          i++;
          while (i < seg.length && isTermAsciiTableLine(seg[i], true)) {
            tbl.push(seg[i]);
            i++;
          }
          if (tbl.length >= 2) {
            out.push(renderTermTableBlockHTML(tbl));
          } else {
            out.push(formatTermLineCached(tbl[0]));
          }
          continue;
        }

        // 3.5. Markdown / CLI blockquotes:
        //   (a) Unified `│ ...` / bare `│` assistant quote blocks (from transcript formatter or Antigravity TUI)
        if (/^\s*│(?:\s+|$)/.test(plainCur) && !/^\s*│\s+\d+\s+[+-]\s/.test(plainCur) && !/^\s*│(?:[^│]*│){1,}/.test(plainCur)) {
          const qLines = [];
          let j = i;
          while (j < seg.length) {
            const pj = stripAnsiPlain(seg[j] || '');
            const tj = pj.trim();
            if (!tj) {
              // Allow single blank line between consecutive `│ ` quote paragraphs
              if (j + 1 < seg.length && /^\s*│(?:\s+|$)/.test(stripAnsiPlain(seg[j + 1] || '')) && !/^\s*│(?:[^│]*│){1,}/.test(stripAnsiPlain(seg[j + 1] || ''))) {
                qLines.push('');
                j++;
                continue;
              }
              break;
            }
            const mQ = pj.match(/^\s*│(?:\s?(.*))?$/);
            if (!mQ || pj.indexOf('│', pj.indexOf('│') + 1) >= 0) break;
            qLines.push(mQ[1] || '');
            j++;
          }
          // Only upgrade to rich quote card when >=2 lines OR a non-trivial prose quote (keeps short single-line tool gutters as t-gutter-line)
          const nonEmptyQ = qLines.filter(x => x.trim());
          if (nonEmptyQ.length >= 2 || (nonEmptyQ.length === 1 && /[\u4e00-\u9fff]{4,}|^@\S+/.test(nonEmptyQ[0]))) {
            out.push(renderTermQuoteBlockHTML(qLines));
            i = j;
            continue;
          }
        }
        //   (b) Legacy pre-fix Markdown `> ` blockquote blocks (detected by consecutive `> ` lines + bare `>` separators!)
        if (/^>\s+\S/.test(plainCur) && !plainCur.includes('\x1b')) {
          let j = i;
          let hasBareGt = false;
          let gtContentLines = 0;
          const qLines = [];
          while (j < seg.length) {
            const pj = stripAnsiPlain(seg[j] || '');
            if (pj.trim() === '>') {
              hasBareGt = true;
              qLines.push('');
              j++;
              continue;
            }
            const mGt = pj.match(/^>\s+(.*)$/);
            if (mGt) {
              gtContentLines++;
              qLines.push(mGt[1]);
              j++;
              continue;
            }
            break;
          }
          if (hasBareGt && gtContentLines >= 2) {
            out.push(renderTermQuoteBlockHTML(qLines));
            i = j;
            continue;
          }
        }

        // 4. Multi-line user prompt block (`> line 1\n  line 2\n  line 3`) -> wrap ALL lines in one unified blue bubble,
        // ONLY when cleanly bounded by an AI turn-start marker / blank line (never absorb unseparated AI replies!).
        if (isTermPromptStartLine(seg[i])) {
          const startLine = String(seg[i] || '');
          const cand = [startLine];
          let j = i + 1;
          while (j < seg.length && cand.length < 60 && isTermPromptContinuationLine(seg[j])) {
            cand.push(String(seg[j] || ''));
            j++;
          }
          let acceptMulti = false;
          if (cand.length > 1) {
            if (j < seg.length) {
              acceptMulti = isTermPromptBoundaryLine(seg[j]) || cand.length >= 60;
            } else {
              const l1 = startLine.trim();
              const l2 = cand[1].trim();
              const openBr = (l1.match(/[（(【「『]/g) || []).length > (l1.match(/[）)】」』]/g) || []).length;
              const numCont = /^(?:[>❯]\s+)?1[.、)]\s*/.test(l1) && /^2[.、)]\s*/.test(l2);
              const startsList = /^(?:1[.、)]|[-*])\s*/.test(l2);
              const colonCont = /[：:]\s*$/.test(l1);
              const looksLikeAiReply = /^(?:已确认|收到|可以验收|已完成|没有绝对|好的|明白|下面|以下是|核心结论|总结|结论)/.test(l2);
              acceptMulti = (openBr || numCont || startsList || colonCont) && !looksLikeAiReply;
            }
          }
          if (acceptMulti) {
            const inner = cand.map(pl => highlightTermInline(esc(pl))).join('\n');
            out.push(`<div class="term-line t-prompt t-prompt-multi">${inner}</div>`);
            i = j;
          } else {
            out.push(formatTermLineCached(startLine));
            i++;
          }
          continue;
        }

        out.push(formatTermLineCached(seg[i]));
        i++;
      }
      while (out.length && out[out.length - 1] === '<div class="term-line is-blank"></div>') out.pop();
      return out.join('');
    };
    if (!tui) return renderPlainRun(lines);
    return renderPlainRun(tui.beforeLines) + renderTermTUIPanelHTML(tui.panelLines) + renderPlainRun(tui.afterLines);
  }

  function autoGrowTextarea(el) {
    if (!el || el.tagName !== 'TEXTAREA') return;
    const val = el.value || '';
    const maxH = el.classList.contains('m-chat-input') ? 132 : 168;
    // Fast-path for short single-line input: zero forced layout/reflow per keystroke!
    if (!val.includes('\n') && val.length < 48) {
      if (el.style.height) el.style.height = '';
      el._agPrevLen = val.length;
      el._agPrevNl = 0;
      return;
    }
    const nl = (val.match(/\n/g) || []).length;
    if (el._agPrevLen !== undefined && val.length >= el._agPrevLen && nl === el._agPrevNl && el.style.height) {
      const sh = el.scrollHeight;
      if (sh <= el.clientHeight + 2) {
        el._agPrevLen = val.length;
        return;
      }
      el.style.height = Math.min(sh, maxH) + 'px';
      el._agPrevLen = val.length;
      return;
    }
    el.style.height = 'auto';
    el.style.height = Math.min(el.scrollHeight, maxH) + 'px';
    el._agPrevLen = val.length;
    el._agPrevNl = nl;
  }

  function shiftOptimisticTuiSelection(container, delta) {
    if (!container || !delta) return;
    const panel = container.querySelector('.term-tui-panel');
    if (!panel) return;
    const items = [...panel.querySelectorAll('.term-tui-item')];
    if (!items.length) return;
    const cur = Math.max(0, items.findIndex(it => it.classList.contains('is-selected')));
    const next = Math.max(0, Math.min(items.length - 1, cur + delta));
    if (next === cur) return;
    items[cur].classList.remove('is-selected');
    const p0 = items[cur].querySelector('.term-tui-ptr');
    if (p0) p0.textContent = '';
    items[next].classList.add('is-selected');
    const p1 = items[next].querySelector('.term-tui-ptr');
    if (p1) p1.textContent = '›';
    items[next].scrollIntoView({ block: 'nearest' });
    panel.dataset.tuiSelIdx = String(next);
    container.dataset.tuiOptimistic = String(Date.now());
    items.forEach(it => { it.dataset.tuiCurIdx = String(next); });
  }

  function normalizeTermMainLines(rawLines) {
    // Collapse leading/trailing and consecutive blank lines (>1) up front so DOM child counts
    // stay strictly 1:1 with _renderedLines for fast O(1) incremental tail patching!
    const out = [];
    let blankRun = 0;
    for (let i = 0; i < rawLines.length; i++) {
      const ln = rawLines[i];
      if (!stripAnsiPlain(ln || '').trim()) {
        blankRun++;
        if (blankRun <= 1 && out.length > 0) out.push('');
        continue;
      }
      blankRun = 0;
      out.push(ln);
    }
    while (out.length && !stripAnsiPlain(out[out.length - 1] || '').trim()) out.pop();
    return out;
  }

  function renderNativeTerminalParts(screen, isRunning, maxLines, prevMainSig, skipBodyHtml) {
    const dock = parseNativeTermDock(screen);
    let lines = normalizeTermMainLines(dock.mainLines);
    if (maxLines && lines.length > maxLines) {
      // Preserve Markdown code-fence parity when slicing tail lines for Matrix panes so an orphaned closer never inverts the rest!
      let openFenceLine = '';
      let openChar = '';
      let openLen = 0;
      const cutAt = lines.length - maxLines;
      for (let k = 0; k < cutAt; k++) {
        const m = stripAnsiPlain(lines[k] || '').match(/^\s*(`{3,}|~{3,})([A-Za-z0-9_.+-]*)(?:\s+[^\r\n`~]*)?\s*$/);
        if (!m) continue;
        if (!openFenceLine) {
          openFenceLine = lines[k];
          openChar = m[1][0];
          openLen = m[1].length;
        } else if (m[1][0] === openChar && m[1].length >= openLen && !m[2]) {
          openFenceLine = '';
          openChar = '';
          openLen = 0;
        }
      }
      lines = lines.slice(cutAt);
      while (lines.length && !stripAnsiPlain(lines[0] || '').trim()) lines.shift();
      if (openFenceLine) lines.unshift(openFenceLine);
    }
    const mainSig = fastHashStr(lines.join('\n')) + '|' + (isRunning ? '1' : '0');
    const unchanged = Boolean(prevMainSig && mainSig === prevMainSig);
    return {
      lines,
      bodyHtml: (unchanged || skipBodyHtml)
        ? null
        : (lines.length
          ? renderTermMainLinesHTML(lines, isRunning)
          : `<div class="term-empty">${isRunning ? '正在连接终端画面…<span class="blink-cur"></span>' : '暂无终端屏幕输出'}</div>`),
      mainSig,
      footerText: dock.footerText,
      activityLines: dock.activityLines,
      hintLeft: dock.hintLeft,
      hintRight: dock.hintRight,
      pillRows: dock.pillRows,
    };
  }

  // Fast incremental tail-patch when streaming modifies or appends plain lines at the bottom
  // (avoids full innerHTML teardown & scrollTop=0 reset on every token update!).
  function tryIncrementalAppendTermLines(termBody, nextLines) {
    const prevLines = termBody._renderedLines;
    if (!Array.isArray(prevLines) || prevLines.length < 4 || !Array.isArray(nextLines) || !nextLines.length) return false;
    if (termBody.children.length !== prevLines.length) return false;
    if (termBody.querySelector('.term-tui-panel, .term-table-block, .term-callout-box, .term-code-block, .term-empty, .is-echo, .t-prompt-multi')) return false;
    const minLen = Math.min(prevLines.length, nextLines.length);
    let firstDiff = 0;
    while (firstDiff < minLen && prevLines[firstDiff] === nextLines[firstDiff]) firstDiff++;
    if (firstDiff === prevLines.length && firstDiff === nextLines.length) return true;
    // Allow tail edits within the last 12 lines and up to 80 newly appended lines
    if (firstDiff < Math.max(0, prevLines.length - 12)) return false;
    if (nextLines.length - firstDiff > 80) return false;
    if (extractTermTUIPanel(nextLines)) return false;
    for (let i = Math.max(0, firstDiff - 2); i < firstDiff; i++) {
      const ps = stripAnsiPlain(prevLines[i] || '');
      if (isTermAsciiTableLine(prevLines[i]) || parseTermBoxTopBorder(ps) || isTermBoxSideLine(ps) || isTermPromptStartLine(prevLines[i])) return false;
    }
    const tail = nextLines.slice(firstDiff);
    for (let i = 0; i < tail.length; i++) {
      const ts = stripAnsiPlain(tail[i] || '');
      if (isTermAsciiTableLine(tail[i]) || parseTermBoxTopBorder(ts) || isTermBoxBottomBorder(ts) || /^\s*(?:`{3,}|~{3,})/.test(ts) || isTermPromptStartLine(tail[i])) return false;
    }
    while (termBody.children.length > firstDiff) {
      termBody.lastElementChild.remove();
    }
    if (tail.length) {
      termBody.insertAdjacentHTML('beforeend', tail.map(formatTermLineCached).join(''));
    }
    termBody._renderedLines = nextLines;
    return true;
  }

  function renderNativeTerminalHTML(t) {
    if (isStationNativePTY(t.bay)) {
      const isRunning = t.st === 'running';
      const canLive = t.st !== 'done' && t.st !== 'cancelled' && t.st !== 'archived' && t.st !== 'inbox';
      const titleLabel = `${t.bayName || t.bay} 原生终端${t.repo ? ' · ' + t.repo : ''}`;
      const termDraft = ui.drafts['term:' + t.id] || '';
      const quickPref = ui.ptyQuickBarByTask?.[t.id];
      const showQuickBar = typeof quickPref === 'boolean' ? quickPref : (t.st === 'paused' || t.st === 'review');
      return `
        <div class="term-shell is-xterm-pty${ui.termExpanded ? ' is-expanded' : ''}" id="termShell" data-term-task="${esc(t.id)}" data-pty-native="1"${canLive ? ` data-drop-scope="term:${esc(t.id)}"` : ''}>
          <div class="term-hd">
            <div class="term-hd-l">
              <span class="term-dots" aria-hidden="true"><i></i><i></i><i></i></span>
              <span class="term-title" title="${esc(t.workspacePath || titleLabel)}">${esc(titleLabel)}</span>
              <span class="term-live-badge ${isRunning ? '' : 'is-idle'}" id="ptyLiveBadge">${isRunning ? '● 原生终端' : (t.st === 'review' ? '● 终端待命' : '已休眠')}</span>
              <span class="term-kbd-badge" id="ptyKbdBadge">⌨ 点击黑框直接输入</span>
            </div>
            <div class="term-hd-r">
              <button type="button" class="term-btn" data-term-key="shift_tab" title="发送 Shift+Tab 切换审批/规划模式">Shift+Tab</button>
              <button type="button" class="term-btn" data-term-key="esc" title="发送 Esc 取消当前菜单或打断">Esc</button>
              <button type="button" class="term-btn" data-term-key="ctrl_c" title="发送 Ctrl+C 中断当前命令">Ctrl+C</button>
              <button type="button" class="term-btn${showQuickBar ? ' is-active' : ''}" id="btnTogglePtyQuickBar" title="展开/收起底部快捷追问与斜杠命令栏">快捷输入</button>
              <button type="button" class="term-btn" id="btnCopyTermScreen" data-copy-term="${esc(t.id)}">复制画面</button>
            </div>
          </div>
          <div class="xterm-mount-wrap">
            <div class="xterm-mount" id="xtermMount" data-pty-task="${esc(t.id)}"></div>
          </div>
          ${canLive ? `
          <div class="term-dock is-pty-dock" id="termDock">
            <div class="term-prompt-box${showQuickBar ? '' : ' is-collapsed'}" id="termPromptBox">
              <span class="term-prompt-glyph">&gt;</span>
              <textarea id="termCmdInput" class="term-cmd-input" rows="1" placeholder="多行追问、附加文件或输入 / 查看斜杠命令（Enter 发送，Shift+Enter 换行）" autocomplete="off">${esc(termDraft)}</textarea>
              <span class="term-sending-tag">发送中…</span>
              <button type="button" class="term-att-btn" data-pick-att="${esc(t.id)}" title="附加本地文件到只读隔离目录">${ICONS.clip}</button>
              <button type="button" class="term-send-btn" id="btnTermCmdSend">发送</button>
            </div>
            <div class="term-hint-row" id="termHintRow">
              <div class="term-hint-l">
                <span class="term-hint-act" style="cursor:default">直接点击上方黑框原生输入（Ctrl+C 有选区复制 / 无选区中断 · 右键复制粘贴）</span>
              </div>
              <div class="term-hint-r">
                <span class="term-hint-act" style="cursor:default">${esc([t.mode === 'readonly' ? 'plan' : 'auto', t.model || '', t.effort || ''].filter(Boolean).join(' · ') || 'PTY + 对话流双通道')}</span>
              </div>
            </div>
          </div>` : ''}
        </div>`;
    }
    const isRunning = t.st === 'running';
    const parts = renderNativeTerminalParts(t.liveScreen || '', isRunning, 0);
    const titleLabel = `${t.bayName || 'Orca'} 终端${t.repo ? ' · ' + t.repo : ''}`;
    const canInteract = t.bay === 'orca' && !!t.sessionId && !String(t.sessionId).startsWith('orca_session_id:') &&
      t.st !== 'done' && t.st !== 'cancelled' && t.st !== 'archived';
    const termDraft = ui.drafts['term:' + t.id] || '';
    const leftHint = parts.hintLeft || (isRunning ? 'esc to cancel' : '? for shortcuts');
    const rightHint = parts.hintRight || [t.mode === 'readonly' ? 'plan' : 'auto', t.model || '', t.effort || ''].filter(Boolean).join(' · ');
    const actHtml = renderTermActivityHTML(parts.activityLines, isRunning);
    const pillsHtml = renderTermPillsHTML(parts.pillRows);
    return `
      <div class="term-shell${ui.termExpanded ? ' is-expanded' : ''}${ui.termCompactMode ? ' is-compact-term' : ''}" id="termShell" data-term-task="${esc(t.id)}"${canInteract ? ` data-drop-scope="term:${esc(t.id)}"` : ''}>
        <div class="term-hd">
          <div class="term-hd-l">
            <span class="term-dots" aria-hidden="true"><i></i><i></i><i></i></span>
            <span class="term-title" title="${esc(t.workspacePath || titleLabel)}">${esc(titleLabel)}</span>
            <span class="term-live-badge ${isRunning ? '' : 'is-idle'}">${isRunning ? '● 实时同步' : '已定格'}</span>
            ${canInteract ? `<span class="term-kbd-badge">⌨ 已就绪</span>` : ''}
          </div>
          <div class="term-hd-r">
            <button type="button" class="term-btn" data-term-jump="prev" title="跳到上一轮提问">↑</button>
            <button type="button" class="term-btn" data-term-jump="next" title="跳到下一轮提问">↓</button>
            <button type="button" class="term-btn${ui.termCompactMode ? ' is-active' : ''}" id="btnToggleTermCompact" title="精简视图：隐藏思考过程与工具调用，只看对话与结论">${ui.termCompactMode ? '精简中' : '精简'}</button>
            ${canInteract ? `<button type="button" class="term-btn" data-load-term-hist="${esc(t.id)}" title="从 Orca 桌面端拉取完整早期滚动历史">早期记录</button>` : ''}
            <button type="button" class="term-btn" id="btnCopyTermScreen" data-copy-term="${esc(t.id)}" style="${t.liveScreen ? '' : 'display:none'}">复制画面</button>
          </div>
        </div>
        <div class="vp-scroll-wrap">
          <div class="term-body" id="termScreenBody" tabindex="0" data-term-interactive="${canInteract ? '1' : '0'}" data-main-sig="${esc(parts.mainSig)}">${parts.bodyHtml}</div>
          <button type="button" class="scroll-bottom-btn" data-scroll-bottom="term" aria-label="回到底部">↓ 回到底部</button>
        </div>
        <div class="term-dock" id="termDock">
          <div class="term-activity-bar" id="termActivityBar" style="${actHtml ? '' : 'display:none'}">${actHtml}</div>
          <div class="term-status-bar" id="termStatusBar" style="display:none"><i class="s-dot ${isRunning ? 'run pulse' : 'muted'}"></i><span class="term-st-txt">${esc(parts.footerText)}</span></div>
          ${canInteract ? `
          <div class="term-prompt-box" id="termPromptBox">
            <span class="term-prompt-glyph">&gt;</span>
            <textarea id="termCmdInput" class="term-cmd-input" rows="1" placeholder="输入消息或 / 查看命令（Enter 发送，Shift+Enter 换行，↑↓←→ 导航，Esc 取消）" autocomplete="off">${esc(termDraft)}</textarea>
            <span class="term-sending-tag">发送中…</span>
            <button type="button" class="term-att-btn" data-pick-att="${esc(t.id)}" title="附加本地文件到只读隔离目录">${ICONS.clip}</button>
            <button type="button" class="term-send-btn" id="btnTermCmdSend">发送</button>
          </div>
          <div class="term-hint-row" id="termHintRow">
            <div class="term-hint-l">
              <button type="button" class="term-hint-act" id="btnTermHintLeft" data-term-hint-act="${leftHint.toLowerCase().includes('esc') ? 'esc' : 'shortcuts'}" title="点击执行或展开快捷键">${esc(leftHint)}</button>
              <button type="button" class="term-hint-act" id="btnToggleTermKeys" title="展开/收起快捷键按钮">⌨ 快捷键</button>
            </div>
            <div class="term-hint-r">
              <button type="button" class="term-hint-act" id="btnTermHintRight" data-term-key="shift_tab" title="点击切换审批/执行模式（Shift+Tab）">${esc(rightHint)}</button>
            </div>
          </div>
          <div class="term-keys-bar${ui.termShortcutsOpen ? ' open' : ''}" id="termKeysBar">
            <button type="button" class="term-keycap" data-term-key="esc">Esc 取消</button>
            <button type="button" class="term-keycap" data-term-key="ctrl_o">Ctrl+O 展开</button>
            <button type="button" class="term-keycap" data-term-key="shift_tab">Shift+Tab 切模式</button>
            <button type="button" class="term-keycap" data-term-key="up">↑</button>
            <button type="button" class="term-keycap" data-term-key="down">↓</button>
            <button type="button" class="term-keycap" data-term-key="enter">Enter</button>
            <button type="button" class="term-keycap is-danger" data-term-key="ctrl_c">Ctrl+C 中断</button>
          </div>` : `
          <div class="term-hint-row" id="termHintRow" style="${leftHint || rightHint ? '' : 'display:none'}">
            <div class="term-hint-l"><span class="term-hint-act" id="btnTermHintLeft">${esc(leftHint)}</span></div>
            <div class="term-hint-r"><span class="term-hint-act" id="btnTermHintRight">${esc(rightHint)}</span></div>
          </div>`}
          <div class="term-pills-bar" id="termPillsBar" style="${pillsHtml ? '' : 'display:none'}">${pillsHtml}</div>
        </div>
      </div>`;
  }

  async function loadLocalSkills() {
    try {
      const res = await callBackend('listLocalSkills');
      if (Array.isArray(res?.skills)) {
        ui.localSkills = res.skills.map(s => ({
          cmd: s.cmd || ('/' + s.name),
          desc: s.desc || '本地技能',
          kind: 'skill',
          source: s.source || '',
        }));
      }
    } catch {}
  }

  function getSlashCatalogForInput(inp) {
    const isTaskComposer = inp && (inp.id === 'nlDesc' || inp.id === 'nlTitle' || inp.id === 'pfNote');
    const seen = new Set();
    const out = [];
    const pushItem = (it, kind) => {
      const k = String(it.cmd || '').toLowerCase();
      if (!k || seen.has(k)) return;
      seen.add(k);
      out.push({ cmd: it.cmd, desc: it.desc || '', kind: it.kind || kind, source: it.source || '' });
    };
    if (isTaskComposer) {
      ui.localSkills.forEach(s => pushItem(s, 'skill'));
      TERM_SLASH_COMMANDS.forEach(c => pushItem(c, 'cmd'));
    } else {
      TERM_SLASH_COMMANDS.forEach(c => pushItem(c, 'cmd'));
      ui.localSkills.forEach(s => pushItem(s, 'skill'));
    }
    return out;
  }

  function extractSlashTokenAtCursor(inp) {
    if (!inp) return null;
    const val = String(inp.value || '');
    const caret = typeof inp.selectionStart === 'number' ? inp.selectionStart : val.length;
    const before = val.slice(0, caret);
    const m = before.match(/(?:^|[\s\n])(\/[^\s\n/]*)$/);
    if (!m) return null;
    const token = m[1];
    const start = caret - token.length;
    return { query: token.slice(1).toLowerCase(), start, end: caret };
  }

  function applySlashPickToInput(inp, cmd) {
    if (!inp || !cmd) return;
    const tok = extractSlashTokenAtCursor(inp);
    const val = String(inp.value || '');
    if (tok) {
      const before = val.slice(0, tok.start);
      const after = val.slice(tok.end);
      const hasSpaceAfter = after.startsWith(' ');
      const insert = cmd + (hasSpaceAfter ? '' : ' ');
      inp.value = before + insert + after;
      const newPos = before.length + cmd.length + 1;
      try { inp.setSelectionRange(newPos, newPos); } catch {}
    } else {
      inp.value = cmd + ' ';
    }
    autoGrowTextarea(inp);
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    closeTermSlashMenu(inp);
    inp.focus();
  }

  function ensureGlobalSlashMenu() {
    let el = document.getElementById('termSlashPortal');
    if (!el) {
      el = document.createElement('div');
      el.id = 'termSlashPortal';
      el.className = 'term-slash-menu';
      el.setAttribute('role', 'listbox');
      el.setAttribute('aria-label', '技能与命令提示');
      document.body.appendChild(el);
    }
    return el;
  }

  function findSlashMenuForInput(inp) {
    if (!inp) return null;
    return ensureGlobalSlashMenu();
  }

  function appendOptimisticTermEcho(bodyEl, txt) {
    if (!bodyEl || !txt || !txt.trim()) return;
    const line = document.createElement('div');
    line.className = 'term-line t-prompt is-echo';
    line.textContent = '> ' + txt.trim();
    bodyEl.appendChild(line);
    bodyEl.dataset.echoOptimistic = String(Date.now());
    pinScrollToBottom(bodyEl);
  }

  function positionTermSlashMenu(menu, inp) {
    if (!menu || !inp || !inp.isConnected) {
      closeTermSlashMenu();
      return;
    }
    const r = inp.getBoundingClientRect();
    if (!r || (!r.width && !r.height) || r.bottom < 0 || r.top > window.innerHeight) {
      closeTermSlashMenu();
      return;
    }
    const modalBox = inp.closest('.modal-box');
    const bounds = modalBox
      ? modalBox.getBoundingClientRect()
      : { top: 8, bottom: window.innerHeight - 8, left: 12, right: window.innerWidth - 12 };
    const maxCap = modalBox ? 196 : 248;
    const menuH = Math.min(maxCap, menu.scrollHeight || 200);
    const preferBelow = inp.id === 'nlDesc' || inp.id === 'nlTitle' || inp.id === 'pfNote';
    const padB = modalBox ? 10 : 12;
    const spaceBelow = bounds.bottom - r.bottom - padB;
    const spaceAbove = r.top - bounds.top - padB;
    const placeBelow = preferBelow
      ? (spaceBelow >= Math.min(menuH, 136) || spaceBelow >= spaceAbove)
      : (spaceAbove < Math.min(menuH, 136) && spaceBelow > spaceAbove);
    const maxW = Math.max(220, bounds.right - bounds.left - 16);
    const width = Math.max(220, Math.min(r.width, maxW));
    const left = Math.max(bounds.left + 8, Math.min(r.left, bounds.right - width - 8));
    menu.style.position = 'fixed';
    menu.style.left = `${Math.round(left)}px`;
    menu.style.right = 'auto';
    menu.style.width = `${Math.round(width)}px`;
    if (placeBelow) {
      menu.style.top = `${Math.round(r.bottom + 4)}px`;
      menu.style.bottom = 'auto';
      menu.style.maxHeight = `${Math.max(104, Math.min(maxCap, Math.floor(spaceBelow)))}px`;
    } else {
      menu.style.bottom = `${Math.round(window.innerHeight - r.top + 4)}px`;
      menu.style.top = 'auto';
      menu.style.maxHeight = `${Math.max(104, Math.min(maxCap, Math.floor(spaceAbove)))}px`;
    }
  }

  function moveTermSlashActive(inp, delta) {
    const menu = findSlashMenuForInput(inp);
    if (!menu || !ui.slashMenuItems.length) return;
    ui.slashMenuIdx = (ui.slashMenuIdx + delta + ui.slashMenuItems.length) % ui.slashMenuItems.length;
    const items = menu.querySelectorAll('.term-slash-item');
    items.forEach((el, idx) => {
      const isAct = idx === ui.slashMenuIdx;
      el.classList.toggle('active', isAct);
      if (isAct) el.scrollIntoView({ block: 'nearest' });
    });
  }

  function updateTermSlashMenu(inp) {
    const menu = findSlashMenuForInput(inp);
    if (!menu || !inp) return;
    const tok = extractSlashTokenAtCursor(inp);
    if (!tok) {
      menu.classList.remove('open');
      ui.slashMenuItems = [];
      ui.slashMenuIdx = 0;
      ui.slashActiveInput = null;
      return;
    }
    const q = tok.query;
    const catalog = getSlashCatalogForInput(inp);
    const scored = [];
    for (const it of catalog) {
      const cmdLow = it.cmd.slice(1).toLowerCase();
      const descLow = it.desc.toLowerCase();
      if (!q) {
        scored.push({ it, score: 0 });
      } else if (cmdLow.startsWith(q)) {
        scored.push({ it, score: 3 });
      } else if (cmdLow.includes(q)) {
        scored.push({ it, score: 2 });
      } else if (descLow.includes(q)) {
        scored.push({ it, score: 1 });
      }
    }
    if (q) scored.sort((a, b) => b.score - a.score);
    const matches = scored.slice(0, 12).map(x => x.it);
    if (!matches.length) {
      menu.classList.remove('open');
      ui.slashMenuItems = [];
      ui.slashMenuIdx = 0;
      ui.slashActiveInput = null;
      return;
    }
    ui.slashActiveInput = inp;
    ui.slashMenuItems = matches;
    if (ui.slashMenuIdx >= matches.length) ui.slashMenuIdx = 0;
    const isTaskComposer = inp.id === 'nlDesc' || inp.id === 'nlTitle' || inp.id === 'pfNote';
    const hdTitle = isTaskComposer ? `本地技能与命令（${ui.localSkills.length} 个技能）` : '技能与命令提示';
    const hdKeys = isTaskComposer ? '↑↓ 选择 · Tab/Enter 插入 · Esc 关闭' : '↑↓ 选择 · Tab 补全 · Enter 执行 · Esc 关闭';
    menu.innerHTML = `<div class="term-slash-hd"><span>${esc(hdTitle)}</span><span>${esc(hdKeys)}</span></div>` +
      matches.map((it, idx) => `<button type="button" class="term-slash-item${idx === ui.slashMenuIdx ? ' active' : ''}" data-pick-slash="${esc(it.cmd)}" data-slash-idx="${idx}">
        <span class="term-slash-cmd">${esc(it.cmd)}</span>
        <span class="term-slash-tag${it.kind === 'skill' ? ' is-skill' : ''}">${it.kind === 'skill' ? '技能' : '命令'}</span>
        <span class="term-slash-desc">${esc(it.desc)}</span>
      </button>`).join('');
    menu.classList.add('open');
    positionTermSlashMenu(menu, inp);
  }

  function closeTermSlashMenu(inp) {
    if (inp) {
      findSlashMenuForInput(inp)?.classList.remove('open');
    } else {
      document.querySelectorAll('.term-slash-menu.open').forEach(el => el.classList.remove('open'));
    }
    ui.slashMenuItems = [];
    ui.slashMenuIdx = 0;
    ui.slashActiveInput = null;
  }

  // Send keystrokes or command line to live Orca PTY with strict per-task FIFO ordering so rapid ArrowDown+Enter never overtakes!
  function sendTermPayload(taskId, opts, promptBoxEl) {
    if (!taskId) return Promise.resolve();
    const seq = (ui.tuiKeySeq[taskId] || 0) + 1;
    ui.tuiKeySeq[taskId] = seq;
    const prev = ui.termSendQueue[taskId] || Promise.resolve();
    const run = prev.catch(() => {}).then(async () => {
      const box = promptBoxEl || document.querySelector(`.m-pane[data-zoom="${CSS.escape(taskId)}"] .term-prompt-box`) || ($('#termShell')?.dataset?.termTask === taskId ? $('#termPromptBox') : null);
      if (opts.enter) box?.classList.add('is-sending');
      try {
        const res = await callBackend('sendTerminalInput', {
          taskId,
          text: opts.text || '',
          enter: Boolean(opts.enter),
          interrupt: Boolean(opts.interrupt),
          raw: Boolean(opts.raw),
        });
        if (res?.screen && ui.tuiKeySeq[taskId] === seq) {
          window.__starhelmEvent('task:screen', { taskId, screen: res.screen });
        }
      } catch (err) {
        const tb = ($('#termShell')?.dataset?.termTask === taskId ? $('#termScreenBody') : null)
          || document.querySelector(`.m-pane[data-zoom="${CSS.escape(taskId)}"] .m-pane-body.is-term`);
        if (tb) {
          tb.querySelectorAll('.term-line.is-echo').forEach(el => el.remove());
          delete tb.dataset.echoOptimistic;
        }
        toast('终端发送失败：' + (err?.message || err));
      } finally {
        box?.classList.remove('is-sending');
        if (ui.termSendQueue[taskId] === run) delete ui.termSendQueue[taskId];
      }
    });
    ui.termSendQueue[taskId] = run;
    return run;
  }
  // =========================================================================
  // T3 Code-Style Conversational Timeline Renderer (对话流)
  // =========================================================================
  function isWorkStepKind(kind) {
    const k = String(kind || '').toUpperCase();
    return k === 'THINK' || k === 'TOOL' || k === 'CMD' || k === 'EDIT';
  }

  function renderWorkItemHTML(s, isLiveCur) {
    const liveCur = isLiveCur ? '<span class="blink-cur"></span>' : '';
    const kCls = stepKindClass(s.kind);
    const kLbl = STEP_KIND_ZH[s.kind] || s.kind;
    const diff = s.diff
      ? `<div class="t3-wl-diff">${s.diff.split('\n').map(l => l.startsWith('+') ? `<span class="d-add">${esc(l)}</span>` : l.startsWith('-') ? `<span class="d-del">${esc(l)}</span>` : esc(l)).join('\n')}</div>`
      : '';
    return `<div class="t3-wl-item ${kCls}">
      <div class="t3-wl-row">
        <span class="step-k ${kCls}">${esc(kLbl)}</span>
        <span class="t3-wl-txt">${esc(s.title)}${liveCur}</span>
        ${s.ts ? `<span class="t3-wl-ts">${esc(s.ts)}</span>` : ''}
      </div>
      ${diff}
    </div>`;
  }

  function renderT3WorklogHTML(taskId, blockKey, items, isActiveRunning) {
    const counts = { THINK: 0, TOOL: 0, CMD: 0, EDIT: 0 };
    items.forEach(s => { const k = String(s.kind || '').toUpperCase(); if (counts[k] != null) counts[k]++; });
    const parts = [];
    if (counts.THINK) parts.push(`${counts.THINK} 次思考`);
    if (counts.TOOL) parts.push(`${counts.TOOL} 次工具`);
    if (counts.CMD) parts.push(`${counts.CMD} 次命令`);
    if (counts.EDIT) parts.push(`${counts.EDIT} 次修改`);
    const last = items[items.length - 1];
    const title = isActiveRunning ? `正在执行 · ${STEP_KIND_ZH[last?.kind] || '处理中'}` : `执行过程 · ${items.length} 步`;
    const meta = parts.join(' · ') + (last?.title ? ` — ${last.title}` : '');
    const isOpen = isActiveRunning || ui.openWorklogs.has(blockKey);
    const chev = `<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg>`;
    return `<details class="t3-worklog" data-wl-key="${esc(blockKey)}"${isOpen ? ' open' : ''}>
      <summary class="t3-worklog-sum">
        <span class="t3-wl-chev">${chev}</span>
        <i class="s-dot ${isActiveRunning ? 'run pulse' : 'ok'}" style="flex-shrink:0"></i>
        <span class="t3-wl-title">${esc(title)}</span>
        <span class="t3-wl-meta">${esc(meta)}</span>
        ${last?.ts ? `<span class="t3-wl-ts">${esc(last.ts)}</span>` : ''}
      </summary>
      <div class="t3-worklog-list">${items.map((s, idx) => renderWorkItemHTML(s, isActiveRunning && idx === items.length - 1)).join('')}</div>
    </details>`;
  }

  function isLegacySystemNotice(txt) {
    const s = String(txt || '').trim();
    return /^(?:Orca 桌面端已打开可见|已重连 Orca|T3 Code 桌面端已创建可见|已重连 T3 Code)/.test(s);
  }

  function renderT3SingleStepHTML(t, s, isLiveCur) {
    const liveCur = isLiveCur ? '<span class="blink-cur"></span>' : '';
    if (s.kind === 'USER') {
      const tr = String(s.title || '').trim();
      if (/^\/[a-zA-Z0-9_-]+$/.test(tr)) {
        return `<div class="t3-sys-pill">${s.ts ? `${esc(s.ts)} · ` : ''}终端命令：${esc(tr)}</div>`;
      }
      return `<div class="t3-user-turn">
        <div class="t3-user-bubble">${esc(s.title)}</div>
        ${s.ts ? `<span class="t3-turn-ts">${esc(s.ts)}</span>` : ''}
      </div>`;
    }
    if (s.kind === 'SYSTEM' || (s.kind === 'OUT' && isLegacySystemNotice(s.title))) {
      return `<div class="t3-sys-pill">${s.ts ? `${esc(s.ts)} · ` : ''}${esc(s.title)}</div>`;
    }
    if (s.kind === 'OUT') {
      const rawMsg = s.title || '';
      return `<div class="t3-asst-turn">
        <div class="t3-asst-hd">
          <span class="t3-asst-dot"></span>
          <span class="t3-asst-name">${esc(t?.bayName || '智能体')}</span>
          ${t?.model ? `<span class="t3-asst-model">${esc(t.model)}</span>` : ''}
          ${s.ts ? `<span class="t3-turn-ts">${esc(s.ts)}</span>` : ''}
          <button type="button" class="t3-copy-btn" data-copy-msg="1">复制</button>
        </div>
        <div class="t3-msg-body step-out md-body" data-raw-msg="${esc(rawMsg)}">${renderMarkdown(s.title, t.id)}${liveCur}</div>
      </div>`;
    }
    return renderWorkItemHTML(s, isLiveCur);
  }

  function renderT3StreamHTML(t) {
    const steps = t.steps || [];
    if (!steps.length) return `<div style="font-size:12px;color:var(--text-3)">等待智能体输出首条进展...</div>`;
    const blocks = [];
    let i = 0;
    let wlIdx = 0;
    while (i < steps.length) {
      if (isWorkStepKind(steps[i].kind)) {
        const group = [];
        while (i < steps.length && isWorkStepKind(steps[i].kind)) {
          group.push(steps[i]);
          i++;
        }
        const isTrailingActive = t.st === 'running' && i === steps.length;
        blocks.push(renderT3WorklogHTML(t.id, `${t.id}:wl:${wlIdx++}`, group, isTrailingActive));
      } else {
        const isLastRunning = t.st === 'running' && i === steps.length - 1;
        blocks.push(renderT3SingleStepHTML(t, steps[i], isLastRunning));
        i++;
      }
    }
    return blocks.join('');
  }

  function renderStepsHTML(t) {
    const view = getTaskStreamView(t);
    if (view === 'term') {
      return renderNativeTerminalHTML(t);
    }
    const steps = t.steps || [];
    if (view === 'raw') {
      const parts = [];
      if (steps.length) {
        parts.push(steps.map(s => `[${s.ts}] [${s.kind}] ${s.title}${s.raw ? '\n' + s.raw : ''}`).join('\n'));
      }
      if (t.liveScreen && t.liveScreen.trim()) {
        parts.push(`--- 终端实时画面 ---\n${t.liveScreen}`);
      }
      if (!parts.length) return `<div style="font-size:12px;color:var(--text-3)">暂无原始日志输出...</div>`;
      return `<div class="raw-log">${esc(parts.join('\n\n'))}${t.st === 'running' ? ' ▍' : ''}</div>`;
    }
    return renderT3StreamHTML(t);
  }

  function renderProvenanceStrip(t) {
    const meta = ui.taskMetaCache[t.id] || null;
    const pills = [];
    const plat = t.source === 'dingtalk_dida' ? '钉钉' : t.source === 'yunxiao' ? '云效' : t.source === 'dida365' ? '滴答清单' : '本地任务';
    const prioMap = { 5: '高', 3: '中', 1: '低', 0: '无' };
    const canAssignee = Boolean(meta?.supportsAssignee || t.source === 'yunxiao' || t.source === 'local');
    const canStatus = Boolean((meta?.statuses && meta.statuses.length) || t.source === 'yunxiao' || t.source === 'dida365' || t.source === 'dingtalk_dida' || t.source === 'local');
    const canDue = Boolean(meta?.supportsStartDue || t.source !== 'yunxiao');
    const canPrio = Boolean(meta?.supportsPriority || t.source !== 'yunxiao');
    const canTags = Boolean(meta?.supportsTags || t.source !== 'yunxiao');
    const canProg = Boolean(meta?.supportsProgress || t.source === 'dida365' || t.source === 'dingtalk_dida');

    pills.push(`<span class="prov-pill"><em>平台</em><strong>${esc(plat)}</strong></span>`);
    if (t.sourceRequester) pills.push(`<span class="prov-pill"><em>提出人</em><strong>${esc(t.sourceRequester)}</strong></span>`);
    if (t.sourceChannel) pills.push(`<span class="prov-pill"><em>${t.source === 'dingtalk_dida' ? '来源群聊' : t.source === 'yunxiao' ? '所属项目' : '所属清单'}</em><strong>${esc(t.sourceChannel)}</strong></span>`);
    if (canAssignee) {
      pills.push(`<button type="button" class="prov-pill is-editable" data-inline-pop="assignee" data-inline-task="${esc(t.id)}" title="点击切换处理人"><em>处理人</em><strong>${esc(t.sourceAssignee || '未指定')}</strong><span class="pill-caret">▾</span></button>`);
    } else if (t.sourceAssignee) {
      pills.push(`<span class="prov-pill"><em>处理人</em><strong>${esc(t.sourceAssignee)}</strong></span>`);
    }
    if (t.sourceCategory) pills.push(`<span class="prov-pill"><em>类型</em><strong>${esc(t.sourceCategory)}</strong></span>`);
    if (t.sourceCreatedAt) pills.push(`<span class="prov-pill"><em>提出时间</em><strong>${esc(t.sourceCreatedAt)}</strong></span>`);
    if (canStatus) {
      const stDisplay = formatSourceStatus(t.sourceStatus, t);
      pills.push(`<button type="button" class="prov-pill is-editable" data-inline-pop="status" data-inline-task="${esc(t.id)}" title="点击切换状态（双向同步）"><em>来源状态</em><strong>${esc(stDisplay)}</strong><span class="pill-caret">▾</span></button>`);
    } else if (t.sourceStatus) {
      pills.push(`<span class="prov-pill"><em>来源状态</em><strong>${esc(formatSourceStatus(t.sourceStatus, t))}</strong></span>`);
    }
    if (canPrio) {
      pills.push(`<button type="button" class="prov-pill is-editable" data-inline-pop="priority" data-inline-task="${esc(t.id)}" title="点击切换优先级"><em>优先级</em><strong>${esc(prioMap[t.priority] || '无')}</strong><span class="pill-caret">▾</span></button>`);
    }
    if (canDue) {
      pills.push(`<button type="button" class="prov-pill is-editable" data-inline-pop="due" data-inline-task="${esc(t.id)}" title="点击修改截止时间"><em>截止</em><strong>${esc(t.due || '设置截止')}</strong><span class="pill-caret">▾</span></button>`);
    }
    if (canProg && (t.progress > 0 || t.source === 'dida365')) {
      pills.push(`<button type="button" class="prov-pill is-editable" data-inline-pop="progress" data-inline-task="${esc(t.id)}" title="点击调整进度"><em>进度</em><strong>${Number(t.progress) || 0}%</strong><span class="pill-caret">▾</span></button>`);
    }
    if (canTags) {
      const tagTxt = (t.tags && t.tags.length) ? t.tags.join(', ') : '+ 标签';
      pills.push(`<button type="button" class="prov-pill is-editable" data-inline-pop="tags" data-inline-task="${esc(t.id)}" title="点击编辑标签"><em>标签</em><strong>${esc(tagTxt)}</strong><span class="pill-caret">▾</span></button>`);
    } else if (t.tags && t.tags.length) {
      pills.push(`<span class="prov-pill"><em>标签</em><strong>${esc(t.tags.join(', '))}</strong></span>`);
    }
    return `<div class="prov-strip">${pills.join('')}</div>`;
  }

  function taskSourceMediaList(t) {
    const meta = ui.taskMetaCache[t.id];
    const m1 = t.sourceMedia || [];
    const m2 = meta?.sourceMedia || [];
    if (!m2.length) return m1;
    const seen = new Set();
    const out = [];
    for (const m of [...m2, ...m1]) {
      const k = m.id || m.remoteId || m.localPath || m.remoteUrl || m.name;
      if (k && !seen.has(k)) { seen.add(k); out.push(m); }
    }
    return out;
  }

  function ensureMediaThumb(taskId, media) {
    if (!taskId || !media || media.kind !== 'image') return;
    const key = `${taskId}:${media.id}`;
    if (ui.mediaPreviewCache[key] || ui.mediaPreviewPending.has(key) || ui.mediaPreviewFailed.has(key)) return;
    ui.mediaPreviewPending.add(key);
    callBackend('previewSourceMedia', { taskId, mediaId: media.id, thumb: true })
      .then(res => {
        ui.mediaPreviewPending.delete(key);
        const safeUrl = safeImgSrc(res?.dataUrl || '');
        if (safeUrl) {
          ui.mediaPreviewFailed.delete(key);
          cacheMediaPreview(key, res);
          const img = document.querySelector(`img[data-sm-thumb="${CSS.escape(key)}"]`);
          if (img) {
            img.src = safeUrl;
            img.style.display = 'block';
            const ph = img.parentElement?.querySelector('.media-img-ph');
            if (ph) ph.style.display = 'none';
          }
        } else {
          ui.mediaPreviewFailed.add(key);
          const img = document.querySelector(`img[data-sm-thumb="${CSS.escape(key)}"]`);
          const ph = img?.parentElement?.querySelector('.media-img-ph span');
          if (ph) ph.textContent = '点击重试加载';
        }
      })
      .catch(() => {
        ui.mediaPreviewPending.delete(key);
        ui.mediaPreviewFailed.add(key);
        const img = document.querySelector(`img[data-sm-thumb="${CSS.escape(key)}"]`);
        const ph = img?.parentElement?.querySelector('.media-img-ph span');
        if (ph) ph.textContent = '点击重试加载';
      });
  }

  function renderSourceMediaSection(t) {
    // Only hide inline images when their token is genuinely present in the visible fields/progress/comments;
    // never let a downloaded image vanish invisibly if its inline reference wasn't rendered!
    const provSkip = new Set(['来源群聊', '提出人', '提出时间', '来源项目', '来源清单', '处理人', '创建人', '创建时间']);
    const visibleFields = (t.fields || []).filter(f => !provSkip.has(f.k));
    const renderedParts = visibleFields.length ? visibleFields.map(f => f.v || '') : [t.description || ''];
    if (t.latestProgress) renderedParts.push(t.latestProgress);
    for (const c of taskCommentsList(t)) {
      if (c && c.content) renderedParts.push(c.content);
    }
    const renderedText = renderedParts.join('\n');
    const list = taskSourceMediaList(t).filter(m => {
      if (!m.inline || m.kind !== 'image') return true;
      const rid = String(m.remoteId || '').trim();
      const rurl = String(m.remoteUrl || '').trim();
      if (rid && renderedText.includes(rid)) return false;
      if (rurl && renderedText.includes(rurl)) return false;
      return true;
    });
    const loading = ui.taskMetaLoading.has(t.id);
    if (!list.length) return '';
    const imgs = list.filter(m => m.kind === 'image');
    const files = list.filter(m => m.kind !== 'image');
    imgs.forEach(m => ensureMediaThumb(t.id, m));
    const srcTag = m => m.source === 'yunxiao' ? '云效' : m.source === 'dingtalk' ? '钉钉' : m.source === 'dida365' ? '滴答' : '来源';
    const extOf = name => {
      const i = String(name || '').lastIndexOf('.');
      return i > 0 ? name.slice(i + 1, i + 6).toUpperCase() : 'FILE';
    };
    return `
      <div class="sheet-sec" style="margin-top:4px">
        <div class="sheet-sec-hd">
          <h4>来源附件（${list.length}）</h4>
          <button class="sb-mini-act" data-refresh-meta="${esc(t.id)}">${loading ? '拉取中...' : '刷新附件'}</button>
        </div>
        ${imgs.length ? `
          <div class="media-img-grid">
            ${imgs.map(m => {
              const key = `${t.id}:${m.id}`;
              const cached = ui.mediaPreviewCache[key];
              const thumbSrc = safeImgSrc(cached?.dataUrl || m.previewUrl || '');
              return `<div class="media-img-card" data-open-sm-img="${esc(m.id)}" data-sm-task="${esc(t.id)}" title="点击放大查看图片（支持缩放/旋转/拖动）">
                <div class="media-img-box">
                  <img data-sm-thumb="${esc(key)}" src="${esc(thumbSrc)}" alt="${esc(m.name)}" style="${thumbSrc ? '' : 'display:none'}" />
                  <div class="media-img-ph" style="${thumbSrc ? 'display:none' : ''}">${ICONS.image}<span>${ui.mediaPreviewPending.has(key) ? '加载缩略图...' : '点击查看图片'}</span></div>
                </div>
                <div class="media-img-cap"><span>${esc(m.name)}</span><em style="font-style:normal;color:var(--text-3);flex-shrink:0">${srcTag(m)}</em></div>
              </div>`;
            }).join('')}
          </div>` : ''}
        ${files.length ? `
          <div class="media-file-list">
            ${files.map(m => `
              <div class="media-file-card">
                <div class="media-file-l">
                  <span class="media-ext-badge">${esc(extOf(m.name))}</span>
                  <div class="media-file-meta">
                    <span class="media-file-name" title="${esc(m.name)}">${esc(m.name)}</span>
                    <span class="media-file-sub">${esc([srcTag(m), fmtBytes(m.sizeBytes), m.localPath ? '已缓存本地' : '点击自动下载并用本地工具打开'].filter(Boolean).join(' · '))}</span>
                  </div>
                </div>
                <div style="display:flex;gap:5px;flex-shrink:0">
                  <button class="btn" data-open-source-media="${esc(m.id)}" data-sm-task="${esc(t.id)}" style="height:26px;font-size:11.5px">本地工具打开</button>
                </div>
              </div>`).join('')}
          </div>` : ''}
      </div>`;
  }

  function normCommentText(s) {
    return String(s || '').replace(/\r\n/g, '\n').trim();
  }

  function taskCommentsList(t) {
    const meta = ui.taskMetaCache[t.id];
    const localList = t.comments || [];
    let combined;
    if (meta && Array.isArray(meta.comments)) {
      const seenIds = new Set();
      const seenTexts = new Set();
      for (const c of meta.comments) {
        if (c?.id) seenIds.add(String(c.id));
        const txt = normCommentText(c?.content);
        if (txt) seenTexts.add(txt);
      }
      const keptLocal = localList.filter(c => {
        const id = String(c?.id || '');
        if (!id.startsWith('dt_p_') && !id.startsWith('dt_c_') && !id.startsWith('local_')) return false;
        const txt = normCommentText(c?.content);
        return (!id || !seenIds.has(id)) && (!txt || !seenTexts.has(txt));
      });
      combined = keptLocal.length ? [...keptLocal, ...meta.comments] : meta.comments;
    } else {
      combined = localList;
    }
    const raw = [];
    const dedupIds = new Set();
    const dedupTexts = new Set();
    for (const c of combined) {
      if (!c) continue;
      const id = String(c.id || '');
      const txt = normCommentText(c.content);
      if (id && dedupIds.has(id)) continue;
      if (txt && dedupTexts.has(txt)) continue;
      if (id) dedupIds.add(id);
      if (txt) dedupTexts.add(txt);
      raw.push(c);
    }
    if (raw.length <= 1) return raw;
    const desc = ui.cmtSortDesc !== false;
    return raw.map((c, idx) => ({ c, idx, ts: Number(c.createdAtMs) || parseTaskTimeMs(c.createdAt) }))
      .sort((a, b) => {
        if (a.ts && b.ts && a.ts !== b.ts) return desc ? (b.ts - a.ts) : (a.ts - b.ts);
        // Backend stores comments newest-first (idx 0 = newest), so preserve idx order in desc and invert in asc
        return desc ? (a.idx - b.idx) : (b.idx - a.idx);
      })
      .map(x => x.c);
  }
  function isOwnComment(t, c) {
    if (!c) return false;
    if (c.isMine) return true;
    const a = String(c.author || '').trim();
    if (a === '我') return true;
    if (t.source === 'local') return true;
    return false;
  }
  function commentSnippet(content) {
    const plain = String(content || '')
      .replace(/^>\s?.*$/gm, '')
      .replace(/!\[[^\]]*\]\([^)]*\)/g, '[图片]')
      .replace(/[#*`~]/g, '')
      .replace(/\s+/g, ' ')
      .trim();
    return plain.length > 56 ? plain.slice(0, 56) + '…' : plain;
  }

  // Convert WYSIWYG contenteditable DOM cleanly back into pure Markdown
  function htmlToMarkdown(root) {
    if (!root) return '';
    const walk = (node, listDepth = 0) => {
      if (!node) return '';
      if (node.nodeType === 3) {
        return (node.nodeValue || '').replace(/\u00a0/g, ' ');
      }
      if (node.nodeType !== 1) return '';
      const tag = node.tagName.toLowerCase();
      if (node.classList?.contains('md-img-wrap')) {
        const img = node.querySelector('img');
        const url = node.getAttribute('data-open-inline-url') || node.getAttribute('data-inline-local-path') || node.getAttribute('data-lb-src') || img?.getAttribute('data-inline-img') || img?.getAttribute('data-inline-local-img') || img?.getAttribute('src') || '';
        const alt = node.getAttribute('data-inline-alt') || node.getAttribute('data-lb-title') || img?.getAttribute('alt') || '图片';
        return url ? `![${alt}](${url})` : '';
      }
      if (node.classList?.contains('md-img-loading') || node.classList?.contains('md-img-cap') || node.classList?.contains('t3-code-hd')) return '';
      if (node.classList?.contains('md-file-pill')) {
        const rawRef = node.getAttribute('data-open-local-file') || node.getAttribute('data-open-local-image') || '';
        return rawRef ? `\`${rawRef}\`` : (node.textContent || '').replace(/^[📄🖼]\s*/, '').trim();
      }
      if (tag === 'br') return '\n';
      if (tag === 'hr') return '\n---\n';
      if (tag === 'img') {
        const alt = node.getAttribute('alt') || '图片';
        const src = node.getAttribute('data-inline-img') || node.getAttribute('data-inline-local-img') || node.getAttribute('src') || '';
        return src ? `![${alt}](${src})` : '';
      }
      if (node.classList?.contains('md-mention')) {
        return (node.textContent || '').replace(/\u00a0/g, ' ').trim();
      }
      if (tag === 'pre') {
        const lang = node.getAttribute('data-lang') || '';
        const codeTxt = (node.textContent || '').replace(/\r\n/g, '\n').replace(/\n$/, '');
        return `\n\`\`\`${lang}\n${codeTxt}\n\`\`\`\n`;
      }
      if (tag === 'code') {
        const t = (node.textContent || '').replace(/\u00a0/g, ' ');
        return t ? `\`${t}\`` : '';
      }
      if (tag === 'table') {
        const rows = Array.from(node.querySelectorAll('tr')).map(tr =>
          Array.from(tr.children).map(td => walk(td, listDepth).replace(/\n+/g, ' ').replace(/\|/g, '\\|').trim())
        ).filter(r => r.length > 0);
        if (!rows.length) return '';
        const colCnt = Math.max(...rows.map(r => r.length));
        const padRow = r => {
          const out = [...r];
          while (out.length < colCnt) out.push('');
          return `| ${out.join(' | ')} |`;
        };
        const sep = `| ${Array(colCnt).fill('---').join(' | ')} |`;
        return '\n' + [padRow(rows[0]), sep, ...rows.slice(1).map(padRow)].join('\n') + '\n';
      }
      const childrenMd = () => Array.from(node.childNodes).map(c => walk(c, listDepth)).join('');
      if (tag === 'strong' || tag === 'b') {
        const inner = childrenMd();
        return inner.trim() ? `**${inner.trim()}**` : inner;
      }
      if (tag === 'em' || tag === 'i') {
        const inner = childrenMd();
        return inner.trim() ? `*${inner.trim()}*` : inner;
      }
      if (tag === 'del' || tag === 's' || tag === 'strike') {
        const inner = childrenMd();
        return inner.trim() ? `~~${inner.trim()}~~` : inner;
      }
      if (tag === 'a') {
        const href = node.getAttribute('data-open-url') || node.getAttribute('href') || '';
        const lbl = childrenMd().trim() || href;
        if (!href || href === '#') return lbl;
        return `[${lbl}](${href})`;
      }
      if (/^h[1-6]$/.test(tag)) {
        const lvl = Number(tag[1]);
        const txt = childrenMd().trim();
        return txt ? `\n${'#'.repeat(lvl)} ${txt}\n` : '';
      }
      if (tag === 'blockquote') {
        const inner = childrenMd().trim();
        if (!inner) return '';
        return '\n' + inner.split('\n').map(l => `> ${l}`).join('\n') + '\n';
      }
      if (tag === 'ul' || tag === 'ol') {
        let idx = 1;
        const lines = [];
        const indent = '  '.repeat(listDepth);
        Array.from(node.children).forEach(li => {
          if (li.tagName.toLowerCase() !== 'li') return;
          const liMd = Array.from(li.childNodes).map(c => walk(c, listDepth + 1)).join('').trim();
          const prefix = tag === 'ol' ? `${idx++}. ` : '- ';
          const parts = liMd.split('\n');
          lines.push(indent + prefix + parts[0]);
          for (let k = 1; k < parts.length; k++) {
            lines.push(parts[k].startsWith('  ') ? parts[k] : indent + '  ' + parts[k]);
          }
        });
        return '\n' + lines.join('\n') + '\n';
      }
      if (tag === 'p') {
        const inner = childrenMd().replace(/\n$/, '');
        return inner ? `${inner}\n\n` : '\n';
      }
      if (tag === 'div') {
        const inner = childrenMd().replace(/\n$/, '');
        return inner ? `${inner}\n` : '\n';
      }
      return childrenMd();
    };
    return Array.from(root.childNodes).map(c => walk(c, 0)).join('')
      .replace(/\r\n/g, '\n')
      .replace(/[ \t]+\n/g, '\n')
      .replace(/\n{3,}/g, '\n\n')
      .trim();
  }

  function getEditorMarkdown(scope, taskId) {
    if (scope === 'edit') {
      if (ui.cmtSourceEdit) return $('#cmtEditInput')?.value ?? (ui.editingComment?.content || '');
      const w = $('#cmtEditWysiwyg');
      return w ? htmlToMarkdown(w) : (ui.editingComment?.content || '');
    }
    if (ui.cmtSourceMain) return $('#taskCommentInput')?.value ?? (ui.drafts['cmt:' + taskId] || '');
    const w = $('#taskCommentWysiwyg');
    return w ? htmlToMarkdown(w) : (ui.drafts['cmt:' + taskId] || '');
  }

  function syncWysiwygEmptyClass(el) {
    if (!el) return;
    const txt = (el.textContent || '').replace(/\u00a0/g, '').trim();
    const hasMedia = !!el.querySelector('img, pre, hr');
    el.classList.toggle('is-empty', !txt && !hasMedia);
  }

  function refreshToolbarActiveStates() {
    const activeEl = document.activeElement;
    if (!activeEl || !activeEl.classList?.contains('md-wysiwyg')) return;
    const scope = activeEl.id === 'cmtEditWysiwyg' ? 'edit' : 'main';
    const tb = document.querySelector(`.md-toolbar[data-md-scope="${scope}"]`);
    if (!tb) return;
    const check = (act, cmd) => {
      let on = false;
      try { on = document.queryCommandState(cmd); } catch {}
      tb.querySelector(`[data-md-act="${act}"]`)?.classList.toggle('active', Boolean(on));
    };
    check('bold', 'bold');
    check('italic', 'italic');
    check('strike', 'strikeThrough');
    check('ul', 'insertUnorderedList');
    check('ol', 'insertOrderedList');
  }

  function renderMdToolbar(scope, isYX, taskId) {
    const isSrc = scope === 'edit' ? ui.cmtSourceEdit : ui.cmtSourceMain;
    return `
      <div class="md-toolbar" data-md-scope="${scope}">
        <div class="md-tb-grp">
          <button class="md-tb-btn" type="button" data-md-act="bold" data-md-scope="${scope}" title="加粗 (Ctrl+B)">B</button>
          <button class="md-tb-btn is-italic" type="button" data-md-act="italic" data-md-scope="${scope}" title="斜体 (Ctrl+I)">I</button>
          <button class="md-tb-btn is-strike" type="button" data-md-act="strike" data-md-scope="${scope}" title="删除线">S</button>
          <span class="md-tb-sep"></span>
          <button class="md-tb-btn" type="button" data-md-act="h3" data-md-scope="${scope}" title="标题">H</button>
          <button class="md-tb-btn" type="button" data-md-act="ul" data-md-scope="${scope}" title="无序列表">• 列表</button>
          <button class="md-tb-btn" type="button" data-md-act="ol" data-md-scope="${scope}" title="有序列表">1. 序号</button>
          <button class="md-tb-btn" type="button" data-md-act="quote" data-md-scope="${scope}" title="引用块">&gt; 引用</button>
          <span class="md-tb-sep"></span>
          <button class="md-tb-btn is-mono" type="button" data-md-act="code" data-md-scope="${scope}" title="行内代码">&lt;/&gt;</button>
          <button class="md-tb-btn is-mono" type="button" data-md-act="codeblock" data-md-scope="${scope}" title="代码块">{ }</button>
          <button class="md-tb-btn" type="button" data-md-act="link" data-md-scope="${scope}" title="插入超链接">链接</button>
          ${isYX && scope === 'main' ? `<span class="md-tb-sep"></span><button class="md-tb-btn is-mention" type="button" data-trigger-mention="${esc(taskId)}" title="选择并 @ 云效成员">@人</button>` : ''}
        </div>
        <button class="md-tb-btn${isSrc ? ' active' : ''}" type="button" data-md-mode-toggle="${scope}" title="${isSrc ? '切换回所见即所得预览编辑模式' : '切换到 Markdown 源码模式'}">${isSrc ? '预览模式' : '源码'}</button>
      </div>`;
  }

  function applyMdFormat(scope, act) {
    const isSrc = scope === 'edit' ? ui.cmtSourceEdit : ui.cmtSourceMain;
    if (isSrc) {
      const targetId = scope === 'edit' ? 'cmtEditInput' : 'taskCommentInput';
      const el = document.getElementById(targetId);
      if (!el) return;
      el.focus();
      const val = el.value;
      const start = el.selectionStart ?? val.length;
      const end = el.selectionEnd ?? start;
      const sel = val.slice(start, end);
      let ins = '', curStart = start, curEnd = end;
      const wrap = (l, r, ph) => {
        const inner = sel || ph;
        ins = l + inner + r;
        curStart = start + l.length;
        curEnd = curStart + inner.length;
      };
      const linePrefix = (prefix, ph) => {
        if (sel) {
          ins = sel.split('\n').map((ln, idx) => (prefix === '1. ' ? `${idx + 1}. ` : prefix) + ln).join('\n');
          curStart = start; curEnd = start + ins.length;
        } else {
          const needNL = start > 0 && val[start - 1] !== '\n';
          ins = (needNL ? '\n' : '') + prefix + ph;
          curStart = start + (needNL ? 1 : 0) + prefix.length;
          curEnd = curStart + ph.length;
        }
      };
      if (act === 'bold') wrap('**', '**', '加粗文本');
      else if (act === 'italic') wrap('*', '*', '斜体文本');
      else if (act === 'strike') wrap('~~', '~~', '删除文本');
      else if (act === 'code') wrap('`', '`', 'code');
      else if (act === 'h3') linePrefix('### ', '小标题');
      else if (act === 'ul') linePrefix('- ', '列表项');
      else if (act === 'ol') linePrefix('1. ', '步骤说明');
      else if (act === 'quote') linePrefix('> ', '引用内容');
      else if (act === 'codeblock') {
        const needNL = start > 0 && val[start - 1] !== '\n';
        const inner = sel || '代码内容';
        const pre = (needNL ? '\n' : '') + '```\n';
        ins = pre + inner + '\n```';
        curStart = start + pre.length; curEnd = curStart + inner.length;
      } else if (act === 'link') {
        const lbl = sel || '链接说明';
        ins = `[${lbl}](https://)`;
        curStart = start + lbl.length + 3; curEnd = start + ins.length - 1;
      }
      el.value = val.slice(0, start) + ins + val.slice(end);
      el.setSelectionRange(curStart, curEnd);
      autoSizeMdTextarea(el);
      if (scope === 'main' && ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = el.value;
      if (scope === 'edit' && ui.editingComment) ui.editingComment.content = el.value;
      return;
    }

    // Default WYSIWYG rich preview editing mode!
    const wId = scope === 'edit' ? 'cmtEditWysiwyg' : 'taskCommentWysiwyg';
    const ed = document.getElementById(wId);
    if (!ed) return;
    ed.focus();
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0 || !ed.contains(sel.anchorNode)) {
      const r = document.createRange();
      r.selectNodeContents(ed);
      r.collapse(false);
      sel?.removeAllRanges();
      sel?.addRange(r);
    }
    const curSel = window.getSelection();
    const selText = curSel ? curSel.toString() : '';

    if (act === 'bold') {
      document.execCommand('bold', false, null);
    } else if (act === 'italic') {
      document.execCommand('italic', false, null);
    } else if (act === 'strike') {
      document.execCommand('strikeThrough', false, null);
    } else if (act === 'ul') {
      document.execCommand('insertUnorderedList', false, null);
    } else if (act === 'ol') {
      document.execCommand('insertOrderedList', false, null);
    } else if (act === 'h3') {
      const inH = curSel?.anchorNode?.parentElement?.closest('h1,h2,h3,h4');
      document.execCommand('formatBlock', false, inH ? 'P' : 'H3');
    } else if (act === 'quote') {
      const inQ = curSel?.anchorNode?.parentElement?.closest('blockquote');
      document.execCommand('formatBlock', false, inQ ? 'P' : 'BLOCKQUOTE');
    } else if (act === 'code') {
      const txt = selText || 'code';
      document.execCommand('insertHTML', false, `<code class="md-code">${esc(txt)}</code>&nbsp;`);
    } else if (act === 'codeblock') {
      const txt = selText || '代码内容';
      document.execCommand('insertHTML', false, `<pre class="md-pre"><code>${esc(txt)}</code></pre><p><br></p>`);
    } else if (act === 'link') {
      const lbl = selText || '链接说明';
      document.execCommand('insertHTML', false, `<a class="md-link" href="https://">${esc(lbl)}</a>&nbsp;`);
    }

    syncWysiwygEmptyClass(ed);
    const md = htmlToMarkdown(ed);
    if (scope === 'main' && ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = md;
    if (scope === 'edit' && ui.editingComment) ui.editingComment.content = md;
    refreshToolbarActiveStates();
  }

  function autoSizeMdTextarea(ta) {
    if (!ta) return;
    const isEdit = ta.id === 'cmtEditInput';
    const minH = isEdit ? 240 : 150;
    const maxH = isEdit ? Math.max(340, Math.round(window.innerHeight * 0.62)) : 440;
    ta.style.height = 'auto';
    const targetH = Math.min(Math.max(ta.scrollHeight + 8, minH), maxH);
    ta.style.height = targetH + 'px';
  }

  function renderCommentsSection(t) {
    const comments = taskCommentsList(t);
    const loading = ui.taskMetaLoading.has(t.id);
    const draft = ui.drafts['cmt:' + t.id] || '';
    const isYX = t.source === 'yunxiao';
    const srcHint = isYX
      ? '同步发表到云效评论 · 默认预览编辑模式 · 输入 @ 选择成员'
      : (t.source === 'dida365' || t.source === 'dingtalk_dida') ? '同步发表到滴答评论' : '保存到本地备注历史';
    const replyCtx = ui.replyingComment && ui.replyingComment.taskId === t.id ? ui.replyingComment : null;
    const mainPh = replyCtx
      ? `回复 @${replyCtx.author}（Ctrl+Enter 提交 · Esc 取消回复）...`
      : `输入评论或备注（${srcHint} · Ctrl+Enter 提交）...`;
    return `
      <div class="sheet-sec" style="margin-top:4px">
        <div class="sheet-sec-hd">
          <h4>评论与备注历史（${comments.length}）</h4>
          <div style="display:flex;align-items:center;gap:6px">
            <button class="sb-mini-act" type="button" id="btnToggleCmtSort" title="切换评论按时间倒序/正序排列">${ui.cmtSortDesc !== false ? '最新在前 ↓' : '最早在前 ↑'}</button>
            <button class="sb-mini-act" data-refresh-meta="${esc(t.id)}">${loading ? '加载中...' : '刷新远端评论'}</button>
          </div>
        </div>
        <div class="comments-list">
          ${comments.length
            ? comments.map(c => {
                const mine = isOwnComment(t, c);
                const editing = ui.editingComment && ui.editingComment.taskId === t.id && ui.editingComment.commentId === c.id;
                const armedDel = ui.deletingCommentId === `${t.id}:${c.id}`;
                return `
                  <div class="comment-card${editing ? ' is-editing' : ''}" data-cmt-id="${esc(c.id)}">
                    <div class="comment-hd">
                      <div class="comment-hd-l">
                        <strong>${esc(c.author || '记录')}</strong>
                        ${mine ? `<span class="cmt-mine-tag">我</span>` : ''}
                        ${c.edited ? `<span class="cmt-edited-tag">（已编辑）</span>` : ''}
                      </div>
                      <div class="comment-hd-r">
                        <div class="cmt-acts">
                          <button class="cmt-act-btn" type="button" data-reply-cmt="${esc(c.id)}" data-cmt-task="${esc(t.id)}" title="引用并回复这条评论">回复</button>
                          ${mine ? `<button class="cmt-act-btn" type="button" data-edit-cmt="${esc(c.id)}" data-cmt-task="${esc(t.id)}" title="编辑我发出的评论">编辑</button>` : ''}
                          ${mine ? (isYX
                            ? `<button class="cmt-act-btn danger" type="button" data-del-yx-cmt="${esc(c.id)}" data-cmt-task="${esc(t.id)}" data-yx-url="${esc(t.sourceUrl || '')}" title="前往云效网页删除这条评论">删除</button>`
                            : `<button class="cmt-act-btn danger${armedDel ? ' armed' : ''}" type="button" data-del-cmt="${esc(c.id)}" data-cmt-task="${esc(t.id)}" title="${armedDel ? '再次点击确认删除' : '删除这条评论'}">${armedDel ? '确认删除' : '删除'}</button>`) : ''}
                        </div>
                        <span>${esc(c.createdAt || '')}</span>
                      </div>
                    </div>
                    ${editing ? `
                      <div class="cmt-edit-box">
                        <div class="md-editor-shell">
                          ${renderMdToolbar('edit', isYX, t.id)}
                          ${ui.cmtSourceEdit
                            ? `<textarea class="cmt-edit-ta" id="cmtEditInput" data-edit-ta-task="${esc(t.id)}" data-edit-ta-id="${esc(c.id)}">${esc(ui.editingComment.content)}</textarea>`
                            : `<div class="md-wysiwyg is-edit${ui.editingComment.content.trim() ? '' : ' is-empty'}" id="cmtEditWysiwyg" contenteditable="true" data-placeholder="输入评论内容...">${ui.editingComment.content.trim() ? renderMarkdown(ui.editingComment.content, t.id, { plain: true }) : ''}</div>`}
                        </div>
                        <div class="cmt-edit-bar">
                          <span class="cmt-edit-hint">${isYX ? '云效个人令牌暂未开放改原评论接口：改好后点「复制并去云效修改」，切回星舵将自动刷新' : '修改后同步更新 · Ctrl+Enter 保存'}</span>
                          <div class="cmt-edit-btns">
                            <button class="btn" type="button" data-cancel-edit-cmt="1" style="height:26px;font-size:11.5px">取消</button>
                            ${isYX
                              ? `<button class="btn primary" type="button" data-copy-open-yx-cmt="${esc(c.id)}" data-cmt-task="${esc(t.id)}" data-yx-url="${esc(t.sourceUrl || '')}" style="height:26px;font-size:11.5px">复制并去云效修改</button>`
                              : `<button class="btn primary" type="button" data-save-edit-cmt="${esc(c.id)}" data-cmt-task="${esc(t.id)}" style="height:26px;font-size:11.5px">保存修改</button>`}
                          </div>
                        </div>
                      </div>` : `<div class="comment-body">${renderMarkdown(c.content, t.id)}</div>`}
                  </div>`;
              }).join('')
            : `<div style="font-size:11.5px;color:var(--text-3);padding:4px 2px">${loading ? '正在拉取原平台评论历史...' : '暂无评论或备注记录，可直接在下方添加。'}</div>`}
        </div>
        <div class="comment-composer-wrap">
          ${replyCtx ? `
            <div class="cmt-reply-bar">
              <span>回复 <strong>@${esc(replyCtx.author)}</strong>${replyCtx.snippet ? `：「${esc(replyCtx.snippet)}」` : ''}</span>
              <button class="cmt-act-btn" type="button" data-cancel-reply="1" title="取消回复">✕ 取消</button>
            </div>` : ''}
          <div class="md-editor-shell">
            ${renderMdToolbar('main', isYX, t.id)}
            <div class="comment-composer">
              ${ui.cmtSourceMain
                ? `<textarea id="taskCommentInput" placeholder="${esc(mainPh)}">${esc(draft)}</textarea>`
                : `<div class="md-wysiwyg${draft.trim() ? '' : ' is-empty'}" id="taskCommentWysiwyg" contenteditable="true" data-placeholder="${esc(mainPh)}">${draft.trim() ? renderMarkdown(draft, t.id, { plain: true }) : ''}</div>`}
              <button class="btn primary" data-add-comment="${esc(t.id)}" style="height:32px;flex-shrink:0">${replyCtx ? '发送回复' : '发表评论'}</button>
            </div>
          </div>
        </div>
      </div>`;
  }

  // @Mention autocomplete state & controller for Yunxiao comments
  const mentionState = { open: false, taskId: '', start: -1, end: -1, query: '', items: [], activeIdx: 0 };
  const MENTION_COLORS = ['#2563eb', '#7c3aed', '#0e7490', '#047857', '#b45309', '#be185d', '#4f46e5'];
  function mentionAvatarColor(name) {
    let h = 0;
    for (const ch of String(name || '')) h = (h * 31 + ch.charCodeAt(0)) >>> 0;
    return MENTION_COLORS[h % MENTION_COLORS.length];
  }
  function getMentionCandidates(t) {
    if (!t) return [];
    const seen = new Set();
    const out = [];
    const push = (id, name, role, username) => {
      const n = String(name || '').trim();
      if (!n || n === '我' || n === '记录') return;
      const key = n.toLowerCase();
      if (seen.has(key)) return;
      seen.add(key);
      out.push({ id: String(id || n).trim(), name: n, role: String(role || '').trim(), username: String(username || '').trim() });
    };
    const meta = ui.taskMetaCache[t.id];
    (meta?.members || []).forEach(m => push(m.id, m.name, m.role, m.username));
    if (t.sourceAssignee) push(t.sourceAssigneeId || t.sourceAssignee, t.sourceAssignee, '处理人');
    if (t.sourceRequester) push(t.sourceRequester, t.sourceRequester, '提出人');
    (meta?.comments || t.comments || []).forEach(c => push(c.author, c.author, '评论参与'));
    (ui.snap?.tasks || []).forEach(other => {
      if (other.source !== t.source) return;
      const role = (t.sourceProject && other.sourceProject === t.sourceProject) ? '本项目成员' : '组织成员';
      if (other.sourceAssignee) push(other.sourceAssigneeId || other.sourceAssignee, other.sourceAssignee, role);
      if (other.sourceRequester) push(other.sourceRequester, other.sourceRequester, role);
      (other.comments || []).forEach(c => push(c.author, c.author, role));
    });
    return out;
  }
  function ensureMentionPortal() {
    let el = document.getElementById('cmtMentionMenu');
    if (!el) {
      el = document.createElement('div');
      el.id = 'cmtMentionMenu';
      el.className = 'mention-popover';
      el.setAttribute('role', 'listbox');
      el.setAttribute('aria-label', '选择要提及的成员');
      document.body.appendChild(el);
    }
    return el;
  }
  function positionMentionMenu(menu) {
    const anchor = $('#taskCommentInput') || $('#taskCommentWysiwyg') || $('.comment-composer-wrap');
    if (!menu || !anchor || !anchor.isConnected) { closeMentionMenu(); return; }
    const r = anchor.getBoundingClientRect();
    if (!r || (!r.width && !r.height)) { closeMentionMenu(); return; }
    const w = Math.min(320, Math.max(240, window.innerWidth - 24));
    const left = Math.max(12, Math.min(r.left, window.innerWidth - w - 12));
    const spaceAbove = r.top - 12;
    const spaceBelow = window.innerHeight - r.bottom - 12;
    menu.style.left = `${Math.round(left)}px`;
    menu.style.width = `${Math.round(w)}px`;
    if (spaceAbove >= 160 || spaceAbove >= spaceBelow) {
      menu.style.bottom = `${Math.round(window.innerHeight - r.top + 6)}px`;
      menu.style.top = 'auto';
      menu.style.maxHeight = `${Math.max(120, Math.min(256, Math.floor(spaceAbove)))}px`;
    } else {
      menu.style.top = `${Math.round(r.bottom + 6)}px`;
      menu.style.bottom = 'auto';
      menu.style.maxHeight = `${Math.max(120, Math.min(256, Math.floor(spaceBelow)))}px`;
    }
  }
  function closeMentionMenu() {
    mentionState.open = false;
    mentionState.items = [];
    mentionState.activeIdx = 0;
    const menu = document.getElementById('cmtMentionMenu');
    if (menu) { menu.classList.remove('open'); menu.innerHTML = ''; }
  }
  function renderMentionPopover() {
    if (!mentionState.open) return;
    const menu = ensureMentionPortal();
    const loading = ui.taskMetaLoading.has(mentionState.taskId);
    const items = mentionState.items;
    if (mentionState.activeIdx >= items.length) mentionState.activeIdx = 0;
    if (mentionState.activeIdx < 0) mentionState.activeIdx = Math.max(0, items.length - 1);
    const hdLeft = mentionState.query
      ? `<strong>@${esc(mentionState.query)}</strong> · 匹配 ${items.length} 人`
      : `<strong>选择要 @ 的云效成员</strong>（${items.length} 人）`;
    const body = items.length
      ? items.map((m, idx) => `
          <div class="mention-item${idx === mentionState.activeIdx ? ' active' : ''}" role="option" aria-selected="${idx === mentionState.activeIdx}" data-pick-mention="${idx}">
            <span class="mention-avatar" style="background:${mentionAvatarColor(m.name)}">${esc(m.name.slice(0, 1).toUpperCase())}</span>
            <div class="mention-meta">
              <span class="mention-name">${esc(m.name)}</span>
              ${m.role ? `<span class="mention-role">${esc(m.role)}</span>` : ''}
            </div>
          </div>`).join('')
      : `<div class="mention-empty">${loading ? '正在拉取云效项目成员列表...' : (mentionState.query ? `未找到匹配“${esc(mentionState.query)}”的成员` : '暂无可选成员，可点击「刷新远端评论」拉取项目成员')}</div>`;
    menu.innerHTML = `
      <div class="mention-hd">
        <span>${hdLeft}</span>
        <span>↑↓ 选择 · Enter 插入</span>
      </div>
      <div class="mention-list">${body}</div>`;
    menu.classList.add('open');
    positionMentionMenu(menu);
    menu.querySelector('.mention-item.active')?.scrollIntoView({ block: 'nearest' });
  }
  function syncMentionMenuFromCaret(el) {
    if (!el || (el.id !== 'taskCommentInput' && el.id !== 'taskCommentWysiwyg')) return;
    const t = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
    if (!t || t.source !== 'yunxiao') { closeMentionMenu(); return; }
    let before = '', pos = 0, mode = 'ta', textNode = null;
    if (el.id === 'taskCommentInput') {
      pos = el.selectionStart ?? el.value.length;
      before = el.value.slice(0, pos);
    } else {
      mode = 'wysiwyg';
      const sel = window.getSelection();
      if (!sel || !sel.rangeCount || !el.contains(sel.anchorNode)) { closeMentionMenu(); return; }
      if (sel.anchorNode.nodeType === 3) {
        textNode = sel.anchorNode;
        pos = sel.anchorOffset;
        before = (textNode.nodeValue || '').slice(0, pos);
      } else if (sel.anchorNode.nodeType === 1 && sel.anchorOffset > 0) {
        const prev = sel.anchorNode.childNodes[sel.anchorOffset - 1];
        if (prev && prev.nodeType === 3) {
          textNode = prev;
          pos = (prev.nodeValue || '').length;
          before = prev.nodeValue || '';
        } else {
          closeMentionMenu(); return;
        }
      } else {
        closeMentionMenu(); return;
      }
    }
    const m = before.match(/(^|[\s(>：:，,。；;（\u00a0])@([^\s@\u00a0]{0,24})$/);
    if (!m) { closeMentionMenu(); return; }
    const query = m[2] || '';
    const start = pos - query.length - 1;
    const all = getMentionCandidates(t);
    const q = query.toLowerCase();
    const filtered = q
      ? all.filter(x => x.name.toLowerCase().includes(q) || x.username.toLowerCase().includes(q) || x.role.toLowerCase().includes(q))
      : all;
    const prevKey = mentionState.items[mentionState.activeIdx]?.name;
    mentionState.open = true;
    mentionState.taskId = t.id;
    mentionState.mode = mode;
    mentionState.textNode = textNode;
    mentionState.start = start;
    mentionState.end = pos;
    mentionState.query = query;
    mentionState.items = filtered;
    const keepIdx = prevKey ? filtered.findIndex(x => x.name === prevKey) : -1;
    mentionState.activeIdx = keepIdx >= 0 ? keepIdx : 0;
    renderMentionPopover();
    if (!ui.taskMetaCache[t.id]) ensureTaskMeta(t.id, false);
  }
  function insertMentionMember(idx) {
    const member = mentionState.items[idx];
    if (!member) { closeMentionMenu(); return; }
    if (mentionState.mode === 'wysiwyg') {
      const ed = $('#taskCommentWysiwyg');
      const tn = mentionState.textNode;
      if (!ed || !tn || !ed.contains(tn)) { closeMentionMenu(); return; }
      const val = tn.nodeValue || '';
      const start = Math.max(0, Math.min(mentionState.start, val.length));
      const end = Math.max(start, Math.min(mentionState.end, val.length));
      const r = document.createRange();
      r.setStart(tn, start);
      r.setEnd(tn, end);
      r.deleteContents();
      const span = document.createElement('span');
      span.className = 'md-mention';
      span.setAttribute('contenteditable', 'false');
      span.textContent = `@${member.name}`;
      const space = document.createTextNode('\u00a0');
      r.insertNode(space);
      r.insertNode(span);
      const sel = window.getSelection();
      const nr = document.createRange();
      nr.setStartAfter(space);
      nr.collapse(true);
      sel?.removeAllRanges();
      sel?.addRange(nr);
      ed.focus();
      syncWysiwygEmptyClass(ed);
      if (ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = htmlToMarkdown(ed);
      closeMentionMenu();
      return;
    }
    const ta = $('#taskCommentInput');
    if (!ta) { closeMentionMenu(); return; }
    const val = ta.value;
    const start = Math.max(0, Math.min(mentionState.start, val.length));
    const end = Math.max(start, Math.min(mentionState.end, val.length));
    const token = `@${member.name} `;
    ta.value = val.slice(0, start) + token + val.slice(end);
    const nextPos = start + token.length;
    ta.focus();
    ta.setSelectionRange(nextPos, nextPos);
    if (ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = ta.value;
    closeMentionMenu();
  }
  function triggerMentionButton() {
    if (!ui.cmtSourceMain) {
      const ed = $('#taskCommentWysiwyg');
      if (!ed) return;
      ed.focus();
      const sel = window.getSelection();
      if (!sel || !sel.rangeCount || !ed.contains(sel.anchorNode)) {
        const r = document.createRange();
        r.selectNodeContents(ed);
        r.collapse(false);
        sel?.removeAllRanges();
        sel?.addRange(r);
      }
      let needSpace = false;
      if (sel && sel.rangeCount && sel.anchorNode?.nodeType === 3) {
        const prevTxt = (sel.anchorNode.nodeValue || '').slice(0, sel.anchorOffset);
        needSpace = prevTxt.length > 0 && !/[\s(>：:，,。；;（\u00a0]$/.test(prevTxt);
      }
      document.execCommand('insertText', false, needSpace ? ' @' : '@');
      syncWysiwygEmptyClass(ed);
      if (ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = htmlToMarkdown(ed);
      syncMentionMenuFromCaret(ed);
      return;
    }
    const ta = $('#taskCommentInput');
    if (!ta) return;
    ta.focus();
    const pos = ta.selectionStart ?? ta.value.length;
    const before = ta.value.slice(0, pos);
    const after = ta.value.slice(pos);
    if (!/(^|[\s(>：:，,。；;（])@([^\s@]{0,24})$/.test(before)) {
      const needSpace = before.length > 0 && !/[\s(>：:，,。；;（]$/.test(before);
      const ins = (needSpace ? ' ' : '') + '@';
      ta.value = before + ins + after;
      const nextPos = pos + ins.length;
      ta.setSelectionRange(nextPos, nextPos);
      if (ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = ta.value;
    }
    syncMentionMenuFromCaret(ta);
  }

  function ensureTaskMeta(taskId, force) {
    if (!taskId) return;
    if (!force && (ui.taskMetaCache[taskId] || ui.taskMetaLoading.has(taskId))) return;
    const seq = (ui.metaSeq[taskId] = (ui.metaSeq[taskId] || 0) + 1);
    ui.taskMetaLoading.add(taskId);
    callBackend('fetchTaskMeta', { taskId, force: Boolean(force) })
      .then(meta => {
        if (ui.metaSeq[taskId] !== seq) return;
        ui.taskMetaLoading.delete(taskId);
        if (meta) {
          ui.taskMetaCache[taskId] = meta;
          const tObj = (ui.snap?.tasks || []).find(x => x.id === taskId);
          if (tObj && Array.isArray(meta.comments) && tObj.source !== 'local') {
            tObj.comments = meta.comments;
          }
          if (tObj && meta.description && meta.description !== tObj.description) {
            tObj.description = meta.description;
            if (Array.isArray(tObj.fields)) {
              const df = tObj.fields.find(f => f.k === '描述' || f.k === '说明');
              if (df) df.v = meta.description;
            }
          }
          if (mentionState.open && mentionState.taskId === taskId) {
            syncMentionMenuFromCaret(ui.cmtSourceMain ? $('#taskCommentInput') : $('#taskCommentWysiwyg'));
          }
          const activeEl = document.activeElement;
          const activeId = activeEl?.id || '';
          const editingActive = isInlineTextEditing() || activeId === 'termCmdInput' || activeId === 'taskCommentInput' || activeId === 'taskCommentWysiwyg' || activeId === 'cmtEditInput' || activeId === 'cmtEditWysiwyg' || activeId === 'steerInput' || activeId === 'cpAnswerInput' || activeId === 'wbEditInput' || activeId === 'rwFeedbackInput' || activeId === 'rvTargetStatus' || activeId === 'liveModel' || activeId === 'liveEffort' || activeId === 'liveMode' || activeId === 'liveSandbox';
          if (ui.selectedId === taskId && ui.canvasMode === 'focus') {
            if (!editingActive) {
              const fs = captureFocusState();
              saveDrafts();
              renderFocus();
              restoreFocusState(fs);
            } else {
              const rvSel = $('#rvTargetStatus');
              if (rvSel && rvSel.dataset.rvTask === taskId && Array.isArray(meta.statuses) && meta.statuses.length && activeId !== 'rvTargetStatus') {
                const draftSt = ui.drafts['rvst:' + taskId];
                const keepVal = (draftSt && meta.statuses.some(s => s.id === draftSt)) ? draftSt : pickSmartYunxiaoStatusId(tObj || {}, meta.statuses);
                rvSel.innerHTML = meta.statuses.map(s => `<option value="${esc(s.id)}" data-st-name="${esc(s.name)}" ${s.id === keepVal ? 'selected' : ''}>${esc(s.name)}${s.name === '已修复' ? '（缺陷推荐）' : ''}</option>`).join('');
              }
              ui.lastFocusSig = '';
              ui.deferredRenderAll = true;
            }
          }
        }
      })
      .catch(() => { if (ui.metaSeq[taskId] === seq) ui.taskMetaLoading.delete(taskId); });
  }

  function renderStagedChips(list, scope) {
    if (!list || !list.length) return '';
    const safeScope = esc(scope);
    const canSort = list.length > 1;
    return `<div class="staged-strip" data-staged-strip="${safeScope}">${list.map((it, idx) => {
      const safePreview = esc(safeImgSrc(it.previewUrl || ''));
      const safeName = esc(it.name || '未命名文件');
      if (safePreview) {
        return `
      <div class="staged-chip is-img" draggable="true" data-staged-scope="${safeScope}" data-staged-idx="${idx}" title="${safeName}（点击缩略图放大预览${canSort ? ' · 拖拽可调整顺序' : ''}）">
        <div class="staged-thumb-wrap" data-lb-src="${safePreview}" data-lb-title="${safeName}">
          <img class="staged-thumb" src="${safePreview}" alt="${safeName}" draggable="false" />
          <span class="staged-thumb-zoom">放大</span>
        </div>
        <div class="staged-meta">
          <span class="staged-name">${safeName}</span>
          <span class="staged-hint">${canSort ? '拖拽调序 · 点击放大' : '点击放大预览'}</span>
        </div>
        <button type="button" class="staged-rm" data-rm-staged="${safeScope}" data-rm-idx="${idx}" title="移除">✕</button>
      </div>`;
      }
      return `
      <div class="staged-chip" draggable="true" data-staged-scope="${safeScope}" data-staged-idx="${idx}" title="${safeName}${canSort ? '（拖拽可调整顺序）' : ''}">
        ${ICONS.clip}
        <span class="staged-name">${safeName}</span>
        <button type="button" class="staged-rm" data-rm-staged="${safeScope}" data-rm-idx="${idx}" title="移除">✕</button>
      </div>`;
    }).join('')}</div>`;
  }

  function renderAttachmentsList(t) {
    const atts = t.attachments || [];
    if (!atts.length) return `<div style="font-size:11.5px;color:var(--text-3)">暂未附加文件（支持 Ctrl+V 贴截图或拖入文件）</div>`;
    return atts.map(a => {
      const isImg = isImageAttachment(a);
      const label = isImg
        ? `<button class="att-thumb-btn" data-preview-att="${esc(a.id)}" data-preview-task="${esc(t.id)}" data-preview-path="${esc(a.storedPath || '')}" title="${esc(a.name)}（点击预览截图）">${ICONS.image}<span class="att-thumb-name">${esc(a.name)}</span></button>`
        : `<button class="att-thumb-btn" data-open-local-file="${esc(a.storedPath || '')}" title="${esc(a.name)}（使用本地默认工具打开）">${ICONS.clip}<span class="att-thumb-name">${esc(a.name)}</span></button>`;
      return `<div class="file-row" title="${esc(a.storedPath)}">${label}<span style="display:inline-flex;gap:6px;align-items:center"><button class="sb-mini-act" data-open-local-file="${esc(a.storedPath || '')}" style="padding:0 5px">打开</button><span>${a.delivered ? '已交付' : '待交付'}</span><button type="button" class="staged-rm" data-rm-att="${esc(a.id)}" data-rm-att-task="${esc(t.id)}" title="删除附件">✕</button></span></div>`;
    }).join('');
  }

  const REQ_PROV_SKIP = new Set(['来源群聊', '提出人', '提出时间', '来源项目', '来源清单', '处理人', '创建人', '创建时间', '会话锚点', '锚点']);

  function renderTaskRequirementHTML(t, opts = {}) {
    if (!t) return '';
    const compact = Boolean(opts.compact);
    const bodyFields = (t.fields || []).filter(f => f && !REQ_PROV_SKIP.has(f.k) && String(f.v || '').trim());
    const displayFields = bodyFields.length
      ? bodyFields
      : (String(t.description || '').trim() ? [{ k: '需求描述', v: t.description }] : []);
    const subs = Array.isArray(t.subtasks) ? t.subtasks : [];
    const hasNotes = Boolean(String(t.extraNotes || '').trim());
    const hasProgress = Boolean(String(t.latestProgress || '').trim());

    if (compact) {
      const blocks = [];
      for (const f of displayFields) {
        const showLbl = displayFields.length > 1 || (f.k !== '描述' && f.k !== '说明' && f.k !== '需求描述');
        blocks.push(`<div class="insp-req-field">${showLbl ? `<span class="insp-req-lbl">${esc(f.k)}</span>` : ''}<div class="insp-req-val md-prose">${renderMarkdown(f.v, t.id)}</div></div>`);
      }
      if (hasProgress) {
        blocks.push(`<div class="insp-req-field"><span class="insp-req-lbl">最新进展</span><div class="insp-req-val md-prose">${renderMarkdown(t.latestProgress, t.id)}</div></div>`);
      }
      if (hasNotes) {
        blocks.push(`<div class="insp-req-field"><span class="insp-req-lbl">派发补充说明</span><div class="insp-req-val md-prose">${renderMarkdown(t.extraNotes, t.id)}</div></div>`);
      }
      if (!blocks.length) {
        return `<div style="font-size:11.5px;color:var(--text-3)">暂无额外需求描述（可在详情中双击补充）</div>`;
      }
      return `<div class="insp-req-body">${blocks.join('')}</div>`;
    }

    const fullFields = displayFields.length ? displayFields : [{ k: '描述', v: '无额外描述' }];
    return `
      <div class="sheet-sec">
        <h4>需求内容与派发说明</h4>
        <dl class="kv-table">
          ${fullFields.map(f => {
            const isDesc = f.k === '描述' || f.k === '说明' || f.k === '需求描述';
            return `<div class="kv-tr"><dt>${esc(f.k)}</dt><dd${isDesc ? ` class="kv-inline-dd" data-inline-edit="description" data-inline-task="${esc(t.id)}" title="双击直接编辑描述"` : ''}>${renderMarkdown(f.v, t.id)}</dd></div>`;
          }).join('')}
          ${hasProgress ? `<div class="kv-tr"><dt>最新进展</dt><dd>${renderMarkdown(t.latestProgress, t.id)}</dd></div>` : ''}
          <div class="kv-tr"><dt>派发补充/备注</dt><dd class="kv-inline-dd ${hasNotes ? '' : 'is-empty-hint'}" data-inline-edit="extraNotes" data-inline-task="${esc(t.id)}" title="双击直接编辑本地备注">${hasNotes ? renderMarkdown(t.extraNotes, t.id) : '双击添加本地备注…'}</dd></div>
          ${subs.length ? `<div class="kv-tr"><dt>打包子任务 (${subs.length})</dt><dd><ol class="insp-req-sublist">${subs.map(s => `<li>${esc(s.title || s.taskId || '')}${s.done ? '（已完成）' : ''}</li>`).join('')}</ol></dd></div>` : ''}
        </dl>
      </div>`;
  }

  function openTaskReqModal(taskId) {
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    if (!t) return;
    let layer = document.getElementById('taskReqModal');
    if (!layer) {
      layer = document.createElement('div');
      layer.id = 'taskReqModal';
      layer.className = 'modal-layer';
      layer.innerHTML = `
        <div class="modal-box" role="dialog" aria-modal="true" aria-labelledby="taskReqModalTitle">
          <div class="modal-hd">
            <div style="display:flex;align-items:center;gap:8px;min-width:0;flex:1">
              <span class="sb-tag" id="taskReqModalBadge"></span>
              <h3 id="taskReqModalTitle" style="margin:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap"></h3>
            </div>
            <button type="button" class="icon-btn" id="btnCloseTaskReqModal" aria-label="关闭">✕</button>
          </div>
          <div class="req-modal-body" id="taskReqModalBody"></div>
        </div>`;
      layer.addEventListener('click', ev => {
        if (ev.target.closest('#btnCloseTaskReqModal')) {
          closeModalLayer(layer);
        }
      });
      document.body.appendChild(layer);
    }
    layer.dataset.reqTaskId = t.id;
    const renderReqBody = taskObj => {
      const badgeEl = layer.querySelector('#taskReqModalBadge');
      const titleEl = layer.querySelector('#taskReqModalTitle');
      const bodyEl = layer.querySelector('#taskReqModalBody');
      const stText = (taskObj.st === 'archived' && taskObj.parentBatchId) ? '已并入当前会话' : (ST_LBL[taskObj.st] || taskObj.st);
      if (badgeEl) badgeEl.textContent = `${taskObj.srcLbl || '任务'} · ${stText}`;
      if (titleEl) titleEl.textContent = taskObj.title || '待办需求详情';
      if (bodyEl) {
        const cmts = taskCommentsList(taskObj);
        const roCommentsHtml = cmts.length ? `
          <div class="sheet-sec">
            <h4>评论记录（${cmts.length}）</h4>
            <div class="cmt-list">${cmts.map(c => `
              <div class="cmt-item">
                <div class="cmt-hd"><strong>${esc(c.author || '成员')}</strong><span>${esc(c.createdAt || '')}</span></div>
                <div class="cmt-body md-prose">${renderMarkdown(c.content || '', taskObj.id)}</div>
              </div>`).join('')}</div>
          </div>` : '';
        bodyEl.innerHTML = `
          ${renderProvenanceStrip(taskObj)}
          ${renderTaskRequirementHTML(taskObj, { compact: false })}
          ${renderSourceMediaSection(taskObj)}
          ${roCommentsHtml}`;
        // Read-only detail viewer: strip interactive pop/inline-edit attributes, carets, and edit tooltips
        bodyEl.querySelectorAll('[data-inline-pop]').forEach(el => {
          el.removeAttribute('data-inline-pop');
          el.classList.remove('is-editable');
          el.removeAttribute('title');
          el.style.cursor = 'default';
          el.querySelectorAll('.pill-caret').forEach(c => c.remove());
        });
        bodyEl.querySelectorAll('[data-inline-edit]').forEach(el => {
          el.removeAttribute('data-inline-edit');
          el.classList.remove('kv-inline-dd');
          el.removeAttribute('title');
          if (el.classList.contains('is-empty-hint')) el.textContent = '暂无本地备注';
        });
        hydrateInlineImages(bodyEl);
      }
    };
    renderReqBody(t);
    openModalLayer(layer);
    if (t.source === 'yunxiao' && !ui.taskMetaCache[t.id] && typeof ensureTaskMeta === 'function') {
      Promise.resolve(ensureTaskMeta(t.id, false)).then(() => {
        if (layer.classList.contains('open') && layer.dataset.reqTaskId === t.id) {
          const fresh = (ui.snap?.tasks || []).find(x => x.id === t.id) || t;
          renderReqBody(fresh);
        }
      }).catch(() => {});
    }
  }

  function renderFocus() {
    const tasks = ui.snap.tasks || [];
    const t = tasks.find(x => x.id === ui.selectedId);
    if (!t) {
      notifyBackendFocusTask('', false);
      window.StarHelmPTY?.unmountAll();
      $('#mainStage').innerHTML = `<div style="margin:auto;text-align:center;color:var(--text-3);display:flex;flex-direction:column;gap:10px;align-items:center">
        <div>当前没有选中的任务</div>
        <div style="display:flex;gap:8px"><button class="btn" id="btnEmptySync">同步来源</button><button class="btn primary" id="btnEmptyNew">新建本地临时任务</button></div>
      </div>`;
      return;
    }

    const prevMountedTerm = $('#termScreenBody');
    if (prevMountedTerm && ui._lastTermTaskId === t.id) {
      ui._lastTermScrollTop = prevMountedTerm.scrollTop;
      setScrollStickyBottom(prevMountedTerm, isScrollStickyBottom(prevMountedTerm));
    }
    const prevMountedStream = $('#streamScroll');
    if (prevMountedStream && ui._lastStreamTaskId === t.id) {
      ui._lastStreamScrollTop = prevMountedStream.scrollTop;
      setScrollStickyBottom(prevMountedStream, isScrollStickyBottom(prevMountedStream));
    }

    ensureTaskMeta(t.id, false);
    const isDt = t.source === 'dingtalk_dida';
    const canClose = t.st !== 'done' && t.st !== 'archived' && t.st !== 'cancelled';

    if (t.st === 'inbox') {
      const stations = ui.snap.stations || [];
      const readyStations = stations.filter(s => s.ready);
      const quickBaysHtml = readyStations.length
        ? `<div class="quick-bays cols-${Math.min(4, readyStations.length)}">${readyStations.map((s, idx) => `
        <button class="qbay-card" data-quick-bay="${esc(s.id)}" title="${esc(`选择 ${s.name} 进入补充信息并派发`)}">
          <div class="qbay-top"><span>${idx + 1 < 10 ? '0' + (idx + 1) : (idx + 1)} · ${esc(s.ver || '就绪')}</span><i class="s-dot ok"></i></div>
          <div class="qbay-name">${esc(s.name)}</div>
          <div class="qbay-desc">${esc(s.capabilityNote || s.role || '本地引擎就绪')}</div>
          <div class="qbay-cta">补充信息并派发 →</div>
        </button>`).join('')}</div>`
        : `<div class="quick-bays-empty"><span>当前未检测到已安装的智能体工位</span><button class="btn primary" type="button" data-open-stab="stations">前往设置安装</button></div>`;
      const provSkip = new Set(['来源群聊', '提出人', '提出时间', '来源项目', '来源清单', '处理人', '创建人', '创建时间', '会话锚点', '锚点']);
      const bodyFields = (t.fields || []).filter(f => !provSkip.has(f.k));
      const displayFields = bodyFields.length ? bodyFields : [{ k: '描述', v: t.description || '无额外描述' }];
      window.StarHelmPTY?.unmountAll();
      $('#mainStage').innerHTML = `
        <div class="session-bar">
          <div class="sb-title-wrap">
            <span class="sb-tag">${esc(t.srcLbl)}</span>
            <span class="sb-title is-editable" data-inline-edit="title" data-inline-task="${esc(t.id)}" title="${esc(t.title)}（双击直接修改标题）">${esc(t.title)}</span>
          </div>
          <div class="sb-actions">
            <button class="btn" data-dt-reply="${esc(t.id)}" title="通过钉钉回复并支持 AI 多风格润色">${ICONS.reply}${isDt ? '回复钉钉' : '钉钉回复'}</button>
            <button class="btn" data-open-close-task="${esc(t.id)}">${ICONS.check}${t.source === 'yunxiao' ? '流转 / 完结' : '完成 / 关闭'}</button>
            <button class="btn primary" id="btnOpenPreflightSingle">补充信息并派发 ${ICONS.arrow}</button>
          </div>
        </div>
        <div class="focus-grid">
          <div class="stream-col">
            <div class="stream-scroll">
              <div class="inbox-sheet">
                ${renderProvenanceStrip(t)}
                <div class="sheet-sec">
                  <h4>已解析来源上下文</h4>
                  <dl class="kv-table">
                    ${displayFields.map(f => {
                      const isDesc = f.k === '描述' || f.k === '说明';
                      return `<div class="kv-tr"><dt>${esc(f.k)}</dt><dd${isDesc ? ` class="kv-inline-dd" data-inline-edit="description" data-inline-task="${esc(t.id)}" title="双击直接编辑描述"` : ''}>${renderMarkdown(f.v, t.id)}</dd></div>`;
                    }).join('')}
                    ${t.latestProgress ? `<div class="kv-tr"><dt>最新进展</dt><dd>${renderMarkdown(t.latestProgress, t.id)}</dd></div>` : ''}
                    <div class="kv-tr"><dt>本地备注</dt><dd class="kv-inline-dd ${t.extraNotes ? '' : 'is-empty-hint'}" data-inline-edit="extraNotes" data-inline-task="${esc(t.id)}" title="双击直接编辑本地备注">${t.extraNotes ? renderMarkdown(t.extraNotes, t.id) : '双击添加本地备注…'}</dd></div>
                  </dl>
                </div>
                ${renderSourceMediaSection(t)}
                ${renderCommentsSection(t)}
              </div>
            </div>
            <div class="inbox-dispatch-dock">
              <div class="sheet-sec-hd">
                <h4>快速派发至智能体工位</h4>
                <span class="sheet-sec-sub">点击任一在线工位，或按住左侧待办拖入工位坞（快捷键 Enter / ↑↓）</span>
              </div>
              ${quickBaysHtml}
            </div>
          </div>
          <aside class="inspector">
            <div class="insp-sec">
              <div class="insp-hd">来源溯源与属性</div>
              <div class="insp-kv"><span>来源</span><strong>${esc(t.srcLbl)}</strong></div>
              ${t.sourceRequester ? `<div class="insp-kv"><span>提出人</span><strong>${esc(t.sourceRequester)}</strong></div>` : ''}
              ${t.sourceChannel ? `<div class="insp-kv"><span>${isDt ? '来源群聊' : '项目/清单'}</span><strong>${esc(t.sourceChannel)}</strong></div>` : ''}
              ${t.sourceAssignee ? `<div class="insp-kv"><span>处理人</span><strong>${esc(t.sourceAssignee)}</strong></div>` : ''}
              ${t.sourceCreatedAt ? `<div class="insp-kv"><span>提出时间</span><strong>${esc(t.sourceCreatedAt)}</strong></div>` : ''}
              <div class="insp-kv"><span>截止</span><strong>${esc(t.due || '无截止时间')}</strong></div>
              <div class="insp-kv"><span>状态</span><strong>${esc(formatSourceStatus(t.sourceStatus, t))}</strong></div>
              ${t.sourceUrl ? `<button class="btn" data-open-url="${esc(t.sourceUrl)}" style="height:26px;font-size:11.5px;margin-top:4px;justify-content:center">${ICONS.ext}查看原任务</button>` : ''}
            </div>
            <div class="insp-sec">
              <div class="insp-hd"><span>暂存附件（${(t.attachments||[]).length}）</span><div style="display:flex;gap:4px"><button class="sb-mini-act" data-pick-att="${esc(t.id)}">+ 文件</button><button class="sb-mini-act" data-att-txt="${esc(t.id)}">+ 文本</button></div></div>
              ${renderAttachmentsList(t)}
            </div>
          </aside>
        </div>`;
      hydrateInlineImages($('#mainStage') || document);
      notifyBackendFocusTask('', false);
      return;
    }

    const tagCls = t.st === 'needs_me' || t.st === 'paused' || t.stalled ? 'warn' : t.st === 'review' || t.st === 'done' ? 'ok' : t.st === 'failed' ? 'err' : '';
    const isTerminalBanner = t.st === 'done' || t.st === 'failed' || t.st === 'cancelled';
    const isClosedAtSource = t.sourceStatus === 'closed_at_source';
    const sourceBanner = t.sourceChanged ? `
      <div class="banner-strip">
        <span class="banner-msg"><i class="s-dot warn" style="margin-right:6px"></i>${esc(t.sourceUpdateMsg || '来源侧有新进展')}</span>
        <div class="banner-acts">
          ${isTerminalBanner
            ? `<button type="button" class="btn" data-reset-inbox="${esc(t.id)}" style="height:23px;font-size:11px">退回待派发</button>`
            : !isClosedAtSource
              ? `<button type="button" class="btn" data-sync-upd="${esc(t.id)}" style="height:23px;font-size:11px">一键同步增量给智能体</button>`
              : ''}
          <button type="button" class="btn" data-dismiss-upd="${esc(t.id)}" style="height:23px;font-size:11px;padding:0 8px" title="忽略并关闭此来源更新提示">忽略</button>
        </div>
      </div>` : '';

    const isDesktopBay = t.bay === 'orca' || t.bay === 't3code';
    const isOrcaChatSession = t.bay === 'orca' && String(t.sessionId || '').startsWith('orca_session_id:');
    const isTerminalTask = t.st === 'done' || t.st === 'cancelled' || t.st === 'archived';
    notifyBackendFocusTask(isTerminalTask ? '' : t.id, false);

    let callout = '';
    if (t.st === 'needs_me' || t.st === 'paused') {
      const cp = t.activeCheckpoint;
      const cpDraft = ui.drafts['cp:' + t.id] || '';
      const opts = Array.isArray(cp?.options) ? cp.options.map(o => String(o || '').trim()).filter(Boolean) : [];
      callout = `
        <div class="action-card warn">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
            <h4><i class="s-dot warn"></i>${t.st === 'paused' ? '超时已暂停（补答后自动重新排队恢复）' : esc(cp?.title || '智能体需要你拍板')}</h4>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              <button class="btn primary" data-open-cp-modal="${esc(t.id)}" style="height:26px;font-size:11.5px">打开居中决策弹窗（支持贴图/拖文件/多选）</button>
            </div>
          </div>
          <div class="cp-prompt-md md-prose">${renderMarkdown(cp?.prompt || '请补充回复以继续推进当前任务。', t.id)}</div>
          ${cp?.command ? `<div class="step-diff" style="border-radius:6px;border:1px solid var(--line)">${esc(cp.command)}</div>` : ''}
          ${opts.length ? `<div style="display:flex;gap:6px;flex-wrap:wrap">
            ${opts.map(opt => {
              const isRisk = cp?.highRisk && opt.includes('放行');
              const armed = isRisk && ui.pushArmedId === `${t.id}:${cp?.id || ''}:${opt}`;
              return `<button class="btn ${isRisk ? 'primary' : ''}" data-cp-opt="${esc(t.id)}" data-opt="${esc(opt)}" data-risk="${isRisk ? '1' : '0'}">${armed ? '再次点击确认放行' : esc(opt)}</button>`;
            }).join('')}
          </div>` : ''}
          <div style="display:flex;gap:6px">
            <input id="cpAnswerInput" type="text" class="native-input" value="${esc(cpDraft)}" placeholder="${opts.length ? '或直接输入文字回复智能体...' : '输入回复内容给智能体...'}" />
            <button class="btn primary" data-cp-send="${esc(t.id)}">提交回复</button>
          </div>
        </div>`;
    } else if (t.st === 'review') {
      const wbDraft = ui.drafts['wb:' + t.id] ?? cleanLegacyWritebackText(t.wb || '');
      const rwDraft = ui.drafts['rw:' + t.id] || '';
      const isPureNativeDt = t.source === 'dingtalk_dida' && !t.sourceProjectId;
      const batchHasRemoteSub = Array.isArray(t.subtasks) && t.subtasks.length > 0 && t.subtasks.some(sub => {
        const sid = String(sub?.id || sub?.taskId || '').trim();
        const real = (ui.snap?.tasks || []).find(x => x.id === sid);
        const lbl = String(sub?.srcLbl || real?.srcLbl || '');
        const src = real?.source || sub?.source || (lbl.includes('云效') ? 'yunxiao' : lbl.includes('钉钉') ? 'dingtalk_dida' : lbl.includes('滴答') ? 'dida365' : 'local');
        return src === 'yunxiao' || src === 'dida365' || (src === 'dingtalk_dida' && Boolean(real?.sourceProjectId));
      });
      const canWB = (t.source !== 'local' && !isPureNativeDt) || batchHasRemoteSub;
      const readyStations = (ui.snap.stations || []).filter(s => s.ready);
      const curView = getTaskStreamView(t);
      const hasReplyAlready = curView === 'term' || (t.steps || []).some(s => s.kind === 'OUT' && !isLegacySystemNotice(s.title));
      const drawerOpen = (t.id in ui.reviewDrawerPref) ? Boolean(ui.reviewDrawerPref[t.id]) : !hasReplyAlready;
      const rwStationVal = ui.drafts['rwst:' + t.id] ?? '';
      const cleanSnip = stripMdPlain(t.summary || '智能体已报告完成，请验收确认。');
      callout = `
        <div class="review-dock${drawerOpen ? ' is-open' : ''}" data-review-dock="${esc(t.id)}">
          <div class="review-dock-bar">
            <div class="review-dock-l">
              <i class="s-dot ok" style="flex-shrink:0"></i>
              <strong>执行完毕 · 待验收</strong>
              <span class="review-dock-snip" data-md-tip-task="${esc(t.id)}">${esc(cleanSnip)}</span>
            </div>
            <div class="review-dock-acts">
              ${canWB ? `<button class="btn primary" data-accept="${esc(t.id)}" data-wb="1">验收并回写来源</button>` : ''}
              <button class="btn ${!canWB ? 'primary' : ''}" data-accept="${esc(t.id)}" data-wb="0">仅本地完成</button>
              <button class="btn" data-toggle-review-drawer="${esc(t.id)}">${drawerOpen ? '收起详情' : '编辑回写 / 重做'}</button>
            </div>
          </div>
          <div class="review-dock-drawer">
            ${!hasReplyAlready ? `
              <div class="review-md-wrap">
                <div class="review-md-hd">
                  <span>执行结论</span>
                  ${t.summary ? `<button type="button" class="t3-copy-btn" style="opacity:1" data-copy-summary="${esc(t.id)}">复制全文</button>` : ''}
                </div>
                <div class="review-md-body">${renderMarkdown(t.summary || '智能体已报告完成，请核对改动和验证输出。', t.id)}</div>
              </div>` : ''}
            ${t.verifyResult ? `<div style="font-size:11.5px;color:var(--text-2)">验证结果：${esc(t.verifyResult)}</div>` : ''}
            ${canWB ? `
              ${t.source === 'yunxiao' && !(Array.isArray(t.subtasks) && t.subtasks.length > 0) ? (() => {
                const cachedSt = ui.taskMetaCache[t.id]?.statuses || [];
                const stList = cachedSt.length ? cachedSt : [
                  { id: '29', name: '已修复', final: true },
                  { id: '100011', name: '开发完成', final: true },
                  { id: '100014', name: '已完成', final: true },
                  { id: '31', name: '暂不修复', final: true },
                ];
                const draftSt = ui.drafts['rvst:' + t.id];
                const savedSt = (draftSt && stList.some(s => s.id === draftSt)) ? draftSt : pickSmartYunxiaoStatusId(t, stList);
                return `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
                  <label for="rvTargetStatus" style="font-size:11px;color:var(--text-3)">云效回写流转目标状态（缺陷默认「已修复」，不会强制关闭）</label>
                  <select id="rvTargetStatus" data-rv-task="${esc(t.id)}" class="native-sel" style="width:176px;height:26px;font-size:11.5px">
                    ${stList.map(s => `<option value="${esc(s.id)}" data-st-name="${esc(s.name)}" ${s.id === savedSt ? 'selected' : ''}>${esc(s.name)}${s.name === '已修复' ? '（缺陷推荐）' : ''}</option>`).join('')}
                  </select>
                </div>`;
              })() : ''}
              <div style="display:flex;flex-direction:column;gap:4px">
                <label style="font-size:11px;color:var(--text-3)">回写内容预览（提交前可编辑，兼容滴答【完成】规范）</label>
                <textarea id="wbEditInput" class="native-ta" style="min-height:48px">${esc(wbDraft)}</textarea>
              </div>` : ''}
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              <input id="rwFeedbackInput" type="text" class="native-input" style="flex:1;min-width:180px" value="${esc(rwDraft)}" placeholder="如需退回重做，填写修改意见..." />
              <select id="rwStationSel" class="native-sel" style="width:130px;height:28px;font-size:11.5px">
                <option value="" ${rwStationVal === '' ? 'selected' : ''}>沿用当前工位</option>
                ${readyStations.map(s => `<option value="${esc(s.id)}" ${rwStationVal === s.id ? 'selected' : ''}>换 ${esc(s.name)}</option>`).join('')}
              </select>
              <button class="btn" data-rework="${esc(t.id)}">退回重做</button>
            </div>
          </div>
        </div>`;
    } else if (t.st === 'done' && (t.writebackStatus === 'failed' || t.writebackStatus === 'pending')) {
      const wbDraft = ui.drafts['wb:' + t.id] ?? (t.wb || '');
      callout = `
        <div class="action-card err">
          <h4><i class="s-dot err"></i>${t.writebackStatus === 'pending' ? '回写未完成 · 可立即重试（已做幂等保护）' : '部分远端同步未完成 · 查看原因后可重试（已做幂等保护）'}</h4>
          <p>${esc(humanizeErrorText(t.writebackError) || '来源回写未完成或失败，请点击重试')}</p>
          <textarea id="wbEditInput" class="native-ta" style="min-height:48px">${esc(wbDraft)}</textarea>
          <div><button class="btn primary" data-retry-wb="${esc(t.id)}">重试回写</button></div>
        </div>`;
    } else if (t.st === 'failed' || t.st === 'cancelled') {
      callout = `
        <div class="action-card ${t.st === 'failed' ? 'err' : ''}">
          <h4>${t.st === 'failed' ? '任务异常中断' : '任务已人工中止'}</h4>
          <p>${esc(t.lastError || '工作目录与中间产物已保留，可重新派发、换工位重跑或归档。')}</p>
          <div style="display:flex;gap:7px;flex-wrap:wrap">
            <button class="btn primary" data-redispatch="${esc(t.id)}">重新派发 / 换工位</button>
            <button class="btn" data-archive="${esc(t.id)}">归档</button>
          </div>
        </div>`;
    }

    const steerDraft = ui.drafts['steer:' + t.id] || '';
    const stagedList = ui.composerStaged[t.id] || [];
    const files = t.files || [];
    const atts = t.attachments || [];
    const curStreamView = getTaskStreamView(t);
    const isTermFocus = curStreamView === 'term';
    const isChatFocus = curStreamView === 'steps';
    const cmtCount = taskCommentsList(t).length;
    const mediaCount = (t.sourceMedia || []).length;
    const extrasTitle = `需求内容 · 来源属性 · 评论 (${cmtCount})${mediaCount ? ` · 附件图 (${mediaCount})` : ''}`;

    // Detach any mounted xterm.js DOM host before innerHTML replacement so LRU instances stay warm (0ms switch-back!)
    window.StarHelmPTY?.unmountAll();
    $('#mainStage').innerHTML = `
      <div class="session-bar">
        <div class="sb-title-wrap">
          <i class="s-dot ${t.st === 'needs_me' || t.stalled ? 'warn pulse' : t.st === 'review' ? 'ok' : t.st === 'running' ? 'run pulse' : 'muted'}"></i>
          <span class="sb-title is-editable" data-inline-edit="title" data-inline-task="${esc(t.id)}" title="${esc(t.title)}（双击直接修改标题）">${esc(t.title)}</span>
          <span class="sb-tag ${tagCls}">${esc(t.bayName || t.srcLbl)} · ${esc(t.stalled ? '疑似停滞 >10m' : (t.phase || ST_LBL[t.st] || t.st))}</span>
        </div>
        <div class="sb-actions">
          <button class="btn" data-open-req="${esc(t.id)}" title="查看该待办的完整需求内容、派发备注、附件图与评论">需求内容</button>
          <button class="btn" data-dt-reply="${esc(t.id)}" title="通过钉钉回复消息（AI 润色）">${ICONS.reply}回复钉钉</button>
          ${canClose ? `<button class="btn" data-open-close-task="${esc(t.id)}">${ICONS.check}${t.source === 'yunxiao' ? '流转 / 完结' : '完成 / 关闭'}</button>` : ''}
          ${t.st === 'archived' ? `<button class="btn primary" data-unarchive="${esc(t.id)}" title="将已归档任务恢复至待派发">恢复到待办</button>` : ''}
          ${t.st === 'queued' ? `<button class="btn" data-withdraw="${esc(t.id)}">撤回</button>` : ''}
          ${t.st === 'running' || t.st === 'needs_me' || t.st === 'paused' ? `<button class="btn danger" data-abort="${esc(t.id)}">中止</button>` : ''}
          ${t.st === 'done' && (t.writebackStatus === 'none' || t.writebackStatus === 'succeeded') ? `<button class="btn" data-archive="${esc(t.id)}">归档</button>` : ''}
          <span class="sb-act-sep" aria-hidden="true"></span>
          <div class="seg-native">
            ${hasNativeTermScreen(t) ? `<button class="${curStreamView === 'term' ? 'active' : ''}" data-rv="term">实时终端</button>` : ''}
            <button class="${curStreamView === 'steps' ? 'active' : ''}" data-rv="0">对话流</button>
            <button class="${curStreamView === 'raw' ? 'active' : ''}" data-rv="1">原文</button>
          </div>
          <button class="btn" data-toggle-inspector="1" title="${ui.inspectorCollapsed ? '展开右侧属性栏' : '收起右侧属性栏以获得更宽视野'}">${ui.inspectorCollapsed ? '显示属性' : '宽屏'}</button>
        </div>
      </div>
      ${sourceBanner}
      <div class="focus-grid${ui.inspectorCollapsed ? ' is-insp-hidden' : ''}" id="focusGrid">
        <div class="stream-col${isTermFocus ? ' is-term-view' : ''}${isChatFocus ? ' is-chat-view' : ''}">
          <div class="vp-scroll-wrap">
            <div class="stream-scroll" id="streamScroll">
              ${!isTermFocus ? `<div class="focus-prov-wrap" style="margin-bottom:10px">${renderProvenanceStrip(t)}</div>` : ''}
              <div class="stream-inner t3-thread" id="traceSpine">${renderStepsHTML(t)}</div>
              <div class="focus-below-stack">
                <div>${callout}</div>
                ${(() => {
                  const extrasOpen = Boolean(ui.extrasOpenByTask?.[t.id]);
                  const summaryLbl = isTermFocus
                    ? extrasTitle
                    : `需求内容 · 来源附件 (${mediaCount}) · 评论与备注历史 (${cmtCount})`;
                  return `
                  <details class="term-extras-det" data-extras-det="${esc(t.id)}" data-extras-term="${isTermFocus ? '1' : '0'}"${extrasOpen ? ' open' : ''}${isTermFocus ? '' : ' style="margin-top:12px"'}>
                    <summary class="term-extras-sum"><span>${esc(summaryLbl)}</span><span class="term-extras-cue">${extrasOpen ? '点击收起 ▴' : '点击展开 ▾'}</span></summary>
                    <div class="term-extras-body"${extrasOpen ? '' : ' data-lazy-extras="1"'}>
                      ${extrasOpen ? `${renderTaskRequirementHTML(t, { compact: false })}${isTermFocus ? renderProvenanceStrip(t) : ''}${renderSourceMediaSection(t)}${renderCommentsSection(t)}` : ''}
                    </div>
                  </details>`;
                })()}
              </div>
            </div>
            ${!isTermFocus ? `<button type="button" class="scroll-bottom-btn" data-scroll-bottom="stream" aria-label="回到底部">↓ 回到底部</button>` : ''}
          </div>
          ${(() => {
            const isNativePtyTask = isStationNativePTY(t.bay);
            const canInteractTerm = (t.bay === 'orca' && !!t.sessionId && !isOrcaChatSession || isNativePtyTask) &&
              t.st !== 'done' && t.st !== 'cancelled' && t.st !== 'archived';
            if (isTermFocus && canInteractTerm) return '';
            const canFollowUpReview = t.st === 'review' && !isTermFocus && t.detachable && !!t.sessionId && !isOrcaChatSession;
            if (!(t.st === 'running' || t.st === 'needs_me' || t.st === 'queued' || t.st === 'paused' || canFollowUpReview)) return '';
            const stInfo = (ui.snap.stations || []).find(x => x.id === t.bay) || {};
            const liveModels = stInfo.availableModels || [];
            const curMode = t.mode || 'autonomous_local';
            const canHot = t.st === 'running' && t.detachable && !!t.sessionId && (t.bay === 'claude' || t.bay === 'agy');
            const isDesktopActive = isDesktopBay && (t.st === 'running' || t.st === 'needs_me');
            const liveCfgDraft = ui.drafts['livecfg:' + t.id] || null;
            const curLiveModel = liveCfgDraft ? (liveCfgDraft.model ?? '') : (t.model || '');
            const curLiveEffort = liveCfgDraft ? (liveCfgDraft.effort ?? '') : (t.effort || '');
            const curLiveMode = (liveCfgDraft && liveCfgDraft.mode) ? liveCfgDraft.mode : curMode;
            const curLiveSandbox = liveCfgDraft ? (liveCfgDraft.sandbox ?? '') : (t.sandbox || '');
            const paramsBarHtml = canFollowUpReview ? '' : isDesktopActive
              ? `<div class="live-params-bar" id="liveParamsBar">
                  <span class="live-param-lbl">运行参数</span>
                  <span class="sb-tag" style="font-family:var(--font-mono)">模型：${esc(t.model || '桌面端默认')}</span>
                  ${t.effort ? `<span class="sb-tag">推理：${esc(EFFORT_LBL[t.effort] || t.effort)}</span>` : ''}
                  <span style="font-size:11px;color:var(--text-3)">桌面端会话运行中 · 双方操作自动实时同步</span>
                </div>`
              : `<div class="live-params-bar" id="liveParamsBar">
                  <span class="live-param-lbl">运行参数</span>
                  <input class="native-input live-param-ctl" id="liveModel" list="liveModelList" value="${esc(curLiveModel)}" placeholder="${t.bay === 't3code' ? '留空跟随 T3 默认' : '默认模型'}" style="flex:1 1 92px;min-width:82px;max-width:146px;font-family:var(--font-mono)" title="修改模型（可直接输入或下拉选择）" />
                  <datalist id="liveModelList">${liveModels.map(m => `<option value="${esc(m)}"></option>`).join('')}</datalist>
                  <select class="native-sel live-param-ctl" id="liveEffort" style="width:82px" title="推理强度">
                    ${[['','推理:默认'],['low','推理:低'],['medium','推理:中'],['high','推理:高'],['xhigh','推理:极高'],['max','推理:最大']].map(([v,l]) => `<option value="${v}" ${curLiveEffort===v?'selected':''}>${l}</option>`).join('')}
                  </select>
                  ${isDesktopBay ? `<span class="sb-tag" title="Orca / T3 Code 桌面端由原生应用管理审批与沙箱">桌面端原生审批</span>` : `
                  <select class="native-sel live-param-ctl" id="liveMode" style="width:124px" title="审批模式">
                    ${[['autonomous_local','自主执行(免审批)'],['editable','半自动(高危卡点)'],['readonly','只读规划']].map(([v,l]) => `<option value="${v}" ${curLiveMode===v?'selected':''}>${l}</option>`).join('')}
                  </select>
                  <select class="native-sel live-param-ctl" id="liveSandbox" style="width:84px" title="终端沙箱">
                    ${[['','沙箱:默认'],['off','沙箱:关'],['on','沙箱:开']].map(([v,l]) => `<option value="${v}" ${curLiveSandbox===v?'selected':''}>${l}</option>`).join('')}
                  </select>`}
                  <button class="btn live-param-ctl" id="btnApplyRunCfg" data-apply-now="0" title="保存参数，下一轮对话或续跑生效">下轮生效</button>
                  ${canHot ? `<button class="btn primary live-param-ctl" id="btnHotApplyRunCfg" data-apply-now="1" title="保留会话上下文并立即按新参数重启当前轮次">立即热切</button>` : ''}
                </div>`;
            const composerPh = canFollowUpReview
              ? `继续追问、补充修改或输入 / 查看命令（Enter 发送，自动续接 ${esc(t.bayName || '智能体')} 会话）...`
              : `补充指令、输入 / 查看命令、Ctrl+V 粘贴截图或拖入文件（Enter 发送给 ${esc(t.bayName || '智能体')}）...`;
            const composerHtml = t.st === 'paused' ? '' : isOrcaChatSession
              ? `<div class="banner-strip" style="margin-top:6px;border-radius:6px">
                  <span>该 Orca Chat 会话在桌面端继续对话后，星舵会自动实时同步最新进展。</span>
                </div>`
              : `${renderStagedChips(stagedList, 'composer')}
                <div class="composer-box">
                  <button class="icon-btn" data-pick-att="${esc(t.id)}" title="附加本地文件到只读隔离目录">${ICONS.clip}</button>
                  <button class="icon-btn" data-att-txt="${esc(t.id)}" title="粘贴文本片段或链接作为只读附件">${ICONS.edit}</button>
                  <textarea id="steerInput" rows="1" placeholder="${composerPh}" autocomplete="off">${esc(steerDraft)}</textarea>
                  <button class="btn primary" id="btnSteer" style="height:26px;padding:0 10px">发送${stagedList.length ? `（含 ${stagedList.length} 附件）` : ''}</button>
                </div>`;
            const hasComposerInput = t.st !== 'paused' && !isOrcaChatSession;
            return `<div class="composer-bar" id="liveComposerBar"${hasComposerInput ? ' data-drop-scope="composer"' : ''}>${paramsBarHtml}${composerHtml}</div>`;
          })()}
        </div>
        <aside class="inspector"${ui.inspectorCollapsed ? ` data-lazy-inspector="${esc(t.id)}"` : ''}>
          ${ui.inspectorCollapsed ? '' : renderFocusInspectorBodyHTML(t)}
        </aside>
      </div>`;

    const termBody = $('#termScreenBody');
    if (termBody) {
      ensureScrollStickyObserver(termBody);
      const switchedTask = ui._lastTermTaskId !== t.id;
      const shouldStick = switchedTask || getSavedScrollSticky(termBody, ui._wasTermNearBottom !== false);
      ui._lastTermTaskId = t.id;
      if (shouldStick) {
        pinScrollToBottom(termBody);
      } else {
        setScrollStickyBottom(termBody, false);
        if (typeof ui._lastTermScrollTop === 'number') {
          termBody.scrollTop = ui._lastTermScrollTop;
        }
      }
      syncScrollBottomBtn(termBody);
    }
    const sc = $('#streamScroll');
    if (sc) {
      ensureScrollStickyObserver(sc);
      const switchedTask = ui._lastStreamTaskId !== t.id;
      const shouldStick = switchedTask || getSavedScrollSticky(sc, ui._wasStreamNearBottom !== false);
      ui._lastStreamTaskId = t.id;
      if (shouldStick) {
        pinScrollToBottom(sc);
      } else {
        setScrollStickyBottom(sc, false);
        if (typeof ui._lastStreamScrollTop === 'number') {
          sc.scrollTop = ui._lastStreamScrollTop;
        }
      }
      syncScrollBottomBtn(sc);
    }
    // Mount or reuse warm xterm.js instance for StarHelm-managed native PTY sessions
    const xtermMount = $('#xtermMount');
    if (isTermFocus && xtermMount && isStationNativePTY(t.bay)) {
      const boundTaskId = t.id;
      window.StarHelmPTY?.mount(boundTaskId, xtermMount, {
        onToast: (msg) => toast(msg),
        onStatus: (live) => {
          if ($('#termShell')?.dataset?.termTask !== boundTaskId) return;
          const badge = $('#ptyLiveBadge');
          const kbd = $('#ptyKbdBadge');
          if (badge) {
            badge.className = `term-live-badge ${live ? '' : 'is-idle'}`;
            badge.textContent = live ? (t.st === 'running' ? '● 原生终端' : '● 终端待命') : '已休眠';
          }
          if (kbd) {
            kbd.textContent = live ? '⌨ 点击黑框直接输入' : '发消息自动 --resume 恢复';
          }
        },
      });
    }
    // Automatically backfill full retained Orca scrollback history once when viewing an established/idle viewport
    // (skip brand-new freshly dispatched sessions still booting in their first few seconds so live polling owns them cleanly).
    const isFreshBooting = t.st === 'running' && (t.sec || 0) < 6 && !String(t.liveScreen || '').trim();
    if (isTermFocus && !isFreshBooting && t.bay === 'orca' && t.sessionId && !String(t.sessionId).startsWith('orca_session_id:') && !ui.termHistAutoLoaded.has(t.id)) {
      ui.termHistAutoLoaded.add(t.id);
      callBackend('loadTerminalHistory', { taskId: t.id })
        .then(res => { if (res?.screen) window.__starhelmEvent('task:screen', { taskId: t.id, screen: res.screen, prepend: true }); })
        .catch(() => {});
    }
    // Reset any pending terminal coalescing timer from a previous task so prepend/cooldown never leaks across task switches!
    if (ui._termScreenTimer && ui._termScreenTaskId !== t.id) {
      clearTimeout(ui._termScreenTimer);
      ui._termScreenTimer = 0;
      ui._termScreenDirty = false;
      ui._pendingTermPrepend = false;
    }
    if ($('#termCmdInput')) autoGrowTextarea($('#termCmdInput'));
    if ($('#steerInput')) autoGrowTextarea($('#steerInput'));
    hydrateInlineImages($('#mainStage') || document);
  }

  function renderFocusInspectorBodyHTML(t) {
    if (!t) return '';
    const files = t.files || [];
    const atts = t.attachments || [];
    const isDt = t.source === 'dingtalk_dida';
    const isDesktopBay = t.bay === 'orca' || t.bay === 't3code';
    return `
      ${renderExecutionListSection(t)}
      <div class="insp-sec">
        <div class="insp-hd"><span>需求内容</span><button type="button" class="sb-mini-act" data-open-req="${esc(t.id)}" title="弹窗查看完整需求内容、附件图与评论">放大查看</button></div>
        ${renderTaskRequirementHTML(t, { compact: true })}
      </div>
      <div class="insp-sec">
        <div class="insp-hd">来源溯源</div>
        <div class="insp-kv"><span>来源</span><strong>${esc(t.srcLbl)}</strong></div>
        ${t.sourceRequester ? `<div class="insp-kv"><span>提出人</span><strong>${esc(t.sourceRequester)}</strong></div>` : ''}
        ${t.sourceChannel ? `<div class="insp-kv"><span>${isDt ? '来源群聊' : '项目/清单'}</span><strong>${esc(t.sourceChannel)}</strong></div>` : ''}
        ${t.sourceAssignee ? `<div class="insp-kv"><span>处理人</span><strong>${esc(t.sourceAssignee)}</strong></div>` : ''}
        ${t.sourceCreatedAt ? `<div class="insp-kv"><span>提出时间</span><strong>${esc(t.sourceCreatedAt)}</strong></div>` : ''}
      </div>
      <div class="insp-sec">
        <div class="insp-hd">执行属性</div>
        <div class="insp-kv"><span>智能体</span><strong>${esc(t.bayName || '-')}</strong></div>
        <div class="insp-kv"><span>运行模型</span><strong style="font-family:var(--font-mono);font-size:11px">${esc(t.model || '跟随默认')}</strong></div>
        <div class="insp-kv"><span>推理强度</span><strong>${esc(EFFORT_LBL[t.effort || ''] || t.effort || '默认')}</strong></div>
        <div class="insp-kv"><span>审批模式</span><strong>${esc(isDesktopBay ? '由桌面端原生管理' : (MODE_LBL[t.mode] || t.mode || '自主执行（跳过审批）'))}</strong></div>
        <div class="insp-kv"><span>终端沙箱</span><strong>${esc(isDesktopBay ? '由桌面端原生管理' : (SANDBOX_LBL[t.sandbox || ''] || t.sandbox || '跟随模式'))}</strong></div>
        <div class="insp-kv"><span>工作区</span><strong title="${esc(t.workspacePath || '')}">${esc(t.repo || '-')}</strong></div>
        <div class="insp-kv"><span>回写状态</span><strong>${esc(WB_LBL[t.writebackStatus] || t.writebackStatus || '未回写')}</strong></div>
        ${t.workspacePath ? `<button class="btn" data-open-dir="${esc(t.workspacePath)}" style="height:26px;font-size:11.5px;margin-top:4px;justify-content:center">${ICONS.folder}打开工作目录</button>` : ''}
        ${t.sourceUrl ? `<button class="btn" data-open-url="${esc(t.sourceUrl)}" style="height:26px;font-size:11.5px;margin-top:4px;justify-content:center">${ICONS.ext}打开原任务链接</button>` : ''}
      </div>
      <div class="insp-sec">
        <div class="insp-hd">改动文件（${files.length}）</div>
        ${files.length ? files.map(f => `<div class="file-row"><span>${esc(f.name)}</span><span><em style="font-style:normal;color:var(--ok)">${esc(f.add)}</em> <em style="font-style:normal;color:var(--danger)">${esc(f.del)}</em></span></div>`).join('') : `<div style="font-size:11.5px;color:var(--text-3)">暂未记录文件变更</div>`}
      </div>
      <div class="insp-sec">
        <div class="insp-hd"><span>隔离只读附件（${atts.length}）</span><div style="display:flex;gap:4px"><button class="sb-mini-act" data-pick-att="${esc(t.id)}">+ 文件</button><button class="sb-mini-act" data-att-txt="${esc(t.id)}">+ 文本</button></div></div>
        ${renderAttachmentsList(t)}
      </div>`;
  }

  let matrixLinksRaf = 0;
  function clearMatrixConnectors() {
    const svg = $('#matrixLinksSvg');
    if (svg) { svg.innerHTML = ''; delete svg.dataset.geomSig; }
  }
  function scheduleMatrixLinks() {
    if (matrixLinksRaf) cancelAnimationFrame(matrixLinksRaf);
    matrixLinksRaf = requestAnimationFrame(() => {
      matrixLinksRaf = 0;
      updateMatrixConnectors();
    });
  }
  function updateMatrixConnectors() {
    const svg = $('#matrixLinksSvg');
    if (!svg) return;
    if (ui.canvasMode !== 'matrix' || !ui.snap) {
      svg.innerHTML = '';
      delete svg.dataset.geomSig;
      return;
    }
    const ws = svg.parentElement;
    if (!ws) return;
    const wsRect = ws.getBoundingClientRect();
    const sbEl = $('#sbScroll');
    const sbRect = sbEl ? sbEl.getBoundingClientRect() : null;
    const stageEl = $('#matrixWrap') || $('#mainStage');
    const stageRect = stageEl ? stageEl.getBoundingClientRect() : null;
    const panes = [...document.querySelectorAll('#mainStage .m-pane[data-zoom]')];
    if (!panes.length) { svg.innerHTML = ''; delete svg.dataset.geomSig; return; }
    const prefersReduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
    const allowSpark = !prefersReduced && document.documentElement.dataset.motion === 'full' && document.documentElement.dataset.winHidden !== 'true';

    const defs = [];
    const groups = [];
    const geomParts = [`${Math.round(wsRect.width)}x${Math.round(wsRect.height)}|${allowSpark ? 1 : 0}`];
    const palette = st => {
      if (st === 'needs_me' || st === 'paused') return { c1: '#f59e0b', c2: '#fbbf24' };
      if (st === 'review') return { c1: '#10b981', c2: '#34d399' };
      return { c1: 'var(--accent, #5b8cff)', c2: '#38bdf8' };
    };

    panes.forEach((pane, idx) => {
      const tid = pane.dataset.zoom;
      const st = pane.dataset.st || 'running';
      const row = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(tid)}"]`);
      if (!row) return;
      const rr = row.getBoundingClientRect();
      const pr = pane.getBoundingClientRect();
      if (pr.width === 0 || pr.height === 0 || rr.width === 0 || rr.height === 0) return;

      let sy = rr.top + rr.height * 0.5;
      if (sbRect) {
        if (rr.bottom < sbRect.top - 10 || rr.top > sbRect.bottom + 10) return;
        sy = Math.max(sbRect.top + 8, Math.min(sbRect.bottom - 8, sy));
      }
      let py = pr.top + pr.height * 0.5;
      if (stageRect) {
        if (pr.bottom < stageRect.top + 12 || pr.top > stageRect.bottom - 12) return;
        py = Math.max(stageRect.top + 12, Math.min(stageRect.bottom - 12, py));
      }
      const x1 = (sbRect ? Math.min(rr.right, sbRect.right) : rr.right) - wsRect.left - 2;
      const y1 = sy - wsRect.top;
      const x2 = pr.left - wsRect.left - 1;
      const y2 = py - wsRect.top;
      if (x2 <= x1 + 8) return;
      geomParts.push(`${tid}:${st}:${Math.round(x1)},${Math.round(y1)},${Math.round(x2)},${Math.round(y2)}`);

      const span = Math.max(48, (x2 - x1) * 0.52);
      const lift = (idx % 2 === 0 ? -1 : 1) * Math.min(18, Math.abs(y2 - y1) * 0.08);
      const d = `M ${x1.toFixed(1)},${y1.toFixed(1)} C ${(x1 + span).toFixed(1)},${(y1 + lift).toFixed(1)} ${(x2 - span).toFixed(1)},${(y2 - lift).toFixed(1)} ${x2.toFixed(1)},${y2.toFixed(1)}`;
      const gid = `mlGrad_${idx}`;
      const pid = `mlPath_${idx}`;
      const { c1, c2 } = palette(st);
      defs.push(`<linearGradient id="${gid}" x1="${x1.toFixed(1)}" y1="${y1.toFixed(1)}" x2="${x2.toFixed(1)}" y2="${y2.toFixed(1)}" gradientUnits="userSpaceOnUse"><stop offset="0%" stop-color="${c1}"/><stop offset="100%" stop-color="${c2}"/></linearGradient>`);
      const motionDur = (1.7 + (idx % 3) * 0.35).toFixed(2);
      const spark = !allowSpark ? '' : `<circle r="3.4" fill="${c2}" class="ml-node-core"><animateMotion dur="${motionDur}s" repeatCount="indefinite" keyPoints="0;1" keyTimes="0;1" calcMode="spline" keySplines="0.42 0 0.58 1"><mpath href="#${pid}"/></animateMotion></circle>`;
      groups.push(`
        <g class="ml-link-g" data-link-task="${esc(tid)}">
          <path id="${pid}" d="${d}" stroke="url(#${gid})" class="ml-glow"/>
          <path d="${d}" stroke="url(#${gid})" class="ml-dash"/>
          ${spark}
          <circle cx="${x1.toFixed(1)}" cy="${y1.toFixed(1)}" r="4.5" stroke="${c1}" class="ml-node-ring"/>
          <circle cx="${x1.toFixed(1)}" cy="${y1.toFixed(1)}" r="3.2" fill="${c1}" class="ml-node-core"/>
          <circle cx="${x2.toFixed(1)}" cy="${y2.toFixed(1)}" r="4.5" stroke="${c2}" class="ml-node-ring"/>
          <circle cx="${x2.toFixed(1)}" cy="${y2.toFixed(1)}" r="3.4" fill="${c2}" class="ml-node-core"/>
        </g>`);
    });

    const geomSig = geomParts.join(';');
    if (svg.dataset.geomSig === geomSig) return;
    svg.dataset.geomSig = geomSig;
    svg.setAttribute('viewBox', `0 0 ${Math.round(wsRect.width)} ${Math.round(wsRect.height)}`);
    svg.innerHTML = `<defs>${defs.join('')}</defs>${groups.join('')}`;
    lastMatrixHotTid = '';
  }

  function getMatrixTasks(snap = ui.snap) {
    const all = (snap?.tasks || []).filter(t => t.st === 'needs_me' || t.st === 'running' || t.st === 'review' || t.st === 'paused');
    // Match sidebar top-to-bottom order (attention/review first, then running) so Matrix cables stay clean and uncrossed.
    const attn = [];
    const running = [];
    for (const t of all) {
      if (t.st === 'running') running.push(t);
      else attn.push(t);
    }
    return [...attn, ...running];
  }

  function getMatrixPaneView(t) {
    if (!t) return 'chat';
    const ov = ui.matrixViewByTask[t.id];
    if (ov === 'term' && hasNativeTermScreen(t)) return 'term';
    if (ov === 'chat') return 'chat';
    return String(t.liveScreen || '').trim() ? 'term' : 'chat';
  }

  function renderMatrixPaneHTML(t) {
    const view = getMatrixPaneView(t);
    const isRunning = t.st === 'running';
    const hasTerm = hasNativeTermScreen(t);
    const canInteractTerm = t.bay === 'orca' && !!t.sessionId && !String(t.sessionId).startsWith('orca_session_id:');
    const isOrcaChat = t.bay === 'orca' && String(t.sessionId || '').startsWith('orca_session_id:');
    const dotCls = t.st === 'needs_me' || t.stalled ? 'warn pulse' : t.st === 'paused' ? 'warn' : t.st === 'review' ? 'ok' : 'run pulse';

    let mainAreaHtml = '';
    if (view === 'term') {
      const parts = renderNativeTerminalParts(t.liveScreen || '', isRunning, 180);
      const actHtml = renderTermActivityHTML(parts.activityLines, isRunning);
      const pillsHtml = renderTermPillsHTML(parts.pillRows);
      const leftHint = parts.hintLeft || (isRunning ? 'esc to cancel' : '? for shortcuts');
      const rightHint = parts.hintRight || [t.mode === 'readonly' ? 'plan' : 'auto', t.model || '', t.effort || ''].filter(Boolean).join(' · ');
      const draft = ui.drafts['mterm:' + t.id] || '';
      const keysOpen = ui.matrixKeysOpen.has(t.id);
      mainAreaHtml = `
        <div class="vp-scroll-wrap">
          <div class="m-pane-body is-term" data-m-term-body="${esc(t.id)}" data-main-sig="${esc(parts.mainSig)}" tabindex="0">${parts.bodyHtml}</div>
          <button type="button" class="scroll-bottom-btn" data-scroll-bottom="matrix" aria-label="回到底部">↓ 回到底部</button>
        </div>
        <div class="term-dock is-matrix" data-m-dock="${esc(t.id)}">
          <div class="term-activity-bar" data-m-act="${esc(t.id)}" style="${actHtml ? '' : 'display:none'}">${actHtml}</div>
          ${canInteractTerm ? `
          <div class="term-prompt-box" data-m-prompt-box="${esc(t.id)}">
            <span class="term-prompt-glyph">&gt;</span>
            <textarea class="term-cmd-input" data-m-term-input="${esc(t.id)}" rows="1" placeholder="输入消息或 / 查看命令（Enter 发送，Shift+Enter 换行，↑↓ 导航）" autocomplete="off">${esc(draft)}</textarea>
            <span class="term-sending-tag">发送中…</span>
            <button type="button" class="term-send-btn" data-m-term-send="${esc(t.id)}">发送</button>
          </div>
          <div class="term-hint-row">
            <div class="term-hint-l">
              <button type="button" class="term-hint-act" data-m-hint-l="${esc(t.id)}" data-term-hint-act="${leftHint.toLowerCase().includes('esc') ? 'esc' : 'shortcuts'}" data-target-task="${esc(t.id)}">${esc(leftHint)}</button>
              <button type="button" class="term-hint-act" data-m-toggle-keys="${esc(t.id)}">⌨ 快捷键</button>
            </div>
            <div class="term-hint-r">
              <button type="button" class="term-hint-act" data-m-hint-r="${esc(t.id)}" data-term-key="shift_tab" data-target-task="${esc(t.id)}" title="点击切换模式（Shift+Tab）">${esc(rightHint)}</button>
            </div>
          </div>
          <div class="term-keys-bar${keysOpen ? ' open' : ''}" data-m-keys="${esc(t.id)}">
            <button type="button" class="term-keycap" data-term-key="esc" data-target-task="${esc(t.id)}">Esc 取消</button>
            <button type="button" class="term-keycap" data-term-key="ctrl_o" data-target-task="${esc(t.id)}">Ctrl+O 展开</button>
            <button type="button" class="term-keycap" data-term-key="shift_tab" data-target-task="${esc(t.id)}">Shift+Tab</button>
            <button type="button" class="term-keycap" data-term-key="up" data-target-task="${esc(t.id)}">↑</button>
            <button type="button" class="term-keycap" data-term-key="down" data-target-task="${esc(t.id)}">↓</button>
            <button type="button" class="term-keycap" data-term-key="enter" data-target-task="${esc(t.id)}">Enter</button>
            <button type="button" class="term-keycap is-danger" data-term-key="ctrl_c" data-target-task="${esc(t.id)}">Ctrl+C 中断</button>
          </div>` : `
          <div class="term-hint-row" style="${leftHint || rightHint ? '' : 'display:none'}">
            <div class="term-hint-l"><span class="term-hint-act" data-m-hint-l="${esc(t.id)}">${esc(leftHint)}</span></div>
            <div class="term-hint-r"><span class="term-hint-act" data-m-hint-r="${esc(t.id)}">${esc(rightHint)}</span></div>
          </div>`}
          <div class="term-pills-bar" data-m-pills="${esc(t.id)}" style="${pillsHtml ? '' : 'display:none'}">${pillsHtml}</div>
        </div>`;
    } else {
      const draft = ui.drafts['mchat:' + t.id] || '';
      const alertStrip = t.st === 'needs_me'
        ? `<div class="m-inline-alert is-warn"><span>卡点待拍板：${esc(t.activeCheckpoint?.title || t.activeCheckpoint?.prompt || '智能体等待你的确认')}</span><button type="button" class="sb-mini-act" data-open-cp-modal="${esc(t.id)}">处理卡点</button></div>`
        : t.st === 'review'
          ? `<div class="m-inline-alert is-ok"><span>执行完毕待验收</span><button type="button" class="sb-mini-act" data-focus-task="${esc(t.id)}">去验收 →</button></div>`
          : '';
      const mStaged = ui.composerStaged[t.id] || [];
      const chatDock = isOrcaChat
        ? `<div class="m-chat-dock"><div style="font-size:11px;color:var(--text-3);text-align:center;padding:4px 6px">Orca Chat 会话 · 桌面端对话自动实时同步</div></div>`
        : `<div class="m-chat-dock">
            ${renderStagedChips(mStaged, `mchat:${t.id}`)}
            <div class="m-chat-box">
              <textarea class="m-chat-input" data-m-chat-input="${esc(t.id)}" rows="1" placeholder="补充指令、/ 技能或 Ctrl+V 贴图/拖文件（Enter 发送，Shift+Enter 换行）..." autocomplete="off">${esc(draft)}</textarea>
              <button type="button" class="m-chat-send" data-m-chat-send="${esc(t.id)}">发送${mStaged.length ? `(${mStaged.length})` : ''}</button>
            </div>
          </div>`;
      const chatStepSig = `${(t.steps || []).length}:${t.steps?.length ? (t.steps[t.steps.length - 1].ts || '') + ':' + (t.steps[t.steps.length - 1].title || '').slice(-32) : ''}`;
      mainAreaHtml = `
        <div class="vp-scroll-wrap">
          <div class="m-pane-body is-chat t3-thread" data-m-chat-body="${esc(t.id)}" data-step-sig="${esc(chatStepSig)}">${renderT3StreamHTML(t)}</div>
          <button type="button" class="scroll-bottom-btn" data-scroll-bottom="matrix" aria-label="回到底部">↓ 回到底部</button>
        </div>
        ${alertStrip}
        ${chatDock}`;
    }

    const isMax = ui.matrixMaxTaskId === t.id;
    const totalCount = getMatrixTasks().length;
    const dropAttr = view === 'term' && canInteractTerm
      ? ` data-drop-scope="term:${esc(t.id)}"`
      : (view === 'chat' && !isOrcaChat ? ` data-drop-scope="mchat:${esc(t.id)}"` : '');
    return `
      <div class="m-pane${isMax ? ' is-max' : ''}" data-zoom="${esc(t.id)}" data-st="${esc(t.st)}" data-m-cur-view="${view}"${dropAttr}>
        <div class="m-pane-hd">
          <div class="m-pane-title-wrap">
            <i class="s-dot ${dotCls}" style="flex-shrink:0"></i>
            <strong class="m-pane-title" title="${esc(t.title)}">${esc(t.title)}</strong>
            <span class="sb-tag" style="flex-shrink:0">${esc(t.bayName || t.srcLbl)}</span>
            ${t.repo ? `<span class="m-pane-repo" title="${esc(t.workspacePath || t.repo)}">${esc(t.repo)}</span>` : ''}
          </div>
          <div class="m-pane-actions">
            ${hasTerm ? `
            <div class="m-view-seg" role="tablist">
              <button type="button" class="${view === 'term' ? 'active' : ''}" data-m-set-view="term" data-target-task="${esc(t.id)}">终端</button>
              <button type="button" class="${view === 'chat' ? 'active' : ''}" data-m-set-view="chat" data-target-task="${esc(t.id)}">对话</button>
            </div>` : ''}
            ${view === 'term' && t.liveScreen ? `<button type="button" class="sb-mini-act" data-copy-term="${esc(t.id)}" title="复制终端画面">复制</button>` : ''}
            <button type="button" class="sb-mini-act" data-open-req="${esc(t.id)}" title="查看该待办的完整需求内容">需求</button>
            ${(totalCount > 1 || isMax) ? `<button type="button" class="sb-mini-act" data-m-max="${esc(t.id)}" title="${isMax ? '恢复多屏网格视图' : '在盯盘内放大单屏操作'}">${isMax ? '恢复分屏' : '放大'}</button>` : ''}
            <button type="button" class="sb-mini-act" data-focus-task="${esc(t.id)}" title="切换到聚焦详情页">聚焦 →</button>
          </div>
        </div>
        ${mainAreaHtml}
      </div>`;
  }

  function syncFocusTerminalInPlace(t, isPrepend) {
    const termBody = $('#termScreenBody');
    const shell = $('#termShell');
    if (!termBody || !t || (shell && shell.dataset.termTask && shell.dataset.termTask !== t.id)) return;
    ensureScrollStickyObserver(termBody);
    const selObj = window.getSelection?.();
    const userSelectingInTerm = Boolean(selObj && selObj.toString().length > 0 && termBody.contains(selObj.anchorNode));
    const hadTuiOptimistic = Boolean(termBody.dataset.tuiOptimistic);
    const hadOptimistic = Boolean(hadTuiOptimistic || termBody.dataset.echoOptimistic);
    const rawHash = fastHashStr(String(t.liveScreen || '')) + '|' + (t.st === 'running' ? '1' : '0');
    if (termBody.dataset.rawSig === rawHash && !isPrepend && !hadOptimistic) return;
    const stickBottom = isScrollStickyBottom(termBody);
    const parts = renderNativeTerminalParts(t.liveScreen || '', t.st === 'running', 0, hadOptimistic ? '' : (termBody.dataset.mainSig || ''), true);
    const isRunning = t.st === 'running';
    let dockChanged = false;
    const actBar = $('#termActivityBar');
    if (actBar) {
      const actHtml = renderTermActivityHTML(parts.activityLines, isRunning);
      if (actBar.dataset.sig !== actHtml) {
        actBar.dataset.sig = actHtml;
        actBar.innerHTML = actHtml;
        const nextDisp = actHtml ? '' : 'none';
        if (actBar.style.display !== nextDisp) {
          actBar.style.display = nextDisp;
          dockChanged = true;
        }
      }
    }
    const pillsBar = $('#termPillsBar');
    if (pillsBar) {
      const pillsHtml = renderTermPillsHTML(parts.pillRows);
      // Avoid flashing #termPillsBar off during transient mid-reply frames while running
      if (pillsHtml || !isRunning) {
        if (pillsBar.dataset.sig !== pillsHtml) {
          pillsBar.dataset.sig = pillsHtml;
          pillsBar.innerHTML = pillsHtml;
          const nextDisp = pillsHtml ? '' : 'none';
          if (pillsBar.style.display !== nextDisp) {
            pillsBar.style.display = nextDisp;
            dockChanged = true;
          }
        }
      }
    }
    if (!userSelectingInTerm && (termBody.dataset.mainSig !== parts.mainSig || hadOptimistic)) {
      const prevHeight = termBody.scrollHeight;
      const prevTop = termBody.scrollTop;
      const didIncremental = !isPrepend && !hadOptimistic && tryIncrementalAppendTermLines(termBody, parts.lines);
      if (!didIncremental) {
        termBody.dataset.progScrollUntil = String(performance.now() + 200);
        termBody.innerHTML = parts.lines.length
          ? (parts.bodyHtml ?? renderTermMainLinesHTML(parts.lines, isRunning))
          : `<div class="term-empty">${t.st === 'running' ? '正在连接终端画面…<span class="blink-cur"></span>' : '暂无终端屏幕输出'}</div>`;
        termBody._renderedLines = parts.lines;
      }
      termBody.dataset.mainSig = parts.mainSig;
      termBody.dataset.rawSig = rawHash;
      delete termBody.dataset.tuiOptimistic;
      delete termBody.dataset.echoOptimistic;
      const selTui = hadTuiOptimistic ? termBody.querySelector('.term-tui-item.is-selected') : null;
      if (selTui) {
        selTui.scrollIntoView({ block: 'nearest' });
      } else if (stickBottom) {
        pinScrollToBottom(termBody);
      } else if (isPrepend && termBody.scrollHeight > prevHeight) {
        termBody.dataset.progScrollUntil = String(performance.now() + 200);
        termBody.scrollTop = prevTop + (termBody.scrollHeight - prevHeight);
        termBody._prevScrollTop = termBody.scrollTop;
        termBody._prevScrollHeight = termBody.scrollHeight;
      } else {
        termBody.dataset.progScrollUntil = String(performance.now() + 200);
        termBody.scrollTop = prevTop;
        termBody._prevScrollTop = termBody.scrollTop;
        termBody._prevScrollHeight = termBody.scrollHeight;
      }
      syncScrollBottomBtn(termBody);
    } else if (!userSelectingInTerm) {
      termBody.dataset.rawSig = rawHash;
      if (dockChanged && stickBottom) {
        pinScrollToBottom(termBody);
      }
    }
    const hlEl = $('#btnTermHintLeft');
    if (hlEl) {
      const leftHint = parts.hintLeft || (t.st === 'running' ? 'esc to cancel' : '? for shortcuts');
      if (hlEl.textContent !== leftHint) hlEl.textContent = leftHint;
      if (hlEl.dataset) hlEl.dataset.termHintAct = leftHint.toLowerCase().includes('esc') ? 'esc' : 'shortcuts';
    }
    const hrEl = $('#btnTermHintRight');
    if (hrEl && parts.hintRight && hrEl.textContent !== parts.hintRight) hrEl.textContent = parts.hintRight;
    const copyBtn = $('#btnCopyTermScreen');
    if (copyBtn) copyBtn.style.display = t.liveScreen ? '' : 'none';
    const statusBar = $('#termStatusBar');
    if (statusBar) {
      const stTxt = statusBar.querySelector('.term-st-txt');
      if (stTxt && stTxt.textContent !== parts.footerText) stTxt.textContent = parts.footerText;
    }
  }

  function syncMatrixPaneInPlace(t) {
    const pane = document.querySelector(`#mainStage .m-pane[data-zoom="${CSS.escape(t.id)}"]`);
    if (!pane) return;
    const view = getMatrixPaneView(t);
    if (view === 'term') {
      const termBody = pane.querySelector('.m-pane-body.is-term');
      if (!termBody) return;
      ensureScrollStickyObserver(termBody);
      const selObj = window.getSelection?.();
      const userSelecting = Boolean(selObj && selObj.toString().length > 0 && termBody.contains(selObj.anchorNode));
      const hadTuiOptimistic = Boolean(termBody.dataset.tuiOptimistic);
      const hadOptimistic = Boolean(hadTuiOptimistic || termBody.dataset.echoOptimistic);
      const rawHash = fastHashStr(String(t.liveScreen || '')) + '|' + (t.st === 'running' ? '1' : '0');
      if (termBody.dataset.rawSig === rawHash && !hadOptimistic) return;
      const stickBottom = isScrollStickyBottom(termBody);
      const parts = renderNativeTerminalParts(t.liveScreen || '', t.st === 'running', 180, hadOptimistic ? '' : (termBody.dataset.mainSig || ''), true);
      const isRunning = t.st === 'running';
      let dockChanged = false;
      const actEl = pane.querySelector(`[data-m-act="${CSS.escape(t.id)}"]`);
      if (actEl) {
        const actHtml = renderTermActivityHTML(parts.activityLines, isRunning);
        if (actEl.dataset.sig !== actHtml) {
          actEl.dataset.sig = actHtml;
          actEl.innerHTML = actHtml;
          const nextDisp = actHtml ? '' : 'none';
          if (actEl.style.display !== nextDisp) {
            actEl.style.display = nextDisp;
            dockChanged = true;
          }
        }
      }
      const pillsEl = pane.querySelector(`[data-m-pills="${CSS.escape(t.id)}"]`);
      if (pillsEl) {
        const pillsHtml = renderTermPillsHTML(parts.pillRows);
        if (pillsHtml || !isRunning) {
          if (pillsEl.dataset.sig !== pillsHtml) {
            pillsEl.dataset.sig = pillsHtml;
            pillsEl.innerHTML = pillsHtml;
            const nextDisp = pillsHtml ? '' : 'none';
            if (pillsEl.style.display !== nextDisp) {
              pillsEl.style.display = nextDisp;
              dockChanged = true;
            }
          }
        }
      }
      if (!userSelecting && (termBody.dataset.mainSig !== parts.mainSig || hadOptimistic)) {
        const prevTop = termBody.scrollTop;
        const didIncremental = !hadOptimistic && tryIncrementalAppendTermLines(termBody, parts.lines);
        if (!didIncremental) {
          termBody.innerHTML = parts.lines.length
            ? (parts.bodyHtml ?? renderTermMainLinesHTML(parts.lines))
            : `<div class="term-empty">${t.st === 'running' ? '正在连接终端画面…<span class="blink-cur"></span>' : '暂无终端屏幕输出'}</div>`;
          termBody._renderedLines = parts.lines;
        }
        termBody.dataset.mainSig = parts.mainSig;
        termBody.dataset.rawSig = rawHash;
        delete termBody.dataset.tuiOptimistic;
        delete termBody.dataset.echoOptimistic;
        const selTui = hadTuiOptimistic ? termBody.querySelector('.term-tui-item.is-selected') : null;
        if (selTui) {
          selTui.scrollIntoView({ block: 'nearest' });
        } else if (stickBottom) {
          pinScrollToBottom(termBody);
        } else {
          termBody.scrollTop = prevTop;
          termBody._prevScrollTop = termBody.scrollTop;
          termBody._prevScrollHeight = termBody.scrollHeight;
        }
        syncScrollBottomBtn(termBody);
      } else if (!userSelecting) {
        termBody.dataset.rawSig = rawHash;
        if (dockChanged && stickBottom) {
          pinScrollToBottom(termBody);
        }
      }
      const hlEl = pane.querySelector(`[data-m-hint-l="${CSS.escape(t.id)}"]`);
      if (hlEl) {
        const leftHint = parts.hintLeft || (t.st === 'running' ? 'esc to cancel' : '? for shortcuts');
        if (hlEl.textContent !== leftHint) hlEl.textContent = leftHint;
        if (hlEl.dataset) hlEl.dataset.termHintAct = leftHint.toLowerCase().includes('esc') ? 'esc' : 'shortcuts';
      }
      const hrEl = pane.querySelector(`[data-m-hint-r="${CSS.escape(t.id)}"]`);
      if (hrEl && parts.hintRight && hrEl.textContent !== parts.hintRight) hrEl.textContent = parts.hintRight;
    } else {
      const chatBody = pane.querySelector('.m-pane-body.is-chat');
      if (!chatBody) return;
      ensureScrollStickyObserver(chatBody);
      const selObj = window.getSelection?.();
      const userSelecting = Boolean(selObj && selObj.toString().length > 0 && chatBody.contains(selObj.anchorNode));
      if (userSelecting) return;
      const stepSig = `${(t.steps || []).length}:${t.steps?.length ? (t.steps[t.steps.length - 1].ts || '') + ':' + (t.steps[t.steps.length - 1].title || '').slice(-32) : ''}`;
      if (chatBody.dataset.stepSig === stepSig) return;
      const stickBottom = isScrollStickyBottom(chatBody);
      const prevTop = chatBody.scrollTop;
      chatBody.innerHTML = renderT3StreamHTML(t);
      chatBody.dataset.stepSig = stepSig;
      if (stickBottom) {
        pinScrollToBottom(chatBody);
      } else {
        chatBody.scrollTop = prevTop;
      }
      syncScrollBottomBtn(chatBody);
      hydrateInlineImages(chatBody);
    }
  }

  function appendStepToT3Container(container, t, payload) {
    if (!container) return;
    container.querySelectorAll('.blink-cur, .t3-pending-pill, .t3-user-turn.is-optimistic').forEach(c => c.remove());
    const lastEl = container.lastElementChild;
    if (isWorkStepKind(payload.kind) && lastEl && lastEl.classList.contains('t3-worklog')) {
      const listEl = lastEl.querySelector('.t3-worklog-list');
      if (listEl) {
        listEl.insertAdjacentHTML('beforeend', renderWorkItemHTML(payload, t.st === 'running'));
        while (listEl.children.length > 150) listEl.firstElementChild.remove();
        const cnt = listEl.children.length;
        const titleEl = lastEl.querySelector('.t3-wl-title');
        const metaEl = lastEl.querySelector('.t3-wl-meta');
        const tsEl = lastEl.querySelector('.t3-wl-ts');
        if (titleEl) titleEl.textContent = t.st === 'running' ? `正在执行 · ${STEP_KIND_ZH[payload.kind] || '处理中'}` : `执行过程 · ${cnt} 步`;
        if (metaEl) metaEl.textContent = `${cnt} 步 — ${payload.title}`;
        if (tsEl && payload.ts) tsEl.textContent = payload.ts;
      }
    } else if (isWorkStepKind(payload.kind)) {
      const wlIdx = container.querySelectorAll('.t3-worklog').length;
      if (t.steps.length === 1 || !container.querySelector('.t3-worklog, .t3-asst-turn, .t3-user-turn, .t3-sys-pill')) {
        container.innerHTML = renderT3WorklogHTML(t.id, `${t.id}:wl:${wlIdx}`, [payload], t.st === 'running');
      } else {
        container.insertAdjacentHTML('beforeend', renderT3WorklogHTML(t.id, `${t.id}:wl:${wlIdx}`, [payload], t.st === 'running'));
      }
    } else {
      if (lastEl && lastEl.classList.contains('t3-worklog')) {
        const dot = lastEl.querySelector('.t3-worklog-sum .s-dot');
        if (dot) dot.className = 's-dot ok';
      }
      if (t.steps.length === 1 || !container.querySelector('.t3-worklog, .t3-asst-turn, .t3-user-turn, .t3-sys-pill')) {
        container.innerHTML = renderT3SingleStepHTML(t, payload, t.st === 'running');
      } else {
        container.insertAdjacentHTML('beforeend', renderT3SingleStepHTML(t, payload, t.st === 'running'));
      }
    }
    while (container.children.length > 150) container.firstElementChild.remove();
    if (!isWorkStepKind(payload.kind)) hydrateInlineImages(container.lastElementChild || container);
  }

  function renderMatrix() {
    const focusState = captureFocusState();
    const prevWrapEl = $('#matrixWrap');
    const prevWrapTop = prevWrapEl ? prevWrapEl.scrollTop : 0;
    const prevScrolls = {};
    document.querySelectorAll('#matrixWrap .m-pane').forEach(p => {
      const tid = p.dataset.zoom;
      const b = p.querySelector('.m-pane-body');
      if (tid && b) {
        prevScrolls[tid] = { stick: isScrollStickyBottom(b), top: b.scrollTop };
      }
    });
    const list = getMatrixTasks();
    if (!list.length) {
      ui.matrixMaxTaskId = '';
      window.StarHelmPTY?.unmountAll();
      $('#mainStage').innerHTML = `<div style="margin:auto;color:var(--text-3)">当前没有运行中或待处理任务</div>`;
      clearMatrixConnectors();
      ui.lastMatrixSig = '';
      return;
    }
    if (ui.matrixMaxTaskId && !list.some(t => t.id === ui.matrixMaxTaskId)) {
      ui.matrixMaxTaskId = '';
    }
    const hasMax = Boolean(ui.matrixMaxTaskId);
    const isCompact = ui.matrixDensity === 'compact';
    const needsScroll = !hasMax && (isCompact ? list.length > 9 : list.length > 4);
    const compactMany = !hasMax && isCompact && list.length > 6 && list.length <= 9;
    const runCnt = list.filter(t => t.st === 'running').length;
    const attnCnt = list.length - runCnt;
    ui.lastMatrixSig = computeMatrixSig(list);
    window.StarHelmPTY?.unmountAll();
    $('#mainStage').innerHTML = `
      <div class="matrix-toolbar">
        <div class="matrix-tb-l">
          <span class="matrix-tb-count">盯盘共 ${list.length} 个</span>
          ${runCnt ? `<span class="matrix-tb-chip"><i class="s-dot run pulse"></i>执行中 ${runCnt}</span>` : ''}
          ${attnCnt ? `<span class="matrix-tb-chip"><i class="s-dot ok"></i>待确认/验收 ${attnCnt}</span>` : ''}
          ${needsScroll ? `<span style="font-size:11px;color:var(--text-3)">向下滚动查看全部</span>` : ''}
        </div>
        <div class="matrix-tb-r">
          ${hasMax ? `<button type="button" class="term-btn" data-matrix-unmax="1">退出放大</button>` : ''}
          <div class="matrix-density-seg" role="group" aria-label="盯盘布局密度">
            <button type="button" class="${!isCompact ? 'active' : ''}" data-matrix-density="comfortable" title="2 列舒适尺寸，超过 4 个纵向滚动">2列滚动</button>
            <button type="button" class="${isCompact ? 'active' : ''}" data-matrix-density="compact" title="3 列紧凑小窗格，同屏可看 6~9 个终端">紧凑3列</button>
          </div>
        </div>
      </div>
      <div class="matrix-wrap${list.length === 1 ? ' is-single' : ''}${isCompact ? ' is-compact' : ''}${compactMany ? ' has-compact-many' : ''}${needsScroll ? ' has-scroll' : ''}${hasMax ? ' has-max' : ''}" id="matrixWrap">
        ${list.map(renderMatrixPaneHTML).join('')}
      </div>`;
    const wrapEl = $('#matrixWrap');
    if (wrapEl && prevWrapTop > 0 && !hasMax) {
      wrapEl.scrollTop = prevWrapTop;
    }
    wrapEl?.querySelectorAll('.m-pane').forEach(p => {
      const tid = p.dataset.zoom;
      const b = p.querySelector('.m-pane-body');
      if (!b) return;
      ensureScrollStickyObserver(b);
      const prev = prevScrolls[tid];
      const shouldStick = prev ? prev.stick : getSavedScrollSticky(b, true);
      if (shouldStick) {
        pinScrollToBottom(b);
      } else {
        setScrollStickyBottom(b, false);
        if (prev) b.scrollTop = prev.top;
      }
      syncScrollBottomBtn(b);
    });
    wrapEl?.querySelectorAll('.term-cmd-input, .m-chat-input').forEach(el => autoGrowTextarea(el));
    wrapEl?.addEventListener('scroll', scheduleMatrixLinks, { passive: true });
    scheduleMatrixLinks();
    hydrateInlineImages(wrapEl || document);
    restoreFocusState(focusState);
  }

  // Bento Data Dashboard (KPIs, SVG Daily Trend Chart, Source & Station Breakdown, Completed Feed)
  function fmtDurHuman(sec) {
    const s = Math.max(0, Math.round(Number(sec) || 0));
    if (s === 0) return '0m';
    if (s < 60) return `${s}s`;
    const m = Math.floor(s / 60);
    const remS = s % 60;
    if (m < 60) return remS > 0 ? `${m}m ${remS}s` : `${m}m`;
    const h = Math.floor(m / 60);
    const remM = m % 60;
    return remM > 0 ? `${h}h ${remM}m` : `${h}h`;
  }

  async function loadDashboardStats(silent) {
    if (ui.dashRefreshTimer) { clearTimeout(ui.dashRefreshTimer); ui.dashRefreshTimer = 0; }
    const seq = ++ui.dashSeq;
    const days = ui.dashDays || 7;
    if (!silent) {
      ui.dashLoading = true;
      ui.dashError = '';
      if (ui.activePanel === 'dashboard') renderDashboard();
    }
    try {
      const res = await callBackend('dashboardStats', { days });
      if (seq !== ui.dashSeq) return;
      ui.dashStats = res;
      ui.dashLoading = false;
      ui.dashError = '';
      ui.dashLastFetchedAt = Date.now();
      if (ui.activePanel === 'dashboard') renderDashboard();
    } catch (err) {
      if (seq !== ui.dashSeq) return;
      ui.dashLoading = false;
      ui.dashError = String(err?.message || err || '加载统计数据失败');
      if (ui.dashStats?.days) ui.dashDays = ui.dashStats.days;
      if (ui.activePanel === 'dashboard') {
        if (ui.dashStats) {
          toast('刷新看板失败：' + ui.dashError);
          renderDashboard();
        } else {
          renderDashboard();
        }
      }
    }
  }

  function formatDashBarTip(pt) {
    if (!pt) return '暂无每日数据';
    return `${pt.date} · 新增 ${pt.created} · 完成 ${pt.completed} · 耗时 ${fmtDurHuman(pt.elapsedSec)}`;
  }

  function buildDashboardDailyChart(daily) {
    if (!Array.isArray(daily) || !daily.length) {
      return `<div class="dash-empty">暂无趋势数据</div>`;
    }
    const rawMax = Math.max(1, ...daily.flatMap(d => [d.created || 0, d.completed || 0]));
    const yMax = rawMax <= 4 ? 4 : Math.ceil(rawMax / 2) * 2;
    const yMid = Math.round(yMax / 2);
    const n = daily.length;
    const labelStep = n <= 7 ? 1 : n <= 14 ? 2 : 5;

    const colsHTML = daily.map((pt, idx) => {
      const pCreated = pt.created > 0 ? Math.max(3, Math.round((pt.created / yMax) * 100)) : 0;
      const pDone = pt.completed > 0 ? Math.max(3, Math.round((pt.completed / yMax) * 100)) : 0;
      return `<div class="dash-bar-col" data-dash-bar-idx="${idx}" title="${esc(formatDashBarTip(pt))}">
        <div class="dash-bar-pair">
          <div class="dash-bar created" style="height:${pCreated}%"></div>
          <div class="dash-bar done" style="height:${pDone}%"></div>
        </div>
      </div>`;
    }).join('');

    const xLabelsHTML = daily.map((pt, idx) => {
      const showLbl = idx === 0 || idx === n - 1 || (idx % labelStep === 0 && (n - 1 - idx) >= Math.ceil(labelStep * 0.6));
      const isToday = idx === n - 1;
      return `<span class="dash-xlabel${isToday ? ' is-today' : ''}">${showLbl ? esc(pt.label) : ''}</span>`;
    }).join('');

    return `<div class="dash-chart-grid" role="img" aria-label="每日任务趋势图">
      <div class="dash-chart-yaxis"><span>${yMax}</span><span>${yMid}</span><span>0</span></div>
      <div class="dash-chart-plot">
        <div class="dash-chart-gl" style="top:0%"></div>
        <div class="dash-chart-gl" style="top:50%"></div>
        <div class="dash-chart-cols">${colsHTML}</div>
      </div>
      <div class="dash-chart-xaxis">${xLabelsHTML}</div>
    </div>`;
  }

  function buildDashboardSummaryText(stats) {
    if (!stats) return '';
    const todayStr = formatLocalYMD(new Date());
    const activeTotal = (stats.runningCount || 0) + (stats.queuedCount || 0) + (stats.needsMeCount || 0) + (stats.reviewCount || 0);
    const lines = [
      `【星舵日报 · ${todayStr}】`,
      `- 今日完成：${stats.todayCompleted} 项（昨日 ${stats.yesterdayCompleted} 项，近 ${stats.days} 天累计 ${stats.rangeCompleted} 项）`,
      `- 当前待办：待派发 ${stats.inboxCount} 项（逾期 ${stats.overdueCount} 项），进行中 ${activeTotal} 项（运行 ${stats.runningCount} / 待确认 ${stats.needsMeCount} / 待验收 ${stats.reviewCount} / 排队 ${stats.queuedCount}）`,
      `- 智能体耗时：今日 ${fmtDurHuman(stats.todayElapsedSec)}（近 ${stats.days} 天累计 ${fmtDurHuman(stats.rangeElapsedSec)}，单任务均耗 ${fmtDurHuman(stats.avgElapsedSec)}）`,
    ];
    const doneItems = stats.todayDone?.length ? stats.todayDone : [];
    if (doneItems.length) {
      lines.push('', '今日完成清单：');
      doneItems.forEach((it, idx) => {
        const meta = [it.bayName || it.srcLbl, it.sec ? fmtDurHuman(it.sec) : ''].filter(Boolean).join(' · ');
        lines.push(`${idx + 1}. ${it.title}${meta ? ` (${meta})` : ''}`);
      });
    }
    return lines.join('\n');
  }

  function fmtWaitHuman(sec) {
    const s = Math.max(0, Number(sec) || 0);
    if (s <= 0) return '无积压';
    if (s < 3600) return `${Math.max(1, Math.round(s / 60))} 分钟`;
    if (s < 86400) return `${(s / 3600).toFixed(1).replace(/\.0$/, '')} 小时`;
    return `${(s / 86400).toFixed(1).replace(/\.0$/, '')} 天`;
  }

  function buildDashboardWeeklyText(stats) {
    if (!stats) return '';
    const todayStr = formatLocalYMD(new Date());
    const doneList = stats.weeklyDone || [];
    const activeList = stats.weeklyActive || [];
    const groupByProj = list => {
      const map = new Map();
      for (const it of list) {
        const key = (it.project || it.srcLbl || '本地任务').trim();
        if (!map.has(key)) map.set(key, []);
        map.get(key).push(it);
      }
      return [...map.entries()].sort((a, b) => b[1].length - a[1].length);
    };
    const lines = [
      `【本周工作汇报 · 截至 ${todayStr}】`,
      `概览：近 7 天完成 ${doneList.length} 项，当前进行中 ${activeList.length} 项，待派发 ${stats.inboxCount || 0} 项（逾期 ${stats.overdueCount || 0} 项）。`,
    ];
    if (doneList.length) {
      lines.push('', '一、已完成事项');
      for (const [proj, items] of groupByProj(doneList)) {
        lines.push(`【${proj}】`);
        items.forEach((it, idx) => {
          const sum = it.summary ? ` — ${stripMdPlain(it.summary)}` : '';
          lines.push(`  ${idx + 1}. ${it.title}${sum}`);
        });
      }
    }
    if (activeList.length) {
      lines.push('', '二、进行中 / 待跟进');
      for (const [proj, items] of groupByProj(activeList)) {
        lines.push(`【${proj}】`);
        items.forEach((it, idx) => {
          const stMap = { running: '执行中', needs_me: '待确认', paused: '已暂停', review: '待验收', queued: '排队中' };
          const stLbl = stMap[it.st] || '进行中';
          lines.push(`  ${idx + 1}. ${it.title}（${stLbl}）`);
        });
      }
    }
    if (!doneList.length && !activeList.length) {
      lines.push('', '近 7 天暂无已完成或进行中的任务记录。');
    }
    return lines.join('\n');
  }

  function renderDashboard() {
    const stage = $('#mainStage');
    if (!stage) return;
    window.StarHelmPTY?.unmountAll();
    const stats = ui.dashStats;

    if (!stats && ui.dashLoading) {
      ui.lastDashSig = 'loading';
      stage.innerHTML = `<div class="dash-wrap" id="dashWrap"><div class="dash-card"><div class="dash-empty">正在汇总本地任务与智能体运行数据...</div></div></div>`;
      return;
    }
    if (!stats && ui.dashError) {
      ui.lastDashSig = 'err:' + ui.dashError;
      stage.innerHTML = `<div class="dash-wrap" id="dashWrap"><div class="dash-card"><div class="dash-empty">数据看板加载失败：${esc(ui.dashError)} <button class="btn" id="btnDashRefresh" style="margin-left:8px;height:24px;font-size:11px">重试</button></div></div></div>`;
      return;
    }
    if (!stats) {
      loadDashboardStats(false);
      return;
    }

    const nextDashSig = `${ui.dashDays}|${ui.dashLoading ? 1 : 0}|${ui.dashError}|${JSON.stringify(stats)}`;
    if (nextDashSig === ui.lastDashSig && $('#dashWrap')) return;
    const prevScroll = $('#dashWrap')?.scrollTop || 0;
    ui.lastDashSig = nextDashSig;

    const delta = (stats.todayCompleted || 0) - (stats.yesterdayCompleted || 0);
    const deltaCls = delta > 0 ? 'ok' : (delta < 0 ? 'warn' : '');
    const deltaTxt = delta > 0 ? `较昨日 +${delta}` : delta < 0 ? `较昨日 ${delta}` : '与昨日持平';
    const activeTotal = (stats.runningCount || 0) + (stats.queuedCount || 0) + (stats.needsMeCount || 0) + (stats.reviewCount || 0);
    const daily = stats.daily || [];
    const latestPt = daily.length ? daily[daily.length - 1] : null;

    // 1) Action Focus ("现在最该处理")
    const focusItems = stats.focusItems || [];
    const focusHTML = focusItems.length
      ? `<div class="dash-focus-grid">${focusItems.map(it => {
          const pillCls = (it.st === 'needs_me' || it.st === 'paused' || it.st === 'failed' || it.reason === '已逾期')
            ? 'warn'
            : (it.st === 'review' || it.reason === '今日到期') ? 'accent' : '';
          const metaParts = [it.project || it.srcLbl, it.requester, it.due ? `截止 ${it.due}` : '', it.bayName].filter(Boolean);
          return `<div class="dash-focus-item" data-dash-open-task="${esc(it.id)}" title="点击跳转到任务详情">
            <div class="dash-focus-main">
              <div class="dash-focus-top">
                <span class="dash-pill ${pillCls}">${esc(it.reason || '待处理')}</span>
                <span class="dash-focus-title">${esc(it.title)}</span>
              </div>
              <div class="dash-focus-meta">${esc(metaParts.join(' · ') || '本地任务')}</div>
            </div>
            <div class="dash-focus-acts">
              ${it.canQuickRun ? `<button type="button" class="btn dash-mini-btn" data-dash-quick-run="${esc(it.id)}" title="按默认配置一键派发给在线工位">▶ 直跑</button>` : `<span class="dash-focus-go">处理 →</span>`}
            </div>
          </div>`;
        }).join('')}</div>`
      : `<div class="dash-focus-clear"><i class="s-dot ok"></i><span>当前没有紧急卡点、待验收或逾期任务，节奏非常健康。</span></div>`;

    // 2) Pipeline Health Bar ("任务管线健康度")
    const pInbox = stats.inboxCount || 0;
    const pExec = (stats.runningCount || 0) + (stats.queuedCount || 0);
    const pGate = (stats.needsMeCount || 0) + (stats.reviewCount || 0);
    const pDone = stats.rangeCompleted || 0;
    const pSum = Math.max(1, pInbox + pExec + pGate + pDone);
    const segPct = n => n > 0 ? Math.max(4, Math.round((n / pSum) * 100)) : 0;
    const netVal = Number(stats.netCleared || 0);
    const netCls = netVal > 0 ? 'ok' : (netVal < 0 ? 'warn' : '');
    const netTxt = netVal > 0 ? `+${netVal}（清库存中）` : netVal < 0 ? `${netVal}（积压上升）` : '0（收支平衡）';
    const wbCnt = stats.pendingWritebackCount || 0;
    const waitTxt = fmtWaitHuman(stats.avgInboxWaitSec);

    // 3) Project & Requester Load Rankings (Top 6)
    const renderGroupList = (items, emptyTxt) => {
      if (!items || !items.length) return `<div class="dash-empty">${emptyTxt}</div>`;
      const gMax = Math.max(1, ...items.map(x => x.total || 0));
      return items.map(g => {
        const openPct = g.open > 0 ? Math.max(3, Math.round((g.open / gMax) * 100)) : 0;
        const donePct = g.completed > 0 ? Math.max(3, Math.round((g.completed / gMax) * 100)) : 0;
        const timePart = g.elapsedSec > 0 ? ` · ${fmtDurHuman(g.elapsedSec)}` : '';
        return `<div class="dash-stat-row">
          <div class="dash-stat-row-hd">
            <strong class="dash-ellipsis-name" title="${esc(g.name)}">${esc(g.name)}</strong>
            <span>未完 ${g.open} · 已完 ${g.completed} · 总 ${g.total}${timePart}</span>
          </div>
          <div class="dash-bar-track">
            ${openPct ? `<div class="dash-bar-fill ${g.open >= 5 ? 'warn' : ''}" style="width:${openPct}%"></div>` : ''}
            ${donePct ? `<div class="dash-bar-fill ok" style="width:${donePct}%"></div>` : ''}
          </div>
        </div>`;
      }).join('');
    };
    const projHTML = renderGroupList(stats.byProject, '暂无项目/群聊维度记录');
    const reqHTML = renderGroupList(stats.byRequester, '暂无提出人统计（同步云效/钉钉任务后自动汇总）');

    const srcMax = Math.max(1, ...(stats.bySource || []).map(x => x.total || 0));
    const srcHTML = (stats.bySource || []).length
      ? stats.bySource.map(s => {
          const pct = Math.max(4, Math.round((s.total / srcMax) * 100));
          const donePct = s.total > 0 ? Math.round((s.completed / s.total) * 100) : 0;
          return `<div class="dash-stat-row">
            <div class="dash-stat-row-hd">
              <strong>${esc(s.label)}</strong>
              <span>总 ${s.total} · 待派发 ${s.inbox} · 进行中 ${s.active} · 完成 ${s.completed} (${donePct}%)</span>
            </div>
            <div class="dash-bar-track"><div class="dash-bar-fill" style="width:${pct}%"></div></div>
          </div>`;
        }).join('')
      : `<div class="dash-empty">暂无来源任务记录</div>`;

    const stMax = Math.max(1, ...(stats.byStation || []).map(x => x.dispatched || 0));
    const stHTML = (stats.byStation || []).length
      ? stats.byStation.map(st => {
          const pct = Math.max(6, Math.round((st.dispatched / stMax) * 100));
          const failPart = st.failed > 0 ? ` · 失败 ${st.failed}` : '';
          return `<div class="dash-stat-row">
            <div class="dash-stat-row-hd">
              <strong>${esc(st.stationName)}</strong>
              <span>完成 ${st.completed}/${st.dispatched}${failPart} · 总耗 ${fmtDurHuman(st.totalElapsedSec)} · 均耗 ${fmtDurHuman(st.avgElapsedSec)}</span>
            </div>
            <div class="dash-bar-track"><div class="dash-bar-fill ${st.failed > 0 && st.completed === 0 ? 'warn' : 'ok'}" style="width:${pct}%"></div></div>
          </div>`;
        }).join('')
      : `<div class="dash-empty">尚未派发智能体任务，派发后这里会统计各工位耗时与完成率</div>`;

    const hasTodayDone = (stats.todayDone || []).length > 0;
    const feedTitle = hasTodayDone ? `今日已完成 (${stats.todayDone.length})` : `近期完成记录 (${(stats.recentDone || []).length})`;
    const feedItems = hasTodayDone ? stats.todayDone : (stats.recentDone || []);
    const feedHTML = feedItems.length
      ? feedItems.map(it => `
          <div class="dash-feed-row" data-dash-open-task="${esc(it.id)}" title="点击跳转到任务详情">
            <div class="dash-feed-l">
              <span class="dash-feed-time">${esc(it.completedAt || '--:--')}</span>
              <span class="dash-feed-title">${esc(it.title)}</span>
              ${it.summary ? `<span class="dash-feed-sum" data-md-tip-task="${esc(it.id)}" data-md-tip-raw="${esc(it.summary)}">${esc(stripMdPlain(it.summary))}</span>` : ''}
            </div>
            <div class="dash-feed-r">
              ${it.bayName ? `<span class="dash-pill accent">${esc(it.bayName)}</span>` : `<span class="dash-pill">${esc(it.srcLbl || '本地')}</span>`}
              <span>${fmtDurHuman(it.sec)}</span>
            </div>
          </div>`).join('')
      : `<div class="dash-empty">还没有已完成任务，完成任务验收后会自动沉淀到这里</div>`;

    stage.innerHTML = `
      <div class="dash-wrap" id="dashWrap">
        <div class="dash-hd">
          <div class="dash-hd-l">
            <h2>数据看板</h2>
            <span>汇总任务吞吐、待办积压、项目负载与智能体耗时 · 更新于 ${esc(stats.generatedAt || '')}</span>
          </div>
          <div class="dash-hd-r">
            <div class="seg-native" id="dashRangeSeg">
              ${[7, 14, 30].map(d => `<button type="button" class="${ui.dashDays === d ? 'active' : ''}" data-dash-days="${d}">近 ${d} 天</button>`).join('')}
            </div>
            <button type="button" class="btn" id="btnDashCopySummary" style="height:26px;font-size:11.5px">复制今日摘要</button>
            <button type="button" class="btn" id="btnDashCopyWeekly" style="height:26px;font-size:11.5px">复制本周汇报</button>
            <button type="button" class="btn" id="btnDashRefresh" style="height:26px;font-size:11.5px">${ui.dashLoading ? '刷新中...' : '刷新'}</button>
          </div>
        </div>

        <div class="dash-kpi-grid">
          <div class="dash-kpi-card" data-kpi="today">
            <div class="dash-kpi-top"><span>今日完成</span><span class="dash-pill ${deltaCls}">${deltaTxt}</span></div>
            <div class="dash-kpi-val">${stats.todayCompleted}</div>
            <div class="dash-kpi-sub">近 ${stats.days} 天累计完成 ${stats.rangeCompleted} 项 · 总计 ${stats.allCompleted} 项</div>
          </div>
          <div class="dash-kpi-card" data-kpi="inbox">
            <div class="dash-kpi-top"><span>待派发积压</span><span class="dash-pill ${stats.overdueCount > 0 ? 'warn' : 'ok'}">${stats.overdueCount > 0 ? `逾期 ${stats.overdueCount}` : '无逾期'}</span></div>
            <div class="dash-kpi-val">${stats.inboxCount}</div>
            <div class="dash-kpi-sub">近 ${stats.days} 天新增 ${stats.rangeCreated} 项 · 全部任务 ${stats.totalTasks} 项</div>
          </div>
          <div class="dash-kpi-card" data-kpi="active">
            <div class="dash-kpi-top"><span>当前进行中</span><span class="dash-pill accent">运行 ${stats.runningCount}</span></div>
            <div class="dash-kpi-val">${activeTotal}</div>
            <div class="dash-kpi-sub">
              <span>待确认 ${stats.needsMeCount}</span>
              <span>· 待验收 ${stats.reviewCount}</span>
              <span>· 排队 ${stats.queuedCount}</span>
            </div>
          </div>
          <div class="dash-kpi-card" data-kpi="elapsed">
            <div class="dash-kpi-top"><span>今日智能体耗时</span><span class="dash-pill">均耗 ${fmtDurHuman(stats.avgElapsedSec)}</span></div>
            <div class="dash-kpi-val">${fmtDurHuman(stats.todayElapsedSec)}</div>
            <div class="dash-kpi-sub">近 ${stats.days} 天累计 ${fmtDurHuman(stats.rangeElapsedSec)}</div>
          </div>
        </div>

        <div class="dash-card" id="dashFocusCard">
          <div class="dash-card-hd">
            <h3>现在最该处理</h3>
            <span style="font-size:11px;color:var(--text-3)">自动聚焦卡点、待验收、逾期/今日到期与高优待办（共 ${focusItems.length} 项）</span>
          </div>
          ${focusHTML}
        </div>

        <div class="dash-card" id="dashPipelineCard">
          <div class="dash-card-hd">
            <h3>任务管线健康度</h3>
            <div class="dash-legend">
              <span class="dash-leg-item"><i class="dash-leg-swatch pipe-inbox"></i>待派发 ${pInbox}</span>
              <span class="dash-leg-item"><i class="dash-leg-swatch pipe-exec"></i>运行/排队 ${pExec}</span>
              <span class="dash-leg-item"><i class="dash-leg-swatch pipe-gate"></i>卡点/待验收 ${pGate}</span>
              <span class="dash-leg-item"><i class="dash-leg-swatch pipe-done"></i>近 ${stats.days} 天完成 ${pDone}</span>
            </div>
          </div>
          <div class="dash-pipe-bar" role="img" aria-label="任务管线分布条">
            ${pInbox ? `<div class="dash-pipe-seg is-inbox" style="width:${segPct(pInbox)}%" title="待派发 ${pInbox} 项"></div>` : ''}
            ${pExec ? `<div class="dash-pipe-seg is-exec" style="width:${segPct(pExec)}%" title="运行/排队 ${pExec} 项"></div>` : ''}
            ${pGate ? `<div class="dash-pipe-seg is-gate" style="width:${segPct(pGate)}%" title="卡点/待验收 ${pGate} 项"></div>` : ''}
            ${pDone ? `<div class="dash-pipe-seg is-done" style="width:${segPct(pDone)}%" title="近 ${stats.days} 天完成 ${pDone} 项"></div>` : ''}
          </div>
          <div class="dash-health-metrics">
            <div class="dash-hm-item"><span>平均待派滞留</span><strong>${esc(waitTxt)}</strong></div>
            <div class="dash-hm-item"><span>待回写来源</span><strong class="${wbCnt > 0 ? 'is-warn' : 'is-ok'}">${wbCnt} 项</strong></div>
            <div class="dash-hm-item"><span>近 ${stats.days} 天净清库存</span><strong class="${netCls ? 'is-' + netCls : ''}">${esc(netTxt)}</strong></div>
          </div>
        </div>

        <div class="dash-card">
          <div class="dash-card-hd">
            <h3>近 ${stats.days} 天任务趋势</h3>
            <div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap">
              <div class="dash-legend">
                <span class="dash-leg-item"><i class="dash-leg-swatch created"></i>新增</span>
                <span class="dash-leg-item"><i class="dash-leg-swatch done"></i>完成</span>
              </div>
              <span class="dash-chart-tip" id="dashChartTip">${esc(formatDashBarTip(latestPt))}</span>
            </div>
          </div>
          <div class="dash-chart-box">${buildDashboardDailyChart(daily)}</div>
        </div>

        <div class="dash-split-grid">
          <div class="dash-card" id="dashProjectsCard">
            <div class="dash-card-hd"><h3>项目 / 群聊负载 Top 6</h3><span style="font-size:11px;color:var(--text-3)">按未完成与总量排序</span></div>
            <div class="dash-stat-list">${projHTML}</div>
          </div>
          <div class="dash-card" id="dashRequestersCard">
            <div class="dash-card-hd"><h3>提出人负载 Top 6</h3><span style="font-size:11px;color:var(--text-3)">活跃及近 ${stats.days} 天任务</span></div>
            <div class="dash-stat-list">${reqHTML}</div>
          </div>
        </div>

        <div class="dash-split-grid">
          <div class="dash-card">
            <div class="dash-card-hd"><h3>来源分布</h3><span style="font-size:11px;color:var(--text-3)">共 ${(stats.bySource || []).length} 个来源</span></div>
            <div class="dash-stat-list">${srcHTML}</div>
          </div>
          <div class="dash-card">
            <div class="dash-card-hd"><h3>智能体工位效能</h3><span style="font-size:11px;color:var(--text-3)">按历史派发汇总</span></div>
            <div class="dash-stat-list">${stHTML}</div>
          </div>
        </div>

        <div class="dash-card">
          <div class="dash-card-hd"><h3>${feedTitle}</h3><span style="font-size:11px;color:var(--text-3)">点击任务可直接跳回详情</span></div>
          <div class="dash-feed-list">${feedHTML}</div>
        </div>
      </div>`;
    if (prevScroll > 0 && $('#dashWrap')) $('#dashWrap').scrollTop = prevScroll;
  }

  // Monochrome Architectural Hardware Line Diagrams for Workstation Dock
  function getRigSVG(id) {
    if (id === 'claude') return `<svg viewBox="0 0 220 92" fill="none"><line x1="20" y1="76" x2="200" y2="76" stroke="currentColor" stroke-opacity="0.22" stroke-width="1.2"/><rect x="42" y="18" width="96" height="48" rx="4" class="rig-fill"/><rect x="42" y="18" width="96" height="48" rx="4" class="rig-accent" stroke-width="1.3"/><path d="M84 66V75M72 75H108" stroke="currentColor" stroke-opacity="0.45" stroke-width="1.3"/><rect x="145" y="26" width="34" height="40" rx="4" class="rig-fill"/><rect x="145" y="26" width="34" height="40" rx="4" class="rig-accent" stroke-opacity="0.7" stroke-width="1.2"/><path d="M52 30H78M52 38H102M58 46H92M52 54H72" stroke="currentColor" stroke-opacity="0.6" stroke-width="2" stroke-linecap="round"/><rect x="78" y="51.5" width="5" height="5" fill="currentColor" fill-opacity="0.85"/></svg>`;
    if (id === 'codex') return `<svg viewBox="0 0 220 92" fill="none"><rect x="34" y="16" width="152" height="58" rx="7" class="rig-fill"/><rect x="34" y="16" width="152" height="58" rx="7" class="rig-accent" stroke-width="1.3"/><circle cx="76" cy="45" r="17" class="rig-accent" stroke-width="1.3" stroke-dasharray="6 4"/><circle cx="76" cy="45" r="7" fill="currentColor" fill-opacity="0.25"/><path d="M108 33L118 45L108 57" class="rig-accent" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/><line x1="126" y1="54" x2="164" y2="54" stroke="currentColor" stroke-opacity="0.65" stroke-width="2" stroke-linecap="round"/><line x1="126" y1="38" x2="154" y2="38" stroke="currentColor" stroke-opacity="0.35" stroke-width="1.6" stroke-linecap="round"/></svg>`;
    if (id === 'cursor') return `<svg viewBox="0 0 220 92" fill="none"><rect x="36" y="16" width="148" height="58" rx="6" class="rig-fill"/><rect x="36" y="16" width="148" height="58" rx="6" class="rig-accent" stroke-width="1.3"/><path d="M58 28L102 45L82 51L75 68L58 28Z" class="rig-accent" stroke-width="1.5" stroke-linejoin="round"/><line x1="114" y1="33" x2="166" y2="33" stroke="currentColor" stroke-opacity="0.55" stroke-width="1.8" stroke-linecap="round"/><line x1="114" y1="45" x2="156" y2="45" stroke="currentColor" stroke-opacity="0.4" stroke-width="1.8" stroke-linecap="round"/><line x1="114" y1="57" x2="146" y2="57" stroke="currentColor" stroke-opacity="0.28" stroke-width="1.8" stroke-linecap="round"/></svg>`;
    if (id === 'deepseek_harness') return `<svg viewBox="0 0 220 92" fill="none"><rect x="32" y="18" width="60" height="54" rx="6" class="rig-fill"/><rect x="32" y="18" width="60" height="54" rx="6" class="rig-accent" stroke-width="1.3"/><rect x="128" y="18" width="60" height="54" rx="6" class="rig-fill"/><rect x="128" y="18" width="60" height="54" rx="6" class="rig-accent" stroke-width="1.3"/><path d="M92 36H128M120 30L128 36L120 42" class="rig-accent" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/><path d="M128 54H92M100 48L92 54L100 60" stroke="currentColor" stroke-opacity="0.6" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/><circle cx="62" cy="45" r="10" stroke="currentColor" stroke-opacity="0.45" stroke-width="1.4"/><circle cx="158" cy="45" r="10" class="rig-accent" stroke-width="1.4"/></svg>`;
    if (String(id || '').startsWith('custom:')) return `<svg viewBox="0 0 220 92" fill="none"><polygon points="110,14 148,34 148,60 110,80 72,60 72,34" class="rig-fill"/><polygon points="110,14 148,34 148,60 110,80 72,60 72,34" class="rig-accent" stroke-width="1.4"/><circle cx="110" cy="47" r="11" class="rig-accent" stroke-width="1.4"/><circle cx="46" cy="47" r="7" stroke="currentColor" stroke-opacity="0.45" stroke-width="1.2"/><circle cx="174" cy="47" r="7" stroke="currentColor" stroke-opacity="0.45" stroke-width="1.2"/><line x1="53" y1="47" x2="72" y2="47" stroke="currentColor" stroke-opacity="0.4" stroke-width="1.3"/><line x1="148" y1="47" x2="167" y2="47" stroke="currentColor" stroke-opacity="0.4" stroke-width="1.3"/></svg>`;
    if (id === 'orca') return `<svg viewBox="0 0 220 92" fill="none"><path d="M26 46H194" stroke="currentColor" stroke-opacity="0.25" stroke-width="1.2"/><path d="M52 46C70 46 76 26 96 26H188" class="rig-accent" stroke-width="1.3"/><path d="M52 46C70 46 76 66 96 66H182" class="rig-accent" stroke-opacity="0.7" stroke-width="1.3"/><rect x="116" y="16" width="58" height="19" rx="4" class="rig-fill"/><rect x="116" y="16" width="58" height="19" rx="4" class="rig-accent" stroke-width="1.2"/><rect x="124" y="37" width="60" height="19" rx="4" class="rig-fill"/><rect x="124" y="37" width="60" height="19" rx="4" class="rig-accent" stroke-width="1.3"/><rect x="116" y="58" width="58" height="19" rx="4" class="rig-fill"/><rect x="116" y="58" width="58" height="19" rx="4" class="rig-accent" stroke-opacity="0.7" stroke-width="1.2"/><path d="M30 52C36 37 48 25 60 25C56 35 60 40 72 46C63 52 50 54 38 54L30 52Z" class="rig-fill"/><path d="M30 52C36 37 48 25 60 25C56 35 60 40 72 46C63 52 50 54 38 54L30 52Z" class="rig-accent" stroke-width="1.4" stroke-linejoin="round"/></svg>`;
    if (id === 'agy') return `<svg viewBox="0 0 220 92" fill="none"><rect x="38" y="16" width="120" height="58" rx="5" class="rig-fill"/><rect x="38" y="16" width="120" height="58" rx="5" class="rig-accent" stroke-width="1.3"/><line x1="38" y1="28" x2="158" y2="28" stroke="currentColor" stroke-opacity="0.28" stroke-width="1"/><rect x="46" y="35" width="44" height="30" rx="3" stroke="currentColor" stroke-opacity="0.35" stroke-width="1.1"/><rect x="96" y="35" width="52" height="13" rx="3" stroke="currentColor" stroke-opacity="0.5" stroke-width="1.1"/><circle cx="122" cy="41.5" r="7" class="rig-accent" stroke-dasharray="2.5 2.5" stroke-width="1.2"/><circle cx="122" cy="41.5" r="2" fill="currentColor"/><rect x="166" y="26" width="20" height="38" rx="4" class="rig-accent" stroke-opacity="0.65" stroke-width="1.2"/></svg>`;
    return `<svg viewBox="0 0 220 92" fill="none"><rect x="34" y="16" width="152" height="40" rx="5" class="rig-fill"/><rect x="34" y="16" width="152" height="40" rx="5" class="rig-accent" stroke-width="1.3"/><path d="M44 38H74L82 24L92 48L102 31L110 38H142L149 28L156 44L163 38H176" class="rig-accent" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/><path d="M66 56V68M110 56V68M154 56V68" stroke="currentColor" stroke-opacity="0.35" stroke-width="1.2"/><rect x="46" y="67" width="40" height="12" rx="6" class="rig-accent" stroke-width="1.1"/><rect x="90" y="67" width="40" height="12" rx="6" class="rig-accent" stroke-width="1.1"/><rect x="134" y="67" width="40" height="12" rx="6" class="rig-accent" stroke-width="1.1"/></svg>`;
  }

  // Unified AI engine selector builder shared by DingTalk triage, DingTalk reply polish settings, and reply modal
  function buildAIEngineOptionsHtml(cfg, stations, selectedVal, autoLabel) {
    const sel = String(selectedVal || '');
    const stList = Array.isArray(stations) ? stations : [];
    const probeMap = {};
    stList.forEach(s => { probeMap[s.id] = s; });
    const opts = [`<option value="" ${!sel ? 'selected' : ''}>${esc(autoLabel || '自动选择（优先已就绪自定义模型 / 本机 CLI）')}</option>`];

    const customAgents = Array.isArray(cfg?.customAgents) ? cfg.customAgents : [];
    const enabledCustoms = customAgents.filter(ca => ca && ca.enabled && ca.baseUrl && ca.model);
    if (enabledCustoms.length) {
      enabledCustoms.forEach(ca => {
        const val = 'custom:' + ca.id;
        opts.push(`<option value="${esc(val)}" ${sel === val ? 'selected' : ''}>自定义 · ${esc(ca.name || ca.model)} (${esc(ca.model)})</option>`);
      });
    }

    const builtIns = [
      ['claude', 'Claude Code'],
      ['codex', 'Codex'],
      ['cursor', 'Cursor'],
      ['deepseek_harness', 'DeepSeek Harness'],
      ['agy', 'Antigravity'],
    ];
    builtIns.forEach(([id, label]) => {
      const p = probeMap[id];
      const tag = p ? (p.ready ? '（在线）' : '（未就绪）') : '';
      opts.push(`<option value="${esc(id)}" ${sel === id ? 'selected' : ''}>${esc(label)}${tag}</option>`);
    });

    if (cfg?.polishBaseUrl || cfg?.hasPolishApiKey || sel === 'api') {
      opts.push(`<option value="api" ${sel === 'api' ? 'selected' : ''}>兼容旧版自定义 API${cfg?.polishModel ? ' (' + esc(cfg.polishModel) + ')' : ''}</option>`);
    }
    return opts.join('');
  }

  function openDockOverlay(dragIds, isPreview) {
    if (!ui.snap) return;
    closeFloatingPopovers();
    const isMulti = dragIds.length >= 2;
    const first = (ui.snap.tasks || []).find(x => x.id === dragIds[0]);
    const selTask = (ui.snap.tasks || []).find(x => x.id === ui.selectedId && x.st === 'inbox');
    const previewBatch = isPreview && ui.batchChecked.length >= 2;
    const previewCanClick = isPreview && (previewBatch || Boolean(selTask));
    const headTitle = isPreview
      ? (previewBatch ? `智能体工位坞 · 点击在线工位批量派发 ${ui.batchChecked.length} 项待办` : selTask ? `智能体工位坞 · 点击在线工位派发「${selTask.title}」` : `智能体工位坞 · 本地引擎就绪状态`)
      : isMulti
        ? `打包派发 ${dragIds.length} 项任务 → 拖入就绪工位选择合并或拆分`
        : `派发「${first?.title || ''}」→ 拖入就绪工位（松手后可补充说明再启动）`;

    const allStations = ui.snap.stations || [];
    const readyStations = allStations.filter(s => s.ready && s.showInDock !== false);
    const hiddenManualCnt = allStations.filter(s => s.ready && s.showInDock === false).length;
    const unreadyCnt = allStations.filter(s => !s.ready).length;
    const colsCount = Math.min(4, Math.max(1, readyStations.length));
    const baysHtml = readyStations.map((s, idx) => {
      const bayTasks = (ui.snap.tasks || []).filter(t => (t.st === 'running' || t.st === 'needs_me') && t.bay === s.id);
      const hasWarn = bayTasks.some(t => t.st === 'needs_me');
      const dotCls = hasWarn ? 'warn' : bayTasks.length ? 'run' : 'ok';
      const badgeTxt = hasWarn ? '卡点' : bayTasks.length ? `${bayTasks.length} 运行中` : '空闲';
      const curTask = bayTasks[0];
      const liveHtml = curTask
        ? `<div class="ws-live-box"><div class="ws-live-meta"><span>${esc(curTask.phase || '执行中')}</span><span>${fmt(curTask.sec)}</span></div><div class="ws-live-title">${esc(curTask.title)}</div></div>`
        : `<div class="ws-live-box"><div class="ws-live-meta"><span>空闲待命</span><span style="color:var(--ok)">立即可用</span></div><div class="ws-live-title" style="color:var(--text-3)">${esc(s.capabilityNote || s.effectivePath || '就绪可派发')}</div></div>`;

      const dropZone = isMulti
        ? `<div class="ws-drop-dual">
             <div class="ws-hatch" data-pod-bay="${esc(s.id)}" data-hatch="merge"><strong><span>合并一次做完</span><em>占 1 槽</em></strong><small>同会话按序执行 · 共享上下文</small></div>
             <div class="ws-hatch" data-pod-bay="${esc(s.id)}" data-hatch="split"><strong><span>拆成独立任务</span><em>并行/排队</em></strong><small>独立工作区 · 超槽自动排队</small></div>
           </div>`
        : `<div class="ws-drop-single">${isPreview ? (previewBatch ? `点击批量派发 ${ui.batchChecked.length} 项 →` : selTask ? `点击派发当前待办 →` : '拖入待办至此工位') : `松手进入 ${esc(s.name)} 补充确认`}</div>`;

      const clickable = previewCanClick;
      const numLabel = idx + 1 < 10 ? `0${idx + 1}` : `${idx + 1}`;
      return `
        <div class="ws-bay ${clickable ? 'is-clickable' : ''}" data-launch-pod="${esc(s.id)}" data-ready="1" ${clickable ? `data-dock-pick="${esc(s.id)}"` : ''} style="--stagger:${idx * 24}ms">
          <div class="ws-bay-top"><span>${numLabel}${s.isCustom ? ' · 自定义' : ''}</span><span class="ws-bay-st"><i class="s-dot ${dotCls}"></i>${badgeTxt}</span></div>
          <div class="ws-rig">${getRigSVG(s.id)}</div>
          <div>
            <div class="ws-name-line"><strong>${esc(s.name)}</strong><span>${esc(s.ver || '-')}</span></div>
            <div class="ws-desc">${esc(s.role || '')}</div>
          </div>
          ${liveHtml}
          ${dropZone}
        </div>`;
    }).join('');

    const bodyHtml = readyStations.length
      ? `<div class="dock-grid cols-${colsCount}">${baysHtml}</div>`
      : `<div class="dock-empty">
           <div class="dock-empty-title">${hiddenManualCnt > 0 ? '所有在线工位均已设为隐藏' : '当前未检测到已开启的智能体工位'}</div>
           <div class="dock-empty-sub">${isPreview ? '在工位设置中安装 Claude Code / Codex / Cursor / DeepSeek Harness / Orca / Antigravity / T3 Code，或新建自定义智能体。' : '松手取消拖拽后，可在左侧设置 → 工位管理中开启要在工位坞显示的智能体。'}</div>
           ${isPreview ? '<button class="btn primary" type="button" data-open-stab="stations">前往工位设置管理</button>' : ''}
         </div>`;

    const hintParts = [];
    if (hiddenManualCnt > 0) hintParts.push(`已隐藏 ${hiddenManualCnt} 个在线工位`);
    if (unreadyCnt > 0) hintParts.push(`${unreadyCnt} 个未就绪`);
    const hiddenHint = hintParts.length
      ? ` · ${hintParts.join('，')} <button class="link-inline-btn" type="button" data-open-stab="stations">去设置管理</button>`
      : '';

    const appendTargets = !isPreview
      ? (ui.snap.tasks || []).filter(t => isAppendableTask(t) && !dragIds.includes(t.id)).slice(0, 6)
      : [];
    const appendStripHtml = appendTargets.length ? `
      <div class="dock-append-strip">
        <span class="dock-append-lbl">＋ 或并入进行中会话</span>
        <div class="dock-append-pills">
          ${appendTargets.map(at => {
            const dotCls = at.st === 'needs_me' ? 'warn pulse' : at.st === 'paused' ? 'warn' : at.st === 'review' ? 'ok' : at.st === 'running' ? 'run pulse' : 'muted';
            const subCnt = Array.isArray(at.subtasks) ? at.subtasks.length : 0;
            return `<div class="dock-append-pill" data-dock-append="${esc(at.id)}" data-append-title="${esc(at.title)}">
              <i class="s-dot ${dotCls}" style="flex-shrink:0"></i>
              <span class="dap-title" title="${esc(at.title)}">${esc(at.title)}</span>
              <span class="dap-meta">${esc(at.bayName || ST_LBL[at.st] || at.st)}${subCnt ? ` · ${subCnt}项` : ''}</span>
            </div>`;
          }).join('')}
        </div>
      </div>` : '';

    const ov = $('#dockOverlay');
    ov.innerHTML = `
      <div class="dock-sheet cols-${readyStations.length ? colsCount : 2}">
        <div class="dock-hd">
          <div class="dock-hd-l"><i class="s-dot ${isPreview ? 'ok' : 'run pulse'}"></i><span>${esc(headTitle)}</span></div>
          <div class="dock-hd-r">
            <span id="dockLiveTarget" style="color:var(--accent-text, var(--accent));font-weight:600"></span>
            <span>全局槽位 ${ui.snap.usedSlots}/${ui.snap.maxSlots}</span>
            ${isPreview ? `<button class="icon-btn" id="btnCloseDockPreview">✕</button>` : ''}
          </div>
        </div>
        ${appendStripHtml}
        ${bodyHtml}
        <div class="dock-ft">
          <span>选择或拖入任意就绪工位后不会直接开始，一律先弹出「派发前补充信息」确认${hiddenHint}</span>
          <span>${isPreview ? '点击空白处或按 Esc 关闭' : '拖回左侧栏可追加到进行中任务 · 按 Esc 取消'}</span>
        </div>
      </div>`;
    ov.classList.add('open');
    document.body.classList.add('has-open-dock');
    ov.setAttribute('aria-hidden', 'false');
    if (isPreview) ui._lastDockOverlaySig = computeDockOverlaySig();
  }

  function closeDockOverlay() {
    ui.dockPreviewOpen = false;
    ui._lastDockOverlaySig = '';
    $('#dockOverlay').classList.remove('open');
    document.body.classList.remove('has-open-dock');
    $('#dockOverlay').setAttribute('aria-hidden', 'true');
  }

  function getCustomAgentByStationId(stationId) {
    if (!String(stationId || '').startsWith('custom:')) return null;
    const cid = String(stationId).slice('custom:'.length);
    return (ui.snap?.settings?.customAgents || []).find(x => x.id === cid) || null;
  }

  function applyStationDefaultsToDispatch(stationId, taskFallback) {
    const ov = (ui.snap?.settings?.stationOverrides || {})[stationId] || {};
    const ca = getCustomAgentByStationId(stationId);
    const st = (ui.snap?.stations || []).find(s => s.id === stationId) || {};
    const dl = $('#pfModelList');
    if (dl) dl.innerHTML = (st.availableModels || []).map(m => `<option value="${esc(m)}"></option>`).join('');
    const modeSel = $('#pfMode');
    if (modeSel) modeSel.value = taskFallback?.mode || ov.defaultMode || ca?.defaultMode || 'autonomous_local';
    const modelInp = $('#pfModel');
    if (modelInp) modelInp.value = taskFallback?.model || ov.defaultModel || '';
    const effortSel = $('#pfEffort');
    if (effortSel) effortSel.value = taskFallback?.effort || ov.defaultEffort || '';
    const sbSel = $('#pfSandbox');
    if (sbSel) sbSel.value = taskFallback?.sandbox || ov.defaultSandbox || '';
  }

  const DEFAULT_PROMPT_TEMPLATES = [
    { label: '先给方案再改', text: '先输出根因分析与改动方案，确认后再改代码。' },
    { label: '改完跑单测', text: '改完跑通相关单元测试并附结果。' },
    { label: '仅排查不改码', text: '仅做排查定位，不要修改任何代码。' },
  ];

  function getPromptTemplates() {
    const list = ui.snap?.settings?.promptTemplates;
    return (Array.isArray(list) && list.length) ? list : DEFAULT_PROMPT_TEMPLATES;
  }

  function renderPromptTemplateChips() {
    const host = $('#pfTemplateChips');
    if (!host) return;
    const tpls = getPromptTemplates();
    host.innerHTML = [
      ...tpls.map((tpl, idx) => `<span class="qchip-wrap"><button type="button" class="qchip" data-qnote="${esc(tpl.text)}" title="${esc(tpl.text)}">+ ${esc(tpl.label)}</button><button type="button" class="qchip-del" data-del-tpl="${idx}" title="移除此快捷模板">×</button></span>`),
      `<button type="button" class="qchip is-add" id="btnOpenSaveTpl" title="将常用指令保存为快捷模板">+ 存为模板</button>`
    ].join('');
  }

  async function quickDispatchWithDefaults(taskId) {
    if (!ui.snap || ui.dispatchSubmitting) return;
    const t = (ui.snap.tasks || []).find(x => x.id === taskId);
    if (!t || t.st !== 'inbox') { toast('仅待派发任务支持一键直跑'); return; }
    const stations = ui.snap.stations || [];
    const lastBay = localStorage.getItem('starhelm_last_bay') || '';
    const st = stations.find(s => s.id === lastBay && s.ready)
      || stations.find(s => s.id === t.bay && s.ready)
      || stations.find(s => s.ready && s.showInDock !== false)
      || stations.find(s => s.ready);
    if (!st) { toast('暂无在线的智能体工位，请先在设置中检查工位状态'); return; }
    const cfg = ui.snap.settings || {};
    const ov = cfg.stationOverrides?.[st.id] || {};
    const ca = getCustomAgentByStationId(st.id);
    const sameP = (a, b) => a && b && String(a).replace(/\\/g, '/').toLowerCase() === String(b).replace(/\\/g, '/').toLowerCase();
    const repos = cfg.repos || [];
    let repoPath = String(t.repoPath || '').trim();
    if (!repoPath) {
      const defWs = String(cfg.defaultWorkspace || '').trim();
      if (defWs === '__noncode__') {
        repoPath = '';
      } else if (defWs) {
        repoPath = defWs;
      } else {
        const hintStr = ((t.sourceProject || '') + ' ' + (t.title || '')).toLowerCase();
        const hit = repos.find(r => hintStr && (hintStr.includes(r.name.toLowerCase()) || r.name.toLowerCase().includes(hintStr.trim())));
        if (hit) repoPath = hit.path;
        else if ((t.isCodeTask || t.source === 'yunxiao') && repos.length) repoPath = repos[0].path;
      }
    }
    const repoEntry = repos.find(r => sameP(r.path, repoPath));
    const isCode = Boolean(repoPath && repoEntry?.isGit);
    ui.dispatchSubmitting = true;
    try {
      const res = await callBackend('dispatch', {
        taskIds: [t.id],
        stationId: st.id,
        strategy: 'single',
        repoPath,
        isCodeTask: isCode,
        mode: ov.defaultMode || ca?.defaultMode || 'autonomous_local',
        model: (ov.defaultModel || '').trim(),
        effort: (ov.defaultEffort || '').trim(),
        sandbox: (ov.defaultSandbox || '').trim(),
        extraNotes: '',
      });
      localStorage.setItem('starhelm_last_bay', st.id);
      if (res?.task?.id) ui.selectedId = res.task.id;
      if (res?.snapshot) setSnapshot(res.snapshot);
      activatePanel('tasks');
      toast(`已按默认配置一键直跑 → ${st.name}`);
    } catch (err) {
      toast('一键直跑失败：' + (err?.message || err));
    } finally {
      ui.dispatchSubmitting = false;
    }
  }

  // Unified Dispatch Preflight Modal
  function openDispatchModal(ids, bayId, presetStrategy) {
    const uniq = [...new Set(ids || [])];
    const valid = uniq.filter(id => (ui.snap?.tasks || []).some(t => t.id === id && (t.st === 'inbox' || t.st === 'failed' || t.st === 'cancelled' || t.st === 'paused')));
    if (!valid.length) return;
    const firstTask = (ui.snap.tasks || []).find(t => t.id === valid[0]);
    const lastBay = localStorage.getItem('starhelm_last_bay') || '';
    const preferredBay = bayId || firstTask?.bay || lastBay || 'claude';
    const readyStation = (ui.snap.stations || []).find(s => s.id === preferredBay && s.ready)
      || (ui.snap.stations || []).find(s => s.ready && s.showInDock !== false)
      || (ui.snap.stations || []).find(s => s.ready)
      || (ui.snap.stations || [])[0];
    ui.pfOrder = [...valid];
    ui.pfBay = readyStation ? readyStation.id : 'claude';
    if (presetStrategy === 'merge' || presetStrategy === 'split') ui.pfStrategy = presetStrategy;
    $('#pfNote').value = '';
    if ($('#pfAddTplRow')) $('#pfAddTplRow').style.display = 'none';
    // Reset repo & runtime params on each fresh open so previous task's choices never leak across stations!
    const repoSel = $('#pfRepo');
    if (repoSel) repoSel.value = '';
    applyStationDefaultsToDispatch(ui.pfBay, firstTask?.bay === ui.pfBay ? firstTask : null);
    renderPromptTemplateChips();
    renderDispatchModal(firstTask?.repoPath || '');
    openModalLayer($('#dispatchModal'));
    setTimeout(() => $('#pfNote')?.focus(), 50);
  }

  function renderDispatchModal(forceRepoVal) {
    if (!ui.snap) return;
    const stations = ui.snap.stations || [];
    const readyStations = stations.filter(s => s.ready);
    const visibleStations = readyStations.length ? readyStations : stations;
    let st = visibleStations.find(s => s.id === ui.pfBay) || visibleStations[0] || { id: 'claude', name: 'Claude Code', ready: false };
    if (st.id && st.id !== ui.pfBay) {
      ui.pfBay = st.id;
      applyStationDefaultsToDispatch(ui.pfBay, null);
    }
    const isDesktopBay = st.id === 'orca' || st.id === 't3code';
    const dl = $('#pfModelList');
    const availModels = st.availableModels || [];
    if (dl) dl.innerHTML = availModels.map(m => `<option value="${esc(m)}"></option>`).join('');
    const pfModel = $('#pfModel');
    if (pfModel) {
      pfModel.placeholder = st.id === 't3code'
        ? (availModels.length ? `已发现 ${availModels.length} 个 T3 模型 · 留空跟随项目默认` : '留空跟随 T3 Code 项目默认模型')
        : st.id === 'orca'
          ? '留空跟随 Orca 默认代理模型（如 claude / antigravity）'
          : st.id === 'codex'
            ? '留空跟随 Codex 默认模型（如 gpt-5.4 / o3）'
            : st.id === 'cursor'
              ? '留空跟随 Cursor 默认模型（如 auto / claude-4-sonnet）'
              : st.id === 'deepseek_harness'
                ? '留空跟随 dsh 配置（如 deepseek-chat / deepseek-reasoner）'
                : st.isCustom
                  ? `默认：${availModels[0] || '自定义模型'}`
                  : '例如：opus / sonnet / gemini-4-neon-high';
    }
    const pfMode = $('#pfMode');
    const pfSandbox = $('#pfSandbox');
    if (pfMode) {
      pfMode.disabled = isDesktopBay;
      pfMode.style.opacity = isDesktopBay ? '0.55' : '';
      pfMode.title = isDesktopBay ? 'Orca / T3 Code 桌面端由原生应用管理审批策略' : '';
    }
    if (pfSandbox) {
      pfSandbox.disabled = isDesktopBay;
      pfSandbox.style.opacity = isDesktopBay ? '0.55' : '';
      pfSandbox.title = isDesktopBay ? 'Orca / T3 Code 桌面端由原生应用管理沙箱策略' : '';
    }
    const effHint = $('#pfEffortHint');
    if (effHint) {
      effHint.textContent = isDesktopBay ? '（指定模型时一并生效）' : '';
    }
    const isMulti = ui.pfOrder.length >= 2;
    $('#pfTitle').textContent = isMulti ? `批量派发 ${ui.pfOrder.length} 项任务 → ${st.name}` : `派发前补充信息 → ${st.name}`;
    $('#pfBayPills').innerHTML = visibleStations.map(s => `<button class="pf-bay ${s.id === st.id ? 'active' : ''}" data-pf-bay="${esc(s.id)}" ${s.ready ? '' : 'disabled title="' + esc(s.reason || '未就绪') + '"'}>${esc(s.name)}</button>`).join('');

    const firstTask = (ui.snap.tasks || []).find(t => t.id === ui.pfOrder[0]);
    const defWs = String(ui.snap.settings?.defaultWorkspace || '').trim();
    const samePath = (a, b) => a && b && String(a).replace(/\\/g, '/').toLowerCase() === String(b).replace(/\\/g, '/').toLowerCase();
    const hintStr = ((firstTask?.sourceProject || '') + ' ' + (firstTask?.title || '')).toLowerCase();
    const rawRepos = [...(ui.snap.settings?.repos || [])];
    if (defWs && defWs !== '__noncode__' && !rawRepos.some(r => samePath(r.path, defWs))) {
      rawRepos.unshift({ name: defWs.split(/[\\/]/).filter(Boolean).pop() || defWs, path: defWs, isGit: false });
    }
    const repos = rawRepos.sort((a, b) => {
      const aDef = samePath(a.path, defWs) ? 1 : 0;
      const bDef = samePath(b.path, defWs) ? 1 : 0;
      if (aDef !== bDef) return bDef - aDef;
      const aMatch = hintStr && (hintStr.includes(a.name.toLowerCase()) || a.name.toLowerCase().includes(hintStr.trim())) ? 1 : 0;
      const bMatch = hintStr && (hintStr.includes(b.name.toLowerCase()) || b.name.toLowerCase().includes(hintStr.trim())) ? 1 : 0;
      return bMatch - aMatch;
    });
    const repoSel = $('#pfRepo');
    const prevVal = forceRepoVal || repoSel.value;
    repoSel.innerHTML = [
      ...repos.map(r => {
        const isDef = samePath(r.path, defWs);
        return `<option value="${esc(r.path)}" data-git="${r.isGit ? '1' : '0'}">${isDef ? '★ 默认 · ' : ''}${esc(r.name)} (${esc(r.path)}) · ${r.isGit ? 'Git worktree 隔离' : '工作目录'}</option>`;
      }),
      `<option value="__noncode__" data-git="0">${defWs === '__noncode__' ? '★ 默认 · ' : ''}非代码任务 · 自动创建独立任务工作目录</option>`
    ].join('');
    if (prevVal && [...repoSel.options].some(o => o.value === prevVal)) repoSel.value = prevVal;
    else if (defWs && [...repoSel.options].some(o => samePath(o.value, defWs))) {
      const hit = [...repoSel.options].find(o => samePath(o.value, defWs));
      if (hit) repoSel.value = hit.value;
    } else if (firstTask && !firstTask.isCodeTask && firstTask.source !== 'yunxiao') repoSel.value = '__noncode__';
    syncPfDefaultRepoBtn();

    const confirmBtn = $('#confirmDispatch');
    confirmBtn.disabled = !st.ready || ui.dispatchSubmitting;
    if (isMulti) {
      $('#pfSingleHost').style.display = 'none';
      $('#pfMultiHost').style.display = 'flex';
      $('#pfStratRow').querySelectorAll('.strat-opt').forEach(b => b.classList.toggle('selected', b.dataset.bstrat === ui.pfStrategy));
      $('#pfOrderList').innerHTML = ui.pfOrder.map((id, i) => {
        const t = ui.snap.tasks.find(x => x.id === id);
        return `<div class="ord-item"><span style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis">${i + 1}. ${esc(t?.title || id)}</span><div style="display:flex;gap:3px"><button data-ou="${i}" ${i === 0 ? 'disabled' : ''}>↑</button><button data-od="${i}" ${i === ui.pfOrder.length - 1 ? 'disabled' : ''}>↓</button><button data-or="${i}">×</button></div></div>`;
      }).join('');
      confirmBtn.textContent = !st.ready ? `${st.name} 未就绪` : (ui.pfStrategy === 'merge' ? `合并启动 ${st.name}（占 1 槽）→` : `拆成 ${ui.pfOrder.length} 项启动 →`);
    } else {
      $('#pfMultiHost').style.display = 'none';
      $('#pfSingleHost').style.display = 'block';
      const metaParts = [];
      if (firstTask?.sourceProject) metaParts.push(`项目：${firstTask.sourceProject}`);
      if (firstTask?.sourceStatus) metaParts.push(`状态：${formatSourceStatus(firstTask.sourceStatus, firstTask)}`);
      if (firstTask?.sourceRequester) metaParts.push(`提出人：${firstTask.sourceRequester}`);
      if (firstTask?.sourceAssignee) metaParts.push(`处理人：${firstTask.sourceAssignee}`);
      if (firstTask?.sourceCreatedAt) metaParts.push(`时间：${firstTask.sourceCreatedAt}`);
      const descMd = firstTask?.description || (firstTask?.fields?.map(f => `**${f.k}**：${f.v}`).join('\n') || '');
      $('#pfSingleHost').innerHTML = firstTask
        ? `<div class="pf-brief">
             <div class="pf-brief-top"><span>${esc(firstTask.srcLbl)}${metaParts.length ? ' · ' + esc(metaParts.join(' · ')) : ''}</span><span>${esc(firstTask.due || '')}</span></div>
             <div class="pf-brief-t">${esc(firstTask.title)}</div>
             ${descMd ? `<div class="pf-brief-c">${renderMarkdown(descMd, firstTask.id)}</div>` : ''}
           </div>`
        : '';
      hydrateInlineImages($('#pfSingleHost') || document);
      confirmBtn.textContent = !st.ready ? `${st.name} 未就绪` : `确认并启动 ${st.name} →`;
    }
    const allAtts = [];
    for (const tid of ui.pfOrder) {
      const tk = (ui.snap.tasks || []).find(x => x.id === tid);
      (tk?.attachments || []).forEach(a => allAtts.push({ att: a, taskId: tid }));
    }
    $('#pfAttachList').innerHTML = allAtts.map(({ att: a, taskId }) => {
      const isImg = isImageAttachment(a);
      const cachedThumb = isImg ? safeImgSrc(ui.attThumbCache[a.id] || '') : '';
      const thumbHtml = isImg
        ? (cachedThumb
            ? `<img class="att-pill-thumb" src="${esc(cachedThumb)}" data-lb-src="${esc(cachedThumb)}" data-lb-title="${esc(a.name)}" alt="${esc(a.name)}" />`
            : `<img class="att-pill-thumb" data-pf-att-thumb="${esc(a.id)}" data-pf-att-task="${esc(taskId)}" data-pf-att-name="${esc(a.name)}" alt="" style="display:none" />`)
        : '';
      const nameHtml = isImg
        ? `<button type="button" class="att-pill-name" data-preview-att="${esc(a.id)}" data-preview-task="${esc(taskId)}" data-preview-path="${esc(a.storedPath || '')}" title="${esc(a.name)}（点击预览）">${thumbHtml ? '' : '🖼 '}${esc(a.name)}</button>`
        : `<button type="button" class="att-pill-name" data-open-local-file="${esc(a.storedPath || '')}" title="${esc(a.name)}（点击打开）">📎 ${esc(a.name)}</button>`;
      return `<span class="att-pill${isImg ? ' is-img-pill' : ''}">${thumbHtml}${nameHtml}<button type="button" class="att-pill-rm" data-rm-att="${esc(a.id)}" data-rm-att-task="${esc(taskId)}" title="移除该附件">✕</button></span>`;
    }).join('');
    $('#pfAttachList')?.querySelectorAll('img[data-pf-att-thumb]').forEach(img => {
      const attId = img.dataset.pfAttThumb;
      const tid = img.dataset.pfAttTask;
      const attName = img.dataset.pfAttName || '图片预览';
      if (!attId || !tid) return;
      callBackend('readAttachmentPreview', { taskId: tid, attachmentId: attId }).then(res => {
        const u = safeImgSrc(res?.dataUrl || '');
        if (!u) return;
        ui.attThumbCache[attId] = u;
        if (img.isConnected) {
          img.src = u;
          img.dataset.lbSrc = u;
          img.dataset.lbTitle = attName;
          img.style.display = '';
        }
      }).catch(() => {});
    });
    ui._lastDispatchModalSig = computeDispatchModalSig();
  }

  function syncPfDefaultRepoBtn() {
    const btn = $('#btnSetDefaultRepoInPf');
    const sel = $('#pfRepo');
    if (!btn || !sel) return;
    const defWs = String(ui.snap?.settings?.defaultWorkspace || '').trim().replace(/\\/g, '/').toLowerCase();
    const curVal = String(sel.value || '').trim().replace(/\\/g, '/').toLowerCase();
    const isAlready = Boolean(defWs && curVal && defWs === curVal);
    btn.textContent = isAlready ? '★ 已是默认' : '设为默认';
    btn.disabled = isAlready;
  }

  async function submitDispatch() {
    if (ui.dispatchSubmitting || !ui.pfOrder.length) return;
    const stations = ui.snap?.stations || [];
    const st = stations.find(s => s.id === ui.pfBay);
    if (!st || !st.ready) { toast('所选智能体工位当前未就绪，无法派发'); return; }
    const repoSel = $('#pfRepo');
    const repoVal = repoSel.value;
    const selOpt = repoSel.options[repoSel.selectedIndex];
    const isCode = repoVal !== '__noncode__' && selOpt?.dataset.git !== '0';
    const dispatchedIds = [...ui.pfOrder];
    const stationName = st.name || ui.pfBay;
    const req = {
      taskIds: dispatchedIds,
      stationId: ui.pfBay,
      strategy: dispatchedIds.length >= 2 ? ui.pfStrategy : 'single',
      repoPath: repoVal === '__noncode__' ? '' : repoVal,
      isCodeTask: isCode,
      mode: $('#pfMode')?.value || 'autonomous_local',
      model: ($('#pfModel')?.value || '').trim(),
      effort: ($('#pfEffort')?.value || '').trim(),
      sandbox: ($('#pfSandbox')?.value || '').trim(),
      extraNotes: ($('#pfNote').value || '').trim(),
    };
    const btn = $('#confirmDispatch');
    ui.dispatchSubmitting = true;
    if (btn) { btn.disabled = true; btn.textContent = '派发启动中...'; }
    try {
      const res = await callBackend('dispatch', req);
      localStorage.setItem('starhelm_last_bay', ui.pfBay);
      closeTermSlashMenu();
      closeModalLayer($('#dispatchModal'));
      dispatchedIds.forEach(did => { delete ui.drafts['wb:' + did]; delete ui.drafts['livecfg:' + did]; });
      ui.batchChecked = ui.batchChecked.filter(id => !dispatchedIds.includes(id));
      if (res?.task?.id) ui.selectedId = res.task.id;
      if (res?.snapshot) setSnapshot(res.snapshot);
      toast(`已派发至 ${stationName}，开始实时追踪`);
    } catch (err) {
      toast('派发失败：' + (err?.message || err));
    } finally {
      ui.dispatchSubmitting = false;
      if ($('#dispatchModal')?.classList.contains('open')) renderDispatchModal();
    }
  }

  // Two-Pane Centered Desktop Settings Modal (Left Nav + Right Detail Pane)
  function openSettingsModal(tab) {
    if (!ui.snap?.settings) {
      toast('正在初始化配置，请稍候...');
      return;
    }
    if (ui.dockPreviewOpen || $('#dockOverlay')?.classList.contains('open')) closeDockOverlay();
    if (tab) ui.settingsTab = tab;
    ui.settingsDraft = JSON.parse(JSON.stringify(ui.snap.settings));
    openModalLayer($('#settingsModal'));
    renderSettingsModal();
    setTimeout(() => $('#settingsModal')?.querySelector('.s-nav-item.active, button:not(:disabled), input:not(:disabled)')?.focus(), 40);
  }

  function closeSettingsModal() {
    closeModalLayer($('#settingsModal'));
    ui.settingsDraft = null;
  }

  function captureActiveSettingsTab() {
    if (!ui.settingsDraft) ui.settingsDraft = JSON.parse(JSON.stringify(ui.snap.settings));
    const d = ui.settingsDraft;
    // Dida365 tab fields
    if ($('#setDidaEp')) d.didaEndpoint = $('#setDidaEp').value.trim();
    if ($('#setDidaTok')) { const v = $('#setDidaTok').value.trim(); if (v) d.didaToken = v; }
    if ($('#setDidaHdr')) { const v = $('#setDidaHdr').value.trim(); if (v) d.didaMcpHeaders = v; }
    if ($('#setInclDida')) d.didaIncludeLists = $('#setInclDida').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setExclDida')) d.excludedDidaLists = $('#setExclDida').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setDidaTags')) d.didaTags = $('#setDidaTags').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setDidaTime')) d.didaTimeRange = $('#setDidaTime').value;
    if ($('#setDidaStart')) d.didaStartDate = $('#setDidaStart').value.trim();
    if ($('#setDidaEnd')) d.didaEndDate = $('#setDidaEnd').value.trim();
    if ($('#setDidaFreq')) d.didaSyncIntervalSec = Number($('#setDidaFreq').value);
    // Yunxiao tab fields
    if ($('#setYxEp')) d.yunxiaoEndpoint = $('#setYxEp').value.trim();
    if ($('#setYxTok')) { const v = $('#setYxTok').value.trim(); if (v) d.yunxiaoToken = v; }
    if ($('#setYxOrg')) d.yunxiaoOrgId = $('#setYxOrg').value.trim();
    if ($('#setInclYx')) d.includedYunxiaoProjects = $('#setInclYx').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setYxScope')) d.yunxiaoScope = $('#setYxScope').value;
    if ($('#setYxTime')) d.yunxiaoTimeRange = $('#setYxTime').value;
    if ($('#setYxStart')) d.yunxiaoStartDate = $('#setYxStart').value.trim();
    if ($('#setYxEnd')) d.yunxiaoEndDate = $('#setYxEnd').value.trim();
    if ($('#setYxStatus')) d.yunxiaoStatusScope = $('#setYxStatus').value;
    if ($('#setYxPrio')) d.yunxiaoPriorities = $('#setYxPrio').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setYxPerPage')) d.yunxiaoPerPage = Math.max(1, Math.min(200, Number($('#setYxPerPage').value) || 100));
    if ($('#setYxOrder')) d.yunxiaoOrderBy = $('#setYxOrder').value;
    if ($('#setYxFreq')) d.yunxiaoSyncIntervalSec = Number($('#setYxFreq').value);
    // DingTalk tab fields
    if ($('#setDtStart')) d.dingTalkStartTime = $('#setDtStart').value.trim() || '09:00';
    if ($('#setDtEnd')) d.dingTalkEndTime = $('#setDtEnd').value.trim() || '22:00';
    if ($('#setDtAgent')) d.dingTalkAgentStation = $('#setDtAgent').value;
    if ($('#setPolishAgent')) d.polishAgentStation = $('#setPolishAgent').value;
    if ($('#setDtFallbackMin')) d.dingTalkFallbackMin = Math.max(0, Math.min(120, Number($('#setDtFallbackMin').value) || 0));
    if ($('#setDtAtMeDeb')) d.dingTalkAtMeDebounceSec = Math.max(0, Math.min(120, Number($('#setDtAtMeDeb').value) || 0));
    if ($('#setDtMsgDeb')) d.dingTalkMsgDebounceSec = Math.max(0, Math.min(180, Number($('#setDtMsgDeb').value) || 0));
    if ($('#setDtWatchGroups')) d.dingTalkWatchGroups = $('#setDtWatchGroups').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setDtSelfAliases')) d.dingTalkSelfAliases = $('#setDtSelfAliases').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setDtSelfOpenId')) d.dingTalkSelfOpenId = $('#setDtSelfOpenId').value.trim();
    if ($('#setDtIgnoreGroups')) d.dingTalkIgnoreGroups = $('#setDtIgnoreGroups').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setDtIgnoreUsers')) d.dingTalkIgnoreUsers = $('#setDtIgnoreUsers').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setDtIgnoreKws')) d.dingTalkIgnoreKeywords = $('#setDtIgnoreKws').value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    if ($('#setDtEp')) d.dingTalkMcpEndpoint = $('#setDtEp').value.trim();
    if ($('#setDtTok')) { const v = $('#setDtTok').value.trim(); if (v) d.dingTalkToken = v; }
    if ($('#setDtAppKey')) d.dingTalkAppKey = $('#setDtAppKey').value.trim();
    if ($('#setDtAppSec')) { const v = $('#setDtAppSec').value.trim(); if (v) d.dingTalkAppSecret = v; }
    if ($('#setDwsPath')) d.dwsPath = $('#setDwsPath').value.trim();
    if ($('#setPolishBase')) d.polishBaseUrl = $('#setPolishBase').value.trim();
    if ($('#setPolishModel')) d.polishModel = $('#setPolishModel').value.trim();
    if ($('#setPolishKey')) { const v = $('#setPolishKey').value.trim(); if (v) d.polishApiKey = v; }
    // System tab fields
    if ($('#setDefaultWs')) {
      const wsInp = $('#setDefaultWs');
      const v = wsInp.value.trim();
      d.defaultWorkspace = (!v && wsInp.dataset.noncode === '1') ? '__noncode__' : v;
    }
    if ($('#setMaxConc')) d.maxConcurrency = Math.max(1, Math.min(12, Number($('#setMaxConc').value) || 4));
    if ($('#setSyncMin')) d.syncIntervalMin = Math.max(1, Math.min(60, Number($('#setSyncMin').value) || 5));
    if ($('#setRetDays')) d.retentionDays = Math.max(1, Math.min(365, Number($('#setRetDays').value) || 30));
    if ($('#setAutoArchDays')) {
      const av = Number($('#setAutoArchDays').value);
      d.autoArchiveDays = Number.isFinite(av) ? (av < 0 ? -1 : Math.max(1, Math.min(365, Math.round(av)))) : 14;
    }
    if ($('#setIncomingToastSec')) {
      const v = Number($('#setIncomingToastSec').value);
      d.incomingToastSec = Number.isFinite(v) ? Math.max(0, Math.min(60, Math.round(v))) : 5;
    }
    if ($('#setSoundVol')) d.soundVolume = Math.max(0, Math.min(100, Number($('#setSoundVol').value) || 0));
    if ($('#setSoundIncoming')) d.soundIncoming = $('#setSoundIncoming').value;
    if ($('#setSoundCompleted')) d.soundCompleted = $('#setSoundCompleted').value;
    if ($('#setSoundAttention')) d.soundAttention = $('#setSoundAttention').value;
    if ($('#setDndStart')) d.dndStart = $('#setDndStart').value.trim() || '22:00';
    if ($('#setDndEnd')) d.dndEnd = $('#setDndEnd').value.trim() || '08:00';
    // Stations tab fields (built-in stations)
    document.querySelectorAll('[data-ov-path]').forEach(inp => {
      const sid = inp.dataset.ovPath;
      const prevOv = (d.stationOverrides || {})[sid] || {};
      const val = inp.value.trim();
      const argsEl = document.querySelector(`[data-ov-args="${CSS.escape(sid)}"]`);
      const portEl = document.querySelector(`[data-ov-port="${CSS.escape(sid)}"]`);
      const modelEl = document.querySelector(`[data-ov-model="${CSS.escape(sid)}"]`);
      const effortEl = document.querySelector(`[data-ov-effort="${CSS.escape(sid)}"]`);
      const modeEl = document.querySelector(`[data-ov-mode="${CSS.escape(sid)}"]`);
      const sbEl = document.querySelector(`[data-ov-sandbox="${CSS.escape(sid)}"]`);
      const lmEl = document.querySelector(`[data-ov-launch-mode="${CSS.escape(sid)}"]`);
      const profEl = document.querySelector(`[data-ov-profile="${CSS.escape(sid)}"]`);
      const baseEl = document.querySelector(`[data-ov-baseurl="${CSS.escape(sid)}"]`);
      const keyEl = document.querySelector(`[data-ov-apikey="${CSS.escape(sid)}"]`);
      const dockEl = document.querySelector(`[data-ov-dock="${CSS.escape(sid)}"]`);
      const cArgs = argsEl ? argsEl.value.trim() : '';
      const cPort = portEl ? (Number(portEl.value) || 0) : 0;
      const dModel = modelEl ? modelEl.value.trim() : '';
      const dEffort = effortEl ? effortEl.value.trim() : '';
      const dMode = modeEl ? modeEl.value.trim() : '';
      const dSb = sbEl ? sbEl.value.trim() : '';
      const launchMode = lmEl ? lmEl.value.trim() : (prevOv.launchMode || '');
      const profile = profEl ? profEl.value.trim() : (prevOv.profile || '');
      const baseUrl = baseEl ? baseEl.value.trim() : (prevOv.baseUrl || '');
      const apiKey = keyEl ? keyEl.value.trim() : '';
      const hasApiKey = Boolean(apiKey || prevOv.hasApiKey);
      const hiddenInDock = dockEl ? !dockEl.checked : Boolean(prevOv.hiddenInDock);
      d.stationOverrides = d.stationOverrides || {};
      if (val || cArgs || cPort > 0 || dModel || dEffort || dMode || dSb || launchMode || profile || baseUrl || hasApiKey || hiddenInDock) {
        d.stationOverrides[sid] = {
          stationId: sid,
          customPath: val,
          customArgs: cArgs,
          customPort: cPort,
          defaultModel: dModel,
          defaultEffort: dEffort,
          defaultMode: dMode,
          defaultSandbox: dSb,
          launchMode,
          profile,
          baseUrl,
          apiKey,
          hasApiKey,
          hiddenInDock,
          enabled: true,
        };
      } else {
        delete d.stationOverrides[sid];
      }
    });
    return d;
  }

  function renderSettingsModal() {
    if (!ui.snap) return;
    if (!ui.settingsDraft) ui.settingsDraft = JSON.parse(JSON.stringify(ui.snap.settings));
    const paneEl = $('#settingsPane');
    const prevTab = paneEl?.dataset.tab || '';
    const prevScroll = (paneEl && prevTab === ui.settingsTab) ? paneEl.scrollTop : 0;
    const cfg = ui.settingsDraft;
    const stations = ui.snap.stations || [];
    const sources = ui.snap.sources || [];
    const findSrc = id => sources.find(s => s.id === id) || { ready: false, detail: '', reason: '尚未检测' };
    const didaSrc = findSrc('dida365');
    const yxSrc = findSrc('yunxiao');
    const dtSrc = findSrc('dingtalk_t3');
    const readyStCnt = stations.filter(s => s.ready).length;

    const NAV_ICONS = {
      dida: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="18" height="18" rx="4"/><path d="m8.5 12.2 2.4 2.4 4.8-5"/></svg>',
      yunxiao: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2 3 7l9 5 9-5-9-5Z"/><path d="m3 12 9 5 9-5"/><path d="m3 17 9 5 9-5"/></svg>',
      dingtalk: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a8.5 8.5 0 0 1-12.4 7.5L3 21l1.5-5.6A8.5 8.5 0 1 1 21 12Z"/><path d="M9.5 11.5h5M9.5 14.5h3.5"/></svg>',
      stations: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="m9 10 2.5 2L9 14"/><path d="M13 14h2.5"/></svg>',
      projects: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7Z"/></svg>',
      appearance: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 3a4.5 4.5 0 0 0 0 9 2.5 2.5 0 0 1 0 5"/><circle cx="8.5" cy="9.5" r="1" fill="currentColor" stroke="none"/><circle cx="15.5" cy="9.5" r="1" fill="currentColor" stroke="none"/></svg>',
      system: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><line x1="4" y1="7" x2="20" y2="7"/><line x1="4" y1="12" x2="20" y2="12"/><line x1="4" y1="17" x2="20" y2="17"/><circle cx="9" cy="7" r="2" fill="var(--surf-elev-solid)"/><circle cx="15" cy="12" r="2" fill="var(--surf-elev-solid)"/><circle cx="10" cy="17" r="2" fill="var(--surf-elev-solid)"/></svg>',
      about: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 16v-4"/><circle cx="12" cy="8.5" r="0.8" fill="currentColor" stroke="none"/></svg>',
    };
    const navItem = (id, label, badgeHtml) => `
      <button class="s-nav-item ${ui.settingsTab === id ? 'active' : ''}" data-stab="${id}">
        <span class="s-nav-l"><span class="s-nav-ico" aria-hidden="true">${NAV_ICONS[id] || ''}</span><span class="s-nav-txt">${label}</span></span>
        ${badgeHtml || ''}
      </button>`;

    const statusBadge = (ok, okTxt, errTxt) =>
      `<span class="s-nav-badge ${ok ? 'is-ok' : 'is-err'}"><i class="s-dot ${ok ? 'ok' : 'err'}"></i>${ok ? okTxt : errTxt}</span>`;
    const repoCnt = (cfg.repos || []).length;

    $('#settingsNav').innerHTML = `
      <div class="s-nav-group">来源与凭据</div>
      ${navItem('dida', '滴答清单', statusBadge(didaSrc.ready, '在线', '待授权'))}
      ${navItem('yunxiao', '云效', statusBadge(yxSrc.ready, '在线', '异常'))}
      ${navItem('dingtalk', '钉钉', statusBadge(dtSrc.ready, '正常', '未就绪'))}
      <div class="s-nav-group">工位与桌面</div>
      ${navItem('stations', '智能体工位', `<span class="s-nav-badge is-mono">${readyStCnt}/${stations.length}</span>`)}
      ${navItem('projects', '项目', repoCnt ? `<span class="s-nav-badge is-mono">${repoCnt}</span>` : '')}
      ${navItem('appearance', '外观与主题', '')}
      ${navItem('system', '调度与系统', '')}
      <div class="s-nav-group">版本与开源</div>
      ${navItem('about', '关于与更新', ui.updateInfo?.hasUpdate ? `<span class="s-nav-badge is-warn">新版本</span>` : (ui.appInfo?.version ? `<span class="s-nav-badge is-mono">v${esc(ui.appInfo.version)}</span>` : ''))}`;

    const freqOptions = curSec => [
      [15, '实时（每 15 秒）'], [30, '准实时（每 30 秒）'], [60, '每 1 分钟'],
      [300, '每 5 分钟'], [900, '每 15 分钟'], [0, '仅手动同步']
    ].map(([v, l]) => `<option value="${v}" ${Number(curSec) === v ? 'selected' : ''}>${l}</option>`).join('');

    let pane = '';
    if (ui.settingsTab === 'dida') {
      const ts = didaSrc.lastSuccessAt ? ` · 最近同步 ${new Date(didaSrc.lastSuccessAt).toTimeString().slice(0, 8)}` : '';
      const dKinds = cfg.didaKinds || ['TEXT', 'CHECKLIST', 'NOTE'];
      const dStats = cfg.didaStatuses || ['undone'];
      const dPrios = cfg.didaPriorities || [];
      const dTime = cfg.didaTimeRange || 'all';
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>滴答清单接入与双向同步（Dida365 MCP）</h4>
            <p>支持浏览器 OAuth 一键登录、自定义清单/时间/状态/优先级范围、15秒实时拉取与双向写回。</p>
          </div>
          <div style="display:flex;gap:6px;flex-shrink:0">
            <button class="btn" data-test-src="dida365">测试连接</button>
            <button class="btn" id="btnSettingsSync">立即同步</button>
          </div>
        </div>
        <div class="probe-card">
          <div style="display:flex;justify-content:space-between;align-items:center">
            <strong><i class="s-dot ${didaSrc.ready ? 'ok' : 'err'}" style="margin-right:6px"></i>${didaSrc.ready ? '已连接' : '未就绪'}${didaSrc.itemCount ? ` · 已采集 ${didaSrc.itemCount} 项` : ''}${esc(ts)}</strong>
            <span style="font-family:var(--font-mono);font-size:11px;color:var(--text-3)">${cfg.hasDidaToken || cfg.didaToken ? '已存令牌' : '无令牌'}</span>
          </div>
          <div style="color:var(--text-2);font-size:11.5px">${esc(didaSrc.detail || didaSrc.reason || '')}</div>
          <div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;padding-top:4px">
            <button class="btn primary" id="btnDidaOAuth">浏览器一键授权登录滴答清单</button>
            ${(cfg.hasDidaToken || cfg.didaToken) ? `<button class="btn danger" id="btnClearDidaTok">清除已存令牌</button>` : ''}
          </div>
        </div>

        <div class="s-sec">
          <h4>同步策略与双向同步</h4>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>同步频率</span></label>
              <select class="native-sel" id="setDidaFreq">${freqOptions(cfg.didaSyncIntervalSec ?? 60)}</select>
            </div>
            <div class="s-field">
              <label><span>时间范围</span></label>
              <select class="native-sel" id="setDidaTime">
                ${[['all','全部时间'],['today','仅今日'],['7d','前后 7 天'],['14d','前后 14 天'],['30d','前后 30 天'],['90d','前后 90 天'],['custom','自定义起止日期']].map(([k,l]) => `<option value="${k}" ${dTime===k?'selected':''}>${l}</option>`).join('')}
              </select>
            </div>
          </div>
          ${dTime === 'custom' ? `<div class="s-grid-2"><div class="s-field"><label><span>开始日期</span></label><input type="date" id="setDidaStart" class="native-input" style="height:28px" value="${esc(cfg.didaStartDate||'')}" /></div><div class="s-field"><label><span>结束日期</span></label><input type="date" id="setDidaEnd" class="native-input" style="height:28px" value="${esc(cfg.didaEndDate||'')}" /></div></div>` : ''}
          <div class="s-row"><span>开启双向同步（新建、编辑、验收完成自动回推滴答）</span><button class="sw ${cfg.didaTwoWaySync !== false ? 'on' : ''}" id="setDida2Way"></button></div>
          <div class="s-row"><span>包含默认「收集箱 / Inbox」</span><button class="sw ${cfg.didaIncludeInbox !== false ? 'on' : ''}" id="setDidaInbox"></button></div>
        </div>

        <div class="s-sec">
          <h4>数据范围与状态筛选</h4>
          <div class="s-field">
            <label><span>状态范围（可多选）</span></label>
            <div class="chip-row">
              ${[['undone','未完成'],['completed','已完成'],['abandoned','已放弃']].map(([k,l]) => `<button class="chip-toggle ${dStats.includes(k)?'on':''}" data-dida-st="${k}">${l}</button>`).join('')}
            </div>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>任务类型</span></label>
              <div class="chip-row">
                ${[['TEXT','普通任务'],['CHECKLIST','清单项'],['NOTE','笔记']].map(([k,l]) => `<button class="chip-toggle ${dKinds.includes(k)?'on':''}" data-dida-kind="${k}">${l}</button>`).join('')}
              </div>
            </div>
            <div class="s-field">
              <label><span>优先级（不选=全部）</span></label>
              <div class="chip-row">
                ${[[5,'高'],[3,'中'],[1,'低'],[0,'无']].map(([k,l]) => `<button class="chip-toggle ${dPrios.includes(k)?'on':''}" data-dida-prio="${k}">${l}</button>`).join('')}
              </div>
            </div>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>限定同步清单（留空=全部）</span></label>
              <input class="native-input" id="setInclDida" style="height:28px" value="${esc((cfg.didaIncludeLists || []).join(', '))}" placeholder="例如：问题排查, 任务, 需求分析" />
            </div>
            <div class="s-field">
              <label><span>排除清单（逗号分隔）</span></label>
              <input class="native-input" id="setExclDida" style="height:28px" value="${esc((cfg.excludedDidaLists || []).join(', '))}" placeholder="例如：生活, 娱乐, 漫展" />
            </div>
          </div>
          <div class="s-field">
            <label><span>按标签筛选（逗号分隔，留空=全部）</span></label>
            <input class="native-input" id="setDidaTags" style="height:28px" value="${esc((cfg.didaTags || []).join(', '))}" placeholder="例如：钉钉待办, P0" />
          </div>
        </div>

        <div class="s-sec">
          <h4>MCP 端点与认证凭据</h4>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>滴答 MCP 端点 URL</span></label>
              <input class="native-input" id="setDidaEp" style="height:28px;font-family:var(--font-mono);font-size:11.5px" value="${esc(cfg.didaEndpoint || 'https://mcp.dida365.com')}" />
            </div>
            <div class="s-field">
              <label><span>Bearer Access Token</span></label>
              <input class="native-input" id="setDidaTok" type="password" style="height:28px" value="${esc(cfg.didaToken || '')}" placeholder="${cfg.hasDidaToken ? '已保存令牌（留空保持不变）' : '留空则用上方 OAuth 授权'}" />
            </div>
          </div>
          <div class="s-field">
            <label><span>自定义 MCP 请求头（可选，JSON 或每行 Key: Value）</span></label>
            <textarea class="native-ta" id="setDidaHdr" style="min-height:44px;font-family:var(--font-mono);font-size:11.5px" placeholder="${cfg.hasDidaMcpHeaders ? '已保存自定义请求头（留空保持不变）' : '例如：X-Api-Key: your-key'}">${esc(cfg.didaMcpHeaders || '')}</textarea>
          </div>
        </div>`;
    } else if (ui.settingsTab === 'yunxiao') {
      const ts = yxSrc.lastSuccessAt ? ` · 最近同步 ${new Date(yxSrc.lastSuccessAt).toTimeString().slice(0, 8)}` : '';
      const yCats = cfg.yunxiaoCategories || ['Req', 'Task', 'Bug'];
      const yTime = cfg.yunxiaoTimeRange || 'all';
      const ySt = cfg.yunxiaoStatusScope || 'open';
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>云效工作项接入与双向同步（Yunxiao MCP）</h4>
            <p>支持自定义项目、工作项类型、人员归属、时间范围、状态、排序、分页上限、实时同步频率与双向写回。</p>
          </div>
          <div style="display:flex;gap:6px;flex-shrink:0">
            <button class="btn" data-test-src="yunxiao">测试连接</button>
            <button class="btn" id="btnSettingsSync">立即同步</button>
          </div>
        </div>
        <div class="probe-card">
          <div style="display:flex;justify-content:space-between">
            <strong><i class="s-dot ${yxSrc.ready ? 'ok' : 'err'}" style="margin-right:6px"></i>${yxSrc.ready ? '云效连接正常' : '云效未就绪'}${esc(ts)}</strong>
            <span style="font-family:var(--font-mono);font-size:11px;color:var(--text-3)">${yxSrc.itemCount ? yxSrc.itemCount + ' 项工作项' : ''}</span>
          </div>
          <div style="color:var(--text-2);font-size:11.5px">${esc(yxSrc.detail || yxSrc.reason || '')}</div>
        </div>

        <div class="s-sec">
          <h4>同步策略与双向同步</h4>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>同步频率</span></label>
              <select class="native-sel" id="setYxFreq">${freqOptions(cfg.yunxiaoSyncIntervalSec ?? 300)}</select>
            </div>
            <div class="s-field">
              <label><span>更新时间范围</span></label>
              <select class="native-sel" id="setYxTime">
                ${[['all','全部时间'],['today','仅今日'],['7d','近 7 天'],['30d','近 30 天'],['90d','近 90 天'],['custom','自定义起止日期']].map(([k,l]) => `<option value="${k}" ${yTime===k?'selected':''}>${l}</option>`).join('')}
              </select>
            </div>
          </div>
          ${yTime === 'custom' ? `<div class="s-grid-2"><div class="s-field"><label><span>起始日期</span></label><input type="date" id="setYxStart" class="native-input" style="height:28px" value="${esc(cfg.yunxiaoStartDate||'')}" /></div><div class="s-field"><label><span>截止日期</span></label><input type="date" id="setYxEnd" class="native-input" style="height:28px" value="${esc(cfg.yunxiaoEndDate||'')}" /></div></div>` : ''}
          <div class="s-row"><span>开启双向同步（新建、编辑、验收评论与状态流转自动回推云效）</span><button class="sw ${cfg.yunxiaoTwoWaySync !== false ? 'on' : ''}" id="setYx2Way"></button></div>
        </div>

        <div class="s-sec">
          <h4>数据范围、状态与排序参数</h4>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>工作项类型（可多选）</span></label>
              <div class="chip-row">
                ${[['Req','需求 Req'],['Task','任务 Task'],['Bug','缺陷 Bug']].map(([k,l]) => `<button class="chip-toggle ${yCats.includes(k)?'on':''}" data-yx-cat="${k}">${l}</button>`).join('')}
              </div>
            </div>
            <div class="s-field">
              <label><span>人员归属范围</span></label>
              <select class="native-sel" id="setYxScope">
                ${[['assigned_self','指派给我（默认）'],['created_self','我创建的'],['both','指派给我 或 我创建的'],['all','项目内全部人员']].map(([k,l]) => `<option value="${k}" ${(cfg.yunxiaoScope||'assigned_self')===k?'selected':''}>${l}</option>`).join('')}
              </select>
            </div>
          </div>
          <div class="s-grid-3">
            <div class="s-field">
              <label><span>状态筛选模式</span></label>
              <select class="native-sel" id="setYxStatus">
                ${[['open','仅未完成（排除已修复/已完成/已关闭）'],['custom','按云效状态多选'],['all','全部状态']].map(([k,l]) => `<option value="${k}" ${ySt===k?'selected':''}>${l}</option>`).join('')}
              </select>
            </div>
            <div class="s-field">
              <label><span>排序字段</span></label>
              <select class="native-sel" id="setYxOrder">
                ${[['gmtCreate','创建时间'],['gmtModified','更新时间'],['priority','优先级'],['status','状态']].map(([k,l]) => `<option value="${k}" ${(cfg.yunxiaoOrderBy||'gmtCreate')===k?'selected':''}>${l}</option>`).join('')}
              </select>
            </div>
            <div class="s-field">
              <label><span>每项目条数上限</span></label>
              <input type="number" id="setYxPerPage" min="1" max="200" class="native-input" style="height:30px" value="${cfg.yunxiaoPerPage || 100}" />
            </div>
          </div>
          ${(() => {
            const fallbackSt = [
              { name: '待确认', category: '缺陷' }, { name: '待处理', category: '需求/任务' },
              { name: '已确认', category: '需求' }, { name: '待排期', category: '需求' },
              { name: '设计中', category: '需求' }, { name: '待开发', category: '需求' },
              { name: '处理中', category: '缺陷/任务' }, { name: '开发中', category: '需求' },
              { name: '再次打开', category: '缺陷' }, { name: '测试中', category: '需求' },
              { name: '待验收', category: '需求' },
              { name: '已修复', category: '缺陷', final: true }, { name: '开发完成', category: '需求', final: true },
              { name: '已完成', category: '通用', final: true }, { name: '已取消', category: '需求/任务', final: true },
              { name: '暂不修复', category: '缺陷', final: true }, { name: '无需修复', category: '缺陷', final: true },
              { name: '重复缺陷', category: '缺陷', final: true }, { name: '无法重现', category: '缺陷', final: true },
            ];
            const catalog = (Array.isArray(ui.yxStatusesCatalog) && ui.yxStatusesCatalog.length) ? ui.yxStatusesCatalog : fallbackSt;
            const selSt = cfg.yunxiaoSelectedStatuses || [];
            if (!ui.yxStatusesCatalog && !ui.yxStatusesLoading) {
              ui.yxStatusesLoading = true;
              callBackend('fetchYunxiaoStatuses', { force: false })
                .then(list => {
                  ui.yxStatusesLoading = false;
                  if (Array.isArray(list) && list.length) {
                    ui.yxStatusesCatalog = list;
                    if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'yunxiao') {
                      const ae = document.activeElement;
                      const typingInSettings = ae && ae.closest?.('#settingsPane') && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA');
                      captureActiveSettingsTab();
                      if (!typingInSettings) renderSettingsModal();
                    }
                  }
                })
                .catch(() => { ui.yxStatusesLoading = false; });
            }
            return `
              <div class="s-field">
                <label style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
                  <span>云效工作流状态多选（${selSt.length ? `已选 ${selSt.length} 项` : '未勾选时按上方模式自动筛选'}）</span>
                  <span style="display:inline-flex;gap:6px">
                    <button type="button" class="sb-mini-act" id="btnYxStPresetDev">仅待处理/开发中</button>
                    <button type="button" class="sb-mini-act" id="btnYxStClear">清空</button>
                    <button type="button" class="sb-mini-act" id="btnYxStRefresh">${ui.yxStatusesLoading ? '拉取中...' : '刷新云效状态'}</button>
                  </span>
                </label>
                <div class="chip-row">
                  ${catalog.map(st => {
                    const on = selSt.includes(st.name);
                    return `<button type="button" class="chip-toggle ${on ? 'on' : ''}" data-yx-st-pick="${esc(st.name)}" title="${esc((st.category || '云效') + (st.final ? ' · 终结/已完成阶段' : ' · 进行中阶段'))}">${esc(st.name)}</button>`;
                  }).join('')}
                </div>
              </div>`;
          })()}
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>限定同步项目（留空=全部）</span></label>
              <input class="native-input" id="setInclYx" style="height:28px" value="${esc((cfg.includedYunxiaoProjects || []).join(', '))}" placeholder="项目名或 ID，逗号分隔" />
            </div>
            <div class="s-field">
              <label><span>优先级 ID 过滤（可选）</span></label>
              <input class="native-input" id="setYxPrio" style="height:28px" value="${esc((cfg.yunxiaoPriorities || []).join(', '))}" placeholder="逗号分隔，留空=全部" />
            </div>
          </div>
        </div>

        <div class="s-sec">
          <h4>MCP 端点与凭据</h4>
          <div class="s-field">
            <label><span>云效 MCP 端点 URL</span></label>
            <input class="native-input" id="setYxEp" style="height:28px;font-family:var(--font-mono);font-size:11.5px" value="${esc(cfg.yunxiaoEndpoint || 'http://127.0.0.1:3425/mcp/magpie/hub/claude')}" />
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>云效访问令牌 / Token（直连可选）</span></label>
              <input class="native-input" id="setYxTok" type="password" style="height:28px" value="${esc(cfg.yunxiaoToken || '')}" placeholder="${cfg.hasYunxiaoToken ? '已保存令牌（留空保持不变）' : '走 Magpie Hub 时免填'}" />
            </div>
            <div class="s-field">
              <label><span>组织 ID（留空自动识别）</span></label>
              <input class="native-input" id="setYxOrg" style="height:28px;font-family:var(--font-mono);font-size:11.5px" value="${esc(cfg.yunxiaoOrgId || '')}" placeholder="自动识别" />
            </div>
          </div>
          ${(cfg.hasYunxiaoToken || cfg.yunxiaoToken) ? `<div><button class="btn danger" id="btnClearYxTok" style="height:24px;font-size:11px">清除已存云效令牌</button></div>` : ''}
        </div>`;
    } else if (ui.settingsTab === 'dingtalk') {
      const mode = cfg.dingTalkMode === 'mcp' ? 'mcp' : 'native_dws';
      const isNative = mode === 'native_dws';
      const rt = ui.snap?.dingTalkRuntime || null;
      const dwsSt = ui.snap?.dwsStatus || null;
      const dwsInstalled = Boolean(dwsSt?.path);
      const dwsChecking = Boolean(dwsSt?.checking);
      const dwsReady = Boolean(dwsSt?.ready);
      const activeDays = Array.isArray(cfg.dingTalkActiveDays) && cfg.dingTalkActiveDays.length ? cfg.dingTalkActiveDays : [1, 2, 3, 4, 5];
      const dayDefs = [[1,'周一'],[2,'周二'],[3,'周三'],[4,'周四'],[5,'周五'],[6,'周六'],[7,'周日']];
      const ignoreKws = Array.isArray(cfg.dingTalkIgnoreKeywords) && cfg.dingTalkIgnoreKeywords.length
        ? cfg.dingTalkIgnoreKeywords
        : ['告警', '监控', '通知', '机器人', '助手', '审批', '应用中心', '播报', '推送'];
      const modeLbl = isNative ? '星舵直收 · dws + 智能体' : '直连钉钉 MCP';
      const rtOk = isNative ? (dwsReady && (!rt || !rt.lastError)) : dtSrc.ready;
      const rtTitle = isNative
        ? (!dwsInstalled ? '尚未安装钉钉 dws 组件（首次使用需一键安装）'
          : dwsChecking ? '正在检测钉钉 dws 登录状态…'
          : !dwsReady ? '钉钉账号尚未扫码授权（请点下方扫码登录）'
          : (rt?.lastError ? '钉钉直收待检查' : (rt?.running ? (rt.inActiveTime ? '星舵钉钉直收运行中（当前在生效时段）' : '星舵钉钉直收待命（当前非生效时段）') : '星舵钉钉直收已就绪')))
        : (dtSrc.ready ? '钉钉 MCP 连通正常' : '钉钉 MCP 待检查');
      const rtDetail = isNative
        ? (!dwsInstalled ? '当前电脑未检测到 dws.exe，可点下方「一键下载安装 dws」自动从官方镜像安装并引导扫码。'
          : dwsChecking ? '正在后台校验本机 dws 登录态，马上就绪…'
          : !dwsReady ? (dwsSt?.reason || '已检测到 dws 组件，点击「扫码登录钉钉」在浏览器完成扫码授权后即自动启用实时收消息。')
          : (rt?.lastError || `${dwsSt?.corpName ? dwsSt.corpName + ' · ' : ''}生效规则：${rt?.scheduleText || '周一至周五 09:00–22:00'} · 已智能判定 ${rt?.handledCount || 0} 条，建单 ${rt?.createdCount || 0} 条${rt?.agentEngine ? ' · 引擎：' + rt.agentEngine : ''}${rt?.lastSyncAt ? ' · 上次巡检 ' + rt.lastSyncAt : ''}`))
        : (dtSrc.detail || dtSrc.reason || '');
      const actTagMap = { create: '已建待办', progress: '更新进展', complete: '自动闭环', skip: '智能跳过' };
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>钉钉消息直收与智能体待办引擎</h4>
            <p>直接通过本机 dws 实时监听钉钉消息，调用本软件智能体判断语义并自动建待办、更新进展与闭环。</p>
          </div>
          <div style="display:flex;gap:6px;flex-shrink:0">
            ${isNative && dwsReady ? `<button class="btn primary" id="btnSyncDtNow" type="button">立即拉取巡检</button>` : ''}
            <button class="btn" data-test-src="dingtalk" type="button">检测链路</button>
          </div>
        </div>
        <div class="probe-card">
          <div style="display:flex;justify-content:space-between;align-items:center">
            <strong><i class="s-dot ${rtOk ? 'ok' : (dwsChecking ? 'muted' : 'err')}" style="margin-right:6px"></i>${esc(rtTitle)}</strong>
            <span style="font-family:var(--font-mono);font-size:11px;color:var(--text-3)">${esc(dwsSt?.version ? `${modeLbl} · ${dwsSt.version}` : modeLbl)}</span>
          </div>
          <div style="color:var(--text-2);font-size:11.5px;line-height:1.5">${esc(rtDetail)}</div>
          ${isNative ? `
            <div style="display:flex;flex-wrap:wrap;gap:6px;padding-top:4px">
              ${!dwsInstalled ? `<button class="btn primary" type="button" id="btnInstallDWS" ${ui.dwsInstalling ? 'disabled' : ''} style="height:26px;font-size:11.5px">${ui.dwsInstalling ? '正在下载安装 dws...' : '一键下载安装 dws'}</button>` : ''}
              ${dwsInstalled && !dwsReady && !dwsChecking ? `<button class="btn primary" type="button" id="btnLoginDWS" ${ui.dwsLoggingIn ? 'disabled' : ''} style="height:26px;font-size:11.5px">${ui.dwsLoggingIn ? '等待浏览器扫码...' : '扫码登录钉钉'}</button>` : ''}
              ${dwsReady ? `<button class="btn" type="button" id="btnLoginDWS" ${ui.dwsLoggingIn ? 'disabled' : ''} style="height:24px;font-size:11px">${ui.dwsLoggingIn ? '等待浏览器扫码...' : '重新扫码 / 切换企业'}</button>` : ''}
              ${dwsInstalled ? `<button class="btn" type="button" id="btnInstallDWS" ${ui.dwsInstalling ? 'disabled' : ''} style="height:24px;font-size:11px">${ui.dwsInstalling ? '正在更新 dws...' : '更新 / 重装 dws'}</button>` : ''}
            </div>` : ''}
          ${isNative && rt?.logs?.length ? `
            <div style="display:flex;flex-direction:column;gap:3px;padding-top:6px;margin-top:4px;border-top:1px solid var(--line);font-size:11px;color:var(--text-3)">
              <div style="font-weight:600;color:var(--text-2)">最近智能体判定记录</div>
              ${rt.logs.slice(0, 5).map(l => `<div>• <span style="font-family:var(--font-mono)">${esc(l.time)}</span> [${esc(actTagMap[l.action] || l.action)}] <strong>${esc(l.channel)}</strong> · ${esc(l.sender)} — ${esc(l.summary)}${l.engine ? ` <span style="opacity:.7">(${esc(l.engine)})</span>` : ''}</div>`).join('')}
            </div>` : ''}
        </div>
        <div class="s-row">
          <span>钉钉接入方式</span>
          <div class="seg-native">
            <button class="${isNative ? 'active' : ''}" data-set-dtmode="native_dws">星舵直收（推荐）</button>
            <button class="${mode === 'mcp' ? 'active' : ''}" data-set-dtmode="mcp">直连钉钉 MCP</button>
          </div>
        </div>
        ${isNative ? `
        <div class="s-sec">
          <h4>收消息生效时间</h4>
          <div class="s-field">
            <label style="display:flex;justify-content:space-between;align-items:center;gap:8px">
              <span>生效星期（多选，点亮即在该天接收单聊与群聊消息）</span>
              <span style="display:inline-flex;gap:6px">
                <button class="btn" type="button" data-dt-days-preset="workdays" style="height:22px;padding:0 8px;font-size:11px">工作日</button>
                <button class="btn" type="button" data-dt-days-preset="everyday" style="height:22px;padding:0 8px;font-size:11px">每天</button>
              </span>
            </label>
            <div class="chip-row">
              ${dayDefs.map(([num, lbl]) => `<button class="chip-toggle ${activeDays.includes(num) ? 'on' : ''}" type="button" data-dt-day="${num}">${lbl}</button>`).join('')}
            </div>
          </div>
          <div class="s-row">
            <span>每日生效时段</span>
            <div style="display:flex;align-items:center;gap:6px">
              <input class="native-input" id="setDtStart" style="width:76px;height:26px;font-size:11.5px;font-family:var(--font-mono)" value="${esc(cfg.dingTalkStartTime || '09:00')}" placeholder="09:00" />
              <span>–</span>
              <input class="native-input" id="setDtEnd" style="width:76px;height:26px;font-size:11.5px;font-family:var(--font-mono)" value="${esc(cfg.dingTalkEndTime || '22:00')}" placeholder="22:00" />
            </div>
          </div>
          <div class="s-row"><span>@我 消息全天候生效（周末及非生效时段仍立即判定）</span><button class="sw ${cfg.dingTalkAtMeAlways !== false ? 'on' : ''}" id="setDtAtMeAlways" type="button"></button></div>
        </div>
        <div class="s-sec">
          <h4>智能体判定、过滤与防抖规则</h4>
          <div class="s-row">
            <span>钉钉消息研判 AI 智能体</span>
            <select class="native-sel" id="setDtAgent" style="height:28px;font-size:11.5px;width:280px">
              ${buildAIEngineOptionsHtml(cfg, stations, cfg.dingTalkAgentStation, '自动选择（优先自定义模型 / 本机 CLI）')}
            </select>
          </div>
          <div class="s-row">
            <span>钉钉回复润色默认 AI 智能体</span>
            <select class="native-sel" id="setPolishAgent" style="height:28px;font-size:11.5px;width:280px">
              ${buildAIEngineOptionsHtml(cfg, stations, cfg.polishAgentStation, '跟随上方消息研判设置 / 自动选择')}
            </select>
          </div>
          <div class="s-row">
            <span>定时兜底巡检周期（防休眠/断网漏消息）</span>
            <select class="native-sel" id="setDtFallbackMin" style="height:28px;font-size:11.5px;width:280px">
              ${[[5,'每 5 分钟'],[15,'每 15 分钟（推荐）'],[30,'每 30 分钟'],[0,'仅实时监听（不兜底）']].map(([m, l]) => `<option value="${m}" ${(cfg.dingTalkFallbackMin ?? 15) === m ? 'selected' : ''}>${l}</option>`).join('')}
            </select>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>@我 / 自回复防抖合并（秒，默认 10）</span></label>
              <input class="native-input" type="number" id="setDtAtMeDeb" min="0" max="120" style="height:28px" value="${cfg.dingTalkAtMeDebounceSec ?? 10}" />
            </div>
            <div class="s-field">
              <label><span>单聊 / 群聊消息防抖合并（秒，默认 30）</span></label>
              <input class="native-input" type="number" id="setDtMsgDeb" min="0" max="180" style="height:28px" value="${cfg.dingTalkMsgDebounceSec ?? 30}" />
            </div>
          </div>
          <div class="s-row"><span>监听单聊私信（自动过滤“在吗/你好”等开场白）</span><button class="sw ${cfg.dingTalkWatchDirect !== false ? 'on' : ''}" id="setDtWatchDirect" type="button"></button></div>
          <div class="s-row"><span>监听群聊动态（覆盖已有待办的活跃群及下方重点关注群）</span><button class="sw ${cfg.dingTalkWatchGroup !== false ? 'on' : ''}" id="setDtWatchGroup" type="button"></button></div>
          <div class="s-row"><span>监听本人回复（24小时生效，用于自动更新进展与闭环待办）</span><button class="sw ${cfg.dingTalkWatchSelfReply !== false ? 'on' : ''}" id="setDtWatchSelfReply" type="button"></button></div>
          <div class="s-row"><span>被忽略群或发送人的 @我 也一并屏蔽</span><button class="sw ${cfg.dingTalkBlockAtMeIgnored ? 'on' : ''}" id="setDtBlockAtMeIgnored" type="button"></button></div>
          <div class="s-row"><span>新建钉钉待办同时写入滴答清单（可选）</span><button class="sw ${cfg.dingTalkSyncToDida ? 'on' : ''}" id="setDtSyncDida" type="button"></button></div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>重点关注群（逗号分隔，不 @我 也会关注）</span></label>
              <input class="native-input" id="setDtWatchGroups" style="height:28px" value="${esc((cfg.dingTalkWatchGroups || []).join(', '))}" placeholder="例如：研发沟通群, 线上告警群" />
            </div>
            <div class="s-field">
              <label><span>本人称呼别名（逗号分隔，帮智能体识别自回复）</span></label>
              <input class="native-input" id="setDtSelfAliases" style="height:28px" value="${esc((cfg.dingTalkSelfAliases || []).join(', '))}" placeholder="例如：张三, 小张" />
            </div>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>忽略群名（逗号分隔）</span></label>
              <input class="native-input" id="setDtIgnoreGroups" style="height:28px" value="${esc((cfg.dingTalkIgnoreGroups || []).join(', '))}" placeholder="例如：全员通知群, 行政公告" />
            </div>
            <div class="s-field">
              <label><span>忽略发送人（逗号分隔）</span></label>
              <input class="native-input" id="setDtIgnoreUsers" style="height:28px" value="${esc((cfg.dingTalkIgnoreUsers || []).join(', '))}" placeholder="精准忽略某些发送人姓名" />
            </div>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>忽略发送人/群名关键词（逗号分隔）</span></label>
              <input class="native-input" id="setDtIgnoreKws" style="height:28px" value="${esc(ignoreKws.join(', '))}" />
            </div>
            <div class="s-field">
              <label><span>本人 openDingTalkId（可选，精准识别本人消息）</span></label>
              <input class="native-input" id="setDtSelfOpenId" style="height:28px;font-family:var(--font-mono);font-size:11.5px" value="${esc(cfg.dingTalkSelfOpenId || '')}" placeholder="留空按上方称呼别名识别本人消息" />
            </div>
          </div>
        </div>` : ''}
        <div class="s-sec" style="padding-top:6px;border-top:1px solid var(--line)">
          <h4>dws CLI 通道与 AI 润色/判定引擎</h4>
          <div class="s-field">
            <label><span>dws 可执行文件路径（留空自动探测本机 dws）</span></label>
            <input class="native-input" id="setDwsPath" style="font-family:var(--font-mono);font-size:12px" value="${esc(cfg.dwsPath || '')}" placeholder="留空自动探测 ~/.local/bin/dws.exe 或 PATH；用于收消息与直发回复" />
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>自定义 API Base URL（可选）</span></label>
              <input class="native-input" id="setPolishBase" style="font-family:var(--font-mono);font-size:11.5px" value="${esc(cfg.polishBaseUrl || '')}" placeholder="留空自动复用本机 Claude / Codex" />
            </div>
            <div class="s-field">
              <label><span>自定义模型名（可选）</span></label>
              <input class="native-input" id="setPolishModel" style="font-family:var(--font-mono);font-size:11.5px" value="${esc(cfg.polishModel || '')}" placeholder="例如：gpt-4o-mini / qwen-plus" />
            </div>
          </div>
          <div class="s-field">
            <label><span>自定义 API Key（可选，留空保持不变）</span></label>
            <input class="native-input" id="setPolishKey" type="password" value="${esc(cfg.polishApiKey || '')}" placeholder="${cfg.hasPolishApiKey ? '已保存 API Key（留空保持不变）' : '使用本机 Claude / Codex 时免填'}" />
          </div>
        </div>
        ${mode === 'mcp' ? `
        <div class="s-sec" style="padding-top:6px;border-top:1px solid var(--line)">
          <h4>直连钉钉 MCP 与应用凭据</h4>
          <div class="s-field">
            <label><span>钉钉 MCP 端点 URL</span></label>
            <input class="native-input" id="setDtEp" style="font-family:var(--font-mono);font-size:12px" value="${esc(cfg.dingTalkMcpEndpoint || '')}" placeholder="例如：http://127.0.0.1:xxxx/mcp/dingtalk" />
          </div>
          <div class="s-field">
            <label><span>钉钉 MCP Bearer Token</span></label>
            <input class="native-input" id="setDtTok" type="password" value="${esc(cfg.dingTalkToken || '')}" placeholder="${cfg.hasDingTalkToken ? '已保存令牌（留空保持不变）' : '可选，不写入日志'}" />
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>钉钉 AppKey / Client ID</span></label>
              <input class="native-input" id="setDtAppKey" style="font-family:var(--font-mono);font-size:12px" value="${esc(cfg.dingTalkAppKey || '')}" placeholder="可选" />
            </div>
            <div class="s-field">
              <label><span>钉钉 AppSecret / Client Secret</span></label>
              <input class="native-input" id="setDtAppSec" type="password" value="${esc(cfg.dingTalkAppSecret || '')}" placeholder="${cfg.hasDingTalkAppSecret ? '已保存密钥（留空保持不变）' : '可选'}" />
            </div>
          </div>
        </div>` : ''}`;
    } else if (ui.settingsTab === 'stations') {
      if (!ui.stationUpdatesAutoChecked && !ui.stationUpdatesChecking) {
        setTimeout(() => runCheckStationUpdates(false), 40);
      }
      const builtInStations = stations.filter(s => !s.isCustom);
      const customAgents = Array.isArray(cfg.customAgents) ? cfg.customAgents : [];
      const mcpServers = Array.isArray(cfg.mcpServers) ? cfg.mcpServers : [];
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>内置智能体工位（${builtInStations.length} 个）</h4>
            <p>支持 Claude Code、Codex、Cursor、DeepSeek Harness、Orca、Antigravity、T3 Code；可自由控制是否在左侧工位坞显示。</p>
          </div>
          <div style="display:flex;gap:6px;flex-shrink:0">
            <button class="btn" id="btnCheckStationUpdates" type="button" ${ui.stationUpdatesChecking ? 'disabled' : ''}>${ui.stationUpdatesChecking ? '检查更新中…' : '检查更新'}</button>
            <button class="btn" id="btnReprobe" type="button">重新检测</button>
          </div>
        </div>
        ${builtInStations.map(s => {
          const ov = (cfg.stationOverrides || {})[s.id] || {};
          const dlId = `stModels_${s.id}`;
          const models = s.availableModels || [];
          const dMode = ov.defaultMode || 'autonomous_local';
          const showInDock = !ov.hiddenInDock;
          const busyMode = (ui.stationActionBusy || {})[s.id] || '';
          const verBadge = !s.ready
            ? `<span class="station-upd-badge is-miss">未安装</span>`
            : s.hasUpdate
              ? `<span class="station-upd-badge is-new">有新版本${s.latestVer ? ' ' + esc(s.latestVer) : ''}</span>`
              : (s.updateChecked && s.latestVer)
                ? `<span class="station-upd-badge is-ok">已是最新</span>`
                : '';
          let actionBtn = '';
          if (!s.ready) {
            actionBtn = `<button class="btn primary station-act-btn" type="button" data-station-act="install" data-station-id="${esc(s.id)}" ${busyMode ? 'disabled' : ''} title="${esc(s.canAutoInstall ? '自动安装或下载官方安装包' : '打开官方下载安装页面')}">${busyMode === 'install' ? '安装中…' : '安装'}</button>`;
          } else if (s.hasUpdate) {
            actionBtn = `<button class="btn primary station-act-btn" type="button" data-station-act="update" data-station-id="${esc(s.id)}" ${busyMode ? 'disabled' : ''} title="${esc(s.latestVer ? `更新至最新版本 ${s.latestVer}` : '更新至最新版本')}">${busyMode === 'update' ? '更新中…' : (s.latestVer ? `更新到 ${esc(s.latestVer)}` : '更新')}</button>`;
          } else if (s.canAutoUpdate) {
            actionBtn = `<button class="btn station-act-btn" type="button" data-station-act="update" data-station-id="${esc(s.id)}" ${busyMode ? 'disabled' : ''} title="检查并更新 ${esc(s.name)}">${busyMode === 'update' ? '更新中…' : '更新'}</button>`;
          }
          let extraModeHtml = '';
          if (s.id === 'claude' || s.id === 'agy') {
            const curLM = ov.launchMode || s.launchMode || 'pty';
            extraModeHtml = `<div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
              <span style="font-size:11px;color:var(--text-3)">启动模式</span>
              <select class="native-sel" style="height:26px;font-size:11.5px;width:230px" data-ov-launch-mode="${esc(s.id)}">
                <option value="pty" ${curLM !== 'stream' ? 'selected' : ''}>原生交互终端 + 对话流（PTY · 推荐）</option>
                <option value="stream" ${curLM === 'stream' ? 'selected' : ''}>纯结构化对话流（Stream JSON）</option>
              </select>
              <span class="st-pill-tag accent">✓ 原生支持实时终端与对话流双视图</span>
            </div>`;
          } else if (s.id === 'codex') {
            const curLM = ov.launchMode || s.launchMode || 'pty';
            extraModeHtml = `<div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
              <span style="font-size:11px;color:var(--text-3)">启动模式</span>
              <select class="native-sel" style="height:26px;font-size:11.5px;width:230px" data-ov-launch-mode="codex">
                <option value="pty" ${curLM === 'pty' || curLM === '' ? 'selected' : ''}>原生交互终端 + 对话流（PTY · 推荐）</option>
                <option value="desktop" ${curLM === 'desktop' ? 'selected' : ''}>原生终端（优先桌面端内置 CLI）</option>
                <option value="cli" ${curLM === 'cli' ? 'selected' : ''}>原生终端（优先全局 CLI）</option>
                <option value="stream" ${curLM === 'stream' || curLM === 'headless' ? 'selected' : ''}>纯结构化对话流（exec --json）</option>
              </select>
              <span class="st-pill-tag ${s.desktopReady ? 'accent' : ''}">${s.desktopReady ? '✓ 本机 Codex 桌面端已就绪（支持 codex:// 跳转）' : '未检测到桌面端，将走 CLI'}</span>
            </div>`;
          } else if (s.id === 'cursor') {
            const curLM = ov.launchMode || s.launchMode || 'pty';
            extraModeHtml = `<div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
              <span style="font-size:11px;color:var(--text-3)">启动模式</span>
              <select class="native-sel" style="height:26px;font-size:11.5px;width:230px" data-ov-launch-mode="cursor">
                <option value="pty" ${curLM === 'pty' || curLM === '' ? 'selected' : ''}>原生交互终端 + 对话流（PTY · 推荐）</option>
                <option value="headless" ${curLM === 'headless' ? 'selected' : ''}>Headless 纯流式模式</option>
                <option value="acp" ${curLM === 'acp' ? 'selected' : ''}>官方 ACP 协议模式</option>
              </select>
              <span class="st-pill-tag ${s.desktopReady ? 'accent' : ''}">${s.desktopReady ? '✓ 支持一键用 Cursor IDE 打开目录' : '仅 CLI 模式'}</span>
            </div>`;
          } else if (s.id === 'deepseek_harness') {
            const curLM = ov.launchMode || s.launchMode || 'pty';
            extraModeHtml = `<div class="s-grid-2" style="gap:6px">
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">运行模式</span>
                <select class="native-sel" style="height:26px;font-size:11.5px" data-ov-launch-mode="deepseek_harness">
                  <option value="pty" ${curLM === 'pty' || curLM === '' ? 'selected' : ''}>原生交互终端 + 对话流（PTY · 推荐）</option>
                  <option value="acp" ${curLM === 'acp' ? 'selected' : ''}>ACP 双向流式（--profile acp）</option>
                  <option value="headless" ${curLM === 'headless' ? 'selected' : ''}>Headless 无头模式</option>
                  <option value="custom" ${curLM === 'custom' ? 'selected' : ''}>自定义 Profile</option>
                </select>
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">自定义 Profile 名（可选）</span>
                <input class="native-input" style="height:26px;font-size:11.5px;font-family:var(--font-mono)" data-ov-profile="deepseek_harness" value="${esc(ov.profile || '')}" placeholder="留空按上方模式" />
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">覆盖 Base URL（留空复用本机 dsh 配置）</span>
                <input class="native-input" style="height:26px;font-size:11.5px;font-family:var(--font-mono)" data-ov-baseurl="deepseek_harness" value="${esc(ov.baseUrl || '')}" placeholder="例如：https://api.deepseek.com" />
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">覆盖 DEEPSEEK_API_KEY（留空复用本机）</span>
                <input class="native-input" type="password" style="height:26px;font-size:11.5px" data-ov-apikey="deepseek_harness" value="${esc(ov.apiKey || '')}" placeholder="${ov.hasApiKey ? '已保存覆盖 Key（留空保持不变）' : '留空复用本机环境变量'}" />
              </div>
            </div>`;
          }
          return `<div class="probe-card" data-station-card="${esc(s.id)}">
            <div class="probe-card-hd">
              <strong class="probe-card-title"><i class="s-dot ${s.ready ? 'ok' : 'err'}" style="margin-right:6px"></i>${esc(s.name)} <span style="font-family:var(--font-mono);color:var(--text-3);font-weight:400">${esc(s.ver || '')}</span>${verBadge}</strong>
              <div class="probe-card-acts">
                <label class="st-dock-toggle" title="关闭后该工位不在左侧工位坞展示，仍可在派发弹窗或设置中使用">
                  <input type="checkbox" data-ov-dock="${esc(s.id)}" ${showInDock ? 'checked' : ''} /> 工位坞显示
                </label>
                ${actionBtn}
                ${s.overridden ? `<button class="sb-mini-act" type="button" data-reset-ov="${esc(s.id)}">恢复自动识别</button>` : `<span style="font-size:11px;color:var(--text-3)">自动识别</span>`}
              </div>
            </div>
            <div style="color:var(--text-3);font-size:11px">${esc(s.ready ? (s.capabilityNote || s.effectivePath) : (s.reason + (s.fixHint ? ' · ' + s.fixHint : '')))}</div>
            ${extraModeHtml}
            <div class="station-param-grid">
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">默认模型</span>
                <input class="native-input" style="height:26px;font-size:11.5px;font-family:var(--font-mono)" list="${dlId}" data-ov-model="${esc(s.id)}" value="${esc(ov.defaultModel || '')}" placeholder="留空跟随 CLI 默认" />
                <datalist id="${dlId}">${models.map(m => `<option value="${esc(m)}"></option>`).join('')}</datalist>
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">默认推理强度</span>
                <select class="native-sel" style="height:26px;font-size:11.5px" data-ov-effort="${esc(s.id)}">
                  ${[['','跟随默认'],['low','低 (low)'],['medium','中 (medium)'],['high','高 (high)'],['xhigh','极高 (xhigh)'],['max','最大 (max)']].map(([v,l]) => `<option value="${v}" ${(ov.defaultEffort||'')===v?'selected':''}>${l}</option>`).join('')}
                </select>
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">默认审批模式</span>
                <select class="native-sel" style="height:26px;font-size:11.5px" data-ov-mode="${esc(s.id)}">
                  ${[['autonomous_local','自主执行（跳过审批）'],['editable','半自动可改（高危卡点）'],['readonly','只读规划']].map(([v,l]) => `<option value="${v}" ${dMode===v?'selected':''}>${l}</option>`).join('')}
                </select>
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">终端沙箱</span>
                <select class="native-sel" style="height:26px;font-size:11.5px" data-ov-sandbox="${esc(s.id)}">
                  ${[['','跟随模式'],['off','关闭'],['on','强制开启']].map(([v,l]) => `<option value="${v}" ${(ov.defaultSandbox||'')===v?'selected':''}>${l}</option>`).join('')}
                </select>
              </div>
            </div>
            <input class="native-input" style="height:28px;font-size:11.5px;font-family:var(--font-mono)" data-ov-path="${esc(s.id)}" value="${esc(ov.customPath || '')}" placeholder="手工覆写可执行路径（留空则自动识别）" />
            <div style="display:flex;gap:6px">
              <input class="native-input" style="flex:1;height:26px;font-size:11.5px;font-family:var(--font-mono)" data-ov-args="${esc(s.id)}" value="${esc(ov.customArgs || '')}" placeholder="附加启动参数（可选）" />
              <input class="native-input" type="number" style="width:86px;height:26px;font-size:11.5px;font-family:var(--font-mono)" data-ov-port="${esc(s.id)}" value="${ov.customPort || ''}" placeholder="端口" />
            </div>
          </div>`;
        }).join('')}

        <div class="st-sec-hd">
          <div>
            <h4>自定义智能体（${customAgents.length} 个 · OpenAI / Anthropic 兼容）</h4>
            <p>配置任意大模型 API 成为独立工位，支持星舵内置工具闭环、MCP 挂载，也可直接用于钉钉研判与回复润色。</p>
          </div>
          <button class="btn primary" id="btnAddCustomAgent" type="button">+ 新建自定义智能体</button>
        </div>
        ${customAgents.length ? customAgents.map(ca => {
          const protoLbl = ca.protocol === 'anthropic' ? 'Anthropic' : 'OpenAI 兼容';
          const mcpCnt = (ca.mcpServerIds || []).length;
          return `<div class="probe-card" data-ca-card="${esc(ca.id)}">
            <div class="probe-card-hd">
              <strong class="probe-card-title">
                <i class="s-dot ${ca.enabled ? 'ok' : 'muted'}" style="margin-right:6px"></i>
                ${esc(ca.name || '未命名智能体')}
                <span class="st-pill-tag accent">${protoLbl}</span>
                <span class="st-pill-tag">${esc(ca.model || '-')}</span>
                <span class="st-pill-tag">${ca.toolsEnabled ? '内置工具已开' : '纯对话'}</span>
                ${mcpCnt > 0 ? `<span class="st-pill-tag">MCP ×${mcpCnt}</span>` : ''}
              </strong>
              <div class="probe-card-acts">
                <label class="st-dock-toggle"><input type="checkbox" data-ca-dock="${esc(ca.id)}" ${ca.showInDock ? 'checked' : ''} /> 工位坞显示</label>
                <button class="sb-mini-act" type="button" data-ca-test="${esc(ca.id)}">测试</button>
                <button class="sb-mini-act" type="button" data-ca-edit="${esc(ca.id)}">编辑</button>
                <button class="sb-mini-act" type="button" data-ca-dup="${esc(ca.id)}">复制</button>
                <button class="sb-mini-act" type="button" data-ca-del="${esc(ca.id)}" style="color:var(--danger)">删除</button>
              </div>
            </div>
            <div style="color:var(--text-3);font-size:11px;display:flex;justify-content:space-between;gap:8px;flex-wrap:wrap">
              <span>${esc(ca.role || '自定义大模型智能体')} · ${esc(ca.baseUrl || '')}</span>
              <span>${ca.enabled ? '已启用' : '已停用'}</span>
            </div>
          </div>`;
        }).join('') : `<div class="probe-card" style="color:var(--text-3);font-size:12px">尚未创建自定义智能体。点击右上角「+ 新建自定义智能体」即可接入 DeepSeek / Qwen / GLM / Kimi / Claude / Ollama 等模型。</div>`}

        <div class="st-sec-hd">
          <div>
            <h4>MCP 服务库（${mcpServers.length} 个 · 供自定义智能体按需挂载）</h4>
            <p>支持从本机 Claude / Codex / Cursor / Antigravity 只读扫描一键导入，也支持手动添加 stdio 或 HTTP MCP。</p>
          </div>
          <div style="display:flex;gap:6px;flex-shrink:0">
            <button class="btn" id="btnImportLocalMCP" type="button">从本机导入 MCP</button>
            <button class="btn" id="btnAddMCP" type="button">+ 手动添加 MCP</button>
          </div>
        </div>
        ${mcpServers.length ? mcpServers.map(m => {
          const endpointDesc = m.transport === 'http'
            ? (m.url || '')
            : [m.command || '', ...(m.args || [])].join(' ');
          const srcTag = m.sourceHint && m.sourceHint !== 'manual' ? `导入自 ${m.sourceHint}` : '手动添加';
          return `<div class="probe-card" data-mcp-card="${esc(m.id)}">
            <div class="probe-card-hd">
              <strong class="probe-card-title">
                <i class="s-dot ${m.enabled ? 'ok' : 'muted'}" style="margin-right:6px"></i>
                ${esc(m.name)}
                <span class="st-pill-tag">${m.transport === 'http' ? 'HTTP/SSE' : 'stdio'}</span>
                <span class="st-pill-tag">${esc(srcTag)}</span>
              </strong>
              <div class="probe-card-acts">
                <button class="sb-mini-act" type="button" data-mcp-toggle="${esc(m.id)}">${m.enabled ? '停用' : '启用'}</button>
                <button class="sb-mini-act" type="button" data-mcp-edit="${esc(m.id)}">编辑</button>
                <button class="sb-mini-act" type="button" data-mcp-del="${esc(m.id)}" style="color:var(--danger)">删除</button>
              </div>
            </div>
            <div style="font-family:var(--font-mono);font-size:11px;color:var(--text-3);overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(endpointDesc)}</div>
          </div>`;
        }).join('') : `<div class="probe-card" style="color:var(--text-3);font-size:12px">暂无 MCP 服务。点击「从本机导入 MCP」可自动发现你电脑上已配好的 MCP 并勾选复用。</div>`}`;
    } else if (ui.settingsTab === 'appearance') {
      const activeTh = resolveTheme(cfg);
      const darkThemes = THEMES.filter(t => t.mode === 'dark');
      const lightThemes = THEMES.filter(t => t.mode === 'light');
      const swHTML = t => `<button class="t-sw ${t.id === activeTh.id ? 'active' : ''}" data-set-th="${t.id}" title="${t.name}"><div class="t-sw-box"><span style="width:32%;background:${t.rail};border-right:1px solid rgba(128,128,128,0.22)"></span><span style="flex:1;background:${t.bg};position:relative"><i style="position:absolute;right:3px;bottom:3px;width:7px;height:7px;border-radius:2px;background:${t.c}"></i></span></div><span>${t.name}</span></button>`;
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>外观、毛玻璃与字体排版</h4>
            <p>当前全局：<strong>${esc(activeTh.name)}</strong>（${activeTh.mode === 'light' ? '浅色' : '深色'}）· 低透明度自动护眼保对比，不丢草稿。</p>
          </div>
          <div class="seg-native">${[['dark','深色'],['light','浅色'],['system','跟随系统']].map(([k,l]) => `<button class="${cfg.colorMode===k?'active':''}" data-set-cm="${k}">${l}</button>`).join('')}</div>
        </div>
        <div class="s-sec">
          <h4>Windows 11 毛玻璃与透明度（0%–100%）</h4>
          <div class="s-row"><span>系统毛玻璃（Acrylic / Mica）</span>
            <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;justify-content:flex-end">
              <button class="sw ${cfg.glassEnabled ? 'on' : ''}" id="setGlass"></button>
              <div class="seg-native">${[['off','关'],['soft','Mica'],['standard','Acrylic 标准'],['rich','Acrylic 浓郁']].map(([k,l]) => `<button class="${cfg.blurStrength===k?'active':''}" data-set-blur="${k}">${l}</button>`).join('')}</div>
            </div>
          </div>
          <div class="s-row"><span>背景不透明度 <strong id="setOpLbl" style="font-family:var(--font-mono)">${cfg.glassOpacity ?? 72}%</strong></span>
            <div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap;justify-content:flex-end">
              <input type="range" id="setOpSlider" min="0" max="100" value="${cfg.glassOpacity ?? 72}" style="width:170px;accent-color:var(--accent)" />
              <div class="seg-native">${[['full','完整动效'],['reduced','精简'],['off','关']].map(([k,l]) => `<button class="${cfg.motionLevel===k?'active':''}" data-set-motion="${k}">${l}</button>`).join('')}</div>
            </div>
          </div>
        </div>
        <div class="s-sec">
          <h4><span>精选主题（共 ${THEMES.length} 套 · 深色 ${darkThemes.length} / 浅色 ${lightThemes.length}）</span><div style="display:flex;gap:6px;align-items:center"><span style="font-size:11px;font-weight:400;color:var(--text-3)">强调色</span><input type="color" id="setAccentPick" value="${esc(cfg.customAccent || activeTh.c)}" style="width:26px;height:20px;border:none;background:none;cursor:pointer" /><button class="sb-mini-act" id="btnResetAccent">还原默认</button></div></h4>
          <div class="theme-group-lbl">深色系 · ${darkThemes.length} 套</div>
          <div class="theme-grid">${darkThemes.map(swHTML).join('')}</div>
          <div class="theme-group-lbl" style="margin-top:6px">浅色系 · ${lightThemes.length} 套</div>
          <div class="theme-grid light-row">${lightThemes.map(swHTML).join('')}</div>
        </div>
        <div class="s-sec">
          <h4>字体与排版（全局统一，中英数字一体）</h4>
          <div class="s-row"><span>全局字体</span>
            <div class="seg-native">${[['modern','思源黑体（推荐）'],['yahei','微软雅黑'],['serif','思源宋体'],['mono','极客等宽']].map(([k,l]) => `<button class="${((cfg.fontPreset==='pure_mono'?'mono':cfg.fontPreset)||'modern')===k?'active':''}" data-set-font="${k}">${l}</button>`).join('')}</div>
          </div>
          <div class="s-row"><span>字号缩放</span>
            <div class="seg-native">${[[92,'紧凑 92%'],[100,'标准 100%'],[108,'舒适 108%'],[116,'大号 116%']].map(([k,l]) => `<button class="${(Number(cfg.fontScale)||100)===k?'active':''}" data-set-fscale="${k}">${l}</button>`).join('')}</div>
          </div>
        </div>`;
    } else if (ui.settingsTab === 'projects') {
      const defWs = String(cfg.defaultWorkspace || '').trim();
      const sameWs = (a, b) => a && b && String(a).replace(/\\/g, '/').toLowerCase() === String(b).replace(/\\/g, '/').toLowerCase();
      const repoList = cfg.repos || [];
      const tplList = (Array.isArray(cfg.promptTemplates) && cfg.promptTemplates.length) ? cfg.promptTemplates : DEFAULT_PROMPT_TEMPLATES;
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>项目工作目录与常用指令模板</h4>
            <p>配置新派发任务的默认工作目录、管理本地代码仓库/工作区清单，以及常用派发快捷指令。</p>
          </div>
          <button class="btn primary" id="btnAddRepoInSettings" type="button" style="flex-shrink:0">+ 添加项目目录</button>
        </div>
        <div class="s-sec">
          <h4>默认工作目录</h4>
          <div style="display:flex;flex-direction:column;gap:5px">
            <div style="display:flex;gap:6px;align-items:center">
              <input type="text" id="setDefaultWs" data-noncode="${defWs === '__noncode__' ? '1' : '0'}" class="native-input" value="${esc(defWs === '__noncode__' ? '' : defWs)}" placeholder="${defWs === '__noncode__' ? '当前默认：每次创建独立临时工作目录' : '留空则按任务智能匹配（可粘贴路径或点右侧选择文件夹）'}" style="flex:1;height:29px;font-family:var(--font-mono);font-size:11.5px" />
              <button class="btn" id="btnPickDefaultWs" type="button" style="height:29px;font-size:11.5px">选择文件夹</button>
              ${defWs ? `<button class="btn" id="btnClearDefaultWs" type="button" style="height:29px;font-size:11.5px" title="恢复为按任务智能匹配">清除默认</button>` : ''}
            </div>
            <div style="font-size:11px;color:var(--text-3);line-height:1.5">新派发任务或使用「一键直跑」时自动选中该目录（支持普通工作区和 Git 仓库，派发前仍可随时临时切换）。</div>
          </div>
        </div>
        <div class="s-sec">
          <h4><span>已登记项目与代码仓库（${repoList.length}）</span></h4>
          ${repoList.length ? `
            <div class="ws-repo-list">
              ${repoList.map(r => {
                const isDef = sameWs(r.path, defWs);
                return `<div class="ws-repo-row${isDef ? ' is-default' : ''}">
                  <div class="ws-repo-info">
                    <span class="ws-repo-name">
                      <span>${esc(r.name)}</span>
                      <span class="ws-repo-tag">${r.isGit ? 'Git 仓库' : '工作区'}</span>
                      ${isDef ? '<span class="ws-repo-tag is-def">默认目录</span>' : ''}
                    </span>
                    <span class="ws-repo-path" title="${esc(r.path)}">${esc(r.path)}</span>
                  </div>
                  <div class="ws-repo-acts">
                    ${isDef ? '' : `<button class="sb-mini-act" type="button" data-set-def-repo="${esc(r.path)}">设为默认</button>`}
                    <button class="sb-mini-act" type="button" data-rm-repo="${esc(r.path)}" title="从常用列表移除（不删除本机文件）">移除</button>
                  </div>
                </div>`;
              }).join('')}
            </div>` : `<div style="font-size:11.5px;color:var(--text-3);padding:4px 0">尚未登记项目目录，点击右上角「+ 添加项目目录」或直接点上方「选择文件夹」即可。</div>`}
        </div>
        <div class="s-sec">
          <h4>常用派发指令模板（派发窗一键插入 · 支持多行）</h4>
          <div class="tpl-add-box">
            <div class="tpl-add-top">
              <input type="text" id="setNewTplLabel" class="native-input" style="flex:1;height:28px;font-size:11.5px" placeholder="短标签（如 查根因 / 按设计稿实现）" value="${ui.editingTplIdx >= 0 && tplList[ui.editingTplIdx] ? esc(tplList[ui.editingTplIdx].label || '') : ''}" />
              ${ui.editingTplIdx >= 0 ? `<button class="btn" id="btnCancelEditSetTpl" type="button" style="height:28px;font-size:11.5px;flex-shrink:0">取消编辑</button>` : ''}
              <button class="btn primary" id="btnAddSetTpl" type="button" style="height:28px;font-size:11.5px;flex-shrink:0">${ui.editingTplIdx >= 0 ? '保存修改' : '添加模板'}</button>
            </div>
            <textarea id="setNewTplText" class="native-ta tpl-edit-ta" rows="3" placeholder="输入常用指令正文（支持多行分点，例如：&#10;/goal 按照详细设计文档实现&#10;1. 完整实现功能，不要偏离&#10;2. 代码审查通过，单测全过）">${ui.editingTplIdx >= 0 && tplList[ui.editingTplIdx] ? esc(tplList[ui.editingTplIdx].text || '') : ''}</textarea>
          </div>
          <div class="ws-repo-list">
            ${tplList.map((tpl, idx) => `
              <div class="ws-repo-row${ui.editingTplIdx === idx ? ' is-default' : ''}" style="align-items:flex-start">
                <div class="ws-repo-info">
                  <span class="ws-repo-name">${esc(tpl.label)}${ui.editingTplIdx === idx ? ' <span class="ws-repo-tag is-def">编辑中</span>' : ''}</span>
                  <div class="tpl-item-text">${esc(tpl.text)}</div>
                </div>
                <div class="ws-repo-acts">
                  <button class="sb-mini-act" type="button" data-edit-set-tpl="${idx}">编辑</button>
                  <button class="sb-mini-act" type="button" data-del-set-tpl="${idx}">删除</button>
                </div>
              </div>`).join('')}
          </div>
        </div>`;
    } else if (ui.settingsTab === 'system') {
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>调度策略、安全写隔离与托盘自启</h4>
            <p>控制并发槽位上限、来源系统写权限隔离边界、自动归档、免打扰时段与系统托盘驻留行为。</p>
          </div>
          <button class="btn" id="btnCleanupWs" style="flex-shrink:0">清理过期工作目录</button>
        </div>
        <div class="s-sec">
          <h4>安全与并发</h4>
          <div class="s-row"><span>来源写权限隔离</span>
            <div class="seg-native">${[['hard_deny','硬禁写入（默认）'],['prompt_gate','卡点拦截'],['full_isolation','完全隔离']].map(([k,l]) => `<button class="${cfg.isolationPolicy===k?'active':''}" data-set-iso="${k}">${l}</button>`).join('')}</div>
          </div>
          <div class="s-row"><span>全局最大并发槽位</span><input type="number" id="setMaxConc" min="1" max="12" value="${cfg.maxConcurrency}" class="native-input" style="width:84px;height:28px" /></div>
          <div class="s-row"><span>来源自动同步周期（分钟）</span><input type="number" id="setSyncMin" min="1" max="60" value="${cfg.syncIntervalMin || 5}" class="native-input" style="width:84px;height:28px" /></div>
          <div class="s-row"><span>已完成任务工作目录保留天数</span><input type="number" id="setRetDays" min="1" max="365" value="${cfg.retentionDays || 30}" class="native-input" style="width:84px;height:28px" /></div>
          <div class="s-row">
            <span>已完成与异常记录自动归档</span>
            <select id="setAutoArchDays" class="native-sel" style="width:176px;height:28px;font-size:12px">
              ${[[3,'3 天后自动归档'],[7,'7 天后自动归档'],[14,'14 天后自动归档（推荐）'],[30,'30 天后自动归档'],[-1,'关闭自动归档']].map(([v, l]) => `<option value="${v}" ${(cfg.autoArchiveDays ?? 14) === v ? 'selected' : ''}>${l}</option>`).join('')}
            </select>
          </div>
        </div>
        <div class="s-sec">
          <h4>声音通知与事件音效</h4>
          ${(() => {
            const soundOpts = [
              ['duang', '弹跳 Duang'],
              ['pop', '轻盈气泡'],
              ['success', '完成和弦'],
              ['chime', '清脆风铃'],
              ['bell', '玻璃清音'],
              ['radar', '星舵脉冲'],
              ['alert', '柔和双响'],
              ['system', '系统默认提示音'],
              ['none', '静音（不响铃）'],
            ];
            const renderSoundRow = (label, selId, val, evKey) => `
              <div class="s-row">
                <span>${label}</span>
                <div style="display:flex;align-items:center;gap:6px">
                  <select class="native-sel" id="${selId}" style="height:26px;font-size:11.5px;min-width:144px">
                    ${soundOpts.map(([k, n]) => `<option value="${k}" ${(val || 'chime') === k ? 'selected' : ''}>${n}</option>`).join('')}
                  </select>
                  <button class="btn" type="button" data-preview-sound="${evKey}" style="height:26px;padding:0 9px;font-size:11.5px">试听</button>
                </div>
              </div>`;
            const vol = Math.max(10, Math.min(100, cfg.soundVolume ?? 80));
            const sndOn = cfg.soundEnabled !== false;
            return `
              <div class="s-row"><span>开启声音通知（支持后台托盘响铃，夜间免打扰自动静音）</span><button class="sw ${sndOn ? 'on' : ''}" id="setSoundEnabled"></button></div>
              <div class="s-row">
                <span>提示音量</span>
                <div style="display:flex;align-items:center;gap:8px;min-width:210px">
                  <input type="range" id="setSoundVol" min="10" max="100" step="5" value="${vol}" style="flex:1;accent-color:var(--accent)" />
                  <span id="setSoundVolLbl" style="width:36px;text-align:right;font-family:var(--font-mono);font-size:11.5px;color:var(--text-2)">${vol}%</span>
                </div>
              </div>
              ${renderSoundRow('收到新任务提示音', 'setSoundIncoming', cfg.soundIncoming || 'duang', 'incoming')}
              ${renderSoundRow('任务完成 / 待验收提示音', 'setSoundCompleted', cfg.soundCompleted || 'success', 'completed')}
              ${renderSoundRow('待我处理 / 异常中断提示音', 'setSoundAttention', cfg.soundAttention || 'alert', 'attention')}
            `;
          })()}
        </div>
        <div class="s-sec">
          <h4>通知免打扰、新待办提示与托盘自启</h4>
          <div class="s-row"><span>新待办右下角提示自动消失时长（秒，默认 5，0=手动关闭）</span><div style="display:flex;align-items:center;gap:6px"><input type="number" id="setIncomingToastSec" min="0" max="60" value="${cfg.incomingToastSec ?? 5}" class="native-input" style="width:84px;height:28px" /><button class="btn" type="button" id="btnPreviewIncomingFx" style="height:28px;padding:0 10px;font-size:11.5px">预览飞入动效</button></div></div>
          <div class="s-row"><span>夜间免打扰时段</span><div style="display:flex;align-items:center;gap:6px"><input class="native-input" id="setDndStart" style="width:72px;height:26px;font-size:11.5px;font-family:var(--font-mono)" value="${esc(cfg.dndStart || '22:00')}" /><span>–</span><input class="native-input" id="setDndEnd" style="width:72px;height:26px;font-size:11.5px;font-family:var(--font-mono)" value="${esc(cfg.dndEnd || '08:00')}" /><button class="sw ${cfg.dndEnabled ? 'on' : ''}" id="setDnd"></button></div></div>
          <div class="s-row"><span>开机自启（默认开）</span><button class="sw ${cfg.autostartEnabled ? 'on' : ''}" id="setAuto"></button></div>
          <div class="s-row"><span>开机自启时静默最小化到系统托盘</span><button class="sw ${cfg.autostartSilent ? 'on' : ''}" id="setAutoSilent"></button></div>
          <div class="s-row"><span>点击窗口关闭按钮时隐藏到系统托盘</span><button class="sw ${cfg.closeToTray ? 'on' : ''}" id="setCloseTray"></button></div>
          <div class="s-row"><span>点击最小化按钮时隐藏到系统托盘</span><button class="sw ${cfg.minimizeToTray ? 'on' : ''}" id="setMinTray"></button></div>
        </div>`;
    } else if (ui.settingsTab === 'about') {
      if (!ui.appInfo) loadAppInfo();
      const info = ui.appInfo || { version: '0.1.0', goos: '-', goarch: '-', mode: 'installed', repo: 'fengzhangxian/StarHelm', repoUrl: 'https://github.com/fengzhangxian/StarHelm', releasesUrl: 'https://github.com/fengzhangxian/StarHelm/releases', license: 'Apache-2.0', commit: 'dev', buildDate: '', dataDir: '' };
      const upd = ui.updateInfo;
      const prog = ui.updateProgress;
      const modeLbl = info.portable ? '免安装便携版' : '标准安装版';
      const osLbl = info.goos === 'darwin' ? 'macOS' : info.goos === 'windows' ? 'Windows' : (info.goos || '-');
      let updBadge = `<span class="dash-pill">尚未检查</span>`;
      if (ui.updateChecking) updBadge = `<span class="dash-pill accent">正在连接 GitHub...</span>`;
      else if (ui.updateError) updBadge = `<span class="dash-pill warn">检查失败</span>`;
      else if (upd?.hasUpdate) updBadge = `<span class="dash-pill ok">发现新版本 v${esc(upd.latestVersion)}</span>`;
      else if (upd) updBadge = `<span class="dash-pill ok">已是最新版本</span>`;

      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>关于星舵 StarHelm 与自动更新</h4>
            <p>跨平台多智能体任务调度桌面端，开源托管于 GitHub，支持从 GitHub Releases 自动检查并安装更新。</p>
          </div>
          <div style="display:flex;gap:6px;flex-shrink:0">
            <button class="btn" type="button" data-open-url="${esc(info.repoUrl)}">GitHub 仓库</button>
            <button class="btn" type="button" data-open-url="${esc(info.releasesUrl)}">Releases</button>
          </div>
        </div>
        <div class="about-hero">
          <div class="about-crest">
            <svg width="34" height="34" viewBox="0 0 128 128" fill="none">
              <path d="M64 14V38M64 90V114M14 64H38M90 64H114" stroke="var(--accent)" stroke-width="8" stroke-linecap="round"/>
              <circle cx="64" cy="64" r="36" stroke="var(--text-2)" stroke-opacity="0.6" stroke-width="5"/>
              <path d="M64 44L84 64L64 84L44 64L64 44Z" fill="var(--accent)"/>
            </svg>
          </div>
          <div class="about-meta">
            <div class="about-meta-title">
              <strong>星舵 StarHelm</strong>
              <span class="dash-pill accent" id="aboutVersionPill">v${esc(info.version)}</span>
              <span class="dash-pill">${esc(modeLbl)}</span>
              <span class="dash-pill">${esc(info.license || 'Apache-2.0')}</span>
            </div>
            <div style="font-size:12px;color:var(--text-2)">汇聚钉钉 / 滴答清单 / 云效待办，驱动本地 Claude Code、Codex、Orca、Antigravity 与 T3 Code 协同交付。</div>
          </div>
        </div>
        <div class="about-kv-grid">
          <div class="about-kv-item"><span>当前平台与架构</span><strong>${esc(osLbl)} / ${esc(info.goarch)}</strong></div>
          <div class="about-kv-item"><span>构建版本 / 日期</span><strong>${esc(info.commit || 'dev')}${info.buildDate ? ' · ' + esc(info.buildDate) : ''}</strong></div>
          <div class="about-kv-item"><span>开源仓库</span><strong>${esc(info.repo)}</strong></div>
          <div class="about-kv-item">
            <span style="display:flex;justify-content:space-between;align-items:center">
              <span>本地数据目录</span>
              <button type="button" class="sb-mini-act" id="btnAboutOpenDataDir">打开目录</button>
            </span>
            <strong title="${esc(info.dataDir || '')}">${esc(info.dataDir || '自动定位')}</strong>
          </div>
        </div>
        <div class="about-upd-card">
          <div class="about-upd-hd">
            <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
              <strong style="font-size:13px;color:var(--text-1)">软件更新（GitHub Releases）</strong>
              ${updBadge}
            </div>
            <div style="display:flex;gap:6px">
              <button type="button" class="btn" id="btnCheckUpdate" ${ui.updateChecking || ui.updateInstalling ? 'disabled' : ''}>${ui.updateChecking ? '检查中...' : '检查更新'}</button>
              ${upd?.hasUpdate ? (
                upd.assetUrl && upd.installKind !== 'browser_only'
                  ? `<button type="button" class="btn primary" id="btnInstallUpdate" ${ui.updateInstalling ? 'disabled' : ''}>${ui.updateInstalling ? '更新中...' : `下载并更新 v${esc(upd.latestVersion)}`}</button>`
                  : `<button type="button" class="btn primary" data-open-url="${esc(upd.releaseUrl || info.releasesUrl)}">前往 GitHub 下载</button>`
              ) : ''}
            </div>
          </div>
          ${ui.updateError ? `<div style="font-size:12px;color:var(--warn)">${esc(ui.updateError)}</div>` : ''}
          ${upd?.hasUpdate ? `
            <div style="font-size:11.5px;color:var(--text-2)">
              匹配安装包：<code class="inline-code">${esc(upd.assetName || '需前往 Releases 手动选择')}</code>
              ${upd.assetSize ? ` · ${fmtBytes(upd.assetSize)}` : ''}
              ${upd.checksumUrl ? ' · 支持 SHA-256 完整性校验' : ''}
            </div>` : (upd ? `<div style="font-size:11.5px;color:var(--text-3)">当前版本 v${esc(upd.currentVersion)} 已与 GitHub 最新版本 v${esc(upd.latestVersion)} 一致。</div>` : `<div style="font-size:11.5px;color:var(--text-3)">支持自动匹配当前系统与运行模式（${esc(modeLbl)}），下载后自动校验 SHA-256 并升级。</div>`)}
          ${(ui.updateInstalling || prog) ? `
            <div class="about-upd-prog">
              <div style="display:flex;justify-content:space-between;font-size:11.5px;color:var(--text-2)">
                <span id="aboutUpdTxt">${esc(prog?.message || '正在准备下载...')}</span>
                <span id="aboutUpdPct" style="font-family:var(--font-mono)">${prog?.percent ?? 0}%</span>
              </div>
              <div class="about-upd-track"><div class="about-upd-fill" id="aboutUpdBar" style="width:${prog?.percent ?? 0}%"></div></div>
            </div>` : ''}
          ${upd?.releaseNotes ? `<div class="about-notes-box">${renderMarkdown(upd.releaseNotes)}</div>` : ''}
        </div>`;
    }
    const targetPane = $('#settingsPane');
    targetPane.innerHTML = pane;
    targetPane.dataset.tab = ui.settingsTab;
    targetPane.scrollTop = prevScroll;
  }

  async function loadAppInfo() {
    try {
      const info = await callBackend('appInfo');
      if (info) {
        ui.appInfo = info;
        if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'about') {
          renderSettingsModal();
        }
      }
    } catch {}
  }

  async function runCheckUpdate(silent) {
    if (ui.updateChecking) return;
    ui.updateChecking = true;
    if (!silent) ui.updateError = '';
    if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'about') renderSettingsModal();
    try {
      const res = await callBackend('checkUpdate');
      ui.updateInfo = res;
      ui.updateError = '';
      const dot = $('#railUpdateDot');
      if (dot) dot.style.display = res?.hasUpdate ? 'block' : 'none';
      if (!silent) {
        toast(res?.hasUpdate ? `发现新版本 v${res.latestVersion}，可在「关于与更新」一键升级` : `当前已是最新版本 v${res?.currentVersion || ui.appInfo?.version || ''}`);
      }
    } catch (err) {
      if (!silent) {
        ui.updateError = String(err?.message || err || '检查更新失败');
        toast('检查更新失败：' + ui.updateError);
      }
    } finally {
      ui.updateChecking = false;
      if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
    }
  }

  function isEditingInSettingsPane() {
    const ae = document.activeElement;
    return Boolean(ae && ae.closest?.('#settingsPane') && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.tagName === 'SELECT'));
  }

  async function runCheckStationUpdates(force) {
    if (ui.stationUpdatesChecking) return;
    ui.stationUpdatesChecking = true;
    ui.stationUpdatesAutoChecked = true;
    const isStationsOpen = () => $('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'stations';
    if (isStationsOpen()) {
      if (!isEditingInSettingsPane()) {
        captureActiveSettingsTab();
        renderSettingsModal();
      } else {
        const btn = $('#btnCheckStationUpdates');
        if (btn) { btn.disabled = true; btn.textContent = '检查更新中…'; }
      }
    }
    try {
      const res = await callBackend('checkStationUpdates', { force: Boolean(force) });
      if (res?.snapshot) setSnapshot(res.snapshot);
      if (force) {
        const list = res?.stations || res?.snapshot?.stations || [];
        const updatable = list.filter(s => s.ready && s.hasUpdate);
        toast(updatable.length
          ? `发现 ${updatable.length} 个智能体工位可更新：${updatable.map(s => s.name).join('、')}`
          : '已检查全部智能体工位，当前已安装版本均为最新');
      }
    } catch (err) {
      if (force) toast('检查工位更新失败：' + (err?.message || err));
    } finally {
      ui.stationUpdatesChecking = false;
      if (isStationsOpen()) {
        if (!isEditingInSettingsPane()) {
          captureActiveSettingsTab();
          renderSettingsModal();
        } else {
          const btn = $('#btnCheckStationUpdates');
          if (btn) { btn.disabled = false; btn.textContent = '检查更新'; }
        }
      }
    }
  }

  async function saveCurrentSettings(mutate) {
    if (!ui.snap?.settings) return false;
    const seq = ++ui.saveSeq;
    const modalOpen = $('#settingsModal').classList.contains('open');
    const prevDraft = (modalOpen && ui.settingsDraft) ? JSON.parse(JSON.stringify(ui.settingsDraft)) : null;
    const next = (modalOpen && ui.settingsDraft)
      ? JSON.parse(JSON.stringify(captureActiveSettingsTab()))
      : JSON.parse(JSON.stringify(ui.snap.settings));
    if (mutate) mutate(next);
    applyAppearance(next);
    if (modalOpen) {
      ui.settingsDraft = JSON.parse(JSON.stringify(next));
      renderSettingsModal();
    }
    try {
      const snap = await callBackend('saveSettings', next);
      if (seq !== ui.saveSeq) return false;
      if ($('#settingsModal').classList.contains('open')) {
        const ae = document.activeElement;
        const typingInSettings = ae && ae.closest?.('#settingsPane') && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA');
        if (!typingInSettings) {
          ui.settingsDraft = JSON.parse(JSON.stringify(snap.settings));
        }
        setSnapshot(snap);
        if (!typingInSettings) renderSettingsModal();
      } else {
        ui.settingsDraft = null;
        setSnapshot(snap);
      }
      return true;
    } catch (err) {
      if (modalOpen && prevDraft) {
        ui.settingsDraft = prevDraft;
        applyAppearance(prevDraft);
        renderSettingsModal();
      } else if (ui.snap?.settings) {
        applyAppearance(ui.snap.settings);
      }
      toast('保存设置失败：' + (err?.message || err));
      return false;
    }
  }

  // Silky 60-144fps Pointer-Events Drag Engine (zero forced reflow per pointermove/frame!)
  // Spatial Zone Split: Left Sidebar = Append into Active Task (no dock flash), Right Canvas = Workstation Dock Dispatch + Top Quick-Append Strip.
  const drag = {
    pending:false, active:false, startX:0, startY:0, tx:0, ty:0, cx:0, cy:0,
    scale:1, tScale:1, rot:0, ids:[], rect:null, els:[], floatEl:null,
    subEl:null, liveTargetEl:null, floatW:236, floatH:66,
    bays:[], dockAppendPills:[], taskTargets:[],
    sidebarRect:null, sbScrollRect:null, hasAnyAppendTarget:false, hasReadyStation:false, dockOpen:false,
    sidebarGeomDirty:false, lastHitTs:0, lastFrameTs:0,
    raf:0, bay:null, hatch:null, appendTaskId:null, appendSource:null, bayRefreshTimer:0
  };
  let suppressClick = false;

  function cacheDragSidebarTargets() {
    const sb = $('#taskSidebar');
    const sc = $('#sbScroll');
    drag.sidebarRect = sb ? sb.getBoundingClientRect() : null;
    drag.sbScrollRect = sc ? sc.getBoundingClientRect() : null;
    const targets = [];
    const keptIds = new Set();
    if (sc && drag.sbScrollRect) {
      const clipTop = drag.sbScrollRect.top;
      const clipBottom = drag.sbScrollRect.bottom;
      sc.querySelectorAll('.row-item[data-append-target]').forEach(el => {
        const id = el.dataset.appendTarget;
        if (!id || drag.ids.includes(id)) return;
        const r = el.getBoundingClientRect();
        if (r.bottom <= clipTop + 2 || r.top >= clipBottom - 2 || r.width <= 0 || r.height <= 0) return;
        const t = (ui.snap?.tasks || []).find(x => x.id === id);
        keptIds.add(id);
        targets.push({
          el,
          id,
          title: t?.title || el.querySelector('.ri-title')?.textContent?.trim() || id,
          rect: {
            left: r.left,
            right: r.right,
            top: Math.max(r.top, clipTop),
            bottom: Math.min(r.bottom, clipBottom),
            cx: r.left + r.width / 2,
            cy: r.top + r.height / 2
          }
        });
      });
      // Ensure cards that scrolled offscreen never keep a stuck .is-append-target highlight
      sc.querySelectorAll('.row-item.is-append-target').forEach(el => {
        const id = el.dataset.appendTarget;
        if (!keptIds.has(id) || id !== drag.appendTaskId) el.classList.remove('is-append-target');
      });
    }
    drag.taskTargets = targets;
    drag.sidebarGeomDirty = false;
  }

  function cacheDragDockGeometry() {
    const bays = [];
    document.querySelectorAll('#dockOverlay .ws-bay').forEach(el => {
      const rect = el.getBoundingClientRect();
      const hatches = [];
      el.querySelectorAll('.ws-hatch').forEach(h => {
        hatches.push({ el: h, hatch: h.dataset.hatch, rect: h.getBoundingClientRect() });
      });
      bays.push({ el, id: el.dataset.launchPod, ready: el.dataset.ready === '1', rect, hatches });
    });
    const pills = [];
    document.querySelectorAll('#dockOverlay .dock-append-pill[data-dock-append]').forEach(el => {
      const r = el.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0) return;
      pills.push({
        el,
        id: el.dataset.dockAppend,
        title: el.dataset.appendTitle || el.querySelector('.dap-title')?.textContent?.trim() || '',
        rect: r
      });
    });
    drag.bays = bays;
    drag.dockAppendPills = pills;
    drag.liveTargetEl = $('#dockLiveTarget');
  }

  function clearSidebarAppendHighlight() {
    document.querySelectorAll('#sbScroll .row-item.is-append-target').forEach(el => {
      el.classList.remove('is-append-target');
    });
  }

  function defaultDragSubHint() {
    if (!drag.dockOpen && drag.hasAnyAppendTarget) {
      if (!drag.hasReadyStation) {
        return drag.ids.length >= 2 ? `拖到进行中任务批量追加 ${drag.ids.length} 项` : '拖到进行中任务即可追加到该会话';
      }
      return drag.ids.length >= 2
        ? `拖到进行中任务追加 ${drag.ids.length} 项 · 向右拖出派发`
        : '拖到进行中任务可追加 · 向右拖出派发到新工位';
    }
    return '拖入就绪工位，松手后补充信息';
  }

  function openDragDockZone() {
    if (drag.dockOpen) return;
    if (!(ui.snap?.stations || []).some(s => s.ready)) return;
    drag.dockOpen = true;
    clearSidebarAppendHighlight();
    if (drag.appendSource === 'sidebar') {
      drag.appendTaskId = null;
      drag.appendSource = null;
    }
    document.body.classList.add('is-drag-dock-zone');
    openDockOverlay(drag.ids, false);
    cacheDragDockGeometry();
    if (drag.bayRefreshTimer) clearTimeout(drag.bayRefreshTimer);
    // Refresh cached rects once after the 160ms dock-sheet entrance settles so hit boxes are pixel-exact
    drag.bayRefreshTimer = setTimeout(() => { if (drag.active && drag.dockOpen) cacheDragDockGeometry(); }, 180);
    if (drag.subEl && !drag.bay && !drag.appendTaskId) drag.subEl.textContent = defaultDragSubHint();
  }

  function closeDragDockZone() {
    if (!drag.dockOpen) return;
    if (drag.bayRefreshTimer) { clearTimeout(drag.bayRefreshTimer); drag.bayRefreshTimer = 0; }
    drag.dockOpen = false;
    drag.bay = null;
    drag.hatch = null;
    if (drag.appendSource === 'dock') {
      drag.appendTaskId = null;
      drag.appendSource = null;
    }
    drag.bays = [];
    drag.dockAppendPills = [];
    drag.liveTargetEl = null;
    document.body.classList.remove('is-drag-dock-zone');
    closeDockOverlay();
    cacheDragSidebarTargets();
    if (drag.floatEl) {
      drag.floatEl.classList.remove('is-locked', 'is-locked-append');
      if (drag.subEl) drag.subEl.textContent = defaultDragSubHint();
    }
  }

  function updateDragZone(px) {
    if (!drag.active) return;
    const edgeX = drag.sidebarRect ? drag.sidebarRect.right : 300;
    if (!drag.dockOpen && px > edgeX - 8) {
      openDragDockZone();
    } else if (drag.dockOpen && drag.hasAnyAppendTarget && px < edgeX - 24) {
      closeDragDockZone();
    }
  }

  function makeFloat(ids, initialHint) {
    const first = (ui.snap.tasks || []).find(x => x.id === ids[0]);
    const multi = ids.length >= 2;
    const w = document.createElement('div');
    w.className = 'drag-float';
    w.innerHTML = `${multi ? '<div class="df-back l2"></div><div class="df-back l1"></div>' : ''}<div class="df-card"><div class="df-top"><span>${multi ? '批量任务组' : esc(first?.srcLbl || '待派发')}</span>${multi ? `<span class="df-cnt">×${ids.length}</span>` : ''}</div><div class="df-title">${multi ? `${esc(first?.title || '')} 等 ${ids.length} 项` : esc(first?.title || '')}</div><div class="df-sub" id="dfSub">${esc(initialHint || '拖入就绪工位，松手后补充信息')}</div></div>`;
    document.body.appendChild(w);
    return w;
  }

  function hitTestCached(px, py) {
    let bay = null, hatch = null, appendTaskId = null, appendSource = null, appendTitle = '';

    if (!drag.dockOpen) {
      // Zone 1: Left Sidebar Append Targets (strictly mutually exclusive with dock)
      for (let i = 0; i < drag.taskTargets.length; i++) {
        const tgt = drag.taskTargets[i];
        const r = tgt.rect;
        if (px >= r.left && px <= r.right && py >= r.top && py <= r.bottom) {
          appendTaskId = tgt.id;
          appendSource = 'sidebar';
          appendTitle = tgt.title;
          break;
        }
      }
    } else {
      // Zone 2: Dock Overlay — top quick-append pills checked first, then workstation bays
      for (let i = 0; i < drag.dockAppendPills.length; i++) {
        const p = drag.dockAppendPills[i];
        const r = p.rect;
        if (px >= r.left && px <= r.right && py >= r.top && py <= r.bottom) {
          appendTaskId = p.id;
          appendSource = 'dock';
          appendTitle = p.title;
          break;
        }
      }
      if (!appendTaskId) {
        for (let i = 0; i < drag.bays.length; i++) {
          const b = drag.bays[i];
          if (!b.ready) continue;
          const r = b.rect;
          if (px >= r.left && px <= r.right && py >= r.top && py <= r.bottom) {
            bay = b.id;
            for (let j = 0; j < b.hatches.length; j++) {
              const hr = b.hatches[j].rect;
              if (px >= hr.left && px <= hr.right && py >= hr.top && py <= hr.bottom) {
                hatch = b.hatches[j].hatch;
                break;
              }
            }
            break;
          }
        }
      }
    }

    if (bay === drag.bay && hatch === drag.hatch && appendTaskId === drag.appendTaskId && appendSource === drag.appendSource) return;
    drag.bay = bay;
    drag.hatch = hatch;
    drag.appendTaskId = appendTaskId;
    drag.appendSource = appendSource;
    drag.tScale = (bay || appendTaskId) ? 0.93 : 1;

    // Only mutate DOM classes & hint text when the hovered target actually changes!
    for (let i = 0; i < drag.taskTargets.length; i++) {
      const tgt = drag.taskTargets[i];
      tgt.el.classList.toggle('is-append-target', appendSource === 'sidebar' && tgt.id === appendTaskId);
    }
    for (let i = 0; i < drag.dockAppendPills.length; i++) {
      const p = drag.dockAppendPills[i];
      p.el.classList.toggle('is-target', appendSource === 'dock' && p.id === appendTaskId);
    }
    for (let i = 0; i < drag.bays.length; i++) {
      const b = drag.bays[i];
      const isTarget = Boolean(bay && b.id === bay && b.ready);
      b.el.classList.toggle('is-target', isTarget);
      for (let j = 0; j < b.hatches.length; j++) {
        const h = b.hatches[j];
        h.el.classList.toggle('hatch-hot', isTarget && hatch === h.hatch);
      }
    }
    if (drag.floatEl) {
      drag.floatEl.classList.toggle('is-locked', Boolean(bay));
      drag.floatEl.classList.toggle('is-locked-append', Boolean(appendTaskId));
      let hint = '';
      if (appendTaskId) {
        const shortTitle = appendTitle.length > 18 ? appendTitle.slice(0, 18) + '…' : appendTitle;
        hint = drag.ids.length >= 2
          ? `→ 追加 ${drag.ids.length} 项到「${shortTitle}」· 松手确认`
          : `→ 追加到「${shortTitle}」· 松手确认`;
      } else if (bay) {
        const st = (ui.snap.stations || []).find(s => s.id === bay);
        if (st) {
          hint = drag.ids.length >= 2
            ? (hatch === 'split' ? `→ ${st.name} · 拆成独立任务` : `→ ${st.name} · 合并一次做完`)
            : `→ ${st.name} · 松手补充信息再启动`;
        }
      }
      if (drag.subEl) drag.subEl.textContent = hint || defaultDragSubHint();
      if (drag.liveTargetEl) drag.liveTargetEl.textContent = hint;
    }
  }

  function tick(now) {
    if (!drag.active || !drag.floatEl) return;
    const dt = drag.lastFrameTs ? Math.min(0.05, Math.max(0.004, (now - drag.lastFrameTs) / 1000)) : 0.016;
    drag.lastFrameTs = now;

    // Smooth sidebar edge auto-scroll when dragging near top/bottom of #sbScroll in append zone
    if (!drag.dockOpen && drag.sbScrollRect) {
      const sr = drag.sbScrollRect;
      if (drag.tx >= sr.left && drag.tx <= sr.right) {
        const edge = 46;
        let delta = 0;
        if (drag.ty < sr.top + edge && drag.ty >= sr.top - 24) {
          const ratio = Math.min(1, Math.max(0.15, (sr.top + edge - drag.ty) / edge));
          delta = -Math.round(9 * ratio * (dt * 60));
        } else if (drag.ty > sr.bottom - edge && drag.ty <= sr.bottom + 24) {
          const ratio = Math.min(1, Math.max(0.15, (drag.ty - (sr.bottom - edge)) / edge));
          delta = Math.round(9 * ratio * (dt * 60));
        }
        if (delta !== 0) {
          const sc = $('#sbScroll');
          if (sc) {
            const before = sc.scrollTop;
            sc.scrollTop = before + delta;
            if (sc.scrollTop !== before) {
              drag.sidebarGeomDirty = true;
            }
          }
        }
      }
      if (drag.sidebarGeomDirty) {
        cacheDragSidebarTargets();
      }
    }

    // Pure in-memory hit test synchronized with display refresh rate (zero DOM reads!)
    hitTestCached(drag.tx, drag.ty);

    const w = drag.floatW, h = drag.floatH;
    const ax = drag.tx;
    const ay = Math.max(44, drag.ty - h * 0.58 - 10);
    const dx = ax - drag.cx, dy = ay - drag.cy;
    // Frame-rate-independent exponential spring damping (silky on 60Hz, 120Hz, 144Hz alike)
    const posK = 1 - Math.exp(-dt * 26);
    const rotK = 1 - Math.exp(-dt * 20);
    drag.cx += dx * posK;
    drag.cy += dy * posK;
    drag.scale += (drag.tScale - drag.scale) * rotK;
    const targetRot = Math.max(-5.5, Math.min(5.5, dx * 0.14));
    drag.rot += (targetRot - drag.rot) * rotK;
    drag.floatEl.style.transform = `translate3d(${(drag.cx - w * 0.5).toFixed(1)}px, ${drag.cy.toFixed(1)}px, 0) rotate(${drag.rot.toFixed(2)}deg) scale(${drag.scale.toFixed(3)})`;
    drag.raf = requestAnimationFrame(tick);
  }

  function finishDrag(cancel) {
    if (drag.bayRefreshTimer) { clearTimeout(drag.bayRefreshTimer); drag.bayRefreshTimer = 0; }
    if (drag.finishTimer) {
      clearTimeout(drag.finishTimer);
      if (typeof drag.cancelFinish === 'function') drag.cancelFinish();
      else { drag.finishTimer = 0; closeDockOverlay(); }
    }
    if (!drag.pending && !drag.active) return;
    if (!cancel && drag.active) hitTestCached(drag.tx, drag.ty);
    const wasActive = drag.active;
    const bay = cancel ? null : drag.bay;
    const hatch = cancel ? null : drag.hatch;
    const appendTaskId = cancel ? null : drag.appendTaskId;
    const appendSource = cancel ? null : drag.appendSource;
    const ids = [...drag.ids], fl = drag.floatEl, orig = drag.rect, els = [...drag.els];
    const targetBayObj = bay ? drag.bays.find(b => b.id === bay) : null;
    const targetAppendObj = appendTaskId
      ? (appendSource === 'dock'
        ? drag.dockAppendPills.find(p => p.id === appendTaskId)
        : drag.taskTargets.find(t => t.id === appendTaskId))
      : null;
    const fw = drag.floatW || 236;
    cancelAnimationFrame(drag.raf);
    clearSidebarAppendHighlight();
    drag.pending = drag.active = false; drag.floatEl = null; drag.subEl = null; drag.liveTargetEl = null;
    drag.ids = []; drag.els = []; drag.bays = []; drag.dockAppendPills = []; drag.taskTargets = [];
    drag.sidebarRect = null; drag.sbScrollRect = null; drag.hasAnyAppendTarget = false; drag.hasReadyStation = false; drag.dockOpen = false;
    drag.sidebarGeomDirty = false;
    drag.bay = drag.hatch = drag.appendTaskId = drag.appendSource = null; drag.lastFrameTs = 0;
    document.body.classList.remove('is-pointer-dragging', 'is-drag-has-append', 'is-drag-has-dock', 'is-drag-dock-zone');
    const flushDeferredSidebar = () => {
      if (drag.active) return;
      if (ui.deferredSidebarRender) {
        ui.deferredSidebarRender = false;
        if (getActivePanel().hasTaskSidebar) renderSidebar();
      }
    };
    if (!wasActive) { flushDeferredSidebar(); return; }
    suppressClick = true; setTimeout(() => suppressClick = false, 60);

    if (appendTaskId && fl && !document.querySelector('.modal-layer.open')) {
      const r = targetAppendObj ? targetAppendObj.rect : document.querySelector(`#sbScroll .row-item[data-append-target="${CSS.escape(appendTaskId)}"]`)?.getBoundingClientRect();
      if (r) {
        const cx = typeof r.cx === 'number' ? r.cx : (r.left + r.width / 2);
        const cy = typeof r.cy === 'number' ? r.cy : (r.top + r.height / 2);
        fl.style.transition = 'transform 0.17s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.15s ease';
        fl.style.transform = `translate3d(${(cx - fw / 2).toFixed(1)}px, ${(cy - 30).toFixed(1)}px, 0) scale(0.32)`;
        fl.style.opacity = '0';
      }
      const sbRow = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(appendTaskId)}"]`);
      if (sbRow) {
        sbRow.classList.remove('just-appended-pulse');
        void sbRow.offsetWidth;
        sbRow.classList.add('just-appended-pulse');
        setTimeout(() => sbRow.classList.remove('just-appended-pulse'), 580);
      }
      const cleanupFinish = () => {
        drag.finishTimer = 0;
        drag.cancelFinish = null;
        fl.remove();
        els.forEach(x => x.classList.remove('drag-origin-ghost'));
        closeDockOverlay();
        flushDeferredSidebar();
      };
      drag.cancelFinish = cleanupFinish;
      drag.finishTimer = setTimeout(() => { cleanupFinish(); openAppendSubtasksModal(appendTaskId, ids); }, 175);
    } else if (bay && fl && !document.querySelector('.modal-layer.open')) {
      const r = targetBayObj ? targetBayObj.rect : document.querySelector(`#dockOverlay .ws-bay[data-launch-pod="${CSS.escape(bay)}"]`)?.getBoundingClientRect();
      if (r) {
        fl.style.transition = 'transform 0.18s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.16s ease';
        fl.style.transform = `translate3d(${(r.left + r.width/2 - fw/2).toFixed(1)}px, ${(r.top + r.height/2 - 33).toFixed(1)}px, 0) scale(0.35)`;
        fl.style.opacity = '0';
      }
      const cleanupFinish = () => {
        drag.finishTimer = 0;
        drag.cancelFinish = null;
        fl.remove();
        els.forEach(x => x.classList.remove('drag-origin-ghost'));
        closeDockOverlay();
        flushDeferredSidebar();
      };
      drag.cancelFinish = cleanupFinish;
      drag.finishTimer = setTimeout(() => { cleanupFinish(); openDispatchModal(ids, bay, hatch || 'merge'); }, 185);
    } else if (fl) {
      closeDockOverlay();
      fl.style.transition = 'transform 0.18s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.16s ease';
      if (orig) fl.style.transform = `translate3d(${orig.left.toFixed(1)}px, ${orig.top.toFixed(1)}px, 0) scale(0.95)`;
      fl.style.opacity = '0';
      setTimeout(() => { fl.remove(); els.forEach(x => { if (!drag.els.includes(x)) x.classList.remove('drag-origin-ghost'); }); flushDeferredSidebar(); }, 190);
    } else {
      flushDeferredSidebar();
    }
  }

  document.addEventListener('pointerdown', e => {
    if (drag.finishTimer) {
      clearTimeout(drag.finishTimer);
      if (typeof drag.cancelFinish === 'function') drag.cancelFinish();
      else { drag.finishTimer = 0; closeDockOverlay(); }
    }
    if (e.button !== 0 || e.target.closest('button,input,select,textarea') || document.querySelector('.modal-layer.open')) return;
    const b = e.target.closest('[data-drag-batch]'), c = e.target.closest('[data-drag]');
    if (!b && !c) return;
    drag.pending = true; drag.active = false; drag.startX = e.clientX; drag.startY = e.clientY;
    drag.rect = (b || c).getBoundingClientRect();
    if (b) { drag.ids = [...ui.batchChecked]; drag.els = [...drag.ids.map(id => document.querySelector(`[data-drag="${CSS.escape(id)}"]`)).filter(Boolean), b]; }
    else {
      const id = c.dataset.drag;
      drag.ids = ui.batchChecked.includes(id) && ui.batchChecked.length >= 2 ? [...ui.batchChecked] : [id];
      drag.els = drag.ids.map(i => document.querySelector(`[data-drag="${CSS.escape(i)}"]`)).filter(Boolean);
    }
  });
  document.addEventListener('pointermove', e => {
    if (!drag.pending && !drag.active) return;
    // Cancel ghost cleanly if mouse button was released outside WebView2 or a modal opened mid-drag
    if ((e.buttons & 1) === 0 || document.querySelector('.modal-layer.open')) {
      finishDrag(true);
      return;
    }
    if (!drag.active) {
      if (Math.hypot(e.clientX - drag.startX, e.clientY - drag.startY) <= 6) return;
      const hasReadyStation = (ui.snap?.stations || []).some(s => s.ready);
      const hasAppendable = (ui.snap?.tasks || []).some(t => isAppendableTask(t) && !drag.ids.includes(t.id));
      if (!hasReadyStation && !hasAppendable) {
        drag.pending = false;
        drag.ids = [];
        drag.els = [];
        toast('暂无已安装的智能体工位，请先在设置中安装');
        ui.dockPreviewOpen = true;
        openDockOverlay([], true);
        return;
      }
      drag.active = true; ui.dockPreviewOpen = false;
      drag.hasReadyStation = hasReadyStation;
      drag.dockOpen = false;
      cacheDragSidebarTargets();
      const hasVisibleSidebarTarget = drag.taskTargets.length > 0;
      // Only stay in Zone 1 when there is an actual visible append target in #sbScroll (or no stations ready)
      drag.hasAnyAppendTarget = hasVisibleSidebarTarget || (!hasReadyStation && hasAppendable);
      document.body.classList.add('is-pointer-dragging');
      if (drag.hasAnyAppendTarget) document.body.classList.add('is-drag-has-append');
      if (hasReadyStation) document.body.classList.add('is-drag-has-dock');
      drag.els.forEach(x => x.classList.add('drag-origin-ghost'));
      const edgeX = drag.sidebarRect ? drag.sidebarRect.right : 300;
      const openDockImmediately = hasReadyStation && (!drag.hasAnyAppendTarget || e.clientX > edgeX - 8);
      if (!openDockImmediately && $('#dockOverlay')?.classList.contains('open')) {
        closeDockOverlay();
      }
      const initHint = openDockImmediately ? '拖入就绪工位，松手后补充信息' : defaultDragSubHint();
      drag.floatEl = makeFloat(drag.ids, initHint);
      drag.subEl = drag.floatEl.querySelector('#dfSub');
      drag.floatW = drag.floatEl.offsetWidth || 236;
      drag.floatH = drag.floatEl.offsetHeight || 66;
      drag.cx = drag.tx = e.clientX;
      drag.ty = e.clientY;
      drag.cy = Math.max(44, e.clientY - drag.floatH * 0.58 - 10);
      drag.scale = 0.96; drag.tScale = 1; drag.rot = 0; drag.lastFrameTs = 0;
      drag.floatEl.style.transform = `translate3d(${(drag.cx - drag.floatW * 0.5).toFixed(1)}px, ${drag.cy.toFixed(1)}px, 0) scale(0.96)`;
      if (openDockImmediately) {
        openDragDockZone();
      }
      drag.raf = requestAnimationFrame(tick);
      return;
    }
    // Hot path: update target coordinates + spatial zone switch + pure in-memory cached hit-test!
    drag.tx = e.clientX; drag.ty = e.clientY;
    updateDragZone(drag.tx);
    hitTestCached(drag.tx, drag.ty);
  }, { passive: true });
  document.addEventListener('pointerup', () => finishDrag(false));
  document.addEventListener('pointercancel', () => finishDrag(true));
  window.addEventListener('blur', () => finishDrag(true));
  window.addEventListener('resize', () => {
    if (!drag.active) return;
    cacheDragSidebarTargets();
    if (drag.dockOpen) cacheDragDockGeometry();
  }, { passive: true });
  $('#sbScroll')?.addEventListener('scroll', () => {
    if (drag.active && !drag.dockOpen) drag.sidebarGeomDirty = true;
  }, { passive: true });

  // Global Click Delegation
  document.addEventListener('click', async e => {
    if (suppressClick) return;
    if ((ui.sortPanelOpen || ui.filterPanelOpen) && !e.target.closest('.sb-filter-bar')) {
      closeSidebarPopovers();
    }
    const id = e.target.id;

    const quickDueBtn = e.target.closest?.('[data-quick-due-btn]');
    if (quickDueBtn) {
      e.stopPropagation();
      openQuickDuePicker(quickDueBtn, quickDueBtn.dataset.quickDueBtn);
      return;
    }
    const quickPrioBtn = e.target.closest?.('[data-quick-prio-btn]');
    if (quickPrioBtn) {
      e.stopPropagation();
      openInlineFieldPopover(quickPrioBtn, quickPrioBtn.dataset.quickPrioBtn, 'priority');
      return;
    }
    const quickViewBtn = e.target.closest?.('[data-quick-view]');
    if (quickViewBtn) {
      const v = quickViewBtn.dataset.quickView;
      if (v === 'due') ui.quickDueOnly = !ui.quickDueOnly;
      else if (v === 'pinned') ui.quickPinnedOnly = !ui.quickPinnedOnly;
      renderSidebar();
      return;
    }
    const dtpClearBtn = e.target.closest?.('[data-dtp-clear]');
    if (dtpClearBtn) {
      e.stopPropagation();
      const inp = document.getElementById(dtpClearBtn.dataset.dtpClear);
      if (inp) {
        inp.value = '';
        syncDateTimeInputWrap(inp);
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      }
      closeDateTimePicker();
      return;
    }
    const dtpTrigBtn = e.target.closest?.('[data-dtp-trigger]');
    if (dtpTrigBtn) {
      e.stopPropagation();
      const inp = document.getElementById(dtpTrigBtn.dataset.dtpTrigger);
      if (inp) openDateTimePickerForInput(inp);
      return;
    }
    const dtpInp = e.target.closest?.('.dtp-input');
    if (dtpInp) {
      const k = 'inp:' + (dtpInp.id || dtpInp.dataset.dtpTitle || '选择日期时间');
      if (!($('#dtPickerPop')?.classList.contains('open') && dtpState.openKey === k)) {
        openDateTimePickerForInput(dtpInp);
      }
      return;
    }

    // Fast-path sidebar card selection BEFORE walking 80+ delegation checks:
    // skips full renderSidebar/sortSidebarTasks/renderAll on focus-to-focus card switches!
    const fastSel = e.target.closest?.('#sbScroll .row-item[data-select]');
    if (fastSel && !e.target.closest?.('button, input, a, [data-chk], [data-pin-task], [data-quick-run], [data-quick-due-btn], [data-quick-prio-btn], [data-qup], [data-qdn]')) {
      const tid = fastSel.dataset.select;
      const item = (ui.snap?.tasks || []).find(x => x.id === tid);
      if (item?.st === 'inbox' && e.shiftKey) {
        e.preventDefault();
        const anchor = ui.lastCheckedInboxId || ui.selectedId || tid;
        const visibleInbox = [...document.querySelectorAll('#sbInboxGroup .row-item[data-select]')].map(el => el.dataset.select);
        const a = visibleInbox.indexOf(anchor), b = visibleInbox.indexOf(tid);
        if (a !== -1 && b !== -1) {
          const [lo, hi] = a <= b ? [a, b] : [b, a];
          ui.batchChecked = [...new Set([...ui.batchChecked, ...visibleInbox.slice(lo, hi + 1)])];
        } else if (!ui.batchChecked.includes(tid)) {
          ui.batchChecked.push(tid);
        }
        ui.lastCheckedInboxId = tid;
        renderSidebar(); return;
      }
      if (item?.st === 'inbox' && (e.ctrlKey || e.metaKey)) {
        const i = ui.batchChecked.indexOf(tid);
        i === -1 ? ui.batchChecked.push(tid) : ui.batchChecked.splice(i, 1);
        ui.lastCheckedInboxId = tid;
        renderSidebar(); return;
      }
      if (ui.activePanel === 'tasks' && ui.canvasMode === 'focus') {
        if (ui.selectedId === tid) {
          if (ui.dockPreviewOpen) closeDockOverlay();
          return;
        }
        closeMentionMenu();
        closeInlinePop();
        closeTermSlashMenu();
        hideMdHoverTip();
        if (ui.dockPreviewOpen) closeDockOverlay();
        saveDrafts();
        ui.pushArmedId = '';
        ui.selectedId = tid;
        if (item?.st === 'inbox') ui.lastCheckedInboxId = tid;
        const sbEl = $('#sbScroll');
        sbEl?.querySelectorAll('.row-item.selected').forEach(el => el.classList.remove('selected'));
        fastSel.classList.add('selected');
        ui.lastSidebarSig = '';
        renderFocus();
        notifyBackendFocusTask(getActiveFocusSyncTaskId(), false);
        return;
      }
      saveDrafts();
      ui.pushArmedId = ''; ui.selectedId = tid;
      if (item?.st === 'inbox') ui.lastCheckedInboxId = tid;
      activatePanel('tasks'); return;
    }

    if (id === 'btnPeekDock' || e.target.closest('#btnRailDock')) { ui.dockPreviewOpen ? closeDockOverlay() : (ui.dockPreviewOpen = true, openDockOverlay([], true)); return; }
    if (id === 'btnCloseDockPreview' || (id === 'dockOverlay' && $('#dockOverlay')?.classList.contains('open'))) { closeDockOverlay(); return; }
    const panelBtn = e.target.closest('[data-panel]');
    if (panelBtn) { activatePanel(panelBtn.dataset.panel); return; }
    if (id === 'btnRetryInitialSnap') { refreshSnapshot(); return; }
    const dashDaysBtn = e.target.closest('[data-dash-days]');
    if (dashDaysBtn) {
      const nextDays = Number(dashDaysBtn.dataset.dashDays) || 7;
      if (nextDays !== ui.dashDays || ui.dashError) {
        ui.dashDays = nextDays;
        loadDashboardStats(false);
      }
      return;
    }
    if (id === 'btnCheckUpdate') { runCheckUpdate(false); return; }
    if (id === 'btnAboutOpenDataDir') {
      callBackend('openDataDir').catch(err => toast('打开数据目录失败：' + (err?.message || err)));
      return;
    }
    if (id === 'btnInstallUpdate') {
      if (ui.updateInstalling) return;
      ui.updateInstalling = true;
      ui.updateError = '';
      ui.updateProgress = { stage: 'downloading', percent: 0, message: '正在连接 GitHub 下载更新...' };
      renderSettingsModal();
      try {
        const res = await callBackend('downloadAndInstallUpdate');
        ui.updateProgress = { stage: 'done', percent: 100, message: res?.message || '更新已启动' };
        toast(res?.message || '更新已启动');
      } catch (err) {
        ui.updateError = String(err?.message || err || '下载更新失败');
        ui.updateProgress = null;
        toast('更新失败：' + ui.updateError);
      } finally {
        ui.updateInstalling = false;
        if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'about') renderSettingsModal();
      }
      return;
    }
    if (id === 'btnDashRefresh') { loadDashboardStats(false); return; }
    if (id === 'btnDashCopySummary' || id === 'btnDashCopyWeekly') {
      const isWeekly = id === 'btnDashCopyWeekly';
      const txt = isWeekly ? buildDashboardWeeklyText(ui.dashStats) : buildDashboardSummaryText(ui.dashStats);
      if (!txt) { toast('暂无可复制的统计摘要'); return; }
      let copied = false;
      try {
        await callBackend('copyText', { text: txt });
        copied = true;
      } catch {}
      if (!copied && navigator.clipboard?.writeText) {
        try { await navigator.clipboard.writeText(txt); copied = true; } catch {}
      }
      if (!copied) {
        const ta = document.createElement('textarea');
        ta.value = txt;
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        try { copied = document.execCommand('copy'); } catch {}
        ta.remove();
      }
      toast(copied ? (isWeekly ? '已复制本周按项目分组汇报' : '已复制今日任务摘要') : '复制失败，请检查剪贴板权限');
      return;
    }
    const dashQuickRun = e.target.closest('[data-dash-quick-run]');
    if (dashQuickRun) {
      e.stopPropagation();
      const tid = dashQuickRun.dataset.dashQuickRun;
      if (tid) await quickDispatchWithDefaults(tid);
      return;
    }
    const dashTask = e.target.closest('[data-dash-open-task]');
    if (dashTask) {
      const tid = dashTask.dataset.dashOpenTask;
      const item = (ui.snap?.tasks || []).find(x => x.id === tid);
      if (item) {
        if (item.st === 'done' || item.st === 'failed' || item.st === 'cancelled') {
          ui.showHistory = true;
          ui.showOlderHistory = true;
        } else if (item.st === 'archived') {
          ui.showArchived = true;
        }
      }
      ui.selectedId = tid;
      activatePanel('tasks');
      requestAnimationFrame(() => {
        document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(tid)}"]`)?.scrollIntoView({ block: 'nearest' });
      });
      return;
    }
    const dockPick = e.target.closest('[data-dock-pick]');
    if (dockPick && ui.dockPreviewOpen) {
      const bayId = dockPick.dataset.dockPick;
      closeDockOverlay();
      if (ui.batchChecked.length >= 2) openDispatchModal(ui.batchChecked, bayId, 'merge');
      else if (ui.selectedId) openDispatchModal([ui.selectedId], bayId);
      return;
    }
    const qbay = e.target.closest('[data-quick-bay]');
    if (qbay && ui.selectedId) { openDispatchModal([ui.selectedId], qbay.dataset.quickBay); return; }
    if (id === 'btnToggleHistory') { ui.showHistory = !ui.showHistory; renderSidebar(); return; }
    if (id === 'btnOpenShortcuts') { openModalLayer($('#shortcutsModal')); return; }
    if (id === 'closeShortcuts' || id === 'okShortcuts') { closeModalLayer($('#shortcutsModal')); return; }
    const jumpTaskBtn = e.target.closest('[data-jump-task]');
    if (jumpTaskBtn) {
      const tid = jumpTaskBtn.dataset.jumpTask;
      if (tid) { saveDrafts(); ui.selectedId = tid; activatePanel('tasks'); }
      return;
    }
    const pinBtn = e.target.closest('[data-pin-task]');
    if (pinBtn) {
      e.stopPropagation();
      const tid = pinBtn.dataset.pinTask;
      await runGuardedAction('pin:' + tid, pinBtn, async () => {
        try {
          const res = await callBackend('togglePinTask', { taskId: tid });
          if (res?.snapshot) setSnapshot(res.snapshot);
          const nowPinned = Boolean(res?.pinned);
          toast(nowPinned ? '已置顶到顶部' : '已取消置顶', {
            onUndo: async () => {
              const r2 = await callBackend('togglePinTask', { taskId: tid });
              if (r2?.snapshot) setSnapshot(r2.snapshot);
              toast(r2?.pinned ? '已恢复置顶' : '已撤销置顶');
            }
          });
        } catch (err) { toast('置顶操作失败：' + (err?.message || err)); }
      });
      return;
    }
    const qRunBtn = e.target.closest('[data-quick-run]');
    if (qRunBtn) {
      e.stopPropagation();
      await quickDispatchWithDefaults(qRunBtn.dataset.quickRun);
      return;
    }
    if (id === 'btnOpenSaveTpl') {
      const row = $('#pfAddTplRow');
      if (row) {
        row.style.display = 'flex';
        const curNote = ($('#pfNote')?.value || '').trim();
        if ($('#pfTplText')) $('#pfTplText').value = curNote;
        if ($('#pfTplLabel')) { $('#pfTplLabel').value = ''; $('#pfTplLabel').focus(); }
      }
      return;
    }
    if (id === 'btnCancelSaveTpl') {
      if ($('#pfAddTplRow')) $('#pfAddTplRow').style.display = 'none';
      return;
    }
    if (id === 'btnConfirmSaveTpl') {
      const txt = ($('#pfTplText')?.value || '').trim();
      const lbl = ($('#pfTplLabel')?.value || '').trim();
      if (!txt) { toast('请先输入指令正文'); $('#pfTplText')?.focus(); return; }
      await runGuardedAction('tplSave', $('#btnConfirmSaveTpl'), async () => {
        const next = [...getPromptTemplates(), { label: lbl || txt.slice(0, 10), text: txt }];
        try {
          const snap = await callBackend('savePromptTemplates', { templates: next });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) ui.settingsDraft.promptTemplates = snap.settings?.promptTemplates || next;
          }
          if ($('#pfAddTplRow')) $('#pfAddTplRow').style.display = 'none';
          renderPromptTemplateChips();
          toast('已保存常用派发模板');
        } catch (err) { toast('保存模板失败：' + (err?.message || err)); }
      });
      return;
    }
    const delTplBtn = e.target.closest('[data-del-tpl]');
    if (delTplBtn) {
      e.stopPropagation();
      const cur = getPromptTemplates();
      if (cur.length <= 1) { toast('至少保留 1 条常用派发模板'); return; }
      const idx = Number(delTplBtn.dataset.delTpl);
      await runGuardedAction('tplDel:' + idx, delTplBtn, async () => {
        const next = cur.filter((_, i) => i !== idx);
        try {
          const snap = await callBackend('savePromptTemplates', { templates: next });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) ui.settingsDraft.promptTemplates = snap.settings?.promptTemplates || next;
          }
          renderPromptTemplateChips();
          toast('已移除模板');
        } catch (err) { toast('移除失败：' + (err?.message || err)); }
      });
      return;
    }
    const editSetTplBtn = e.target.closest('[data-edit-set-tpl]');
    if (editSetTplBtn) {
      const idx = Number(editSetTplBtn.dataset.editSetTpl);
      const item = getPromptTemplates()[idx];
      if (item) {
        captureActiveSettingsTab();
        ui.editingTplIdx = idx;
        renderSettingsModal();
        setTimeout(() => { $('#setNewTplText')?.focus(); }, 20);
      }
      return;
    }
    if (id === 'btnCancelEditSetTpl') {
      captureActiveSettingsTab();
      ui.editingTplIdx = -1;
      renderSettingsModal();
      return;
    }
    if (id === 'btnAddSetTpl') {
      const lbl = ($('#setNewTplLabel')?.value || '').trim();
      const txt = ($('#setNewTplText')?.value || '').trim();
      if (!txt) { toast('请输入常用指令正文'); $('#setNewTplText')?.focus(); return; }
      const finalLbl = lbl || txt.split('\n')[0].trim().slice(0, 12) || txt.slice(0, 10);
      await runGuardedAction('tplAddSet', $('#btnAddSetTpl'), async () => {
        captureActiveSettingsTab();
        const cur = getPromptTemplates();
        const editIdx = (typeof ui.editingTplIdx === 'number' && ui.editingTplIdx >= 0 && ui.editingTplIdx < cur.length)
          ? ui.editingTplIdx
          : cur.findIndex(x => String(x.label || '').trim() === finalLbl);
        const next = editIdx >= 0
          ? cur.map((x, i) => i === editIdx ? { label: finalLbl, text: txt } : x)
          : [...cur, { label: finalLbl, text: txt }];
        try {
          const snap = await callBackend('savePromptTemplates', { templates: next });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) ui.settingsDraft.promptTemplates = snap.settings?.promptTemplates || next;
          }
          ui.editingTplIdx = -1;
          renderSettingsModal();
          toast(editIdx >= 0 ? '已更新派发指令模板' : '已添加派发指令模板');
        } catch (err) { toast('保存失败：' + (err?.message || err)); }
      });
      return;
    }
    const delSetTplBtn = e.target.closest('[data-del-set-tpl]');
    if (delSetTplBtn) {
      const cur = getPromptTemplates();
      if (cur.length <= 1) { toast('至少保留 1 条常用派发模板'); return; }
      const idx = Number(delSetTplBtn.dataset.delSetTpl);
      await runGuardedAction('tplDelSet:' + idx, delSetTplBtn, async () => {
        captureActiveSettingsTab();
        const next = cur.filter((_, i) => i !== idx);
        try {
          const snap = await callBackend('savePromptTemplates', { templates: next });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) ui.settingsDraft.promptTemplates = snap.settings?.promptTemplates || next;
          }
          if (ui.editingTplIdx === idx) ui.editingTplIdx = -1;
          else if (ui.editingTplIdx > idx) ui.editingTplIdx--;
          renderSettingsModal();
          toast('已删除模板');
        } catch (err) { toast('删除失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnShowOlderHistory') { ui.showOlderHistory = !ui.showOlderHistory; renderSidebar(); return; }
    if (id === 'btnArchiveAllHistory') {
      await runGuardedAction('archiveAllHistory', e.target, async () => {
        try {
          const res = await callBackend('archiveAllHistory');
          if (res?.snapshot) setSnapshot(res.snapshot);
          const n = Number(res?.count || 0);
          toast(n > 0 ? `已一键归档 ${n} 条历史记录（可在搜索或筛选中随时找回）` : '没有可归档的历史记录');
        } catch (err) { toast('批量归档失败：' + (err?.message || err)); }
      });
      return;
    }
    const unarch = e.target.closest('[data-unarchive]');
    if (unarch) {
      const tid = unarch.dataset.unarchive;
      await runGuardedAction('unarchive:' + tid, unarch, async () => {
        try {
          setSnapshot(await callBackend('unarchiveTask', { taskId: tid, targetStatus: 'inbox' }));
          toast('已将任务恢复至待派发');
        } catch (err) { toast('恢复失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnToggleTermCompact') {
      ui.termCompactMode = !ui.termCompactMode;
      localStorage.setItem('starhelm_term_compact', ui.termCompactMode ? '1' : '0');
      const shell = $('#termShell');
      if (shell) shell.classList.toggle('is-compact-term', ui.termCompactMode);
      const btn = $('#btnToggleTermCompact');
      if (btn) { btn.classList.toggle('is-active', ui.termCompactMode); btn.textContent = ui.termCompactMode ? '精简中' : '精简'; }
      toast(ui.termCompactMode ? '已开启终端精简视图（隐藏思考与工具过程）' : '已恢复终端完整视图');
      return;
    }
    const tJump = e.target.closest('[data-term-jump]');
    if (tJump) {
      const body = $('#termScreenBody');
      if (!body) return;
      const prompts = [...body.querySelectorAll('.term-line.t-prompt')];
      if (!prompts.length) { toast('当前终端暂无可跳转的提问轮次'); return; }
      const dir = tJump.dataset.termJump;
      const curTop = body.scrollTop;
      const bodyTop = body.getBoundingClientRect().top;
      const offsets = prompts.map(el => Math.round(el.getBoundingClientRect().top - bodyTop + curTop));
      let targetIdx = -1;
      if (dir === 'prev') {
        for (let i = offsets.length - 1; i >= 0; i--) {
          if (offsets[i] < curTop - 16) { targetIdx = i; break; }
        }
        if (targetIdx === -1) targetIdx = 0;
      } else {
        for (let i = 0; i < offsets.length; i++) {
          if (offsets[i] > curTop + 24) { targetIdx = i; break; }
        }
        if (targetIdx === -1) targetIdx = prompts.length - 1;
      }
      const el = prompts[targetIdx];
      delete body.dataset.autoScrollingBottom;
      setScrollStickyBottom(body, false);
      body.scrollTo({ top: Math.max(0, offsets[targetIdx] - 12), behavior: 'smooth' });
      el.classList.remove('is-jump-flash');
      void el.offsetWidth;
      el.classList.add('is-jump-flash');
      setTimeout(() => el.classList.remove('is-jump-flash'), 900);
      return;
    }
    if (id === 'btnSyncNow' || id === 'btnEmptySync' || id === 'btnSettingsSync') {
      await runGuardedAction('syncSources', e.target, async () => {
        toast('正在同步滴答与云效...');
        try { setSnapshot(await callBackend('syncSources')); toast('来源同步完成'); }
        catch (err) { toast('来源同步失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnCheckStationUpdates') {
      await runCheckStationUpdates(true);
      return;
    }
    const stActBtn = e.target.closest('[data-station-act]');
    if (stActBtn) {
      const sid = stActBtn.dataset.stationId || '';
      const mode = stActBtn.dataset.stationAct || 'install';
      if (!sid || ui.stationActionBusy[sid]) return;
      const stObj = (ui.snap?.stations || []).find(x => x.id === sid);
      const stName = stObj?.name || sid;
      ui.stationActionBusy[sid] = mode;
      if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'stations') {
        captureActiveSettingsTab();
        renderSettingsModal();
      }
      toast(mode === 'install' ? `正在准备安装 ${stName}...` : `正在更新 ${stName}...`);
      try {
        const res = await callBackend('installOrUpdateStation', { stationId: sid, mode });
        if (res?.snapshot) setSnapshot(res.snapshot);
        toast(res?.message || (mode === 'install' ? `${stName} 安装流程已启动` : `${stName} 更新已完成`));
      } catch (err) {
        toast(`${stName} ${mode === 'install' ? '安装' : '更新'}失败：` + (err?.message || err));
      } finally {
        delete ui.stationActionBusy[sid];
        if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'stations') {
          if (!isEditingInSettingsPane()) {
            captureActiveSettingsTab();
            renderSettingsModal();
          } else {
            const btn = document.querySelector(`[data-station-card="${CSS.escape(sid)}"] [data-station-act]`);
            if (btn) btn.disabled = false;
          }
        }
      }
      return;
    }
    if (id === 'btnReprobe') {
      await runGuardedAction('refreshProbes', e.target, async () => {
        toast('正在重新探测本机智能体与来源...');
        try {
          setSnapshot(await callBackend('refreshProbes'));
          if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'stations') {
            captureActiveSettingsTab();
            renderSettingsModal();
          }
          toast('环境探测已刷新');
        }
        catch (err) { toast('环境探测失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnNewLocal' || id === 'btnEmptyNew') { $('#nlTitle').value = ''; $('#nlDesc').value = ''; if ($('#nlDue')) { $('#nlDue').value = ''; syncDateTimeInputWrap($('#nlDue')); } if ($('#nlPrio')) $('#nlPrio').value = '0'; if ($('#nlTarget')) $('#nlTarget').value = 'local'; openModalLayer($('#newLocalModal')); setTimeout(() => $('#nlTitle').focus(), 40); return; }
    if (id === 'closeNewLocal' || id === 'cancelNewLocal') { closeTermSlashMenu(); closeModalLayer($('#newLocalModal')); return; }
    if (id === 'confirmNewLocal') {
      await runGuardedAction('createLocalTask', $('#confirmNewLocal'), async () => {
        try {
          const target = $('#nlTarget')?.value || 'local';
          const snap = await callBackend('createLocalTask', {
            title: $('#nlTitle').value,
            description: $('#nlDesc').value,
            due: $('#nlDue')?.value || '',
            priority: Number($('#nlPrio')?.value || 0),
            isCodeTask: $('#nlIsCode').checked,
            targetSource: target,
          });
          closeTermSlashMenu();
          closeModalLayer($('#newLocalModal'));
          setSnapshot(snap);
          toast(target === 'local' ? '已加入待派发收件箱' : `已双向同步创建到${target === 'dida365' ? '滴答清单' : '云效'}`);
        } catch (err) { toast(err?.message || String(err)); }
      });
      return;
    }

    const inlinePopBtn = e.target.closest('[data-inline-pop]');
    if (inlinePopBtn) {
      e.stopPropagation();
      openInlineFieldPopover(inlinePopBtn, inlinePopBtn.dataset.inlineTask, inlinePopBtn.dataset.inlinePop);
      return;
    }
    if (!e.target.closest('#inlineEditPop')) closeInlinePop();
    if (id === 'btnToggleCmtSort') {
      saveDrafts();
      closeMentionMenu();
      closeInlinePop();
      ui.cmtSortDesc = ui.cmtSortDesc === false;
      localStorage.setItem('starhelm_cmt_sort', ui.cmtSortDesc ? 'desc' : 'asc');
      renderFocus();
      setTimeout(() => {
        document.querySelector('.comments-list')?.scrollIntoView({ behavior: 'smooth', block: ui.cmtSortDesc !== false ? 'start' : 'end' });
      }, 40);
      return;
    }
    const edT = e.target.closest('[data-edit-task]');
    if (edT) {
      openEditTaskModal(edT.dataset.editTask);
      return;
    }
    if (id === 'closeEditTask' || id === 'cancelEditTask') { closeModalLayer($('#editTaskModal')); return; }
    if (id === 'confirmEditTask' && ui.editTaskId) {
      await runGuardedAction('editTask:' + ui.editTaskId, $('#confirmEditTask'), async () => {
        try {
          const meta = ui.editTaskMeta;
          const statusSel = $('#etStatus');
          const statusDirty = Boolean(statusSel && !statusSel.disabled && statusSel.dataset.dirty === '1' && statusSel.value !== '');
          const statusId = statusDirty ? statusSel.value : '';
          const statusName = statusDirty && statusSel.selectedOptions[0] ? statusSel.selectedOptions[0].textContent : '';
          const curEditTask = (ui.snap?.tasks || []).find(x => x.id === ui.editTaskId);
          if (statusDirty && curEditTask && Array.isArray(curEditTask.subtasks) && curEditTask.subtasks.length > 0 && isTerminalStatusOption(statusId, statusName)) {
            closeModalLayer($('#editTaskModal'));
            openCloseTaskModal(curEditTask);
            return;
          }
          const assigneeVal = ($('#etAssignee')?.value || '').trim();
          let assigneeId = assigneeVal, assigneeName = assigneeVal;
          if (meta?.members?.length) {
            const hit = meta.members.find(m => m.name === assigneeVal || m.id === assigneeVal || m.username === assigneeVal);
            if (hit) { assigneeId = hit.id || hit.username || hit.name; assigneeName = hit.name; }
          }
          const tagsRaw = ($('#etTags')?.value || '').split(/[,，]/).map(s => s.trim()).filter(Boolean);
          const res = await callBackend('editTask', {
            taskId: ui.editTaskId,
            title: $('#etTitle').value,
            description: $('#etDesc').value,
            extraNotes: $('#etExtraNotes')?.value || '',
            startAt: $('#etStart')?.value || '',
            due: $('#etDue')?.value || '',
            priority: Number($('#etPrio')?.value || 0),
            tags: tagsRaw,
            assignee: assigneeName,
            assigneeId,
            statusId,
            statusName,
            progress: Number($('#etProgress')?.value || 0),
            hasProgress: Boolean(meta?.supportsProgress),
          });
          closeModalLayer($('#editTaskModal'));
          if (res?.snapshot) setSnapshot(res.snapshot);
          if (res?.syncError) toast('本地已保存，远端同步提示：' + res.syncError);
          else toast('已保存并同步变更');
        } catch (err) { toast('保存失败：' + (err?.message || err)); }
      });
      return;
    }

    const clT = e.target.closest('[data-open-close-task]');
    if (clT) {
      const t = (ui.snap.tasks || []).find(x => x.id === clT.dataset.openCloseTask);
      if (t) openCloseTaskModal(t);
      return;
    }
    if (id === 'closeCloseTask' || id === 'cancelCloseTask') { closeModalLayer($('#closeTaskModal')); return; }
    if (id === 'btnCtSubsAll' || id === 'btnCtSubsNone') {
      const want = id === 'btnCtSubsAll';
      $('#ctBatchSubsList')?.querySelectorAll('input[data-ct-sub-id]:not(:disabled)').forEach(cb => { cb.checked = want; });
      updateBatchSubsConfirmHint();
      return;
    }
    if (id === 'confirmCloseTask' && ui.closeTaskId) {
      const tid = ui.closeTaskId;
      const mode = ui.closeTaskMode || 'close';
      const t = (ui.snap?.tasks || []).find(x => x.id === tid);
      const noteVal = $('#ctNote')?.value || '';
      const syncRemote = $('#ctRemoteWrap')?.style.display !== 'none' && Boolean($('#ctSyncRemote')?.checked);
      const stSel = $('#ctTargetStatus');
      const statusId = (syncRemote && $('#ctStatusWrap')?.style.display !== 'none' && stSel) ? (stSel.value || '') : '';
      const statusName = (syncRemote && $('#ctStatusWrap')?.style.display !== 'none' && stSel && stSel.selectedOptions?.[0])
        ? (stSel.selectedOptions[0].dataset.stName || stSel.selectedOptions[0].textContent || '').trim()
        : '';
      const openDtAfter = $('#ctDingTalkReplyWrap')?.style.display !== 'none' && Boolean($('#ctOpenDtReply')?.checked);
      const isBatch = Array.isArray(t?.subtasks) && t.subtasks.length > 0 && $('#ctBatchSubsWrap')?.style.display !== 'none';
      const subChecks = isBatch ? [...($('#ctBatchSubsList')?.querySelectorAll('input[data-ct-sub-id]') || [])] : [];
      const selectedSubtaskIds = isBatch ? subChecks.filter(cb => cb.checked).map(cb => cb.dataset.ctSubId) : null;
      const uncheckedCnt = isBatch ? (subChecks.length - selectedSubtaskIds.length) : 0;

      const confirmBtn = $('#confirmCloseTask');
      const cancelBtn = $('#cancelCloseTask');
      const loadingTxt = isBatch
        ? (syncRemote ? `正在同步完成（${selectedSubtaskIds.length} 项）…` : `正在完成（${selectedSubtaskIds.length} 项）…`)
        : (syncRemote ? '正在同步完成…' : '正在处理…');
      if (cancelBtn) cancelBtn.disabled = true;
      await runGuardedAction('lifecycle:' + tid, confirmBtn, async () => {
        try {
          if (mode === 'accept') {
            const payload = { taskId: tid, writeback: syncRemote, note: noteVal, statusId, statusName };
            if (isBatch) payload.subtaskIds = selectedSubtaskIds;
            const res = await callBackend('reviewAccept', payload);
            closeModalLayer($('#closeTaskModal'));
            if ($('#wbEditInput')) $('#wbEditInput').value = '';
            delete ui.drafts['wb:' + tid];
            delete ui.drafts['rvst:' + tid];
            if (res?.snapshot) setSnapshot(res.snapshot);
            const batchMsg = isBatch
              ? (uncheckedCnt > 0 ? `批处理已验收（${selectedSubtaskIds.length} 项完成，${uncheckedCnt} 项已退回待派发）` : `批处理及全部 ${selectedSubtaskIds.length} 个子项已完成`)
              : '';
            toast(res?.hint || batchMsg || (syncRemote ? '已验收并完成回写' : '已标记仅本地完成'));
          } else {
            const payload = { taskId: tid, note: noteVal, syncRemote, statusId, statusName };
            if (isBatch) payload.subtaskIds = selectedSubtaskIds;
            const snap = await callBackend('closeTask', payload);
            closeModalLayer($('#closeTaskModal'));
            setSnapshot(snap);
            const batchMsg = isBatch
              ? (uncheckedCnt > 0 ? `批处理已完结（${selectedSubtaskIds.length} 项完成，${uncheckedCnt} 项已退回待派发）` : `批处理及全部 ${selectedSubtaskIds.length} 个子项已完成`)
              : '';
            toast(batchMsg || (statusName && syncRemote ? `已流转至「${statusName}」并完结任务` : '任务已完结'));
          }
          if (openDtAfter && t) {
            openDingTalkReplyModal(tid);
            if (noteVal.trim() && $('#dtReplyText')) $('#dtReplyText').value = formatDingTalkPlainDraft(noteVal.trim());
          }
        } catch (err) {
          toast('操作失败：' + (err?.message || err), 'warn');
        } finally {
          if (cancelBtn && cancelBtn.isConnected) cancelBtn.disabled = false;
        }
      }, loadingTxt);
      return;
    }

    const refMeta = e.target.closest('[data-refresh-meta]');
    if (refMeta) {
      const tid = refMeta.dataset.refreshMeta;
      if (tid) {
        const prefix = `${tid}:`;
        for (const fk of [...ui.mediaPreviewFailed]) {
          if (fk.startsWith(prefix)) ui.mediaPreviewFailed.delete(fk);
        }
      }
      ensureTaskMeta(tid, true);
      renderFocus();
      return;
    }
    const replyCmt = e.target.closest('[data-reply-cmt]');
    if (replyCmt) {
      const tid = replyCmt.dataset.cmtTask, cid = replyCmt.dataset.replyCmt;
      const t = (ui.snap?.tasks || []).find(x => x.id === tid);
      const c = t ? taskCommentsList(t).find(x => x.id === cid) : null;
      if (t && c) {
        ui.replyingComment = { taskId: tid, commentId: cid, author: c.author || '记录', snippet: commentSnippet(c.content) };
        renderFocus();
        setTimeout(() => {
          const ed = ui.cmtSourceMain ? $('#taskCommentInput') : $('#taskCommentWysiwyg');
          if (ed) { ed.focus(); ed.scrollIntoView({ block: 'nearest' }); }
        }, 20);
      }
      return;
    }
    if (e.target.closest('[data-cancel-reply]')) {
      ui.replyingComment = null;
      renderFocus();
      return;
    }
    const editCmt = e.target.closest('[data-edit-cmt]');
    if (editCmt) {
      const tid = editCmt.dataset.cmtTask, cid = editCmt.dataset.editCmt;
      const t = (ui.snap?.tasks || []).find(x => x.id === tid);
      const c = t ? taskCommentsList(t).find(x => x.id === cid) : null;
      if (t && c) {
        ui.editingComment = { taskId: tid, commentId: cid, content: c.content || '' };
        ui.cmtSourceEdit = false; // Always open in WYSIWYG preview mode by default
        ui.deletingCommentId = '';
        renderFocus();
        setTimeout(() => {
          const ed = ui.cmtSourceEdit ? $('#cmtEditInput') : $('#cmtEditWysiwyg');
          if (ed) {
            if (ed.tagName === 'TEXTAREA') {
              autoSizeMdTextarea(ed);
              ed.focus();
              ed.setSelectionRange(ed.value.length, ed.value.length);
            } else {
              ed.focus();
              const r = document.createRange();
              r.selectNodeContents(ed);
              r.collapse(false);
              const s = window.getSelection();
              s?.removeAllRanges();
              s?.addRange(r);
            }
            ed.scrollIntoView({ block: 'nearest' });
          }
        }, 20);
      }
      return;
    }
    if (e.target.closest('[data-cancel-edit-cmt]')) {
      ui.editingComment = null;
      ui.cmtSourceEdit = false;
      renderFocus();
      return;
    }
    const copyOpenYxBtn = e.target.closest('[data-copy-open-yx-cmt]');
    if (copyOpenYxBtn) {
      const tid = copyOpenYxBtn.dataset.cmtTask;
      const yxUrl = copyOpenYxBtn.dataset.yxUrl || '';
      const content = getEditorMarkdown('edit', tid).trim();
      if (!content) { toast('评论内容不能为空'); return; }
      try {
        await callBackend('copyText', { text: content });
      } catch {
        try { await navigator.clipboard.writeText(content); } catch {}
      }
      ui.editingComment = null;
      ui.cmtSourceEdit = false;
      ui.pendingRefreshTaskId = tid;
      if (yxUrl) {
        callBackend('openExternalURL', { url: yxUrl }).catch(err => toast('打开云效网页失败：' + (err?.message || err)));
      }
      renderFocus();
      toast('已复制修改后的评论并打开云效网页，保存后切回星舵自动刷新');
      return;
    }
    const delYxCmt = e.target.closest('[data-del-yx-cmt]');
    if (delYxCmt) {
      const tid = delYxCmt.dataset.cmtTask;
      const yxUrl = delYxCmt.dataset.yxUrl || '';
      ui.pendingRefreshTaskId = tid;
      if (yxUrl) {
        callBackend('openExternalURL', { url: yxUrl }).catch(err => toast('打开云效网页失败：' + (err?.message || err)));
        toast('云效个人令牌暂不支持接口删评论：已打开原任务网页，删除后切回星舵自动刷新');
      } else {
        toast('云效个人令牌暂不支持接口删评论，请前往云效网页删除');
      }
      return;
    }
    const saveEditBtn = e.target.closest('[data-save-edit-cmt]');
    if (saveEditBtn) {
      const tid = saveEditBtn.dataset.cmtTask;
      const cid = saveEditBtn.dataset.saveEditCmt;
      const content = getEditorMarkdown('edit', tid).trim();
      if (!content) { toast('评论内容不能为空'); return; }
      await runGuardedAction(`editCmt:${tid}:${cid}`, saveEditBtn, async () => {
        try {
          const res = await callBackend('editTaskComment', { taskId: tid, commentId: cid, content });
          if (ui.editingComment && ui.editingComment.commentId === cid) {
            ui.editingComment = null;
            ui.cmtSourceEdit = false;
          }
          if (ui.taskMetaCache[tid] && res?.comment) {
            const arr = ui.taskMetaCache[tid].comments || [];
            const idx = arr.findIndex(x => x.id === cid);
            if (idx >= 0) arr[idx] = Object.assign({}, arr[idx], res.comment);
            ui.taskMetaCache[tid].comments = [...arr];
          }
          if (res?.snapshot) setSnapshot(res.snapshot);
          renderFocus();
          toast(res?.notice || '评论已原位修改并同步');
        } catch (err) { toast('修改评论失败：' + (err?.message || err)); }
      });
      return;
    }
    const delCmt = e.target.closest('[data-del-cmt]');
    if (delCmt) {
      const tid = delCmt.dataset.cmtTask, cid = delCmt.dataset.delCmt;
      const key = `${tid}:${cid}`;
      if (ui.deletingCommentId !== key) {
        ui.deletingCommentId = key;
        clearTimeout(ui.delCmtTimer);
        ui.delCmtTimer = setTimeout(() => { if (ui.deletingCommentId === key) { ui.deletingCommentId = ''; renderFocus(); } }, 4000);
        renderFocus();
        return;
      }
      ui.deletingCommentId = '';
      clearTimeout(ui.delCmtTimer);
      await runGuardedAction(`delCmt:${tid}:${cid}`, delCmt, async () => {
        try {
          const res = await callBackend('deleteTaskComment', { taskId: tid, commentId: cid });
          if (ui.taskMetaCache[tid]) {
            ui.taskMetaCache[tid].comments = (ui.taskMetaCache[tid].comments || []).filter(x => x.id !== cid);
          }
          if (ui.replyingComment && ui.replyingComment.commentId === cid) ui.replyingComment = null;
          if (ui.editingComment && ui.editingComment.commentId === cid) ui.editingComment = null;
          if (res?.snapshot) setSnapshot(res.snapshot);
          renderFocus();
          toast(res?.notice || (res?.remoteSynced ? '评论已删除并同步' : '评论已删除'));
        } catch (err) { toast('删除评论失败：' + (err?.message || err)); }
      });
      return;
    }

    const mdActBtn = e.target.closest('[data-md-act]');
    if (mdActBtn) {
      applyMdFormat(mdActBtn.dataset.mdScope, mdActBtn.dataset.mdAct);
      return;
    }
    const mdModeBtn = e.target.closest('[data-md-mode-toggle]');
    if (mdModeBtn) {
      const sc = mdModeBtn.dataset.mdModeToggle;
      if (sc === 'edit') {
        if (ui.editingComment) ui.editingComment.content = getEditorMarkdown('edit', ui.editingComment.taskId);
        ui.cmtSourceEdit = !ui.cmtSourceEdit;
      } else {
        if (ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = getEditorMarkdown('main', ui.selectedId);
        ui.cmtSourceMain = !ui.cmtSourceMain;
      }
      closeMentionMenu();
      renderFocus();
      setTimeout(() => {
        const ed = sc === 'edit'
          ? (ui.cmtSourceEdit ? $('#cmtEditInput') : $('#cmtEditWysiwyg'))
          : (ui.cmtSourceMain ? $('#taskCommentInput') : $('#taskCommentWysiwyg'));
        if (ed) {
          if (ed.tagName === 'TEXTAREA') autoSizeMdTextarea(ed);
          ed.focus();
        }
      }, 20);
      return;
    }

    const trigMention = e.target.closest('[data-trigger-mention]');
    if (trigMention) {
      triggerMentionButton();
      return;
    }
    if (mentionState.open && !e.target.closest('.comment-composer-wrap')) { closeMentionMenu(); }
    const addCmt = e.target.closest('[data-add-comment]');
    if (addCmt) {
      closeMentionMenu();
      const tid = addCmt.dataset.addComment;
      const content = getEditorMarkdown('main', tid).trim();
      if (!content) { toast('请先输入评论或备注内容'); return; }
      const rctx = ui.replyingComment && ui.replyingComment.taskId === tid ? ui.replyingComment : null;
      await runGuardedAction(`addCmt:${tid}`, addCmt, async () => {
        try {
          const res = await callBackend('addTaskComment', {
            taskId: tid,
            content,
            replyToId: rctx?.commentId || '',
            replyToAuthor: rctx?.author || '',
            replyToSnippet: rctx?.snippet || '',
          });
          if (ui.selectedId === tid) {
            if ($('#taskCommentInput')) $('#taskCommentInput').value = '';
            if ($('#taskCommentWysiwyg')) { $('#taskCommentWysiwyg').innerHTML = ''; syncWysiwygEmptyClass($('#taskCommentWysiwyg')); }
          }
          ui.drafts['cmt:' + tid] = '';
          if (ui.replyingComment && ui.replyingComment.taskId === tid) ui.replyingComment = null;
          if (ui.taskMetaCache[tid] && res?.comment) {
            ui.taskMetaCache[tid].comments = [res.comment, ...(ui.taskMetaCache[tid].comments || [])];
          }
          if (res?.snapshot) setSnapshot(res.snapshot);
          renderFocus();
          if (ui.selectedId === tid) {
            setTimeout(() => {
              document.querySelector('.comments-list')?.scrollIntoView({ behavior: 'smooth', block: ui.cmtSortDesc !== false ? 'start' : 'end' });
            }, 40);
          }
          toast(rctx ? `已回复 @${rctx.author} 并同步` : '评论已发布并同步');
        } catch (err) { toast('发表评论失败：' + (err?.message || err)); }
      });
      return;
    }

    const dtBtn = e.target.closest('[data-dt-reply]');
    if (dtBtn) { openDingTalkReplyModal(dtBtn.dataset.dtReply); return; }
    if (id === 'closeDtReply' || id === 'cancelDtReply') { closeDingTalkReplyModal(); return; }
    if (id === 'btnReprobeDws') { refreshDwsStatus(); return; }
    const dtModeBtn = e.target.closest('[data-dt-mode]');
    if (dtModeBtn) {
      const nextMode = dtModeBtn.dataset.dtMode;
      if (nextMode !== ui.dtReplyMode) {
        ui.dtReplyMode = nextMode;
        const t = (ui.snap.tasks || []).find(x => x.id === ui.dtReplyTaskId);
        const ctx = ui.dtReplyCtx;
        if (nextMode === 'dm') {
          if (ctx?.sourceMode === 'dm') {
            $('#dtTargetInput').value = ctx.targetName || t?.sourceRequester || '';
            ui.dtReplyTargetId = ctx.targetId || ctx.refSenderId || '';
          } else {
            const reqName = ctx?.refSenderName || t?.sourceRequester || '';
            $('#dtTargetInput').value = reqName;
            ui.dtReplyTargetId = ctx?.refSenderId || findDtPersonIdByName(reqName) || '';
          }
        } else {
          if (ctx?.sourceMode === 'group') {
            $('#dtTargetInput').value = ctx.targetName || t?.sourceChannel || '';
            ui.dtReplyTargetId = ctx.targetId || ctx.refConvId || '';
            if (ctx.groupMembers?.length) ui.dtReplyGroupMembers = ctx.groupMembers;
            if (!ui.dtReplyMentions.length && ctx.defaultMention?.openDingTalkId) {
              ui.dtReplyMentions = [{ ...ctx.defaultMention }];
            }
          } else {
            $('#dtTargetInput').value = '';
            ui.dtReplyTargetId = '';
            ui.dtReplyGroupMembers = [];
          }
        }
      }
      renderDtReplyControls();
      renderDtTargetPicker(false);
      saveDtReplyDraftState({ touchedTarget: true });
      return;
    }
    const dtStyleBtn = e.target.closest('[data-dt-style]');
    if (dtStyleBtn) {
      ui.dtReplyStyle = dtStyleBtn.dataset.dtStyle;
      $('#dtStylePills').querySelectorAll('button').forEach(b => b.classList.toggle('active', b === dtStyleBtn));
      $('#dtStylePills').querySelectorAll('button').forEach(b => b.classList.toggle('on', b === dtStyleBtn));
      saveDtReplyDraftState();
      if (ui.dtReplyStyle === 'custom') $('#dtCustomPrompt')?.focus();
      return;
    }
    if (id === 'btnDtPolish') { runDingTalkPolish(); return; }
    if (id === 'btnDtUseOrig') { switchDtReplyVersion('original'); return; }
    if (id === 'btnDtUsePolished') { switchDtReplyVersion('polished'); return; }
    if (id === 'btnDtTogglePicker') {
      const box = $('#dtGroupResults');
      if (box && box.style.display !== 'none') {
        box.style.display = 'none';
      } else {
        ui.dtTargetFiltering = false;
        renderDtTargetPicker(true);
        if (!ui.dtDir && !ui.dtDirLoading) ensureDtDirectory(false);
      }
      return;
    }
    if (id === 'btnDtRefreshDir') {
      ensureDtDirectory(true);
      return;
    }
    if (id === 'btnDtSearchGroup') {
      const q = ($('#dtTargetInput')?.value || '').trim();
      const box = $('#dtGroupResults');
      const gSeq = ++ui.dtGroupSeq;
      box.style.display = 'block';
      box.innerHTML = '<div class="dt-picker-empty">正在通过 dws 搜索群聊...</div>';
      try {
        const list = await callBackend('searchDingTalkGroups', { query: q || '群' });
        if (gSeq !== ui.dtGroupSeq) return;
        if (!list || !list.length) {
          box.innerHTML = '<div class="dt-picker-empty">未搜到匹配群聊，可尝试更短关键词或直接手填群名</div>';
        } else {
          box.innerHTML = `<div class="dt-picker-hd"><span>搜索结果（${list.length} 个群聊）</span><button type="button" class="sb-mini-act" id="btnDtRefreshDir">刷新列表</button></div>` +
            `<div class="dt-picker-list">${list.map(g => {
              const act = ui.dtReplyTargetId && g.id && ui.dtReplyTargetId === g.id;
              return `<button type="button" class="dt-picker-item${act ? ' is-active' : ''}" data-pick-dt-group="${esc(g.id || '')}" data-pick-dt-name="${esc(g.name)}"><span class="dt-picker-name">${esc(g.name)}</span>${g.memberCount ? `<span class="dt-picker-meta">${g.memberCount}人</span>` : ''}</button>`;
            }).join('')}</div>`;
        }
      } catch (err) {
        if (gSeq !== ui.dtGroupSeq) return;
        box.innerHTML = `<div class="dt-picker-empty" style="color:var(--warn)">${esc(err?.message || err)}</div>`;
      }
      return;
    }
    const pickGrp = e.target.closest('[data-pick-dt-group]');
    if (pickGrp) {
      const gid = pickGrp.dataset.pickDtGroup || '';
      const gname = pickGrp.dataset.pickDtName || gid;
      $('#dtTargetInput').value = gname;
      ui.dtReplyTargetId = gid;
      $('#dtGroupResults').style.display = 'none';
      // Clear mentions from another group unless switching back to original group
      if (gid && ui.dtReplyCtx?.refConvId && gid !== ui.dtReplyCtx.refConvId) {
        ui.dtReplyMentions = [];
      }
      renderDtReplyControls();
      loadDtGroupMembers(gid, gname);
      saveDtReplyDraftState({ touchedTarget: true });
      return;
    }
    const pickPerson = e.target.closest('[data-pick-dt-person]');
    if (pickPerson) {
      const oid = pickPerson.dataset.pickDtPerson || '';
      const pname = pickPerson.dataset.pickDtPname || oid;
      $('#dtTargetInput').value = pname;
      ui.dtReplyTargetId = oid;
      $('#dtGroupResults').style.display = 'none';
      renderDtReplyControls();
      saveDtReplyDraftState({ touchedTarget: true });
      return;
    }
    if (id === 'btnDtAtAll') {
      ui.dtReplyAtAll = !ui.dtReplyAtAll;
      renderDtReplyControls();
      saveDtReplyDraftState({ touchedMentions: true });
      return;
    }
    if (id === 'btnDtToggleMentionList') {
      const mp = $('#dtMentionPicker');
      if (mp && mp.style.display !== 'none') {
        mp.style.display = 'none';
      } else {
        renderDtMentionPicker(true);
        if (!ui.dtReplyGroupMembers.length && (ui.dtReplyTargetId || $('#dtTargetInput')?.value?.trim())) {
          loadDtGroupMembers(ui.dtReplyTargetId, $('#dtTargetInput')?.value?.trim() || '');
        } else if (!ui.dtDir && !ui.dtDirLoading) {
          ensureDtDirectory(false);
        }
      }
      return;
    }
    const toggleMentionBtn = e.target.closest('[data-toggle-dt-mention]');
    if (toggleMentionBtn) {
      const oid = toggleMentionBtn.dataset.toggleDtMention || '';
      const nm = toggleMentionBtn.dataset.mentionName || oid;
      if (oid) {
        const idx = ui.dtReplyMentions.findIndex(m => m.openDingTalkId === oid);
        if (idx >= 0) ui.dtReplyMentions.splice(idx, 1);
        else ui.dtReplyMentions.push({ openDingTalkId: oid, name: nm });
        if ($('#dtMentionSearch')) $('#dtMentionSearch').value = '';
        renderDtReplyControls();
        renderDtMentionPicker(true);
        saveDtReplyDraftState({ touchedMentions: true });
      }
      return;
    }
    const rmMentionBtn = e.target.closest('[data-rm-dt-mention]');
    if (rmMentionBtn) {
      const oid = rmMentionBtn.dataset.rmDtMention || '';
      if (oid === '__ALL__') ui.dtReplyAtAll = false;
      else ui.dtReplyMentions = ui.dtReplyMentions.filter(m => m.openDingTalkId !== oid);
      renderDtReplyControls();
      if ($('#dtMentionPicker')?.style.display !== 'none') renderDtMentionPicker(true);
      saveDtReplyDraftState({ touchedMentions: true });
      return;
    }
    if (id === 'btnDtCopyTarget') {
      const val = ($('#dtTargetInput')?.value || '').trim();
      if (val) { await callBackend('copyText', { text: val }).catch(() => navigator.clipboard?.writeText(val)); toast('已复制目标名：' + val); }
      return;
    }
    if (id === 'btnDtCopyOnly') {
      const txt = ($('#dtReplyText')?.value || '').trim();
      if (!txt) { toast('正文为空'); return; }
      await callBackend('copyText', { text: txt }).catch(() => navigator.clipboard?.writeText(txt));
      toast('已复制回复正文到剪贴板');
      return;
    }
    if (id === 'btnDtSend') {
      const content = ($('#dtReplyText')?.value || '').trim();
      const target = ($('#dtTargetInput')?.value || '').trim();
      if (!content) { toast('请先填写或 AI 润色回复正文'); return; }
      const canQuoteNow = canQuoteCurrentDtTarget();
      const quoteOn = Boolean(canQuoteNow && $('#dtQuoteToggle')?.checked);
      if (!target && !ui.dtReplyTargetId && !quoteOn) {
        toast(ui.dtReplyMode === 'dm' ? '请先选择或输入单聊人员' : '请先选择或输入目标群聊');
        $('#dtTargetInput')?.focus();
        return;
      }
      const btn = $('#btnDtSend');
      const reqTaskId = ui.dtReplyTaskId;
      ui.dtSending = true;
      btn.disabled = true; btn.textContent = '发送中...';
      try {
        const res = await callBackend('sendDingTalkReply', {
          taskId: reqTaskId,
          targetMode: ui.dtReplyMode,
          target,
          targetId: ui.dtReplyTargetId || '',
          content,
          aiTag: Boolean($('#dtAiTag')?.checked),
          quote: quoteOn,
          refMsgId: quoteOn ? (ui.dtReplyCtx?.refMsgId || '') : '',
          refConvId: quoteOn ? (ui.dtReplyCtx?.refConvId || '') : '',
          refSenderId: quoteOn ? (ui.dtReplyCtx?.refSenderId || '') : '',
          mentions: ui.dtReplyMode === 'group' ? ui.dtReplyMentions : [],
          atAll: ui.dtReplyMode === 'group' && Boolean(ui.dtReplyAtAll),
        });
        if (res?.sent) clearDtReplyDraft(reqTaskId);
        else saveDtReplyDraftState();
        if (ui.dtReplyTaskId === reqTaskId) closeDingTalkReplyModal(Boolean(res?.sent));
        toast(res?.message || (res?.sent ? '已发送到钉钉' : '已复制回复并打开钉钉'));
        refreshSnapshot();
      } catch (err) {
        toast('发送失败：' + (err?.message || err));
      } finally {
        ui.dtSending = false;
        btn.disabled = false;
        btn.textContent = ui.dwsStatus?.ready ? '确认发送到钉钉' : '复制并打开钉钉';
      }
      return;
    }

    const openCpBtn = e.target.closest('[data-open-cp-modal]');
    if (openCpBtn) { openCheckpointModal(openCpBtn.dataset.openCpModal); return; }
    if (id === 'closeCpModal' || id === 'btnCpDefer') {
      if (ui.cpModalTaskId) ui.cpDismissed.add(ui.cpModalTaskId);
      closeModalLayer($('#checkpointModal'));
      return;
    }
    const cpSw = e.target.closest('[data-cp-switch]');
    if (cpSw) { openCheckpointModal(cpSw.dataset.cpSwitch); return; }
    const cpPickBtn = e.target.closest('[data-cp-pick-file]');
    if (cpPickBtn) { $('#cpFilePicker')?.click(); return; }
    if (id === 'btnCpSubmit') { submitCheckpointModal(); return; }

    const rmSt = e.target.closest('[data-rm-staged]');
    if (rmSt) {
      const idx = Number(rmSt.dataset.rmIdx);
      const scope = rmSt.dataset.rmStaged || '';
      if (scope === 'cp' && ui.cpModalTaskId) {
        const list = ui.cpStagedByTask[ui.cpModalTaskId] || [];
        list.splice(idx, 1);
        ui.cpStagedByTask[ui.cpModalTaskId] = list;
        renderCheckpointModalBody(true);
      } else if (scope.startsWith('mchat:')) {
        const tid = scope.slice(6) || rmSt.closest('.m-pane')?.dataset?.zoom || '';
        if (tid && ui.composerStaged[tid]) {
          ui.composerStaged[tid].splice(idx, 1);
          updateStagedStripInPlace(tid, scope);
        }
      } else if (ui.selectedId && ui.composerStaged[ui.selectedId]) {
        ui.composerStaged[ui.selectedId].splice(idx, 1);
        updateStagedStripInPlace(ui.selectedId, 'composer');
      }
      return;
    }
    const rmAtt = e.target.closest('[data-rm-att]');
    if (rmAtt) {
      e.stopPropagation();
      const attId = rmAtt.dataset.rmAtt || '';
      const tid = rmAtt.dataset.rmAttTask || ui.selectedId;
      if (!attId || !tid) return;
      await runGuardedAction(`rmAtt:${tid}:${attId}`, rmAtt, async () => {
        try {
          const res = await callBackend('removeAttachment', { taskId: tid, attachmentId: attId });
          if (res?.snapshot) setSnapshot(res.snapshot);
          if ($('#dispatchModal')?.classList.contains('open')) renderDispatchModal();
          toast(`已移除附件：${res?.removed?.name || '文件'}`);
        } catch (err) {
          toast('移除附件失败：' + (err?.message || err));
        }
      });
      return;
    }
    const lbImg = e.target.closest('[data-lb-src]');
    if (lbImg) {
      openLightbox(lbImg.dataset.lbTitle || '图片预览', lbImg.dataset.lbSrc, '', '', '');
      return;
    }
    const inlImg = e.target.closest('[data-open-inline-url]');
    if (inlImg) {
      const rawUrl = inlImg.dataset.openInlineUrl;
      const tid = inlImg.dataset.inlineTask || ui.selectedId;
      const alt = inlImg.dataset.inlineAlt || '图片预览';
      const key = `${tid}:${rawUrl}`;
      const fullKey = `${key}:full`;
      if (ui.mediaPreviewCache[fullKey]?.dataUrl) {
        const fc = ui.mediaPreviewCache[fullKey];
        openLightbox(fc.name || alt, fc.dataUrl, fc.localPath, tid, '');
        return;
      }
      const hadThumb = Boolean(ui.mediaPreviewCache[key]?.dataUrl);
      if (hadThumb) {
        const tc = ui.mediaPreviewCache[key];
        openLightbox(tc.name || alt, tc.dataUrl, tc.localPath, tid, '');
      } else {
        toast('正在加载原图...');
      }
      const lbReqSeq = ++ui.lbSeq;
      try {
        const res = await callBackend('previewInlineImage', { taskId: tid, url: rawUrl, thumb: false });
        const safeUrl = safeImgSrc(res?.dataUrl || '');
        if (safeUrl) {
          ui.mediaPreviewFailed.delete(key);
          cacheMediaPreview(fullKey, res);
          if (!ui.mediaPreviewCache[key]) cacheMediaPreview(key, res);
          const im = inlImg.querySelector('img[data-inline-img]');
          const ld = inlImg.querySelector('.md-img-loading');
          if (im) { im.src = safeUrl; im.style.display = 'block'; im.dataset.hydrated = '1'; }
          if (ld) ld.style.display = 'none';
          if (lbReqSeq === ui.lbSeq && (!hadThumb || $('#imageLightboxModal')?.classList.contains('open'))) {
            openLightbox(res.name || alt, safeUrl, res.localPath, tid, '', true);
          }
        }
      } catch (err) { toast('图片加载失败：' + (err?.message || err)); }
      return;
    }
    const smImg = e.target.closest('[data-open-sm-img]');
    if (smImg) {
      const tid = smImg.dataset.smTask, mid = smImg.dataset.openSmImg;
      const key = `${tid}:${mid}`;
      const fullKey = `${key}:full`;
      ui.mediaPreviewFailed.delete(key);
      const fullCached = ui.mediaPreviewCache[fullKey];
      if (fullCached?.dataUrl) {
        openLightbox(fullCached.name || '图片预览', fullCached.dataUrl, fullCached.localPath, tid, mid);
        return;
      }
      const thumbCached = ui.mediaPreviewCache[key];
      const hadThumb = Boolean(thumbCached?.dataUrl);
      if (hadThumb) {
        openLightbox(thumbCached.name || '图片预览', thumbCached.dataUrl, thumbCached.localPath, tid, mid);
      } else {
        toast('正在加载原图...');
      }
      const lbReqSeq = ++ui.lbSeq;
      try {
        const res = await callBackend('previewSourceMedia', { taskId: tid, mediaId: mid, thumb: false });
        const safeUrl = safeImgSrc(res?.dataUrl || '');
        if (safeUrl) {
          cacheMediaPreview(fullKey, res);
          if (!ui.mediaPreviewCache[key]) cacheMediaPreview(key, res);
          const thumbEl = document.querySelector(`img[data-sm-thumb="${CSS.escape(key)}"]`);
          if (thumbEl) {
            thumbEl.src = safeUrl;
            thumbEl.style.display = 'block';
            const ph = thumbEl.parentElement?.querySelector('.media-img-ph');
            if (ph) ph.style.display = 'none';
          }
          if (lbReqSeq === ui.lbSeq && (!hadThumb || $('#imageLightboxModal')?.classList.contains('open'))) {
            openLightbox(res.name || '图片预览', safeUrl, res.localPath, tid, mid, hadThumb);
          }
        }
      } catch (err) { toast('图片加载失败：' + (err?.message || err)); }
      return;
    }
    const smOpen = e.target.closest('[data-open-source-media]');
    if (smOpen) {
      const tid = smOpen.dataset.smTask || smOpen.closest('.m-pane')?.dataset?.zoom || ui.selectedId;
      const mid = smOpen.dataset.openSourceMedia;
      await runGuardedAction(`openSM:${tid}:${mid}`, smOpen, async () => {
        toast('正在准备并用本地工具打开附件...');
        try {
          const res = await callBackend('openSourceMedia', { taskId: tid, mediaId: mid });
          toast(`已用本地工具打开：${res?.name || '附件'}`);
        } catch (err) { toast('打开附件失败：' + (err?.message || err)); }
      });
      return;
    }
    const openLocImg = e.target.closest('[data-open-local-image]');
    if (openLocImg) {
      if (openLocImg.closest('.md-wysiwyg')) return;
      e.stopPropagation();
      const rawPath = openLocImg.dataset.openLocalImage || '';
      const tid = openLocImg.dataset.fileTask || openLocImg.closest('.m-pane')?.dataset?.zoom || $('#termShell')?.dataset?.termTask || ui.selectedId;
      const alt = openLocImg.dataset.inlineAlt || rawPath.split(/[\\/]/).pop() || '图片预览';
      const key = `local:${tid}:${rawPath}`;
      const fullKey = `${key}:full`;
      if (ui.mediaPreviewCache[fullKey]?.dataUrl) {
        const c = ui.mediaPreviewCache[fullKey];
        openLightbox(c.name || alt, c.dataUrl, c.localPath || rawPath, tid, '');
        return;
      }
      const hadThumb = Boolean(ui.mediaPreviewCache[key]?.dataUrl);
      if (hadThumb) {
        const c = ui.mediaPreviewCache[key];
        openLightbox(c.name || alt, c.dataUrl, c.localPath || rawPath, tid, '');
      } else {
        toast('正在加载本地图片...');
      }
      const lbReqSeq = ++ui.lbSeq;
      try {
        const res = await callBackend('previewLocalImage', { path: rawPath, taskId: tid, thumb: false });
        if (res?.dataUrl) {
          ui.mediaPreviewFailed.delete(key);
          cacheMediaPreview(fullKey, res);
          if (!ui.mediaPreviewCache[key]) cacheMediaPreview(key, res);
          if (lbReqSeq === ui.lbSeq && (!hadThumb || $('#imageLightboxModal')?.classList.contains('open'))) {
            openLightbox(res.name || alt, res.dataUrl, res.localPath || rawPath, tid, '', true);
          }
          return;
        }
      } catch (err) {
        try {
          await callBackend('openLocalFile', { path: rawPath, taskId: tid });
          toast('已用系统看图打开：' + alt);
          return;
        } catch (err2) {
          navigator.clipboard?.writeText(rawPath).catch(() => {});
          toast(`未能打开图片（已复制路径）：${err2?.message || err?.message || err}`);
        }
      }
      return;
    }
    const openLoc = e.target.closest('[data-open-local-file]');
    if (openLoc) {
      if (openLoc.closest('.md-wysiwyg')) return;
      e.stopPropagation();
      const rawPath = openLoc.dataset.openLocalFile || '';
      const tid = openLoc.dataset.fileTask || openLoc.closest('.m-pane')?.dataset?.zoom || $('#termShell')?.dataset?.termTask || ui.selectedId;
      try {
        const res = await callBackend('openLocalFile', { path: rawPath, taskId: tid });
        toast('已打开文件：' + (res?.name || rawPath.split(/[\\/]/).pop()));
      } catch (err) {
        navigator.clipboard?.writeText(rawPath).catch(() => {});
        toast(`未能打开文件（已复制路径）：${err?.message || err}`);
      }
      return;
    }
    if (id === 'lbZoomIn') { lbZoomBy(1.25); return; }
    if (id === 'lbZoomOut') { lbZoomBy(0.8); return; }
    if (id === 'lbRotLeft') { lbState.rot = (lbState.rot - 90) % 360; applyLbTransform(); return; }
    if (id === 'lbRotRight') { lbState.rot = (lbState.rot + 90) % 360; applyLbTransform(); return; }
    if (id === 'lbActual') { lbToggleActual(); return; }
    if (id === 'lbReset') { lbResetView(); return; }
    if (id === 'lbOpenLocal' && ui.lbMeta) {
      try {
        if (ui.lbMeta.localPath) await callBackend('openLocalFile', { path: ui.lbMeta.localPath });
        else if (ui.lbMeta.taskId && ui.lbMeta.mediaId) await callBackend('openSourceMedia', { taskId: ui.lbMeta.taskId, mediaId: ui.lbMeta.mediaId });
      } catch (err) { toast('打开失败：' + (err?.message || err)); }
      return;
    }
    if (id === 'lbOpenDir' && ui.lbMeta?.localPath) {
      const dir = ui.lbMeta.localPath.replace(/[\\/][^\\/]+$/, '');
      if (dir) await callBackend('openFolder', { path: dir }).catch(err => toast(err?.message || err));
      return;
    }
    const prevAtt = e.target.closest('[data-preview-att]');
    if (prevAtt) {
      try {
        const res = await callBackend('readAttachmentPreview', { taskId: prevAtt.dataset.previewTask, attachmentId: prevAtt.dataset.previewAtt });
        if (res?.dataUrl) {
          openLightbox(prevAtt.textContent.trim() || '截图预览', res.dataUrl, prevAtt.dataset.previewPath || '', '', '');
        }
      } catch (err) { toast('无法预览图片：' + (err?.message || err)); }
      return;
    }
    if (id === 'closeLightbox') { closeModalLayer($('#imageLightboxModal')); return; }

    if (e.target.closest('#btnSbSortToggle')) {
      ui.sortPanelOpen = !ui.sortPanelOpen;
      if (ui.sortPanelOpen) ui.filterPanelOpen = false;
      syncSidebarFilterOptions(ui.snap?.tasks || []);
      if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
      return;
    }
    if (e.target.closest('#btnSbFilterToggle')) {
      ui.filterPanelOpen = !ui.filterPanelOpen;
      if (ui.filterPanelOpen) ui.sortPanelOpen = false;
      syncSidebarFilterOptions(ui.snap?.tasks || []);
      if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
      return;
    }
    const sortOpt = e.target.closest('[data-sort-by]');
    if (sortOpt) {
      ui.sortBy = sortOpt.dataset.sortBy;
      ui.sortDir = (ui.sortBy === 'time_due' || ui.sortBy === 'requester' || ui.sortBy === 'title') ? 'asc' : 'desc';
      ui.sortPanelOpen = false;
      renderSidebar(); return;
    }
    if (id === 'btnSbSortDir') { ui.sortDir = ui.sortDir === 'asc' ? 'desc' : 'asc'; renderSidebar(); return; }
    if (id === 'btnClearSbSearch') {
      clearTimeout(ui.sbSearchTimer); ui.sbSearchTimer = 0;
      ui.searchQuery = '';
      if ($('#sbSearch')) { $('#sbSearch').value = ''; $('#sbSearch').focus(); }
      renderSidebar(); return;
    }
    if (id === 'btnSbResetFilters' || id === 'btnSbQuickReset') {
      clearTimeout(ui.sbSearchTimer); ui.sbSearchTimer = 0;
      ui.searchQuery = ''; ui.srcFilter = 'all'; ui.timeFilter = 'all'; ui.prioFilter = 'all'; ui.reqFilter = 'all'; ui.catFilter = 'all'; ui.showArchived = false;
      ui.quickDueOnly = false; ui.quickPinnedOnly = false;
      if ($('#sbSearch')) $('#sbSearch').value = '';
      renderSidebar(); return;
    }
    const sf = e.target.closest('[data-sf]');
    if (sf) { ui.srcFilter = sf.dataset.sf; ui.catFilter = 'all'; ui.reqFilter = 'all'; renderSidebar(); return; }
    const selectInboxRange = (anchorId, targetId) => {
      const visibleInbox = [...document.querySelectorAll('#sbInboxGroup .row-item[data-select]')].map(el => el.dataset.select);
      const a = visibleInbox.indexOf(anchorId);
      const b = visibleInbox.indexOf(targetId);
      if (a === -1 || b === -1) {
        if (!ui.batchChecked.includes(targetId)) ui.batchChecked.push(targetId);
        return;
      }
      const [lo, hi] = a <= b ? [a, b] : [b, a];
      const rangeIds = visibleInbox.slice(lo, hi + 1);
      ui.batchChecked = [...new Set([...ui.batchChecked, ...rangeIds])];
    };
    const chk = e.target.closest('[data-chk]');
    if (chk) {
      e.stopPropagation();
      const tid = chk.dataset.chk;
      if (e.shiftKey && ui.lastCheckedInboxId) {
        selectInboxRange(ui.lastCheckedInboxId, tid);
      } else {
        const i = ui.batchChecked.indexOf(tid);
        i === -1 ? ui.batchChecked.push(tid) : ui.batchChecked.splice(i, 1);
      }
      ui.lastCheckedInboxId = tid;
      renderSidebar(); return;
    }
    if (id === 'btnSelectAllInbox') {
      const visible = (ui.snap.tasks||[]).filter(t => t.st === 'inbox' && matchSidebarFilter(t)).map(t => t.id);
      const allSel = visible.length > 0 && visible.every(v => ui.batchChecked.includes(v));
      ui.batchChecked = allSel ? ui.batchChecked.filter(v => !visible.includes(v)) : [...new Set([...ui.batchChecked, ...visible])];
      renderSidebar(); return;
    }
    if (id === 'btnClearBatch') { ui.batchChecked = []; renderSidebar(); return; }
    if (id === 'btnOpenBatchNow') { openDispatchModal(ui.batchChecked, 'claude', 'merge'); return; }
    if (id === 'btnBatchDue') {
      e.stopPropagation();
      if (ui.batchChecked.length) openBatchDuePicker(e.target, [...ui.batchChecked]);
      return;
    }
    if (id === 'btnBatchPrio') {
      e.stopPropagation();
      if (ui.batchChecked.length) openBatchPrioPopover(e.target, [...ui.batchChecked]);
      return;
    }
    if (e.target.closest('#btnOpenPreflightSingle')) { openDispatchModal([ui.selectedId], 'claude'); return; }
    if (id === 'btnAddRepoInPf') {
      await runGuardedAction('addRepo', $('#btnAddRepoInPf'), async () => {
        const prevPaths = new Set((ui.snap?.settings?.repos || []).map(r => r.path));
        try {
          const snap = await callBackend('addRepo');
          if (snap) {
            const added = (snap.settings?.repos || []).find(r => !prevPaths.has(r.path));
            setSnapshot(snap);
            renderDispatchModal(added?.path || '');
          }
        } catch (err) { toast('添加仓库失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnSetDefaultRepoInPf') {
      const val = $('#pfRepo')?.value || '';
      await runGuardedAction('setDefWs', $('#btnSetDefaultRepoInPf'), async () => {
        try {
          const snap = await callBackend('setDefaultWorkspace', { path: val });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) { ui.settingsDraft.defaultWorkspace = snap.settings?.defaultWorkspace || ''; ui.settingsDraft.repos = snap.settings?.repos || []; }
            renderDispatchModal(val);
            toast(val === '__noncode__' ? '已将「独立任务工作目录」设为默认' : `已设为默认工作目录：${val}`);
          }
        } catch (err) { toast('设置默认目录失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnPickDefaultWs') {
      await runGuardedAction('pickDefWs', $('#btnPickDefaultWs'), async () => {
        try {
          const res = await callBackend('pickDefaultWorkspace');
          if (res?.snapshot) {
            setSnapshot(res.snapshot);
            if (ui.settingsDraft) {
              ui.settingsDraft.defaultWorkspace = res.snapshot.settings?.defaultWorkspace || '';
              ui.settingsDraft.repos = res.snapshot.settings?.repos || [];
            }
            renderSettingsModal();
            if (res.path) toast(`已设为默认工作目录：${res.path}`);
          }
        } catch (err) { toast('选择默认目录失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnClearDefaultWs') {
      await runGuardedAction('clearDefWs', $('#btnClearDefaultWs'), async () => {
        try {
          const snap = await callBackend('setDefaultWorkspace', { path: '' });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) ui.settingsDraft.defaultWorkspace = '';
            renderSettingsModal();
            toast('已清除默认工作目录，将按任务智能匹配');
          }
        } catch (err) { toast('清除失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnAddRepoInSettings') {
      await runGuardedAction('addRepoSet', $('#btnAddRepoInSettings'), async () => {
        captureActiveSettingsTab();
        try {
          const snap = await callBackend('addRepo');
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) ui.settingsDraft.repos = snap.settings?.repos || [];
            renderSettingsModal();
          }
        } catch (err) { toast('添加目录失败：' + (err?.message || err)); }
      });
      return;
    }
    const setDefRepoBtn = e.target.closest('[data-set-def-repo]');
    if (setDefRepoBtn) {
      const rp = setDefRepoBtn.dataset.setDefRepo;
      await runGuardedAction('setDefRepo:' + rp, setDefRepoBtn, async () => {
        try {
          const snap = await callBackend('setDefaultWorkspace', { path: rp });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) ui.settingsDraft.defaultWorkspace = snap.settings?.defaultWorkspace || '';
            renderSettingsModal();
            toast(`已设为默认工作目录：${rp}`);
          }
        } catch (err) { toast('设置默认目录失败：' + (err?.message || err)); }
      });
      return;
    }
    const rmRepoBtn = e.target.closest('[data-rm-repo]');
    if (rmRepoBtn) {
      const rp = rmRepoBtn.dataset.rmRepo;
      await runGuardedAction('rmRepo:' + rp, rmRepoBtn, async () => {
        try {
          const snap = await callBackend('removeRepo', { path: rp });
          if (snap) {
            setSnapshot(snap);
            if (ui.settingsDraft) {
              ui.settingsDraft.repos = snap.settings?.repos || [];
              ui.settingsDraft.defaultWorkspace = snap.settings?.defaultWorkspace || '';
            }
            renderSettingsModal();
            toast('已从常用目录列表移除');
          }
        } catch (err) { toast('移除失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnPfAttach' && ui.pfOrder[0]) {
      const targetIds = (ui.pfStrategy === 'split' && ui.pfOrder.length > 1) ? [...ui.pfOrder] : [ui.pfOrder[0]];
      await runGuardedAction('pickAtt:' + targetIds[0], $('#btnPfAttach'), async () => {
        try {
          const r = await callBackend('pickAndAttachFile', { taskId: targetIds[0] });
          let latestSnap = r?.snapshot;
          if (targetIds.length > 1 && r?.attachment?.storedPath) {
            for (const tid of targetIds.slice(1)) {
              const r2 = await callBackend('attachFilePaths', { taskId: tid, paths: [r.attachment.storedPath], deliverNow: false });
              if (r2?.snapshot) latestSnap = r2.snapshot;
            }
          }
          if (latestSnap) { setSnapshot(latestSnap); renderDispatchModal(); }
        } catch (err) { toast('附加失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnPfAttachText' && ui.pfOrder[0]) { ui.attachTextTaskId = ui.pfOrder[0]; ui.attachTextRefreshPf = true; $('#atName').value = ''; $('#atContent').value = ''; openModalLayer($('#attachTextModal')); setTimeout(() => $('#atContent').focus(), 40); return; }
    if (id === 'closeAttachText' || id === 'cancelAttachText') { closeModalLayer($('#attachTextModal')); return; }
    if (id === 'confirmAttachText' && ui.attachTextTaskId) {
      if (ui.inFlightActions.has('attachText')) return;
      ui.inFlightActions.add('attachText');
      const btn = $('#confirmAttachText');
      if (btn) btn.disabled = true;
      try {
        const targetIds = (ui.attachTextRefreshPf && ui.pfStrategy === 'split' && ui.pfOrder.length > 1) ? [...ui.pfOrder] : [ui.attachTextTaskId];
        const name = $('#atName').value.trim();
        const content = $('#atContent').value;
        let lastRes = null;
        for (const tid of targetIds) {
          lastRes = await callBackend('attachText', { taskId: tid, name, content });
        }
        closeModalLayer($('#attachTextModal'));
        if (lastRes?.snapshot) { setSnapshot(lastRes.snapshot); if (ui.attachTextRefreshPf) renderDispatchModal(); toast(`已保存只读附件：${lastRes.attachment?.name || ''}`); }
      } catch (err) { toast('附加失败：' + (err?.message || err)); }
      finally { ui.inFlightActions.delete('attachText'); if (btn) btn.disabled = false; }
      return;
    }

    const qup = e.target.closest('[data-qup]');
    const qdn = e.target.closest('[data-qdn]');
    if (qup || qdn) {
      e.stopPropagation();
      if (ui.inFlightActions.has('reorderQueue')) return;
      const tid = (qup || qdn).dataset.qup || (qup || qdn).dataset.qdn;
      const allQ = (ui.snap.tasks || []).filter(x => x.st === 'queued').map(x => x.id);
      const visQ = (ui.snap.tasks || []).filter(x => x.st === 'queued' && matchSidebarFilter(x)).map(x => x.id);
      const vIdx = visQ.indexOf(tid);
      const swapVis = qup ? (vIdx > 0 ? visQ[vIdx - 1] : null) : (vIdx >= 0 && vIdx < visQ.length - 1 ? visQ[vIdx + 1] : null);
      if (swapVis) {
        const a = allQ.indexOf(tid), b = allQ.indexOf(swapVis);
        if (a !== -1 && b !== -1) [allQ[a], allQ[b]] = [allQ[b], allQ[a]];
        ui.inFlightActions.add('reorderQueue');
        try {
          setSnapshot(await callBackend('reorderQueue', { order: allQ }));
          toast('已调整排队顺序');
        } catch (err) { toast('调整顺序失败：' + (err?.message || err)); }
        finally { ui.inFlightActions.delete('reorderQueue'); }
      }
      return;
    }

    const attTxt = e.target.closest('[data-att-txt]');
    if (attTxt) {
      ui.attachTextTaskId = attTxt.dataset.attTxt; ui.attachTextRefreshPf = false;
      $('#atName').value = ''; $('#atContent').value = ''; openModalLayer($('#attachTextModal'));
      setTimeout(() => $('#atContent').focus(), 40); return;
    }

    const pfb = e.target.closest('[data-pf-bay]'); if (pfb) { ui.pfBay = pfb.dataset.pfBay; applyStationDefaultsToDispatch(ui.pfBay, null); renderDispatchModal(); return; }
    const bs = e.target.closest('[data-bstrat]'); if (bs) { ui.pfStrategy = bs.dataset.bstrat; renderDispatchModal(); return; }
    const ou = e.target.closest('[data-ou]'); if (ou) { const i = +ou.dataset.ou; if (i > 0) { [ui.pfOrder[i-1], ui.pfOrder[i]] = [ui.pfOrder[i], ui.pfOrder[i-1]]; renderDispatchModal(); } return; }
    const od = e.target.closest('[data-od]'); if (od) { const i = +od.dataset.od; if (i < ui.pfOrder.length - 1) { [ui.pfOrder[i+1], ui.pfOrder[i]] = [ui.pfOrder[i], ui.pfOrder[i+1]]; renderDispatchModal(); } return; }
    const or = e.target.closest('[data-or]'); if (or) { ui.pfOrder.splice(+or.dataset.or, 1); if (ui.pfOrder.length) { renderDispatchModal(); } else { closeTermSlashMenu(); closeModalLayer($('#dispatchModal')); } return; }
    const qn = e.target.closest('[data-qnote]'); if (qn) { const ta = $('#pfNote'); ta.value = ta.value.trim() ? `${ta.value.trim()}\n${qn.dataset.qnote}` : qn.dataset.qnote; ta.focus(); return; }

    const sel = e.target.closest('[data-select]');
    if (sel) {
      const tid = sel.dataset.select, item = ui.snap.tasks.find(x => x.id === tid);
      if (item?.st === 'inbox' && e.shiftKey) {
        e.preventDefault();
        const anchor = ui.lastCheckedInboxId || ui.selectedId || tid;
        const visibleInbox = [...document.querySelectorAll('#sbInboxGroup .row-item[data-select]')].map(el => el.dataset.select);
        const a = visibleInbox.indexOf(anchor), b = visibleInbox.indexOf(tid);
        if (a !== -1 && b !== -1) {
          const [lo, hi] = a <= b ? [a, b] : [b, a];
          ui.batchChecked = [...new Set([...ui.batchChecked, ...visibleInbox.slice(lo, hi + 1)])];
        } else if (!ui.batchChecked.includes(tid)) {
          ui.batchChecked.push(tid);
        }
        ui.lastCheckedInboxId = tid;
        renderSidebar(); return;
      }
      if (item?.st === 'inbox' && (e.ctrlKey || e.metaKey)) {
        const i = ui.batchChecked.indexOf(tid);
        i === -1 ? ui.batchChecked.push(tid) : ui.batchChecked.splice(i, 1);
        ui.lastCheckedInboxId = tid;
        renderSidebar(); return;
      }
      saveDrafts();
      ui.pushArmedId = ''; ui.selectedId = tid;
      if (item?.st === 'inbox') ui.lastCheckedInboxId = tid;
      activatePanel('tasks'); return;
    }
    const openReqBtn = e.target.closest('[data-open-req]');
    if (openReqBtn) {
      e.stopPropagation();
      openTaskReqModal(openReqBtn.dataset.openReq);
      return;
    }
    const openAppendBtn = e.target.closest('[data-open-append]');
    if (openAppendBtn) {
      e.stopPropagation();
      openAppendSubtasksModal(openAppendBtn.dataset.openAppend, []);
      return;
    }
    const openRemoveSubBtn = e.target.closest('[data-open-remove-sub]');
    if (openRemoveSubBtn) {
      e.stopPropagation();
      openRemoveSubtaskModal(openRemoveSubBtn.dataset.openRemoveSub, openRemoveSubBtn.dataset.subId);
      return;
    }
    // Explicit Focus jump button ONLY (clicking anywhere else in a Matrix pane stays in Matrix for direct interaction!)
    const focusTaskBtn = e.target.closest('[data-focus-task]');
    if (focusTaskBtn) {
      e.stopPropagation();
      saveDrafts();
      ui.pushArmedId = '';
      ui.selectedId = focusTaskBtn.dataset.focusTask;
      activatePanel('tasks');
      return;
    }
    const mViewBtn = e.target.closest('[data-m-set-view]');
    if (mViewBtn) {
      e.stopPropagation();
      const tid = mViewBtn.dataset.targetTask;
      const v = mViewBtn.dataset.mSetView;
      if (tid && (v === 'term' || v === 'chat')) {
        ui.matrixViewByTask[tid] = v;
        renderMatrix();
      }
      return;
    }
    const mToggleKeys = e.target.closest('[data-m-toggle-keys]');
    if (mToggleKeys) {
      e.stopPropagation();
      const tid = mToggleKeys.dataset.mToggleKeys;
      if (ui.matrixKeysOpen.has(tid)) ui.matrixKeysOpen.delete(tid);
      else ui.matrixKeysOpen.add(tid);
      document.querySelector(`[data-m-keys="${CSS.escape(tid)}"]`)?.classList.toggle('open', ui.matrixKeysOpen.has(tid));
      return;
    }
    const mDensityBtn = e.target.closest('[data-matrix-density]');
    if (mDensityBtn) {
      e.stopPropagation();
      const mode = mDensityBtn.dataset.matrixDensity === 'compact' ? 'compact' : 'comfortable';
      if (ui.matrixDensity !== mode) {
        ui.matrixDensity = mode;
        try { localStorage.setItem('starhelm_matrix_density', mode); } catch (_) {}
        renderMatrix();
      }
      return;
    }
    const mUnmaxBtn = e.target.closest('[data-matrix-unmax]');
    if (mUnmaxBtn) {
      e.stopPropagation();
      if (ui.matrixMaxTaskId) {
        ui.matrixMaxTaskId = '';
        renderMatrix();
      }
      return;
    }
    const mMaxBtn = e.target.closest('[data-m-max]');
    if (mMaxBtn) {
      e.stopPropagation();
      const tid = mMaxBtn.dataset.mMax;
      ui.matrixMaxTaskId = ui.matrixMaxTaskId === tid ? '' : tid;
      renderMatrix();
      return;
    }
    const scrollBottomBtn = e.target.closest('[data-scroll-bottom]');
    if (scrollBottomBtn) {
      e.stopPropagation();
      const kind = scrollBottomBtn.dataset.scrollBottom;
      const sc = kind === 'term'
        ? $('#termScreenBody')
        : kind === 'stream'
          ? $('#streamScroll')
          : scrollBottomBtn.closest('.m-pane')?.querySelector('.m-pane-body');
      if (sc) {
        setScrollStickyBottom(sc, true);
        if (sc.id === 'termScreenBody' || sc.classList?.contains('is-term')) {
          delete sc.dataset.autoScrollingBottom;
          pinScrollToBottom(sc);
        } else {
          sc.dataset.autoScrollingBottom = '1';
          sc.dataset.progScrollUntil = String(performance.now() + 450);
          sc.scrollTo({ top: sc.scrollHeight, behavior: 'smooth' });
        }
      }
      scrollBottomBtn.classList.remove('is-visible');
      return;
    }
    const mTermSendBtn = e.target.closest('[data-m-term-send]');
    if (mTermSendBtn) {
      e.stopPropagation();
      const tid = mTermSendBtn.dataset.mTermSend;
      const pane = mTermSendBtn.closest('.m-pane');
      const inp = pane?.querySelector(`[data-m-term-input="${CSS.escape(tid)}"]`);
      const box = pane?.querySelector('.term-prompt-box');
      if (!inp || !tid) return;
      closeTermSlashMenu(inp);
      const txt = inp.value;
      inp.value = '';
      inp.style.height = '';
      delete ui.drafts['mterm:' + tid];
      if (txt.trim()) {
        ui.termHistory.push(txt);
        if (ui.termHistory.length > 50) ui.termHistory.shift();
        ui.termHistIdx = -1;
        ui.termHistDraft = '';
        appendOptimisticTermEcho(pane?.querySelector('.m-pane-body.is-term'), txt);
        sendTermPayload(tid, { text: txt, enter: true }, box);
      } else {
        sendTermPayload(tid, { text: '\r', raw: true }, box);
      }
      inp.focus();
      return;
    }
    const mChatSendBtn = e.target.closest('[data-m-chat-send]');
    if (mChatSendBtn) {
      e.stopPropagation();
      const tid = mChatSendBtn.dataset.mChatSend;
      const pane = mChatSendBtn.closest('.m-pane');
      const inp = pane?.querySelector(`[data-m-chat-input="${CSS.escape(tid)}"]`);
      const chatBody = pane?.querySelector('.m-pane-body.is-chat');
      if (!inp || !tid) return;
      closeTermSlashMenu(inp);
      const txt = (inp.value || '').trim();
      const staged = [...(ui.composerStaged[tid] || [])];
      if (!txt && !staged.length) return;
      const steerKey = 'steer:' + tid;
      if (ui.inFlightActions.has(steerKey)) return;
      ui.inFlightActions.add(steerKey);
      mChatSendBtn.disabled = true;
      inp.value = '';
      inp.style.height = '';
      delete ui.drafts['mchat:' + tid];
      delete ui.composerStaged[tid];
      updateStagedStripInPlace(tid, `mchat:${tid}`);
      if (chatBody) {
        const label = txt || `（已附 ${staged.length} 个文件）`;
        chatBody.insertAdjacentHTML('beforeend',
          `<div class="t3-user-turn is-optimistic"><div class="t3-user-bubble">${esc(label)}</div><span class="t3-turn-ts">刚刚</span></div>` +
          `<div class="t3-pending-pill"><i class="s-dot run pulse"></i><span>正在送达并等待响应…</span></div>`);
        pinScrollToBottom(chatBody);
      }
      try {
        const snap = await callBackend('sendSteer', {
          taskId: tid,
          text: txt,
          attachments: staged.map(s => ({ name: s.name, mimeType: s.mimeType, dataBase64: s.dataBase64 })),
        });
        chatBody?.querySelectorAll('.is-optimistic, .t3-pending-pill').forEach(el => el.remove());
        setSnapshot(snap);
      } catch (err) {
        chatBody?.querySelectorAll('.is-optimistic, .t3-pending-pill').forEach(el => el.remove());
        if (staged.length) {
          ui.composerStaged[tid] = [...staged, ...(ui.composerStaged[tid] || [])];
          updateStagedStripInPlace(tid, `mchat:${tid}`);
        }
        inp.value = txt;
        autoGrowTextarea(inp);
        ui.drafts['mchat:' + tid] = txt;
        toast('发送失败：' + (err?.message || err));
      } finally {
        ui.inFlightActions.delete(steerKey);
        if (mChatSendBtn.isConnected) mChatSendBtn.disabled = false;
        if (inp.isConnected) inp.focus();
      }
      return;
    }
    const cm = e.target.closest('[data-cm]'); if (cm) { activatePanel(cm.dataset.cm); return; }
    const loadHistBtn = e.target.closest('[data-load-term-hist]');
    if (loadHistBtn) {
      e.stopPropagation();
      const tid = loadHistBtn.dataset.loadTermHist;
      if (!tid || loadHistBtn.disabled) return;
      loadHistBtn.disabled = true;
      const oldTxt = loadHistBtn.textContent;
      loadHistBtn.textContent = '拉取中…';
      try {
        const res = await callBackend('loadTerminalHistory', { taskId: tid });
        if (res?.screen) {
          window.__starhelmEvent('task:screen', { taskId: tid, screen: res.screen, prepend: true });
          const lineCount = String(res.screen).split('\n').filter(Boolean).length;
          toast(`已同步终端完整早期历史记录（共 ${lineCount} 行）`);
        } else {
          toast('当前已是最新终端记录');
        }
      } catch (err) {
        toast('拉取早期记录失败：' + (err?.message || err));
      } finally {
        if (loadHistBtn.isConnected) {
          loadHistBtn.disabled = false;
          loadHistBtn.textContent = oldTxt;
        }
      }
      return;
    }
    const copyTermBtn = e.target.closest('[data-copy-term]');
    if (copyTermBtn) {
      e.stopPropagation();
      const tid = copyTermBtn.dataset.copyTerm;
      const t = (ui.snap?.tasks || []).find(x => x.id === tid);
      const copyTxt = window.StarHelmPTY?.getPlainText(tid) || t?.liveScreen || '';
      if (copyTxt) {
        navigator.clipboard?.writeText(copyTxt)
          .then(() => toast('已复制终端画面'))
          .catch(() => toast('复制失败，请手动选中终端文本复制'));
      }
      return;
    }
    if (id === 'btnToggleTermExpand') {
      ui.termExpanded = !ui.termExpanded;
      $('#termShell')?.classList.toggle('is-expanded', ui.termExpanded);
      const b = $('#btnToggleTermExpand');
      if (b) b.textContent = ui.termExpanded ? '还原高度' : '放大终端';
      return;
    }
    if (id === 'btnToggleTermKeys') {
      ui.termShortcutsOpen = !ui.termShortcutsOpen;
      $('#termKeysBar')?.classList.toggle('open', ui.termShortcutsOpen);
      return;
    }
    const hintActBtn = e.target.closest('[data-term-hint-act]');
    if (hintActBtn) {
      e.stopPropagation();
      const act = hintActBtn.dataset.termHintAct;
      const tid = hintActBtn.dataset.targetTask || $('#termShell')?.dataset?.termTask || ui.selectedId;
      if (act === 'esc') {
        sendTermPayload(tid, { text: '\x1b', raw: true });
      } else if (hintActBtn.dataset.targetTask) {
        if (ui.matrixKeysOpen.has(tid)) ui.matrixKeysOpen.delete(tid);
        else ui.matrixKeysOpen.add(tid);
        document.querySelector(`[data-m-keys="${CSS.escape(tid)}"]`)?.classList.toggle('open', ui.matrixKeysOpen.has(tid));
      } else {
        ui.termShortcutsOpen = !ui.termShortcutsOpen;
        $('#termKeysBar')?.classList.toggle('open', ui.termShortcutsOpen);
      }
      return;
    }
    const pickSlash = e.target.closest('[data-pick-slash]');
    if (pickSlash) {
      e.stopPropagation();
      const cmd = pickSlash.dataset.pickSlash || '';
      const dock = pickSlash.closest('.term-dock, .m-chat-dock, .composer-bar, .slash-field-wrap');
      const activeInp = ui.slashActiveInput?.isConnected ? ui.slashActiveInput : null;
      const inp = dock?.querySelector('.term-cmd-input, .m-chat-input, #steerInput, #nlDesc, #nlTitle, #pfNote') || activeInp || $('#termCmdInput');
      if (inp && inp.isConnected && cmd) {
        applySlashPickToInput(inp, cmd);
      } else {
        closeTermSlashMenu();
      }
      return;
    }
    // Click interactive TUI picker item (/resume, /model, /skills): navigate immediately (double-click selects!)
    const tuiPickItem = e.target.closest('[data-tui-pick-idx]');
    if (tuiPickItem) {
      e.stopPropagation();
      const targetIdx = Number(tuiPickItem.dataset.tuiPickIdx || 0);
      const curIdx = Number(tuiPickItem.dataset.tuiCurIdx || 0);
      const delta = targetIdx - curIdx;
      const bodyEl = tuiPickItem.closest('#termScreenBody, [data-m-term-body]');
      const tid = bodyEl?.dataset?.mTermBody || $('#termShell')?.dataset?.termTask || ui.selectedId;
      if (delta !== 0) {
        shiftOptimisticTuiSelection(bodyEl, delta);
        const seq = (delta > 0 ? '\x1b[B' : '\x1b[A').repeat(Math.min(Math.abs(delta), 20));
        sendTermPayload(tid, { text: seq, raw: true });
      }
      if (e.detail >= 2) {
        sendTermPayload(tid, { text: '\r', raw: true });
      }
      return;
    }
    const tuiActBtn = e.target.closest('[data-tui-act-delta]');
    if (tuiActBtn) {
      e.stopPropagation();
      const delta = Number(tuiActBtn.dataset.tuiActDelta || 0);
      const bodyEl = tuiActBtn.closest('#termScreenBody, [data-m-term-body]');
      const tid = bodyEl?.dataset?.mTermBody || $('#termShell')?.dataset?.termTask || ui.selectedId;
      const moveSeq = delta !== 0 ? (delta > 0 ? '\x1b[C' : '\x1b[D').repeat(Math.min(Math.abs(delta), 8)) : '';
      if (moveSeq) {
        sendTermPayload(tid, { text: moveSeq, raw: true });
      }
      sendTermPayload(tid, { text: '\r', raw: true });
      return;
    }
    const tuiKbdBtn = e.target.closest('[data-tui-kbd]');
    if (tuiKbdBtn) {
      e.stopPropagation();
      const act = tuiKbdBtn.dataset.tuiKbd;
      const bodyEl = tuiKbdBtn.closest('#termScreenBody, [data-m-term-body]');
      const tid = bodyEl?.dataset?.mTermBody || $('#termShell')?.dataset?.termTask || ui.selectedId;
      const kMap = { up: '\x1b[A', down: '\x1b[B', left: '\x1b[D', right: '\x1b[C', tab: '\t', enter: '\r', esc: '\x1b' };
      if (kMap[act]) {
        if (act === 'up') shiftOptimisticTuiSelection(bodyEl, -1);
        if (act === 'down') shiftOptimisticTuiSelection(bodyEl, 1);
        sendTermPayload(tid, { text: kMap[act], raw: true });
      }
      return;
    }
    // Click inside terminal viewport (Focus or Matrix) without selecting text -> auto-focus its zero-lag prompt input!
    const clickedTermBody = e.target.closest?.('#termScreenBody, [data-m-term-body]');
    if (clickedTermBody && !e.target.closest?.('[data-open-url], [data-open-local-file], [data-open-local-image], [data-tui-pick-idx], [data-tui-kbd], [data-tui-act-delta], [data-copy-code]')) {
      const selTxt = window.getSelection?.()?.toString() || '';
      if (!selTxt) {
        const inp = clickedTermBody.id === 'termScreenBody'
          ? $('#termCmdInput')
          : clickedTermBody.closest('.m-pane')?.querySelector('.term-cmd-input');
        if (inp) inp.focus();
      }
      return;
    }
    if (id === 'btnTogglePtyQuickBar') {
      const tid = $('#termShell')?.dataset?.termTask || ui.selectedId;
      const box = $('#termPromptBox');
      const btn = $('#btnTogglePtyQuickBar');
      const curOpen = box ? !box.classList.contains('is-collapsed') : Boolean(ui.ptyQuickBarByTask?.[tid]);
      const nextOpen = !curOpen;
      if (tid) ui.ptyQuickBarByTask[tid] = nextOpen;
      if (box) box.classList.toggle('is-collapsed', !nextOpen);
      if (btn) btn.classList.toggle('is-active', nextOpen);
      if (nextOpen) $('#termCmdInput')?.focus();
      else window.StarHelmPTY?.focus(tid);
      return;
    }
    const termKeyBtn = e.target.closest('[data-term-key]');
    if (termKeyBtn) {
      e.stopPropagation();
      const tid = termKeyBtn.dataset.targetTask || $('#termShell')?.dataset?.termTask || ui.selectedId;
      const k = termKeyBtn.dataset.termKey;
      const keyMap = {
        esc:       { text: '\x1b', raw: true },
        ctrl_o:    { text: '\x0f', raw: true },
        shift_tab: { text: '\x1b[Z', raw: true },
        up:        { text: '\x1b[A', raw: true },
        down:      { text: '\x1b[B', raw: true },
        enter:     { text: '\r', raw: true },
        ctrl_c:    { interrupt: true },
      };
      if ($('#termShell')?.dataset?.ptyNative === '1' && !termKeyBtn.dataset.targetTask) {
        const rawSeq = k === 'ctrl_c' ? '\x03' : keyMap[k]?.text;
        if (rawSeq) {
          window.StarHelmPTY?.sendRaw(tid, rawSeq);
          window.StarHelmPTY?.focus(tid);
        }
        return;
      }
      if (k === 'up' || k === 'down') {
        const tb = termKeyBtn.closest('.m-pane')?.querySelector('.m-pane-body.is-term') || $('#termScreenBody');
        shiftOptimisticTuiSelection(tb, k === 'up' ? -1 : 1);
      }
      if (keyMap[k]) sendTermPayload(tid, keyMap[k]);
      return;
    }
    if (id === 'btnTermCmdSend') {
      const inp = $('#termCmdInput');
      const shell = $('#termShell');
      const tid = shell?.dataset?.termTask || ui.selectedId;
      if (!inp || !tid) return;
      closeTermSlashMenu(inp);
      const txt = inp.value;
      inp.value = '';
      inp.style.height = '';
      delete ui.drafts['term:' + tid];
      if (shell?.dataset?.ptyNative === '1') {
        const isLivePty = window.StarHelmPTY?.isLive(tid);
        if (isLivePty) {
          if (txt.trim()) {
            ui.termHistory.push(txt);
            if (ui.termHistory.length > 50) ui.termHistory.shift();
            ui.termHistIdx = -1;
            ui.termHistDraft = '';
            sendTermPayload(tid, { text: txt, enter: true }, $('#termPromptBox'));
          } else {
            window.StarHelmPTY?.sendRaw(tid, '\r');
          }
          window.StarHelmPTY?.focus(tid);
        } else if (txt.trim()) {
          // Parked/hibernated PTY after app restart: seamlessly auto-resume via sendSteer (--resume)!
          callBackend('sendSteer', { taskId: tid, text: txt.trim() })
            .then(res => { if (res?.snapshot) setSnapshot(res.snapshot); })
            .catch(err => toast('续接终端失败：' + (err?.message || err)));
        }
        return;
      }
      if (txt.trim()) {
        ui.termHistory.push(txt);
        if (ui.termHistory.length > 50) ui.termHistory.shift();
        ui.termHistIdx = -1;
        ui.termHistDraft = '';
        appendOptimisticTermEcho($('#termScreenBody'), txt);
        sendTermPayload(tid, { text: txt, enter: true }, $('#termPromptBox'));
      } else {
        sendTermPayload(tid, { text: '\r', raw: true }, $('#termPromptBox'));
      }
      inp.focus();
      return;
    }
    const copyCodeBtn = e.target.closest('[data-copy-code]');
    if (copyCodeBtn) {
      e.stopPropagation();
      const codeEl = copyCodeBtn.closest('.t3-code-wrap, .term-code-block')?.querySelector('code, .term-code-pre');
      if (codeEl) {
        navigator.clipboard?.writeText(codeEl.textContent || '')
          .then(() => { copyCodeBtn.textContent = '已复制'; setTimeout(() => { if (copyCodeBtn.isConnected) copyCodeBtn.textContent = '复制代码'; }, 1200); })
          .catch(() => toast('复制代码失败'));
      }
      return;
    }
    const toggleInspBtn = e.target.closest('[data-toggle-inspector]');
    if (toggleInspBtn) {
      e.stopPropagation();
      ui.inspectorCollapsed = !ui.inspectorCollapsed;
      try { localStorage.setItem('starhelm_insp_collapsed', ui.inspectorCollapsed ? '1' : '0'); } catch (_) {}
      const fg = $('#focusGrid');
      fg?.classList.toggle('is-insp-hidden', ui.inspectorCollapsed);
      if (!ui.inspectorCollapsed) {
        const aside = fg?.querySelector('aside.inspector[data-lazy-inspector]');
        if (aside) {
          const tid = aside.dataset.lazyInspector;
          const tk = (ui.snap?.tasks || []).find(x => x.id === tid);
          if (tk) {
            aside.innerHTML = renderFocusInspectorBodyHTML(tk);
            delete aside.dataset.lazyInspector;
            hydrateInlineImages(aside);
          }
        }
      }
      document.querySelectorAll('[data-toggle-inspector]').forEach(btn => {
        if (btn.classList.contains('term-btn')) btn.textContent = ui.inspectorCollapsed ? '显示属性栏' : '宽屏终端';
        else btn.textContent = ui.inspectorCollapsed ? '显示属性' : '宽屏';
      });
      return;
    }
    const toggleRevBtn = e.target.closest('[data-toggle-review-drawer]');
    if (toggleRevBtn) {
      e.stopPropagation();
      const tid = toggleRevBtn.dataset.toggleReviewDrawer;
      const dock = toggleRevBtn.closest('.review-dock');
      const nextOpen = !dock?.classList.contains('is-open');
      ui.reviewDrawerPref[tid] = nextOpen;
      dock?.classList.toggle('is-open', nextOpen);
      toggleRevBtn.textContent = nextOpen ? '收起详情' : '编辑回写 / 重做';
      return;
    }
    const copyFileBtn = e.target.closest('[data-copy-file-path]');
    if (copyFileBtn) {
      e.stopPropagation();
      const fp = copyFileBtn.dataset.copyFilePath || '';
      if (fp) {
        navigator.clipboard?.writeText(fp)
          .then(() => toast('已复制文件路径：' + fp.split(/[\\/]/).pop()))
          .catch(() => toast('复制路径失败'));
      }
      return;
    }
    const copySummaryBtn = e.target.closest('[data-copy-summary]');
    if (copySummaryBtn) {
      e.stopPropagation();
      const t = (ui.snap?.tasks || []).find(x => x.id === copySummaryBtn.dataset.copySummary);
      if (t?.summary) {
        navigator.clipboard?.writeText(t.summary)
          .then(() => { copySummaryBtn.textContent = '已复制'; setTimeout(() => { if (copySummaryBtn.isConnected) copySummaryBtn.textContent = '复制全文'; }, 1200); })
          .catch(() => toast('复制失败'));
      }
      return;
    }
    const copyMsgBtn = e.target.closest('[data-copy-msg]');
    if (copyMsgBtn) {
      e.stopPropagation();
      const bodyEl = copyMsgBtn.closest('.t3-asst-turn')?.querySelector('.t3-msg-body');
      const txt = bodyEl?.dataset?.rawMsg || bodyEl?.innerText || '';
      if (txt) {
        navigator.clipboard?.writeText(txt)
          .then(() => { copyMsgBtn.textContent = '已复制'; setTimeout(() => { if (copyMsgBtn.isConnected) copyMsgBtn.textContent = '复制'; }, 1200); })
          .catch(() => toast('复制回复失败'));
      }
      return;
    }
    const rv = e.target.closest('[data-rv]');
    if (rv) {
      saveDrafts();
      const mode = rv.dataset.rv === 'term' ? 'term' : rv.dataset.rv === '1' ? 'raw' : 'steps';
      if (ui.selectedId) ui.streamViewByTask[ui.selectedId] = mode;
      ui.rawView = mode === 'raw';
      const cur = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
      ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${cur ? getTaskStreamView(cur) : ''}|${computeSelectedTaskSig(cur)}`;
      renderFocus();
      return;
    }

    if (id === 'btnApplyRunCfg' || id === 'btnHotApplyRunCfg') {
      const tid = ui.selectedId;
      if (!tid) return;
      const applyNow = id === 'btnHotApplyRunCfg';
      await runGuardedAction('runCfg:' + tid, e.target, async () => {
        const payload = {
          taskId: tid,
          model: ($('#liveModel')?.value || '').trim(),
          effort: ($('#liveEffort')?.value || '').trim(),
          mode: $('#liveMode')?.value || 'autonomous_local',
          sandbox: ($('#liveSandbox')?.value || '').trim(),
          applyNow,
        };
        try {
          const res = await callBackend('updateTaskRunConfig', payload);
          delete ui.drafts['livecfg:' + tid];
          if (res?.snapshot) setSnapshot(res.snapshot);
          toast(applyNow ? '已按新参数热切并保留上下文继续执行' : '运行参数已更新，将在下一轮生效');
        } catch (err) {
          toast('更新参数失败：' + (err?.message || err));
        }
      });
      return;
    }

    if (id === 'btnSteer') {
      const tid = ui.selectedId;
      const steerKey = 'steer:' + tid;
      if (ui.inFlightActions.has(steerKey)) return;
      const inp = $('#steerInput');
      closeTermSlashMenu(inp);
      const txt = (inp?.value || '').trim();
      const staged = [...(ui.composerStaged[tid] || [])];
      if (!txt && !staged.length) return;
      const payload = {
        taskId: tid,
        text: txt,
        attachments: staged.map(s => ({ name: s.name, mimeType: s.mimeType, dataBase64: s.dataBase64 })),
      };
      const btn = $('#btnSteer');
      ui.inFlightActions.add(steerKey);
      if (btn) btn.disabled = true;
      if (inp) { inp.value = ''; inp.style.height = ''; }
      delete ui.drafts['steer:' + tid];
      delete ui.composerStaged[tid];
      updateStagedStripInPlace(tid, 'composer');
      const spine = $('#traceSpine');
      const sc = $('#streamScroll');
      if (spine && !spine.querySelector('.term-shell')) {
        const label = txt || `（已附 ${staged.length} 个文件）`;
        spine.insertAdjacentHTML('beforeend',
          `<div class="t3-user-turn is-optimistic"><div class="t3-user-bubble">${esc(label)}</div><span class="t3-turn-ts">刚刚</span></div>` +
          `<div class="t3-pending-pill"><i class="s-dot run pulse"></i><span>正在送达并等待响应…</span></div>`);
        if (sc) pinScrollToBottom(sc);
      }
      try {
        const snap = await callBackend('sendSteer', payload);
        spine?.querySelectorAll('.is-optimistic, .t3-pending-pill').forEach(el => el.remove());
        setSnapshot(snap);
        if (staged.length) toast(`已发送补充内容（含 ${staged.length} 个只读附件）`);
      } catch (err) {
        spine?.querySelectorAll('.is-optimistic, .t3-pending-pill').forEach(el => el.remove());
        if (staged.length) {
          ui.composerStaged[tid] = [...staged, ...(ui.composerStaged[tid] || [])];
          updateStagedStripInPlace(tid, 'composer');
        }
        if (inp) { inp.value = txt; autoGrowTextarea(inp); }
        ui.drafts['steer:' + tid] = txt;
        toast('发送补充内容失败：' + (err?.message || err));
      } finally {
        ui.inFlightActions.delete(steerKey);
        if (btn && btn.isConnected) btn.disabled = false;
      }
      return;
    }
    const pa = e.target.closest('[data-pick-att]');
    if (pa) {
      const tid = pa.dataset.pickAtt;
      const inTermPrompt = Boolean(pa.closest('#termPromptBox'));
      await runGuardedAction('pickAtt:' + tid, pa, async () => {
        try {
          const res = await callBackend('pickAndAttachFile', { taskId: tid, deliverNow: !inTermPrompt });
          if (res?.snapshot) {
            setSnapshot(res.snapshot);
            if (inTermPrompt && res.attachment?.storedPath) {
              insertPathsIntoTermInput($('#termCmdInput'), [res.attachment.storedPath]);
              toast(`已将文件路径填入终端输入框：${res.attachment.name}（Enter 发送）`);
            } else if (res.attachment) {
              toast(`已附加只读文件：${res.attachment.name}`);
            }
          }
        } catch (err) { toast('附加失败：' + (err?.message || err)); }
      });
      return;
    }
    const su = e.target.closest('[data-sync-upd]');
    if (su) {
      await runGuardedAction('syncUpd:' + su.dataset.syncUpd, su, async () => {
        try { setSnapshot(await callBackend('syncSourceUpdate', { taskId: su.dataset.syncUpd })); toast('已同步来源更新给智能体'); }
        catch (err) { toast('同步更新失败：' + (err?.message || err)); }
      });
      return;
    }
    const du = e.target.closest('[data-dismiss-upd]');
    if (du) {
      await runGuardedAction('dismissUpd:' + du.dataset.dismissUpd, du, async () => {
        try { setSnapshot(await callBackend('dismissSourceUpdate', { taskId: du.dataset.dismissUpd })); toast('已忽略此条来源更新提示'); }
        catch (err) { toast('关闭提示失败：' + (err?.message || err)); }
      });
      return;
    }
    const rInbox = e.target.closest('[data-reset-inbox]');
    if (rInbox) {
      const tid = rInbox.dataset.resetInbox;
      await runGuardedAction('lifecycle:' + tid, rInbox, async () => {
        try {
          const snap = await callBackend('resetTaskToInbox', { taskId: tid });
          delete ui.streamViewByTask[tid];
          delete ui.matrixViewByTask[tid];
          delete ui.reviewDrawerPref[tid];
          setSnapshot(snap);
          toast('已退回待派发并关闭关联会话，可重新派发');
        } catch (err) { toast('退回待派发失败：' + (err?.message || err)); }
      });
      return;
    }
    const odDir = e.target.closest('[data-open-dir]');
    if (odDir) { try { await callBackend('openFolder', { path: odDir.dataset.openDir }); } catch (err) { toast(err?.message || String(err)); } return; }
    const ouUrl = e.target.closest('[data-open-url]');
    if (ouUrl) {
      e.preventDefault();
      if (ouUrl.closest('.md-wysiwyg')) return;
      try { await callBackend('openExternalURL', { url: ouUrl.dataset.openUrl }); } catch (err) { toast(err?.message || String(err)); }
      return;
    }

    const cpo = e.target.closest('[data-cp-opt]');
    if (cpo) {
      const tid = cpo.dataset.cpOpt;
      const curTask = (ui.snap?.tasks || []).find(x => x.id === tid);
      const armKey = `${tid}:${curTask?.activeCheckpoint?.id || ''}:${cpo.dataset.opt || ''}`;
      if (cpo.dataset.risk === '1' && ui.pushArmedId !== armKey) {
        saveDrafts();
        ui.pushArmedId = armKey;
        renderFocus();
        toast('高危卡点二次确认：再次点击放行');
        return;
      }
      await runGuardedAction('cpReply:' + tid, cpo, async () => {
        ui.pushArmedId = '';
        try {
          setSnapshot(await callBackend('replyCheckpoint', { taskId: tid, options: [cpo.dataset.opt], answer: '' }));
          toast('已回送决定，任务恢复执行');
        } catch (err) { toast('回送决定失败：' + (err?.message || err)); }
      });
      return;
    }
    const cps = e.target.closest('[data-cp-send]');
    if (cps) {
      const tid = cps.dataset.cpSend;
      const inp = $('#cpAnswerInput');
      const ans = (inp?.value || '').trim();
      if (!ans) return;
      await runGuardedAction('cpReply:' + tid, cps, async () => {
        try {
          const snap = await callBackend('replyCheckpoint', { taskId: tid, answer: ans });
          if (inp) inp.value = '';
          delete ui.drafts['cp:' + tid];
          ui.pushArmedId = '';
          setSnapshot(snap);
          toast('已回送回复');
        } catch (err) {
          toast('回送回复失败：' + (err?.message || err));
        }
      });
      return;
    }

    const acc = e.target.closest('[data-accept]');
    if (acc) {
      const tid = acc.dataset.accept;
      const tObj = (ui.snap?.tasks || []).find(x => x.id === tid);
      const wbInp = $('#wbEditInput');
      const note = wbInp?.value || '';
      const wb = acc.dataset.wb === '1';
      // Batch task: open the subtask checklist confirmation modal (all checked by default) so user can pick which subtasks completed!
      if (tObj && Array.isArray(tObj.subtasks) && tObj.subtasks.length > 0) {
        openCloseTaskModal(tObj, { mode: 'accept', writeback: wb, note: note || cleanLegacyWritebackText(tObj.wb || '') });
        return;
      }
      await runGuardedAction('lifecycle:' + tid, acc, async () => {
        const stSel = wb ? $('#rvTargetStatus') : null;
        const statusId = stSel ? (stSel.value || '') : '';
        const statusName = stSel ? (stSel.selectedOptions?.[0]?.dataset?.stName || '') : '';
        try {
          const res = await callBackend('reviewAccept', { taskId: tid, writeback: wb, note, statusId, statusName });
          if (wbInp) wbInp.value = '';
          delete ui.drafts['wb:' + tid];
          delete ui.drafts['rvst:' + tid];
          if (res?.snapshot) setSnapshot(res.snapshot);
          toast(res?.hint || (wb ? (statusName ? `已验收并流转「${statusName}」` : '已验收并完成回写') : '已标记仅本地完成'));
        } catch (err) {
          await refreshSnapshot();
          toast('验收/回写失败：' + (err?.message || err));
        }
      });
      return;
    }
    const rwb = e.target.closest('[data-retry-wb]');
    if (rwb) {
      const tid = rwb.dataset.retryWb;
      await runGuardedAction('retryWb:' + tid, rwb, async () => {
        try {
          const res = await callBackend('retryWriteback', { taskId: tid, note: $('#wbEditInput')?.value || '' });
          if (res?.snapshot) setSnapshot(res.snapshot);
          toast(res?.hint || '回写重试成功');
        } catch (err) { toast('回写仍失败：' + (err?.message || err)); }
      });
      return;
    }
    const rw = e.target.closest('[data-rework]');
    if (rw) {
      const tid = rw.dataset.rework;
      await runGuardedAction('lifecycle:' + tid, rw, async () => {
        const rwInp = $('#rwFeedbackInput');
        const fb = (rwInp?.value || '').trim() || '请按验收标准继续完善';
        const stId = $('#rwStationSel')?.value || '';
        try {
          const snap = await callBackend('reviewRework', { taskId: tid, feedback: fb, stationId: stId });
          if (rwInp) rwInp.value = '';
          delete ui.drafts['rw:' + tid];
          delete ui.drafts['rwst:' + tid];
          delete ui.drafts['rvst:' + tid];
          delete ui.drafts['wb:' + tid];
          delete ui.drafts['livecfg:' + tid];
          setSnapshot(snap);
          toast('已带意见退回智能体重做');
        } catch (err) { toast('退回重做失败：' + (err?.message || err)); }
      });
      return;
    }
    const ab = e.target.closest('[data-abort]');
    if (ab) {
      const tid = ab.dataset.abort;
      await runGuardedAction('lifecycle:' + tid, ab, async () => {
        try { setSnapshot(await callBackend('abortTask', { taskId: tid })); toast('已中止任务并释放槽位'); }
        catch (err) { toast('中止任务失败：' + (err?.message || err)); }
      });
      return;
    }
    const wd = e.target.closest('[data-withdraw]');
    if (wd) {
      const tid = wd.dataset.withdraw;
      await runGuardedAction('lifecycle:' + tid, wd, async () => {
        try {
          delete ui.drafts['livecfg:' + tid];
          setSnapshot(await callBackend('withdrawQueued', { taskId: tid }));
          toast('已撤回至待派发');
        }
        catch (err) { toast('撤回失败：' + (err?.message || err)); }
      });
      return;
    }
    const rd = e.target.closest('[data-redispatch]');
    if (rd) {
      const tObj = (ui.snap?.tasks || []).find(x => x.id === rd.dataset.redispatch);
      openDispatchModal([rd.dataset.redispatch], tObj?.bay || 'claude');
      return;
    }
    const ar = e.target.closest('[data-archive]');
    if (ar) {
      const tid = ar.dataset.archive;
      const prevTask = (ui.snap?.tasks || []).find(x => x.id === tid);
      const prevSt = prevTask?.st === 'done' ? 'done' : 'inbox';
      await runGuardedAction('lifecycle:' + tid, ar, async () => {
        try {
          setSnapshot(await callBackend('archiveTask', { taskId: tid }));
          toast('已归档', {
            onUndo: async () => {
              setSnapshot(await callBackend('unarchiveTask', { taskId: tid, targetStatus: prevSt }));
              toast('已撤销归档');
            }
          });
        } catch (err) { toast(err?.message || String(err)); }
      });
      return;
    }

    // Settings modal navigation & actions
    const openStab = e.target.closest('[data-open-stab]');
    if (openStab) { closeDockOverlay(); openSettingsModal(openStab.dataset.openStab); return; }
    const stab = e.target.closest('[data-stab]');
    if (stab) { captureActiveSettingsTab(); ui.settingsTab = stab.dataset.stab; renderSettingsModal(); return; }
    const setDtMode = e.target.closest('[data-set-dtmode]');
    if (setDtMode) { captureActiveSettingsTab(); ui.settingsDraft.dingTalkMode = setDtMode.dataset.setDtmode; renderSettingsModal(); return; }
    const dtDay = e.target.closest('[data-dt-day]');
    if (dtDay) {
      captureActiveSettingsTab();
      const arr = [...(ui.settingsDraft.dingTalkActiveDays || [1, 2, 3, 4, 5])];
      const v = Number(dtDay.dataset.dtDay), idx = arr.indexOf(v);
      if (idx === -1) arr.push(v); else if (arr.length > 1) arr.splice(idx, 1);
      arr.sort((a, b) => a - b);
      ui.settingsDraft.dingTalkActiveDays = arr; renderSettingsModal(); return;
    }
    const dtPreset = e.target.closest('[data-dt-days-preset]');
    if (dtPreset) {
      captureActiveSettingsTab();
      ui.settingsDraft.dingTalkActiveDays = dtPreset.dataset.dtDaysPreset === 'everyday' ? [1, 2, 3, 4, 5, 6, 7] : [1, 2, 3, 4, 5];
      renderSettingsModal(); return;
    }
    if (id === 'setDtAtMeAlways') { captureActiveSettingsTab(); ui.settingsDraft.dingTalkAtMeAlways = ui.settingsDraft.dingTalkAtMeAlways === false; renderSettingsModal(); return; }
    if (id === 'setDtWatchDirect') { captureActiveSettingsTab(); ui.settingsDraft.dingTalkWatchDirect = ui.settingsDraft.dingTalkWatchDirect === false; renderSettingsModal(); return; }
    if (id === 'setDtWatchGroup') { captureActiveSettingsTab(); ui.settingsDraft.dingTalkWatchGroup = ui.settingsDraft.dingTalkWatchGroup === false; renderSettingsModal(); return; }
    if (id === 'setDtWatchSelfReply') { captureActiveSettingsTab(); ui.settingsDraft.dingTalkWatchSelfReply = ui.settingsDraft.dingTalkWatchSelfReply === false; renderSettingsModal(); return; }
    if (id === 'setDtBlockAtMeIgnored') { captureActiveSettingsTab(); ui.settingsDraft.dingTalkBlockAtMeIgnored = !ui.settingsDraft.dingTalkBlockAtMeIgnored; renderSettingsModal(); return; }
    if (id === 'setDtSyncDida') { captureActiveSettingsTab(); ui.settingsDraft.dingTalkSyncToDida = !ui.settingsDraft.dingTalkSyncToDida; renderSettingsModal(); return; }
    if (id === 'btnDismissDwsBanner') { ui.dwsOnboardDismissed = true; renderSidebar(); return; }
    if (id === 'btnInstallDWS' || id === 'btnQuickInstallLoginDWS') {
      if (ui.dwsInstalling) return;
      const autoLogin = id === 'btnQuickInstallLoginDWS';
      ui.dwsInstalling = true;
      renderSidebar();
      if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
      toast('正在从官方镜像下载钉钉 dws 组件，请稍候...');
      try {
        const r = await callBackend('installDWS');
        ui.dwsInstalling = false;
        if (r?.snapshot) {
          if ($('#settingsModal')?.classList.contains('open')) {
            ui.settingsDraft = JSON.parse(JSON.stringify(r.snapshot.settings));
          }
          setSnapshot(r.snapshot);
          if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
        }
        toast(`dws ${r?.install?.version || ''} 安装成功（${r?.install?.source || '官方源'}）`);
        if (autoLogin || !r?.status?.ready) {
          ui.dwsLoggingIn = true;
          renderSidebar();
          if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
          await callBackend('startDWSLogin');
          toast('已在浏览器打开钉钉扫码授权页，扫码确认后星舵会自动启用收消息');
        }
      } catch (err) {
        ui.dwsInstalling = false;
        ui.dwsLoggingIn = false;
        renderSidebar();
        if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
        toast('安装 dws 失败：' + (err?.message || err));
      }
      return;
    }
    if (id === 'btnLoginDWS' || id === 'btnQuickLoginDWS') {
      if (ui.dwsLoggingIn) return;
      ui.dwsLoggingIn = true;
      renderSidebar();
      if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
      try {
        await callBackend('startDWSLogin');
        toast('已在浏览器打开钉钉扫码授权页，扫码确认后星舵会自动启用收消息');
      } catch (err) {
        ui.dwsLoggingIn = false;
        renderSidebar();
        if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
        toast(err?.message || String(err));
      }
      return;
    }
    if (id === 'btnSyncDtNow') {
      await runGuardedAction('syncDingTalkNow', $('#btnSyncDtNow'), async () => {
        const btn = $('#btnSyncDtNow');
        if (btn) btn.textContent = '巡检中...';
        try {
          if (!(await saveCurrentSettings())) return;
          const b2 = $('#btnSyncDtNow');
          if (b2) { b2.disabled = true; b2.textContent = '巡检中...'; }
          const r = await callBackend('syncDingTalkNow');
          if (r?.snapshot) setSnapshot(r.snapshot);
          if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
          toast(r?.created > 0 ? `钉钉巡检完成：新增 ${r.created} 条待办` : '钉钉巡检完成：暂无新的待办');
        } catch (err) { toast('钉钉巡检失败：' + (err?.message || err)); }
        finally { const b = $('#btnSyncDtNow'); if (b) { b.disabled = false; b.textContent = '立即拉取巡检'; } }
      });
      return;
    }
    if (id === 'setDida2Way') { captureActiveSettingsTab(); ui.settingsDraft.didaTwoWaySync = ui.settingsDraft.didaTwoWaySync === false; renderSettingsModal(); return; }
    if (id === 'setDidaInbox') { captureActiveSettingsTab(); ui.settingsDraft.didaIncludeInbox = ui.settingsDraft.didaIncludeInbox === false; renderSettingsModal(); return; }
    if (id === 'setYx2Way') { captureActiveSettingsTab(); ui.settingsDraft.yunxiaoTwoWaySync = ui.settingsDraft.yunxiaoTwoWaySync === false; renderSettingsModal(); return; }
    const dSt = e.target.closest('[data-dida-st]');
    if (dSt) {
      captureActiveSettingsTab();
      const arr = [...(ui.settingsDraft.didaStatuses || ['undone'])];
      const v = dSt.dataset.didaSt, idx = arr.indexOf(v);
      if (idx === -1) arr.push(v); else if (arr.length > 1) arr.splice(idx, 1);
      ui.settingsDraft.didaStatuses = arr; renderSettingsModal(); return;
    }
    const dKd = e.target.closest('[data-dida-kind]');
    if (dKd) {
      captureActiveSettingsTab();
      const arr = [...(ui.settingsDraft.didaKinds || ['TEXT', 'CHECKLIST', 'NOTE'])];
      const v = dKd.dataset.didaKind, idx = arr.indexOf(v);
      if (idx === -1) arr.push(v); else if (arr.length > 1) arr.splice(idx, 1);
      ui.settingsDraft.didaKinds = arr; renderSettingsModal(); return;
    }
    const dPr = e.target.closest('[data-dida-prio]');
    if (dPr) {
      captureActiveSettingsTab();
      const arr = [...(ui.settingsDraft.didaPriorities || [])];
      const v = Number(dPr.dataset.didaPrio), idx = arr.indexOf(v);
      if (idx === -1) arr.push(v); else arr.splice(idx, 1);
      ui.settingsDraft.didaPriorities = arr; renderSettingsModal(); return;
    }
    const yCt = e.target.closest('[data-yx-cat]');
    if (yCt) {
      captureActiveSettingsTab();
      const arr = [...(ui.settingsDraft.yunxiaoCategories || ['Req', 'Task', 'Bug'])];
      const v = yCt.dataset.yxCat, idx = arr.indexOf(v);
      if (idx === -1) arr.push(v); else if (arr.length > 1) arr.splice(idx, 1);
      ui.settingsDraft.yunxiaoCategories = arr; renderSettingsModal(); return;
    }
    const yStChip = e.target.closest('[data-yx-st-pick]');
    if (yStChip) {
      captureActiveSettingsTab();
      const arr = [...(ui.settingsDraft.yunxiaoSelectedStatuses || [])];
      const v = yStChip.dataset.yxStPick, idx = arr.indexOf(v);
      if (idx === -1) arr.push(v); else arr.splice(idx, 1);
      ui.settingsDraft.yunxiaoSelectedStatuses = arr;
      ui.settingsDraft.yunxiaoStatusScope = arr.length > 0 ? 'custom' : 'open';
      renderSettingsModal();
      return;
    }
    if (id === 'btnYxStPresetDev') {
      captureActiveSettingsTab();
      ui.settingsDraft.yunxiaoSelectedStatuses = ['待确认', '待处理', '已确认', '待排期', '设计中', '待开发', '处理中', '开发中', '再次打开'];
      ui.settingsDraft.yunxiaoStatusScope = 'custom';
      renderSettingsModal();
      return;
    }
    if (id === 'btnYxStClear') {
      captureActiveSettingsTab();
      ui.settingsDraft.yunxiaoSelectedStatuses = [];
      ui.settingsDraft.yunxiaoStatusScope = 'open';
      renderSettingsModal();
      return;
    }
    if (id === 'btnYxStRefresh') {
      await runGuardedAction('fetchYunxiaoStatuses', $('#btnYxStRefresh'), async () => {
        captureActiveSettingsTab();
        ui.yxStatusesLoading = true;
        renderSettingsModal();
        try {
          const list = await callBackend('fetchYunxiaoStatuses', { force: true });
          if (Array.isArray(list) && list.length) { ui.yxStatusesCatalog = list; toast(`已刷新 ${list.length} 个云效工作流状态`); }
        } catch {}
        finally {
          ui.yxStatusesLoading = false;
          if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
        }
      });
      return;
    }
    if (id === 'btnDidaOAuth') {
      await runGuardedAction('startDidaOAuth', $('#btnDidaOAuth'), async () => {
        if (!(await saveCurrentSettings())) return;
        toast('已打开浏览器，请在滴答清单页面点击授权...');
        try {
          const snap = await callBackend('startDidaOAuth');
          ui.settingsDraft = JSON.parse(JSON.stringify(snap.settings));
          setSnapshot(snap);
          if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
          toast('滴答清单授权成功，已完成同步！');
        } catch (err) {
          toast('滴答授权未完成：' + (err?.message || err));
        }
      });
      return;
    }
    if (id === 'btnClearDidaTok') { if (await saveCurrentSettings(c => { c.didaToken = ''; c.hasDidaToken = false; c.didaTokenExpiresAt = ''; })) toast('已清除滴答令牌'); return; }
    if (id === 'btnClearYxTok') { if (await saveCurrentSettings(c => { c.yunxiaoToken = ''; c.hasYunxiaoToken = false; })) toast('已清除云效令牌'); return; }
    const testSrc = e.target.closest('[data-test-src]');
    if (testSrc) {
      const srcId = testSrc.dataset.testSrc;
      await runGuardedAction('testSrc:' + srcId, testSrc, async () => {
        if (!(await saveCurrentSettings())) return;
        toast('正在测试连接...');
        try {
          const res = await callBackend('testSourceConnection', { sourceId: srcId });
          toast(res?.ready ? `连接成功：${res.detail || '就绪'}` : `连接未就绪：${res?.reason || '请检查端点与令牌'}`);
          await refreshSnapshot();
          if ($('#settingsModal').classList.contains('open')) renderSettingsModal();
        } catch (err) {
          toast('测试失败：' + (err?.message || err));
        }
      });
      return;
    }

    const setTh = e.target.closest('[data-set-th]');
    if (setTh) {
      const t = THEMES.find(x => x.id === setTh.dataset.setTh);
      if (t) {
        if (await saveCurrentSettings(c => { c.themeId = t.id; c.colorMode = t.mode; c.customAccent = ''; })) {
          toast(`已切换全局主题：${t.name}`);
        }
      }
      return;
    }
    const setCm = e.target.closest('[data-set-cm]');
    if (setCm) {
      const nextMode = setCm.dataset.setCm;
      await saveCurrentSettings(c => {
        c.colorMode = nextMode;
        const resolved = resolveTheme(c);
        c.themeId = resolved.id;
      });
      return;
    }
    const setBl = e.target.closest('[data-set-blur]'); if (setBl) { await saveCurrentSettings(c => { c.blurStrength = setBl.dataset.setBlur; }); return; }
    const setMo = e.target.closest('[data-set-motion]'); if (setMo) { await saveCurrentSettings(c => { c.motionLevel = setMo.dataset.setMotion; }); return; }
    const setFn = e.target.closest('[data-set-font]'); if (setFn) { await saveCurrentSettings(c => { c.fontPreset = setFn.dataset.setFont; }); return; }
    const setFs = e.target.closest('[data-set-fscale]'); if (setFs) { await saveCurrentSettings(c => { c.fontScale = Number(setFs.dataset.setFscale); }); return; }
    const setIs = e.target.closest('[data-set-iso]'); if (setIs) { await saveCurrentSettings(c => { c.isolationPolicy = setIs.dataset.setIso; }); return; }
    const rstOv = e.target.closest('[data-reset-ov]');
    if (rstOv) {
      const sid = rstOv.dataset.resetOv;
      await runGuardedAction('resetOv:' + sid, rstOv, async () => {
        try {
          const snap = await callBackend('resetStationOverride', { stationId: sid });
          // Update snapshot FIRST (so any renderAll capture reads pre-reset DOM without resurrecting sid),
          // then apply the station override reset onto ui.settingsDraft and re-render cleanly.
          setSnapshot(snap);
          if (ui.settingsDraft) {
            captureActiveSettingsTab();
            ui.settingsDraft.stationOverrides = ui.settingsDraft.stationOverrides || {};
            if (snap?.settings?.stationOverrides && sid in snap.settings.stationOverrides) {
              ui.settingsDraft.stationOverrides[sid] = JSON.parse(JSON.stringify(snap.settings.stationOverrides[sid]));
            } else {
              delete ui.settingsDraft.stationOverrides[sid];
            }
          } else if (snap?.settings) {
            ui.settingsDraft = JSON.parse(JSON.stringify(snap.settings));
          }
          if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
          toast('已恢复自动识别');
        } catch (err) { toast('恢复自动识别失败：' + (err?.message || err)); }
      });
      return;
    }
    // Custom Agent & MCP Library click handlers
    if (id === 'btnAddCustomAgent') { openCustomAgentModal(null); return; }
    const caEditBtn = e.target.closest('[data-ca-edit]');
    if (caEditBtn) {
      const ca = (ui.settingsDraft?.customAgents || ui.snap?.settings?.customAgents || []).find(x => x.id === caEditBtn.dataset.caEdit);
      if (ca) openCustomAgentModal(ca);
      return;
    }
    const caDupBtn = e.target.closest('[data-ca-dup]');
    if (caDupBtn) {
      const src = (ui.settingsDraft?.customAgents || ui.snap?.settings?.customAgents || []).find(x => x.id === caDupBtn.dataset.caDup);
      if (src) {
        const copy = JSON.parse(JSON.stringify(src));
        copy.id = '';
        copy.name = (copy.name || '自定义智能体') + ' 副本';
        copy.apiKey = '';
        copy.hasApiKey = false;
        openCustomAgentModal(copy);
      }
      return;
    }
    const caDelBtn = e.target.closest('[data-ca-del]');
    if (caDelBtn) {
      const cid = caDelBtn.dataset.caDel;
      const list = ui.settingsDraft?.customAgents || ui.snap?.settings?.customAgents || [];
      const hit = list.find(x => x.id === cid);
      if (!hit) return;
      const delStationId = 'custom:' + cid;
      if (await saveCurrentSettings(c => {
        c.customAgents = (c.customAgents || []).filter(x => x.id !== cid);
        if (c.stationOverrides && delStationId in c.stationOverrides) delete c.stationOverrides[delStationId];
        if (c.dingTalkAgentStation === delStationId) c.dingTalkAgentStation = '';
        if (c.polishAgentStation === delStationId) c.polishAgentStation = '';
      })) {
        loadDtReplyDraftsFromSession();
        let draftChanged = false;
        Object.keys(ui.dtReplyDrafts || {}).forEach(k => {
          if (ui.dtReplyDrafts[k]?.engine === delStationId) {
            ui.dtReplyDrafts[k].engine = '';
            draftChanged = true;
          }
        });
        if (draftChanged) persistDtReplyDraftsToSession();
        toast(`已删除自定义智能体「${hit.name}」`);
      }
      return;
    }
    const caTestBtn = e.target.closest('[data-ca-test]');
    if (caTestBtn) {
      const cid = caTestBtn.dataset.caTest;
      const ca = (ui.settingsDraft?.customAgents || ui.snap?.settings?.customAgents || []).find(x => x.id === cid);
      if (!ca) return;
      await runGuardedAction('testCa:' + cid, caTestBtn, async () => {
        try {
          const r = await callBackend('testCustomAgent', ca);
          toast(`「${ca.name}」连接成功（${r?.latencyMs || 0}ms）：${String(r?.reply || 'OK').slice(0, 60)}`);
        } catch (err) {
          toast(`「${ca.name}」连接失败：` + (err?.message || err), 'warn');
        }
      });
      return;
    }
    if (id === 'btnAddMCP') { openMcpEditModal(null); return; }
    if (id === 'btnImportLocalMCP') { openMcpImportModal(); return; }
    const mcpEditBtn = e.target.closest('[data-mcp-edit]');
    if (mcpEditBtn) {
      const m = (ui.settingsDraft?.mcpServers || ui.snap?.settings?.mcpServers || []).find(x => x.id === mcpEditBtn.dataset.mcpEdit);
      if (m) openMcpEditModal(m);
      return;
    }
    const mcpToggleBtn = e.target.closest('[data-mcp-toggle]');
    if (mcpToggleBtn) {
      const mid = mcpToggleBtn.dataset.mcpToggle;
      if (await saveCurrentSettings(c => {
        c.mcpServers = (c.mcpServers || []).map(m => m.id === mid ? { ...m, enabled: !m.enabled } : m);
      })) {
        toast('已更新 MCP 状态');
      }
      return;
    }
    const mcpDelBtn = e.target.closest('[data-mcp-del]');
    if (mcpDelBtn) {
      const mid = mcpDelBtn.dataset.mcpDel;
      if (await saveCurrentSettings(c => {
        c.mcpServers = (c.mcpServers || []).filter(m => m.id !== mid);
        c.customAgents = (c.customAgents || []).map(ca => ({
          ...ca,
          mcpServerIds: (ca.mcpServerIds || []).filter(x => x !== mid),
        }));
      })) {
        toast('已移除 MCP 服务');
      }
      return;
    }
    const caPreset = e.target.closest('[data-ca-preset]');
    if (caPreset) {
      const presets = {
        deepseek:  { name: 'DeepSeek 助手', protocol: 'openai',    baseUrl: 'https://api.deepseek.com/v1',                     model: 'deepseek-chat',     role: '高性价比研发排查、代码修改与润色' },
        qwen:      { name: '通义千问 Qwen', protocol: 'openai',    baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1', model: 'qwen-plus',         role: '中文理解、文档整理与快速响应' },
        glm:       { name: '智谱 GLM',     protocol: 'openai',    baseUrl: 'https://open.bigmodel.cn/api/paas/v4',            model: 'glm-4-plus',        role: '综合编码与中文对话分析' },
        kimi:      { name: 'Moonshot Kimi',protocol: 'openai',    baseUrl: 'https://api.moonshot.cn/v1',                      model: 'kimi-k2-0905-preview', role: '长上下文分析与方案归纳' },
        anthropic: { name: 'Claude API',   protocol: 'anthropic', baseUrl: 'https://api.anthropic.com',                       model: 'claude-sonnet-4-6', role: '深度代码理解与严格评审' },
        ollama:    { name: 'Ollama 本地模型', protocol: 'openai',  baseUrl: 'http://127.0.0.1:11434/v1',                       model: 'qwen2.5-coder:14b', role: '本地离线隐私模型（免 API Key）' },
      };
      const p = presets[caPreset.dataset.caPreset];
      if (p) {
        if (!$('#caName').value.trim()) $('#caName').value = p.name;
        $('#caProtocol').value = p.protocol;
        $('#caBaseUrl').value = p.baseUrl;
        $('#caModel').value = p.model;
        if (!$('#caRole').value.trim()) $('#caRole').value = p.role;
      }
      return;
    }
    if (id === 'caToolsEnabled') {
      const on = !e.target.classList.contains('on');
      e.target.classList.toggle('on', on);
      if ($('#caToolsGrid')) $('#caToolsGrid').style.opacity = on ? '1' : '0.45';
      return;
    }
    if (id === 'caEnabled' || id === 'caShowInDock' || id === 'mcpEnabled') {
      e.target.classList.toggle('on');
      return;
    }
    if (id === 'btnTestCa') { testCustomAgentInModal(); return; }
    if (id === 'saveCaModal') { saveCustomAgentFromModal(); return; }
    if (id === 'closeCaModal' || id === 'cancelCaModal') { closeModalLayer($('#customAgentModal')); return; }
    if (id === 'saveMcpEdit') { saveMcpFromModal(); return; }
    if (id === 'closeMcpEdit' || id === 'cancelMcpEdit') { closeModalLayer($('#mcpEditModal')); return; }
    if (id === 'closeMcpImport' || id === 'cancelMcpImport') { closeModalLayer($('#mcpImportModal')); return; }
    if (id === 'btnMcpImportSelectAll') {
      document.querySelectorAll('#mcpImportBody input[data-import-mcp]').forEach(cb => {
        if (cb.dataset.already !== '1') cb.checked = true;
      });
      return;
    }
    if (id === 'confirmMcpImport') { confirmImportLocalMCPs(); return; }
    if (id === 'setGlass') { await saveCurrentSettings(c => { c.glassEnabled = !c.glassEnabled; }); return; }
    if (id === 'setSoundEnabled') { await saveCurrentSettings(c => { c.soundEnabled = c.soundEnabled === false; }); return; }
    const prevSnd = e.target.closest('[data-preview-sound]');
    if (prevSnd) {
      const evKey = prevSnd.dataset.previewSound;
      const selMap = { incoming: '#setSoundIncoming', completed: '#setSoundCompleted', attention: '#setSoundAttention' };
      const preset = $(selMap[evKey])?.value || 'chime';
      const vol = Number($('#setSoundVol')?.value || ui.snap?.settings?.soundVolume || 80);
      if (preset === 'none') { toast('当前已选「静音」，切换其他音效即可试听'); return; }
      callBackend('previewSound', { preset, volume: vol }).catch(() => {});
      return;
    }
    if (id === 'btnPreviewIncomingFx') {
      closeSettingsModal();
      previewIncomingArrivalDemo();
      return;
    }
    if (id === 'setDnd') { await saveCurrentSettings(c => { c.dndEnabled = !c.dndEnabled; }); return; }
    if (id === 'setAuto') { await saveCurrentSettings(c => { c.autostartEnabled = !c.autostartEnabled; }); return; }
    if (id === 'setAutoSilent') { await saveCurrentSettings(c => { c.autostartSilent = !c.autostartSilent; }); return; }
    if (id === 'setCloseTray') { await saveCurrentSettings(c => { c.closeToTray = !c.closeToTray; }); return; }
    if (id === 'setMinTray') { await saveCurrentSettings(c => { c.minimizeToTray = !c.minimizeToTray; }); return; }
    if (id === 'btnResetAccent') { await saveCurrentSettings(c => { c.customAccent = ''; }); return; }
    if (id === 'btnSaveSettings') { if (await saveCurrentSettings()) toast('设置已保存并立即生效'); return; }
    if (id === 'btnCleanupWs' || id === 'sbRetentionBtn') {
      await runGuardedAction('cleanupWorkspaces', e.target, async () => {
        try { const r = await callBackend('cleanupWorkspaces'); if (r?.snapshot) setSnapshot(r.snapshot); toast(`已清理 ${r?.removed || 0} 个过期任务目录`); }
        catch (err) { toast(err?.message || String(err)); }
      });
      return;
    }

    const ci = e.target.closest('[data-ci]');
    if (ci) { const acts = $('#cmdList')._acts || []; closeModalLayer($('#cmdModal')); acts[+ci.dataset.ci]?.run(); }
  });

  // Live slider, accent input, WYSIWYG toolbar focus preservation & Yunxiao @mention autocomplete
  document.addEventListener('mousedown', e => {
    const pick = e.target.closest('[data-pick-mention]');
    if (pick) {
      e.preventDefault();
      insertMentionMember(Number(pick.dataset.pickMention));
      return;
    }
    // Keep focus inside input when clicking scrollbar or item inside .term-slash-menu!
    if (e.target.closest('.term-slash-menu')) {
      e.preventDefault();
      return;
    }
    // Keep text selection & caret inside WYSIWYG editor when clicking toolbar format buttons!
    if (e.target.closest('.md-tb-btn[data-md-act]') || e.target.closest('.md-tb-btn[data-trigger-mention]')) {
      e.preventDefault();
    }
  });
  document.addEventListener('selectionchange', () => { refreshToolbarActiveStates(); });
  document.addEventListener('input', e => {
    if (e.target.id === 'taskCommentInput') {
      if (ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = e.target.value;
      autoSizeMdTextarea(e.target);
      syncMentionMenuFromCaret(e.target);
    }
    if (e.target.id === 'taskCommentWysiwyg') {
      syncWysiwygEmptyClass(e.target);
      if (ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = htmlToMarkdown(e.target);
      syncMentionMenuFromCaret(e.target);
      refreshToolbarActiveStates();
    }
    if (e.target.id === 'cmtEditInput') {
      if (ui.editingComment) ui.editingComment.content = e.target.value;
      autoSizeMdTextarea(e.target);
    }
    if (e.target.id === 'cmtEditWysiwyg') {
      syncWysiwygEmptyClass(e.target);
      if (ui.editingComment) ui.editingComment.content = htmlToMarkdown(e.target);
      refreshToolbarActiveStates();
    }
    if (e.target.id === 'sbSearch') {
      const val = e.target.value;
      if ($('#btnClearSbSearch')) $('#btnClearSbSearch').style.display = val ? 'inline-flex' : 'none';
      clearTimeout(ui.sbSearchTimer);
      ui.sbSearchTimer = setTimeout(() => { ui.searchQuery = val; renderSidebar(); }, 90);
    }
    if (e.target.id === 'setOpSlider') {
      const v = Number(e.target.value);
      $('#setOpLbl').textContent = v + '%';
      const cfg = Object.assign({}, ui.settingsDraft || ui.snap?.settings || {}, { glassOpacity: v });
      applyAppearance(cfg);
    }
    if (e.target.id === 'setSoundVol') {
      const v = Number(e.target.value);
      if ($('#setSoundVolLbl')) $('#setSoundVolLbl').textContent = v + '%';
    }
    if (e.target.id === 'setAccentPick') {
      const cfg = Object.assign({}, ui.settingsDraft || ui.snap?.settings || {}, { customAccent: e.target.value });
      applyAppearance(cfg);
    }
  });
  document.addEventListener('keyup', e => {
    if ((e.target.id === 'taskCommentInput' || e.target.id === 'taskCommentWysiwyg') && ['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) {
      syncMentionMenuFromCaret(e.target);
    }
    if (e.target.id === 'taskCommentWysiwyg' || e.target.id === 'cmtEditWysiwyg') refreshToolbarActiveStates();
  });
  document.addEventListener('click', e => {
    if (e.target.id === 'taskCommentInput' || e.target.id === 'taskCommentWysiwyg') syncMentionMenuFromCaret(e.target);
    if (e.target.closest?.('.md-wysiwyg')) refreshToolbarActiveStates();
  });
  document.addEventListener('change', async e => {
    if (e.target.id === 'sbCatFilter') { ui.catFilter = e.target.value; renderSidebar(); }
    if (e.target.id === 'sbTimeFilter') { ui.timeFilter = e.target.value; renderSidebar(); }
    if (e.target.id === 'sbPrioFilter') { ui.prioFilter = e.target.value; renderSidebar(); }
    if (e.target.id === 'sbReqFilter') { ui.reqFilter = e.target.value; renderSidebar(); }
    if (e.target.id === 'pfRepo') { syncPfDefaultRepoBtn(); }
    if (e.target.id === 'sbShowArchived') { ui.showArchived = Boolean(e.target.checked); renderSidebar(); }
    if (e.target.id === 'rvTargetStatus') {
      const rtid = e.target.dataset.rvTask;
      if (rtid) ui.drafts['rvst:' + rtid] = e.target.value;
    }
    if (e.target.id === 'setDidaTime' || e.target.id === 'setYxTime' || e.target.id === 'setYxStatus') {
      captureActiveSettingsTab();
      if (e.target.id === 'setYxStatus' && e.target.value !== 'custom' && ui.settingsDraft) {
        ui.settingsDraft.yunxiaoSelectedStatuses = [];
      }
      renderSettingsModal();
    }
    if (e.target.id === 'setOpSlider') await saveCurrentSettings(c => { c.glassOpacity = Number(e.target.value); });
    if (e.target.id === 'setSoundVol') {
      const vol = Number(e.target.value);
      const p = [$('#setSoundCompleted')?.value, $('#setSoundIncoming')?.value, $('#setSoundAttention')?.value].find(v => v && v !== 'none') || 'chime';
      callBackend('previewSound', { preset: p, volume: vol }).catch(() => {});
      await saveCurrentSettings(c => { c.soundVolume = vol; });
    }
    if (e.target.id === 'setSoundIncoming' || e.target.id === 'setSoundCompleted' || e.target.id === 'setSoundAttention') {
      const preset = e.target.value;
      const vol = Number($('#setSoundVol')?.value || ui.snap?.settings?.soundVolume || 80);
      if (preset !== 'none') callBackend('previewSound', { preset, volume: vol }).catch(() => {});
      await saveCurrentSettings(c => {
        if (e.target.id === 'setSoundIncoming') c.soundIncoming = preset;
        if (e.target.id === 'setSoundCompleted') c.soundCompleted = preset;
        if (e.target.id === 'setSoundAttention') c.soundAttention = preset;
      });
    }
    if (e.target.id === 'setAccentPick') await saveCurrentSettings(c => { c.customAccent = e.target.value; });
    if (e.target.id === 'mcpTransport') {
      const isHttp = e.target.value === 'http';
      if ($('#mcpStdioFields')) $('#mcpStdioFields').style.display = isHttp ? 'none' : 'flex';
      if ($('#mcpHttpFields')) $('#mcpHttpFields').style.display = isHttp ? 'flex' : 'none';
    }
    if (e.target.id === 'dtPolishEngineSel') {
      saveDtReplyDraftState();
    }
    if (e.target.matches?.('[data-ov-dock]')) {
      const sid = e.target.dataset.ovDock;
      const show = Boolean(e.target.checked);
      try {
        const snap = await callBackend('toggleStationDock', { stationId: sid, showInDock: show });
        if (ui.settingsDraft) {
          ui.settingsDraft.stationOverrides = ui.settingsDraft.stationOverrides || {};
          ui.settingsDraft.stationOverrides[sid] = {
            ...(ui.settingsDraft.stationOverrides[sid] || { stationId: sid, enabled: true }),
            hiddenInDock: !show,
          };
        }
        setSnapshot(snap);
        toast(show ? '已恢复在工位坞显示' : '已从工位坞隐藏（派发弹窗与设置仍可用）');
      } catch (err) {
        e.target.checked = !show;
        toast('切换失败：' + (err?.message || err), 'warn');
      }
    }
    if (e.target.matches?.('[data-ca-dock]')) {
      const cid = e.target.dataset.caDock;
      const show = Boolean(e.target.checked);
      try {
        const snap = await callBackend('toggleStationDock', { stationId: 'custom:' + cid, showInDock: show });
        if (ui.settingsDraft && Array.isArray(ui.settingsDraft.customAgents)) {
          ui.settingsDraft.customAgents = ui.settingsDraft.customAgents.map(ca => ca.id === cid ? { ...ca, showInDock: show } : ca);
        }
        setSnapshot(snap);
        toast(show ? '已在工位坞显示' : '已从工位坞隐藏');
      } catch (err) {
        e.target.checked = !show;
        toast('切换失败：' + (err?.message || err), 'warn');
      }
    }
  });
  // Form / settings / editor modals require explicit Close / Cancel button clicks (no accidental backdrop dismissal).
  const bindSafeBackdropDismiss = (modalEl, onClose) => {
    if (!modalEl) return;
    let downOnBackdrop = false;
    modalEl.addEventListener('mousedown', e => { downOnBackdrop = (e.target === modalEl); });
    modalEl.addEventListener('click', e => {
      const ok = downOnBackdrop && e.target === modalEl;
      downOnBackdrop = false;
      if (ok) onClose();
    });
  };
  if (window.matchMedia) {
    window.matchMedia('(prefers-color-scheme: light)').addEventListener('change', () => {
      if (ui.snap?.settings?.colorMode === 'system') applyAppearance(ui.snap.settings);
    });
  }

  // =========================================================================
  // Custom Agent & MCP Library Modal Controllers
  // =========================================================================
  function openCustomAgentModal(existing) {
    const isEdit = Boolean(existing && existing.id);
    $('#caModalTitle').textContent = isEdit ? `编辑自定义智能体 · ${existing.name || ''}` : '新建自定义智能体';
    $('#caId').value = existing?.id || '';
    $('#caHasKey').value = existing?.hasApiKey ? '1' : '';
    $('#caName').value = existing?.name || '';
    $('#caProtocol').value = existing?.protocol === 'anthropic' ? 'anthropic' : 'openai';
    $('#caRole').value = existing?.role || '';
    $('#caBaseUrl').value = existing?.baseUrl || '';
    $('#caModel').value = existing?.model || '';
    $('#caApiKey').value = '';
    $('#caApiKey').placeholder = existing?.hasApiKey ? '已保存 API Key（留空保持不变）' : '输入 API Key（本地 Ollama 可留空）';
    $('#caSysPrompt').value = existing?.systemPrompt || '';
    $('#caDefaultMode').value = existing?.defaultMode || 'autonomous_local';
    $('#caTemp').value = (existing && typeof existing.temperature === 'number' && Number.isFinite(existing.temperature) && existing.temperature >= 0) ? existing.temperature : 0.2;
    $('#caMaxTokens').value = existing?.maxTokens > 0 ? existing.maxTokens : 4096;
    $('#caMaxTurns').value = existing?.maxToolTurns > 0 ? existing.maxToolTurns : 16;

    const toolsOn = existing ? Boolean(existing.toolsEnabled) : true;
    $('#caToolsEnabled').classList.toggle('on', toolsOn);
    if ($('#caToolsGrid')) $('#caToolsGrid').style.opacity = toolsOn ? '1' : '0.45';
    const enabledTools = Array.isArray(existing?.enabledTools) && existing.enabledTools.length ? new Set(existing.enabledTools) : null;
    document.querySelectorAll('#caToolsGrid input[data-ca-tool]').forEach(cb => {
      cb.checked = enabledTools ? enabledTools.has(cb.dataset.caTool) : true;
    });

    const allMCPs = ui.settingsDraft?.mcpServers || ui.snap?.settings?.mcpServers || [];
    const mountedSet = new Set(existing?.mcpServerIds || []);
    const mcpHost = $('#caMcpList');
    const mcpHint = $('#caMcpCountHint');
    if (mcpHint) mcpHint.textContent = allMCPs.length ? `共 ${allMCPs.length} 个可用` : '暂无 MCP（可在工位设置中导入或添加）';
    if (mcpHost) {
      mcpHost.innerHTML = allMCPs.length
        ? allMCPs.map(m => `<label class="ca-chk" title="${esc(m.transport === 'http' ? (m.url || '') : (m.command || ''))}"><input type="checkbox" data-ca-mcp="${esc(m.id)}" ${mountedSet.has(m.id) ? 'checked' : ''} ${m.enabled || mountedSet.has(m.id) ? '' : 'disabled'} /> ${esc(m.name)}${m.enabled ? '' : ' (已停用)'}</label>`).join('')
        : `<div style="grid-column:1/-1;font-size:11.5px;color:var(--text-3)">尚未配置 MCP 服务，保存后可随时在「MCP 服务库」导入或添加再挂载。</div>`;
    }

    $('#caEnabled').classList.toggle('on', existing ? existing.enabled !== false : true);
    $('#caShowInDock').classList.toggle('on', existing ? existing.showInDock !== false : true);
    const testEl = $('#caTestResult');
    if (testEl) { testEl.style.display = 'none'; testEl.textContent = ''; testEl.className = 'ca-test-res'; }
    openModalLayer($('#customAgentModal'));
    setTimeout(() => $('#caName')?.focus(), 40);
  }

  function readCustomAgentForm() {
    const enabledTools = [];
    document.querySelectorAll('#caToolsGrid input[data-ca-tool]:checked').forEach(cb => enabledTools.push(cb.dataset.caTool));
    const mcpServerIds = [];
    document.querySelectorAll('#caMcpList input[data-ca-mcp]:checked').forEach(cb => mcpServerIds.push(cb.dataset.caMcp));
    const apiKey = ($('#caApiKey')?.value || '').trim();
    const hasApiKey = Boolean(apiKey || $('#caHasKey')?.value === '1');
    const rawTempStr = ($('#caTemp')?.value || '').trim();
    const rawTemp = rawTempStr === '' ? NaN : Number(rawTempStr);
    const tempVal = Number.isFinite(rawTemp) ? Math.max(0, Math.min(2, rawTemp)) : 0.2;
    return {
      id: ($('#caId')?.value || '').trim(),
      name: ($('#caName')?.value || '').trim(),
      role: ($('#caRole')?.value || '').trim(),
      protocol: $('#caProtocol')?.value === 'anthropic' ? 'anthropic' : 'openai',
      baseUrl: ($('#caBaseUrl')?.value || '').trim(),
      apiKey,
      hasApiKey,
      model: ($('#caModel')?.value || '').trim(),
      systemPrompt: ($('#caSysPrompt')?.value || '').trim(),
      temperature: tempVal,
      maxTokens: Math.max(256, Math.min(65536, Number($('#caMaxTokens')?.value) || 4096)),
      maxToolTurns: Math.max(1, Math.min(40, Number($('#caMaxTurns')?.value) || 16)),
      toolsEnabled: Boolean($('#caToolsEnabled')?.classList.contains('on')),
      enabledTools,
      mcpServerIds,
      defaultMode: $('#caDefaultMode')?.value || 'autonomous_local',
      enabled: Boolean($('#caEnabled')?.classList.contains('on')),
      showInDock: Boolean($('#caShowInDock')?.classList.contains('on')),
    };
  }

  async function testCustomAgentInModal() {
    const ca = readCustomAgentForm();
    const resEl = $('#caTestResult');
    if (!ca.baseUrl || !ca.model) {
      toast('请先填写 API Base URL 和模型名称', 'warn');
      return;
    }
    const btn = $('#btnTestCa');
    if (btn) { btn.disabled = true; btn.textContent = '测试中…'; }
    if (resEl) { resEl.style.display = 'block'; resEl.className = 'ca-test-res'; resEl.textContent = '正在请求模型验证连通性…'; }
    try {
      const r = await callBackend('testCustomAgent', ca);
      if (resEl) {
        resEl.className = 'ca-test-res ok';
        resEl.textContent = `连接成功（耗时 ${r?.latencyMs || 0}ms）· 模型响应：${String(r?.reply || 'OK').slice(0, 120)}`;
      }
    } catch (err) {
      if (resEl) {
        resEl.className = 'ca-test-res err';
        resEl.textContent = '连接失败：' + (err?.message || err);
      }
    } finally {
      if (btn) { btn.disabled = false; btn.textContent = '测试连接'; }
    }
  }

  async function saveCustomAgentFromModal() {
    const ca = readCustomAgentForm();
    if (!ca.name) { toast('请填写智能体名称', 'warn'); $('#caName')?.focus(); return; }
    if (!ca.baseUrl) { toast('请填写 API Base URL', 'warn'); $('#caBaseUrl')?.focus(); return; }
    if (!ca.model) { toast('请填写模型名称', 'warn'); $('#caModel')?.focus(); return; }
    await runGuardedAction('saveCustomAgent', $('#saveCaModal'), async () => {
      const ok = await saveCurrentSettings(c => {
        c.customAgents = Array.isArray(c.customAgents) ? [...c.customAgents] : [];
        if (ca.id) {
          const idx = c.customAgents.findIndex(x => x.id === ca.id);
          if (idx >= 0) c.customAgents[idx] = ca;
          else c.customAgents.push(ca);
        } else {
          c.customAgents.push(ca);
        }
      });
      if (ok) {
        closeModalLayer($('#customAgentModal'));
        toast(`已保存自定义智能体「${ca.name}」`);
      }
    });
  }

  function openMcpEditModal(existing) {
    const isEdit = Boolean(existing && existing.id);
    $('#mcpEditTitle').textContent = isEdit ? `编辑 MCP · ${existing.name || ''}` : '手动添加 MCP 服务';
    $('#mcpId').value = existing?.id || '';
    $('#mcpHasEnv').value = existing?.hasEnv ? '1' : '';
    $('#mcpHasHeaders').value = existing?.hasHeaders ? '1' : '';
    $('#mcpName').value = existing?.name || '';
    const tr = existing?.transport === 'http' ? 'http' : 'stdio';
    $('#mcpTransport').value = tr;
    $('#mcpCommand').value = existing?.command || '';
    $('#mcpArgs').value = formatMcpArgsForTextarea(existing?.args);
    $('#mcpEnv').value = '';
    $('#mcpEnv').placeholder = existing?.hasEnv ? '已保存环境变量（留空保持不变，填写将覆盖）' : '每行 KEY=VALUE（可选）';
    $('#mcpUrl').value = existing?.url || '';
    $('#mcpHeaders').value = '';
    $('#mcpHeaders').placeholder = existing?.hasHeaders ? '已保存请求头（留空保持不变，填写将覆盖）' : '每行 Key: Value（可选）';
    $('#mcpStdioFields').style.display = tr === 'http' ? 'none' : 'flex';
    $('#mcpHttpFields').style.display = tr === 'http' ? 'flex' : 'none';
    $('#mcpEnabled').classList.toggle('on', existing ? existing.enabled !== false : true);
    openModalLayer($('#mcpEditModal'));
    setTimeout(() => $('#mcpName')?.focus(), 40);
  }

  function formatMcpArgsForTextarea(list) {
    if (!Array.isArray(list) || !list.length) return '';
    if (list.length === 1 && /[\s"']/.test(list[0])) {
      if (!list[0].includes('"')) return `"${list[0]}"`;
      if (!list[0].includes("'")) return `'${list[0]}'`;
      return '"' + list[0].replace(/"/g, `"'` + `"` + `'"`) + '"';
    }
    return list.join('\n');
  }

  function parseKeyValueLines(raw, sep) {
    const out = {};
    String(raw || '').split(/\r?\n/).forEach(line => {
      const ln = line.trim();
      if (!ln) return;
      const idx = ln.indexOf(sep);
      if (idx <= 0) return;
      const k = ln.slice(0, idx).trim();
      const v = ln.slice(idx + 1).trim();
      if (k) out[k] = v;
    });
    return out;
  }

  function parseMcpArgsInput(raw) {
    const s = String(raw || '').trim();
    if (!s) return [];
    if (/\r?\n/.test(s)) {
      return s.split(/\r?\n/).map(ln => ln.trim()).filter(Boolean);
    }
    // Windows-safe quote-aware tokenizer: preserves trailing backslashes inside quotes & inline `--flag="val with spaces"`.
    const out = [];
    let cur = '';
    let quote = '';
    let hasTok = false;
    for (let i = 0; i < s.length; i++) {
      const ch = s[i];
      if (quote) {
        if (ch === quote) quote = '';
        else cur += ch;
      } else if (ch === '"' || ch === "'") {
        quote = ch;
        hasTok = true;
      } else if (/\s/.test(ch)) {
        if (hasTok) { out.push(cur); cur = ''; hasTok = false; }
      } else {
        cur += ch;
        hasTok = true;
      }
    }
    if (hasTok) out.push(cur);
    return out.filter(Boolean);
  }

  async function saveMcpFromModal() {
    const id = ($('#mcpId')?.value || '').trim();
    const name = ($('#mcpName')?.value || '').trim();
    const transport = $('#mcpTransport')?.value === 'http' ? 'http' : 'stdio';
    const command = ($('#mcpCommand')?.value || '').trim();
    const rawArgs = ($('#mcpArgs')?.value || '').trim();
    const args = parseMcpArgsInput(rawArgs);
    const env = transport === 'stdio' ? parseKeyValueLines($('#mcpEnv')?.value, '=') : {};
    const url = ($('#mcpUrl')?.value || '').trim();
    const headers = transport === 'http' ? parseKeyValueLines($('#mcpHeaders')?.value, ':') : {};
    const enabled = Boolean($('#mcpEnabled')?.classList.contains('on'));
    if (!name) { toast('请填写 MCP 名称', 'warn'); return; }
    if (transport === 'stdio' && !command) { toast('请填写 stdio 启动命令', 'warn'); return; }
    if (transport === 'http' && !url) { toast('请填写 HTTP MCP 端点 URL', 'warn'); return; }

    const item = {
      id,
      name,
      transport,
      command: transport === 'stdio' ? command : '',
      args: transport === 'stdio' ? args : [],
      env: transport === 'stdio' && Object.keys(env).length ? env : undefined,
      hasEnv: transport === 'stdio' && (Object.keys(env).length > 0 || $('#mcpHasEnv')?.value === '1'),
      url: transport === 'http' ? url : '',
      headers: transport === 'http' && Object.keys(headers).length ? headers : undefined,
      hasHeaders: transport === 'http' && (Object.keys(headers).length > 0 || $('#mcpHasHeaders')?.value === '1'),
      enabled,
      sourceHint: 'manual',
    };
    await runGuardedAction('saveMcp', $('#saveMcpEdit'), async () => {
      const ok = await saveCurrentSettings(c => {
        c.mcpServers = Array.isArray(c.mcpServers) ? [...c.mcpServers] : [];
        if (id) {
          const idx = c.mcpServers.findIndex(x => x.id === id);
          if (idx >= 0) {
            item.sourceHint = c.mcpServers[idx].sourceHint || 'manual';
            c.mcpServers[idx] = item;
          } else {
            c.mcpServers.push(item);
          }
        } else {
          c.mcpServers.push(item);
        }
      });
      if (ok) {
        closeModalLayer($('#mcpEditModal'));
        toast(`已保存 MCP 服务「${name}」`);
      }
    });
  }

  async function openMcpImportModal() {
    const body = $('#mcpImportBody');
    if (body) body.innerHTML = '<div style="color:var(--text-3);font-size:12px">正在只读扫描本机 Claude / Codex / Cursor / Antigravity MCP 配置…</div>';
    openModalLayer($('#mcpImportModal'));
    try {
      const res = await callBackend('discoverLocalMCPs');
      const list = Array.isArray(res?.servers) ? res.servers : [];
      if (!list.length) {
        body.innerHTML = '<div style="color:var(--text-3);font-size:12px;padding:12px 0">未在本机标准位置（~/.claude.json、~/.codex/config.toml、~/.cursor/mcp.json、~/.gemini/...）扫描到可导入的 MCP 服务。你也可以点击「+ 手动添加 MCP」。</div>';
        return;
      }
      body.innerHTML = list.map(s => {
        const target = s.transport === 'http' ? (s.url || '') : [s.command || '', ...(s.args || [])].join(' ');
        const secHint = (s.hasEnv || s.hasHeaders) ? ' · 含凭据(服务端安全导入)' : '';
        return `<label class="mcp-import-item">
          <input type="checkbox" data-import-mcp="${esc(s.sourceKey)}" data-already="${s.alreadyImported ? '1' : '0'}" ${s.alreadyImported ? '' : 'checked'} />
          <div class="mcp-import-meta">
            <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
              <strong>${esc(s.name)}</strong>
              <span class="st-pill-tag accent">${esc(s.sourceHint)}</span>
              <span class="st-pill-tag">${s.transport === 'http' ? 'HTTP/SSE' : 'stdio'}</span>
              ${s.alreadyImported ? '<span class="st-pill-tag">已导入（勾选可更新）</span>' : ''}
            </div>
            <code title="${esc(target)}">${esc(target)}${secHint}</code>
          </div>
        </label>`;
      }).join('');
    } catch (err) {
      if (body) body.innerHTML = `<div style="color:var(--danger);font-size:12px">扫描失败：${esc(err?.message || String(err))}</div>`;
    }
  }

  async function confirmImportLocalMCPs() {
    const keys = [];
    document.querySelectorAll('#mcpImportBody input[data-import-mcp]:checked').forEach(cb => keys.push(cb.dataset.importMcp));
    if (!keys.length) { toast('请至少勾选 1 个要导入的 MCP 服务', 'warn'); return; }
    const btn = $('#confirmMcpImport');
    await runGuardedAction('importLocalMCPs', btn, async () => {
      const origTxt = btn ? btn.textContent : '';
      if (btn) btn.textContent = '导入中…';
      try {
        const res = await callBackend('importLocalMCPs', { keys });
        if (res?.snapshot) {
          if (ui.settingsDraft) {
            captureActiveSettingsTab();
            ui.settingsDraft.mcpServers = JSON.parse(JSON.stringify(res.snapshot.settings?.mcpServers || []));
          } else {
            ui.settingsDraft = JSON.parse(JSON.stringify(res.snapshot.settings));
          }
          setSnapshot(res.snapshot);
        }
        closeModalLayer($('#mcpImportModal'));
        if ($('#settingsModal')?.classList.contains('open')) renderSettingsModal();
        toast(`已安全导入 ${res?.imported || keys.length} 个本机 MCP 服务`);
      } catch (err) {
        toast('导入失败：' + (err?.message || err), 'warn');
      } finally {
        if (btn && btn.isConnected) btn.textContent = origTxt || '导入所选 MCP';
      }
    });
  }

  // Titlebar / Modal Wiring
  $('#btnMin').onclick = () => callBackend('winMinimize');
  $('#btnMax').onclick = () => callBackend('winToggleMaximize');
  $('#btnClose').onclick = () => callBackend('winClose');
  $('#btnToggleMode').onclick = () => {
    const isLight = document.documentElement.dataset.mode === 'light';
    saveCurrentSettings(c => {
      c.colorMode = isLight ? 'dark' : 'light';
      c.themeId = isLight ? (ui.lastDarkTheme || 'carbon-slate') : (ui.lastLightTheme || 'porcelain');
    });
  };
  $('#btnSettings').onclick = () => openSettingsModal();
  $('#closeSettings').onclick = $('#cancelSettings').onclick = closeSettingsModal;
  $('#closeDispatchModal').onclick = $('#cancelDispatch').onclick = () => { closeTermSlashMenu(); closeModalLayer($('#dispatchModal')); };
  $('#confirmDispatch').onclick = submitDispatch;
  $('#dispatchModal').onclick = e => { if (e.target === $('#dispatchModal')) closeTermSlashMenu(); };

  async function openQuitPrompt() {
    try {
      const plan = await callBackend('quitPlan');
      $('#quitCnt').textContent = plan.activeCount;
      let html = '';
      if (plan.detachableTasks?.length) {
        html += `<div class="pf-brief"><div class="pf-brief-top"><span>可后台保活（${plan.detachableTasks.length}）</span><span>下次打开自动重连</span></div>${plan.detachableTasks.map(t => `<div style="font-size:12px">• ${esc(t.title)} (${esc(t.bayName)})</div>`).join('')}</div>`;
      }
      if (plan.blockingTasks?.length) {
        html += `<div class="pf-brief" style="border-color:rgba(var(--warn-rgb),0.45)"><div class="pf-brief-top"><span style="color:var(--warn)">无法脱离保活 · 退出时将被安全中止（${plan.blockingTasks.length}）</span></div>${plan.blockingTasks.map(t => `<div style="font-size:12px">• ${esc(t.title)} (${esc(t.bayName)})</div>`).join('')}</div>`;
      }
      $('#quitPlanDetail').innerHTML = html || `<div style="font-size:12px;color:var(--text-2)">所有活跃任务均支持后台保活。</div>`;
      openModalLayer($('#quitModal'));
      setTimeout(() => ($('#qKeep') || $('#qCancel'))?.focus(), 40);
    } catch (err) {
      toast('获取退出状态失败：' + (err?.message || err));
    }
  }
  $('#qCancel').onclick = () => closeModalLayer($('#quitModal'));
  $('#qKeep').onclick = () => runGuardedAction('confirmQuit', $('#qKeep'), () => callBackend('confirmQuit', { keepDetachable: true }).catch(err => toast('退出失败：' + (err?.message || err))));
  $('#qAbort').onclick = () => runGuardedAction('confirmQuit', $('#qAbort'), () => callBackend('confirmQuit', { keepDetachable: false }).catch(err => toast('退出失败：' + (err?.message || err))));

  // =========================================================================
  // Rich Modals & Multimodal Helpers (Edit, DingTalk Reply, Checkpoint, Incoming Toast)
  // =========================================================================
  async function openEditTaskModal(taskId) {
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    if (!t) return;
    ui.editTaskId = t.id;
    ui.editTaskMeta = ui.taskMetaCache[t.id] || null;
    $('#etModalTitle').textContent = `编辑任务 · ${t.srcLbl}`;
    $('#etTitle').value = t.title || '';
    $('#etDesc').value = t.description || '';
    $('#etStart').value = t.startAt || '';
    $('#etDue').value = t.due || '';
    syncDateTimeInputWrap($('#etStart'));
    syncDateTimeInputWrap($('#etDue'));
    $('#etPrio').value = String(t.priority || 0);
    $('#etTags').value = (t.tags || []).join(', ');
    $('#etProgress').value = String(t.progress || 0);
    $('#etProgVal').textContent = `${t.progress || 0}%`;
    $('#etAssignee').value = t.sourceAssignee || '';
    $('#etExtraNotes').value = t.extraNotes || '';
    $('#etHint').textContent = t.source === 'local'
      ? '本地任务：修改后立即保存在星舵本机数据库'
      : `脱离原平台直接编辑 · 保存后双向同步回 ${t.srcLbl}`;
    const applyMetaToEditForm = meta => {
      ui.editTaskMeta = meta;
      const stSel = $('#etStatus');
      const prevPicked = stSel.dataset.dirty === '1' ? stSel.value : '';
      const statuses = meta?.statuses || [];
      if (statuses.length) {
        stSel.disabled = false;
        const curStLbl = formatSourceStatus(t.sourceStatus, t) || ST_LBL[t.st] || '当前状态';
        const match = (prevPicked && statuses.find(s => s.id === prevPicked)) || statuses.find(s => s.id === t.sourceStatusId || s.id === t.sourceStatus || s.name === t.sourceStatus || s.name === curStLbl);
        const keepOpt = match ? '' : `<option value="" selected>当前：${esc(curStLbl)}（保持不变）</option>`;
        stSel.innerHTML = keepOpt + statuses.map(s => `<option value="${esc(s.id)}">${esc(s.name)}</option>`).join('');
        if (match) stSel.value = match.id;
      } else {
        stSel.disabled = true;
        stSel.innerHTML = `<option value="">${esc(formatSourceStatus(t.sourceStatus, t) || '当前状态')}</option>`;
      }
      const dl = $('#etAssigneeList');
      dl.innerHTML = (meta?.members || []).map(m => `<option value="${esc(m.name)}">${esc(m.username || m.id || '')}</option>`).join('');
      $('#etAssigneeWrap').style.display = (meta?.supportsAssignee || t.source === 'local' || t.source === 'yunxiao') ? 'flex' : 'none';
      $('#etDateRow').style.display = (meta?.supportsStartDue || t.source !== 'yunxiao') ? 'grid' : 'none';
      $('#etTagsWrap').style.display = (meta?.supportsTags || t.source !== 'yunxiao') ? 'flex' : 'none';
      $('#etProgWrap').style.display = meta?.supportsProgress ? 'flex' : 'none';
      $('#etPrioWrap').style.display = (meta?.supportsPriority || t.source !== 'yunxiao') ? 'flex' : 'none';
      const capParts = ['标题', '描述', '本地备注'];
      if (statuses.length) capParts.push('状态流转');
      if (meta?.supportsAssignee) capParts.push('处理人');
      if (meta?.supportsStartDue) capParts.push('起止时间');
      if (meta?.supportsTags) capParts.push('标签');
      if (meta?.supportsProgress) capParts.push('进度');
      $('#etCapHint').textContent = '当前平台支持直接修改：' + capParts.join(' / ');
    };
    applyMetaToEditForm(ui.editTaskMeta || {
      supportsStartDue: t.source !== 'yunxiao',
      supportsTags: t.source !== 'yunxiao',
      supportsPriority: t.source !== 'yunxiao',
      supportsAssignee: t.source === 'yunxiao' || t.source === 'local',
      supportsProgress: t.source === 'dida365' || t.source === 'dingtalk_dida',
    });
    $('#etStatus').dataset.dirty = '0';
    openModalLayer($('#editTaskModal'));
    setTimeout(() => $('#etTitle').focus(), 40);
    if (!ui.taskMetaCache[t.id]) {
      try {
        const meta = await callBackend('fetchTaskMeta', { taskId: t.id });
        if (meta) {
          ui.taskMetaCache[t.id] = meta;
          if (ui.editTaskId === t.id && $('#editTaskModal').classList.contains('open')) applyMetaToEditForm(meta);
        }
      } catch {}
    }
  }
  $('#etProgress')?.addEventListener('input', e => { $('#etProgVal').textContent = `${e.target.value}%`; });
  $('#etStatus')?.addEventListener('change', e => { e.target.dataset.dirty = '1'; });

  const DT_DRAFT_STORAGE_KEY = 'starhelm_dt_reply_drafts_v1';
  function dtDraftKey(taskId) { return taskId || '__standalone__'; }
  function loadDtReplyDraftsFromSession() {
    if (ui._dtDraftsLoaded) return;
    ui._dtDraftsLoaded = true;
    try {
      const raw = sessionStorage.getItem(DT_DRAFT_STORAGE_KEY);
      if (raw) {
        const parsed = JSON.parse(raw);
        if (parsed && typeof parsed === 'object') ui.dtReplyDrafts = parsed;
      }
    } catch {}
  }
  function persistDtReplyDraftsToSession() {
    try {
      const entries = Object.entries(ui.dtReplyDrafts || {});
      if (entries.length > 30) {
        entries.sort((a, b) => (b[1]?.updatedAt || 0) - (a[1]?.updatedAt || 0));
        ui.dtReplyDrafts = Object.fromEntries(entries.slice(0, 30));
      }
      sessionStorage.setItem(DT_DRAFT_STORAGE_KEY, JSON.stringify(ui.dtReplyDrafts || {}));
    } catch {}
  }
  function renderDtVersionBar() {
    const bar = $('#dtVersionBar');
    if (!bar) return;
    const d = ui.dtReplyDrafts?.[dtDraftKey(ui.dtReplyTaskId)];
    const hasPolished = Boolean(d && d.polishedText);
    bar.style.display = hasPolished ? 'inline-flex' : 'none';
    if (!hasPolished) return;
    const cur = ($('#dtReplyText')?.value || '');
    const origOn = d.activeVersion === 'original' || (cur === (d.originalText || '') && cur !== d.polishedText);
    const polOn = !origOn && (d.activeVersion === 'polished' || cur === d.polishedText);
    $('#btnDtUseOrig')?.classList.toggle('is-on', origOn);
    $('#btnDtUsePolished')?.classList.toggle('is-on', polOn);
  }
  function saveDtReplyDraftState(opts = {}) {
    loadDtReplyDraftsFromSession();
    const key = dtDraftKey(ui.dtReplyTaskId);
    const prev = ui.dtReplyDrafts[key] || {};
    const curText = $('#dtReplyText')?.value ?? prev.currentText ?? '';
    const next = {
      ...prev,
      originalText: prev.originalText !== undefined ? prev.originalText : curText,
      currentText: curText,
      style: ui.dtReplyStyle || prev.style || 'professional',
      customPrompt: $('#dtCustomPrompt')?.value ?? prev.customPrompt ?? '',
      engine: $('#dtPolishEngineSel') ? $('#dtPolishEngineSel').value : (prev.engine ?? ''),
      targetMode: ui.dtReplyMode || prev.targetMode || 'group',
      target: $('#dtTargetInput')?.value ?? prev.target ?? '',
      targetId: ui.dtReplyTargetId || '',
      quote: $('#dtQuoteToggle') ? Boolean($('#dtQuoteToggle').checked) : (prev.quote ?? true),
      mentions: Array.isArray(ui.dtReplyMentions) ? ui.dtReplyMentions.map(m => ({ ...m })) : [],
      atAll: Boolean(ui.dtReplyAtAll),
      aiTag: $('#dtAiTag') ? Boolean($('#dtAiTag').checked) : Boolean(prev.aiTag),
      userTouchedTarget: Boolean(prev.userTouchedTarget || opts.touchedTarget),
      userTouchedMentions: Boolean(prev.userTouchedMentions || opts.touchedMentions),
      userTouchedQuote: Boolean(prev.userTouchedQuote || opts.touchedQuote),
      updatedAt: Date.now(),
    };
    // Before first AI polish, edits update originalText too so "原文" always reflects the user's pre-polish draft.
    if (!next.polishedText) {
      next.originalText = curText;
      next.activeVersion = 'original';
    } else if (curText === next.polishedText) {
      next.activeVersion = 'polished';
    } else if (curText === next.originalText) {
      next.activeVersion = 'original';
    }
    ui.dtReplyDrafts[key] = next;
    persistDtReplyDraftsToSession();
    renderDtVersionBar();
  }
  function switchDtReplyVersion(ver) {
    loadDtReplyDraftsFromSession();
    const key = dtDraftKey(ui.dtReplyTaskId);
    const d = ui.dtReplyDrafts[key];
    if (!d) return;
    if (ver === 'original') {
      d.activeVersion = 'original';
      d.currentText = d.originalText || '';
      if ($('#dtReplyText')) $('#dtReplyText').value = d.currentText;
    } else if (ver === 'polished' && d.polishedText) {
      d.activeVersion = 'polished';
      d.currentText = d.polishedText;
      if ($('#dtReplyText')) $('#dtReplyText').value = d.currentText;
    }
    d.updatedAt = Date.now();
    persistDtReplyDraftsToSession();
    renderDtVersionBar();
    $('#dtReplyText')?.focus();
  }
  function clearDtReplyDraft(taskId) {
    loadDtReplyDraftsFromSession();
    delete ui.dtReplyDrafts[dtDraftKey(taskId)];
    persistDtReplyDraftsToSession();
  }

  function closeDingTalkReplyModal(skipSave) {
    if (!skipSave && $('#dingTalkReplyModal')?.classList.contains('open')) {
      saveDtReplyDraftState();
    }
    // Keep any in-flight AI polish running in the background so results are saved into dtReplyDrafts even after accidental backdrop clicks.
    if ($('#dtPolishEngineSel')) delete $('#dtPolishEngineSel').dataset.sig;
    closeModalLayer($('#dingTalkReplyModal'));
  }

  async function refreshDwsStatus() {
    const el = $('#dtDwsText');
    if (el) el.innerHTML = '<i class="s-dot muted" style="margin-right:6px"></i>正在检测本机 dws 通道...';
    try {
      const st = await callBackend('probeDWS');
      ui.dwsStatus = st;
      if (st?.ready) {
        if (el) el.innerHTML = `<i class="s-dot ok" style="margin-right:6px"></i><strong>dws 直发通道就绪</strong> · ${esc(st.corpName || '已登录钉钉')}${st.version ? ` (${esc(st.version)})` : ''}`;
        if ($('#btnDtSend') && !ui.dtSending) $('#btnDtSend').textContent = '确认发送到钉钉';
      } else {
        if (el) el.innerHTML = `<i class="s-dot warn" style="margin-right:6px"></i>${esc(st?.reason || '未检测到 dws，将自动复制并打开钉钉')}`;
        if ($('#btnDtSend') && !ui.dtSending) $('#btnDtSend').textContent = '复制并打开钉钉';
      }
    } catch (err) {
      if (el) el.innerHTML = `<i class="s-dot warn" style="margin-right:6px"></i>检测失败，将使用复制并打开钉钉回退`;
      if ($('#btnDtSend') && !ui.dtSending) $('#btnDtSend').textContent = '复制并打开钉钉';
    }
  }

  function findDtPersonIdByName(rawName) {
    const q = String(rawName || '').trim().toLowerCase();
    if (!q) return '';
    const pool = [...(ui.dtReplyGroupMembers || []), ...(ui.dtDir?.people || [])];
    for (const p of pool) {
      if (!p?.openDingTalkId) continue;
      if ([p.name, p.nick, p.displayName].some(v => String(v || '').trim().toLowerCase() === q)) {
        return p.openDingTalkId;
      }
    }
    return '';
  }

  function canQuoteCurrentDtTarget() {
    const ctx = ui.dtReplyCtx;
    if (!ctx || !ctx.canQuote || !ctx.refMsgId) return false;
    if (ctx.sourceMode !== ui.dtReplyMode) return false;
    const curVal = ($('#dtTargetInput')?.value || '').trim();
    if (ui.dtReplyMode === 'group') {
      if (ui.dtReplyTargetId && ctx.refConvId) return ui.dtReplyTargetId === ctx.refConvId;
      if (curVal && ctx.targetName) return curVal === ctx.targetName;
      return true;
    }
    if (ui.dtReplyTargetId && ctx.refSenderId) return ui.dtReplyTargetId === ctx.refSenderId;
    if (curVal && ctx.targetName) return curVal === ctx.targetName;
    return true;
  }

  function renderDtReplyControls() {
    const isDm = ui.dtReplyMode === 'dm';
    $('#dtTargetModeSeg')?.querySelectorAll('button').forEach(b => b.classList.toggle('active', b.dataset.dtMode === ui.dtReplyMode));
    const lbl = $('#dtTargetLbl');
    if (lbl) lbl.textContent = isDm ? '单聊人员（可搜索或从列表选择）' : '目标群聊（可搜索或从列表选择）';
    const inp = $('#dtTargetInput');
    if (inp) inp.placeholder = isDm ? '点击选择人员，或输入姓名 / 花名筛选...' : '点击选择群聊，或输入群名称筛选...';
    const searchBtn = $('#btnDtSearchGroup');
    if (searchBtn) searchBtn.style.display = isDm ? 'none' : 'inline-flex';
    const pickerBtn = $('#btnDtTogglePicker');
    if (pickerBtn) pickerBtn.textContent = isDm ? '选择人员' : '选择群聊';

    // Quote preview box (only active when replying to the original DingTalk conversation)
    const quoteBox = $('#dtQuoteBox');
    const canQ = canQuoteCurrentDtTarget();
    if (quoteBox) {
      quoteBox.style.display = canQ ? 'flex' : 'none';
      if (canQ) {
        const ctx = ui.dtReplyCtx;
        const who = ctx.refSenderName ? `<span class="dt-quote-sender">${esc(ctx.refSenderName)}：</span>` : '';
        const txt = ctx.refText || '将自动引用该待办对应的原钉钉消息';
        const prev = $('#dtQuotePreview');
        if (prev) {
          prev.innerHTML = `${who}${renderMarkdown(txt, ui.dtReplyTaskId)}`;
          hydrateInlineImages(prev);
        }
      }
    }

    // Group @mention section
    const mSec = $('#dtMentionSection');
    if (mSec) {
      mSec.style.display = isDm ? 'none' : 'flex';
      if (!isDm) {
        const atAllBtn = $('#btnDtAtAll');
        if (atAllBtn) atAllBtn.classList.toggle('is-on', Boolean(ui.dtReplyAtAll));
        const chipsEl = $('#dtMentionChips');
        if (chipsEl) {
          const chips = [];
          if (ui.dtReplyAtAll) {
            chips.push(`<span class="dt-mention-chip is-all">@所有人<button type="button" data-rm-dt-mention="__ALL__" title="移除">×</button></span>`);
          }
          for (const m of ui.dtReplyMentions) {
            chips.push(`<span class="dt-mention-chip">@${esc(m.name || m.openDingTalkId)}<button type="button" data-rm-dt-mention="${esc(m.openDingTalkId)}" title="移除">×</button></span>`);
          }
          chipsEl.innerHTML = chips.join('');
        }
      }
    }
  }

  function formatDingTalkPlainDraft(raw) {
    let text = String(raw || '').replace(/\r\n/g, '\n').trim();
    if (!text) return '';
    // If agent summary includes a dedicated ready-to-send DingTalk notice section, extract its clean body directly!
    const noticeMatch = text.match(/(?:^|\n)#{1,6}\s*[^\n]*(?:可直接发(?:群|钉钉)|钉钉回复|群内回复|复测通知|群通知)[^\n]*\n+([\s\S]+)$/);
    if (noticeMatch && noticeMatch[1].trim().length >= 12) {
      text = noticeMatch[1].trim();
    }
    const lines = text.split('\n');
    const out = [];
    for (let rawLn of lines) {
      let ln = rawLn.trimEnd();
      const tr = ln.trim();
      // Drop horizontal rules & code fence delimiters
      if (/^[-*_─━═]{3,}$/.test(tr) || /^```[A-Za-z0-9_+-]*$/.test(tr)) continue;
      // Strip markdown heading prefixes; drop pure meta-label headings like "可直接发群里的复测通知（纯文本）"
      const mHead = tr.match(/^#{1,6}\s+(.+)$/);
      if (mHead) {
        const hTxt = mHead[1].replace(/\*\*|__|`/g, '').trim();
        if (/^(?:可直接发|钉钉回复|回复正文|复测通知|群内通知|纯文本)/.test(hTxt)) continue;
        ln = hTxt;
      }
      // Strip blockquote prefix
      ln = ln.replace(/^\s*>\s?/, '');
      // Convert markdown links: keep readable URL for http(s), drop local file:/// URIs
      ln = ln.replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_, lbl, href) => {
        if (/^file:\/\/\//i.test(href) || lbl.trim() === href.trim()) return lbl;
        if (/^https?:\/\//i.test(href)) return `${lbl} (${href})`;
        return lbl;
      });
      // Strip inline markdown styling (**bold**, __bold__, ~~strike~~, `code`, *italic*)
      ln = ln.replace(/\*\*([^*\n]+)\*\*/g, '$1')
        .replace(/__([^_\n]+)__/g, '$1')
        .replace(/~~([^~\n]+)~~/g, '$1')
        .replace(/`([^`\n]+)`/g, '$1')
        .replace(/(^|[\s(（\[「『:：,，])\*([^\s*\n](?:[^*\n]*?[^\s*\n])?)\*(?=[\s)）\]」』.,;:!?。，；：！？]|$)/g, '$1$2');
      // Convert markdown bullet markers (- / *) into clean plain bullet
      ln = ln.replace(/^(\s*)[-*]\s+(\S.*)$/, '$1• $2');
      // Expand terminal tail pipe-separated milestone snapshots into clean lines
      if (/[●○✓]\s+/.test(ln) && ln.includes(' | ')) {
        const segs = ln.split(/\s+\|\s+/).map(s => s.replace(/^[●○✓]\s*/, '• ').trim()).filter(Boolean);
        out.push(...segs);
        continue;
      }
      out.push(ln);
    }
    return out.join('\n').replace(/\n{3,}/g, '\n\n').trim();
  }

  function renderDtTargetPicker(openForce) {
    const box = $('#dtGroupResults');
    if (!box) return;
    if (!openForce && box.style.display === 'none') return;
    box.style.display = 'block';
    const q = ui.dtTargetFiltering ? ($('#dtTargetInput')?.value || '').trim().toLowerCase() : '';
    const isDm = ui.dtReplyMode === 'dm';
    if (ui.dtDirLoading && !ui.dtDir) {
      box.innerHTML = `<div class="dt-picker-empty">正在加载钉钉${isDm ? '人员' : '群聊'}列表...</div>`;
      return;
    }
    if (isDm) {
      const allPeople = ui.dtDir?.people || [];
      const filtered = q
        ? allPeople.filter(p => [p.name, p.nick, p.displayName, p.groupName].some(v => String(v || '').toLowerCase().includes(q)))
        : allPeople;
      const shown = filtered.slice(0, 60);
      box.innerHTML = `<div class="dt-picker-hd"><span>可选人员（${filtered.length} 人${q ? ' · 已筛选' : ' · 可在上方输入筛选'}）</span><button type="button" class="sb-mini-act" id="btnDtRefreshDir">刷新</button></div>` +
        (shown.length
          ? `<div class="dt-picker-list">${shown.map(p => {
              const act = ui.dtReplyTargetId && ui.dtReplyTargetId === p.openDingTalkId;
              return `<button type="button" class="dt-picker-item${act ? ' is-active' : ''}" data-pick-dt-person="${esc(p.openDingTalkId)}" data-pick-dt-pname="${esc(p.displayName || p.name)}"><span class="dt-picker-name">${esc(p.displayName || p.name)}</span>${p.groupName ? `<span class="dt-picker-meta">${esc(p.groupName)}</span>` : ''}</button>`;
            }).join('')}</div>`
          : `<div class="dt-picker-empty">${q ? '未找到匹配人员，可直接输入姓名或点右上角「刷新」' : '暂无缓存人员，请点右上角「刷新」或先确认 dws 已登录'}</div>`);
      return;
    }
    const allGroups = ui.dtDir?.groups || [];
    const filtered = q
      ? allGroups.filter(g => String(g.name || '').toLowerCase().includes(q) || String(g.id || '').toLowerCase().includes(q))
      : allGroups;
    const shown = filtered.slice(0, 60);
    box.innerHTML = `<div class="dt-picker-hd"><span>我的群聊（${filtered.length} 个${q ? ' · 已筛选' : ' · 可在上方输入筛选'}）</span><button type="button" class="sb-mini-act" id="btnDtRefreshDir">刷新</button></div>` +
      (shown.length
        ? `<div class="dt-picker-list">${shown.map(g => {
            const act = ui.dtReplyTargetId && ui.dtReplyTargetId === g.id;
            return `<button type="button" class="dt-picker-item${act ? ' is-active' : ''}" data-pick-dt-group="${esc(g.id)}" data-pick-dt-name="${esc(g.name)}"><span class="dt-picker-name">${esc(g.name)}</span>${g.memberCount ? `<span class="dt-picker-meta">${g.memberCount}人</span>` : ''}</button>`;
          }).join('')}</div>`
        : `<div class="dt-picker-empty">${q ? '本地列表未匹配，可点击上方「搜索群」远程搜索' : '暂无群聊列表，请点右上角「刷新」'}</div>`);
  }

  function renderDtMentionPicker(openForce) {
    const box = $('#dtMentionPicker');
    if (!box) return;
    if (!openForce && box.style.display === 'none') return;
    box.style.display = 'block';
    const q = ($('#dtMentionSearch')?.value || '').trim().toLowerCase();
    const pool = (ui.dtReplyGroupMembers && ui.dtReplyGroupMembers.length) ? ui.dtReplyGroupMembers : (ui.dtDir?.people || []);
    const srcLabel = (ui.dtReplyGroupMembers && ui.dtReplyGroupMembers.length) ? '当前群成员' : '通讯录人员';
    const filtered = q
      ? pool.filter(p => [p.name, p.nick, p.displayName].some(v => String(v || '').toLowerCase().includes(q)))
      : pool;
    const shown = filtered.slice(0, 40);
    const picked = new Set(ui.dtReplyMentions.map(m => m.openDingTalkId));
    box.innerHTML = `<div class="dt-picker-hd"><span>${srcLabel}（${filtered.length} 人，点击可多选 @）</span></div>` +
      (shown.length
        ? `<div class="dt-picker-list is-chips">${shown.map(p => {
            const on = picked.has(p.openDingTalkId);
            return `<button type="button" class="dt-member-pill${on ? ' is-on' : ''}" data-toggle-dt-mention="${esc(p.openDingTalkId)}" data-mention-name="${esc(p.displayName || p.name)}">${on ? '✓ ' : '@'}${esc(p.displayName || p.name)}</button>`;
          }).join('')}</div>`
        : `<div class="dt-picker-empty">${ui.dtDirLoading ? '正在加载成员列表...' : '暂无可选成员（请先选择目标群聊）'}</div>`);
  }

  async function ensureDtDirectory(force) {
    if (ui.dtDirLoading) return;
    if (!force && ui.dtDir && (ui.dtDir.groups?.length || ui.dtDir.people?.length)) return;
    ui.dtDirLoading = true;
    if ($('#dtGroupResults')?.style.display !== 'none') renderDtTargetPicker(true);
    try {
      const dir = await callBackend('listDingTalkDirectory', { refresh: Boolean(force) });
      if (dir) ui.dtDir = dir;
    } catch {}
    ui.dtDirLoading = false;
    if ($('#dingTalkReplyModal')?.classList.contains('open')) {
      if ($('#dtGroupResults')?.style.display !== 'none') renderDtTargetPicker(true);
      if ($('#dtMentionPicker')?.style.display !== 'none') renderDtMentionPicker(true);
    }
  }

  async function loadDtGroupMembers(groupId, groupName) {
    const seq = ++ui.dtMemberSeq;
    if (!groupId && !groupName) {
      ui.dtReplyGroupMembers = [];
      return;
    }
    try {
      const list = await callBackend('listDingTalkGroupMembers', { groupId: groupId || '', groupName: groupName || '' });
      if (seq !== ui.dtMemberSeq) return;
      ui.dtReplyGroupMembers = Array.isArray(list) ? list : [];
      if ($('#dingTalkReplyModal')?.classList.contains('open') && $('#dtMentionPicker')?.style.display !== 'none') {
        renderDtMentionPicker(true);
      }
    } catch {}
  }

  function openDingTalkReplyModal(taskId) {
    loadDtReplyDraftsFromSession();
    const ctxSeq = ++ui.dtCtxSeq;
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    const key = dtDraftKey(taskId || '');
    const saved = ui.dtReplyDrafts[key] || null;
    ui.dtReplyTaskId = taskId || '';
    ui.dtReplyCtx = null;
    ui.dtReplyGroupMembers = [];

    // Fast immediate mode inference before async dws context resolves
    const isDtSource = Boolean(t && (t.source === 'dingtalk_dida' || t.dingTalkAnchor));
    const looksDm = Boolean(t && (
      t.dingTalkConvType === 'dm' ||
      (isDtSource && (!t.sourceChannel || t.sourceChannel === '单聊' || (t.sourceRequester && t.sourceChannel === t.sourceRequester)))
    ));
    const defaultDraft = formatDingTalkPlainDraft(t?.summary || t?.wb || '');

    ui.dtReplyMode = saved?.userTouchedTarget
      ? (saved.targetMode || 'group')
      : (isDtSource ? (looksDm ? 'dm' : 'group') : 'group');
    ui.dtReplyTargetId = saved?.userTouchedTarget ? (saved.targetId || '') : '';
    ui.dtReplyMentions = saved?.userTouchedMentions && Array.isArray(saved.mentions)
      ? saved.mentions.map(m => ({ ...m }))
      : [];
    ui.dtReplyAtAll = Boolean(saved?.userTouchedMentions && saved.atAll);
    ui.dtReplyStyle = saved?.style || 'professional';

    $('#dtStylePills').querySelectorAll('button').forEach(b => {
      const on = b.dataset.dtStyle === ui.dtReplyStyle;
      b.classList.toggle('on', on);
      b.classList.toggle('active', on);
    });
    $('#dtTargetInput').value = saved?.userTouchedTarget
      ? (saved.target || '')
      : (isDtSource
        ? (ui.dtReplyMode === 'dm' ? (t?.sourceRequester || t?.sourceChannel || '') : (t?.sourceChannel || ''))
        : '');
    $('#dtGroupResults').style.display = 'none';
    if ($('#dtMentionPicker')) $('#dtMentionPicker').style.display = 'none';
    if ($('#dtMentionSearch')) $('#dtMentionSearch').value = '';
    if ($('#dtQuoteToggle')) $('#dtQuoteToggle').checked = saved?.userTouchedQuote ? Boolean(saved.quote) : true;
    $('#dtCustomPrompt').value = saved?.customPrompt || '';
    $('#dtAiTag').checked = Boolean(saved?.aiTag);
    const engSel = $('#dtPolishEngineSel');
    if (engSel) {
      const cfgNow = ui.snap?.settings || {};
      const preferredEng = saved?.engine !== undefined ? saved.engine : (cfgNow.polishAgentStation || '');
      const engHtml = buildAIEngineOptionsHtml(cfgNow, ui.snap?.stations || [], preferredEng, '默认 AI 引擎');
      engSel.innerHTML = engHtml;
      engSel.dataset.sig = engHtml;
      engSel.value = [...engSel.options].some(o => o.value === preferredEng) ? preferredEng : '';
    }
    ui.dtTargetFiltering = false;

    const initialText = saved ? (saved.currentText ?? saved.polishedText ?? saved.originalText ?? defaultDraft) : defaultDraft;
    $('#dtReplyText').value = initialText;
    if (!saved) {
      ui.dtReplyDrafts[key] = {
        originalText: defaultDraft,
        polishedText: '',
        polishedEngine: '',
        activeVersion: 'original',
        currentText: defaultDraft,
        style: ui.dtReplyStyle,
        customPrompt: '',
        engine: engSel ? engSel.value : '',
        updatedAt: Date.now(),
      };
      persistDtReplyDraftsToSession();
    }

    const isPolishing = Boolean(ui.dtPolishInFlight[key]);
    const polishBtn = $('#btnDtPolish');
    if (polishBtn) {
      polishBtn.disabled = isPolishing;
      polishBtn.textContent = isPolishing ? '润色中...' : 'AI 一键润色';
    }
    const engEl = $('#dtPolishEngine');
    if (engEl) {
      engEl.textContent = isPolishing ? 'AI 正在润色...' : (saved?.polishedEngine || '');
    }
    $('#dtReplySub').textContent = t ? `针对「${t.title}」起草或润色钉钉回复，确认后再发送` : '起草并润色钉钉回复';
    renderDtReplyControls();
    renderDtVersionBar();
    openModalLayer($('#dingTalkReplyModal'));
    refreshDwsStatus();
    ensureDtDirectory(false);

    // Resolve exact original DingTalk chat type (group vs dm), quote message, sender openDingTalkId & group members
    if (taskId) {
      callBackend('getDingTalkReplyContext', { taskId }).then(ctx => {
        if (ctxSeq !== ui.dtCtxSeq || ui.dtReplyTaskId !== taskId || !$('#dingTalkReplyModal')?.classList.contains('open')) return;
        if (!ctx) return;
        ui.dtReplyCtx = ctx;
        const curSaved = ui.dtReplyDrafts[key];
        if (ctx.sourceMode === 'group' || ctx.sourceMode === 'dm') {
          if (!curSaved?.userTouchedTarget) {
            ui.dtReplyMode = ctx.targetMode || ctx.sourceMode;
            ui.dtReplyTargetId = ctx.targetId || '';
            if (ctx.targetName) $('#dtTargetInput').value = ctx.targetName;
          }
          if (!curSaved?.userTouchedQuote && $('#dtQuoteToggle')) {
            $('#dtQuoteToggle').checked = Boolean(ctx.canQuote);
          }
          if (Array.isArray(ctx.groupMembers) && ctx.groupMembers.length) {
            ui.dtReplyGroupMembers = ctx.groupMembers;
          }
          if (!curSaved?.userTouchedMentions && ctx.sourceMode === 'group' && ctx.defaultMention?.openDingTalkId) {
            ui.dtReplyMentions = [{ ...ctx.defaultMention }];
          }
        }
        renderDtReplyControls();
      }).catch(() => {});
    }
    setTimeout(() => $('#dtReplyText').focus(), 40);
  }

  async function runDingTalkPolish() {
    loadDtReplyDraftsFromSession();
    const reqTaskId = ui.dtReplyTaskId;
    const key = dtDraftKey(reqTaskId);
    const seq = ++ui.polishSeq;
    ui.dtPolishInFlight[key] = seq;

    saveDtReplyDraftState();
    const curDraftObj = ui.dtReplyDrafts[key] || {};
    const curBoxVal = ($('#dtReplyText')?.value || '').trim();
    // Preserve original draft before AI polish; if user switched style and re-polishes unchanged AI output, polish from originalText to avoid degradation.
    const sourceDraft = (curDraftObj.polishedText && curBoxVal === curDraftObj.polishedText.trim() && curDraftObj.originalText)
      ? curDraftObj.originalText
      : curBoxVal;
    if (!curDraftObj.originalText && curBoxVal) {
      curDraftObj.originalText = curBoxVal;
      ui.dtReplyDrafts[key] = curDraftObj;
      persistDtReplyDraftsToSession();
    }

    const reqStyle = ui.dtReplyStyle;
    const reqCustom = $('#dtCustomPrompt')?.value || '';
    const reqTarget = $('#dtTargetInput')?.value || '';
    const reqEngine = $('#dtPolishEngineSel')?.value || '';

    const btn = $('#btnDtPolish');
    const engEl = $('#dtPolishEngine');
    if (btn) { btn.disabled = true; btn.textContent = '润色中...'; }
    if (engEl) engEl.textContent = 'AI 正在润色...';

    try {
      const res = await callBackend('polishDingTalkReply', {
        taskId: reqTaskId,
        draft: sourceDraft,
        style: reqStyle,
        customPrompt: reqCustom,
        target: reqTarget,
        engine: reqEngine,
      });
      if (ui.dtPolishInFlight[key] !== seq) return;
      delete ui.dtPolishInFlight[key];

      const isSameModalOpen = ui.dtReplyTaskId === reqTaskId && $('#dingTalkReplyModal')?.classList.contains('open');
      if (res?.fallback) {
        const detail = res.errorDetail ? `（${res.errorDetail}）` : '';
        if (!curBoxVal && res.reply) {
          const d = ui.dtReplyDrafts[key] || {};
          d.currentText = res.reply;
          d.updatedAt = Date.now();
          ui.dtReplyDrafts[key] = d;
          persistDtReplyDraftsToSession();
          if (isSameModalOpen && $('#dtReplyText')) $('#dtReplyText').value = res.reply;
        }
        if (isSameModalOpen && engEl) {
          engEl.textContent = `AI 润色暂不可用${detail}，已保留当前正文`;
        }
        toast(`AI 润色失败或超时${detail}，已保留原文，可重试`, 'warn');
        return;
      }

      if (res?.reply) {
        const badge = res?.engine ? `已润色 · ${res.engine}（${res.styleLabel || ''}）` : '润色完成';
        const d = ui.dtReplyDrafts[key] || {};
        if (d.originalText === undefined) d.originalText = sourceDraft;
        d.polishedText = res.reply;
        d.polishedEngine = badge;
        d.activeVersion = 'polished';
        d.currentText = res.reply;
        d.style = reqStyle;
        d.updatedAt = Date.now();
        ui.dtReplyDrafts[key] = d;
        persistDtReplyDraftsToSession();

        if (isSameModalOpen) {
          if ($('#dtReplyText')) $('#dtReplyText').value = res.reply;
          if (engEl) engEl.textContent = badge;
          renderDtVersionBar();
        } else {
          toast('钉钉回复 AI 润色已完成，重新打开即可查看');
        }
      }
    } catch (err) {
      if (ui.dtPolishInFlight[key] !== seq) return;
      delete ui.dtPolishInFlight[key];
      const isSameModalOpen = ui.dtReplyTaskId === reqTaskId && $('#dingTalkReplyModal')?.classList.contains('open');
      if (isSameModalOpen && engEl) engEl.textContent = '';
      toast('润色失败：' + (err?.message || err), 'warn');
    } finally {
      if (!ui.dtPolishInFlight[key] && ui.dtReplyTaskId === reqTaskId && $('#dingTalkReplyModal')?.classList.contains('open') && btn) {
        btn.disabled = false;
        btn.textContent = 'AI 一键润色';
      }
    }
  }

  // Centered Interactive Checkpoint Decision Modal
  function refreshCheckpointSwitcher() {
    const waiting = (ui.snap?.tasks || []).filter(x => (x.st === 'needs_me' || x.st === 'paused') && x.activeCheckpoint);
    const swHost = $('#cpModalSwitcher');
    if (!swHost) return;
    if (waiting.length > 1) {
      swHost.innerHTML = waiting.map((w, i) => `<button class="sb-mini-act ${w.id === ui.cpModalTaskId ? 'active' : ''}" data-cp-switch="${esc(w.id)}" style="${w.id === ui.cpModalTaskId ? 'border-color:var(--warn);color:var(--warn);font-weight:600' : ''}">${i + 1}/${waiting.length}</button>`).join('');
    } else {
      swHost.innerHTML = '';
    }
  }

  function openCheckpointModal(taskId) {
    const waiting = (ui.snap?.tasks || []).filter(x => (x.st === 'needs_me' || x.st === 'paused') && x.activeCheckpoint);
    const t = waiting.find(x => x.id === taskId) || waiting[0];
    if (!t) return;
    // Save current modal draft BEFORE changing ui.cpModalTaskId so Task A's text never leaks into Task B!
    saveDrafts();
    ui.cpModalTaskId = t.id;
    ui.selectedId = t.id;
    ui.cpDismissed.delete(t.id);
    if (!Array.isArray(ui.cpSelectedByTask[t.id])) ui.cpSelectedByTask[t.id] = [];
    if (!Array.isArray(ui.cpStagedByTask[t.id])) ui.cpStagedByTask[t.id] = [];
    ui.cpRiskArmed = false;
    const submitBtn = $('#btnCpSubmit');
    if (submitBtn && !ui.cpSubmitting) submitBtn.textContent = '提交并恢复执行';
    renderAll();
    document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(t.id)}"]`)?.scrollIntoView({ block: 'nearest' });

    refreshCheckpointSwitcher();
    $('#cpModalTitle').textContent = t.activeCheckpoint.title || '智能体需要你拍板';
    $('#cpModalSub').textContent = `当前任务：${t.title} · 工位：${t.bayName || t.bay || '-'}`;
    renderCheckpointModalBody(false);
    openModalLayer($('#checkpointModal'));
    setTimeout(() => ($('#cpModalAnswer') || $('#btnCpSubmit'))?.focus(), 40);
  }

  function renderCheckpointModalBody(preserveCurrentDom) {
    const t = (ui.snap?.tasks || []).find(x => x.id === ui.cpModalTaskId);
    const cp = t?.activeCheckpoint;
    if (!t || !cp) { ui.cpModalTaskId = ''; closeModalLayer($('#checkpointModal')); return; }
    const steps = t.steps || [];
    // Surface the agent's latest OUT analysis/conclusion (rendered as rich Markdown) so the user sees the real context behind the question!
    let latestOut = null;
    for (let i = steps.length - 1; i >= 0; i--) {
      if (steps[i]?.kind === 'OUT' && String(steps[i].title || '').trim()) {
        latestOut = steps[i];
        break;
      }
    }
    const recentWorkSteps = steps.filter(s => s && s.kind !== 'OUT').slice(-4);
    const files = t.files || [];
    // Never invent fake hardcoded options when the agent asked a free-text question!
    const opts = Array.isArray(cp.options) ? cp.options.map(o => String(o || '').trim()).filter(Boolean) : [];
    const curSel = (ui.cpSelectedByTask[t.id] || []).filter(x => opts.includes(x));
    ui.cpSelectedByTask[t.id] = curSel;
    const curStaged = ui.cpStagedByTask[t.id] || [];
    const savedText = preserveCurrentDom && $('#cpModalAnswer') ? $('#cpModalAnswer').value : (ui.drafts['cpmodal:' + t.id] || '');
    $('#cpModalBody').innerHTML = `
      <div class="cp-ctx-box">
        <div class="cp-ctx-hd">
          <span>上下文信息（帮助快速判断）</span>
          <span style="font-weight:400;color:var(--text-3)">${esc([t.srcLbl, t.sourceRequester ? '提出人：' + t.sourceRequester : '', t.sourceChannel ? '来源：' + t.sourceChannel : ''].filter(Boolean).join(' · '))}</span>
        </div>
        ${latestOut ? `
          <div class="cp-ctx-md md-prose">${renderMarkdown(latestOut.title, t.id)}</div>
        ` : ''}
        ${t.description ? `
          <details class="cp-ctx-det"${latestOut ? '' : ' open'}>
            <summary>${latestOut ? '查看原任务需求描述' : '任务需求描述'}</summary>
            <div class="cp-ctx-md md-prose">${renderMarkdown(t.description, t.id)}</div>
          </details>
        ` : ''}
        ${recentWorkSteps.length ? `
          <details class="cp-ctx-det">
            <summary>最近执行轨迹（${recentWorkSteps.length} 条）</summary>
            <div class="cp-ctx-steps">${recentWorkSteps.map(s => `<div><span style="font-family:var(--font-mono);margin-right:6px">[${esc(s.ts)}]</span><strong>${esc(s.kind)}</strong> ${esc(s.title)}</div>`).join('')}</div>
          </details>
        ` : ''}
        ${files.length ? `<div style="display:flex;gap:5px;flex-wrap:wrap">${files.slice(0, 6).map(f => `<span class="att-pill">${esc(f.name)} ${esc(f.add)} ${esc(f.del)}</span>`).join('')}</div>` : ''}
      </div>

      <div class="cp-prompt-box">
        <div class="cp-prompt-md md-prose">${renderMarkdown(cp.prompt || '请补充决定或材料以继续推进当前任务。', t.id)}</div>
        ${cp.command ? `<div class="step-diff" style="border-radius:6px;border:1px solid var(--line)">${esc(cp.command)}</div>` : ''}
      </div>

      ${opts.length ? `
      <div class="s-field">
        <label><span>可选方案（支持勾选一项或多项）</span>${cp.highRisk ? `<span style="color:var(--warn);font-size:11px">含高危操作，勾选放行需二次确认</span>` : ''}</label>
        <div class="cp-opt-list" id="cpOptList">
          ${opts.map((opt, idx) => {
            const checked = curSel.includes(opt);
            const isRisk = cp.highRisk && opt.includes('放行');
            return `<label class="cp-opt-item ${checked ? 'checked' : ''} ${isRisk ? 'risk' : ''}">
              <input type="checkbox" data-cp-chk="${idx}" value="${esc(opt)}" ${checked ? 'checked' : ''} />
              <span>${esc(opt)}</span>
            </label>`;
          }).join('')}
        </div>
      </div>` : ''}

      <div class="s-field">
        <label><span>${opts.length ? '补充文字说明（可选）' : '回复内容'}</span></label>
        <textarea id="cpModalAnswer" class="native-ta" style="min-height:66px" placeholder="${opts.length ? '输入额外说明、约束、或者直接 Ctrl+V 粘贴截图...' : '输入你的回复决定，或者直接 Ctrl+V 粘贴截图...'}">${esc(savedText)}</textarea>
      </div>

      <div class="cp-drop-zone" id="cpDropZone" data-drop-scope="cp">
        <div class="cp-drop-hint">
          <span>支持拖拽本地文件到此处，或按 <strong>Ctrl+V</strong> 直接粘贴剪贴板截图（只读隔离交付）</span>
          <button class="btn" type="button" data-cp-pick-file="1" style="height:24px;font-size:11.5px">${ICONS.clip}选择文件</button>
          <input type="file" id="cpFilePicker" multiple style="display:none" />
        </div>
        ${renderStagedChips(curStaged, 'cp')}
      </div>`;

    hydrateInlineImages($('#cpModalBody'));

    $('#cpOptList')?.querySelectorAll('input[type="checkbox"]').forEach(chk => {
      chk.onchange = () => {
        const val = chk.value;
        const list = ui.cpSelectedByTask[t.id] || [];
        if (chk.checked) { if (!list.includes(val)) list.push(val); }
        else ui.cpSelectedByTask[t.id] = list.filter(x => x !== val);
        if (chk.checked) ui.cpSelectedByTask[t.id] = list;
        chk.closest('.cp-opt-item')?.classList.toggle('checked', chk.checked);
        ui.cpRiskArmed = false;
        const sb = $('#btnCpSubmit');
        if (sb && !ui.cpSubmitting) sb.textContent = '提交并恢复执行';
      };
    });
    $('#cpFilePicker')?.addEventListener('change', async e => {
      const files = [...(e.target.files || [])];
      if (files.length) await addFilesToStaged(files, 'cp');
      e.target.value = '';
    });
  }

  async function submitCheckpointModal() {
    const t = (ui.snap?.tasks || []).find(x => x.id === ui.cpModalTaskId);
    const cp = t?.activeCheckpoint;
    if (!t || !cp) { ui.cpModalTaskId = ''; closeModalLayer($('#checkpointModal')); return; }
    const cpKey = 'cpReply:' + t.id;
    if (ui.cpSubmitting || ui.inFlightActions.has(cpKey)) return;
    const selOpts = [...(ui.cpSelectedByTask[t.id] || [])];
    const staged = [...(ui.cpStagedByTask[t.id] || [])];
    const answerEl = $('#cpModalAnswer');
    const answer = (answerEl?.value || '').trim();
    const hasRisk = cp.highRisk && selOpts.some(o => o.includes('放行'));
    if (hasRisk && !ui.cpRiskArmed) {
      ui.cpRiskArmed = true;
      $('#btnCpSubmit').textContent = '再次点击确认放行并恢复';
      toast('高危操作二次确认：请再次点击提交以放行');
      return;
    }
    if (!selOpts.length && !answer && !staged.length) {
      toast('请至少勾选一项方案、输入文字或附加文件');
      return;
    }
    const btn = $('#btnCpSubmit');
    ui.cpSubmitting = true;
    ui.inFlightActions.add(cpKey);
    btn.disabled = true; btn.textContent = '提交中...';
    try {
      const snap = await callBackend('replyCheckpoint', {
        taskId: t.id,
        options: selOpts,
        answer,
        attachments: staged.map(s => ({ name: s.name, mimeType: s.mimeType, dataBase64: s.dataBase64 })),
      });
      if (answerEl) answerEl.value = '';
      delete ui.drafts['cpmodal:' + t.id];
      delete ui.cpStagedByTask[t.id];
      delete ui.cpSelectedByTask[t.id];
      ui.cpRiskArmed = false;
      ui.pushArmedId = '';
      ui.cpModalTaskId = '';
      closeModalLayer($('#checkpointModal'));
      setSnapshot(snap);
      toast('已提交决定与补充材料，任务恢复执行');
    } catch (err) {
      toast('提交失败：' + (err?.message || err));
    } finally {
      ui.cpSubmitting = false;
      ui.inFlightActions.delete(cpKey);
      btn.disabled = false;
      btn.textContent = '提交并恢复执行';
    }
  }

  // Read File / Clipboard Image into staged base64 payload (up to 50MB)
  function readFileAsStaged(file, fallbackName) {
    return new Promise((resolve, reject) => {
      if (file.size > 50 * 1024 * 1024) { reject(new Error(`${file.name || '文件'} 超过 50MB 上限`)); return; }
      const reader = new FileReader();
      reader.onload = () => {
        const dataUrl = String(reader.result || '');
        const mime = file.type || (dataUrl.match(/^data:([^;]+);/)?.[1] || 'application/octet-stream');
        const safePreview = safeImgSrc(dataUrl);
        const name = file.name && file.name !== 'image.png' ? file.name : (fallbackName || `screenshot-${new Date().toTimeString().slice(0,8).replace(/:/g,'')}.png`);
        resolve({ name, mimeType: mime, dataBase64: dataUrl, previewUrl: safePreview });
      };
      reader.onerror = () => reject(new Error('读取文件失败'));
      reader.readAsDataURL(file);
    });
  }

  function insertPathsIntoTermInput(inp, paths) {
    if (!inp || !paths || !paths.length) return;
    const formatted = paths.map(p => /\s/.test(p) ? `"${p}"` : p).join(' ');
    const cur = inp.value || '';
    const sep = cur && !/\s$/.test(cur) ? ' ' : '';
    inp.value = cur + sep + formatted + ' ';
    autoGrowTextarea(inp);
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    inp.focus();
  }

  async function attachFilesToTerminalPrompt(fileList, taskId, termInp) {
    if (!taskId || !fileList?.length) return;
    toast(`正在保存 ${fileList.length} 个文件/图片到隔离目录...`);
    const savedPaths = [];
    for (const f of fileList) {
      try {
        const staged = await readFileAsStaged(f);
        const res = await callBackend('attachBytes', {
          taskId,
          name: staged.name,
          mimeType: staged.mimeType,
          dataBase64: staged.dataBase64,
          deliverNow: false,
        });
        if (res?.attachment?.storedPath) savedPaths.push(res.attachment.storedPath);
      } catch (err) {
        toast('附加失败：' + (err?.message || err));
      }
    }
    if (savedPaths.length) {
      const targetInp = (termInp && termInp.isConnected)
        ? termInp
        : (document.querySelector(`.m-pane[data-zoom="${CSS.escape(taskId)}"] .term-cmd-input`)
          || ($('#termShell')?.dataset?.termTask === taskId ? $('#termCmdInput') : null));
      if (targetInp && targetInp.isConnected) {
        if (targetInp.id === 'termCmdInput' && $('#termPromptBox')?.classList.contains('is-collapsed')) {
          ui.ptyQuickBarByTask[taskId] = true;
          $('#termPromptBox')?.classList.remove('is-collapsed');
          $('#btnTogglePtyQuickBar')?.classList.add('is-active');
        }
        insertPathsIntoTermInput(targetInp, savedPaths);
        toast(`已插入 ${savedPaths.length} 个文件/图片路径到终端输入框（Enter 发送）`);
      } else {
        toast(`已附加 ${savedPaths.length} 个文件/图片到只读隔离目录`);
      }
    }
  }

  async function attachFilesToDispatchModal(fileList) {
    const targetIds = (ui.pfStrategy === 'split' && ui.pfOrder?.length > 1)
      ? [...ui.pfOrder]
      : (ui.pfOrder?.[0] ? [ui.pfOrder[0]] : []);
    if (!targetIds.length) return;
    let added = 0;
    for (const f of fileList) {
      try {
        const st = await readFileAsStaged(f);
        let latestSnap = null;
        for (const tid of targetIds) {
          const r = await callBackend('attachBytes', {
            taskId: tid,
            name: st.name,
            mimeType: st.mimeType,
            dataBase64: st.dataBase64,
            deliverNow: false,
          });
          if (r?.snapshot) latestSnap = r.snapshot;
        }
        if (latestSnap) setSnapshot(latestSnap);
        added++;
      } catch (err) {
        toast('附加失败：' + (err?.message || err));
      }
    }
    if (added > 0) {
      if ($('#dispatchModal')?.classList.contains('open')) renderDispatchModal();
      toast(`已附加 ${added} 个只读附件到派发任务`);
    }
  }

  function updateCpStagedStripInPlace(taskId) {
    if (ui.cpModalTaskId !== taskId) return;
    const dz = $('#cpDropZone');
    if (!dz) { renderCheckpointModalBody(true); return; }
    const list = ui.cpStagedByTask[taskId] || [];
    const old = dz.querySelector('.staged-strip');
    if (old) old.remove();
    const html = renderStagedChips(list, 'cp');
    if (html) dz.insertAdjacentHTML('beforeend', html);
  }

  async function addFilesToStaged(fileList, scope, targetEl) {
    const sc = String(scope || 'composer');
    if (sc === 'dispatch') {
      await attachFilesToDispatchModal(fileList);
      return;
    }
    if (sc.startsWith('term:')) {
      const tid = sc.slice(5) || ui.selectedId;
      const inp = targetEl?.querySelector?.('.term-cmd-input') || $('#termCmdInput');
      await attachFilesToTerminalPrompt(fileList, tid, inp);
      return;
    }
    const targetTid = sc === 'cp'
      ? ui.cpModalTaskId
      : sc.startsWith('mchat:')
        ? (sc.slice(6) || ui.selectedId)
        : ui.selectedId;
    if (!targetTid) return;
    const items = [];
    for (const f of fileList) {
      try { items.push(await readFileAsStaged(f)); }
      catch (err) { toast(err?.message || String(err)); }
    }
    if (!items.length) return;
    if (sc === 'cp') {
      ui.cpStagedByTask[targetTid] = [...(ui.cpStagedByTask[targetTid] || []), ...items];
      updateCpStagedStripInPlace(targetTid);
      toast(`已添加 ${items.length} 个决策附件`);
    } else {
      ui.composerStaged[targetTid] = [...(ui.composerStaged[targetTid] || []), ...items];
      updateStagedStripInPlace(targetTid, sc.startsWith('mchat:') ? sc : 'composer');
      toast(`已暂存 ${items.length} 个文件/图片（Enter 发送一并交付）`);
    }
  }

  function updateStagedStripInPlace(taskId, scope) {
    const list = ui.composerStaged[taskId] || [];
    const html = renderStagedChips(list, scope);
    if (scope.startsWith('mchat:')) {
      const dock = document.querySelector(`.m-pane[data-zoom="${CSS.escape(taskId)}"] .m-chat-dock`);
      if (!dock) return;
      const oldStrip = dock.querySelector('.staged-strip');
      if (oldStrip) oldStrip.remove();
      const box = dock.querySelector('.m-chat-box');
      if (html && box) box.insertAdjacentHTML('beforebegin', html);
      const btn = dock.querySelector(`[data-m-chat-send="${CSS.escape(taskId)}"]`);
      if (btn) btn.textContent = `发送${list.length ? `(${list.length})` : ''}`;
    } else {
      if (ui.selectedId !== taskId) return;
      const bar = $('#liveComposerBar');
      if (!bar) return;
      const oldStrip = bar.querySelector('.staged-strip');
      if (oldStrip) oldStrip.remove();
      const box = bar.querySelector('.composer-box');
      if (html && box) box.insertAdjacentHTML('beforebegin', html);
      const btn = $('#btnSteer');
      if (btn) btn.textContent = `发送${list.length ? `（含 ${list.length} 附件）` : ''}`;
    }
  }

  // Global Paste Listener (capture phase so file/screenshot pastes into xterm.js are caught before xterm stops propagation!)
  document.addEventListener('paste', async e => {
    const topModal = getTopOpenModal();
    const inWysiwyg = e.target?.closest?.('.md-wysiwyg');
    if (inWysiwyg && (!topModal || topModal.contains(inWysiwyg))) {
      // ALWAYS prevent raw text/html paste injection in contenteditable WYSIWYG editors
      e.preventDefault();
      const imgItems = [...(e.clipboardData?.items || [])].filter(it => it.kind === 'file');
      const plain = e.clipboardData?.getData('text/plain');
      if (imgItems.length && !plain) {
        toast('评论框请使用任务附件区添加图片或文件');
        return;
      }
      if (typeof plain === 'string' && plain.length) {
        document.execCommand('insertText', false, plain);
        syncWysiwygEmptyClass(inWysiwyg);
        if (inWysiwyg.id === 'taskCommentWysiwyg' && ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = htmlToMarkdown(inWysiwyg);
        if (inWysiwyg.id === 'cmtEditWysiwyg' && ui.editingComment) ui.editingComment.content = htmlToMarkdown(inWysiwyg);
      }
      return;
    }
    const items = [...(e.clipboardData?.items || [])];
    const files = items.filter(it => it.kind === 'file').map(it => it.getAsFile()).filter(Boolean);
    if (!files.length) return;
    if (topModal?.id === 'checkpointModal') {
      e.preventDefault();
      await addFilesToStaged(files, 'cp');
      return;
    }
    if (topModal?.id === 'dispatchModal') {
      e.preventDefault();
      await attachFilesToDispatchModal(files);
      return;
    }
    if (topModal) return;
    const activeEl = document.activeElement;
    const termShellEl = e.target?.closest?.('#termShell') || activeEl?.closest?.('#termShell');
    const focusTermInp = $('#termCmdInput');
    if (termShellEl && termShellEl.dataset.termTask && focusTermInp) {
      e.preventDefault();
      await attachFilesToTerminalPrompt(files, termShellEl.dataset.termTask, focusTermInp);
      return;
    }
    const mPane = e.target?.closest?.('.m-pane') || activeEl?.closest?.('.m-pane');
    if (mPane && mPane.dataset.zoom) {
      if (mPane.dataset.mCurView === 'term') {
        const mTermInp = mPane.querySelector('.term-cmd-input');
        if (!mTermInp) return;
        e.preventDefault();
        await attachFilesToTerminalPrompt(files, mPane.dataset.zoom, mTermInp);
      } else if (mPane.querySelector('[data-m-chat-input]')) {
        e.preventDefault();
        await addFilesToStaged(files, 'mchat:' + mPane.dataset.zoom, mPane);
      }
      return;
    }
    const inOtherField = activeEl && !activeEl.closest?.('#liveComposerBar') && (activeEl.tagName === 'INPUT' || activeEl.tagName === 'TEXTAREA' || activeEl.isContentEditable);
    if (!inOtherField && ui.selectedId && $('#steerInput')) {
      e.preventDefault();
      await addFilesToStaged(files, 'composer');
    } else if (!inOtherField && ui.selectedId && $('#termShell')?.dataset?.termTask && focusTermInp) {
      e.preventDefault();
      await attachFilesToTerminalPrompt(files, $('#termShell').dataset.termTask, focusTermInp);
    }
  }, true);

  // HTML5 Drag & Drop onto Terminal, Live Composer Bar, Matrix Panes, or Checkpoint Drop Zone (files only — never hijack text drags!)
  document.addEventListener('dragover', e => {
    const types = Array.from(e.dataTransfer?.types || []);
    if (!types.includes('Files')) return;
    const dz = e.target.closest?.('[data-drop-scope]');
    if (!dz) return;
    e.preventDefault();
    dz.classList.add('is-drop-over');
  });
  document.addEventListener('dragleave', e => {
    const dz = e.target.closest?.('[data-drop-scope]');
    if (dz && !dz.contains(e.relatedTarget)) dz.classList.remove('is-drop-over');
  });
  document.addEventListener('dragend', () => {
    document.querySelectorAll('.is-drop-over').forEach(el => el.classList.remove('is-drop-over'));
  });
  // Deduplicate simultaneous native `window:filedrop` + WebView2 DOM `drop` events for the same file drop
  let recentFileDropSig = '';
  let recentFileDropAt = 0;
  function claimFileDropOnce(fileNames) {
    const sig = (fileNames || [])
      .map(n => String(n || '').split(/[\\/]/).pop().trim().toLowerCase())
      .filter(Boolean)
      .sort()
      .join('|');
    if (!sig) return true;
    const now = performance.now();
    if (sig === recentFileDropSig && now - recentFileDropAt < 1500) {
      return false;
    }
    recentFileDropSig = sig;
    recentFileDropAt = now;
    return true;
  }

  document.addEventListener('drop', async e => {
    document.querySelectorAll('.is-drop-over').forEach(el => el.classList.remove('is-drop-over'));
    const types = Array.from(e.dataTransfer?.types || []);
    const dropWysiwyg = e.target?.closest?.('.md-wysiwyg');
    if (dropWysiwyg && !types.includes('Files')) {
      e.preventDefault();
      const plain = e.dataTransfer?.getData('text/plain') || '';
      if (plain) {
        dropWysiwyg.focus();
        document.execCommand('insertText', false, plain);
        syncWysiwygEmptyClass(dropWysiwyg);
        if (dropWysiwyg.id === 'taskCommentWysiwyg' && ui.selectedId) ui.drafts['cmt:' + ui.selectedId] = htmlToMarkdown(dropWysiwyg);
        if (dropWysiwyg.id === 'cmtEditWysiwyg' && ui.editingComment) ui.editingComment.content = htmlToMarkdown(dropWysiwyg);
      }
      return;
    }
    if (!types.includes('Files')) return;
    const dz = e.target.closest?.('[data-drop-scope]');
    if (!dz) return;
    e.preventDefault();
    const files = [...(e.dataTransfer?.files || [])];
    if (files.length && claimFileDropOnce(files.map(f => f.name))) {
      await addFilesToStaged(files, dz.dataset.dropScope, dz);
    }
  });

  // Bottom-Right Incoming Task Notification Toast + Full Parabolic Fly-In, Neighbor Wobble, Duang Sound & Full-Screen Ripple
  let sharedAudioCtx = null;
  function playDuangWebAudio(volumePct) {
    try {
      const rawVol = Number(volumePct ?? 80);
      if (rawVol <= 0) return;
      const AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) return;
      if (!sharedAudioCtx) sharedAudioCtx = new AC();
      const requestedAt = Date.now();
      const scheduleNotes = () => {
        if (Date.now() - requestedAt > 500) return;
        const ctx = sharedAudioCtx;
        if (!ctx || ctx.state !== 'running') return;
        const now = ctx.currentTime;
        const vol = Math.max(0.01, Math.min(1, rawVol / 100)) * 0.28;

        // 1) Warm tactile marimba scoop (G3 -> C4) for soft landing thump
        const body = ctx.createOscillator();
        const bg = ctx.createGain();
        body.type = 'sine';
        body.frequency.setValueAtTime(196.0, now);
        body.frequency.exponentialRampToValueAtTime(261.63, now + 0.075);
        bg.gain.setValueAtTime(0.001, now);
        bg.gain.linearRampToValueAtTime(vol * 0.85, now + 0.006);
        bg.gain.exponentialRampToValueAtTime(0.0008, now + 0.12);
        body.connect(bg);
        bg.connect(ctx.destination);
        body.start(now);
        body.stop(now + 0.13);

        // 2) Crystal C5 elastic bloom + airy G5 harmonic fifth (clean, musical, non-fatiguing)
        const bell = ctx.createOscillator();
        const bellG = ctx.createGain();
        bell.type = 'sine';
        bell.frequency.setValueAtTime(523.25, now + 0.025);
        bell.frequency.exponentialRampToValueAtTime(518.0, now + 0.42);
        bellG.gain.setValueAtTime(0.001, now + 0.025);
        bellG.gain.linearRampToValueAtTime(vol * 0.72, now + 0.035);
        bellG.gain.exponentialRampToValueAtTime(0.0008, now + 0.44);
        bell.connect(bellG);
        bellG.connect(ctx.destination);
        bell.start(now + 0.025);
        bell.stop(now + 0.45);

        const fifth = ctx.createOscillator();
        const fifthG = ctx.createGain();
        fifth.type = 'sine';
        fifth.frequency.setValueAtTime(783.99, now + 0.055);
        fifthG.gain.setValueAtTime(0.001, now + 0.055);
        fifthG.gain.linearRampToValueAtTime(vol * 0.40, now + 0.068);
        fifthG.gain.exponentialRampToValueAtTime(0.0008, now + 0.38);
        fifth.connect(fifthG);
        fifthG.connect(ctx.destination);
        fifth.start(now + 0.055);
        fifth.stop(now + 0.39);
      };
      if (sharedAudioCtx.state === 'suspended') {
        sharedAudioCtx.resume().then(scheduleNotes).catch(() => {});
      } else {
        scheduleNotes();
      }
    } catch {}
  }

  function isClientInDND(cfg) {
    if (!cfg?.dndEnabled) return false;
    const parseMin = s => {
      const m = String(s || '').trim().match(/^(\d{1,2}):(\d{2})$/);
      if (!m) return -1;
      const h = Number(m[1]), mn = Number(m[2]);
      if (h < 0 || h > 23 || mn < 0 || mn > 59) return -1;
      return h * 60 + mn;
    };
    const st = parseMin(cfg.dndStart);
    const en = parseMin(cfg.dndEnd);
    if (st < 0 || en < 0 || st === en) return false;
    const d = new Date();
    const cur = d.getHours() * 60 + d.getMinutes();
    return st < en ? (cur >= st && cur < en) : (cur >= st || cur < en);
  }

  function playImpactDuangSound(forceSound) {
    const nowTs = Date.now();
    // Short 320ms cooldown prevents duplicate overlapping duang bursts
    if (!forceSound && ui.lastDuangAt && nowTs - ui.lastDuangAt < 320) return;
    const cfg = ui.snap?.settings || {};
    const rawVol = Number(cfg.soundVolume ?? 80);
    const preset = forceSound ? 'duang' : String(cfg.soundIncoming || 'duang').trim().toLowerCase();
    if (!forceSound) {
      if (cfg.soundEnabled === false || rawVol <= 0 || !preset || preset === 'none') return;
      if (isClientInDND(cfg)) return;
    }
    ui.lastDuangAt = nowTs;
    const vol = Math.max(1, Math.min(100, rawVol > 0 ? rawVol : 80));
    callBackend('previewSound', { preset, volume: vol }).catch(() => {
      playDuangWebAudio(vol);
    });
  }

  function triggerFullScreenRipple(cx, cy, isReduced) {
    const vw = window.innerWidth || 1280;
    const vh = window.innerHeight || 800;
    const x = Number.isFinite(cx) ? cx : vw * 0.16;
    const y = Number.isFinite(cy) ? cy : vh * 0.32;
    const maxR = Math.hypot(Math.max(x, vw - x), Math.max(y, vh - y));
    // Compact 280px GPU texture scaled smoothly via --ripple-scale (90x less GPU memory than 3000px layers!)
    const endScale = Math.max(3, Math.min(14, (maxR * 2.1) / 280)).toFixed(2);

    const layer = document.createElement('div');
    layer.className = 'impact-ripple-layer';
    layer.setAttribute('aria-hidden', 'true');
    layer.innerHTML = isReduced
      ? `<span class="impact-ripple-ring r1" style="left:${x}px;top:${y}px;--ripple-scale:${endScale}"></span>`
      : `<span class="impact-ripple-flash" style="left:${x}px;top:${y}px"></span>
         <span class="impact-ripple-ring r1" style="left:${x}px;top:${y}px;--ripple-scale:${endScale}"></span>
         <span class="impact-ripple-ring r2" style="left:${x}px;top:${y}px;--ripple-scale:${endScale}"></span>`;
    document.body.appendChild(layer);
    setTimeout(() => layer.remove(), isReduced ? 860 : 1040);
  }

  function jostleNeighborRows(rowEl) {
    if (!rowEl || !rowEl.isConnected) return { prev: null, next: null };
    const allRows = [...document.querySelectorAll('#sbScroll .row-item[data-select]')];
    const idx = allRows.indexOf(rowEl);
    if (idx < 0) return { prev: null, next: null };
    const prev = idx > 0 ? allRows[idx - 1] : null;
    const next = idx < allRows.length - 1 ? allRows[idx + 1] : null;
    const applyJostle = (el, cls) => {
      if (!el) return;
      const had = el.classList.contains('is-jostle-up') || el.classList.contains('is-jostle-down');
      el.classList.remove('is-jostle-up', 'is-jostle-down');
      if (had) {
        requestAnimationFrame(() => {
          el.classList.add(cls);
          setTimeout(() => el.classList.remove(cls), 580);
        });
      } else {
        el.classList.add(cls);
        setTimeout(() => el.classList.remove(cls), 580);
      }
    };
    applyJostle(prev, 'is-jostle-up');
    applyJostle(next, 'is-jostle-down');
    return { prev, next };
  }

  function animateIncomingTaskArrival(tasks, opts = {}) {
    if (!Array.isArray(tasks) || !tasks.length) return;
    const nowTs = Date.now();
    // Hard staleness guard: if rAF/timer was frozen while StarHelm was minimized/occluded, NEVER replay
    // a stale fly-in or phantom delayed "duang" sound minutes/hours later!
    if (!opts.isPreview && opts.enqueuedAt && (nowTs - opts.enqueuedAt > 3500)) {
      tasks.forEach(raw => {
        const id = typeof raw === 'string' ? raw : raw?.id;
        if (id) ui.animatedIncomingIds.set(id, nowTs);
      });
      return;
    }
    // Prune expired dedup keys (keep 10 min TTL so lingering toasts never double-fire)
    for (const [k, ts] of ui.animatedIncomingIds.entries()) {
      if (nowTs - ts > 600000) ui.animatedIncomingIds.delete(k);
    }
    const queue = [];
    for (const raw of tasks) {
      const t = typeof raw === 'string' ? (ui.snap?.tasks || []).find(x => x.id === raw) : raw;
      if (!t || !t.id) continue;
      if (!opts.isPreview && ui.animatedIncomingIds.has(t.id)) continue;
      if (!opts.isPreview) ui.animatedIncomingIds.set(t.id, nowTs);
      queue.push(t);
    }
    if (!queue.length) return;

    // Suppress visual flight & ripple when hidden/minimized or when a modal/dock overlay is open
    if (!opts.isPreview && (document.hidden || document.documentElement.dataset.winHidden === 'true' || document.querySelector('.modal-layer.open, .dock-overlay.open'))) {
      markTasksFresh(queue.map(x => x.id));
      if (!opts.silentSound && !document.hidden && document.documentElement.dataset.winHidden !== 'true') {
        playImpactDuangSound(Boolean(opts.forceSound));
      }
      return;
    }

    const rawMotion = document.documentElement.dataset.motion || 'full';
    const motion = opts.isPreview ? (rawMotion === 'off' ? 'off' : 'full') : rawMotion;
    const leadTasks = queue.slice(0, 3);
    const tailIds = queue.slice(3).map(x => x.id);
    if (tailIds.length) markTasksFresh(tailIds);

    leadTasks.forEach((t, idx) => {
      const isLead = idx === 0;
      const delayMs = idx * 140;
      const scheduledAt = Date.now();
      setTimeout(() => {
        // Re-check staleness & visibility inside setTimeout so OS sleep/minimize never triggers late duang
        if (!opts.isPreview && (document.hidden || document.documentElement.dataset.winHidden === 'true' || Date.now() - scheduledAt > 2500)) {
          return;
        }
        const rowEl = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(t.id)}"]`);
        const sidebarVis = rowEl && rowEl.offsetParent !== null;
        if (sidebarVis && motion === 'full') {
          try { rowEl.scrollIntoView({ block: 'nearest', behavior: 'instant' }); } catch {}
        }
        const fallbackEl = document.querySelector('#navRail [data-panel="tasks"]') || $('#sbScroll');
        const targetEl = sidebarVis ? rowEl : fallbackEl;
        const targetRect = targetEl?.getBoundingClientRect?.();

        if (motion === 'off' || motion === 'reduced' || !targetRect || targetRect.width < 4) {
          if (rowEl) markTasksFresh([t.id]);
          if (isLead && !opts.silentSound) playImpactDuangSound(Boolean(opts.forceSound));
          return;
        }

        // Smooth 60-144fps GPU parabolic flight (24 pre-eased Bézier samples + linear compositor interpolation)
        const vw = window.innerWidth || 1280;
        const vh = window.innerHeight || 800;
        const startW = opts.fromRect?.width || 268;
        const startH = opts.fromRect?.height || 58;
        const sx = opts.fromRect ? opts.fromRect.left : Math.max(24, vw - startW - 22);
        const sy = opts.fromRect ? opts.fromRect.top : Math.max(60, vh - startH - 44 - idx * 16);
        const tx = targetRect.left;
        const ty = targetRect.top;
        const endScale = Math.max(0.72, Math.min(1.04, targetRect.width / startW));

        if (rowEl && sidebarVis) {
          rowEl.classList.remove('is-fresh');
          rowEl.classList.add('is-flight-placeholder');
        }

        const b = srcBadge(t);
        const flyer = document.createElement('div');
        flyer.className = 'incoming-flyer';
        flyer.style.width = `${startW}px`;
        flyer.style.minHeight = `${startH}px`;
        flyer.innerHTML = `
          <div class="if-hd">
            <span class="ri-src-pill ${b.cls}">${b.tag}</span>
            <span class="if-tag">${esc(b.sub || t.srcLbl || '新待办')}</span>
          </div>
          <div class="if-title">${esc(t.title || '新任务')}</div>`;
        document.body.appendChild(flyer);

        // Quadratic Bézier control point sweeping smoothly upward-left across the viewport
        const ctrlX = sx * 0.44 + tx * 0.56;
        const ctrlY = Math.max(54, Math.min(sy, ty) - Math.min(180, vh * 0.22));

        // Bake smooth ease-out directly into 24 keyframes with linear WAAPI easing -> zero segment hitching!
        const frames = [
          { transform: `translate3d(${sx.toFixed(1)}px, ${(sy + 14).toFixed(1)}px, 0) scale(0.88) rotate(1.5deg)`, opacity: 0, offset: 0 },
          { transform: `translate3d(${sx.toFixed(1)}px, ${(sy - 2).toFixed(1)}px, 0) scale(1.02) rotate(0.8deg)`, opacity: 1, offset: 0.12 },
        ];
        const steps = 24;
        for (let i = 1; i <= steps; i++) {
          const p = i / steps;
          // Smooth quintic-cubic blend: quick launch, silky glide, crisp deceleration into slot
          const u = 1 - Math.pow(1 - p, 2.45);
          const inv = 1 - u;
          const px = inv * inv * sx + 2 * inv * u * ctrlX + u * u * tx;
          const py = inv * inv * sy + 2 * inv * u * ctrlY + u * u * ty;
          const sc = 1.02 + (endScale - 1.02) * u;
          const rot = -4.6 * Math.sin(Math.PI * u);
          frames.push({
            transform: `translate3d(${px.toFixed(1)}px, ${py.toFixed(1)}px, 0) scale(${sc.toFixed(3)}) rotate(${rot.toFixed(2)}deg)`,
            opacity: p > 0.94 ? 0.94 : 1,
            offset: +(0.12 + 0.88 * p).toFixed(4),
          });
        }

        const flightStartTs = Date.now();
        const impactX = targetRect.left + Math.min(targetRect.width * 0.48, 120);
        const impactY = targetRect.top + targetRect.height * 0.5;

        const finishImpact = () => {
          flyer.remove();
          const elapsed = Date.now() - flightStartTs;
          const staleFlight = !opts.isPreview && (elapsed > 2200 || document.hidden || document.documentElement.dataset.winHidden === 'true');
          if (rowEl && rowEl.isConnected) {
            rowEl.classList.remove('is-flight-placeholder', 'is-impact-land', 'is-fresh');
            if (!staleFlight) {
              rowEl.classList.add('is-impact-land');
              setTimeout(() => rowEl.classList.remove('is-impact-land'), 1150);
              jostleNeighborRows(rowEl);
            }
          } else if (fallbackEl && !staleFlight) {
            fallbackEl.classList.remove('is-nav-bounce');
            fallbackEl.classList.add('is-nav-bounce');
            setTimeout(() => fallbackEl.classList.remove('is-nav-bounce'), 560);
          }
          if (isLead && !staleFlight) {
            if (!opts.silentSound) playImpactDuangSound(Boolean(opts.forceSound));
            triggerFullScreenRipple(impactX, impactY, false);
          }
        };

        if (typeof flyer.animate === 'function') {
          const anim = flyer.animate(frames, {
            duration: 540,
            easing: 'linear',
            fill: 'forwards',
          });
          let settled = false;
          const doneOnce = () => { if (!settled) { settled = true; finishImpact(); } };
          anim.onfinish = doneOnce;
          anim.oncancel = doneOnce;
          setTimeout(doneOnce, 680);
        } else {
          finishImpact();
        }
      }, delayMs);
    });
  }

  function previewIncomingArrivalDemo() {
    activatePanel('tasks');
    setTimeout(() => {
      const rows = [...document.querySelectorAll('#sbScroll .row-item[data-select]')];
      // Pick the 2nd visible row when possible so BOTH top and bottom neighbors visibly wobble!
      const pickEl = rows.length >= 3 ? rows[1] : (rows[0] || null);
      const tid = pickEl?.dataset?.select || '';
      const taskObj = (ui.snap?.tasks || []).find(x => x.id === tid) || {
        id: tid || 'preview_demo',
        source: 'local',
        srcLbl: '新待办',
        title: '新任务飞入演示 · 右下角抛物线落位',
      };
      animateIncomingTaskArrival([taskObj], { isPreview: true, forceSound: true });
    }, 90);
  }

  function markTasksFresh(ids) {
    const els = [];
    ids.forEach(id => {
      const el = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(id)}"]`);
      if (el) { el.classList.remove('is-arrive-pulse'); els.push(el); }
    });
    if (!els.length) return;
    void els[0].offsetWidth;
    els.forEach(el => {
      el.classList.add('is-arrive-pulse');
      setTimeout(() => el.classList.remove('is-arrive-pulse'), 1500);
    });
  }

  function showIncomingToast(tasks, timeoutSec) {
    if (!tasks || !tasks.length) return;
    const host = $('#incomingToastHost');
    if (!host) return;
    const sec = typeof timeoutSec === 'number' ? timeoutSec : (ui.snap?.settings?.incomingToastSec ?? 5);
    const first = tasks[0];
    const b = srcBadge(first);
    const countTxt = tasks.length > 1 ? `新增 ${tasks.length} 项待办` : '新待办到达';
    const card = document.createElement('div');
    card.className = 'incoming-toast';
    card.innerHTML = `
      <div class="it-hd">
        <span class="it-badge"><i class="s-dot run pulse"></i>${esc(countTxt)}</span>
        <button class="icon-btn" data-it-close="1" style="width:20px;height:20px;font-size:11px" title="收起并飞入左侧收件箱">✕</button>
      </div>
      <div class="it-body">
        <div class="it-item-meta">
          <span class="ri-src-pill ${b.cls}">${b.tag}</span>
          <span>${esc(b.sub)}</span>
        </div>
        <div class="it-item-title">${esc(first.title)}</div>
        ${tasks.length > 1 ? `<div style="font-size:11px;color:var(--text-3)">以及「${esc(tasks[1].title)}」${tasks.length > 2 ? ` 等 ${tasks.length - 1} 项` : ''}</div>` : ''}
      </div>
      <div class="it-ft">
        <span style="font-size:11px;color:var(--text-3)">${sec > 0 ? `${sec}s 后自动收起` : '手动收起'}</span>
        <div style="display:flex;gap:5px">
          <button class="btn" data-it-close="1" style="height:24px;padding:0 8px;font-size:11px">收起入箱</button>
          <button class="btn primary" data-it-open="${esc(first.id)}" style="height:24px;padding:0 9px;font-size:11px">立即查看</button>
        </div>
      </div>
      ${sec > 0 ? `<div class="it-progress-track"><div class="it-progress-bar"></div></div>` : ''}`;
    while (host.children.length >= 3) {
      host.firstElementChild?._cleanup?.();
      host.firstElementChild?.remove();
    }
    host.appendChild(card);

    let closed = false;
    let remainingMs = sec * 1000;
    let paused = false;
    const toastCreatedAt = Date.now();
    const arrivedHidden = document.hidden || document.documentElement.dataset.winHidden === 'true';
    let lastTick = Date.now();
    let timerId = 0;
    card._cleanup = () => { closed = true; if (timerId) clearInterval(timerId); };

    const dismiss = (openFirst) => {
      if (closed) return;
      closed = true;
      if (timerId) clearInterval(timerId);
      const fromRect = card.getBoundingClientRect();
      const ids = tasks.map(x => x.id);
      if (openFirst) {
        saveDrafts();
        ui.selectedId = first.id;
        activatePanel('tasks');
      }
      card.classList.add('leaving');
      // Dismissing an old toast (>3s after arrival) NEVER plays a delayed "duang" sound!
      const notYetAnimated = tasks.filter(x => !ui.animatedIncomingIds.has(x.id));
      const tooOldForSound = arrivedHidden || (Date.now() - toastCreatedAt > 3000);
      if (notYetAnimated.length && !tooOldForSound) {
        animateIncomingTaskArrival(notYetAnimated, { fromRect, silentSound: true, enqueuedAt: toastCreatedAt });
      } else {
        notYetAnimated.forEach(x => ui.animatedIncomingIds.set(x.id, Date.now()));
        markTasksFresh(ids);
      }
      if (document.documentElement.dataset.motion === 'off') card.remove();
      else setTimeout(() => card.remove(), 380);
    };

    card.addEventListener('mouseenter', () => { paused = true; });
    card.addEventListener('mouseleave', () => { paused = false; lastTick = Date.now(); });
    card.addEventListener('click', ev => {
      if (ev.target.closest('[data-it-open]')) { dismiss(true); return; }
      if (ev.target.closest('[data-it-close]')) { dismiss(false); return; }
    });

    if (sec > 0) {
      const bar = card.querySelector('.it-progress-bar');
      if (bar) bar.style.transition = 'transform 0.22s linear';
      const totalMs = sec * 1000;
      // 200ms lightweight tick instead of permanent 60-144Hz rAF spin when hidden/paused/modal-open
      timerId = setInterval(() => {
        if (closed) { clearInterval(timerId); return; }
        const now = Date.now();
        const overlayOpen = Boolean(document.querySelector('.modal-layer.open, .dock-overlay.open'));
        if (!paused && !overlayOpen && !document.hidden && document.documentElement.dataset.winHidden !== 'true') {
          remainingMs -= Math.min(400, Math.max(0, now - lastTick));
          if (bar) bar.style.transform = `scaleX(${Math.max(0, remainingMs / totalMs).toFixed(4)})`;
          if (remainingMs <= 0) { dismiss(false); return; }
        }
        lastTick = now;
      }, 200);
    }
  }

  function showCommentNoticeToast(payload) {
    if (!payload || !payload.taskId) return;
    const host = $('#incomingToastHost');
    if (!host) {
      toast(`${payload.author || '同事'} ${payload.kind === 'edited' ? '更新了评论' : '发表了新评论'}：${payload.snippet || ''}`);
      return;
    }
    const sec = ui.snap?.settings?.incomingToastSec ?? 6;
    const badgeTxt = payload.kind === 'edited' ? '云效评论更新' : '云效新评论';
    const card = document.createElement('div');
    card.className = 'incoming-toast';
    card.innerHTML = `
      <div class="it-hd">
        <span class="it-badge"><i class="s-dot run pulse"></i>${esc(badgeTxt)}</span>
        <button class="icon-btn" data-it-close="1" style="width:20px;height:20px;font-size:11px" title="关闭">✕</button>
      </div>
      <div class="it-body">
        <div class="it-item-meta">
          <span class="ri-src-pill s-yx">云</span>
          <span>${esc(payload.author || '同事')} · ${esc(payload.sourceKey || '云效')}</span>
        </div>
        <div class="it-item-title">${esc(payload.taskTitle || '云效任务')}</div>
        ${payload.snippet ? `<div style="font-size:11.5px;color:var(--text-2);line-height:1.45">${esc(payload.snippet)}</div>` : ''}
      </div>
      <div class="it-ft">
        <span style="font-size:11px;color:var(--text-3)">已自动同步最新评论</span>
        <div style="display:flex;gap:5px">
          <button class="btn" data-it-close="1" style="height:24px;padding:0 8px;font-size:11px">知道了</button>
          <button class="btn primary" data-it-open="1" style="height:24px;padding:0 9px;font-size:11px">查看评论</button>
        </div>
      </div>`;
    while (host.children.length >= 3) {
      host.firstElementChild?._cleanup?.();
      host.firstElementChild?.remove();
    }
    host.appendChild(card);

    let closed = false;
    let autoTimer = 0;
    card._cleanup = () => { closed = true; if (autoTimer) clearTimeout(autoTimer); };
    const dismiss = (openTask) => {
      if (closed) return;
      closed = true;
      if (autoTimer) clearTimeout(autoTimer);
      if (openTask) {
        ui.selectedId = payload.taskId;
        activatePanel('tasks');
        setTimeout(() => {
          document.querySelector('.comments-list')?.scrollIntoView({ behavior: 'smooth', block: ui.cmtSortDesc !== false ? 'start' : 'end' });
        }, 60);
      }
      card.classList.add('leaving');
      if (document.documentElement.dataset.motion === 'off') card.remove();
      else setTimeout(() => card.remove(), 360);
    };
    card.addEventListener('click', ev => {
      if (ev.target.closest('[data-it-open]')) { dismiss(true); return; }
      if (ev.target.closest('[data-it-close]')) { dismiss(false); return; }
    });
    if (sec > 0) autoTimer = setTimeout(() => dismiss(false), Math.max(sec, 6) * 1000);
  }

  // Command Palette & Global Shortcuts (with ArrowUp/ArrowDown/Enter keyboard nav)
  let cmdActiveIdx = 0;
  function renderCmdItems() {
    const listEl = $('#cmdList');
    const acts = listEl?._acts || [];
    if (!listEl) return;
    if (cmdActiveIdx >= acts.length) cmdActiveIdx = Math.max(0, acts.length - 1);
    listEl.innerHTML = acts.length
      ? acts.map((a, i) => `<button class="btn cmd-item${i === cmdActiveIdx ? ' active' : ''}" data-ci="${i}" title="${esc(a.lbl)}">${esc(a.lbl)}</button>`).join('')
      : `<div style="padding:14px;text-align:center;color:var(--text-3);font-size:12px">没有匹配的命令或任务</div>`;
    listEl.querySelector('.cmd-item.active')?.scrollIntoView({ block: 'nearest' });
  }
  $('#openCmd').onclick = () => {
    openModalLayer($('#cmdModal')); $('#cmdInput').value = '';
    cmdActiveIdx = 0;
    const upd = () => {
      const q = $('#cmdInput').value.trim().toLowerCase();
      const stCount = (ui.snap?.stations || []).length || 4;
      const acts = [
        { lbl: '立即同步滴答清单与云效来源', run: () => $('#btnSyncNow').click() },
        {
          lbl: `重新探测 ${stCount} 个本地智能体工位`,
          run: () => runGuardedAction('refreshProbes', null, async () => {
            toast('正在重新探测本机智能体与来源...');
            try { setSnapshot(await callBackend('refreshProbes')); toast('环境探测已刷新'); }
            catch (err) { toast('环境探测失败：' + (err?.message || err)); }
          })
        },
        { lbl: '新建本地临时待办', run: () => $('#btnNewLocal').click() },
        { lbl: '预览：新任务飞入动效（飞入 + 邻居晃动 + Duang + 全屏涟漪）', run: () => previewIncomingArrivalDemo() },
        { lbl: '切换：任务聚焦', run: () => activatePanel('tasks') },
        { lbl: '切换：多屏盯盘', run: () => activatePanel('matrix') },
        { lbl: '切换：数据看板', run: () => activatePanel('dashboard') },
        ...PANEL_REGISTRY.filter(p => p.group !== 'core').map(p => ({ lbl: `切换插件：${p.label}`, run: () => activatePanel(p.id) })),
        { lbl: '切换：深色 / 浅色模式', run: () => $('#btnToggleMode').click() },
        ...(ui.snap?.tasks || []).filter(t => t.st !== 'archived').map(t => ({ lbl: `跳转：${t.title}`, run: () => { ui.selectedId = t.id; activatePanel('tasks'); } }))
      ].filter(a => !q || a.lbl.toLowerCase().includes(q));
      $('#cmdList')._acts = acts;
      cmdActiveIdx = 0;
      renderCmdItems();
    };
    $('#cmdInput').oninput = upd; upd(); setTimeout(() => $('#cmdInput').focus(), 20);
  };
  bindSafeBackdropDismiss($('#cmdModal'), () => closeModalLayer($('#cmdModal')));
  bindSafeBackdropDismiss($('#imageLightboxModal'), () => closeModalLayer($('#imageLightboxModal')));
  $('#newLocalModal').onclick = e => { if (e.target === $('#newLocalModal')) closeTermSlashMenu(); };
  $('#dingTalkReplyModal').onclick = e => {
    if (e.target === $('#dingTalkReplyModal')) {
      if ($('#dtGroupResults')?.style.display !== 'none') renderDtTargetPicker(false);
      if ($('#dtMentionPicker')?.style.display !== 'none') renderDtMentionPicker(false);
    }
  };
  $('#dtTargetInput')?.addEventListener('focus', () => {
    ui.dtTargetFiltering = false;
    renderDtTargetPicker(true);
    if (!ui.dtDir && !ui.dtDirLoading) ensureDtDirectory(false);
  });
  $('#dtTargetInput')?.addEventListener('input', () => {
    ui.dtReplyTargetId = '';
    ui.dtTargetFiltering = true;
    renderDtReplyControls();
    renderDtTargetPicker(true);
    saveDtReplyDraftState({ touchedTarget: true });
  });
  $('#dtReplyText')?.addEventListener('input', () => saveDtReplyDraftState());
  $('#dtCustomPrompt')?.addEventListener('input', () => saveDtReplyDraftState());
  $('#dtQuoteToggle')?.addEventListener('change', () => saveDtReplyDraftState({ touchedQuote: true }));
  $('#dtAiTag')?.addEventListener('change', () => saveDtReplyDraftState());
  $('#dtMentionSearch')?.addEventListener('focus', () => {
    renderDtMentionPicker(true);
    if (!ui.dtReplyGroupMembers.length && (ui.dtReplyTargetId || $('#dtTargetInput')?.value?.trim())) {
      loadDtGroupMembers(ui.dtReplyTargetId, $('#dtTargetInput')?.value?.trim() || '');
    } else if (!ui.dtDir && !ui.dtDirLoading) {
      ensureDtDirectory(false);
    }
  });
  $('#dtMentionSearch')?.addEventListener('input', () => {
    renderDtMentionPicker(true);
  });
  bindSafeBackdropDismiss($('#shortcutsModal'), () => closeModalLayer($('#shortcutsModal')));

  // Interactive Lightbox Controller (Wheel Zoom, Drag-to-Pan, Rotate, 1:1 Actual Size, Double-Click)
  const lbState = { scale: 1, rot: 0, tx: 0, ty: 0, actual: false, dragging: false, sx: 0, sy: 0, bx: 0, by: 0, raf: 0, lastActual: null, lastScalePct: -1 };
  function applyLbTransform() {
    const img = $('#lbImg');
    if (!img) return;
    if (lbState.lastActual !== lbState.actual) {
      lbState.lastActual = lbState.actual;
      img.style.maxWidth = lbState.actual ? 'none' : '92%';
      img.style.maxHeight = lbState.actual ? 'none' : '92%';
    }
    img.style.transform = `translate3d(${lbState.tx}px, ${lbState.ty}px, 0) scale(${lbState.scale}) rotate(${lbState.rot}deg)`;
    const pct = Math.round(lbState.scale * 100);
    if (lbState.lastScalePct !== pct) {
      lbState.lastScalePct = pct;
      const lbl = $('#lbZoomLbl');
      if (lbl) lbl.textContent = `${pct}%`;
    }
  }
  function lbResetView() {
    lbState.scale = 1; lbState.rot = 0; lbState.tx = 0; lbState.ty = 0; lbState.actual = false;
    applyLbTransform();
  }
  function lbZoomBy(factor) {
    lbState.scale = Math.max(0.25, Math.min(5, lbState.scale * factor));
    applyLbTransform();
  }
  function lbToggleActual() {
    lbState.actual = !lbState.actual;
    lbState.scale = 1; lbState.tx = 0; lbState.ty = 0;
    applyLbTransform();
  }
  function openLightbox(title, src, localPath, taskId, mediaId, keepTransform) {
    const safeSrc = safeImgSrc(src);
    if (!safeSrc) {
      toast('不支持预览此图片格式');
      return;
    }
    ui.lbMeta = { localPath: localPath || '', taskId: taskId || '', mediaId: mediaId || '' };
    $('#lbTitle').textContent = title || '图片预览';
    const img = $('#lbImg');
    img.onload = () => {
      const dims = $('#lbDims');
      if (dims && img.naturalWidth) dims.textContent = `${img.naturalWidth} × ${img.naturalHeight} px`;
    };
    img.src = safeSrc;
    if (!keepTransform) lbResetView();
    const canOpenLocal = Boolean(localPath || (taskId && mediaId));
    $('#lbOpenLocal').style.display = canOpenLocal ? 'inline-flex' : 'none';
    $('#lbOpenDir').style.display = localPath ? 'inline-flex' : 'none';
    openModalLayer($('#imageLightboxModal'));
  }
  (function initLightboxInteractions() {
    const vp = $('#lbViewport');
    if (!vp) return;
    vp.addEventListener('wheel', e => {
      if (!$('#imageLightboxModal').classList.contains('open')) return;
      e.preventDefault();
      lbZoomBy(e.deltaY < 0 ? 1.16 : 0.86);
    }, { passive: false });
    vp.addEventListener('dblclick', () => {
      if (lbState.scale === 1 && !lbState.actual) { lbState.scale = 2; applyLbTransform(); }
      else lbResetView();
    });
    vp.addEventListener('pointerdown', e => {
      if (e.button !== 0) return;
      lbState.dragging = true;
      lbState.sx = e.clientX; lbState.sy = e.clientY;
      lbState.bx = lbState.tx; lbState.by = lbState.ty;
      vp.classList.add('is-panning');
      vp.setPointerCapture?.(e.pointerId);
      e.preventDefault();
    });
    vp.addEventListener('pointermove', e => {
      if (!lbState.dragging) return;
      lbState.tx = lbState.bx + (e.clientX - lbState.sx);
      lbState.ty = lbState.by + (e.clientY - lbState.sy);
      if (!lbState.raf) {
        lbState.raf = requestAnimationFrame(() => { lbState.raf = 0; applyLbTransform(); });
      }
    }, { passive: true });
    const endPan = () => {
      if (!lbState.dragging) return;
      lbState.dragging = false;
      vp.classList.remove('is-panning');
    };
    vp.addEventListener('pointerup', endPan);
    vp.addEventListener('pointercancel', endPan);
  })();

  document.addEventListener('keydown', e => {
    const topModal = getTopOpenModal();
    // Focus trap inside the topmost open modal (including Lightbox and stacked modals)
    if (e.key === 'Tab' && topModal && !e.isComposing && e.keyCode !== 229) {
      const focusables = [...topModal.querySelectorAll('button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])')]
        .filter(el => el.offsetParent !== null);
      if (focusables.length) {
        const first = focusables[0], last = focusables[focusables.length - 1];
        if (e.shiftKey && (document.activeElement === first || !topModal.contains(document.activeElement))) {
          e.preventDefault(); last.focus(); return;
        }
        if (!e.shiftKey && (document.activeElement === last || !topModal.contains(document.activeElement))) {
          e.preventDefault(); first.focus(); return;
        }
      }
    }
    if (topModal?.id === 'imageLightboxModal') {
      if (e.key === 'Escape') { closeModalLayer($('#imageLightboxModal')); return; }
      if (e.key === '+' || e.key === '=') { e.preventDefault(); lbZoomBy(1.2); return; }
      if (e.key === '-' || e.key === '_') { e.preventDefault(); lbZoomBy(0.83); return; }
      if (e.key === '0') { e.preventDefault(); lbResetView(); return; }
      if (e.key.toLowerCase() === 'r') { e.preventDefault(); lbState.rot = (lbState.rot + 90) % 360; applyLbTransform(); return; }
      if (e.key.toLowerCase() === 'l') { e.preventDefault(); lbState.rot = (lbState.rot - 90) % 360; applyLbTransform(); return; }
      // Prevent global shortcuts (Ctrl+K / Ctrl+,) from bleeding through lightbox
      if ((e.ctrlKey || e.metaKey) && (e.key.toLowerCase() === 'k' || e.key === ',')) { e.preventDefault(); return; }
      return;
    }
    if (e.isComposing || e.keyCode === 229) return;
    // Command Palette ArrowUp/ArrowDown/Enter keyboard navigation
    if (topModal?.id === 'cmdModal') {
      const acts = $('#cmdList')?._acts || [];
      if (e.key === 'ArrowDown' && acts.length) { e.preventDefault(); cmdActiveIdx = (cmdActiveIdx + 1) % acts.length; renderCmdItems(); return; }
      if (e.key === 'ArrowUp' && acts.length) { e.preventDefault(); cmdActiveIdx = (cmdActiveIdx - 1 + acts.length) % acts.length; renderCmdItems(); return; }
      if (e.key === 'Enter' && acts.length) { e.preventDefault(); closeModalLayer($('#cmdModal')); acts[cmdActiveIdx]?.run(); return; }
    }
    const inMainCmt = !topModal && (e.target.id === 'taskCommentInput' || e.target.id === 'taskCommentWysiwyg');
    const inEditCmt = !topModal && (e.target.id === 'cmtEditInput' || e.target.id === 'cmtEditWysiwyg');
    if (inMainCmt && mentionState.open) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        if (mentionState.items.length) { mentionState.activeIdx = (mentionState.activeIdx + 1) % mentionState.items.length; renderMentionPopover(); }
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        if (mentionState.items.length) { mentionState.activeIdx = (mentionState.activeIdx - 1 + mentionState.items.length) % mentionState.items.length; renderMentionPopover(); }
        return;
      }
      if ((e.key === 'Enter' && !e.ctrlKey && !e.metaKey) || e.key === 'Tab') {
        if (mentionState.items.length) { e.preventDefault(); insertMentionMember(mentionState.activeIdx); return; }
      }
      if (e.key === 'Escape') { e.preventDefault(); closeMentionMenu(); return; }
    }
    if (inMainCmt || inEditCmt) {
      const sc = inEditCmt ? 'edit' : 'main';
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'b') { e.preventDefault(); applyMdFormat(sc, 'bold'); return; }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'i') { e.preventDefault(); applyMdFormat(sc, 'italic'); return; }
    }
    if (inEditCmt) {
      if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
        e.preventDefault();
        (document.querySelector('[data-save-edit-cmt]') || document.querySelector('[data-copy-open-yx-cmt]'))?.click();
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        ui.editingComment = null;
        ui.cmtSourceEdit = false;
        renderFocus();
        return;
      }
    }
    if (inMainCmt && e.key === 'Escape' && !mentionState.open && ui.replyingComment) {
      e.preventDefault();
      ui.replyingComment = null;
      renderFocus();
      return;
    }
    // Zero-Lag Native Terminal, Chat, New Task & Dispatch Prompts: `/` skill & command autocomplete + direct TUI shortcuts
    const isTaskSlashInp = (!topModal || topModal.contains(e.target)) && (e.target.id === 'nlDesc' || e.target.id === 'nlTitle' || e.target.id === 'pfNote');
    const isTermPromptInp = !topModal && (e.target.id === 'termCmdInput' || Boolean(e.target.dataset?.mTermInput));
    const isChatSlashInp = !topModal && (e.target.id === 'steerInput' || Boolean(e.target.dataset?.mChatInput));
    if ((isTaskSlashInp || isTermPromptInp || isChatSlashInp) && !e.isComposing && e.keyCode !== 229) {
      const tid = e.target.dataset?.mTermInput || e.target.dataset?.mChatInput || $('#termShell')?.dataset?.termTask || ui.selectedId;
      const sendBtn = e.target.id === 'termCmdInput'
        ? $('#btnTermCmdSend')
        : e.target.id === 'steerInput'
          ? $('#btnSteer')
          : isTermPromptInp
            ? e.target.closest('.m-pane')?.querySelector(`[data-m-term-send="${CSS.escape(tid)}"]`)
            : e.target.closest('.m-pane')?.querySelector(`[data-m-chat-send="${CSS.escape(tid)}"]`);
      const menu = findSlashMenuForInput(e.target);
      const menuOpen = menu?.classList.contains('open') && ui.slashMenuItems.length > 0;
      if (menuOpen) {
        if (e.key === 'ArrowDown') {
          e.preventDefault();
          moveTermSlashActive(e.target, 1);
          return;
        }
        if (e.key === 'ArrowUp') {
          e.preventDefault();
          moveTermSlashActive(e.target, -1);
          return;
        }
        if (e.key === 'Tab') {
          e.preventDefault();
          const chosen = ui.slashMenuItems[ui.slashMenuIdx];
          if (chosen) applySlashPickToInput(e.target, chosen.cmd);
          return;
        }
        if (e.key === 'Enter' && !e.shiftKey && !e.ctrlKey && !e.metaKey) {
          e.preventDefault();
          const chosen = ui.slashMenuItems[ui.slashMenuIdx];
          if (isTaskSlashInp) {
            if (chosen) applySlashPickToInput(e.target, chosen.cmd);
            return;
          }
          const curTrim = e.target.value.trim();
          const wasExact = Boolean(chosen && curTrim === chosen.cmd);
          if (chosen && !wasExact) {
            applySlashPickToInput(e.target, chosen.cmd);
          } else {
            closeTermSlashMenu(e.target);
          }
          // Send immediately on exact match (including skills!) or zero-arg terminal commands (never bare /cs /goal /learn)
          const needsArg = /^\/(cs|goal|learn|schedule)$/i.test(chosen?.cmd || '');
          if (wasExact) {
            e.target.value = e.target.value.trim();
            sendBtn?.click();
          } else if (isTermPromptInp && !needsArg && chosen?.kind !== 'skill' && /^\/\S+\s*$/.test(e.target.value.trim())) {
            e.target.value = e.target.value.trim();
            sendBtn?.click();
          }
          return;
        }
        if (e.key === 'Escape') {
          e.preventDefault();
          closeTermSlashMenu(e.target);
          return;
        }
      }
      if (!isTaskSlashInp) {
        if (e.key === 'Enter' && !e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey) {
          e.preventDefault();
          sendBtn?.click();
          return;
        }
        if (e.key === 'Enter' && (e.shiftKey || e.altKey)) {
          if (e.altKey && !e.shiftKey && e.target.tagName === 'TEXTAREA') {
            e.preventDefault();
            const s = e.target.selectionStart ?? e.target.value.length;
            const en = e.target.selectionEnd ?? s;
            e.target.value = e.target.value.slice(0, s) + '\n' + e.target.value.slice(en);
            try { e.target.setSelectionRange(s + 1, s + 1); } catch {}
            e.target.dispatchEvent(new Event('input', { bubbles: true }));
          }
          requestAnimationFrame(() => autoGrowTextarea(e.target));
          return;
        }
        if (isTermPromptInp) {
          const bodyEl = e.target.id === 'termCmdInput'
            ? $('#termScreenBody')
            : e.target.closest('.m-pane')?.querySelector('.m-pane-body.is-term');
          const hasTuiPicker = Boolean(bodyEl?.querySelector('.term-tui-panel'));
          if (e.key === 'Tab' && e.shiftKey) { e.preventDefault(); sendTermPayload(tid, { text: '\x1b[Z', raw: true }); return; }
          if (e.key === 'Tab' && !e.target.value) { e.preventDefault(); sendTermPayload(tid, { text: '\t', raw: true }); return; }
          if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'o') { e.preventDefault(); sendTermPayload(tid, { text: '\x0f', raw: true }); return; }
          if (e.key === 'Escape' && !e.target.value) { e.preventDefault(); sendTermPayload(tid, { text: '\x1b', raw: true }); return; }
          if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'c' && !e.target.value) {
            if (window.getSelection?.()?.toString()) return;
            e.preventDefault();
            sendTermPayload(tid, { interrupt: true });
            return;
          }
          if (e.key === 'ArrowLeft' && !e.target.value && !e.ctrlKey && !e.altKey) {
            e.preventDefault();
            sendTermPayload(tid, { text: '\x1b[D', raw: true });
            return;
          }
          if (e.key === 'ArrowRight' && !e.target.value && !e.ctrlKey && !e.altKey) {
            e.preventDefault();
            sendTermPayload(tid, { text: '\x1b[C', raw: true });
            return;
          }
          if (e.key === 'ArrowUp') {
            if (!e.target.value && !e.ctrlKey && !e.altKey && (hasTuiPicker || !ui.termHistory.length)) {
              e.preventDefault();
              shiftOptimisticTuiSelection(bodyEl, -1);
              sendTermPayload(tid, { text: '\x1b[A', raw: true });
              return;
            }
            const pos = typeof e.target.selectionStart === 'number' ? e.target.selectionStart : 0;
            const onFirstLine = !e.target.value.slice(0, pos).includes('\n');
            if (onFirstLine && ui.termHistory.length && (!e.target.value || ui.termHistIdx >= 0)) {
              e.preventDefault();
              if (ui.termHistIdx < 0) ui.termHistDraft = e.target.value;
              ui.termHistIdx = Math.max(0, (ui.termHistIdx < 0 ? ui.termHistory.length : ui.termHistIdx) - 1);
              e.target.value = ui.termHistory[ui.termHistIdx] || '';
              autoGrowTextarea(e.target);
              e.target.dispatchEvent(new Event('input', { bubbles: true }));
              return;
            }
          }
          if (e.key === 'ArrowDown') {
            if (!e.target.value && !e.ctrlKey && !e.altKey && (hasTuiPicker || ui.termHistIdx < 0)) {
              e.preventDefault();
              shiftOptimisticTuiSelection(bodyEl, 1);
              sendTermPayload(tid, { text: '\x1b[B', raw: true });
              return;
            }
            const posEnd = typeof e.target.selectionEnd === 'number' ? e.target.selectionEnd : e.target.value.length;
            const onLastLine = !e.target.value.slice(posEnd).includes('\n');
            if (onLastLine && ui.termHistory.length && ui.termHistIdx >= 0) {
              e.preventDefault();
              ui.termHistIdx = Math.min(ui.termHistory.length, ui.termHistIdx + 1);
              e.target.value = ui.termHistIdx >= ui.termHistory.length ? (ui.termHistDraft || '') : (ui.termHistory[ui.termHistIdx] || '');
              if (ui.termHistIdx >= ui.termHistory.length) ui.termHistIdx = -1;
              autoGrowTextarea(e.target);
              e.target.dispatchEvent(new Event('input', { bubbles: true }));
              return;
            }
          }
        }
      }
    }
    // Direct Real-Terminal Control Keys when #termScreenBody or Matrix terminal body is focused
    const focusedTermBody = (e.target.id === 'termScreenBody' && e.target.dataset.termInteractive === '1') || Boolean(e.target.dataset?.mTermBody);
    if (focusedTermBody && !document.querySelector('.modal-layer.open')) {
      const tid = e.target.dataset?.mTermBody || $('#termShell')?.dataset?.termTask || ui.selectedId;
      const sel = window.getSelection?.()?.toString() || '';
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'c') {
        if (sel) return;
        e.preventDefault();
        sendTermPayload(tid, { interrupt: true });
        return;
      }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'v') return;
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'o') { e.preventDefault(); sendTermPayload(tid, { text: '\x0f', raw: true }); return; }
      const specialMap = {
        Escape: '\x1b',
        Enter: '\r',
        Tab: e.shiftKey ? '\x1b[Z' : '\t',
        ArrowUp: '\x1b[A',
        ArrowDown: '\x1b[B',
        ArrowRight: '\x1b[C',
        ArrowLeft: '\x1b[D',
      };
      if (specialMap[e.key]) {
        e.preventDefault();
        if (e.key === 'ArrowUp') shiftOptimisticTuiSelection(e.target, -1);
        if (e.key === 'ArrowDown') shiftOptimisticTuiSelection(e.target, 1);
        sendTermPayload(tid, { text: specialMap[e.key], raw: true });
        return;
      }
      if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
        const inp = e.target.id === 'termScreenBody'
          ? $('#termCmdInput')
          : e.target.closest('.m-pane')?.querySelector('.term-cmd-input');
        if (inp) { inp.focus(); return; }
      }
      return;
    }
    if (!topModal && e.key === 'Enter' && !e.shiftKey && !e.altKey && e.target.id === 'steerInput' && !e.isComposing && e.keyCode !== 229) { e.preventDefault(); $('#btnSteer')?.click(); return; }
    if (!topModal && (e.ctrlKey || e.metaKey) && e.key === 'Enter' && inMainCmt) {
      closeMentionMenu();
      e.preventDefault(); document.querySelector(`[data-add-comment="${CSS.escape(ui.selectedId)}"]`)?.click(); return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && !e.isComposing && e.keyCode !== 229) {
      const topModal = getTopOpenModal();
      if (topModal) {
        const ctrlEnterMap = {
          attachTextModal: () => $('#confirmAttachText')?.click(),
          closeTaskModal: () => $('#confirmCloseTask')?.click(),
          checkpointModal: () => submitCheckpointModal(),
          dingTalkReplyModal: () => $('#btnDtSend')?.click(),
          newLocalModal: () => $('#confirmNewLocal')?.click(),
          editTaskModal: () => $('#confirmEditTask')?.click(),
          dispatchModal: () => submitDispatch(),
          customAgentModal: () => saveCustomAgentFromModal(),
          mcpEditModal: () => saveMcpFromModal(),
          mcpImportModal: () => confirmImportLocalMCPs(),
          appendSubtaskModal: () => submitAppendSubtasksModal(),
          removeSubtaskModal: () => submitRemoveSubtaskModal(),
        };
        const fn = ctrlEnterMap[topModal.id];
        if (fn) { e.preventDefault(); fn(); return; }
      }
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); $('#openCmd').click(); return; }
    if ((e.ctrlKey || e.metaKey) && e.key === ',') { e.preventDefault(); openSettingsModal(); return; }
    const inField = e.target && (e.target.tagName === 'INPUT' || e.target.tagName === 'TEXTAREA' || e.target.tagName === 'SELECT' || e.target.isContentEditable);
    const anyModal = document.querySelector('.modal-layer.open') || ui.dockPreviewOpen || $('#dockOverlay')?.classList.contains('open');
    if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'f' && !anyModal) {
      e.preventDefault();
      if (!getActivePanel().hasTaskSidebar) activatePanel('tasks');
      const sInp = $('#sbSearch');
      if (sInp) { sInp.focus(); sInp.select(); }
      return;
    }
    if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && !inField && !anyModal) {
      if (e.key === '1') { e.preventDefault(); activatePanel('tasks'); return; }
      if (e.key === '2') { e.preventDefault(); activatePanel('matrix'); return; }
      if (e.key === '3') { e.preventDefault(); activatePanel('dashboard'); return; }
    }
    if (e.key === 'Escape') {
      if (document.activeElement?.id === 'sbSearch') {
        e.preventDefault();
        clearTimeout(ui.sbSearchTimer); ui.sbSearchTimer = 0;
        if (ui.searchQuery || $('#sbSearch').value) {
          ui.searchQuery = '';
          $('#sbSearch').value = '';
          renderSidebar();
        } else {
          $('#sbSearch').blur();
        }
        return;
      }
      if (drag.active || drag.finishTimer) {
        if (drag.finishTimer) {
          clearTimeout(drag.finishTimer);
          if (typeof drag.cancelFinish === 'function') drag.cancelFinish();
          else { drag.finishTimer = 0; closeDockOverlay(); }
        }
        finishDrag(true);
        return;
      }
      if ($('#dtPickerPop')?.classList.contains('open')) { closeDateTimePicker(); return; }
      if ($('#taskCtxMenu')?.classList.contains('open')) { closeTaskCtxMenu(); return; }
      if ($('#inlineEditPop')?.classList.contains('open')) { closeInlinePop(); return; }
      if (ui.sortPanelOpen || ui.filterPanelOpen) { closeSidebarPopovers(); return; }
      // Only lightweight overlays (Command Palette, Image Lightbox, Shortcuts) close on Escape;
      // all form/action/detail modals (including DingTalk Reply) require clicking their explicit Close/Cancel button!
      const topModal = getTopOpenModal();
      if (topModal) {
        closeTermSlashMenu();
        if (topModal.id === 'dingTalkReplyModal') {
          if ($('#dtGroupResults')?.style.display !== 'none') renderDtTargetPicker(false);
          if ($('#dtMentionPicker')?.style.display !== 'none') renderDtMentionPicker(false);
          return;
        }
        if (topModal.id === 'cmdModal' || topModal.id === 'imageLightboxModal' || topModal.id === 'shortcutsModal') {
          closeModalLayer(topModal);
        }
        return;
      }
      if (ui.dockPreviewOpen || $('#dockOverlay')?.classList.contains('open')) { closeDockOverlay(); return; }
      return;
    }
    // Keyboard triage (↑/↓ switch sidebar task, Enter dispatches, Shift+Enter quick-runs, ? opens shortcuts)
    if (!inField && !anyModal && e.target?.id !== 'termScreenBody' && e.key === '?' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault();
      openModalLayer($('#shortcutsModal'));
      return;
    }
    if (!inField && !anyModal && ui.canvasMode === 'focus' && e.target?.id !== 'termScreenBody') {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        const rows = [...document.querySelectorAll('#sbScroll .row-item[data-select]')];
        if (!rows.length) return;
        e.preventDefault();
        const curIdx = rows.findIndex(r => r.dataset.select === ui.selectedId);
        const nextIdx = e.key === 'ArrowDown' ? Math.min(rows.length - 1, curIdx + 1) : Math.max(0, curIdx <= 0 ? 0 : curIdx - 1);
        const targetRow = rows[nextIdx];
        if (targetRow && targetRow.dataset.select !== ui.selectedId) {
          closeMentionMenu(); closeTermSlashMenu(); hideMdHoverTip(); saveDrafts(); ui.selectedId = targetRow.dataset.select; renderAll();
          document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(ui.selectedId)}"]`)?.scrollIntoView({ block: 'nearest' });
        }
      } else if (e.key === 'Enter' && ui.selectedId) {
        const cur = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
        if (cur && cur.st === 'inbox') {
          e.preventDefault();
          if (e.shiftKey) quickDispatchWithDefaults(cur.id);
          else openDispatchModal([cur.id], '');
        }
      }
    }
  });

  // Draggable Sidebar Width Resizer (persisted in localStorage, double-click resets)
  (function initRailResizer() {
    const saved = Number(localStorage.getItem('starhelm_rail_base'));
    if (saved >= 240 && saved <= 460) document.documentElement.style.setProperty('--rail-base', saved + 'px');
    const handle = $('#railResizer');
    if (!handle) return;
    let resizing = false;
    let lastBase = saved >= 240 && saved <= 460 ? saved : 304;
    const endResize = () => {
      if (!resizing) return;
      resizing = false;
      document.body.classList.remove('is-resizing-rail');
      localStorage.setItem('starhelm_rail_base', String(lastBase));
      if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
    };
    handle.addEventListener('dblclick', () => {
      lastBase = 304;
      localStorage.removeItem('starhelm_rail_base');
      document.documentElement.style.setProperty('--rail-base', '304px');
      if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
    });
    let dragScale = 1, dragNavW = 56;
    handle.addEventListener('pointerdown', e => {
      if (e.button !== 0) return;
      resizing = true;
      dragScale = Number(getComputedStyle(document.documentElement).getPropertyValue('--font-scale')) || 1;
      dragNavW = $('#navRail')?.getBoundingClientRect().width || 56;
      document.body.classList.add('is-resizing-rail');
      handle.setPointerCapture?.(e.pointerId);
      e.preventDefault();
    });
    let railRaf = 0;
    document.addEventListener('pointermove', e => {
      if (!resizing) return;
      lastBase = Math.round(Math.max(240, Math.min(460, (e.clientX - dragNavW) / dragScale)));
      if (!railRaf) {
        railRaf = requestAnimationFrame(() => {
          railRaf = 0;
          document.documentElement.style.setProperty('--rail-base', lastBase + 'px');
          if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
        });
      }
    }, { passive: true });
    document.addEventListener('pointerup', endResize);
    document.addEventListener('pointercancel', endResize);
    window.addEventListener('blur', endResize);
  })();

  // Direct In-Place Task Field Editing (Click Dropdown Popover + Double-Click Text Edit)
  function closeInlinePop() {
    ui.inlinePopSeq++;
    const pop = $('#inlineEditPop');
    if (pop) {
      pop.classList.remove('open');
      pop.setAttribute('aria-hidden', 'true');
      pop.innerHTML = '';
    }
  }

  function saveInlineTaskPatch(taskId, patch, opts = {}) {
    const prev = ui.inlinePatchQueue[taskId] || Promise.resolve();
    const run = prev.catch(() => {}).then(async () => {
      const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
      if (!t) return false;
      const prevDue = t.due || '';
      const prevPrio = Number(t.priority) || 0;
      const prevSt = t.st || 'inbox';
      const prevStatusName = t.sourceStatus || '';
      const req = {
        taskId: t.id,
        title: patch.title !== undefined ? patch.title : (t.title || ''),
        description: patch.description !== undefined ? patch.description : (t.description || ''),
        extraNotes: patch.extraNotes !== undefined ? patch.extraNotes : (t.extraNotes || ''),
        startAt: patch.startAt !== undefined ? patch.startAt : (t.startAt || ''),
        due: patch.due !== undefined ? patch.due : (t.due || ''),
        priority: patch.priority !== undefined ? patch.priority : (t.priority || 0),
        tags: patch.tags !== undefined ? patch.tags : (t.tags || []),
        assignee: patch.assignee !== undefined ? patch.assignee : (t.sourceAssignee || ''),
        assigneeId: patch.assigneeId !== undefined ? patch.assigneeId : (t.sourceAssigneeId || ''),
        statusId: patch.statusId !== undefined ? patch.statusId : '',
        statusName: patch.statusName !== undefined ? patch.statusName : '',
        progress: patch.progress !== undefined ? patch.progress : (t.progress || 0),
        hasProgress: patch.hasProgress !== undefined ? patch.hasProgress : false,
      };
      try {
        const res = await callBackend('editTask', req);
        if (res?.snapshot) setSnapshot(res.snapshot);
        if (res?.syncError) {
          toast('已本地保存，远端同步失败：' + res.syncError, 'warn');
        } else {
          const baseMsg = opts.customMsg || (t.source === 'local' ? '已保存修改' : '已保存并双向同步');
          let onUndo = null;
          if (!opts.skipUndo) {
            if (patch.due !== undefined && patch.due !== prevDue) {
              onUndo = () => saveInlineTaskPatch(taskId, { due: prevDue }, { skipUndo: true, customMsg: '已撤销截止时间修改' });
            } else if (patch.priority !== undefined && Number(patch.priority) !== prevPrio) {
              onUndo = () => saveInlineTaskPatch(taskId, { priority: prevPrio }, { skipUndo: true, customMsg: '已撤销优先级修改' });
            } else if (patch.statusId !== undefined && t.source === 'local' && patch.statusId !== prevSt) {
              onUndo = () => saveInlineTaskPatch(taskId, { statusId: prevSt, statusName: prevStatusName }, { skipUndo: true, customMsg: '已撤销状态修改' });
            }
          }
          toast(baseMsg, onUndo ? { onUndo } : undefined);
        }
        return true;
      } catch (err) {
        toast('保存失败：' + (err?.message || err), 'warn');
        return false;
      } finally {
        if (ui.inlinePatchQueue[taskId] === run) delete ui.inlinePatchQueue[taskId];
      }
    });
    ui.inlinePatchQueue[taskId] = run;
    return run;
  }

  async function batchPatchTasksField(taskIds, field, nextVal, label) {
    const ids = [...new Set(taskIds || [])].filter(Boolean);
    if (!ids.length) return;
    await runGuardedAction('batchPatch:' + field, null, async () => {
      const prevItems = [];
      let ok = 0;
      let lastSnap = null;
      for (const tid of ids) {
        const t = (ui.snap?.tasks || []).find(x => x.id === tid);
        if (!t) continue;
        const prevVal = field === 'due' ? (t.due || '') : (Number(t.priority) || 0);
        const req = {
          taskId: t.id,
          title: t.title || '',
          description: t.description || '',
          extraNotes: t.extraNotes || '',
          startAt: t.startAt || '',
          due: field === 'due' ? nextVal : (t.due || ''),
          priority: field === 'priority' ? Number(nextVal) : (t.priority || 0),
          tags: t.tags || [],
          assignee: t.sourceAssignee || '',
          assigneeId: t.sourceAssigneeId || '',
          statusId: '',
          statusName: '',
          progress: t.progress || 0,
          hasProgress: false,
        };
        try {
          const res = await callBackend('editTask', req);
          if (res?.snapshot) lastSnap = res.snapshot;
          prevItems.push({ id: t.id, prevVal });
          ok++;
        } catch {}
      }
      if (lastSnap) setSnapshot(lastSnap);
      if (!ok) {
        toast('批量修改失败', 'warn');
        return;
      }
      toast(`已批量更新 ${ok} 项任务（${label}）`, {
        onUndo: async () => {
          let undoSnap = null;
          for (const it of prevItems) {
            const cur = (ui.snap?.tasks || []).find(x => x.id === it.id);
            if (!cur) continue;
            try {
              const r = await callBackend('editTask', {
                taskId: cur.id,
                title: cur.title || '',
                description: cur.description || '',
                extraNotes: cur.extraNotes || '',
                startAt: cur.startAt || '',
                due: field === 'due' ? it.prevVal : (cur.due || ''),
                priority: field === 'priority' ? Number(it.prevVal) : (cur.priority || 0),
                tags: cur.tags || [],
                assignee: cur.sourceAssignee || '',
                assigneeId: cur.sourceAssigneeId || '',
                statusId: '',
                statusName: '',
                progress: cur.progress || 0,
                hasProgress: false,
              });
              if (r?.snapshot) undoSnap = r.snapshot;
            } catch {}
          }
          if (undoSnap) setSnapshot(undoSnap);
          toast(`已撤销 ${prevItems.length} 项任务的批量修改`);
        }
      });
    });
  }

  function makeVirtualAnchor(x, y) {
    return {
      getBoundingClientRect: () => ({ left: x, right: x, top: y, bottom: y, width: 0, height: 0 }),
    };
  }

  function openBatchDuePicker(anchorEl, taskIds) {
    if (!taskIds?.length || !anchorEl) return;
    const first = (ui.snap?.tasks || []).find(x => x.id === taskIds[0]);
    openDateTimePicker(anchorEl, {
      key: 'batch-due:' + taskIds.join(','),
      title: `批量修改截止时间（${taskIds.length} 项）`,
      value: first?.due || '',
      defaultUseTime: true,
      defaultHour: 23,
      defaultMin: 59,
      onCommit: val => {
        batchPatchTasksField(taskIds, 'due', val, val ? `截止 ${val}` : '清空截止时间');
      },
    });
  }

  function openBatchPrioPopover(anchorEl, taskIds) {
    const pop = $('#inlineEditPop');
    if (!pop || !anchorEl || !taskIds?.length) return;
    closeDateTimePicker();
    const opts = [[5, '高优先级'], [3, '中优先级'], [1, '低优先级'], [0, '无优先级']];
    pop.innerHTML = `<div class="inline-pop-hd"><span>批量设置优先级（${taskIds.length} 项）</span></div>
      <div class="inline-pop-list">${opts.map(([v, lbl]) => (
        `<button type="button" class="inline-pop-opt" data-batch-pick-prio="${v}"><span>${lbl}</span></button>`
      )).join('')}</div>`;
    positionInlinePop(pop, anchorEl);
    pop.querySelectorAll('[data-batch-pick-prio]').forEach(btn => {
      btn.onclick = () => {
        const v = Number(btn.dataset.batchPickPrio);
        const lbl = opts.find(([ov]) => ov === v)?.[1] || '优先级';
        closeInlinePop();
        batchPatchTasksField(taskIds, 'priority', v, lbl);
      };
    });
  }

  function positionInlinePop(pop, anchorEl) {
    const r = anchorEl.getBoundingClientRect();
    pop.classList.add('open');
    pop.setAttribute('aria-hidden', 'false');
    const pw = pop.offsetWidth || 220;
    const ph = pop.offsetHeight || 180;
    const left = Math.max(10, Math.min(window.innerWidth - pw - 10, r.left));
    const top = (r.bottom + 6 + ph <= window.innerHeight - 10) ? (r.bottom + 6) : Math.max(10, r.top - ph - 6);
    pop.style.left = left + 'px';
    pop.style.top = top + 'px';
  }

  async function openInlineFieldPopover(anchorEl, taskId, field) {
    const pop = $('#inlineEditPop');
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    if (!pop || !t) return;
    if (pop.classList.contains('open') && pop.dataset.anchorField === `${taskId}:${field}`) {
      closeInlinePop();
      return;
    }
    const seq = ++ui.inlinePopSeq;
    pop.dataset.anchorField = `${taskId}:${field}`;

    let meta = ui.taskMetaCache[taskId] || null;
    if (!meta && (field === 'status' || field === 'assignee') && t.source === 'yunxiao') {
      pop.innerHTML = `<div class="inline-pop-hd"><span>加载可选列表中...</span></div>`;
      positionInlinePop(pop, anchorEl);
      try {
        meta = await callBackend('fetchTaskMeta', { taskId });
        if (meta) ui.taskMetaCache[taskId] = meta;
      } catch {}
      if (seq !== ui.inlinePopSeq || !anchorEl.isConnected) return;
    }

    if (field === 'status') {
      const isPureNativeDt = t.source === 'dingtalk_dida' && (!t.sourceProjectId || String(t.externalId || '').startsWith('dingtalk:'));
      let opts = (meta?.statuses || []).map(s => ({ id: s.id, name: s.name }));
      if (!opts.length) {
        if (t.source === 'dida365' || (t.source === 'dingtalk_dida' && !isPureNativeDt)) {
          opts = [{ id: 'undone', name: '未完成' }, { id: 'completed', name: '已完成' }, { id: 'abandoned', name: '已放弃' }];
        } else if (t.source === 'local' || isPureNativeDt) {
          opts = [{ id: 'inbox', name: '待派发' }, { id: 'done', name: '已完成' }, { id: 'cancelled', name: '已中止' }];
        }
      }
      if (!opts.length) {
        pop.innerHTML = `<div class="inline-pop-hd"><span>切换状态</span></div><div style="font-size:11.5px;color:var(--text-3);padding:4px 2px">暂无可切换工作流状态</div>`;
        positionInlinePop(pop, anchorEl);
        return;
      }
      pop.innerHTML = `<div class="inline-pop-hd"><span>切换状态</span><small>${(t.source === 'local' || isPureNativeDt) ? '本地' : '双向同步'}</small></div>
        <div class="inline-pop-list">${opts.map(o => {
          const curStLbl = formatSourceStatus(t.sourceStatus, t);
          const active = o.id === t.sourceStatusId || o.id === t.sourceStatus || o.name === t.sourceStatus || o.name === curStLbl;
          return `<button type="button" class="inline-pop-opt ${active ? 'active' : ''}" data-pick-st-id="${esc(o.id)}" data-pick-st-name="${esc(o.name)}"><span>${esc(o.name)}</span>${active ? '<span>✓</span>' : ''}</button>`;
        }).join('')}</div>`;
      positionInlinePop(pop, anchorEl);
      pop.querySelectorAll('[data-pick-st-id]').forEach(btn => {
        btn.onclick = () => {
          closeInlinePop();
          if (Array.isArray(t.subtasks) && t.subtasks.length > 0 && isTerminalStatusOption(btn.dataset.pickStId, btn.dataset.pickStName)) {
            openCloseTaskModal(t);
            return;
          }
          saveInlineTaskPatch(taskId, { statusId: btn.dataset.pickStId, statusName: btn.dataset.pickStName });
        };
      });
      return;
    }

    if (field === 'assignee') {
      const members = meta?.members || [];
      pop.innerHTML = `<div class="inline-pop-hd"><span>切换处理人</span><small>回车确认</small></div>
        <input class="native-input" id="inlineAsgSearch" style="height:26px;font-size:11.5px" value="${esc(t.sourceAssignee || '')}" placeholder="输入姓名搜索或直接回车..." />
        <div class="inline-pop-list" id="inlineAsgList"></div>`;
      const renderList = q => {
        const ql = (q || '').trim().toLowerCase();
        const filtered = members.filter(m => !ql || m.name.toLowerCase().includes(ql) || (m.username || '').toLowerCase().includes(ql));
        const listEl = $('#inlineAsgList');
        if (!listEl) return;
        listEl.innerHTML = filtered.length
          ? filtered.slice(0, 30).map(m => {
              const active = m.name === t.sourceAssignee;
              return `<button type="button" class="inline-pop-opt ${active ? 'active' : ''}" data-pick-asg-name="${esc(m.name)}" data-pick-asg-id="${esc(m.id || '')}"><span>${esc(m.name)}</span><small>${esc(m.role || m.username || '')}</small></button>`;
            }).join('')
          : `<div style="font-size:11px;color:var(--text-3);padding:6px 4px">无匹配成员，按 Enter 直接填入</div>`;
        listEl.querySelectorAll('[data-pick-asg-name]').forEach(btn => {
          btn.onclick = () => {
            closeInlinePop();
            saveInlineTaskPatch(taskId, { assignee: btn.dataset.pickAsgName, assigneeId: btn.dataset.pickAsgId });
          };
        });
      };
      // Render member list BEFORE positioning so offsetHeight accounts for full popover height
      renderList('');
      positionInlinePop(pop, anchorEl);
      const inp = $('#inlineAsgSearch');
      if (inp) {
        inp.focus(); inp.select();
        inp.oninput = () => renderList(inp.value);
        inp.onkeydown = ev => {
          if (ev.isComposing || ev.keyCode === 229) return;
          if (ev.key === 'Enter') {
            ev.preventDefault();
            const val = inp.value.trim();
            const found = members.find(m => m.name === val || m.username === val);
            closeInlinePop();
            saveInlineTaskPatch(taskId, { assignee: val, assigneeId: found?.id || '' });
          } else if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); closeInlinePop(); }
        };
      }
      return;
    }

    if (field === 'priority') {
      const opts = [[5, '高优先级'], [3, '中优先级'], [1, '低优先级'], [0, '无优先级']];
      pop.innerHTML = `<div class="inline-pop-hd"><span>设置优先级</span></div>
        <div class="inline-pop-list">${opts.map(([v, lbl]) => {
          const active = (Number(t.priority) || 0) === v;
          return `<button type="button" class="inline-pop-opt ${active ? 'active' : ''}" data-pick-prio="${v}"><span>${lbl}</span>${active ? '<span>✓</span>' : ''}</button>`;
        }).join('')}</div>`;
      positionInlinePop(pop, anchorEl);
      pop.querySelectorAll('[data-pick-prio]').forEach(btn => {
        btn.onclick = () => { closeInlinePop(); saveInlineTaskPatch(taskId, { priority: Number(btn.dataset.pickPrio) }); };
      });
      return;
    }

    if (field === 'due') {
      closeInlinePop();
      openQuickDuePicker(anchorEl, taskId);
      return;
    }

    if (field === 'progress') {
      const curP = Math.max(0, Math.min(100, Number(t.progress) || 0));
      pop.innerHTML = `<div class="inline-pop-hd"><span>调整完成进度</span><strong id="inlineProgVal" style="font-family:var(--font-mono)">${curP}%</strong></div>
        <input type="range" id="inlineProgSlider" min="0" max="100" step="5" value="${curP}" style="width:100%;accent-color:var(--accent)" />
        <div style="display:flex;justify-content:flex-end;gap:5px"><button type="button" class="btn primary" id="inlineProgSave" style="height:24px;padding:0 10px;font-size:11px">确定</button></div>`;
      positionInlinePop(pop, anchorEl);
      const sl = $('#inlineProgSlider');
      if (sl) sl.oninput = () => { if ($('#inlineProgVal')) $('#inlineProgVal').textContent = sl.value + '%'; };
      $('#inlineProgSave').onclick = () => {
        const val = Number($('#inlineProgSlider')?.value || 0);
        closeInlinePop();
        saveInlineTaskPatch(taskId, { progress: val, hasProgress: true });
      };
      return;
    }

    if (field === 'tags') {
      pop.innerHTML = `<div class="inline-pop-hd"><span>编辑标签（逗号分隔）</span></div>
        <input class="native-input" id="inlineTagsInput" style="height:28px;font-size:12px" value="${esc((t.tags || []).join(', '))}" placeholder="例如：紧急, 线上排查" />
        <div style="display:flex;justify-content:flex-end;gap:5px"><button type="button" class="btn primary" id="inlineTagsSave" style="height:24px;padding:0 10px;font-size:11px">保存</button></div>`;
      positionInlinePop(pop, anchorEl);
      const inp = $('#inlineTagsInput');
      const commit = () => {
        const tags = ($('#inlineTagsInput')?.value || '').split(/[,，]/).map(s => s.trim()).filter(Boolean);
        closeInlinePop();
        saveInlineTaskPatch(taskId, { tags });
      };
      if (inp) {
        inp.focus(); inp.select();
        inp.onkeydown = ev => {
          if (ev.isComposing || ev.keyCode === 229) return;
          if (ev.key === 'Enter') { ev.preventDefault(); commit(); } else if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); closeInlinePop(); }
        };
      }
      $('#inlineTagsSave').onclick = commit;
    }
  }

  // =========================================================================
  // Unified Theme-Aware DateTime Picker (Modals + Detail Bar + Sidebar Quick Due)
  // =========================================================================
  const dtpState = {
    openKey: '',
    anchorEl: null,
    viewY: 0,
    viewM: 0,
    selY: 0,
    selM: 0,
    selD: 0,
    useTime: true,
    hour: 18,
    min: 0,
    title: '选择日期时间',
    instantPresets: false,
    onCommit: null,
  };

  function syncDateTimeInputWrap(inp) {
    if (!inp) return;
    inp.closest?.('.dtp-input-wrap')?.classList.toggle('has-val', Boolean(String(inp.value || '').trim()));
  }

  function pad2(n) { return String(Math.max(0, Number(n) || 0)).padStart(2, '0'); }

  function parseDateTimePickerValue(raw) {
    const s = String(raw || '').trim();
    const now = new Date();
    const def = { y: now.getFullYear(), m: now.getMonth() + 1, d: now.getDate(), useTime: true, hour: 23, min: 59, hasDate: false };
    if (!s) return def;
    const mRel = s.match(/^(今日|今天|明日|明天|昨日|昨天)(?:\s*(\d{1,2}):(\d{2}))?/);
    if (mRel) {
      const dt = new Date(now.getFullYear(), now.getMonth(), now.getDate());
      if (mRel[1] === '明日' || mRel[1] === '明天') dt.setDate(dt.getDate() + 1);
      else if (mRel[1] === '昨日' || mRel[1] === '昨天') dt.setDate(dt.getDate() - 1);
      const hasT = mRel[2] !== undefined;
      return { y: dt.getFullYear(), m: dt.getMonth() + 1, d: dt.getDate(), useTime: hasT, hour: hasT ? Number(mRel[2]) : 23, min: hasT ? Number(mRel[3]) : 59, hasDate: true };
    }
    const mFull = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2}))?/);
    if (mFull) {
      const hasT = mFull[4] !== undefined;
      return { y: Number(mFull[1]), m: Number(mFull[2]), d: Number(mFull[3]), useTime: hasT, hour: hasT ? Number(mFull[4]) : 23, min: hasT ? Number(mFull[5]) : 59, hasDate: true };
    }
    const mShort = s.match(/^(\d{1,2})-(\d{1,2})(?:\s*(\d{1,2}):(\d{2}))?/);
    if (mShort) {
      const hasT = mShort[3] !== undefined;
      return { y: now.getFullYear(), m: Number(mShort[1]), d: Number(mShort[2]), useTime: hasT, hour: hasT ? Number(mShort[3]) : 23, min: hasT ? Number(mShort[4]) : 59, hasDate: true };
    }
    const parsed = Date.parse(s);
    if (!Number.isNaN(parsed)) {
      const dt = new Date(parsed);
      return { y: dt.getFullYear(), m: dt.getMonth() + 1, d: dt.getDate(), useTime: true, hour: dt.getHours(), min: dt.getMinutes(), hasDate: true };
    }
    return def;
  }

  function formatDateTimePickerValue(y, m, d, useTime, hour, min) {
    if (!y || !m || !d) return '';
    const ymd = `${y}-${pad2(m)}-${pad2(d)}`;
    return useTime ? `${ymd} ${pad2(hour)}:${pad2(min)}` : ymd;
  }

  function closeDateTimePicker() {
    const pop = document.getElementById('dtPickerPop');
    if (pop) {
      pop.classList.remove('open');
      pop.setAttribute('aria-hidden', 'true');
      pop.innerHTML = '';
    }
    dtpState.openKey = '';
    dtpState.anchorEl = null;
    dtpState.onCommit = null;
  }

  function positionDateTimePicker(pop, anchorEl) {
    if (!pop || !anchorEl || !anchorEl.isConnected) return;
    const r = anchorEl.getBoundingClientRect();
    pop.classList.add('open');
    pop.setAttribute('aria-hidden', 'false');
    const pw = pop.offsetWidth || 312;
    const ph = pop.offsetHeight || 390;
    let left = r.left;
    if (left + pw > window.innerWidth - 10) left = Math.max(10, r.right - pw);
    if (left + pw > window.innerWidth - 10) left = Math.max(10, window.innerWidth - pw - 10);
    let top = r.bottom + 6;
    if (top + ph > window.innerHeight - 10) {
      const above = r.top - ph - 6;
      top = above >= 10 ? above : Math.max(10, window.innerHeight - ph - 10);
    }
    pop.style.left = `${Math.round(left)}px`;
    pop.style.top = `${Math.round(top)}px`;
  }

  function buildDateTimePresets() {
    const now = new Date();
    const mk = (addDays, h, m, label) => {
      const d = new Date(now.getFullYear(), now.getMonth(), now.getDate() + addDays);
      return { y: d.getFullYear(), m: d.getMonth() + 1, d: d.getDate(), hour: h, min: m, useTime: true, label };
    };
    const dow = now.getDay(); // 0=Sun..6=Sat
    const daysToNextMon = dow === 0 ? 1 : (8 - dow);
    return [
      mk(0, 18, 0, '今天 18:00'),
      mk(0, 23, 59, '今日 23:59'),
      mk(1, 18, 0, '明天 18:00'),
      mk(1, 23, 59, '明天 23:59'),
      mk(2, 18, 0, '后天 18:00'),
      mk(daysToNextMon, 18, 0, '下周一 18:00'),
    ];
  }

  function renderDateTimePicker() {
    const pop = document.getElementById('dtPickerPop');
    if (!pop) return;
    const now = new Date();
    const todayY = now.getFullYear(), todayM = now.getMonth() + 1, todayD = now.getDate();
    const y = dtpState.viewY, m = dtpState.viewM;
    const firstDow = (new Date(y, m - 1, 1).getDay() + 6) % 7; // Mon=0..Sun=6
    const daysInMonth = new Date(y, m, 0).getDate();
    const prevMonthDays = new Date(y, m - 1, 0).getDate();
    const cells = [];
    for (let i = firstDow - 1; i >= 0; i--) {
      const dt = new Date(y, m - 2, prevMonthDays - i);
      cells.push({ y: dt.getFullYear(), m: dt.getMonth() + 1, d: dt.getDate(), other: true });
    }
    for (let d = 1; d <= daysInMonth; d++) {
      cells.push({ y, m, d, other: false });
    }
    let nxtD = 1;
    while (cells.length < 42) {
      const dt = new Date(y, m, nxtD++);
      cells.push({ y: dt.getFullYear(), m: dt.getMonth() + 1, d: dt.getDate(), other: true });
    }
    const previewVal = formatDateTimePickerValue(dtpState.selY, dtpState.selM, dtpState.selD, dtpState.useTime, dtpState.hour, dtpState.min);
    const presets = buildDateTimePresets();
    const hourOpts = Array.from({ length: 24 }, (_, h) => `<option value="${h}"${h === dtpState.hour ? ' selected' : ''}>${pad2(h)}</option>`).join('');
    const minOpts = Array.from({ length: 60 }, (_, mm) => `<option value="${mm}"${mm === dtpState.min ? ' selected' : ''}>${pad2(mm)}</option>`).join('');
    const timeChips = [
      { label: '仅日期', useTime: false, h: 0, m: 0 },
      { label: '09:30', useTime: true, h: 9, m: 30 },
      { label: '12:00', useTime: true, h: 12, m: 0 },
      { label: '18:00', useTime: true, h: 18, m: 0 },
      { label: '20:00', useTime: true, h: 20, m: 0 },
      { label: '23:59', useTime: true, h: 23, m: 59 },
    ];

    pop.innerHTML = `
      <div class="dtp-hd">
        <span class="dtp-hd-title">${esc(dtpState.title)}</span>
        <span class="dtp-hd-val">${esc(previewVal || '未选择')}</span>
      </div>
      <div class="dtp-presets">
        ${presets.map((p, idx) => `<button type="button" class="dtp-preset-btn" data-dtp-preset="${idx}">${p.label}</button>`).join('')}
      </div>
      <div class="dtp-cal-nav">
        <span class="dtp-nav-grp">
          <button type="button" class="dtp-nav-btn" data-dtp-nav="py" title="上一年">«</button>
          <button type="button" class="dtp-nav-btn" data-dtp-nav="pm" title="上一月">‹</button>
        </span>
        <span class="dtp-month-lbl">${y}年 ${pad2(m)}月</span>
        <span class="dtp-nav-grp">
          <button type="button" class="dtp-nav-btn" data-dtp-nav="today" title="回到今天" style="width:auto;padding:0 6px;font-size:11px">今天</button>
          <button type="button" class="dtp-nav-btn" data-dtp-nav="nm" title="下一月">›</button>
          <button type="button" class="dtp-nav-btn" data-dtp-nav="ny" title="下一年">»</button>
        </span>
      </div>
      <div class="dtp-cal-wk"><span>一</span><span>二</span><span>三</span><span>四</span><span>五</span><span>六</span><span>日</span></div>
      <div class="dtp-cal-grid">
        ${cells.map(c => {
          const isToday = c.y === todayY && c.m === todayM && c.d === todayD;
          const isSel = c.y === dtpState.selY && c.m === dtpState.selM && c.d === dtpState.selD;
          return `<button type="button" class="dtp-day${c.other ? ' is-other' : ''}${isToday ? ' is-today' : ''}${isSel ? ' is-selected' : ''}" data-dtp-date="${c.y}-${c.m}-${c.d}">${c.d}</button>`;
        }).join('')}
      </div>
      <div class="dtp-time-box">
        <div class="dtp-time-row">
          <label class="dtp-time-lbl"><input type="checkbox" id="dtpUseTimeChk"${dtpState.useTime ? ' checked' : ''} /> 具体时刻</label>
          <div class="dtp-time-inputs">
            <select id="dtpHourSel" class="dtp-time-sel"${dtpState.useTime ? '' : ' disabled'}>${hourOpts}</select>
            <span style="color:var(--text-3)">:</span>
            <select id="dtpMinSel" class="dtp-time-sel"${dtpState.useTime ? '' : ' disabled'}>${minOpts}</select>
          </div>
        </div>
        <div class="dtp-time-chips">
          ${timeChips.map((tc, idx) => {
            const on = tc.useTime ? (dtpState.useTime && dtpState.hour === tc.h && dtpState.min === tc.m) : !dtpState.useTime;
            return `<button type="button" class="dtp-time-chip${on ? ' active' : ''}" data-dtp-tchip="${idx}">${tc.label}</button>`;
          }).join('')}
        </div>
      </div>
      <div class="dtp-ft">
        <button type="button" class="btn" id="dtpClearAction" style="height:26px;padding:0 9px;font-size:11.5px">清除时间</button>
        <div style="display:flex;gap:6px">
          <button type="button" class="btn" id="dtpCancelAction" style="height:26px;padding:0 9px;font-size:11.5px">取消</button>
          <button type="button" class="btn primary" id="dtpConfirmAction" style="height:26px;padding:0 11px;font-size:11.5px">确定</button>
        </div>
      </div>`;

    pop.querySelectorAll('[data-dtp-preset]').forEach(btn => {
      btn.onclick = () => {
        const p = presets[Number(btn.dataset.dtpPreset)];
        if (!p) return;
        const val = formatDateTimePickerValue(p.y, p.m, p.d, p.useTime, p.hour, p.min);
        const cb = dtpState.onCommit;
        closeDateTimePicker();
        if (cb) cb(val);
      };
    });
    pop.querySelectorAll('[data-dtp-nav]').forEach(btn => {
      btn.onclick = () => {
        const act = btn.dataset.dtpNav;
        if (act === 'py') dtpState.viewY--;
        else if (act === 'ny') dtpState.viewY++;
        else if (act === 'pm') { dtpState.viewM--; if (dtpState.viewM < 1) { dtpState.viewM = 12; dtpState.viewY--; } }
        else if (act === 'nm') { dtpState.viewM++; if (dtpState.viewM > 12) { dtpState.viewM = 1; dtpState.viewY++; } }
        else if (act === 'today') { dtpState.viewY = todayY; dtpState.viewM = todayM; dtpState.selY = todayY; dtpState.selM = todayM; dtpState.selD = todayD; }
        renderDateTimePicker();
      };
    });
    pop.querySelectorAll('[data-dtp-date]').forEach(btn => {
      btn.onclick = () => {
        const [cy, cm, cd] = btn.dataset.dtpDate.split('-').map(Number);
        dtpState.selY = cy; dtpState.selM = cm; dtpState.selD = cd;
        dtpState.viewY = cy; dtpState.viewM = cm;
        renderDateTimePicker();
      };
    });
    const chk = pop.querySelector('#dtpUseTimeChk');
    if (chk) chk.onchange = () => { dtpState.useTime = Boolean(chk.checked); renderDateTimePicker(); };
    const hSel = pop.querySelector('#dtpHourSel');
    if (hSel) hSel.onchange = () => { dtpState.hour = Number(hSel.value) || 0; renderDateTimePicker(); };
    const mSel = pop.querySelector('#dtpMinSel');
    if (mSel) mSel.onchange = () => { dtpState.min = Number(mSel.value) || 0; renderDateTimePicker(); };
    pop.querySelectorAll('[data-dtp-tchip]').forEach(btn => {
      btn.onclick = () => {
        const tc = timeChips[Number(btn.dataset.dtpTchip)];
        if (!tc) return;
        dtpState.useTime = tc.useTime;
        if (tc.useTime) { dtpState.hour = tc.h; dtpState.min = tc.m; }
        renderDateTimePicker();
      };
    });
    pop.querySelector('#dtpClearAction').onclick = () => {
      const cb = dtpState.onCommit;
      closeDateTimePicker();
      if (cb) cb('');
    };
    pop.querySelector('#dtpCancelAction').onclick = () => closeDateTimePicker();
    pop.querySelector('#dtpConfirmAction').onclick = () => {
      const val = formatDateTimePickerValue(dtpState.selY, dtpState.selM, dtpState.selD, dtpState.useTime, dtpState.hour, dtpState.min);
      const cb = dtpState.onCommit;
      closeDateTimePicker();
      if (cb) cb(val);
    };
    positionDateTimePicker(pop, dtpState.anchorEl);
  }

  function openDateTimePicker(anchorEl, opts) {
    const pop = document.getElementById('dtPickerPop');
    if (!pop || !anchorEl) return;
    const key = String(opts?.key || '');
    if (pop.classList.contains('open') && key && dtpState.openKey === key) {
      closeDateTimePicker();
      return;
    }
    const parsed = parseDateTimePickerValue(opts?.value || '');
    dtpState.openKey = key;
    dtpState.anchorEl = anchorEl;
    dtpState.viewY = parsed.y;
    dtpState.viewM = parsed.m;
    dtpState.selY = parsed.y;
    dtpState.selM = parsed.m;
    dtpState.selD = parsed.d;
    dtpState.useTime = parsed.hasDate ? parsed.useTime : (opts?.defaultUseTime !== false);
    dtpState.hour = parsed.hasDate ? parsed.hour : (opts?.defaultHour ?? 23);
    dtpState.min = parsed.hasDate ? parsed.min : (opts?.defaultMin ?? 59);
    dtpState.title = opts?.title || '选择日期时间';
    dtpState.onCommit = typeof opts?.onCommit === 'function' ? opts.onCommit : null;
    renderDateTimePicker();
  }

  function openDateTimePickerForInput(inputEl) {
    if (!inputEl) return;
    const title = inputEl.dataset.dtpTitle || '选择日期时间';
    const isStart = inputEl.id === 'etStart';
    openDateTimePicker(inputEl.closest('.dtp-input-wrap') || inputEl, {
      key: 'inp:' + (inputEl.id || title),
      title,
      value: inputEl.value,
      defaultUseTime: true,
      defaultHour: isStart ? 9 : 23,
      defaultMin: isStart ? 0 : 59,
      onCommit: val => {
        inputEl.value = val;
        syncDateTimeInputWrap(inputEl);
        inputEl.dispatchEvent(new Event('input', { bubbles: true }));
      },
    });
  }

  function openQuickDuePicker(anchorEl, taskId) {
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    if (!t || !anchorEl) return;
    openDateTimePicker(anchorEl, {
      key: 'due:' + taskId,
      title: '快捷修改截止时间',
      value: t.due || '',
      defaultUseTime: true,
      defaultHour: 23,
      defaultMin: 59,
      onCommit: val => {
        if ((val || '') === (t.due || '')) return;
        saveInlineTaskPatch(taskId, { due: val });
      },
    });
  }

  // Double-click inline editing for Title, Description, and Local Notes
  document.addEventListener('dblclick', e => {
    const el = e.target.closest('[data-inline-edit]');
    if (!el || el.dataset.editing === '1') return;
    const field = el.dataset.inlineEdit;
    const taskId = el.dataset.inlineTask;
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    if (!t) return;
    closeInlinePop();
    el.dataset.editing = '1';

    if (field === 'title') {
      const origHTML = el.innerHTML;
      const inp = document.createElement('input');
      inp.type = 'text';
      inp.className = 'inline-title-input';
      inp.value = t.title || '';
      el.replaceWith(inp);
      inp.focus(); inp.select();
      let done = false;
      const restore = () => {
        el.dataset.editing = '0';
        el.innerHTML = origHTML;
        if (inp.isConnected) inp.replaceWith(el);
      };
      const finish = async save => {
        if (done) return;
        done = true;
        const val = inp.value.trim();
        if (save && val && val !== t.title) {
          inp.dataset.saving = '1';
          inp.disabled = true;
          const ok = await saveInlineTaskPatch(taskId, { title: val });
          if (!ok) restore();
          else if (inp.isConnected) renderFocus();
        } else {
          restore();
        }
      };
      inp.onkeydown = ev => {
        if (ev.isComposing || ev.keyCode === 229) return;
        if (ev.key === 'Enter') { ev.preventDefault(); finish(true); }
        else if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); finish(false); }
      };
      inp.onblur = () => finish(true);
      return;
    }

    if (field === 'description' || field === 'extraNotes') {
      const descFieldVal = (t.fields || []).find(f => f.k === '描述' || f.k === '说明')?.v || '';
      const origVal = field === 'description' ? (t.description || descFieldVal) : (t.extraNotes || '');
      const wrap = document.createElement('div');
      wrap.className = 'inline-kv-editor';
      wrap.innerHTML = `<textarea class="inline-kv-ta">${esc(origVal)}</textarea>
        <div class="inline-kv-bar">
          <span>Ctrl + Enter 保存 · Esc 取消</span>
          <div style="display:flex;gap:5px">
            <button type="button" class="btn" data-ikv-cancel="1" style="height:24px;padding:0 9px;font-size:11px">取消</button>
            <button type="button" class="btn primary" data-ikv-save="1" style="height:24px;padding:0 10px;font-size:11px">保存</button>
          </div>
        </div>`;
      el.innerHTML = '';
      el.classList.remove('is-empty-hint');
      el.appendChild(wrap);
      const ta = wrap.querySelector('textarea');
      ta.focus();
      ta.setSelectionRange(ta.value.length, ta.value.length);
      const cancel = () => { el.dataset.editing = '0'; renderFocus(); };
      const save = async () => {
        if (ta.dataset.saving === '1') return;
        const nextVal = ta.value;
        el.dataset.editing = '0';
        if (nextVal === origVal) { renderFocus(); return; }
        ta.dataset.saving = '1';
        ta.disabled = true;
        const ok = await saveInlineTaskPatch(taskId, field === 'description' ? { description: nextVal } : { extraNotes: nextVal });
        if (!ok || ta.isConnected) renderFocus();
      };
      wrap.querySelector('[data-ikv-cancel]').onclick = cancel;
      wrap.querySelector('[data-ikv-save]').onclick = save;
      ta.onkeydown = ev => {
        if (ev.isComposing || ev.keyCode === 229) return;
        if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter') { ev.preventDefault(); save(); }
        else if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); cancel(); }
      };
    }
  });

  // Close inline popover & context menu when outer containers scroll
  document.addEventListener('scroll', e => {
    if ($('#inlineEditPop')?.classList.contains('open') && !e.target?.closest?.('#inlineEditPop')) {
      closeInlinePop();
    }
    if ($('#taskCtxMenu')?.classList.contains('open') && !e.target?.closest?.('#taskCtxMenu')) {
      closeTaskCtxMenu();
    }
  }, true);

  // Source-Aware Close / Transition Status Modal Controller
  function pickSmartYunxiaoStatusId(t, statuses) {
    if (!statuses?.length) return '';
    const hay = `${t.srcLbl || ''} ${t.title || ''} ${(t.tags || []).join(' ')}`.toLowerCase();
    const isBug = hay.includes('缺陷') || hay.includes('bug') || statuses.some(s => s.name === '已修复');
    const prefs = isBug
      ? ['已修复', '待验证', '已解决', '开发完成', '已完成', '已关闭']
      : ['已完成', '开发完成', '待验收', '已解决', '已修复', '已关闭'];
    for (const want of prefs) {
      const hit = statuses.find(s => String(s.name || '').trim() === want);
      if (hit) return hit.id;
    }
    const fin = statuses.find(s => s.final);
    return fin ? fin.id : statuses[0].id;
  }

  function populateCloseStatusOptions(t, statuses) {
    const sel = $('#ctTargetStatus');
    if (!sel) return;
    const isYunxiao = t.source === 'yunxiao';
    const list = (statuses || []).length ? statuses : (isYunxiao ? [
      { id: '29', name: '已修复', final: true },
      { id: '100011', name: '开发完成', final: true },
      { id: '100014', name: '已完成', final: true },
      { id: '31', name: '暂不修复', final: true },
      { id: 'c54528171a62883a109da85d19', name: '无需修复', final: true },
      { id: 'a3b8a981c6846aaba83c05fb', name: '无法重现', final: true },
      { id: '141230', name: '已取消', final: true },
    ] : [
      { id: 'completed', name: '已完成' },
      { id: 'abandoned', name: '已放弃' },
    ]);
    const defaultId = isYunxiao ? pickSmartYunxiaoStatusId(t, list) : 'completed';
    sel.innerHTML = list.map(s => {
      const label = isYunxiao
        ? `${s.name}${s.name === '已修复' ? '（缺陷推荐）' : ''}`
        : (s.id === 'completed' ? '已完成（打勾完成）' : s.name);
      return `<option value="${esc(s.id)}" data-st-name="${esc(s.name)}" ${s.id === defaultId ? 'selected' : ''}>${esc(label)}</option>`;
    }).join('');
  }

  function syncCloseModalConfirmLabel(t) {
    const syncOn = $('#ctRemoteWrap')?.style.display !== 'none' && Boolean($('#ctSyncRemote')?.checked);
    const stWrap = $('#ctStatusWrap');
    const isBatch = Array.isArray(t?.subtasks) && t.subtasks.length > 0;
    const isYunxiao = !isBatch && t?.source === 'yunxiao';
    const hasDida = !isBatch && (t?.source === 'dida365' || (t?.source === 'dingtalk_dida' && Boolean(t?.sourceProjectId)));
    const hasBatchStatusOpts = Boolean($('#ctTargetStatus')?.options?.length) && $('#ctStatusWrap')?.dataset.batchAllowed === '1';
    if (stWrap) stWrap.style.display = (syncOn && (isYunxiao || hasDida || hasBatchStatusOpts)) ? 'flex' : 'none';
    const btn = $('#confirmCloseTask');
    if (btn) {
      btn.textContent = isYunxiao
        ? (syncOn ? '确认流转并完结' : '仅本地标记完成')
        : (syncOn ? '确认同步完成' : '确认完成');
    }
  }

  $('#ctSyncRemote')?.addEventListener('change', () => {
    const t = (ui.snap?.tasks || []).find(x => x.id === ui.closeTaskId);
    syncCloseModalConfirmLabel(t);
  });

  function updateBatchSubsConfirmHint() {
    const wrap = $('#ctBatchSubsWrap');
    if (!wrap || wrap.style.display === 'none') return;
    const all = [...($('#ctBatchSubsList')?.querySelectorAll('input[data-ct-sub-id]') || [])];
    const checked = all.filter(cb => cb.checked).length;
    const lbl = $('#ctBatchSubsLbl');
    if (lbl) lbl.textContent = `勾选已完成的子项（已选 ${checked}/${all.length}，未勾选将退回「待派发」）`;
  }

  function openCloseTaskModal(t, opts = {}) {
    if (!t) return;
    const seq = ++ui.closeTaskSeq;
    ui.closeTaskId = t.id;
    ui.closeTaskMode = opts.mode === 'accept' ? 'accept' : 'close';
    $('#ctNote').value = typeof opts.note === 'string' ? opts.note : '';
    const isBatch = Array.isArray(t.subtasks) && t.subtasks.length > 0;
    const isYunxiao = t.source === 'yunxiao';
    const isDidaBacked = t.source === 'dida365' || (t.source === 'dingtalk_dida' && Boolean(t.sourceProjectId));
    const isPureDingTalk = t.source === 'dingtalk_dida' && !t.sourceProjectId;
    const resolveSubInfo = sub => {
      const sid = String(sub?.id || sub?.taskId || '').trim();
      const real = (ui.snap?.tasks || []).find(x => x.id === sid);
      const srcLbl = String(sub?.srcLbl || real?.srcLbl || '');
      let src = real?.source || sub?.source || '';
      if (!src) {
        if (srcLbl.includes('云效')) src = 'yunxiao';
        else if (srcLbl.includes('钉钉')) src = 'dingtalk_dida';
        else if (srcLbl.includes('滴答')) src = 'dida365';
        else src = 'local';
      }
      const hasRemote = src === 'yunxiao'
        || src === 'dida365'
        || (src === 'dingtalk_dida' && Boolean(real?.sourceProjectId));
      return { id: sid, title: sub?.title || real?.title || sid, src, srcLbl, hasRemote, isHost: Boolean(sub?.isHost || sid === t.id) };
    };
    const subInfos = isBatch ? t.subtasks.map(resolveSubInfo).filter(x => x.id) : [];
    const batchHasRemote = isBatch && subInfos.some(s => s.hasRemote);
    const batchHasDingTalk = isBatch && subInfos.some(s => s.src === 'dingtalk_dida');

    const subsWrap = $('#ctBatchSubsWrap');
    const subsList = $('#ctBatchSubsList');
    if (subsWrap && subsList) {
      if (isBatch) {
        subsWrap.style.display = 'flex';
        const srcBadge = s => {
          if (s === 'yunxiao') return '<span class="ct-batch-sub-src is-yx">云效</span>';
          if (s === 'dida365') return '<span class="ct-batch-sub-src is-dida">滴答</span>';
          if (s === 'dingtalk_dida') return '<span class="ct-batch-sub-src is-dt">钉钉</span>';
          return '<span class="ct-batch-sub-src">本地</span>';
        };
        subsList.innerHTML = subInfos.map((sub, idx) => `
          <label class="ct-batch-sub-item"${sub.isHost ? ' title="主任务承载当前会话，随本次完结一并勾选"' : ''}>
            <input type="checkbox" data-ct-sub-id="${esc(sub.id)}" checked ${sub.isHost ? 'disabled' : ''} />
            ${srcBadge(sub.src)}
            ${sub.isHost ? '<span class="ct-batch-sub-host">主任务</span>' : ''}
            <span class="ct-batch-sub-title">${idx + 1}. ${esc(sub.title)}</span>
          </label>`).join('');
        subsList.onchange = () => updateBatchSubsConfirmHint();
        updateBatchSubsConfirmHint();
      } else {
        subsWrap.style.display = 'none';
        subsList.innerHTML = '';
      }
    }

    $('#ctTitle').textContent = isBatch
      ? (ui.closeTaskMode === 'accept' ? `验收批处理任务（含 ${t.subtasks.length} 个子项）` : `完成批处理任务（含 ${t.subtasks.length} 个子项）`)
      : isYunxiao
        ? '流转云效状态 / 完结任务'
        : isDidaBacked
          ? '完成滴答清单任务'
          : isPureDingTalk
            ? '完结钉钉消息任务'
            : '完成本地任务';
    $('#ctSubtitle').textContent = isBatch
      ? '默认全选所有子项跟随完成；如有尚未做完的附加子项可取消勾选，取消勾选的子项将自动退回「待派发」'
      : isYunxiao
        ? `选择云效目标工作流状态（${t.srcLbl || '云效'} · 当前：${formatSourceStatus(t.sourceStatus, t)}），可附带处理说明`
        : isDidaBacked
          ? `直接完结并可同步更新滴答清单（${t.srcLbl}）状态`
          : isPureDingTalk
            ? '将此钉钉直收任务标记为已完结，并可顺手回复原钉钉会话'
            : '将此本地任务直接标记为已完成';

    $('#ctRemoteWrap').style.display = (isYunxiao || isDidaBacked || batchHasRemote) ? 'flex' : 'none';
    $('#ctSyncRemote').checked = (typeof opts.writeback === 'boolean') ? opts.writeback : (isYunxiao || isDidaBacked || batchHasRemote);
    $('#ctSyncRemoteLbl').textContent = isBatch
      ? '同步完结已勾选子项的远端状态（滴答清单 / 云效）'
      : isYunxiao
        ? '同步流转云效工作项状态并追加评论'
        : '同步更新滴答清单任务状态';
    $('#ctDingTalkReplyWrap').style.display = (t.source === 'dingtalk_dida' || batchHasDingTalk) ? 'flex' : 'none';
    if ($('#ctOpenDtReply')) $('#ctOpenDtReply').checked = false;

    const hintEl = $('#ctStatusHint');
    const stWrapEl = $('#ctStatusWrap');
    if (stWrapEl) stWrapEl.dataset.batchAllowed = '0';
    const remoteSubs = isBatch ? subInfos.filter(s => s.hasRemote) : [];
    const batchYunxiaoSubs = remoteSubs.filter(s => s.src === 'yunxiao');
    const batchDidaSubs = remoteSubs.filter(s => s.src === 'dida365' || s.src === 'dingtalk_dida');
    const batchAllDida = remoteSubs.length > 0 && batchYunxiaoSubs.length === 0 && batchDidaSubs.length > 0;
    if ((!isBatch && isYunxiao) || (isBatch && batchYunxiaoSubs.length === 1 && batchDidaSubs.length === 0 && isYunxiao)) {
      const cached = ui.taskMetaCache[t.id];
      populateCloseStatusOptions(t, cached?.statuses || []);
      if (isBatch && stWrapEl) stWrapEl.dataset.batchAllowed = '1';
      if (hintEl) hintEl.textContent = cached?.statuses?.length ? `共 ${cached.statuses.length} 个工作流状态` : '正在拉取项目工作流...';
      if (!cached?.statuses?.length) {
        callBackend('fetchTaskMeta', { taskId: t.id }).then(meta => {
          if (meta) ui.taskMetaCache[t.id] = meta;
          if (seq !== ui.closeTaskSeq || ui.closeTaskId !== t.id || !$('#closeTaskModal')?.classList.contains('open')) return;
          if (meta?.statuses?.length) {
            populateCloseStatusOptions(t, meta.statuses);
            if (hintEl) hintEl.textContent = `共 ${meta.statuses.length} 个工作流状态`;
          } else if (hintEl) {
            hintEl.textContent = '默认工作流选项';
          }
        }).catch(() => {
          if (seq === ui.closeTaskSeq && hintEl) hintEl.textContent = '默认工作流选项';
        });
      }
    } else if (isBatch && batchYunxiaoSubs.length > 0) {
      const sel = $('#ctTargetStatus');
      const fallbackBatchStatuses = [
        { id: '29', name: '已修复' },
        { id: '100011', name: '开发完成' },
        { id: '100014', name: '已完成' },
        { id: '31', name: '暂不修复' },
      ];
      const renderBatchYxStatuses = statusList => {
        if (!sel) return;
        const prevVal = sel.value;
        const seenName = new Set();
        const uniq = [];
        for (const s of statusList || []) {
          const nm = String(s?.name || '').trim();
          const sid = String(s?.id || '').trim();
          if (!nm || !sid || seenName.has(nm)) continue;
          seenName.add(nm);
          uniq.push({ id: sid, name: nm });
        }
        const rows = [
          { id: '', name: '', label: '按各云效工作项智能默认（缺陷→已修复 / 任务→已完成）' },
          ...uniq.map(s => ({ id: s.id, name: s.name, label: `统一流转：${s.name}` })),
        ];
        sel.innerHTML = rows.map((r, idx) => `<option value="${esc(r.id)}" data-st-name="${esc(r.name)}" ${idx === 0 ? 'selected' : ''}>${esc(r.label)}</option>`).join('');
        if (prevVal && rows.some(r => r.id === prevVal)) sel.value = prevVal;
      };
      // Dedupe representative Yunxiao subtasks by project + category so we fetch all distinct workflows cleanly.
      const repSubs = [];
      const seenKey = new Set();
      for (const s of batchYunxiaoSubs) {
        const real = (ui.snap?.tasks || []).find(x => x.id === s.id);
        const key = `${real?.sourceProject || ''}|${real?.sourceCategory || real?.srcLbl || ''}`;
        if (!seenKey.has(key)) {
          seenKey.add(key);
          repSubs.push(s.id);
          if (repSubs.length >= 4) break;
        }
      }
      const collectCached = () => {
        const merged = [];
        for (const sid of repSubs) {
          const m = ui.taskMetaCache[sid];
          if (Array.isArray(m?.statuses) && m.statuses.length) merged.push(...m.statuses);
        }
        return merged;
      };
      const initialStatuses = collectCached();
      renderBatchYxStatuses(initialStatuses.length ? initialStatuses : fallbackBatchStatuses);
      if (stWrapEl) stWrapEl.dataset.batchAllowed = '1';
      const mixHint = batchDidaSubs.length > 0 ? '（滴答/钉钉子项同步完结）' : '';
      if (hintEl) {
        hintEl.textContent = initialStatuses.length
          ? `已加载 ${new Set(initialStatuses.map(s => s.name)).size} 个云效工作流状态${mixHint}`
          : `正在拉取云效工作流全部状态…${mixHint}`;
      }
      const uncachedReps = repSubs.filter(sid => !(ui.taskMetaCache[sid]?.statuses?.length));
      if (uncachedReps.length) {
        Promise.all(uncachedReps.map(sid => callBackend('fetchTaskMeta', { taskId: sid }).then(meta => {
          if (meta) ui.taskMetaCache[sid] = meta;
        }).catch(() => {}))).then(() => {
          if (seq !== ui.closeTaskSeq || ui.closeTaskId !== t.id || !$('#closeTaskModal')?.classList.contains('open')) return;
          const fetched = collectCached();
          if (fetched.length) {
            renderBatchYxStatuses(fetched);
            if (hintEl) hintEl.textContent = `共 ${new Set(fetched.map(s => s.name)).size} 个云效工作流状态可选${mixHint}`;
          } else if (hintEl) {
            hintEl.textContent = `已勾选的云效子项将按所选规则同步流转${mixHint}`;
          }
        });
      }
    } else if ((!isBatch && isDidaBacked) || (isBatch && batchAllDida)) {
      populateCloseStatusOptions(t, [{ id: 'completed', name: '已完成' }, { id: 'abandoned', name: '已放弃' }]);
      if (isBatch && stWrapEl) stWrapEl.dataset.batchAllowed = '1';
      if (hintEl) hintEl.textContent = isBatch ? '已勾选的滴答子项将同步跟随此状态' : '支持完成或放弃';
    } else {
      if ($('#ctTargetStatus')) $('#ctTargetStatus').innerHTML = '';
      if (stWrapEl) stWrapEl.style.display = 'none';
    }
    syncCloseModalConfirmLabel(t);
    openModalLayer($('#closeTaskModal'));
    setTimeout(() => $('#ctNote')?.focus(), 40);
  }

  // Left Sidebar Right-Click Context Menu (#taskCtxMenu) with Quick Status Switching & Multi-Select Batch Actions
  function closeTaskCtxMenu() {
    const m = $('#taskCtxMenu');
    if (!m) return;
    m.classList.remove('open');
    m.setAttribute('aria-hidden', 'true');
    ui.ctxMenuTaskId = '';
    ui.ctxMenuBatchIds = [];
  }

  function positionTaskCtxMenu(m, x, y) {
    m.classList.add('open');
    m.setAttribute('aria-hidden', 'false');
    const mw = m.offsetWidth || 244;
    const mh = m.offsetHeight || 260;
    const left = Math.max(8, Math.min(window.innerWidth - mw - 8, x));
    const top = Math.max(8, Math.min(window.innerHeight - mh - 8, y));
    m.style.left = left + 'px';
    m.style.top = top + 'px';
  }

  function renderTaskCtxStatusChips(t, meta) {
    const curStLbl = formatSourceStatus(t.sourceStatus, t);
    let opts = [];
    if (t.source === 'yunxiao') {
      opts = (meta?.statuses || []).map(s => ({ id: s.id, name: s.name }));
    } else if (t.source === 'dida365' || (t.source === 'dingtalk_dida' && t.sourceProjectId)) {
      opts = [{ id: 'undone', name: '未完成' }, { id: 'completed', name: '已完成' }, { id: 'abandoned', name: '已放弃' }];
    } else {
      opts = [{ id: 'inbox', name: '待派发' }, { id: 'done', name: '已完成' }, { id: 'cancelled', name: '已中止' }];
    }
    if (!opts.length && t.source === 'yunxiao') {
      return `<div style="padding:3px 8px 6px;font-size:11px;color:var(--text-3)">正在加载云效工作流状态...</div>`;
    }
    return `<div class="ctx-status-grid">${opts.map(o => {
      const active = o.id === t.sourceStatusId || o.id === t.sourceStatus || o.name === t.sourceStatus || o.name === curStLbl
        || (t.source === 'local' && ((o.id === 'inbox' && t.st === 'inbox') || (o.id === 'done' && t.st === 'done') || (o.id === 'cancelled' && t.st === 'cancelled')));
      return `<button type="button" class="ctx-st-chip ${active ? 'active' : ''}" data-ctx-st-id="${esc(o.id)}" data-ctx-st-name="${esc(o.name)}">${active ? '✓ ' : ''}${esc(o.name)}</button>`;
    }).join('')}</div>`;
  }

  function openTaskCtxMenu(taskId, x, y, forceSingle) {
    const m = $('#taskCtxMenu');
    const t = (ui.snap?.tasks || []).find(k => k.id === taskId);
    if (!m || !t) return;
    closeFloatingPopovers();
    const seq = ++ui.ctxMenuSeq;
    ui.ctxMenuTaskId = taskId;

    // Multi-select batch context menu when >=2 inbox tasks are checked and right-click hits one of them
    if (!forceSingle && ui.batchChecked.length >= 2 && ui.batchChecked.includes(taskId)) {
      const batchTasks = ui.batchChecked.map(id => (ui.snap?.tasks || []).find(k => k.id === id)).filter(Boolean);
      const batchIds = batchTasks.map(k => k.id);
      if (batchIds.length >= 2) {
        ui.ctxMenuBatchIds = batchIds;
        ui._lastCtxX = x; ui._lastCtxY = y;
        const allYunxiao = batchTasks.every(k => k.source === 'yunxiao');
        const allDida = batchTasks.every(k => k.source === 'dida365' || (k.source === 'dingtalk_dida' && Boolean(k.sourceProjectId)));
        const remoteBatchBtns = allYunxiao ? `
          <div class="ctx-sec-lbl"><span>同步流转云效状态</span><small>批量双向</small></div>
          <button type="button" class="ctx-item" data-ctx-batch-sync="29|已修复"><span>批量流转 → 已修复（同步云效）</span></button>
          <button type="button" class="ctx-item" data-ctx-batch-sync="100014|已完成"><span>批量流转 → 已完成（同步云效）</span></button>
          <button type="button" class="ctx-item" data-ctx-batch-sync="31|暂不修复"><span>批量流转 → 暂不修复（同步云效）</span></button>
          <div class="ctx-sep"></div>` : allDida ? `
          <div class="ctx-sec-lbl"><span>同步更新滴答状态</span><small>批量双向</small></div>
          <button type="button" class="ctx-item" data-ctx-batch-sync="completed|已完成"><span>批量完成并同步滴答</span></button>
          <button type="button" class="ctx-item" data-ctx-batch-sync="abandoned|已放弃"><span>批量放弃并同步滴答</span></button>
          <div class="ctx-sep"></div>` : '';
        const appendTargets = (ui.snap?.tasks || []).filter(k => isAppendableTask(k) && !batchIds.includes(k.id)).slice(0, 4);
        const appendBatchSection = appendTargets.length ? `
          <div class="ctx-sec-lbl"><span>追加到进行中会话</span><small>合入同一执行</small></div>
          ${appendTargets.map(at => `<button type="button" class="ctx-item" data-ctx-append-batch="${esc(at.id)}"><span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">→ ${esc(at.title)}</span><small>${esc(at.bayName || ST_LBL[at.st] || at.st)}</small></button>`).join('')}
          <div class="ctx-sep"></div>` : '';
        m.innerHTML = `
          <div class="ctx-hd">
            <div class="ctx-hd-title">已选中 ${batchIds.length} 项待派发任务</div>
            <div class="ctx-hd-sub"><span>批量操作</span><span>支持 Shift 连选 / Ctrl 多选</span></div>
          </div>
          <button type="button" class="ctx-item" data-ctx-batch="dispatch"><span>批量派发 ${batchIds.length} 项至智能体…</span></button>
          <button type="button" class="ctx-item" data-ctx-batch="due"><span>批量修改截止时间…</span></button>
          <button type="button" class="ctx-item" data-ctx-batch="prio"><span>批量设置优先级…</span></button>
          ${appendBatchSection}
          ${remoteBatchBtns}
          <button type="button" class="ctx-item" data-ctx-batch="done"><span>批量标记已完成（仅本地）</span></button>
          <button type="button" class="ctx-item" data-ctx-batch="archive"><span>批量归档收起</span></button>
          <div class="ctx-sep"></div>
          <button type="button" class="ctx-item" data-ctx-batch="single"><span>单独操作当前任务…</span></button>
          <button type="button" class="ctx-item" data-ctx-batch="clear"><span>取消全选</span></button>`;
        positionTaskCtxMenu(m, x, y);
        return;
      }
    }

    const isArchived = t.st === 'archived';
    const canDispatch = t.st === 'inbox' || t.st === 'paused' || t.st === 'failed' || t.st === 'cancelled';
    const canResetToInbox = !isArchived && t.st !== 'inbox' && t.st !== 'queued';
    const isRunning = t.st === 'running' || t.st === 'needs_me' || t.st === 'paused';
    const isQueued = t.st === 'queued';
    const canArchive = !isArchived && !isRunning && !isQueued && !(t.st === 'done' && (t.writebackStatus === 'pending' || t.writebackStatus === 'failed'));
    const canClose = t.st !== 'done' && !isArchived;
    const cachedMeta = ui.taskMetaCache[taskId] || null;
    const syncHint = t.source === 'local' || (t.source === 'dingtalk_dida' && !t.sourceProjectId) ? '本地' : '双向同步';
    const appendTargetsSingle = t.st === 'inbox'
      ? (ui.snap?.tasks || []).filter(k => isAppendableTask(k) && k.id !== taskId).slice(0, 4)
      : [];
    const appendSingleSection = appendTargetsSingle.length ? `
      <div class="ctx-sec-lbl"><span>追加到进行中会话</span><small>合入执行</small></div>
      ${appendTargetsSingle.map(at => `<button type="button" class="ctx-item" data-ctx-append-single="${esc(at.id)}"><span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">→ ${esc(at.title)}</span><small>${esc(at.bayName || ST_LBL[at.st] || at.st)}</small></button>`).join('')}
      <div class="ctx-sep"></div>` : '';

    m.innerHTML = `
      <div class="ctx-hd">
        <div class="ctx-hd-title" title="${esc(t.title)}">${esc(t.title)}</div>
        <div class="ctx-hd-sub"><span>${esc(t.srcLbl || '本地任务')}</span><span>当前：${esc(isArchived ? '已归档' : formatSourceStatus(t.sourceStatus, t))}</span></div>
      </div>
      ${isArchived ? `
        <button type="button" class="ctx-item" data-ctx-act="unarchive-inbox"><span>恢复到待派发</span></button>
        <button type="button" class="ctx-item" data-ctx-act="unarchive-done"><span>移回已完成列表</span></button>
        <div class="ctx-sep"></div>
      ` : `
        <div class="ctx-sec-lbl"><span>更改任务状态</span><small>${syncHint}</small></div>
        <div id="ctxStatusHost">${renderTaskCtxStatusChips(t, cachedMeta)}</div>
        <div class="ctx-sep"></div>
        <button type="button" class="ctx-item" data-ctx-act="pin"><span>${t.pinned ? '取消置顶' : '置顶到最前'}</span><small>★</small></button>
        ${t.st === 'inbox' ? `<button type="button" class="ctx-item" data-ctx-act="quick-run"><span>一键按默认配置直跑</span><small>▶</small></button>` : ''}
        ${canDispatch ? `<button type="button" class="ctx-item" data-ctx-act="dispatch"><span>${t.st === 'inbox' ? '派发给智能体…' : '立即换工位重跑…'}</span></button>` : ''}
        ${appendSingleSection}
        ${isAppendableTask(t) ? `<button type="button" class="ctx-item" data-ctx-act="append-here"><span>追加待办到此会话…</span><small>＋</small></button>` : ''}
        ${canResetToInbox ? `<button type="button" class="ctx-item" data-ctx-act="reset-inbox"><span>重新派发（退回待派发）</span><small>↺</small></button>` : ''}
        ${canClose ? `<button type="button" class="ctx-item" data-ctx-act="close"><span>${t.source === 'yunxiao' ? '流转状态并写备注…' : '完结任务并写备注…'}</span></button>` : ''}
        <button type="button" class="ctx-item" data-ctx-act="dt-reply"><span>回复钉钉…</span></button>
        <button type="button" class="ctx-item" data-ctx-act="edit"><span>编辑任务属性…</span></button>
        ${isQueued ? `<button type="button" class="ctx-item" data-ctx-act="withdraw"><span>撤回排队</span></button>` : ''}
        ${isRunning ? `<button type="button" class="ctx-item danger" data-ctx-act="abort"><span>中止执行并释放槽位</span></button>` : ''}
        ${canArchive ? `<button type="button" class="ctx-item" data-ctx-act="archive"><span>归档收起</span></button>` : ''}
        <div class="ctx-sep"></div>
      `}
      ${t.sourceUrl ? `<button type="button" class="ctx-item" data-ctx-act="open-url"><span>在原平台打开</span><small>↗</small></button>` : ''}
      <button type="button" class="ctx-item" data-ctx-act="copy-title"><span>复制任务标题</span></button>`;

    positionTaskCtxMenu(m, x, y);

    if (!isArchived && t.source === 'yunxiao' && !cachedMeta?.statuses?.length) {
      callBackend('fetchTaskMeta', { taskId }).then(meta => {
        if (meta) ui.taskMetaCache[taskId] = meta;
        if (seq !== ui.ctxMenuSeq || ui.ctxMenuTaskId !== taskId || !m.classList.contains('open')) return;
        const host = $('#ctxStatusHost');
        if (host) {
          host.innerHTML = renderTaskCtxStatusChips(t, meta || { statuses: [
            { id: '100005', name: '待处理' }, { id: '100010', name: '处理中' },
            { id: '29', name: '已修复' }, { id: '100011', name: '开发完成' },
            { id: '100014', name: '已完成' }, { id: '31', name: '暂不修复' },
          ] });
          positionTaskCtxMenu(m, x, y);
        }
      }).catch(() => {
        if (seq !== ui.ctxMenuSeq || ui.ctxMenuTaskId !== taskId || !m.classList.contains('open')) return;
        const host = $('#ctxStatusHost');
        if (host) {
          host.innerHTML = renderTaskCtxStatusChips(t, { statuses: [
            { id: '100005', name: '待处理' }, { id: '100010', name: '处理中' },
            { id: '29', name: '已修复' }, { id: '100011', name: '开发完成' },
            { id: '100014', name: '已完成' }, { id: '31', name: '暂不修复' },
          ] });
          positionTaskCtxMenu(m, x, y);
        }
      });
    }
  }

  $('#sbScroll')?.addEventListener('contextmenu', e => {
    const row = e.target.closest('.row-item[data-select]');
    if (!row) return;
    e.preventDefault();
    e.stopPropagation();
    openTaskCtxMenu(row.dataset.select, e.clientX, e.clientY);
  });

  $('#taskCtxMenu')?.addEventListener('click', async e => {
    const appendBatchBtn = e.target.closest('[data-ctx-append-batch]');
    if (appendBatchBtn) {
      const targetId = appendBatchBtn.dataset.ctxAppendBatch;
      const ids = [...(ui.ctxMenuBatchIds || [])];
      closeTaskCtxMenu();
      if (targetId && ids.length) openAppendSubtasksModal(targetId, ids);
      return;
    }
    const appendSingleBtn = e.target.closest('[data-ctx-append-single]');
    if (appendSingleBtn) {
      const targetId = appendSingleBtn.dataset.ctxAppendSingle;
      const srcId = ui.ctxMenuTaskId;
      closeTaskCtxMenu();
      if (targetId && srcId) openAppendSubtasksModal(targetId, [srcId]);
      return;
    }
    const batchSyncBtn = e.target.closest('[data-ctx-batch-sync]');
    if (batchSyncBtn) {
      const [statusId, statusName] = String(batchSyncBtn.dataset.ctxBatchSync || '').split('|');
      const ids = [...(ui.ctxMenuBatchIds || [])];
      closeTaskCtxMenu();
      if (!ids.length) return;
      await runGuardedAction('ctxBatch', null, async () => {
        toast(`正在批量流转 ${ids.length} 项任务为「${statusName}」...`);
        try {
          const res = await callBackend('batchTransitionTasks', { taskIds: ids, statusId, statusName, syncRemote: true, note: '' });
          ui.batchChecked = ui.batchChecked.filter(id => !ids.includes(id));
          if (res?.snapshot) setSnapshot(res.snapshot); else renderSidebar();
          const errCnt = Array.isArray(res?.errors) ? res.errors.length : 0;
          toast(errCnt ? `批量流转完成：成功 ${res.succeeded}，失败 ${errCnt}` : `已同步流转 ${res.succeeded} 项任务 →「${statusName}」`);
        } catch (err) { toast('批量同步流转失败：' + (err?.message || err)); }
      });
      return;
    }
    const batchBtn = e.target.closest('[data-ctx-batch]');
    if (batchBtn) {
      const act = batchBtn.dataset.ctxBatch;
      const ids = [...(ui.ctxMenuBatchIds || [])];
      const curTid = ui.ctxMenuTaskId;
      const lx = ui._lastCtxX || 120, ly = ui._lastCtxY || 120;
      closeTaskCtxMenu();
      if (act === 'single' && curTid) {
        openTaskCtxMenu(curTid, lx, ly, true);
        return;
      }
      if (act === 'clear') {
        ui.batchChecked = [];
        renderSidebar();
        return;
      }
      if (act === 'dispatch' && ids.length) {
        openDispatchModal(ids, '', 'merge');
        return;
      }
      if (act === 'due' && ids.length) {
        openBatchDuePicker(makeVirtualAnchor(lx, ly), ids);
        return;
      }
      if (act === 'prio' && ids.length) {
        openBatchPrioPopover(makeVirtualAnchor(lx, ly), ids);
        return;
      }
      if (act === 'done' && ids.length) {
        await runGuardedAction('ctxBatch', null, async () => {
          try {
            const res = await callBackend('batchTransitionTasks', { taskIds: ids, statusId: '', statusName: '', syncRemote: false, note: '' });
            ui.batchChecked = ui.batchChecked.filter(id => !ids.includes(id));
            if (res?.snapshot) setSnapshot(res.snapshot); else renderSidebar();
            toast(`已批量标记完成 ${res?.succeeded || 0} / ${ids.length} 项任务`);
          } catch (err) { toast('批量完结失败：' + (err?.message || err)); }
        });
        return;
      }
      if (act === 'archive' && ids.length) {
        await runGuardedAction('ctxBatch', null, async () => {
          const archivedPrev = [];
          let lastSnap = null;
          for (const bid of ids) {
            const prevT = (ui.snap?.tasks || []).find(x => x.id === bid);
            const prevSt = prevT?.st === 'done' ? 'done' : 'inbox';
            try {
              const snap = await callBackend('archiveTask', { taskId: bid });
              if (snap) lastSnap = snap;
              archivedPrev.push({ id: bid, prevSt });
            } catch {}
          }
          ui.batchChecked = ui.batchChecked.filter(id => !ids.includes(id));
          if (lastSnap) setSnapshot(lastSnap); else renderSidebar();
          toast(`已批量归档 ${archivedPrev.length} / ${ids.length} 项任务`, archivedPrev.length ? {
            onUndo: async () => {
              let undoSnap = null;
              for (const item of archivedPrev) {
                try {
                  const s = await callBackend('unarchiveTask', { taskId: item.id, targetStatus: item.prevSt });
                  if (s) undoSnap = s;
                } catch {}
              }
              if (undoSnap) setSnapshot(undoSnap);
              toast(`已撤销 ${archivedPrev.length} 项任务的批量归档`);
            }
          } : undefined);
        });
        return;
      }
      return;
    }

    const tid = ui.ctxMenuTaskId;
    if (!tid) return;
    const stBtn = e.target.closest('[data-ctx-st-id]');
    if (stBtn) {
      const sid = stBtn.dataset.ctxStId;
      const sname = stBtn.dataset.ctxStName;
      const tCur = (ui.snap?.tasks || []).find(x => x.id === tid);
      closeTaskCtxMenu();
      if (tCur && Array.isArray(tCur.subtasks) && tCur.subtasks.length > 0 && isTerminalStatusOption(sid, sname)) {
        openCloseTaskModal(tCur);
        return;
      }
      await saveInlineTaskPatch(tid, { statusId: sid, statusName: sname });
      return;
    }
    const actBtn = e.target.closest('[data-ctx-act]');
    if (!actBtn) return;
    const act = actBtn.dataset.ctxAct;
    const t = (ui.snap?.tasks || []).find(x => x.id === tid);
    closeTaskCtxMenu();
    if (!t) return;
    if (act === 'pin') {
      await runGuardedAction('pin:' + tid, null, async () => {
        try {
          const res = await callBackend('togglePinTask', { taskId: tid });
          if (res?.snapshot) setSnapshot(res.snapshot);
          const nowPinned = Boolean(res?.pinned);
          toast(nowPinned ? '已置顶到顶部' : '已取消置顶', {
            onUndo: async () => {
              const r2 = await callBackend('togglePinTask', { taskId: tid });
              if (r2?.snapshot) setSnapshot(r2.snapshot);
              toast(r2?.pinned ? '已恢复置顶' : '已撤销置顶');
            }
          });
        } catch (err) { toast('置顶失败：' + (err?.message || err)); }
      });
    } else if (act === 'quick-run') {
      await quickDispatchWithDefaults(tid);
    } else if (act === 'dispatch') {
      openDispatchModal([tid], t.bay || '');
    } else if (act === 'append-here') {
      openAppendSubtasksModal(tid, []);
    } else if (act === 'reset-inbox') {
      await runGuardedAction('lifecycle:' + tid, null, async () => {
        try {
          const snap = await callBackend('resetTaskToInbox', { taskId: tid });
          delete ui.streamViewByTask[tid];
          delete ui.matrixViewByTask[tid];
          delete ui.reviewDrawerPref[tid];
          setSnapshot(snap);
          toast('已退回待派发并关闭关联会话，可重新派发');
        } catch (err) {
          toast('退回待派发失败：' + (err?.message || err));
        }
      });
    } else if (act === 'close') {
      openCloseTaskModal(t);
    } else if (act === 'dt-reply') {
      openDingTalkReplyModal(tid);
    } else if (act === 'edit') {
      openEditTaskModal(tid);
    } else if (act === 'withdraw') {
      await runGuardedAction('lifecycle:' + tid, null, async () => {
        try { delete ui.drafts['livecfg:' + tid]; setSnapshot(await callBackend('withdrawQueued', { taskId: tid })); toast('已撤回至待派发'); }
        catch (err) { toast('撤回失败：' + (err?.message || err)); }
      });
    } else if (act === 'abort') {
      await runGuardedAction('lifecycle:' + tid, null, async () => {
        try { setSnapshot(await callBackend('abortTask', { taskId: tid })); toast('已中止任务并释放槽位'); }
        catch (err) { toast('中止失败：' + (err?.message || err)); }
      });
    } else if (act === 'archive') {
      const prevSt = t.st === 'done' ? 'done' : 'inbox';
      await runGuardedAction('lifecycle:' + tid, null, async () => {
        try {
          setSnapshot(await callBackend('archiveTask', { taskId: tid }));
          toast('已归档收起', {
            onUndo: async () => {
              setSnapshot(await callBackend('unarchiveTask', { taskId: tid, targetStatus: prevSt }));
              toast('已撤销归档');
            }
          });
        } catch (err) { toast(err?.message || String(err)); }
      });
    } else if (act === 'unarchive-inbox') {
      await runGuardedAction('unarchive:' + tid, null, async () => {
        try { setSnapshot(await callBackend('unarchiveTask', { taskId: tid, targetStatus: 'inbox' })); toast('已恢复到待派发'); }
        catch (err) { toast('恢复失败：' + (err?.message || err)); }
      });
    } else if (act === 'unarchive-done') {
      await runGuardedAction('unarchive:' + tid, null, async () => {
        try { setSnapshot(await callBackend('unarchiveTask', { taskId: tid, targetStatus: 'done' })); toast('已移回已完成列表'); }
        catch (err) { toast('恢复失败：' + (err?.message || err)); }
      });
    } else if (act === 'open-url' && t.sourceUrl) {
      callBackend('openExternalURL', { url: t.sourceUrl }).catch(err => toast('打开失败：' + (err?.message || err)));
    } else if (act === 'copy-title') {
      callBackend('copyText', { text: t.title }).catch(() => navigator.clipboard?.writeText(t.title));
      toast('已复制任务标题');
    }
  });

  // Matrix Link Hover Sync (deduped) & Scroll/Resize Recalculation
  let lastMatrixHotTid = '';
  function setMatrixHotTid(tid) {
    if (tid === lastMatrixHotTid) return;
    lastMatrixHotTid = tid;
    document.querySelectorAll('#matrixLinksSvg .ml-link-g').forEach(g => g.classList.toggle('is-hot', Boolean(tid && g.dataset.linkTask === tid)));
    document.querySelectorAll('#mainStage .m-pane[data-zoom]').forEach(p => p.classList.toggle('is-link-hot', Boolean(tid && p.dataset.zoom === tid)));
  }
  $('#sbScroll')?.addEventListener('scroll', () => {
    closeTaskCtxMenu();
    if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
  }, { passive: true });
  window.addEventListener('resize', () => {
    closeInlinePop();
    closeTaskCtxMenu();
    if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
  });
  document.addEventListener('mouseover', e => {
    if (ui.activePanel === 'dashboard') {
      const col = e.target.closest?.('[data-dash-bar-idx]');
      if (col && ui.dashStats?.daily) {
        const pt = ui.dashStats.daily[Number(col.dataset.dashBarIdx)];
        const tip = $('#dashChartTip');
        if (pt && tip) tip.textContent = formatDashBarTip(pt);
      }
      return;
    }
    if (ui.canvasMode !== 'matrix') return;
    const hit = e.target.closest?.('#sbScroll .row-item[data-select], #mainStage .m-pane[data-zoom]');
    setMatrixHotTid(hit ? (hit.dataset.select || hit.dataset.zoom) : '');
  });
  document.addEventListener('mouseleave', () => { if (ui.canvasMode === 'matrix') setMatrixHotTid(''); });

  // Real-time Go Backend Event Receiver — incremental step append (zero focus/IME/draft/scroll disruption!)
  let refreshTimer = null;
  window.__starhelmEvent = (event, payload) => {
    if (event === 'app:quit-prompt') { openQuitPrompt(); return; }
    if (event === 'app:open-settings') { $('#btnSettings').click(); return; }
    if (event === 'update:progress' && payload) {
      ui.updateProgress = payload;
      const bar = $('#aboutUpdBar');
      const txt = $('#aboutUpdTxt');
      const pct = $('#aboutUpdPct');
      if (bar) bar.style.width = `${Math.max(0, Math.min(100, Number(payload.percent) || 0))}%`;
      if (txt && payload.message) txt.textContent = payload.message;
      if (pct) pct.textContent = `${Math.max(0, Math.min(100, Number(payload.percent) || 0))}%`;
      return;
    }
    if (event === 'tasks:incoming' && payload?.tasks?.length) {
      const arrivedAt = Date.now();
      const soundPlayed = Boolean(payload.soundPlayed);
      const isHiddenNow = Boolean(document.hidden) || document.documentElement.dataset.winHidden === 'true';
      if (isHiddenNow) {
        payload.tasks.forEach(t => { if (t?.id) ui.animatedIncomingIds.set(t.id, arrivedAt); });
        return;
      }
      refreshSnapshot().then(() => {
        const inboxTasks = payload.tasks.filter(t => t && t.id && (!t.st || t.st === 'inbox'));
        if (inboxTasks.length) {
          // Immediately hide landing rows before flight starts so they never 1-frame flash before flying in
          if ((document.documentElement.dataset.motion || 'full') === 'full' && !document.querySelector('.modal-layer.open, .dock-overlay.open')) {
            inboxTasks.slice(0, 3).forEach(t => {
              const el = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(t.id)}"]`);
              if (el) { el.classList.remove('is-fresh'); el.classList.add('is-flight-placeholder'); }
            });
          }
          animateIncomingTaskArrival(inboxTasks, { enqueuedAt: arrivedAt, silentSound: soundPlayed });
        }
        showIncomingToast(payload.tasks, payload.timeoutSec);
      });
      return;
    }
    if (event === 'dws:login_result') {
      ui.dwsLoggingIn = false;
      refreshSnapshot().then(() => {
        if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'dingtalk') renderSettingsModal();
      });
      if (payload?.ok) {
        const corp = payload?.status?.corpName ? `（${payload.status.corpName}）` : '';
        toast(`钉钉扫码授权成功${corp}，星舵已自动开启实时收消息`);
      } else if (payload?.error) {
        toast(payload.error);
      }
      return;
    }
    if (event === 'task:comment_updated' && payload?.taskId) {
      const tid = payload.taskId;
      if (Array.isArray(payload.comments)) {
        if (ui.taskMetaCache[tid]) {
          ui.taskMetaCache[tid].comments = payload.comments;
        }
        const t = (ui.snap?.tasks || []).find(x => x.id === tid);
        if (t) t.comments = payload.comments;
      }
      const activeId = document.activeElement?.id || '';
      const editingCmtNow = isInlineTextEditing() || activeId === 'termCmdInput' || activeId === 'cmtEditInput' || activeId === 'cmtEditWysiwyg' || activeId === 'taskCommentInput' || activeId === 'taskCommentWysiwyg' || activeId === 'steerInput' || activeId === 'cpAnswerInput' || activeId === 'wbEditInput' || activeId === 'rwFeedbackInput' || activeId === 'liveModel' || activeId === 'liveEffort' || activeId === 'liveMode' || activeId === 'liveSandbox';
      if (ui.canvasMode === 'focus' && ui.selectedId === tid) {
        if (!editingCmtNow) {
          const fs = captureFocusState();
          saveDrafts();
          renderFocus();
          restoreFocusState(fs);
        } else {
          ui.lastFocusSig = '';
          ui.deferredRenderAll = true;
        }
      }
      if (payload.author) {
        showCommentNoticeToast(payload);
      }
      return;
    }
    if (event === 'checkpoint:created' && payload?.taskId) {
      ui.cpDismissed.delete(payload.taskId);
      refreshSnapshot().then(() => {
        if ($('#checkpointModal')?.classList.contains('open')) {
          refreshCheckpointSwitcher();
          toast('另有智能体触发卡点待确认，可点击弹窗顶部编号切换', 'warn');
          return;
        }
        if (document.querySelector('.modal-layer.open')) {
          toast('智能体触发卡点待确认，关闭当前弹窗后可立即处理', 'warn');
          return;
        }
        openCheckpointModal(payload.taskId);
      });
      return;
    }
    if (event === 'window:visibility') {
      const visible = Boolean(payload?.visible);
      document.documentElement.dataset.winHidden = String(!visible);
      if (!visible) clearMatrixConnectors();
      else { triggerVisibilityCatchUp(); if (ui.canvasMode === 'matrix') scheduleMatrixLinks(); }
      return;
    }
    if (event === 'window:filedrop' && payload?.paths?.length) {
      if (!claimFileDropOnce(payload.paths)) return;
      const openModal = getTopOpenModal();
      const isDispatchOpen = openModal?.id === 'dispatchModal';
      const isCpOpen = openModal?.id === 'checkpointModal';
      // Ignore file drops when unrelated modals (Settings, New Task, About, etc.) are open,
      // or when viewing Dashboard / Plugin panels where no task stage is visible!
      if (openModal && !isDispatchOpen && !isCpOpen) return;
      if (!openModal && ui.activePanel !== 'tasks' && ui.activePanel !== 'matrix') return;
      const matrixPaneTid = ui.canvasMode === 'matrix'
        ? (document.querySelector('#matrixWrap .m-pane:hover')?.dataset?.zoom || document.activeElement?.closest?.('.m-pane')?.dataset?.zoom || getMatrixTasks()[0]?.id || '')
        : '';
      const targetIds = isDispatchOpen && ui.pfOrder.length
        ? (ui.pfStrategy === 'split' && ui.pfOrder.length > 1 ? [...ui.pfOrder] : [ui.pfOrder[0]])
        : [(isCpOpen && ui.cpModalTaskId ? ui.cpModalTaskId : (matrixPaneTid || ui.selectedId))].filter(Boolean);
      const targetId = targetIds[0];
      if (!targetId) return;
      const focusTermEl = ($('#termShell')?.dataset?.termTask === targetId) ? $('#termCmdInput') : null;
      const focusChatEl = (ui.selectedId === targetId) ? $('#steerInput') : null;
      const willInsertToInput = !openModal && Boolean(
        focusTermEl ||
        document.querySelector(`.m-pane[data-zoom="${CSS.escape(targetId)}"] .term-cmd-input`) ||
        focusChatEl ||
        document.querySelector(`.m-pane[data-zoom="${CSS.escape(targetId)}"] [data-m-chat-input]`)
      );
      const deliverNow = !willInsertToInput && !isCpOpen && !isDispatchOpen;
      (async () => {
        let lastRes = null;
        for (const tid of targetIds) {
          lastRes = await callBackend('attachFilePaths', { taskId: tid, paths: payload.paths, deliverNow });
        }
        return lastRes;
      })()
        .then(r => {
          if (r?.snapshot) {
            setSnapshot(r.snapshot);
            if ($('#dispatchModal')?.classList.contains('open')) renderDispatchModal();
            if ($('#checkpointModal')?.classList.contains('open')) renderCheckpointModalBody(true);
          }
          const savedPaths = (r?.attachments || []).map(a => a.storedPath).filter(Boolean);
          const insertPaths = savedPaths.length ? savedPaths : payload.paths;
          const activeTermInp = ($('#termShell')?.dataset?.termTask === targetId ? $('#termCmdInput') : null)
            || document.querySelector(`.m-pane[data-zoom="${CSS.escape(targetId)}"] .term-cmd-input`);
          const activeChatInp = (ui.selectedId === targetId ? $('#steerInput') : null)
            || document.querySelector(`.m-pane[data-zoom="${CSS.escape(targetId)}"] [data-m-chat-input]`);
          const cpModalAns = getTopOpenModal()?.id === 'checkpointModal' ? $('#cpModalAnswer') : null;
          if (cpModalAns) {
            insertPathsIntoTermInput(cpModalAns, insertPaths);
            if (ui.cpModalTaskId) ui.drafts['cpmodal:' + ui.cpModalTaskId] = cpModalAns.value;
            toast(`已拖入 ${insertPaths.length} 个文件/图片到卡点回复框`);
          } else if (activeTermInp && !getTopOpenModal()) {
            if (activeTermInp.id === 'termCmdInput' && $('#termPromptBox')?.classList.contains('is-collapsed')) {
              ui.ptyQuickBarByTask[targetId] = true;
              $('#termPromptBox')?.classList.remove('is-collapsed');
              $('#btnTogglePtyQuickBar')?.classList.add('is-active');
            }
            insertPathsIntoTermInput(activeTermInp, insertPaths);
            toast(`已拖入 ${insertPaths.length} 个文件/图片到终端输入框（Enter 发送）`);
          } else if (activeChatInp && !getTopOpenModal()) {
            insertPathsIntoTermInput(activeChatInp, insertPaths);
            toast(`已拖入 ${insertPaths.length} 个文件/图片到对话输入框（Enter 发送）`);
          } else {
            toast(`已拖入 ${payload.paths.length} 个只读附件`);
          }
        })
        .catch(err => toast('拖入附件失败：' + (err?.message || err)));
      return;
    }
    if (event === 'task:screen' && payload && payload.taskId && ui.snap?.tasks) {
      const t = ui.snap.tasks.find(x => x.id === payload.taskId);
      if (t) {
        const hadScreen = Boolean(String(t.liveScreen || '').trim());
        const wasStalled = Boolean(t.stalled);
        t.stalled = false;
        t.liveScreen = String(payload.screen || '');
        if (document.documentElement.dataset.winHidden === 'true') return;
        if (payload.summary) {
          const subEl = document.querySelector(`[data-sub="${CSS.escape(t.id)}"]`);
          if (subEl) subEl.textContent = `${t.bayName || t.srcLbl} · ${stripMdPlain(payload.summary)}`;
        }
        if (ui.canvasMode === 'focus' && ui.selectedId === t.id) {
          if (wasStalled) {
            const tagEl = document.querySelector('#mainStage .session-bar .sb-tag');
            if (tagEl) { tagEl.classList.remove('warn'); tagEl.textContent = `${t.bayName || t.srcLbl} · ${t.phase || ST_LBL[t.st] || t.st}`; }
            const dotEl = document.querySelector('#mainStage .session-bar .s-dot');
            if (dotEl && t.st === 'running') { dotEl.className = 's-dot run pulse'; }
          }
          const view = getTaskStreamView(t);
          const isNativeXterm = Boolean($('#xtermMount') || $('#termShell')?.dataset?.ptyNative === '1');
          const termBody = $('#termScreenBody');
          if (view === 'term' && isNativeXterm) {
            // Native xterm.js receives live ANSI bytes via starhelm:pty; never tear down Focus on 3s VT screen snapshots!
            ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${view}|${computeSelectedTaskSig(t)}`;
          } else if (view === 'term' && termBody) {
            if (ui._termScreenTimer && ui._termScreenTaskId !== t.id) {
              clearTimeout(ui._termScreenTimer);
              ui._termScreenTimer = 0;
              ui._termScreenDirty = false;
              ui._pendingTermPrepend = false;
            }
            if (!ui._termScreenTimer) {
              const targetTid = t.id;
              ui._termScreenTaskId = targetTid;
              syncFocusTerminalInPlace(t, Boolean(payload.prepend));
              ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${view}|${computeSelectedTaskSig(t)}`;
              ui._termScreenTimer = setTimeout(() => {
                ui._termScreenTimer = 0;
                if (!ui._termScreenDirty || ui.selectedId !== targetTid) {
                  ui._termScreenDirty = false;
                  ui._pendingTermPrepend = false;
                  return;
                }
                ui._termScreenDirty = false;
                const prep = Boolean(ui._pendingTermPrepend);
                ui._pendingTermPrepend = false;
                const curT = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
                if (curT && ui.canvasMode === 'focus' && getTaskStreamView(curT) === 'term') {
                  syncFocusTerminalInPlace(curT, prep);
                  ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|term|${computeSelectedTaskSig(curT)}`;
                }
              }, 80);
            } else {
              ui._termScreenDirty = true;
              if (payload.prepend) ui._pendingTermPrepend = true;
            }
          } else if (view === 'term' && !termBody) {
            if (isInlineTextEditing()) {
              ui.deferredRenderAll = true;
            } else {
              ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${view}|${computeSelectedTaskSig(t)}`;
              saveDrafts();
              renderFocus();
            }
          } else if (view === 'raw') {
            scheduleRawStepsRender(t.id);
            ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${view}|${computeSelectedTaskSig(t)}`;
          } else {
            ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${view}|${computeSelectedTaskSig(t)}`;
          }
        } else if (ui.canvasMode === 'matrix') {
          const pane = document.querySelector(`#mainStage .m-pane[data-zoom="${CSS.escape(t.id)}"]`);
          if (pane) {
            if (wasStalled) {
              const mDot = pane.querySelector('.m-pane-hd .s-dot');
              if (mDot && t.st === 'running') mDot.className = 's-dot run pulse';
            }
            const wantView = getMatrixPaneView(t);
            if (pane.dataset.mCurView !== wantView) {
              renderMatrix();
            } else {
              if (!ui._matrixScreenTimer) {
                syncMatrixPaneInPlace(t);
                ui._matrixScreenTimer = setTimeout(() => {
                  ui._matrixScreenTimer = 0;
                  const ids = [...(ui._pendingMatrixSync || [])];
                  ui._pendingMatrixSync?.clear();
                  if (!ids.length || ui.canvasMode !== 'matrix' || !ui.snap?.tasks) return;
                  for (const mid of ids) {
                    const mt = ui.snap.tasks.find(x => x.id === mid);
                    if (mt) syncMatrixPaneInPlace(mt);
                  }
                }, 80);
              } else {
                ui._pendingMatrixSync = ui._pendingMatrixSync || new Set();
                ui._pendingMatrixSync.add(t.id);
              }
            }
          } else {
            if (getMatrixTasks().some(x => x.id === t.id)) renderMatrix();
          }
        }
        return;
      }
    }
    if (event === 'task:step' && payload && payload.taskId && ui.snap?.tasks) {
      const t = ui.snap.tasks.find(x => x.id === payload.taskId);
      if (t) {
        const wasStalled = Boolean(t.stalled);
        t.stalled = false;
        t.steps = t.steps || [];
        t.steps.push(payload);
        if (t.steps.length > 150) t.steps.shift();
        if (document.documentElement.dataset.winHidden === 'true') return;
        const subEl = document.querySelector(`[data-sub="${CSS.escape(t.id)}"]`);
        if (subEl) subEl.textContent = `${t.bayName || t.srcLbl} · ${stripMdPlain(payload.title)}`;
        if (ui.canvasMode === 'focus' && ui.selectedId === t.id) {
          if (wasStalled) {
            const tagEl = document.querySelector('#mainStage .session-bar .sb-tag');
            if (tagEl) { tagEl.classList.remove('warn'); tagEl.textContent = `${t.bayName || t.srcLbl} · ${t.phase || ST_LBL[t.st] || t.st}`; }
            const dotEl = document.querySelector('#mainStage .session-bar .s-dot');
            if (dotEl && t.st === 'running') { dotEl.className = 's-dot run pulse'; }
          }
          const view = getTaskStreamView(t);
          const sc = $('#streamScroll');
          const stickBottom = !sc || isScrollStickyBottom(sc);
          const spine = $('#traceSpine');
          if (spine && view !== 'term') {
            if (view === 'raw') {
              scheduleRawStepsRender(t.id);
            } else {
              appendStepToT3Container(spine, t, payload);
            }
          }
          ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${view}|${computeSelectedTaskSig(t)}`;
          if (sc && view !== 'term') {
            if (stickBottom) pinScrollToBottom(sc);
            syncScrollBottomBtn(sc);
          }
        } else if (ui.canvasMode === 'matrix') {
          const pane = document.querySelector(`#mainStage .m-pane[data-zoom="${CSS.escape(t.id)}"]`);
          if (pane) {
            if (wasStalled) {
              const mDot = pane.querySelector('.m-pane-hd .s-dot');
              if (mDot && t.st === 'running') mDot.className = 's-dot run pulse';
            }
            const chatBody = pane.querySelector('.m-pane-body.is-chat');
            if (chatBody) {
              const stickBottom = isScrollStickyBottom(chatBody);
              appendStepToT3Container(chatBody, t, payload);
              chatBody.dataset.stepSig = `${t.steps.length}:${(payload.ts || '')}:${(payload.title || '').slice(-32)}`;
              if (stickBottom) pinScrollToBottom(chatBody);
              syncScrollBottomBtn(chatBody);
            }
          } else {
            if (getMatrixTasks().some(x => x.id === t.id)) renderMatrix();
          }
        }
        return;
      }
    }
    if (document.documentElement.dataset.winHidden === 'true') return;
    if (event === 'state:changed') {
      const evVer = Number(payload?.v || 0);
      if (evVer > 0 && evVer <= (ui.appliedStateVersion || 0)) return;
    }
    ui.sseSeq = (ui.sseSeq || 0) + 1;
    clearTimeout(refreshTimer);
    refreshTimer = setTimeout(refreshSnapshot, 180);
  };

  function scheduleRawStepsRender(taskId) {
    if (ui._rawStepsTimer && ui._rawStepsTaskId !== taskId) {
      clearTimeout(ui._rawStepsTimer);
      ui._rawStepsTimer = 0;
    }
    ui._rawStepsTaskId = taskId;
    if (ui._rawStepsTimer) return;
    ui._rawStepsTimer = setTimeout(() => {
      ui._rawStepsTimer = 0;
      const tid = ui._rawStepsTaskId;
      if (ui.canvasMode !== 'focus' || ui.selectedId !== tid) return;
      const curT = (ui.snap?.tasks || []).find(x => x.id === tid);
      if (!curT || getTaskStreamView(curT) !== 'raw') return;
      const spine = $('#traceSpine');
      if (spine) spine.innerHTML = renderStepsHTML(curT);
    }, 120);
  }

  if (Array.isArray(window.__starhelmEventBacklog) && window.__starhelmEventBacklog.length) {
    const early = window.__starhelmEventBacklog.splice(0);
    for (const ev of early) {
      if (ev && ev.event) {
        try { window.__starhelmEvent(ev.event, ev.payload ?? null); } catch (_) {}
      }
    }
  }

  let lastClockStr = '';
  setInterval(() => {
    if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
    const nowClock = new Date().toTimeString().slice(0, 5);
    if (nowClock !== lastClockStr) {
      lastClockStr = nowClock;
      const clkEl = $('#sbClock');
      if (clkEl) clkEl.textContent = nowClock;
    }
    const tasks = ui.snap?.tasks;
    if (!tasks || !tasks.length) return;
    const sbRoot = $('#sbScroll');
    const mxRoot = ui.canvasMode === 'matrix' ? $('#matrixWrap') : null;
    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      if (t.st === 'running') {
        t.sec = (t.sec || 0) + 1;
        if (!t.stalled) {
          const sel = `[data-tm="${CSS.escape(t.id)}"]`;
          const val = fmt(t.sec);
          if (sbRoot) sbRoot.querySelectorAll(sel).forEach(el => { el.textContent = val; });
          if (mxRoot) mxRoot.querySelectorAll(sel).forEach(el => { el.textContent = val; });
        }
      }
    }
  }, 1000);

  let _lastFocusSyncId = '';
  let _lastFocusSyncAt = 0;
  function getActiveFocusSyncTaskId() {
    if (ui.activePanel !== 'tasks' || !ui.selectedId || !ui.snap) return '';
    const t = (ui.snap.tasks || []).find(x => x.id === ui.selectedId);
    if (!t || t.st === 'inbox' || t.st === 'done' || t.st === 'cancelled' || t.st === 'archived') return '';
    return t.id;
  }
  function notifyBackendFocusTask(taskId, force = false) {
    const tid = String(taskId || '').trim();
    const now = Date.now();
    if (!force && tid === _lastFocusSyncId) return;
    if (force && tid === _lastFocusSyncId && now - _lastFocusSyncAt < 500) return;
    _lastFocusSyncId = tid;
    _lastFocusSyncAt = now;
    if (typeof callBackend === 'function') {
      callBackend('notifyFocusTask', { taskId: tid }).catch(() => {});
    }
  }

  window.addEventListener('focus', () => {
    if (ui.pendingRefreshTaskId) {
      const tid = ui.pendingRefreshTaskId;
      ui.pendingRefreshTaskId = '';
      ensureTaskMeta(tid, true);
    }
    const activeTid = getActiveFocusSyncTaskId();
    if (activeTid) {
      notifyBackendFocusTask(activeTid, true);
    }
  });

  // Clean broken-image fallback for public Markdown images and source media thumbnails
  document.addEventListener('error', e => {
    const img = e.target;
    if (!img || img.tagName !== 'IMG') return;
    const mdWrap = img.closest?.('.md-img-wrap');
    if (mdWrap) {
      img.style.display = 'none';
      const ph = mdWrap.querySelector('.md-img-loading');
      if (ph) {
        ph.style.display = '';
        const sp = ph.querySelector('span');
        if (sp) sp.textContent = '图片加载失败';
      }
      return;
    }
    const mediaBox = img.closest?.('.media-img-box');
    if (mediaBox) {
      img.style.display = 'none';
      const ph = mediaBox.querySelector('.media-img-ph');
      if (ph) ph.style.display = 'flex';
    }
  }, true);

  document.addEventListener('visibilitychange', () => {
    // Only use visibilitychange for catch-up refresh when returning to foreground;
    // never set winHidden=true here (background/headless windows must still receive state:changed SSE!).
    if (!document.hidden && ui.snap) {
      triggerVisibilityCatchUp();
      const activeTid = getActiveFocusSyncTaskId();
      if (activeTid) notifyBackendFocusTask(activeTid, true);
      if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
      window.StarHelmPTY?.reattachActive();
    }
  });
  function syncComposerInput(tgt) {
    if (!tgt) return;
    if (tgt.id === 'cpAnswerInput' && ui.selectedId) ui.drafts['cp:' + ui.selectedId] = tgt.value;
    else if (tgt.id === 'cpModalAnswer' && ui.cpModalTaskId) ui.drafts['cpmodal:' + ui.cpModalTaskId] = tgt.value;
    else if (tgt.id === 'wbEditInput' && ui.selectedId) ui.drafts['wb:' + ui.selectedId] = tgt.value;
    else if (tgt.id === 'rwFeedbackInput' && ui.selectedId) ui.drafts['rw:' + ui.selectedId] = tgt.value;
    if (tgt.id === 'termCmdInput') {
      if (ui.selectedId) ui.drafts['term:' + ui.selectedId] = tgt.value;
      autoGrowTextarea(tgt);
      updateTermSlashMenu(tgt);
    } else if (tgt.id === 'steerInput') {
      if (ui.selectedId) ui.drafts['steer:' + ui.selectedId] = tgt.value;
      autoGrowTextarea(tgt);
      updateTermSlashMenu(tgt);
    } else if (tgt.dataset?.mTermInput) {
      ui.drafts['mterm:' + tgt.dataset.mTermInput] = tgt.value;
      autoGrowTextarea(tgt);
      updateTermSlashMenu(tgt);
    } else if (tgt.dataset?.mChatInput) {
      ui.drafts['mchat:' + tgt.dataset.mChatInput] = tgt.value;
      autoGrowTextarea(tgt);
      updateTermSlashMenu(tgt);
    } else if (tgt.id === 'nlDesc' || tgt.id === 'nlTitle' || tgt.id === 'pfNote') {
      updateTermSlashMenu(tgt);
    }
  }
  // Interactive Terminal & Matrix focus rings, slash-command live autocomplete, scroll-to-bottom pill, paste-to-prompt, and T3 Work Log persistence
  document.addEventListener('input', e => {
    const tgt = e.target;
    if (!tgt) return;
    if (tgt.id === 'cpAnswerInput' && ui.selectedId) ui.drafts['cp:' + ui.selectedId] = tgt.value;
    else if (tgt.id === 'cpModalAnswer' && ui.cpModalTaskId) ui.drafts['cpmodal:' + ui.cpModalTaskId] = tgt.value;
    else if (tgt.id === 'wbEditInput' && ui.selectedId) ui.drafts['wb:' + ui.selectedId] = tgt.value;
    else if (tgt.id === 'rwFeedbackInput' && ui.selectedId) ui.drafts['rw:' + ui.selectedId] = tgt.value;
    else if (tgt.id === 'liveModel' && ui.selectedId) {
      ui.drafts['livecfg:' + ui.selectedId] = {
        model: tgt.value,
        effort: $('#liveEffort')?.value ?? '',
        mode: $('#liveMode')?.value ?? '',
        sandbox: $('#liveSandbox')?.value ?? '',
      };
    }
    if (e.isComposing || ui.imeComposing) return;
    syncComposerInput(tgt);
  });
  document.addEventListener('toggle', e => {
    const det = e.target;
    if (!det || det.tagName !== 'DETAILS' || !det.dataset?.extrasDet) return;
    const tid = det.dataset.extrasDet;
    ui.extrasOpenByTask[tid] = Boolean(det.open);
    const cue = det.querySelector('.term-extras-cue');
    if (cue) cue.textContent = det.open ? '点击收起 ▴' : '点击展开 ▾';
    if (det.open) {
      const body = det.querySelector('.term-extras-body[data-lazy-extras="1"]');
      if (body) {
        const tk = (ui.snap?.tasks || []).find(x => x.id === tid);
        if (tk) {
          const isTerm = det.dataset.extrasTerm === '1';
          body.innerHTML = `${renderTaskRequirementHTML(tk, { compact: false })}${isTerm ? renderProvenanceStrip(tk) : ''}${renderSourceMediaSection(tk)}${renderCommentsSection(tk)}`;
          delete body.dataset.lazyExtras;
          hydrateInlineImages(body);
        }
      }
    }
  }, true);
  document.addEventListener('change', e => {
    const tgt = e.target;
    if (!tgt || !ui.selectedId) return;
    if (tgt.id === 'rwStationSel') {
      ui.drafts['rwst:' + ui.selectedId] = tgt.value;
    } else if (tgt.id === 'liveModel' || tgt.id === 'liveEffort' || tgt.id === 'liveMode' || tgt.id === 'liveSandbox') {
      ui.drafts['livecfg:' + ui.selectedId] = {
        model: $('#liveModel')?.value ?? '',
        effort: $('#liveEffort')?.value ?? '',
        mode: $('#liveMode')?.value ?? '',
        sandbox: $('#liveSandbox')?.value ?? '',
      };
    }
  });
  document.addEventListener('focusin', e => {
    const tgt = e.target;
    if (!tgt) return;
    if ((tgt.id === 'termScreenBody' && tgt.dataset.termInteractive === '1') || tgt.id === 'termCmdInput' || tgt.closest?.('#xtermMount')) {
      $('#termShell')?.classList.add('is-focused');
      if (tgt.id === 'termCmdInput') { autoGrowTextarea(tgt); updateTermSlashMenu(tgt); }
    } else if (tgt.id === 'steerInput' || tgt.dataset?.mTermInput || tgt.dataset?.mChatInput) {
      autoGrowTextarea(tgt);
      updateTermSlashMenu(tgt);
    } else if (tgt.id === 'nlDesc' || tgt.id === 'nlTitle' || tgt.id === 'pfNote') {
      updateTermSlashMenu(tgt);
    }
  });
  document.addEventListener('focusout', e => {
    const tgt = e.target;
    if (tgt?.id === 'termScreenBody' || tgt?.id === 'termCmdInput' || tgt?.closest?.('#xtermMount') || tgt?.id === 'steerInput' || tgt?.dataset?.mTermInput || tgt?.dataset?.mChatInput || tgt?.id === 'nlDesc' || tgt?.id === 'nlTitle' || tgt?.id === 'pfNote') {
      setTimeout(() => {
        const ae = document.activeElement;
        if (!ae || !ae.closest?.('#termShell')) {
          $('#termShell')?.classList.remove('is-focused');
        }
        if (!ae || !ae.closest?.('.term-dock, .m-chat-dock, .composer-bar, .slash-field-wrap, .term-slash-menu')) {
          closeTermSlashMenu();
        }
      }, 120);
    }
    if (ui.deferredRenderAll) {
      setTimeout(flushDeferredRenderIfIdle, 30);
    }
  });
  const SCROLL_STICK_THRESHOLD = 64;
  const _scrollBtnRaf = new WeakMap();
  const _pinBottomRaf = new WeakMap();
  const _scrollObservedEls = new WeakSet();
  const _scrollStickResizeObs = typeof ResizeObserver === 'function'
    ? new ResizeObserver(entries => {
        for (const entry of entries) {
          const el = entry.target;
          if (!el || !el.isConnected) {
            _scrollStickResizeObs.unobserve(el);
            continue;
          }
          if (el.dataset.stickBottom === '1' || el.dataset.autoScrollingBottom === '1') {
            el.dataset.progScrollUntil = String(performance.now() + 200);
            el.scrollTop = el.scrollHeight;
            el._prevScrollTop = el.scrollTop;
            el._prevScrollHeight = el.scrollHeight;
            syncScrollBottomBtn(el);
          }
        }
      })
    : null;

  function getScrollDistBottom(el) {
    if (!el) return 0;
    return Math.max(0, el.scrollHeight - el.scrollTop - el.clientHeight);
  }
  function getScrollStickKey(el) {
    if (!el) return '';
    if (el.id === 'termScreenBody') return 'term:' + (ui.selectedId || '');
    if (el.id === 'streamScroll') return 'stream:' + (ui.selectedId || '');
    if (el.classList?.contains('m-pane-body')) {
      const tid = el.closest('.m-pane')?.dataset?.zoom || '';
      return 'matrix:' + tid + ':' + (el.classList.contains('is-term') ? 'term' : 'chat');
    }
    return '';
  }
  function getSavedScrollSticky(el, defaultVal = true) {
    const k = getScrollStickKey(el);
    if (k && ui.scrollStickMap && Object.prototype.hasOwnProperty.call(ui.scrollStickMap, k)) {
      return Boolean(ui.scrollStickMap[k]);
    }
    return defaultVal;
  }
  function setScrollStickyBottom(el, stick) {
    if (!el || el.nodeType !== 1) return;
    const on = Boolean(stick);
    const nextStr = on ? '1' : '0';
    if (el.dataset.stickBottom !== nextStr) el.dataset.stickBottom = nextStr;
    const k = getScrollStickKey(el);
    if (k) {
      if (!ui.scrollStickMap) ui.scrollStickMap = Object.create(null);
      ui.scrollStickMap[k] = on;
    }
    if (el.id === 'termScreenBody') ui._wasTermNearBottom = on;
    else if (el.id === 'streamScroll') ui._wasStreamNearBottom = on;
  }
  function isScrollStickyBottom(el) {
    if (!el) return true;
    if (el.dataset.autoScrollingBottom === '1') return true;
    if (getScrollDistBottom(el) <= SCROLL_STICK_THRESHOLD) return true;
    if (el.dataset.stickBottom === '1') return true;
    if (el.dataset.stickBottom === '0') return false;
    return getSavedScrollSticky(el, true);
  }
  function ensureScrollStickyObserver(el) {
    if (!el || !_scrollStickResizeObs || _scrollObservedEls.has(el)) return;
    _scrollObservedEls.add(el);
    _scrollStickResizeObs.observe(el);
  }
  function pinScrollToBottom(el) {
    if (!el || el.nodeType !== 1) return;
    delete el.dataset.autoScrollingBottom;
    setScrollStickyBottom(el, true);
    el.dataset.progScrollUntil = String(performance.now() + 220);
    el.scrollTop = el.scrollHeight;
    el._prevScrollTop = el.scrollTop;
    el._prevScrollHeight = el.scrollHeight;
    if (el.id === 'termScreenBody') ui._lastTermScrollTop = el.scrollTop;
    else if (el.id === 'streamScroll') ui._lastStreamScrollTop = el.scrollTop;
    if (_pinBottomRaf.has(el)) return;
    _pinBottomRaf.set(el, requestAnimationFrame(() => {
      _pinBottomRaf.delete(el);
      if (!el.isConnected) return;
      if (el.dataset.stickBottom === '1') {
        el.dataset.progScrollUntil = String(performance.now() + 200);
        el.scrollTop = el.scrollHeight;
        el._prevScrollTop = el.scrollTop;
        el._prevScrollHeight = el.scrollHeight;
        if (el.id === 'termScreenBody') ui._lastTermScrollTop = el.scrollTop;
        else if (el.id === 'streamScroll') ui._lastStreamScrollTop = el.scrollTop;
      }
      syncScrollBottomBtn(el);
    }));
  }

  function syncScrollBottomBtn(el) {
    if (!el || el.nodeType !== 1) return;
    if (_scrollBtnRaf.has(el)) return;
    _scrollBtnRaf.set(el, requestAnimationFrame(() => {
      _scrollBtnRaf.delete(el);
      if (!el.isConnected) return;
      let btn = null;
      if (el.id === 'termScreenBody') {
        btn = el.closest('#termShell')?.querySelector('[data-scroll-bottom="term"]');
      } else if (el.id === 'streamScroll') {
        btn = el.closest('.stream-col')?.querySelector('[data-scroll-bottom="stream"]');
      } else if (el.classList?.contains('m-pane-body')) {
        btn = el.closest('.m-pane')?.querySelector('[data-scroll-bottom="matrix"]');
      }
      if (!btn) return;
      const dist = getScrollDistBottom(el);
      if (el.dataset.autoScrollingBottom === '1') {
        if (dist <= SCROLL_STICK_THRESHOLD) {
          delete el.dataset.autoScrollingBottom;
          setScrollStickyBottom(el, true);
        }
        btn.classList.remove('is-visible');
        return;
      }
      if (el.dataset.stickBottom === '1' && dist <= SCROLL_STICK_THRESHOLD) {
        btn.classList.remove('is-visible');
        return;
      }
      btn.classList.toggle('is-visible', dist > 180);
    }));
  }
  document.addEventListener('wheel', e => {
    const sc = e.target?.closest?.('#termScreenBody, #streamScroll, .m-pane-body');
    if (!sc) return;
    if (e.deltaY < 0) {
      if (sc.dataset.autoScrollingBottom) delete sc.dataset.autoScrollingBottom;
      if (sc.scrollHeight > sc.clientHeight + 4) {
        sc.dataset.progScrollUntil = '0';
        setScrollStickyBottom(sc, false);
      }
    } else if (e.deltaY > 0 && getScrollDistBottom(sc) <= SCROLL_STICK_THRESHOLD) {
      setScrollStickyBottom(sc, true);
    }
  }, { passive: true, capture: true });
  document.addEventListener('mousedown', e => {
    if (e.target?.closest?.('.mention-popover')) {
      e.preventDefault();
      return;
    }
    const slashPortal = document.getElementById('termSlashPortal');
    if (slashPortal?.classList.contains('open') && !e.target?.closest?.('#termSlashPortal') && e.target !== ui.slashActiveInput) {
      closeTermSlashMenu();
    }
    const mentionPortal = document.getElementById('cmtMentionMenu');
    if (mentionPortal?.classList.contains('open') && !e.target?.closest?.('#cmtMentionMenu, #taskCommentInput, #taskCommentWysiwyg')) {
      closeMentionMenu();
    }
    if ((mdTipState.el?.classList.contains('open') || mdTipState.showTimer) && !e.target?.closest?.('#mdHoverTip')) {
      hideMdHoverTip();
    }
    const inlinePop = document.getElementById('inlineEditPop');
    if (inlinePop?.classList.contains('open') && !e.target?.closest?.('#inlineEditPop, [data-inline-pop], [data-quick-prio-btn], #btnBatchPrio')) {
      closeInlinePop();
    }
    const dtpPop = document.getElementById('dtPickerPop');
    if (dtpPop?.classList.contains('open') && !e.target?.closest?.('#dtPickerPop, .dtp-input-wrap, [data-quick-due-btn], [data-inline-pop="due"], #btnBatchDue')) {
      closeDateTimePicker();
    }
    const pathPop = document.getElementById('pathActPop');
    if (pathPop?.classList.contains('open') && !e.target?.closest?.('#pathActPop, .t-path.is-clickable, .md-file-pill')) {
      hidePathActPop();
    }
    const ctxMenu = document.getElementById('taskCtxMenu');
    if (ctxMenu?.classList.contains('open') && !e.target?.closest?.('#taskCtxMenu')) {
      closeTaskCtxMenu();
    }
  });

  // Floating File Path Quick-Action Bar (#4: Open / Reveal in Explorer / Copy Path)
  const pathActState = { showTimer: 0, hideTimer: 0, targetEl: null, rawPath: '', taskId: '' };
  function hidePathActPop() {
    clearTimeout(pathActState.showTimer);
    clearTimeout(pathActState.hideTimer);
    pathActState.showTimer = 0;
    pathActState.hideTimer = 0;
    pathActState.targetEl = null;
    const pop = document.getElementById('pathActPop');
    if (pop) {
      pop.classList.remove('open');
      pop.setAttribute('aria-hidden', 'true');
    }
  }
  function scheduleHidePathActPop(delayMs = 220) {
    clearTimeout(pathActState.showTimer);
    pathActState.showTimer = 0;
    clearTimeout(pathActState.hideTimer);
    pathActState.hideTimer = setTimeout(hidePathActPop, delayMs);
  }
  function showPathActPop(el, optX, optY) {
    const pop = document.getElementById('pathActPop');
    if (!pop || !el || !el.isConnected) return;
    const rawPath = el.dataset.openLocalFile || el.dataset.openLocalImage || '';
    if (!rawPath) return;
    const tid = el.dataset.fileTask || el.closest('.m-pane')?.dataset?.zoom || $('#termShell')?.dataset?.termTask || ui.selectedId || '';
    clearTimeout(pathActState.hideTimer);
    pathActState.targetEl = el;
    pathActState.rawPath = rawPath;
    pathActState.taskId = tid;
    const shortName = rawPath.split(/[\\/]/).pop() || rawPath;
    pop.innerHTML = `
      <span class="path-act-name is-draggable" data-open-local-file="${esc(rawPath)}" data-file-task="${esc(tid)}" title="按住可直接拖拽到钉钉/桌面发送文件：${esc(rawPath)}">⋮⋮ ${esc(shortName)}</span>
      <button type="button" class="path-act-btn is-primary" data-path-act="open" title="用系统默认应用打开">打开</button>
      <button type="button" class="path-act-btn" data-path-act="reveal" title="在资源管理器 / Finder 中定位">定位</button>
      <button type="button" class="path-act-btn" data-path-act="copy" title="复制完整路径">复制</button>`;
    pop.classList.add('open');
    pop.setAttribute('aria-hidden', 'false');
    const r = el.getBoundingClientRect();
    const pw = pop.offsetWidth || 280;
    const ph = pop.offsetHeight || 32;
    const baseLeft = typeof optX === 'number' ? optX - 24 : r.left;
    const left = Math.max(8, Math.min(window.innerWidth - pw - 8, baseLeft));
    const topAbove = (typeof optY === 'number' ? optY : r.top) - ph - 6;
    const topBelow = (typeof optY === 'number' ? optY : r.bottom) + 6;
    const top = topAbove >= 8 ? topAbove : Math.min(window.innerHeight - ph - 8, topBelow);
    pop.style.left = Math.round(left) + 'px';
    pop.style.top = Math.round(top) + 'px';
  }
  function findHoverablePathEl(node) {
    if (!node || !node.closest) return null;
    const el = node.closest('.t-path.is-clickable[data-open-local-file], .t-path.is-clickable[data-open-local-image], .md-file-pill[data-open-local-file], .md-file-pill[data-open-local-image]');
    if (!el || el.closest('.md-wysiwyg')) return null;
    return el;
  }
  function findNativeDraggableFileEl(node) {
    if (!node || !node.closest) return null;
    if (node.closest('.staged-chip[data-staged-scope], .md-wysiwyg, [data-path-act]')) return null;
    const el = node.closest('[data-open-local-file], [data-open-local-image]');
    if (!el) return null;
    const rawPath = el.dataset.openLocalFile || el.dataset.openLocalImage || '';
    if (!rawPath) return null;
    return {
      el,
      rawPath,
      taskId: el.dataset.fileTask || el.closest('.m-pane')?.dataset?.zoom || $('#termShell')?.dataset?.termTask || ui.selectedId || '',
    };
  }
  // Native OS File Drag-Out (CF_HDROP via Windows OLE SHDoDragDrop):
  // Drag any local file/image pill >=6px to drag the real OS file handle directly into DingTalk / Explorer / WeChat.
  let nativeDragCand = null;
  let suppressPathClickUntil = 0;
  document.addEventListener('pointerdown', e => {
    if (e.button !== 0) { nativeDragCand = null; return; }
    const hit = findNativeDraggableFileEl(e.target);
    if (!hit) { nativeDragCand = null; return; }
    nativeDragCand = { ...hit, startX: e.clientX, startY: e.clientY, triggered: false };
  }, true);
  document.addEventListener('pointermove', e => {
    if (!nativeDragCand || nativeDragCand.triggered) return;
    if ((e.buttons & 1) === 0) { nativeDragCand = null; return; }
    const dx = e.clientX - nativeDragCand.startX;
    const dy = e.clientY - nativeDragCand.startY;
    if (dx * dx + dy * dy < 36) return;
    const cur = nativeDragCand;
    cur.triggered = true;
    suppressPathClickUntil = performance.now() + 800;
    hidePathActPop();
    try { window.getSelection()?.removeAllRanges(); } catch {}
    cur.el.classList.add('is-native-dragging');
    callBackend('startNativeFileDrag', { path: cur.rawPath, taskId: cur.taskId })
      .catch(err => {
        const msg = String(err?.message || err || '');
        if (msg && !msg.includes('仅支持拖拽文件')) {
          toast('文件拖拽失败：' + msg, 'warn');
        }
      })
      .finally(() => {
        cur.el.classList.remove('is-native-dragging');
        suppressPathClickUntil = performance.now() + 300;
        if (nativeDragCand === cur) nativeDragCand = null;
      });
  }, true);
  document.addEventListener('pointerup', () => {
    if (nativeDragCand && !nativeDragCand.triggered) nativeDragCand = null;
  }, true);
  document.addEventListener('pointercancel', () => {
    if (nativeDragCand && !nativeDragCand.triggered) nativeDragCand = null;
  }, true);
  document.addEventListener('dragstart', e => {
    // Prevent Chromium/WebView2's built-in HTML5 image/link drag from hijacking our native OS CF_HDROP file drag!
    if (findNativeDraggableFileEl(e.target)) {
      e.preventDefault();
    }
  }, true);
  document.addEventListener('click', e => {
    if (performance.now() < suppressPathClickUntil && findNativeDraggableFileEl(e.target)) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);
  document.addEventListener('pointerover', e => {
    const pop = document.getElementById('pathActPop');
    if (pop && pop.contains(e.target)) {
      clearTimeout(pathActState.hideTimer);
      return;
    }
    const el = findHoverablePathEl(e.target);
    if (!el) return;
    clearTimeout(pathActState.hideTimer);
    if (pathActState.targetEl === el && pop?.classList.contains('open')) return;
    clearTimeout(pathActState.showTimer);
    pathActState.showTimer = setTimeout(() => {
      if (el.isConnected && el.matches(':hover')) showPathActPop(el);
    }, 180);
  }, true);
  document.addEventListener('pointerout', e => {
    const el = findHoverablePathEl(e.target);
    const pop = document.getElementById('pathActPop');
    const fromPop = pop && pop.contains(e.target);
    if (!el && !fromPop) return;
    const rel = e.relatedTarget;
    if (rel && ((pop && pop.contains(rel)) || (pathActState.targetEl && pathActState.targetEl.contains(rel)))) return;
    scheduleHidePathActPop(220);
  }, true);
  document.addEventListener('contextmenu', e => {
    const el = findHoverablePathEl(e.target);
    if (!el) return;
    e.preventDefault();
    e.stopPropagation();
    showPathActPop(el, e.clientX, e.clientY);
  });
  document.getElementById('pathActPop')?.addEventListener('click', async e => {
    const btn = e.target.closest('[data-path-act]');
    if (!btn) return;
    e.stopPropagation();
    const act = btn.dataset.pathAct;
    const rawPath = pathActState.rawPath;
    const tid = pathActState.taskId;
    hidePathActPop();
    if (!rawPath) return;
    if (act === 'open') {
      try {
        const res = await callBackend('openLocalFile', { path: rawPath, taskId: tid });
        toast('已打开文件：' + (res?.name || rawPath.split(/[\\/]/).pop()));
      } catch (err) {
        callBackend('copyText', { text: rawPath }).catch(() => navigator.clipboard?.writeText(rawPath));
        toast(`未能打开文件（已复制路径）：${err?.message || err}`, 'warn');
      }
    } else if (act === 'reveal') {
      try {
        const res = await callBackend('revealLocalFile', { path: rawPath, taskId: tid });
        toast('已在资源管理器中定位：' + (res?.name || rawPath.split(/[\\/]/).pop()));
      } catch (err) {
        toast('定位文件失败：' + (err?.message || err), 'warn');
      }
    } else if (act === 'copy') {
      try { await callBackend('copyText', { text: rawPath }); }
      catch { await navigator.clipboard?.writeText(rawPath).catch(() => {}); }
      toast('已复制路径：' + (rawPath.split(/[\\/]/).pop() || rawPath));
    }
  });

  // Staged Attachments Drag-and-Drop Reordering (#8)
  let stagedDragState = null;
  function getStagedListByScope(scope) {
    if (!scope) return null;
    if (scope === 'cp' && ui.cpModalTaskId) {
      if (!Array.isArray(ui.cpStagedByTask[ui.cpModalTaskId])) return null;
      return { list: ui.cpStagedByTask[ui.cpModalTaskId], rerender: () => updateCpStagedStripInPlace(ui.cpModalTaskId) };
    }
    if (scope.startsWith('mchat:')) {
      const tid = scope.slice(6);
      if (!tid || !Array.isArray(ui.composerStaged[tid])) return null;
      return { list: ui.composerStaged[tid], rerender: () => updateStagedStripInPlace(tid, scope) };
    }
    if (ui.selectedId && Array.isArray(ui.composerStaged[ui.selectedId])) {
      const tid = ui.selectedId;
      return { list: ui.composerStaged[tid], rerender: () => updateStagedStripInPlace(tid, 'composer') };
    }
    return null;
  }
  function clearStagedDragVisuals() {
    document.querySelectorAll('.staged-chip.is-dragging, .staged-chip.is-drag-over').forEach(el => {
      el.classList.remove('is-dragging', 'is-drag-over');
    });
  }
  document.addEventListener('dragstart', e => {
    const chip = e.target?.closest?.('.staged-chip[data-staged-scope]');
    if (!chip) return;
    stagedDragState = { scope: chip.dataset.stagedScope || '', fromIdx: Number(chip.dataset.stagedIdx) };
    if (e.dataTransfer) {
      e.dataTransfer.effectAllowed = 'move';
      try { e.dataTransfer.setData('text/x-starhelm-staged', stagedDragState.scope + ':' + stagedDragState.fromIdx); } catch {}
    }
    chip.classList.add('is-dragging');
  });
  document.addEventListener('dragover', e => {
    if (!stagedDragState) return;
    const chip = e.target?.closest?.('.staged-chip[data-staged-scope]');
    if (!chip || chip.dataset.stagedScope !== stagedDragState.scope) return;
    e.preventDefault();
    e.stopPropagation();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
    document.querySelectorAll('.staged-chip.is-drag-over').forEach(el => {
      if (el !== chip) el.classList.remove('is-drag-over');
    });
    if (Number(chip.dataset.stagedIdx) !== stagedDragState.fromIdx) {
      chip.classList.add('is-drag-over');
    }
  }, true);
  document.addEventListener('drop', e => {
    if (!stagedDragState) return;
    const chip = e.target?.closest?.('.staged-chip[data-staged-scope]');
    const st = stagedDragState;
    stagedDragState = null;
    clearStagedDragVisuals();
    e.preventDefault();
    e.stopPropagation();
    if (!chip || chip.dataset.stagedScope !== st.scope) return;
    const toIdx = Number(chip.dataset.stagedIdx);
    if (!Number.isInteger(st.fromIdx) || !Number.isInteger(toIdx) || st.fromIdx === toIdx) return;
    const ref = getStagedListByScope(st.scope);
    if (!ref || st.fromIdx < 0 || st.fromIdx >= ref.list.length || toIdx < 0 || toIdx >= ref.list.length) return;
    const [moved] = ref.list.splice(st.fromIdx, 1);
    ref.list.splice(toIdx, 0, moved);
    ref.rerender();
  }, true);
  document.addEventListener('dragend', () => {
    if (!stagedDragState) return;
    stagedDragState = null;
    clearStagedDragVisuals();
  });
  document.addEventListener('input', e => {
    if (e.target?.classList?.contains('dtp-input')) syncDateTimeInputWrap(e.target);
  });
  let _scrollMenuRaf = 0;
  document.addEventListener('scroll', e => {
    const el = e.target;
    if (!el || el.nodeType !== 1) return;
    const slashPortal = document.getElementById('termSlashPortal');
    const slashOpen = Boolean(slashPortal?.classList.contains('open') && !slashPortal.contains(el));
    const mentionPortal = document.getElementById('cmtMentionMenu');
    const mentionOpen = Boolean(mentionPortal?.classList.contains('open') && !mentionPortal.contains(el));
    if (slashOpen || mentionOpen) {
      if (!_scrollMenuRaf) {
        _scrollMenuRaf = requestAnimationFrame(() => {
          _scrollMenuRaf = 0;
          const sp = document.getElementById('termSlashPortal');
          if (sp?.classList.contains('open')) {
            if (ui.slashActiveInput?.isConnected) positionTermSlashMenu(sp, ui.slashActiveInput);
            else closeTermSlashMenu();
          }
          const mp = document.getElementById('cmtMentionMenu');
          if (mp?.classList.contains('open')) {
            const mAnchor = $('#taskCommentInput') || $('#taskCommentWysiwyg');
            if (mAnchor) positionMentionMenu(mp);
          }
        });
      }
    }
    if ((mdTipState.el?.classList.contains('open') || mdTipState.showTimer) && !mdTipState.el?.contains(el)) {
      hideMdHoverTip();
    }
    if (document.getElementById('pathActPop')?.classList.contains('open') && !document.getElementById('pathActPop')?.contains(el)) {
      hidePathActPop();
    }
    const dtpEl = document.getElementById('dtPickerPop');
    if (dtpEl?.classList.contains('open') && !dtpEl.contains(el) && dtpState.anchorEl && el.contains(dtpState.anchorEl)) {
      closeDateTimePicker();
    }
    if (el.id === 'termScreenBody' || el.id === 'streamScroll' || el.classList?.contains('m-pane-body')) {
      const prevTop = typeof el._prevScrollTop === 'number' ? el._prevScrollTop : el.scrollTop;
      const prevH = typeof el._prevScrollHeight === 'number' ? el._prevScrollHeight : el.scrollHeight;
      const isProg = performance.now() < Number(el.dataset.progScrollUntil || 0);
      el._prevScrollTop = el.scrollTop;
      el._prevScrollHeight = el.scrollHeight;
      const dist = getScrollDistBottom(el);
      if (el.id === 'termScreenBody') ui._lastTermScrollTop = el.scrollTop;
      else if (el.id === 'streamScroll') ui._lastStreamScrollTop = el.scrollTop;
      if (el.dataset.autoScrollingBottom === '1') {
        if (dist <= SCROLL_STICK_THRESHOLD) {
          delete el.dataset.autoScrollingBottom;
          setScrollStickyBottom(el, true);
        }
      } else if (dist <= SCROLL_STICK_THRESHOLD) {
        setScrollStickyBottom(el, true);
      } else if (!isProg && el.scrollTop < prevTop - 4 && el.scrollHeight >= prevH - 4) {
        setScrollStickyBottom(el, false);
      }
      syncScrollBottomBtn(el);
    }
  }, { passive: true, capture: true });
  document.addEventListener('keyup', e => {
    const tgt = e.target;
    if (!tgt || e.isComposing || ui.imeComposing) return;
    // Only re-sync caret position inside an ALREADY-OPEN slash menu on caret-navigation keys (never reopen Escape-dismissed menu!)
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight' && e.key !== 'Home' && e.key !== 'End') return;
    if (!document.getElementById('termSlashPortal')?.classList.contains('open')) return;
    if (tgt.id === 'termCmdInput' || tgt.id === 'steerInput' || tgt.dataset?.mTermInput || tgt.dataset?.mChatInput || tgt.id === 'nlDesc' || tgt.id === 'nlTitle' || tgt.id === 'pfNote') {
      updateTermSlashMenu(tgt);
    }
  });
  window.addEventListener('resize', () => {
    const slashPortal = document.getElementById('termSlashPortal');
    if (slashPortal?.classList.contains('open')) {
      if (ui.slashActiveInput?.isConnected) positionTermSlashMenu(slashPortal, ui.slashActiveInput);
      else closeTermSlashMenu();
    }
    const mentionPortal = document.getElementById('cmtMentionMenu');
    if (mentionPortal?.classList.contains('open')) positionMentionMenu(mentionPortal);
    if (mdTipState.el?.classList.contains('open') || mdTipState.showTimer) hideMdHoverTip();
  });
  document.addEventListener('paste', e => {
    if (e.defaultPrevented || getTopOpenModal()) return;
    const tgt = e.target;
    if ((tgt?.id === 'termScreenBody' && tgt.dataset.termInteractive === '1') || tgt?.dataset?.mTermBody) {
      const txt = e.clipboardData?.getData('text/plain') || '';
      if (txt) {
        e.preventDefault();
        const inp = tgt.id === 'termScreenBody'
          ? $('#termCmdInput')
          : tgt.closest('.m-pane')?.querySelector('.term-cmd-input');
        if (inp) {
          inp.focus();
          inp.value += txt;
          inp.dispatchEvent(new Event('input', { bubbles: true }));
        }
      }
    }
  });
  document.addEventListener('toggle', e => {
    const det = e.target;
    if (det && det.classList?.contains('t3-worklog') && det.dataset?.wlKey) {
      if (det.open) ui.openWorklogs.add(det.dataset.wlKey);
      else ui.openWorklogs.delete(det.dataset.wlKey);
    }
  }, true);

  // Custom Interactive Markdown Hover Popover (replaces native browser title tooltips on Markdown summaries)
  const mdTipState = { el: null, raw: '', anchor: null, showTimer: 0, hideTimer: 0 };
  function ensureMdHoverTip() {
    if (mdTipState.el && mdTipState.el.isConnected) return mdTipState.el;
    const tip = document.createElement('div');
    tip.id = 'mdHoverTip';
    tip.className = 'md-hover-tip';
    tip.setAttribute('role', 'tooltip');
    tip.innerHTML = `
      <div class="md-hover-tip-hd">
        <span>执行结论预览</span>
        <button type="button" class="t3-copy-btn" style="opacity:1" data-copy-md-tip="1">复制全文</button>
      </div>
      <div class="md-hover-tip-body"></div>`;
    tip.addEventListener('mouseenter', () => {
      if (mdTipState.hideTimer) { clearTimeout(mdTipState.hideTimer); mdTipState.hideTimer = 0; }
    });
    tip.addEventListener('mouseleave', () => scheduleHideMdTip(160));
    tip.addEventListener('click', ev => {
      const cp = ev.target.closest('[data-copy-md-tip]');
      if (cp && mdTipState.raw) {
        ev.stopPropagation();
        navigator.clipboard?.writeText(mdTipState.raw)
          .then(() => { cp.textContent = '已复制'; setTimeout(() => { if (cp.isConnected) cp.textContent = '复制全文'; }, 1200); })
          .catch(() => toast('复制失败'));
      }
    });
    document.body.appendChild(tip);
    mdTipState.el = tip;
    return tip;
  }
  function hideMdHoverTip() {
    if (mdTipState.showTimer) { clearTimeout(mdTipState.showTimer); mdTipState.showTimer = 0; }
    if (mdTipState.hideTimer) { clearTimeout(mdTipState.hideTimer); mdTipState.hideTimer = 0; }
    mdTipState.anchor = null;
    if (mdTipState.el) {
      mdTipState.el.classList.remove('is-shown');
      mdTipState.el.classList.remove('open');
    }
  }
  function scheduleHideMdTip(delayMs) {
    if (mdTipState.showTimer) { clearTimeout(mdTipState.showTimer); mdTipState.showTimer = 0; }
    if (mdTipState.hideTimer) clearTimeout(mdTipState.hideTimer);
    mdTipState.hideTimer = setTimeout(() => hideMdHoverTip(), delayMs || 180);
  }
  function showMdHoverTip(anchor, rawMd, taskId) {
    const md = String(rawMd || '').trim();
    if (!md || !anchor || !anchor.isConnected || document.querySelector('.modal-layer.open, .dock-overlay.open')) return;
    const tip = ensureMdHoverTip();
    mdTipState.raw = md;
    mdTipState.anchor = anchor;
    const body = tip.querySelector('.md-hover-tip-body');
    if (body) {
      body.innerHTML = renderMarkdown(md, taskId || '');
      hydrateInlineImages(body);
    }
    const rect = anchor.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const spaceAbove = Math.max(0, rect.top - 14);
    const spaceBelow = Math.max(0, vh - rect.bottom - 14);
    const placeAbove = spaceAbove >= 220 || spaceAbove >= spaceBelow;
    const availH = Math.max(120, Math.min(440, Math.floor((placeAbove ? spaceAbove : spaceBelow) - 8)));
    tip.style.maxHeight = `${availH}px`;
    tip.classList.add('open');
    tip.style.visibility = 'hidden';
    tip.style.left = '14px';
    tip.style.top = '14px';
    const tw = tip.offsetWidth || 620;
    const th = tip.offsetHeight || Math.min(280, availH);
    const left = Math.max(14, Math.min(rect.left, vw - tw - 14));
    const top = placeAbove
      ? Math.max(12, rect.top - th - 8)
      : Math.min(vh - th - 12, rect.bottom + 8);
    tip.style.left = `${Math.round(left)}px`;
    tip.style.top = `${Math.round(top)}px`;
    tip.style.visibility = '';
    requestAnimationFrame(() => {
      if (mdTipState.anchor === anchor && tip.classList.contains('open')) tip.classList.add('is-shown');
    });
  }
  document.addEventListener('mouseover', e => {
    const trg = e.target?.closest?.('[data-md-tip-task], [data-md-tip-raw]');
    if (!trg || document.querySelector('.modal-layer.open, .dock-overlay.open')) return;
    if (mdTipState.hideTimer) { clearTimeout(mdTipState.hideTimer); mdTipState.hideTimer = 0; }
    if (mdTipState.anchor === trg && mdTipState.el?.classList.contains('open')) return;
    if (mdTipState.showTimer) clearTimeout(mdTipState.showTimer);
    mdTipState.showTimer = setTimeout(() => {
      const tipTid = trg.dataset.mdTipTask || trg.closest('[data-dash-open-task]')?.dataset?.dashOpenTask || '';
      let rawMd = trg.dataset.mdTipRaw || '';
      if (!rawMd && tipTid) {
        const task = (ui.snap?.tasks || []).find(x => x.id === tipTid);
        rawMd = task?.summary || '';
      }
      showMdHoverTip(trg, rawMd, tipTid);
    }, 180);
  });
  document.addEventListener('mouseout', e => {
    const trg = e.target?.closest?.('[data-md-tip-task], [data-md-tip-raw]');
    if (!trg) return;
    if (trg.contains(e.relatedTarget)) return;
    if (mdTipState.el && mdTipState.el.contains(e.relatedTarget)) return;
    scheduleHideMdTip(180);
  });
  document.addEventListener('keydown', e => {
    if (e.key === 'Escape' && mdTipState.el?.classList.contains('open')) hideMdHoverTip();
  });

  // =========================================================================
  // Dynamic Subtasks (Execution List Card + Append/Remove Modal Controllers)
  // =========================================================================
  function renderExecutionListSection(t) {
    if (!t) return '';
    const canModify = isAppendableTask(t);
    const subs = Array.isArray(t.subtasks) ? t.subtasks : [];
    if (!canModify && subs.length === 0) return '';

    const count = subs.length > 0 ? subs.length : 1;
    const addBtn = canModify
      ? `<button type="button" class="sb-mini-act" data-open-append="${esc(t.id)}" title="将待派发任务追加到当前会话（也可直接拖拽到左侧任务卡）">+ 追加待办</button>`
      : '';

    let bodyHtml = '';
    if (subs.length > 0) {
      const taskMap = new Map((ui.snap?.tasks || []).map(x => [x.id, x]));
      bodyHtml = `<div class="exec-sub-list">${subs.map((sub, idx) => {
        const sid = String(sub.id || sub.taskId || '').trim();
        const isHost = Boolean(sub.isHost || sid === t.id);
        const canRemove = canModify && !isHost && subs.length > 1;
        const real = taskMap.get(sid);
        const canInspect = Boolean(real && sid !== t.id);
        const isNew = Boolean(ui.recentAppendedSubIds.has(sid));
        const srcTag = sub.srcLbl || real?.srcLbl || '待办';
        const statusTag = isHost
          ? '<span class="exec-sub-tag is-host">主任务</span>'
          : sub.done
            ? '<span class="exec-sub-tag is-done">已完成</span>'
            : sub.addedAt
              ? '<span class="exec-sub-tag is-new">动态追加</span>'
              : '';
        return `
          <div class="exec-sub-item${isHost ? ' is-host' : ''}${sub.done ? ' is-done' : ''}${isNew ? ' is-sub-enter' : ''}" data-exec-sub="${esc(sid)}">
            <span class="exec-sub-idx">${idx + 1}</span>
            <div class="exec-sub-body">
              <div class="exec-sub-title"${canInspect ? ` data-open-req="${esc(sid)}" title="点击查看「${esc(sub.title || sid)}」完整需求详情"` : ` title="${esc(sub.title || sid)}"`}>${esc(sub.title || sid)}</div>
              <div class="exec-sub-meta"><span>${esc(srcTag)}</span>${statusTag}</div>
            </div>
            ${canRemove ? `<button type="button" class="exec-sub-rm" data-open-remove-sub="${esc(t.id)}" data-sub-id="${esc(sid)}" title="移出此子任务并退回待派发">移出</button>` : ''}
          </div>`;
      }).join('')}</div>`;
    } else {
      bodyHtml = `
        <div class="exec-sub-list">
          <div class="exec-sub-item is-host">
            <span class="exec-sub-idx">1</span>
            <div class="exec-sub-body">
              <div class="exec-sub-title" title="${esc(t.title)}">${esc(t.title)}</div>
              <div class="exec-sub-meta"><span>${esc(t.srcLbl || '任务')}</span><span class="exec-sub-tag is-host">主任务</span></div>
            </div>
          </div>
          <div class="exec-sub-hint">可将左侧待办直接拖到此任务卡，或点击「+ 追加待办」在同一会话中顺带处理。</div>
        </div>`;
    }

    return `
      <div class="insp-sec">
        <div class="insp-hd"><span>执行清单（${count} 项）</span>${addBtn}</div>
        ${bodyHtml}
      </div>`;
  }

  function renderAppendModalState() {
    const st = ui.appendModal;
    const tasks = ui.snap?.tasks || [];
    const target = tasks.find(x => x.id === st.targetId);
    if (!target) return;
    const subCnt = (Array.isArray(target.subtasks) && target.subtasks.length > 0) ? target.subtasks.length : 1;
    const dotCls = target.st === 'needs_me' ? 'warn pulse' : target.st === 'paused' ? 'warn' : target.st === 'review' ? 'ok' : target.st === 'running' ? 'run pulse' : 'muted';
    const targetCard = $('#asTargetCard');
    const targetSig = `${target.id}|${target.st}|${target.bayName || ''}|${target.title}|${subCnt}`;
    if (targetCard && targetCard.dataset.sig !== targetSig) {
      targetCard.dataset.sig = targetSig;
      targetCard.innerHTML = `
        <div class="dyn-target-top">
          <span style="display:inline-flex;align-items:center;gap:6px"><i class="s-dot ${dotCls}"></i>${esc(target.bayName || '智能体')} · ${esc(ST_LBL[target.st] || target.st)}</span>
          <span>当前 ${subCnt} 项</span>
        </div>
        <div class="dyn-target-title" title="${esc(target.title)}">${esc(target.title)}</div>`;
    }

    const inboxTasks = tasks.filter(x => x.st === 'inbox' && !x.parentBatchId && !(Array.isArray(x.subtasks) && x.subtasks.length) && x.id !== target.id);
    const inboxById = new Map(inboxTasks.map(x => [x.id, x]));
    st.selectedIds = st.selectedIds.filter(id => inboxById.has(id));

    const preWrap = $('#asPreselectedWrap');
    const pickWrap = $('#asPickerWrap');
    const confirmBtn = $('#confirmAppendSub');
    if (st.mode === 'preselected' && st.selectedIds.length > 0) {
      if (preWrap) preWrap.style.display = 'flex';
      if (pickWrap) pickWrap.style.display = 'none';
      const lbl = $('#asPreselectedLbl');
      if (lbl) lbl.textContent = `本次将追加以下 ${st.selectedIds.length} 项待办`;
      const chips = $('#asPreselectedChips');
      const chipsSig = st.selectedIds.map(id => `${id}:${inboxById.get(id)?.title || ''}`).join('|');
      if (chips && chips.dataset.sig !== chipsSig) {
        chips.dataset.sig = chipsSig;
        chips.innerHTML = st.selectedIds.map(id => {
          const item = inboxById.get(id);
          return `<span class="dyn-chip"><span class="dyn-chip-title" title="${esc(item?.title || id)}">${esc(item?.title || id)}</span><button type="button" class="dyn-chip-rm" data-as-rm-chip="${esc(id)}" title="移除">✕</button></span>`;
        }).join('');
      }
    } else {
      st.mode = 'picker';
      if (preWrap) preWrap.style.display = 'none';
      if (pickWrap) pickWrap.style.display = 'flex';
      const q = String($('#asSearchInput')?.value || '').trim().toLowerCase();
      const filtered = q
        ? inboxTasks.filter(x => `${x.title || ''} ${x.srcLbl || ''} ${x.sourceRequester || ''} ${x.sourceProject || ''}`.toLowerCase().includes(q))
        : inboxTasks;
      const cntEl = $('#asPickerCount');
      if (cntEl) cntEl.textContent = `已选 ${st.selectedIds.length} 项`;
      const listEl = $('#asPickerList');
      const pickedSet = new Set(st.selectedIds);
      const listSig = `${q}||${filtered.map(x => `${x.id}:${pickedSet.has(x.id) ? 1 : 0}:${x.title || ''}:${x.due || ''}:${x.sourceRequester || ''}`).join('|')}`;
      if (listEl && listEl.dataset.sig !== listSig) {
        const prevScroll = listEl.scrollTop;
        listEl.dataset.sig = listSig;
        if (!filtered.length) {
          listEl.innerHTML = `<div class="dyn-soft-note">${inboxTasks.length ? '没有匹配的待派发任务' : '当前左侧没有可追加的待派发任务'}</div>`;
        } else {
          listEl.innerHTML = filtered.map(item => {
            const on = pickedSet.has(item.id);
            const b = srcBadge(item);
            return `
              <label class="dyn-picker-item${on ? ' is-picked' : ''}">
                <input type="checkbox" data-as-pick="${esc(item.id)}" ${on ? 'checked' : ''} />
                <span class="ri-src-pill ${b.cls}">${b.tag}</span>
                <span class="dyn-picker-title" title="${esc(item.title)}">${esc(item.title)}</span>
                <span class="dyn-picker-meta">${esc(item.due || item.sourceRequester || '')}</span>
              </label>`;
          }).join('');
        }
        if (prevScroll > 0) listEl.scrollTop = prevScroll;
      }
    }

    const hintEl = $('#asNotifyHint');
    if (hintEl) {
      if (target.st === 'queued') hintEl.textContent = '排队任务尚未启动，启动时将自动一并执行';
      else if (target.st === 'running') hintEl.textContent = '确认后将保留当前上下文并实时通知智能体';
      else if (target.st === 'review') hintEl.textContent = '确认后将自动续接原会话继续处理追加项';
      else if (target.st === 'needs_me') hintEl.textContent = '当前在等待卡点确认，追加项会写入清单与说明';
      else hintEl.textContent = '任务当前已暂停，恢复执行时将自动告知智能体';
    }
    if (confirmBtn) {
      confirmBtn.disabled = st.selectedIds.length === 0;
      confirmBtn.textContent = st.selectedIds.length > 0
        ? (target.st === 'queued' ? `确认追加 ${st.selectedIds.length} 项` : `确认追加 ${st.selectedIds.length} 项并通知智能体`)
        : '请选择至少 1 项待办';
    }
  }

  function openAppendSubtasksModal(targetTaskId, preselectedIds = []) {
    const target = (ui.snap?.tasks || []).find(x => x.id === targetTaskId);
    if (!target || !isAppendableTask(target)) {
      toast('目标任务当前不支持追加待办');
      return;
    }
    const cleanIds = [...new Set((preselectedIds || []).map(x => String(x || '').trim()).filter(id => id && id !== targetTaskId))];
    ui.appendModal = {
      targetId: targetTaskId,
      mode: cleanIds.length > 0 ? 'preselected' : 'picker',
      selectedIds: cleanIds
    };
    if ($('#asSearchInput')) $('#asSearchInput').value = '';
    if ($('#asNote')) $('#asNote').value = '';
    renderAppendModalState();
    openModalLayer($('#appendSubtaskModal'));
    setTimeout(() => {
      if (ui.appendModal.mode === 'picker') $('#asSearchInput')?.focus();
      else $('#asNote')?.focus();
    }, 30);
  }

  async function submitAppendSubtasksModal() {
    const st = ui.appendModal;
    if (!st.targetId || !st.selectedIds.length) return;
    const targetId = st.targetId;
    const addIds = [...st.selectedIds];
    const note = String($('#asNote')?.value || '').trim();
    const btn = $('#confirmAppendSub');
    await runGuardedAction('appendSub:' + targetId, btn, async () => {
      try {
        const res = await callBackend('appendSubtasks', { taskId: targetId, addTaskIds: addIds, note });
        closeModalLayer($('#appendSubtaskModal'));
        ui.batchChecked = ui.batchChecked.filter(id => !addIds.includes(id));
        addIds.forEach(id => ui.recentAppendedSubIds.add(id));
        setTimeout(() => addIds.forEach(id => ui.recentAppendedSubIds.delete(id)), 1800);
        if (res?.snapshot) setSnapshot(res.snapshot);
        const sbRow = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(targetId)}"]`);
        if (sbRow) {
          sbRow.classList.remove('just-appended-pulse');
          void sbRow.offsetWidth;
          sbRow.classList.add('just-appended-pulse');
          setTimeout(() => sbRow.classList.remove('just-appended-pulse'), 620);
        }
        toast(res?.result?.notifyHint || `已追加 ${addIds.length} 项待办到当前会话`);
      } catch (err) {
        toast('追加失败：' + (err?.message || err));
      }
    });
  }

  function syncRemoveSubtaskModalState(target) {
    if (!target) return;
    const isQueued = target.st === 'queued';
    if ($('#rsRevertWrap')) $('#rsRevertWrap').style.display = isQueued ? 'none' : 'flex';
    if ($('#rsNoteWrap')) $('#rsNoteWrap').style.display = isQueued ? 'none' : 'flex';
    const notice = $('#rsStateNotice');
    if (notice) {
      if (isQueued) notice.textContent = '该任务尚未启动，移出后将直接从排队清单剔除，不消耗智能体 token。';
      else if (target.st === 'running') notice.textContent = '移出后会立刻退回「待派发」，并实时通知运行中的智能体停止/跳过此子项。';
      else if (target.st === 'review') notice.textContent = '移出后会立刻退回「待派发」；不勾选回滚改动时不会重新唤醒智能体。';
      else if (target.st === 'needs_me') notice.textContent = '当前处于卡点等待确认，移出后将退回「待派发」并记入变更说明。';
      else notice.textContent = '当前任务已暂停，移出后将退回「待派发」，恢复执行时将通知智能体跳过。';
    }
  }

  function openRemoveSubtaskModal(targetTaskId, subtaskId) {
    const target = (ui.snap?.tasks || []).find(x => x.id === targetTaskId);
    if (!target || !isAppendableTask(target)) {
      toast('当前任务状态不支持移出子任务');
      return;
    }
    const sub = (target.subtasks || []).find(s => String(s.id || s.taskId || '') === String(subtaskId));
    if (!sub) {
      toast('未找到要移出的子任务');
      return;
    }
    if (sub.isHost || String(sub.id) === target.id) {
      toast('当前主任务正在承载运行会话，不支持直接移出');
      return;
    }
    ui.removeModal = { targetId: targetTaskId, subtaskId: String(subtaskId) };
    const preview = $('#rsPreviewCard');
    if (preview) {
      preview.innerHTML = `
        <div class="dyn-target-top">
          <span>移出子任务 · ${esc(sub.srcLbl || '待办')}</span>
          <span>原所属：${esc(target.bayName || ST_LBL[target.st] || target.st)}</span>
        </div>
        <div class="dyn-target-title" title="${esc(sub.title)}">${esc(sub.title)}</div>`;
    }
    if ($('#rsRevertChk')) $('#rsRevertChk').checked = false;
    if ($('#rsNote')) $('#rsNote').value = '';
    syncRemoveSubtaskModalState(target);
    openModalLayer($('#removeSubtaskModal'));
  }

  async function submitRemoveSubtaskModal() {
    const st = ui.removeModal;
    if (!st.targetId || !st.subtaskId) return;
    const targetId = st.targetId;
    const subtaskId = st.subtaskId;
    const revertChanges = Boolean($('#rsRevertChk')?.checked);
    const note = String($('#rsNote')?.value || '').trim();
    const btn = $('#confirmRemoveSub');
    await runGuardedAction('removeSub:' + targetId + ':' + subtaskId, btn, async () => {
      try {
        const res = await callBackend('removeSubtask', { taskId: targetId, subtaskId, note, revertChanges });
        closeModalLayer($('#removeSubtaskModal'));
        if (res?.snapshot) setSnapshot(res.snapshot);
        toast(res?.result?.notifyHint || '已移出子任务并退回待派发');
      } catch (err) {
        toast('移出失败：' + (err?.message || err));
      }
    });
  }

  $('#appendSubtaskModal')?.addEventListener('click', e => {
    if (e.target.closest('#closeAppendSubModal, #cancelAppendSub')) {
      closeModalLayer($('#appendSubtaskModal'));
      return;
    }
    if (e.target.closest('#btnAsSwitchPicker')) {
      ui.appendModal.mode = 'picker';
      renderAppendModalState();
      $('#asSearchInput')?.focus();
      return;
    }
    const rmChip = e.target.closest('[data-as-rm-chip]');
    if (rmChip) {
      const id = rmChip.dataset.asRmChip;
      ui.appendModal.selectedIds = ui.appendModal.selectedIds.filter(x => x !== id);
      if (ui.appendModal.selectedIds.length === 0) ui.appendModal.mode = 'picker';
      renderAppendModalState();
      return;
    }
    if (e.target.closest('#confirmAppendSub')) {
      submitAppendSubtasksModal();
    }
  });
  $('#asSearchInput')?.addEventListener('input', () => renderAppendModalState());
  $('#asPickerList')?.addEventListener('change', e => {
    const chk = e.target.closest('input[data-as-pick]');
    if (!chk) return;
    const id = chk.dataset.asPick;
    if (chk.checked) {
      if (!ui.appendModal.selectedIds.includes(id)) ui.appendModal.selectedIds.push(id);
    } else {
      ui.appendModal.selectedIds = ui.appendModal.selectedIds.filter(x => x !== id);
    }
    renderAppendModalState();
  });

  $('#removeSubtaskModal')?.addEventListener('click', e => {
    if (e.target.closest('#closeRemoveSubModal, #cancelRemoveSub')) {
      closeModalLayer($('#removeSubtaskModal'));
      return;
    }
    if (e.target.closest('#confirmRemoveSub')) {
      submitRemoveSubtaskModal();
    }
  });
  $('#rsNote')?.addEventListener('keydown', e => {
    if (e.key === 'Enter' && !e.ctrlKey && !e.metaKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      e.stopPropagation();
      submitRemoveSubtaskModal();
    }
  });

  refreshSnapshot();
  loadAppInfo();
  loadLocalSkills();
  // Quiet background update check 5s after boot (never blocks UI or shows errors when offline)
  setTimeout(() => { if (!ui.updateInfo) runCheckUpdate(true); }, 5000);
})();
