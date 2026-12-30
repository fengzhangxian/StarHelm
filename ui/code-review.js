// StarHelm Optional Plugin Module: Yunxiao Code Review Workspace
// Cleanly decoupled from core app.js — registers into PANEL_REGISTRY (group: 'plugin')
// and renders its own master-detail workspace + Settings pane.
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

  const DIFF_INITIAL_LINES = 900;
  const CR_SPLIT_LIMITS = {
    list:  { key: 'starhelm_cr_list_w',  cssVar: '--cr-list-w',  min: 220, max: 520, def: 316 },
    aside: { key: 'starhelm_cr_aside_w', cssVar: '--cr-aside-w', min: 256, max: 560, def: 336 },
    tree:  { key: 'starhelm_cr_tree_w',  cssVar: '--cr-tree-w',  min: 180, max: 440, def: 256 },
  };
  function loadCrSplitWidth(kind) {
    const spec = CR_SPLIT_LIMITS[kind];
    try {
      const n = Number(localStorage.getItem(spec.key));
      if (Number.isFinite(n) && n >= spec.min && n <= spec.max) return Math.round(n);
    } catch (_) {}
    return spec.def;
  }

  const S = {
    loaded: false,
    loading: false,
    loadPromise: null,
    lastLoadedAt: 0,
    lastMutationAt: 0,
    pointerDownInPanel: false,
    listScrollingUntil: 0,
    listScrollFlushTimer: null,
    itemsVersion: 0,
    itemsDigest: '',
    loadReqVersion: 0,
    syncing: false,
    submitting: false,
    stoppingId: '',
    items: [],
    stats: null,
    selectedId: '',
    filter: 'all', // all | pending | active | issues | passed
    repoFilter: '',
    authorFilter: '',
    timeFilter: '', // '' | today | yesterday | 3d | 7d | 30d | this_week | this_month | custom
    dateFrom: '',   // YYYY-MM-DD (local)
    dateTo: '',     // YYYY-MM-DD (local)
    hideClosed: false,
    search: '',
    searchComposing: false,
    listDrawerOpen: false,
    listCollapsed: (() => { try { return localStorage.getItem('starhelm_cr_list_collapsed') === '1'; } catch (_) { return false; } })(),
    asideCollapsed: (() => { try { return localStorage.getItem('starhelm_cr_aside_collapsed') === '1'; } catch (_) { return false; } })(),
    asideDrawerOpen: false,
    listW: loadCrSplitWidth('list'),
    asideW: loadCrSplitWidth('aside'),
    treeW: loadCrSplitWidth('tree'),
    summaryEditing: {}, // id -> bool
    editedAfterSubmit: {}, // id -> string (submittedAt|round snapshot when edited locally after publish)
    detailTab: 'brief', // brief | review | diff | history
    commentFormatOverride: {}, // id -> inline_and_summary | global_only
    mrDescExpanded: {}, // id -> bool
    histCollapsed: {}, // `${item.id}:${round}` -> bool (default expanded so issues are immediately visible)
    histBriefOpen: {}, // `${item.id}:${round}` -> bool
    briefHistOpen: {}, // `${item.id}:${round}` -> bool (for Change Brief tab historical rounds)
    linkEditOpenId: '',
    linkSavingIds: {}, // id -> bool
    briefGeneratingIds: {}, // id -> bool
    triggerOpen: false,
    triggerInput: '',
    triggering: false,
    rerunOpen: false,
    rerunHint: '',
    rerunningIds: {}, // id -> bool
    pendingConfirm: null, // { itemId, action, title, note, tone }
    menuOpenId: '',
    editingFindingId: '',
    addingFinding: null, // { itemId, severity, filePath, line, title, detail, suggestion }
    draftSaveTimers: {},
    dirtyDrafts: {}, // id -> { summary, findings }
    diffCache: {},   // cacheKey -> diffPreview string (bounded LRU, cap 16)
    diffLoadingKey: '',
    diffError: {},   // cacheKey -> string
    diffExpanded: {}, // id -> true when showing > DIFF_INITIAL_LINES
    diffFileCache: {}, // itemKey::filePath -> { filePath, oldPath, newFile, deleted, renamed, added, deletedLines, diff, validLines } (bounded LRU, cap 40)
    parsedDiffCache: {}, // fKey::len -> parsed diff line descriptors (bounded LRU, cap 40)
    diffFileLoadingKeys: new Set(),
    diffFileError: {}, // fileCacheKey -> string
    diffFileExpanded: {}, // fileCacheKey -> true
    selectedDiffFile: {}, // itemId -> filePath
    diffFileSearch: '',
    diffFileSearchComposing: false,
    diffFileFilter: 'all', // all | unreviewed | findings
    inlineCommentDraft: null, // { itemId, filePath, line, severity, title, suggestion }
    pendingDiffJump: null, // { filePath, line, retried? }
    pendingRefresh: false,
    eventDebounceTimer: null,
    searchDebounceTimer: 0,
    diffSearchDebounceTimer: 0,
    selectDetailRaf: 0,
    selectionFlushTimer: 0,
    escDiscardArmedKey: '',
    escDiscardArmedAt: 0,
    discardConfirming: false,
    elapsedTimer: null,
  };

  const STATUS_META = {
    queued:           { label: '排队中',   tone: 'muted',  spin: false },
    reviewing:        { label: '评审中',   tone: 'accent', spin: true  },
    awaiting_confirm: { label: '待确认',   tone: 'warn',   spin: false },
    draft_saved:      { label: '云效草稿', tone: 'warn',   spin: false },
    passed:           { label: '已通过',   tone: 'ok',     spin: false },
    commented:        { label: '已提意见', tone: 'info',   spin: false },
    rejected:         { label: '未通过',   tone: 'err',    spin: false },
    manual_taken:     { label: '已人工审', tone: 'muted',  spin: false },
    skipped:          { label: '已忽略',   tone: 'muted',  spin: false },
    closed:           { label: '已关闭',   tone: 'muted',  spin: false },
    failed:           { label: '评审失败', tone: 'err',    spin: false },
  };

  const WRITEBACK_MODES = [
    { id: 'local_only', title: '仅本地报告（推荐试跑）', desc: '只生成评审结果与可编辑草稿，由你确认后一键回写云效' },
    { id: 'draft',      title: '云效草稿模式',           desc: '有问题自动写入云效草稿评论（仅自己可见），确认后正式发布' },
    { id: 'semi_auto',  title: '半自动通过',             desc: '低风险且无问题自动 PASS；发现问题或命中高风险护栏时待你确认' },
    { id: 'full_auto',  title: '全自动回写',             desc: '无问题自动 PASS；发现问题自动按下方策略发评论或打回' },
  ];

  function isPanelActive() {
    return C()?.ui?.activePanel === 'codereview';
  }

  function diffCacheKey(item) {
    if (!item?.id) return '';
    return `${item.id}:${item.reviewRound || 0}:${item.reviewedPatchSetId || ''}:${item.headCommitSha || ''}`;
  }

  const DIFF_CACHE_CAP = 16;
  const DIFF_FILE_CACHE_CAP = 40;

  function lruSet(obj, key, val, cap) {
    if (Object.prototype.hasOwnProperty.call(obj, key)) delete obj[key];
    obj[key] = val;
    const keys = Object.keys(obj);
    while (keys.length > cap) {
      delete obj[keys.shift()];
    }
  }

  function lruGet(obj, key) {
    if (!Object.prototype.hasOwnProperty.call(obj, key)) return undefined;
    const v = obj[key];
    delete obj[key];
    obj[key] = v;
    return v;
  }

  function getCachedDiff(item) {
    if (!item) return null;
    if (item.diffPreview && String(item.diffPreview).trim()) return item.diffPreview;
    const key = diffCacheKey(item);
    const val = lruGet(S.diffCache, key);
    return val !== undefined ? val : null;
  }

  function relTime(iso) {
    if (!iso) return '';
    const t = Date.parse(iso);
    if (!Number.isFinite(t)) return '';
    const diff = Math.max(0, Math.floor((Date.now() - t) / 1000));
    if (diff < 60) return '刚刚';
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
    return `${Math.floor(diff / 86400)} 天前`;
  }

  function fmtDur(ms) {
    const n = Number(ms || 0);
    if (n <= 0) return '';
    if (n < 1000) return `${n}ms`;
    const s = n / 1000;
    return s < 60 ? `${s.toFixed(1)}s` : `${Math.floor(s / 60)}m${Math.round(s % 60)}s`;
  }

  function fmtElapsedFromISO(iso) {
    if (!iso) return '';
    const t = Date.parse(iso);
    if (!Number.isFinite(t)) return '';
    const sec = Math.max(0, Math.floor((Date.now() - t) / 1000));
    if (sec < 60) return `${sec}s`;
    return `${Math.floor(sec / 60)}m${String(sec % 60).padStart(2, '0')}s`;
  }

  function splitFindingPath(fp) {
    const clean = String(fp || '').replace(/\\/g, '/').replace(/^\/+/, '');
    if (!clean) return { fileName: '', shortDir: '', fullPath: '' };
    const parts = clean.split('/').filter(Boolean);
    const fileName = parts.pop() || clean;
    const dir = parts.join('/');
    let shortDir = dir;
    if (dir.length > 34 && parts.length > 2) {
      shortDir = `…/${parts.slice(-2).join('/')}`;
    }
    return { fileName, shortDir, fullPath: clean };
  }

  function stripMdPreview(md) {
    return String(md || '')
      .replace(/```[\s\S]*?```/g, ' ')
      .replace(/!\[[^\]]*\]\([^)]*\)/g, '')
      .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
      .replace(/^#+\s*/gm, '')
      .replace(/[`*_>#~|]/g, '')
      .replace(/\s+/g, ' ')
      .trim();
  }

  const LINKED_EMPTY_SECTION_LABEL_SRC = '(?:前置条件|复现步骤|预期结果|实际结果|问题描述|需求背景|背景|修改说明|改动说明|验收标准|影响范围|补充说明|备注)';
  const LINKED_EMPTY_LINE_RE = new RegExp(`^\\s*#{0,6}\\s*(?:\\*{1,2}|_{1,2})?${LINKED_EMPTY_SECTION_LABEL_SRC}(?:\\*{1,2}|_{1,2})?\\s*[：:]?\\s*$`, 'gm');
  const LINKED_EMPTY_INLINE_RE = new RegExp(`(^|[\\s。；;，,、|])${LINKED_EMPTY_SECTION_LABEL_SRC}\\s*[：:]\\s*(?:[-—–·、，,；;]\\s*)*(?=(?:${LINKED_EMPTY_SECTION_LABEL_SRC}\\s*[：:]|$))`, 'g');

  function cleanLinkedTaskPreview(raw) {
    const pre = String(raw || '').replace(LINKED_EMPTY_LINE_RE, '');
    let s = stripMdPreview(pre);
    if (!s) return '';
    for (let i = 0; i < 16; i++) {
      const next = s.replace(LINKED_EMPTY_INLINE_RE, '$1').replace(/\s+/g, ' ').trim();
      if (next === s) break;
      s = next;
    }
    s = s.replace(/^[\s\-—–·•:：;；,，、|]+|[\s\-—–·•:：;；,，、|]+$/g, '').trim();
    const realChars = s.replace(/[\s\-—–·•:：;；,，.。!！?？()（）\[\]【】/\\|]+/g, '');
    if (realChars.length < 4) return '';
    return s;
  }

  const CR_MD_CACHE = new Map();
  const CR_MD_CACHE_MAX = 300;

  function renderMdSafe(raw) {
    const txt = String(raw || '').trim();
    if (!txt) return '';
    const cached = CR_MD_CACHE.get(txt);
    if (cached !== undefined) return cached;
    const fn = C()?.renderMarkdown;
    if (typeof fn !== 'function') {
      return esc(txt).replace(/\n/g, '<br>');
    }
    let out = '';
    try { out = fn(txt); } catch (_) { out = ''; }
    if (!out) return esc(txt).replace(/\n/g, '<br>');
    if (CR_MD_CACHE.size >= CR_MD_CACHE_MAX) {
      const oldest = CR_MD_CACHE.keys().next().value;
      if (oldest !== undefined) CR_MD_CACHE.delete(oldest);
    }
    CR_MD_CACHE.set(txt, out);
    return out;
  }

  function ensureElapsedTimer() {
    const hasRunning = isPanelActive() && S.items.some(x => x.status === 'reviewing');
    if (hasRunning && !S.elapsedTimer) {
      S.elapsedTimer = setInterval(() => {
        if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
        if (!isPanelActive()) {
          clearInterval(S.elapsedTimer);
          S.elapsedTimer = null;
          return;
        }
        const nodes = document.querySelectorAll('.cr-elapsed[data-cr-started-at]');
        if (!nodes.length) return;
        nodes.forEach(el => {
          const v = fmtElapsedFromISO(el.dataset.crStartedAt);
          if (v) el.textContent = v;
        });
      }, 1000);
    } else if (!hasRunning && S.elapsedTimer) {
      clearInterval(S.elapsedTimer);
      S.elapsedTimer = null;
    }
  }

  function listUniqueReposWithCounts() {
    const map = new Map();
    S.items.forEach(it => {
      const r = String(it.repoName || it.repoId || '').trim();
      if (r) map.set(r, (map.get(r) || 0) + 1);
    });
    return [...map.entries()]
      .sort((a, b) => a[0].localeCompare(b[0]))
      .map(([name, count]) => ({ name, count }));
  }

  function listUniqueAuthorsWithCounts() {
    const map = new Map();
    S.items.forEach(it => {
      const name = String(it.authorName || '').trim();
      if (name) map.set(name, (map.get(name) || 0) + 1);
    });
    return [...map.entries()]
      .sort((a, b) => (b[1] - a[1]) || a[0].localeCompare(b[0], 'zh-CN'))
      .map(([name, count]) => ({ name, count }));
  }

  function getItemTimestampMs(it) {
    const raw = it?.updatedAt || it?.mrUpdatedAt || it?.lastReviewedAt || it?.createdAt || '';
    if (!raw) return 0;
    const ms = Date.parse(raw);
    return Number.isFinite(ms) ? ms : 0;
  }

  function formatLocalDateYMD(ms) {
    if (!ms) return '';
    const d = new Date(ms);
    if (Number.isNaN(d.getTime())) return '';
    const y = d.getFullYear();
    const m = String(d.getMonth() + 1).padStart(2, '0');
    const day = String(d.getDate()).padStart(2, '0');
    return `${y}-${m}-${day}`;
  }

  function parseLocalDateStartMs(ymd) {
    const m = String(ymd || '').trim().match(/^(\d{4})-(\d{2})-(\d{2})$/);
    if (!m) return 0;
    return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])).getTime();
  }

  function getTimeFilterBounds(mode, dateFrom, dateTo) {
    if (!mode) return null;
    const now = new Date();
    const nowMs = now.getTime();
    const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
    const DAY = 86400000;
    if (mode === 'today') return { startMs: startOfToday, endMs: Infinity };
    if (mode === 'yesterday') return { startMs: startOfToday - DAY, endMs: startOfToday };
    if (mode === '3d') return { startMs: nowMs - 3 * DAY, endMs: Infinity };
    if (mode === '7d') return { startMs: nowMs - 7 * DAY, endMs: Infinity };
    if (mode === '30d') return { startMs: nowMs - 30 * DAY, endMs: Infinity };
    if (mode === 'this_week') {
      const dow = (now.getDay() + 6) % 7;
      return { startMs: startOfToday - dow * DAY, endMs: Infinity };
    }
    if (mode === 'this_month') {
      return { startMs: new Date(now.getFullYear(), now.getMonth(), 1).getTime(), endMs: Infinity };
    }
    if (mode === 'custom') {
      const fromMs = parseLocalDateStartMs(dateFrom);
      const toStartMs = parseLocalDateStartMs(dateTo);
      if (!fromMs && !toStartMs) return null;
      return {
        startMs: fromMs || -Infinity,
        endMs: toStartMs ? (toStartMs + DAY) : Infinity,
      };
    }
    return null;
  }

  function hasActiveFacetFilters() {
    return Boolean(String(S.search || '').trim() || S.authorFilter || S.timeFilter || S.repoFilter);
  }

  function hasActiveListFilters() {
    return Boolean(hasActiveFacetFilters() || S.filter !== 'all' || S.hideClosed);
  }

  function getOrderedFindings(item) {
    const list = Array.isArray(item?.findings) ? item.findings : [];
    return list.map((f, fIdx) => ({ f, fIdx })).sort((a, b) => {
      const aBlk = a.f?.severity === 'blocker' ? 0 : 1;
      const bBlk = b.f?.severity === 'blocker' ? 0 : 1;
      if (aBlk !== bBlk) return aBlk - bBlk;
      return a.fIdx - b.fIdx;
    });
  }

  function splitDiffCodeSign(code) {
    const s = String(code ?? '');
    if (s.startsWith('+') || s.startsWith('-')) {
      return { sign: s[0], rest: s.slice(1) };
    }
    if (s.startsWith(' ')) {
      return { sign: ' ', rest: s.slice(1) };
    }
    return { sign: '', rest: s };
  }

  function mergeItemsPreservingDrafts(incoming) {
    const list = Array.isArray(incoming) ? incoming : [];
    return list.map(it => {
      const dirty = S.dirtyDrafts[it.id];
      if (!dirty) return it;
      return {
        ...it,
        summary: dirty.summary,
        findings: dirty.findings,
      };
    });
  }

  function getSelectedItem() {
    if (!S.items.length) return null;
    if (S.selectedId) {
      const hit = S.items.find(x => x.id === S.selectedId);
      if (hit) return hit;
    }
    return filteredItems()[0] || S.items[0] || null;
  }

  function baseFilteredItems() {
    const tokens = String(S.search || '').trim().toLowerCase().split(/\s+/).filter(Boolean);
    const bounds = getTimeFilterBounds(S.timeFilter, S.dateFrom, S.dateTo);
    return S.items.filter(it => {
      if (S.repoFilter && String(it.repoName || it.repoId || '') !== S.repoFilter) return false;
      if (S.authorFilter && String(it.authorName || '').trim() !== S.authorFilter) return false;
      let tsMs = 0;
      if (bounds || tokens.length) {
        tsMs = getItemTimestampMs(it);
      }
      if (bounds) {
        if (!tsMs || tsMs < bounds.startMs || tsMs >= bounds.endMs) return false;
      }
      if (tokens.length) {
        const ymd = formatLocalDateYMD(tsMs);
        const hay = `${it.repoName || ''} #${it.localId || ''} ${it.localId || ''} ${it.title || ''} ${it.displayTitle || ''} ${it.authorName || ''} ${it.sourceBranch || ''} ${it.targetBranch || ''} ${it.linkedWorkitemSerial || ''} ${it.linkedWorkitemTitle || ''} ${ymd}`.toLowerCase();
        for (const tok of tokens) {
          if (!hay.includes(tok)) return false;
        }
      }
      return true;
    });
  }

  function filteredItems() {
    return baseFilteredItems().filter(it => {
      if (S.filter === 'pending' && !['awaiting_confirm', 'draft_saved', 'failed'].includes(it.status)) return false;
      if (S.filter === 'active' && !['queued', 'reviewing'].includes(it.status)) return false;
      if (S.filter === 'issues' && !(it.verdict === 'issues' || ['commented', 'rejected'].includes(it.status))) return false;
      if (S.filter === 'passed' && it.status !== 'passed') return false;
      if (S.filter === 'all' && S.hideClosed && (it.status === 'closed' || it.status === 'skipped')) return false;
      return true;
    });
  }

  function diffFileCacheKey(item, filePath) {
    if (!item?.id || !filePath) return '';
    return `${item.id}:${item.headCommitSha || item.reviewRound || 0}::${normDiffPath(filePath)}`;
  }

  function normDiffPath(p) {
    return String(p || '').trim().replace(/\\/g, '/').replace(/^\.\//, '').replace(/^\/+/, '');
  }

  function reviewedStorageKey(item) {
    if (!item?.id) return '';
    return `starhelm.cr.reviewed:${item.id}:${item.headCommitSha || item.reviewRound || 0}`;
  }

  function getReviewedFilesSet(item) {
    const key = reviewedStorageKey(item);
    if (!key) return new Set();
    try {
      const raw = localStorage.getItem(key);
      if (!raw) return new Set();
      const arr = JSON.parse(raw);
      return new Set(Array.isArray(arr) ? arr.map(normDiffPath) : []);
    } catch (_) {
      return new Set();
    }
  }

  function setFileReviewed(item, filePath, checked) {
    const key = reviewedStorageKey(item);
    const norm = normDiffPath(filePath);
    if (!key || !norm) return;
    const set = getReviewedFilesSet(item);
    if (checked) set.add(norm);
    else set.delete(norm);
    try {
      localStorage.setItem(key, JSON.stringify([...set]));
    } catch (_) {}
  }

  function resolveDiffFileForItem(item, wantPath) {
    const files = Array.isArray(item?.files) ? item.files : [];
    if (!files.length) return '';
    if (wantPath) {
      const wn = normDiffPath(wantPath).toLowerCase();
      const exact = files.find(f => normDiffPath(f.path).toLowerCase() === wn);
      if (exact) return exact.path;
      const suf = files.find(f => {
        const fn = normDiffPath(f.path).toLowerCase();
        return fn.endsWith('/' + wn) || wn.endsWith('/' + fn);
      });
      if (suf) return suf.path;
    }
    const prev = S.selectedDiffFile[item.id];
    if (prev && files.some(f => f.path === prev)) return prev;
    return files[0].path;
  }

  function extractSingleFileFromPreview(diffText, filePath) {
    if (!diffText || !filePath) return '';
    const want = normDiffPath(filePath).toLowerCase();
    const lines = String(diffText).split('\n');
    let capturing = false;
    const out = [];
    for (let i = 0; i < lines.length; i++) {
      const ln = lines[i];
      if (ln.startsWith('=== FILE:')) {
        if (capturing) break;
        const rawLabel = ln.replace(/^=== FILE:\s*/, '').replace(/\s*===$/, '');
        const cleanFile = rawLabel
          .replace(/\s*\(\+\d+\s*\/\s*-\d+\)\s*$/, '')
          .replace(/\s*\[(?:新增|删除|重命名自 [^\]]+|单测文件省略详情[^\]]*)\]\s*$/, '')
          .trim();
        const cn = normDiffPath(cleanFile).toLowerCase();
        if (cn === want || cn.endsWith('/' + want) || want.endsWith('/' + cn)) {
          capturing = true;
          out.push(ln);
        }
        continue;
      }
      if (capturing) out.push(ln);
    }
    return out.join('\n').trim();
  }

  function patchDiffViewerBodyInDOM(item, filePath) {
    if (!item || S.detailTab !== 'diff' || S.selectedId !== item.id) return false;
    const body = document.querySelector('.cr-detail-col .cr-diff-viewer-body');
    if (!body) return false;
    const curSel = resolveDiffFileForItem(item, S.selectedDiffFile[item.id]);
    if (curSel && filePath && normDiffPath(curSel).toLowerCase() !== normDiffPath(filePath).toLowerCase()) {
      return true;
    }
    const fKey = diffFileCacheKey(item, filePath);
    const fileDiffObj = Object.prototype.hasOwnProperty.call(S.diffFileCache, fKey) ? S.diffFileCache[fKey] : null;
    const isWorking = item.status === 'queued' || item.status === 'reviewing';
    body.innerHTML = renderSingleFileDiffHTML(item, filePath, fileDiffObj, isWorking);
    body.scrollTop = 0;
    return true;
  }

  async function ensureFileDiffLoaded(item, filePath) {
    if (!item?.id || !filePath) return;
    const key = diffFileCacheKey(item, filePath);
    if (Object.prototype.hasOwnProperty.call(S.diffFileCache, key)) return;
    if (S.diffFileLoadingKeys.has(key)) return;
    S.diffFileLoadingKeys.add(key);
    delete S.diffFileError[key];
    if (!patchDiffViewerBodyInDOM(item, filePath)) updateDetailDOM();
    try {
      const res = await C()?.callBackend?.('getCodeReviewFileDiff', { id: item.id, filePath });
      if (res?.file) {
        lruSet(S.diffFileCache, key, res.file, DIFF_FILE_CACHE_CAP);
      } else {
        throw new Error('未返回文件 Diff 内容');
      }
    } catch (err) {
      const fallbackDiff = extractSingleFileFromPreview(getCachedDiff(item), filePath);
      if (fallbackDiff) {
        lruSet(S.diffFileCache, key, { filePath, diff: fallbackDiff, validLines: [] }, DIFF_FILE_CACHE_CAP);
      } else {
        const humanize = window.StarHelmCore?.humanizeErrorText;
        S.diffFileError[key] = typeof humanize === 'function' ? humanize(err) : (err?.message || String(err));
      }
    } finally {
      S.diffFileLoadingKeys.delete(key);
      if (isPanelActive() && S.detailTab === 'diff' && S.selectedId === item.id) {
        if (!patchDiffViewerBodyInDOM(item, filePath)) updateDetailDOM();
        flushPendingDiffJump();
      }
    }
  }

  async function ensureDiffLoaded(item) {
    if (!item?.id) return;
    const files = Array.isArray(item.files) ? item.files : [];
    if (files.length > 0) {
      const targetFile = resolveDiffFileForItem(item, S.pendingDiffJump?.filePath || S.selectedDiffFile[item.id]);
      if (targetFile) {
        S.selectedDiffFile[item.id] = targetFile;
        await ensureFileDiffLoaded(item, targetFile);
      }
      return;
    }
    const key = diffCacheKey(item);
    if (getCachedDiff(item) !== null) return;
    if (S.diffLoadingKey === key) return;
    S.diffLoadingKey = key;
    delete S.diffError[key];
    updateDetailDOM();
    try {
      const res = await C()?.callBackend?.('getCodeReview', { id: item.id });
      const full = res?.item;
      if (!full) {
        throw new Error('未返回评审 Diff 数据');
      }
      const text = typeof full.diffPreview === 'string' ? full.diffPreview : '';
      delete S.diffError[key];
      lruSet(S.diffCache, key, text, DIFF_CACHE_CAP);
    } catch (err) {
      const humanize = window.StarHelmCore?.humanizeErrorText;
      const msg = typeof humanize === 'function'
        ? humanize(err)
        : ((err && err.message) ? String(err.message) : '加载 Diff 失败');
      S.diffError[key] = msg || '加载 Diff 失败';
    } finally {
      if (S.diffLoadingKey === key) S.diffLoadingKey = '';
      if (isPanelActive() && S.detailTab === 'diff' && S.selectedId === item.id) {
        updateDetailDOM();
        flushPendingDiffJump();
      }
    }
  }

  function flushPendingDiffJump() {
    const req = S.pendingDiffJump;
    if (!req || S.detailTab !== 'diff') return;
    const box = document.querySelector('.cr-diff-box');
    if (!box) return;

    const targetLine = Number(req.line || 0);
    const normReqFile = req.filePath ? normDiffPath(req.filePath).toLowerCase() : '';
    let targetEl = null;
    if (targetLine > 0) {
      const candidates = [...box.querySelectorAll(`.cr-diff-line[data-cr-diff-line="${targetLine}"]`)];
      if (candidates.length === 1) {
        targetEl = candidates[0];
      } else if (candidates.length > 1 && normReqFile) {
        targetEl = candidates.find(el => {
          const f = normDiffPath(el.dataset.crDiffFile || '').toLowerCase();
          return f === normReqFile || f.endsWith('/' + normReqFile) || normReqFile.endsWith('/' + f);
        }) || candidates[0];
      }
      if (!targetEl && !req.retried) {
        const cur = getSelectedItem();
        const selFile = cur ? S.selectedDiffFile[cur.id] : '';
        const fKey = cur && selFile ? diffFileCacheKey(cur, selFile) : '';
        if (fKey && !S.diffFileExpanded[fKey] && box.querySelector('[data-cr-expand-file-diff]')) {
          S.diffFileExpanded[fKey] = true;
          S.pendingDiffJump = { ...req, retried: true };
          updateDetailDOM();
          requestAnimationFrame(() => flushPendingDiffJump());
          return;
        }
        if (cur && !S.diffExpanded[cur.id] && box.querySelector('[data-cr-expand-diff]')) {
          S.diffExpanded[cur.id] = true;
          S.pendingDiffJump = { ...req, retried: true };
          updateDetailDOM();
          requestAnimationFrame(() => flushPendingDiffJump());
          return;
        }
      }
    }
    S.pendingDiffJump = null;
    if (!targetEl && normReqFile) {
      const headers = [...box.querySelectorAll('.cr-diff-file-hd')];
      targetEl = headers.find(hd => {
        const p = normDiffPath(hd.dataset.crDiffFile).toLowerCase();
        return p === normReqFile || p.endsWith('/' + normReqFile) || normReqFile.endsWith('/' + p);
      }) || null;
    }
    if (targetEl) {
      targetEl.scrollIntoView({ behavior: 'smooth', block: 'center' });
      if (targetEl.classList.contains('cr-diff-line')) {
        targetEl.classList.add('is-jump-hi');
        setTimeout(() => targetEl.classList.remove('is-jump-hi'), 2400);
      }
    }
  }

  function applyStats(stats) {
    if (!stats || typeof stats !== 'object') return;
    S.stats = stats;
    C()?.updateCodeReviewStats?.(stats);
  }

  function computeItemsDigest(items) {
    const list = Array.isArray(items) ? items : [];
    const parts = new Array(list.length);
    for (let i = 0; i < list.length; i++) {
      const it = list[i];
      const fLen = Array.isArray(it?.findings) ? it.findings.length : 0;
      const hLen = Array.isArray(it?.history) ? it.history.length : 0;
      parts[i] = `${it?.id || ''}|${it?.status || ''}|${it?.verdict || ''}|${it?.stage || ''}|${it?.reviewRound || 0}|${it?.updatedAt || it?.mrUpdatedAt || ''}|${it?.headCommitSha || ''}|${fLen}|${hLen}|${it?.title || ''}|${it?.reviewerHostId || ''}|${it?.linkedWorkitemSerial || ''}`;
    }
    return parts.join('\n');
  }

  function commitItemsFromMutation(items) {
    S.lastMutationAt = Date.now();
    S.items = mergeItemsPreservingDrafts(items);
    S.itemsDigest = computeItemsDigest(S.items);
    S.itemsVersion++;
  }

  async function loadReviews(force = false) {
    const core = C();
    if (!core?.callBackend) return;
    if (S.loading && !force) {
      return S.loadPromise || undefined;
    }
    const myLoadVersion = ++S.loadReqVersion;
    const baseItemsVersion = S.itemsVersion;
    const wasLoaded = S.loaded;
    S.loading = true;
    const p = (async () => {
      try {
        const res = await core.callBackend('listCodeReviews', {});
        if (baseItemsVersion !== S.itemsVersion) return;
        const merged = mergeItemsPreservingDrafts(res?.items);
        const nextDigest = computeItemsDigest(merged);
        const itemsChanged = !wasLoaded || nextDigest !== S.itemsDigest;
        S.items = merged;
        if (itemsChanged) {
          S.itemsDigest = nextDigest;
          S.itemsVersion++;
        }
        applyStats(res?.stats);
        S.loaded = true;
        S.lastLoadedAt = Date.now();
        if (!S.selectedId && S.items.length) {
          S.selectedId = S.items[0].id;
        } else if (S.selectedId && !S.items.some(x => x.id === S.selectedId)) {
          S.selectedId = S.items[0]?.id || '';
        }
      } catch (err) {
        if (force && myLoadVersion === S.loadReqVersion) {
          core.toast?.('加载代码评审失败：' + (err?.message || err), 'warn');
        }
      } finally {
        if (myLoadVersion === S.loadReqVersion) {
          S.loading = false;
          S.loadPromise = null;
          rerenderIfActive(false);
        }
      }
    })();
    S.loadPromise = p;
    return p;
  }

  async function syncReviews() {
    const core = C();
    if (!core?.callBackend || S.syncing) return;
    S.syncing = true;
    rerenderIfActive(true);
    try {
      const res = await core.callBackend('syncCodeReviews', {});
      commitItemsFromMutation(res?.items || S.items);
      applyStats(res?.stats);
      S.loaded = true;
      if (!S.selectedId && S.items.length) S.selectedId = S.items[0].id;
      core.toast?.('已完成云效待评审 MR 同步');
    } catch (err) {
      core.toast?.('同步 MR 失败：' + (err?.message || err), 'warn');
    } finally {
      S.syncing = false;
      rerenderIfActive(true);
    }
  }

  async function triggerManualMR() {
    const core = C();
    if (S.triggering) return;
    const raw = String(S.triggerInput || '').trim();
    if (!raw) {
      core?.toast?.('请输入云效 MR 链接或「仓库名 #编号」（如 bffoona #245）', 'warn');
      return;
    }
    S.triggering = true;
    const submitBtn = document.querySelector('[data-cr-submit-trigger]');
    if (submitBtn) {
      submitBtn.disabled = true;
      submitBtn.textContent = '提交中…';
    }
    try {
      const res = await core.callBackend('triggerCodeReview', { input: raw });
      if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
      applyStats(res?.stats);
      if (res?.item?.id) S.selectedId = res.item.id;
      S.triggerOpen = false;
      S.triggerInput = '';
      S.detailTab = 'brief';
      core.toast?.(`已加入评审队列：${res?.item?.displayTitle || raw}`);
      rerenderIfActive(true);
    } catch (err) {
      const humanize = window.StarHelmCore?.humanizeErrorText;
      const msg = typeof humanize === 'function' ? humanize(err) : (err?.message || err);
      core?.toast?.('发起评审失败：' + msg, 'warn');
    } finally {
      S.triggering = false;
      if (submitBtn && submitBtn.isConnected) {
        submitBtn.disabled = false;
        submitBtn.textContent = '开始评审';
      }
    }
  }

  function scheduleDraftSave(item) {
    if (!item?.id) return;
    const id = item.id;
    S.dirtyDrafts[id] = { summary: item.summary || '', findings: item.findings || [] };
    clearTimeout(S.draftSaveTimers[id]);
    S.draftSaveTimers[id] = setTimeout(async () => {
      await flushDraftSave(id);
    }, 500);
  }

  function cancelPendingDraftSave(id) {
    if (!id) return;
    clearTimeout(S.draftSaveTimers[id]);
    delete S.draftSaveTimers[id];
    delete S.dirtyDrafts[id];
  }

  async function flushDraftSave(id) {
    clearTimeout(S.draftSaveTimers[id]);
    delete S.draftSaveTimers[id];
    const dirty = S.dirtyDrafts[id];
    if (!dirty) return;
    try {
      await C()?.callBackend?.('saveCodeReviewDraft', {
        id,
        summary: dirty.summary,
        findings: dirty.findings,
      });
      if (S.dirtyDrafts[id] === dirty) {
        delete S.dirtyDrafts[id];
      }
    } catch (err) {
      C()?.toast?.('草稿自动保存失败，已保留本地编辑：' + (err?.message || err), 'warn');
    }
  }

  async function stopReview(id) {
    const core = C();
    if (!id || S.stoppingId === id) return;
    S.stoppingId = id;
    updateDetailDOM();
    try {
      const res = await core.callBackend('stopCodeReview', { id });
      if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
      applyStats(res?.stats);
      core.toast?.('已停止本次评审');
    } catch (err) {
      core.toast?.('停止评审失败：' + (err?.message || err), 'warn');
    } finally {
      if (S.stoppingId === id) S.stoppingId = '';
      rerenderIfActive(true);
    }
  }

  function requestActionConfirm(item, action) {
    if (!item?.id) return;
    const findings = Array.isArray(item.findings) ? item.findings : [];
    const includedCnt = findings.filter(f => f.included !== false).length;
    const blockerCnt = findings.filter(f => f.included !== false && f.severity === 'blocker').length;
    if (action === 'PASS') {
      const warnings = [];
      if (blockerCnt > 0) warnings.push(`当前仍有 ${blockerCnt} 条「需修改」意见`);
      else if (includedCnt > 0) warnings.push(`当前勾选了 ${includedCnt} 条评审意见`);
      if (item.highRisk) warnings.push('命中高风险护栏');
      const note = warnings.length
        ? `${warnings.join(' · ')}，仍要向云效提交评审通过（PASS）吗？`
        : '确认向云效提交评审通过（PASS）？';
      S.pendingConfirm = {
        itemId: item.id,
        action: 'PASS',
        title: '确认通过 (PASS)',
        note,
        tone: warnings.length ? 'warn' : 'primary',
      };
    } else if (action === 'NOT_PASS') {
      const pub = getPublishSummary(item);
      S.pendingConfirm = {
        itemId: item.id,
        action: 'NOT_PASS',
        title: pub.allPublished ? '确认重复提交不通过？' : '确认提交不通过 (NOT_PASS)',
        note: pub.allPublished
          ? `当前勾选的 ${includedCnt} 条意见均已发布到云效，确认要再次提交「不通过」吗？`
          : `将向云效提交「不通过」并阻塞合并${includedCnt > 0 ? `，同时附带 ${includedCnt} 条已勾选意见` : ''}。`,
        tone: pub.allPublished ? 'warn' : 'danger',
      };
    } else if (action === 'COMMENT_ONLY') {
      const pub = getPublishSummary(item);
      const title = item.status === 'draft_saved'
        ? '确认正式发布草稿'
        : (pub.allPublished
          ? '确认重复发布意见？'
          : (pub.isAlreadySubmitted && pub.unpublishedCnt > 0
            ? '确认补充发布意见'
            : (pub.isAlreadySubmitted ? '确认更新并重新发布' : '确认发布评审意见')));
      const note = pub.allPublished
        ? `当前${includedCnt > 0 ? `勾选的 ${includedCnt} 条意见与评审总结` : '评审总结'}均已发布到云效，确认要再次发布吗？`
        : (pub.isAlreadySubmitted && pub.unpublishedCnt > 0
          ? `将向云效补充发布 ${pub.unpublishedCnt} 条未发意见（已发条目自动去重）与评审总结。`
          : `将向云效发布${includedCnt > 0 ? ` ${includedCnt} 条已勾选意见与` : ''}评审总结（不改变通过状态）。`);
      S.pendingConfirm = {
        itemId: item.id,
        action: 'COMMENT_ONLY',
        title,
        note,
        tone: pub.allPublished ? 'warn' : 'primary',
      };
    } else if (action === 'dismiss') {
      S.pendingConfirm = {
        itemId: item.id,
        action: 'dismiss',
        title: '确认忽略此 MR',
        note: '忽略后将不再自动跟进此 MR，需要时仍可手动点击重新评审。',
        tone: 'warn',
      };
    } else if (action === 'delete') {
      S.pendingConfirm = {
        itemId: item.id,
        action: 'delete',
        title: '确认删除本地记录',
        note: '仅删除星舵本地评审记录，不会影响云效上的 MR 或已发布评论。',
        tone: 'danger',
      };
    } else {
      return;
    }
    S.menuOpenId = '';
    S.rerunOpen = false;
    updateDetailDOM();
  }

  async function executePendingConfirm() {
    const req = S.pendingConfirm;
    if (!req) return;
    const item = S.items.find(x => x.id === req.itemId) || getSelectedItem();
    S.pendingConfirm = null;
    if (!item) { updateDetailDOM(); return; }
    if (req.action === 'PASS' || req.action === 'NOT_PASS' || req.action === 'COMMENT_ONLY') {
      await submitReview(item, req.action, false);
    } else if (req.action === 'dismiss') {
      cancelPendingDraftSave(item.id);
      try {
        const res = await C().callBackend('dismissCodeReview', { id: item.id });
        if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
        applyStats(res?.stats);
        C()?.toast?.('已忽略该 MR');
        rerenderIfActive(true);
      } catch (err) { C()?.toast?.('操作失败：' + (err?.message || err), 'warn'); updateDetailDOM(); }
    } else if (req.action === 'delete') {
      cancelPendingDraftSave(item.id);
      try {
        const res = await C().callBackend('deleteCodeReview', { id: item.id });
        if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
        applyStats(res?.stats);
        C()?.toast?.('已删除评审记录');
        rerenderIfActive(true);
      } catch (err) { C()?.toast?.('删除失败：' + (err?.message || err), 'warn'); updateDetailDOM(); }
    }
  }

  async function submitReview(item, opinion, asDraft = false) {
    const core = C();
    if (!item?.id || S.submitting) return;
    clearTimeout(S.draftSaveTimers[item.id]);
    delete S.draftSaveTimers[item.id];
    const submittedDraft = S.dirtyDrafts[item.id] || { summary: item.summary || '', findings: item.findings || [] };
    S.dirtyDrafts[item.id] = submittedDraft;
    S.submitting = true;
    updateDetailDOM();
    const cfgFmt = core?.ui?.snap?.settings?.codeReview?.commentFormat || 'inline_and_summary';
    const fmt = S.commentFormatOverride[item.id] || cfgFmt;
    try {
      const res = await core.callBackend('submitCodeReview', {
        id: item.id,
        opinion,
        summary: submittedDraft.summary,
        findings: submittedDraft.findings,
        commentFormat: fmt,
        asDraft: Boolean(asDraft),
      });
      if (S.dirtyDrafts[item.id] === submittedDraft) {
        delete S.dirtyDrafts[item.id];
      }
      if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
      applyStats(res?.stats);
      delete S.summaryEditing[item.id];
      delete S.editedAfterSubmit[item.id];
      const msg = asDraft
        ? '已保存草稿评论到云效'
        : (opinion === 'PASS' ? '已提交云效评审通过（PASS）' : (opinion === 'NOT_PASS' ? '已提交云效不通过（NOT_PASS）' : '已发布评审意见到云效'));
      core.toast?.(msg);
    } catch (err) {
      core.toast?.('回写云效失败：' + (err?.message || err), 'warn');
    } finally {
      S.submitting = false;
      rerenderIfActive(true);
    }
  }

  function renderInlineComposerHTML(draft) {
    const isBlocker = draft.severity === 'blocker';
    return `
      <div class="cr-diff-inline-composer" data-cr-inline-composer="1">
        <div class="cr-diff-ic-hd">
          <span class="cr-mono-chip">L${draft.line}</span>
          <div class="cr-fmt-seg">
            <button type="button" class="${isBlocker ? 'active' : ''}" data-cr-ic-sev="blocker">需修改</button>
            <button type="button" class="${!isBlocker ? 'active' : ''}" data-cr-ic-sev="suggestion">建议</button>
          </div>
          <span class="cr-muted" style="margin-left:auto">Ctrl+Enter 添加</span>
        </div>
        <textarea class="native-ta cr-diff-ic-ta" id="crLineCommentTitle" rows="2" placeholder="输入你发现的问题或修改要求…">${esc(draft.title || '')}</textarea>
        <input type="text" class="native-input cr-diff-ic-sug" id="crLineCommentSug" value="${esc(draft.suggestion || '')}" placeholder="改法建议（可选）" />
        <div class="cr-diff-ic-acts">
          <button type="button" class="btn primary sm-mini-btn" data-cr-save-line-comment="1">加入评审意见</button>
          <button type="button" class="btn sm-mini-btn" data-cr-cancel-line-comment="1">取消</button>
        </div>
      </div>`;
  }

  function renderInlineFindingHTML(f, fIdx, isWorking) {
    const inc = f.included !== false;
    const isBlocker = f.severity === 'blocker';
    const isEdit = S.editingFindingId === f.id;
    return `
      <div class="cr-diff-inline-finding${inc ? '' : ' is-excluded'}${isBlocker ? ' is-blocker' : ''}">
        <div class="cr-diff-if-hd">
          <label class="cr-chk-wrap" title="勾选后将随评审一起提交到云效">
            <input type="checkbox" data-cr-toggle-finding="${fIdx}"${inc ? ' checked' : ''}${isWorking ? ' disabled' : ''} />
          </label>
          <span class="cr-sev-pill ${isBlocker ? 'is-blocker' : 'is-sug'}">${isBlocker ? '需修改' : '建议'}</span>
          <strong class="cr-diff-if-title">${esc(f.title || '')}</strong>
          ${f.published ? '<span class="cr-anchor-tag is-ok">已发</span>' : (f.isDraft ? '<span class="cr-anchor-tag is-draft">草稿</span>' : '')}
          <div class="cr-finding-acts">
            <button type="button" class="cr-link-btn" data-cr-edit-finding="${esc(f.id)}">${isEdit ? '完成' : '编辑'}</button>
            <button type="button" class="cr-link-btn" data-cr-ignore-rule="${fIdx}" title="把这类问题记入当前仓库忽略规则，后续评审不再报">忽略此类</button>
            ${!isWorking ? `<button type="button" class="cr-link-btn is-danger" data-cr-del-finding="${fIdx}" title="删除该条意见">删除</button>` : ''}
          </div>
        </div>
        ${isEdit ? `
          <div class="cr-finding-edit" style="padding-left:22px;margin-top:4px">
            <div class="cr-edit-sev-row">
              <div class="cr-fmt-seg">
                <button type="button" class="${isBlocker ? 'active' : ''}" data-cr-edit-sev="blocker" data-cr-f-idx="${fIdx}">需修改</button>
                <button type="button" class="${!isBlocker ? 'active' : ''}" data-cr-edit-sev="suggestion" data-cr-f-idx="${fIdx}">建议</button>
              </div>
              <button type="button" class="btn sm-mini-btn" style="margin-left:auto" data-cr-edit-finding="${esc(f.id)}">完成编辑</button>
            </div>
            <input type="text" class="native-input" data-cr-f-field="title" data-cr-f-idx="${fIdx}" value="${esc(f.title || '')}" placeholder="问题标题" />
            <textarea class="native-ta" rows="2" data-cr-f-field="detail" data-cr-f-idx="${fIdx}" placeholder="问题描述">${esc(f.detail || '')}</textarea>
            <input type="text" class="native-input" data-cr-f-field="suggestion" data-cr-f-idx="${fIdx}" value="${esc(f.suggestion || '')}" placeholder="改法建议（可选）" />
          </div>` : `
          ${f.detail && f.detail !== f.title ? `<div class="cr-diff-if-detail cr-md-body">${renderMdSafe(f.detail)}</div>` : ''}
          ${f.suggestion ? `<div class="cr-diff-if-sug cr-md-body"><strong>改法：</strong>${renderMdSafe(f.suggestion)}</div>` : ''}`}
      </div>`;
  }

  function getParsedDiffLines(fKey, diffText) {
    const cacheKey = `${fKey}::${diffText.length}`;
    const cached = lruGet(S.parsedDiffCache, cacheKey);
    if (cached) return cached;
    const rawLines = diffText.split('\n');
    const parsed = [];
    let oldLineNo = 0;
    let newLineNo = 0;
    for (let i = 0; i < rawLines.length; i++) {
      const ln = rawLines[i];
      if (ln.startsWith('=== FILE:')) continue;
      if (ln.startsWith('@@')) {
        const hm = /^@@ -(\d+)(?:,\d+)? \+(\d+)/.exec(ln);
        oldLineNo = hm ? Number(hm[1]) : 0;
        newLineNo = hm ? Number(hm[2]) : 0;
        parsed.push({ kind: 'hunk', raw: ln });
        continue;
      }
      const m = /^L(\d+):\s?(.*)$/.exec(ln);
      if (m) {
        const lineNo = Number(m[1]);
        newLineNo = lineNo + 1;
        const code = m[2];
        const isAdd = code.startsWith('+');
        const isDel = code.startsWith('-');
        if (!isAdd && oldLineNo > 0) oldLineNo++;
        const { sign, rest } = splitDiffCodeSign(code);
        parsed.push({ kind: 'lnum', lineNo, cls: isAdd ? ' is-add' : (isDel ? ' is-del' : ''), sign, rest });
      } else if (/^\s+-/.test(ln) || ln.startsWith('-')) {
        const trimmed = ln.replace(/^\s{1,7}(?=-)/, '');
        const { sign, rest } = splitDiffCodeSign(trimmed);
        const delLn = oldLineNo > 0 ? oldLineNo++ : '';
        parsed.push({ kind: 'del', delLn, sign, rest });
      } else if (ln.startsWith('+')) {
        const lineNo = newLineNo > 0 ? newLineNo++ : 0;
        const { sign, rest } = splitDiffCodeSign(ln);
        parsed.push({ kind: 'add', lineNo, sign, rest });
      } else {
        if (oldLineNo > 0) oldLineNo++;
        const lineNo = newLineNo > 0 ? newLineNo++ : 0;
        const { sign, rest } = splitDiffCodeSign(ln);
        parsed.push({ kind: 'ctx', lineNo, sign, rest });
      }
    }
    lruSet(S.parsedDiffCache, cacheKey, parsed, DIFF_FILE_CACHE_CAP);
    return parsed;
  }

  function renderSingleFileDiffHTML(item, filePath, fileDiffObj, isWorking) {
    const fKey = diffFileCacheKey(item, filePath);
    if (!fileDiffObj) {
      if (S.diffFileLoadingKeys.has(fKey)) {
        return '<div class="cr-empty-sub">正在加载该文件完整 Diff…</div>';
      }
      if (S.diffFileError[fKey]) {
        const humanize = window.StarHelmCore?.humanizeErrorText;
        const errDisplay = typeof humanize === 'function' ? humanize(S.diffFileError[fKey]) : S.diffFileError[fKey];
        return `<div class="cr-empty-sub">加载 Diff 失败：${esc(errDisplay)} <button type="button" class="btn sm-mini-btn" style="margin-left:8px" data-cr-retry-file-diff="${esc(filePath)}">重试</button></div>`;
      }
      return '<div class="cr-empty-sub">正在准备文件 Diff…</div>';
    }
    const diffText = String(fileDiffObj.diff || '');
    if (!diffText.trim()) {
      return '<div class="cr-empty-sub">该文件无文本 Diff 内容（可能为二进制或纯重命名）</div>';
    }

    const normSel = normDiffPath(filePath).toLowerCase();
    const findings = Array.isArray(item.findings) ? item.findings : [];
    const findingsByLine = new Map();
    const unanchoredFindings = [];
    findings.forEach((f, fIdx) => {
      const fn = normDiffPath(f.filePath).toLowerCase();
      if (!fn || (fn !== normSel && !fn.endsWith('/' + normSel) && !normSel.endsWith('/' + fn))) return;
      const ln = Number(f.line || 0);
      if (ln > 0) {
        if (!findingsByLine.has(ln)) findingsByLine.set(ln, []);
        findingsByLine.get(ln).push({ f, fIdx });
      } else {
        unanchoredFindings.push({ f, fIdx });
      }
    });

    const draft = S.inlineCommentDraft && S.inlineCommentDraft.itemId === item.id &&
      normDiffPath(S.inlineCommentDraft.filePath).toLowerCase() === normSel
      ? S.inlineCommentDraft
      : null;

    const allLines = getParsedDiffLines(fKey, diffText);
    const expanded = Boolean(S.diffFileExpanded[fKey]);
    const cap = expanded ? allLines.length : Math.min(allLines.length, 1500);
    const out = [];
    const escFilePath = esc(filePath);
    const hl = C()?.createCodeHighlighter?.(filePath) || null;
    const renderCode = s => (hl ? hl.line(s) : esc(s));

    if (unanchoredFindings.length) {
      out.push(`<div class="cr-diff-file-notes">${unanchoredFindings.map(x => renderInlineFindingHTML(x.f, x.fIdx, isWorking)).join('')}</div>`);
    }

    for (let i = 0; i < cap; i++) {
      const desc = allLines[i];
      if (desc.kind === 'hunk') {
        hl?.reset();
        out.push(`<div class="cr-diff-line is-hunk">${esc(desc.raw)}</div>`);
        continue;
      }
      if (desc.kind === 'del') {
        out.push(`<div class="cr-diff-line is-del"><span class="cr-diff-ln is-old">${desc.delLn}</span><span class="cr-diff-sign">${esc(desc.sign)}</span><span class="cr-diff-code">${renderCode(desc.rest)}</span></div>`);
        continue;
      }
      const lineNo = desc.lineNo;
      const cls = desc.kind === 'lnum' ? desc.cls : (desc.kind === 'add' ? ' is-add' : '');
      const hasF = lineNo > 0 && findingsByLine.has(lineNo);
      const addBtn = !isWorking && lineNo > 0
        ? `<button type="button" class="cr-diff-add-btn" data-cr-open-line-comment="${lineNo}" data-cr-comment-file="${escFilePath}" title="在第 ${lineNo} 行添加评审意见">+</button>`
        : '';
      out.push(`<div class="cr-diff-line${cls}${hasF ? ' has-finding' : ''}"${lineNo > 0 ? ` data-cr-diff-line="${lineNo}" data-cr-diff-file="${escFilePath}"` : ''}><span class="cr-diff-ln">${addBtn}<span>${lineNo || ''}</span></span><span class="cr-diff-sign">${esc(desc.sign)}</span><span class="cr-diff-code">${renderCode(desc.rest)}</span></div>`);
      if (hasF) {
        for (const entry of findingsByLine.get(lineNo)) {
          out.push(renderInlineFindingHTML(entry.f, entry.fIdx, isWorking));
        }
      }
      if (draft && lineNo > 0 && draft.line === lineNo) {
        out.push(renderInlineComposerHTML(draft));
      }
    }
    if (allLines.length > cap) {
      out.push(`<div class="cr-diff-more"><button type="button" class="btn" data-cr-expand-file-diff="${esc(fKey)}">展开剩余 ${allLines.length - cap} 行</button></div>`);
    }
    return `<div class="cr-diff-box">${out.join('')}</div>`;
  }

  function buildDiffTreeData(item) {
    const files = Array.isArray(item?.files) ? item.files : [];
    const reviewedSet = getReviewedFilesSet(item);
    const findings = Array.isArray(item?.findings) ? item.findings : [];
    const findingCountByFile = new Map();
    const exactByNorm = new Map();
    const normFiles = new Array(files.length);
    for (let i = 0; i < files.length; i++) {
      const f = files[i];
      const xn = normDiffPath(f.path).toLowerCase();
      exactByNorm.set(xn, f);
      normFiles[i] = { f, xn };
    }
    findings.forEach(f => {
      if (f.included === false || !f.filePath) return;
      const fn = normDiffPath(f.filePath).toLowerCase();
      let hit = exactByNorm.get(fn);
      if (!hit) {
        for (let i = 0; i < normFiles.length; i++) {
          const xn = normFiles[i].xn;
          if (xn.endsWith('/' + fn) || fn.endsWith('/' + xn)) {
            hit = normFiles[i].f;
            break;
          }
        }
      }
      if (hit) {
        findingCountByFile.set(hit.path, (findingCountByFile.get(hit.path) || 0) + 1);
      }
    });
    const q = String(S.diffFileSearch || '').trim().toLowerCase();
    const visibleFiles = files.filter(f => {
      const isRev = reviewedSet.has(normDiffPath(f.path));
      const fCnt = findingCountByFile.get(f.path) || 0;
      if (S.diffFileFilter === 'unreviewed' && isRev) return false;
      if (S.diffFileFilter === 'findings' && fCnt === 0) return false;
      if (q && !String(f.path || '').toLowerCase().includes(q)) return false;
      return true;
    });
    return { files, reviewedSet, findingCountByFile, visibleFiles };
  }

  function renderDiffTreeRowsHTML(visibleFiles, selectedPath, reviewedSet, findingCountByFile) {
    if (!visibleFiles.length) {
      return '<div class="cr-empty-sub" style="padding:16px 8px">无匹配文件</div>';
    }
    return visibleFiles.map(f => {
      const active = f.path === selectedPath;
      const isRev = reviewedSet.has(normDiffPath(f.path));
      const fCnt = findingCountByFile.get(f.path) || 0;
      const parts = String(f.path || '').split('/');
      const base = parts.pop() || f.path;
      const dir = parts.join('/');
      return `
      <div class="cr-diff-tree-row${active ? ' active' : ''}${isRev ? ' is-reviewed' : ''}" data-cr-select-diff-file="${esc(f.path)}" title="${esc(f.path)}">
        <input type="checkbox" class="cr-diff-tree-chk" data-cr-toggle-file-reviewed="${esc(f.path)}"${isRev ? ' checked' : ''} title="${isRev ? '取消已审标记' : '标记此文件已审'}" />
        <div class="cr-diff-tree-info">
          <div class="cr-diff-tree-name">
            <span>${esc(base)}</span>
            ${fCnt > 0 ? `<span class="cr-tree-fbadge">${fCnt}</span>` : ''}
          </div>
          <div class="cr-diff-tree-sub">
            <span class="cr-diff-tree-dir">${esc(dir || '根目录')}</span>
            <span class="cr-diff-tree-stat">${f.added ? `<em class="cr-stat-add">+${f.added}</em>` : ''}${f.deletedLines ? `<em class="cr-stat-del">-${f.deletedLines}</em>` : ''}${!f.added && !f.deletedLines ? '<em class="cr-muted">0</em>' : ''}</span>
          </div>
        </div>
      </div>`;
    }).join('');
  }

  function updateDiffTreeDOM() {
    const cur = getSelectedItem();
    const listEl = document.querySelector('.cr-diff-tree-list');
    if (!cur || !listEl) return;
    const { reviewedSet, findingCountByFile, visibleFiles } = buildDiffTreeData(cur);
    const selPath = resolveDiffFileForItem(cur, S.selectedDiffFile[cur.id]);
    listEl.innerHTML = renderDiffTreeRowsHTML(visibleFiles, selPath, reviewedSet, findingCountByFile);
  }

  function renderDiffWorkbenchHTML(item, isWorking) {
    const { files, reviewedSet, findingCountByFile, visibleFiles } = buildDiffTreeData(item);
    if (!files.length) {
      return renderDiffViewerHTML(item, getCachedDiff(item));
    }

    const selectedPath = resolveDiffFileForItem(item, S.selectedDiffFile[item.id]);
    if (selectedPath && S.selectedDiffFile[item.id] !== selectedPath) {
      S.selectedDiffFile[item.id] = selectedPath;
    }

    const reviewedCount = files.filter(f => reviewedSet.has(normDiffPath(f.path))).length;
    const selStat = files.find(f => f.path === selectedPath) || files[0];
    const selReviewed = reviewedSet.has(normDiffPath(selStat.path));
    const navList = visibleFiles.some(f => f.path === selStat.path) ? visibleFiles : files;
    const navIdx = navList.findIndex(f => f.path === selStat.path);
    const prevFile = navIdx > 0 ? navList[navIdx - 1].path : '';
    const nextFile = navIdx >= 0 && navIdx < navList.length - 1 ? navList[navIdx + 1].path : '';
    const nextUnreviewed = navList.find((f, idx) => idx > navIdx && !reviewedSet.has(normDiffPath(f.path)))
      || navList.find(f => f.path !== selStat.path && !reviewedSet.has(normDiffPath(f.path)))
      || files.find(f => f.path !== selStat.path && !reviewedSet.has(normDiffPath(f.path)));

    const fKey = diffFileCacheKey(item, selStat.path);
    const fileDiffObj = Object.prototype.hasOwnProperty.call(S.diffFileCache, fKey) ? S.diffFileCache[fKey] : null;
    const statusTag = selStat.newFile ? '<span class="cr-pill is-ok">新增</span>'
      : (selStat.deleted ? '<span class="cr-pill is-err">删除</span>'
        : (selStat.renamed ? '<span class="cr-pill is-info">重命名</span>' : ''));
    const selParts = splitFindingPath(selStat.path);

    return `
      <div class="cr-diff-workbench">
        <aside class="cr-diff-tree">
          <div class="cr-diff-tree-hd">
            <div class="cr-diff-progress-row">
              <span class="cr-diff-progress-txt">已审 <strong>${reviewedCount}</strong> / ${files.length}${item.changedFiles > files.length ? `（共 ${item.changedFiles}）` : ''}</span>
              <div class="cr-diff-tree-filters">
                <button type="button" class="cr-mini-flt${S.diffFileFilter === 'all' ? ' active' : ''}" data-cr-diff-flt="all">全部</button>
                <button type="button" class="cr-mini-flt${S.diffFileFilter === 'unreviewed' ? ' active' : ''}" data-cr-diff-flt="unreviewed">未审</button>
                <button type="button" class="cr-mini-flt${S.diffFileFilter === 'findings' ? ' active' : ''}" data-cr-diff-flt="findings">有问题</button>
              </div>
            </div>
            <input type="text" class="native-input cr-diff-search" id="crDiffFileSearch" value="${esc(S.diffFileSearch)}" placeholder="筛选文件… (Ctrl+F)" />
          </div>
          <div class="cr-diff-tree-list">
            ${renderDiffTreeRowsHTML(visibleFiles, selStat.path, reviewedSet, findingCountByFile)}
          </div>
        </aside>
        <div class="cr-splitter cr-splitter-tree" data-cr-split="tree" role="separator" aria-orientation="vertical" title="拖拽调整文件树宽度（双击重置）"></div>
        <div class="cr-diff-viewer">
          <div class="cr-diff-viewer-hd">
            <div class="cr-diff-viewer-path" title="${esc(selStat.path)}">
              <span class="cr-diff-vh-file">${esc(selParts.fileName || selStat.path)}</span>
              ${selParts.shortDir ? `<span class="cr-diff-vh-dir">${esc(selParts.shortDir)}</span>` : ''}
              ${statusTag}
              <span class="cr-diff-viewer-stat">${selStat.added ? `<em class="cr-stat-add">+${selStat.added}</em>` : ''}${selStat.deletedLines ? `<em class="cr-stat-del">-${selStat.deletedLines}</em>` : ''}</span>
            </div>
            <div class="cr-diff-viewer-acts">
              <button type="button" class="btn sm-mini-btn" data-cr-select-diff-file="${esc(prevFile)}"${prevFile ? '' : ' disabled'} title="上一个文件 ([)">上一个</button>
              <button type="button" class="btn sm-mini-btn" data-cr-select-diff-file="${esc(nextFile)}"${nextFile ? '' : ' disabled'} title="下一个文件 (])">下一个</button>
              <button type="button" class="btn sm-mini-btn${selReviewed ? ' is-reviewed-btn' : ' cr-mark-rev-btn'}" data-cr-mark-file-next="${esc(selStat.path)}" data-cr-next-file="${esc(nextUnreviewed ? nextUnreviewed.path : nextFile)}" title="快捷键 v">${selReviewed ? '✓ 已审' : (nextUnreviewed ? '已审 · 下一个' : '标记已审')}</button>
            </div>
          </div>
          <div class="cr-diff-viewer-body">
            ${renderSingleFileDiffHTML(item, selStat.path, fileDiffObj, isWorking)}
          </div>
        </div>
      </div>`;
  }

  function renderDiffViewerHTML(item, diffText) {
    const key = diffCacheKey(item);
    if (diffText === null) {
      if (S.diffLoadingKey === key) {
        return '<div class="cr-empty-sub">正在加载完整 Diff…</div>';
      }
      if (S.diffError[key]) {
        const humanize = window.StarHelmCore?.humanizeErrorText;
        const errDisplay = typeof humanize === 'function' ? humanize(S.diffError[key]) : S.diffError[key];
        return `<div class="cr-empty-sub">加载 Diff 失败：${esc(errDisplay)} <button type="button" class="btn sm-mini-btn" style="margin-left:8px" data-cr-retry-diff="1">重试</button></div>`;
      }
      return '<div class="cr-empty-sub">正在准备 Diff…</div>';
    }
    if (!String(diffText).trim()) {
      return '<div class="cr-empty-sub">暂无 Diff 预览内容</div>';
    }
    const allLines = String(diffText).split('\n');
    const expanded = Boolean(S.diffExpanded[item.id]);
    const cap = expanded ? allLines.length : Math.min(allLines.length, DIFF_INITIAL_LINES);
    const out = [];
    let curFile = '';
    let curHl = null;
    const renderCode = s => (curHl ? curHl.line(s) : esc(s));
    for (let i = 0; i < cap; i++) {
      const ln = allLines[i];
      if (ln.startsWith('=== FILE:')) {
        const rawLabel = ln.replace(/^=== FILE:\s*/, '').replace(/\s*===$/, '');
        const cleanFile = rawLabel
          .replace(/\s*\(\+\d+\s*\/\s*-\d+\)\s*$/, '')
          .replace(/\s*\[(?:新增|删除|重命名自 [^\]]+)\]\s*$/, '')
          .trim();
        curFile = cleanFile;
        curHl = C()?.createCodeHighlighter?.(cleanFile) || null;
        out.push(`<div class="cr-diff-file-hd" data-cr-diff-file="${esc(cleanFile)}">${esc(rawLabel)}</div>`);
        continue;
      }
      if (ln.startsWith('@@')) {
        curHl?.reset();
        out.push(`<div class="cr-diff-line is-hunk">${esc(ln)}</div>`);
        continue;
      }
      const m = /^L(\d+):\s?(.*)$/.exec(ln);
      if (m) {
        const lineNo = m[1];
        const code = m[2];
        const cls = code.startsWith('+') ? ' is-add' : (code.startsWith('-') ? ' is-del' : '');
        const { sign, rest } = splitDiffCodeSign(code);
        out.push(`<div class="cr-diff-line${cls}" data-cr-diff-line="${lineNo}" data-cr-diff-file="${esc(curFile)}"><span class="cr-diff-ln">${lineNo}</span><span class="cr-diff-sign">${esc(sign)}</span><span class="cr-diff-code">${renderCode(rest)}</span></div>`);
      } else if (/^\s+-/.test(ln) || ln.startsWith('-')) {
        const trimmed = ln.replace(/^\s{1,7}(?=-)/, '');
        const { sign, rest } = splitDiffCodeSign(trimmed);
        out.push(`<div class="cr-diff-line is-del"><span class="cr-diff-ln"></span><span class="cr-diff-sign">${esc(sign)}</span><span class="cr-diff-code">${renderCode(rest)}</span></div>`);
      } else if (ln.startsWith('+')) {
        const { sign, rest } = splitDiffCodeSign(ln);
        out.push(`<div class="cr-diff-line is-add"><span class="cr-diff-ln"></span><span class="cr-diff-sign">${esc(sign)}</span><span class="cr-diff-code">${renderCode(rest)}</span></div>`);
      } else {
        const { sign, rest } = splitDiffCodeSign(ln);
        out.push(`<div class="cr-diff-line"><span class="cr-diff-ln"></span><span class="cr-diff-sign">${esc(sign)}</span><span class="cr-diff-code">${renderCode(rest)}</span></div>`);
      }
    }
    if (allLines.length > cap) {
      out.push(`<div class="cr-diff-more"><button type="button" class="btn" data-cr-expand-diff="${esc(item.id)}">展开剩余 ${allLines.length - cap} 行 Diff</button></div>`);
    }
    return `<div class="cr-diff-box">${out.join('')}</div>`;
  }

  function resolveReviewerHostName(item, opts = {}) {
    const hid = String(item?.reviewerHostId || '').trim();
    if (!hid) return '';
    const snap = opts.snap || C()?.ui?.snap;
    const selfHost = String(snap?.syncStatus?.hostId || snap?.connectStatus?.hostId || '').trim();
    if (selfHost && hid.toLowerCase() === selfHost.toLowerCase()) return '';
    if (typeof window.StarHelmSync?.resolveCustomHostName === 'function') {
      const peers = Array.isArray(snap?.syncStatus?.peers) ? snap.syncStatus.peers : [];
      const peer = peers.find(p => String(p?.hostId || '').trim().toLowerCase() === hid.toLowerCase());
      const resolved = window.StarHelmSync.resolveCustomHostName(hid, snap, peer?.hostName || '');
      if (resolved) return String(resolved).trim();
    }
    if (typeof window.StarHelmSync?.resolveHostNameById === 'function') {
      const resolved = window.StarHelmSync.resolveHostNameById(hid, snap);
      if (resolved) return String(resolved).trim();
    }
    const ss = snap?.syncStatus;
    const aliases = ss?.memberAliases && typeof ss.memberAliases === 'object' ? ss.memberAliases : null;
    if (aliases) {
      for (const [k, v] of Object.entries(aliases)) {
        if (String(k || '').trim().toLowerCase() === hid.toLowerCase() && String(v || '').trim()) {
          return String(v).trim();
        }
      }
    }
    if (Array.isArray(ss?.members)) {
      const m = ss.members.find(x => String(x?.hostId || '').trim().toLowerCase() === hid.toLowerCase());
      if (m?.customName) return String(m.customName).trim();
      if (m?.hostName) return String(m.hostName).trim();
    }
    if (Array.isArray(ss?.peers)) {
      const p = ss.peers.find(x => String(x?.hostId || '').trim().toLowerCase() === hid.toLowerCase());
      if (p?.hostName) return String(p.hostName).trim();
    }
    return hid;
  }

  function renderReviewerHostBadgeHTML(item, opts = {}) {
    const hid = String(item?.reviewerHostId || '').trim();
    if (!hid) return '';
    const snap = opts.snap || C()?.ui?.snap;
    const selfHost = String(snap?.syncStatus?.hostId || snap?.connectStatus?.hostId || '').trim();
    if (selfHost && hid.toLowerCase() === selfHost.toLowerCase()) return '';
    if (typeof window.StarHelmSync?.renderHostBadgeById === 'function') {
      return window.StarHelmSync.renderHostBadgeById(hid, snap, {
        compact: opts.compact !== false,
        title: opts.title || undefined,
      }) || '';
    }
    const lbl = resolveReviewerHostName(item, opts) || hid;
    const compactCls = opts.compact !== false ? ' is-compact' : '';
    return `<span class="remote-host-badge is-owner is-online${compactCls}" title="${esc(opts.title || `评审主机：${lbl}`)}"><i class="rhb-dot" aria-hidden="true"></i><span class="rhb-name">${esc(lbl)}</span></span>`;
  }

  function getPublishSummary(item) {
    const findings = Array.isArray(item?.findings) ? item.findings : [];
    const included = findings.filter(f => f.included !== false);
    const includedCnt = included.length;
    const publishedIncludedCnt = included.filter(f => Boolean(f.published)).length;
    const publishedCnt = findings.filter(f => Boolean(f.published)).length;
    const unpublishedCnt = Math.max(0, includedCnt - publishedIncludedCnt);
    const blockerCnt = included.filter(f => f.severity === 'blocker').length;
    const isCommented = item?.status === 'commented';
    const isRejected = item?.status === 'rejected';
    const isAlreadySubmitted = isCommented || isRejected;
    const submitEpoch = `${item?.reviewRound || 0}|${item?.submittedAt || ''}`;
    const editedAfter = Boolean(item?.id && S.editedAfterSubmit[item.id] === submitEpoch);
    const hasLocalEdits = Boolean(item?.id && (S.summaryEditing[item.id] || editedAfter));
    const allPublished = isAlreadySubmitted && unpublishedCnt === 0 && !hasLocalEdits;
    return {
      findings,
      includedCnt,
      publishedCnt,
      unpublishedCnt,
      blockerCnt,
      isCommented,
      isRejected,
      isAlreadySubmitted,
      hasLocalEdits,
      allPublished,
    };
  }

  function renderSubmittedBannerMetaText(item, pubSummary) {
    return [
      pubSummary.publishedCnt > 0 ? `${pubSummary.publishedCnt} 条已发` : '已发总结',
      pubSummary.unpublishedCnt > 0 ? `${pubSummary.unpublishedCnt} 条未发` : '',
      item.submittedAt ? relTime(item.submittedAt) : '',
    ].filter(Boolean).join(' · ');
  }

  function buildAllRoundsForItem(item) {
    if (!item) return [];
    const pastRaw = Array.isArray(item.history) ? item.history : [];
    const past = pastRaw.map(h => ({ ...h, isCurrent: false }));
    const isWorking = item.status === 'queued' || item.status === 'reviewing';
    const curFindings = Array.isArray(item.findings) ? item.findings : [];
    const hasCurrent = !isWorking && item.status !== 'failed' && (
      Number(item.reviewRound || 0) > 0
      || Boolean(
        item.verdict
        || item.summary
        || item.changeBrief
        || curFindings.length
        || item.status === 'passed'
        || item.status === 'commented'
        || item.status === 'rejected'
        || item.status === 'draft_saved'
        || item.submittedOpinion
      )
    );
    const inferSubmittedAs = () => {
      if (item.submittedOpinion) return item.submittedOpinion;
      if (item.status === 'passed') return 'PASS';
      if (item.status === 'rejected') return 'NOT_PASS';
      if (item.status === 'commented') return 'COMMENT_ONLY';
      if (item.status === 'draft_saved') return 'DRAFT';
      return '';
    };
    const inferVerdict = () => {
      if (item.verdict) return item.verdict;
      if (item.status === 'passed') return 'pass';
      return curFindings.length ? 'has_issues' : 'pass';
    };
    const reversedPast = [...past].reverse();
    if (!hasCurrent) return reversedPast;
    const itemRound = Number(item.reviewRound || 0);
    const dupIdx = itemRound > 0 ? reversedPast.findIndex(h => Number(h.round) === itemRound) : -1;
    if (dupIdx >= 0) {
      const existing = reversedPast[dupIdx];
      reversedPast[dupIdx] = {
        ...existing,
        commitSha: item.headCommitSha || existing.commitSha || '',
        verdict: item.verdict || existing.verdict || inferVerdict(),
        submittedAs: inferSubmittedAs() || existing.submittedAs || '',
        engine: item.engine || existing.engine || '',
        reviewedAt: item.lastReviewedAt || item.submittedAt || existing.reviewedAt || item.updatedAt || '',
        summary: item.summary || existing.summary || '',
        changeBrief: item.changeBrief || existing.changeBrief || '',
        findings: curFindings.length ? curFindings : (Array.isArray(existing.findings) ? existing.findings : []),
        isCurrent: true,
      };
      if (dupIdx > 0) {
        const [curEntry] = reversedPast.splice(dupIdx, 1);
        reversedPast.unshift(curEntry);
      }
      return reversedPast;
    }
    const maxPastRound = past.reduce((m, h) => Math.max(m, Number(h.round || 0)), 0);
    const curRoundNum = Math.max(itemRound, maxPastRound + 1, 1);
    const curEntry = {
      round: curRoundNum,
      commitSha: item.headCommitSha || '',
      verdict: inferVerdict(),
      submittedAs: inferSubmittedAs(),
      engine: item.engine || '',
      reviewedAt: item.lastReviewedAt || item.submittedAt || item.updatedAt || '',
      summary: item.summary || '',
      changeBrief: item.changeBrief || '',
      findings: curFindings,
      isCurrent: true,
    };
    return [curEntry, ...reversedPast];
  }

  function renderDecisionButtonsHTML(item) {
    const core = C();
    const cfgCR = core?.ui?.snap?.settings?.codeReview || {};
    const pub = getPublishSummary(item);
    const { includedCnt, unpublishedCnt, blockerCnt, isRejected, isAlreadySubmitted, allPublished } = pub;
    const isWorking = item.status === 'queued' || item.status === 'reviewing';
    const canSubmit = !isWorking && item.status !== 'closed' && item.status !== 'passed';
    if (isWorking) {
      const stageTxt = item.progressText || item.stage || (item.status === 'reviewing' ? 'AI 正在只读分析改动…' : '等待空闲评审槽位…');
      const batchTxt = item.totalBatches > 1 && !String(stageTxt).includes('批次') ? ` · 批次 ${Math.min(item.totalBatches, (item.completedBatches || 0) + 1)}/${item.totalBatches}` : '';
      const startedIso = item.startedAt || item.updatedAt || '';
      const elapsedTxt = item.status === 'reviewing' ? fmtElapsedFromISO(startedIso) : '';
      const reviewerBadgeHtml = renderReviewerHostBadgeHTML(item, { compact: true });
      return `
        <div class="cr-live-card">
          <div class="cr-live-card-top">
            <span class="cr-spin-dot"></span>
            <span class="cr-live-card-txt">${esc(stageTxt)}${esc(batchTxt)}</span>
            ${elapsedTxt ? `<span class="cr-elapsed" data-cr-started-at="${esc(startedIso)}">${esc(elapsedTxt)}</span>` : ''}
          </div>
          ${reviewerBadgeHtml ? `<div style="margin-top:6px;display:flex;align-items:center;gap:6px;font-size:11px;color:var(--text-3)"><span>评审主机</span>${reviewerBadgeHtml}</div>` : ''}
        </div>
        <button type="button" class="btn cr-btn-block cr-stop-btn" data-cr-stop-review="${esc(item.id)}"${S.stoppingId === item.id ? ' disabled' : ''}>${S.stoppingId === item.id ? '停止中…' : '停止评审'}</button>`;
    }
    if (item.status === 'passed') {
      return `<button type="button" class="btn cr-rerun-subtle-btn" data-cr-toggle-rerun="1">重新评审</button>`;
    }
    if (!canSubmit) {
      return `<button type="button" class="btn cr-btn-block" data-cr-toggle-rerun="1">重新评审</button>`;
    }
    const hasIssues = includedCnt > 0;
    const preferNotPass = cfgCR.issueAction === 'not_pass' && blockerCnt > 0;
    if (item.status === 'draft_saved') {
      return `
        <button type="button" class="btn primary cr-btn-block" data-cr-submit="${preferNotPass ? 'NOT_PASS' : (hasIssues ? 'COMMENT_ONLY' : 'PASS')}"${S.submitting ? ' disabled' : ''}>${S.submitting ? '提交中…' : (hasIssues ? '正式发布草稿' : '确认通过 (PASS)')}</button>
        <div class="cr-decision-row">
          <button type="button" class="btn" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>直接通过</button>
          <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>
        </div>`;
    }
    if (item.status === 'failed') {
      const rerunning = Boolean(S.rerunningIds[item.id]);
      return `
        <button type="button" class="btn primary cr-btn-block" data-cr-confirm-rerun="${esc(item.id)}"${rerunning ? ' disabled' : ''}>${rerunning ? '提交中…' : '立即重试'}</button>
        <div class="cr-decision-row">
          <button type="button" class="btn" data-cr-toggle-rerun="1">加重点重评</button>
          <button type="button" class="btn" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>手动通过</button>
        </div>`;
    }
    if (allPublished) {
      return `
        <div class="cr-decision-row">
          <button type="button" class="btn" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>直接通过</button>
          <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>
        </div>
        <button type="button" class="btn cr-rerun-subtle-btn" data-cr-submit="${isRejected ? 'NOT_PASS' : 'COMMENT_ONLY'}"${S.submitting ? ' disabled' : ''} title="当前意见已发布到云效，点击后需二次确认以防重复发布">${S.submitting ? '提交中…' : (isRejected ? '重新提交不通过' : '重新发布意见')}</button>`;
    }
    if (isAlreadySubmitted) {
      const action = preferNotPass ? 'NOT_PASS' : 'COMMENT_ONLY';
      const label = S.submitting
        ? '提交中…'
        : (unpublishedCnt > 0
          ? (preferNotPass ? `补充提交不通过 (${unpublishedCnt})` : `补充发布 (${unpublishedCnt} 条未发)`)
          : '更新并重新发布');
      return `
        <button type="button" class="btn primary cr-btn-block" data-cr-submit="${action}"${S.submitting ? ' disabled' : ''}>${label}</button>
        <div class="cr-decision-row">
          <button type="button" class="btn" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>直接通过</button>
          <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>
        </div>`;
    }
    if (!hasIssues) {
      return `
        <button type="button" class="btn primary cr-btn-block" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>${S.submitting ? '提交中…' : '通过 (PASS)'}</button>
        <div class="cr-decision-row">
          <button type="button" class="btn" data-cr-submit="COMMENT_ONLY"${S.submitting ? ' disabled' : ''}>仅发评论</button>
          <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>
        </div>`;
    }
    return `
      <button type="button" class="btn primary cr-btn-block" data-cr-submit="${preferNotPass ? 'NOT_PASS' : 'COMMENT_ONLY'}"${S.submitting ? ' disabled' : ''}>${S.submitting ? '提交中…' : (preferNotPass ? `不通过 (${includedCnt})` : `发布意见 (${includedCnt})`)}</button>
      <div class="cr-decision-row">
        <button type="button" class="btn" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>直接通过</button>
        <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>
      </div>`;
  }

  const CR_GENERIC_STEMS = new Set(['index', 'main', 'init', 'test', 'spec', 'util', 'utils', 'types', 'style', 'styles', 'config', 'model', 'models', 'service', 'readme', 'application', 'package']);

  function getItemFileRefIndex(item) {
    const itemFiles = Array.isArray(item?.files) ? item.files : [];
    const sig = `${item?.reviewRound || 0}|${item?.headCommitSha || ''}|${itemFiles.length}|${itemFiles[0]?.path || ''}|${itemFiles[itemFiles.length - 1]?.path || ''}`;
    if (item && item._crFileRefIdx && item._crFileRefIdx.sig === sig) {
      return item._crFileRefIdx;
    }
    const byFull = new Map();
    const byBase = new Map();
    const byStem = new Map();
    const normList = [];
    for (const f of itemFiles) {
      const p = String(f?.path || '').trim();
      if (!p) continue;
      const norm = p.replace(/\\/g, '/').replace(/^\/+/, '');
      const low = norm.toLowerCase();
      byFull.set(low, p);
      normList.push({ low, path: p });
      const base = low.split('/').pop();
      if (base && !byBase.has(base)) byBase.set(base, p);
      if (base) {
        const dot = base.lastIndexOf('.');
        if (dot > 0) {
          const stem = base.slice(0, dot);
          if (stem.length >= 4 && !CR_GENERIC_STEMS.has(stem)) {
            if (!byStem.has(stem)) {
              byStem.set(stem, p);
            } else if (byStem.get(stem) !== p) {
              byStem.set(stem, null);
            }
          }
        }
      }
    }
    const idx = { sig, count: itemFiles.length, byFull, byBase, byStem, normList };
    if (item) item._crFileRefIdx = idx;
    return idx;
  }

  const CR_LINKED_MD_CACHE = new Map();
  const CR_LINKED_MD_CACHE_MAX = 300;

  function linkifyBriefFileRefs(html, item) {
    if (!html) return html;
    const idx = getItemFileRefIndex(item);
    const { count, byFull, byBase, byStem, normList } = idx;
    const cacheKey = `${idx.sig}\0${html}`;
    const cached = CR_LINKED_MD_CACHE.get(cacheKey);
    if (cached !== undefined) return cached;
    const cacheAndReturn = res => {
      if (CR_LINKED_MD_CACHE.size >= CR_LINKED_MD_CACHE_MAX) {
        const oldest = CR_LINKED_MD_CACHE.keys().next().value;
        if (oldest !== undefined) CR_LINKED_MD_CACHE.delete(oldest);
      }
      CR_LINKED_MD_CACHE.set(cacheKey, res);
      return res;
    };
    const matchChangedFile = (rawRef, allowStem = false) => {
      if (!count) return null;
      let clean = String(rawRef || '').trim().replace(/^['"`]|['"`]$/g, '');
      let line = 0;
      const lnM = clean.match(/:(\d+)(?:-\d+)?$/);
      if (lnM) {
        line = Number(lnM[1]) || 0;
        clean = clean.slice(0, lnM.index);
      }
      clean = clean.replace(/\\/g, '/').replace(/^\.\//, '').replace(/^\/+/, '');
      if (!clean || clean.length > 260) return null;
      const low = clean.toLowerCase();
      let matched = byFull.get(low);
      if (!matched && low.includes('/')) {
        const hit = normList.find(x => x.low.endsWith('/' + low));
        if (hit) matched = hit.path;
      }
      if (!matched) matched = byBase.get(low.split('/').pop());
      if (!matched && allowStem && !clean.includes('/')) {
        const noCall = clean.replace(/\([^)]*\)$/, '');
        const symM = noCall.match(/^([A-Za-z_][A-Za-z0-9_]{3,})(?:[.#][A-Za-z0-9_$]+)?$/);
        if (symM) {
          const stemHit = byStem.get(symM[1].toLowerCase());
          if (stemHit) matched = stemHit;
        }
      }
      return matched ? { path: matched, line } : null;
    };

    const KNOWN_DOTFILES_RE = /^\.(?:env|gitignore|gitattributes|dockerignore|eslintrc|prettierrc|editorconfig|npmrc|nvmrc|babelrc|htaccess|browserslistrc)$/i;
    const SIBLING_EXT_SHORTHAND_RE = /^((?:.+[\\/])?)([A-Za-z0-9_-]+)\.([A-Za-z0-9]{1,10})\/\.([A-Za-z0-9]{1,10})$/;

    // 1. Rewrite renderMarkdown()'s `.md-file-pill[data-open-local-file]` for MR changed files
    // so clicking jumps straight to the remote Git Diff tab instead of trying to open a local file!
    // Also guard against slash-shorthand tokens like `FooMapper.java/.xml` or `DO/Mapper/.xml`
    // being truncated to a bare `.xml` pill by renderMarkdown().
    let out = html.replace(/<button\b([^>]*\bdata-open-local-file="([^"]+)"[^>]*)>([\s\S]*?)<\/button>/g, (full, attrs, rawPath, inner) => {
      const decoded = rawPath.replace(/&amp;/g, '&').replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>');
      const hit = matchChangedFile(decoded, true);
      if (hit) {
        const lineAttr = hit.line > 0 ? ` data-cr-jump-line="${hit.line}"` : '';
        const tip = `点击查看 ${hit.path}${hit.line > 0 ? ':' + hit.line : ''} 的变更 Diff`;
        return `<button type="button" class="md-file-pill cr-brief-file-link" data-cr-jump-file="${esc(hit.path)}"${lineAttr} title="${esc(tip)}">${inner}</button>`;
      }
      const sibM = decoded.match(SIBLING_EXT_SHORTHAND_RE);
      if (sibM) {
        const [, dir, stem, ext1, ext2] = sibM;
        const hit1 = matchChangedFile(`${dir}${stem}.${ext1}`, false);
        const hit2 = matchChangedFile(`${dir}${stem}.${ext2}`, false);
        if (hit1 || hit2) {
          const part1 = hit1
            ? `<button type="button" class="cr-brief-file-link" data-cr-jump-file="${esc(hit1.path)}" title="${esc(`点击查看 ${hit1.path} 的变更 Diff`)}"><code>${esc(`${stem}.${ext1}`)}</code></button>`
            : `<code>${esc(`${stem}.${ext1}`)}</code>`;
          const part2 = hit2
            ? `<button type="button" class="cr-brief-file-link" data-cr-jump-file="${esc(hit2.path)}" title="${esc(`点击查看 ${hit2.path} 的变更 Diff`)}"><code>${esc(`${stem}.${ext2}`)}</code></button>`
            : `<code>${esc(`${stem}.${ext2}`)}</code>`;
          return `${part1}/${part2}`;
        }
        return `<code>${esc(decoded)}</code>`;
      }
      const baseSeg = decoded.split(/[\\/]/).pop() || '';
      if (/^\.[A-Za-z0-9]{1,10}$/.test(baseSeg) && !KNOWN_DOTFILES_RE.test(baseSeg)) {
        return `<code>${esc(decoded)}</code>`;
      }
      return full;
    });

    if (!count) return cacheAndReturn(out);

    // 2. Also linkify any plain <code>filename</code> or <code>ClassName.member</code> references that uniquely match an MR changed file.
    out = out.replace(/<code(?:\s+class="([^"]*)")?>([^<]+)<\/code>/g, (full, cls, rawTxt) => {
      if (cls && cls.includes('language-')) return full;
      const txt = String(rawTxt || '').trim();
      if (!txt || txt.length > 220 || /\s/.test(txt)) return full;
      const hit = matchChangedFile(txt, true);
      if (!hit) return full;
      const lineAttr = hit.line > 0 ? ` data-cr-jump-line="${hit.line}"` : '';
      const tip = `点击查看 ${hit.path}${hit.line > 0 ? ':' + hit.line : ''} 的变更 Diff`;
      return `<button type="button" class="cr-brief-file-link" data-cr-jump-file="${esc(hit.path)}"${lineAttr} title="${esc(tip)}"><code>${rawTxt}</code></button>`;
    });
    return cacheAndReturn(out);
  }

  function renderLinkedTaskCardHTML(item) {
    const core = C();
    const hasLink = Boolean(item.linkedWorkitemSerial || item.linkedWorkitemTitle || item.linkedTaskId);
    const isEditing = S.linkEditOpenId === item.id;
    const tasks = Array.isArray(core?.ui?.snap?.tasks) ? core.ui.snap.tasks : [];
    const sortedTasks = isEditing
      ? [...tasks]
        .filter(t => t && t.st !== 'cancelled')
        .sort((a, b) => {
          const rank = st => (st === 'running' || st === 'review' || st === 'needs_me' || st === 'paused' ? 0 : (st === 'inbox' ? 1 : 2));
          const ra = rank(a.st), rb = rank(b.st);
          if (ra !== rb) return ra - rb;
          return Date.parse(b.updatedAt || '') - Date.parse(a.updatedAt || '');
        })
        .slice(0, 80)
      : [];

    const isLinkSaving = Boolean(S.linkSavingIds[item.id]);
    const editorHtml = isEditing ? `
      <div class="cr-link-editor">
        <div class="cr-link-editor-row">
          <select class="native-sel cr-link-sel" id="crLinkTaskSel">
            <option value="">选择本地星舵任务（可选）</option>
            ${sortedTasks.map(tk => {
              const fieldSer = Array.isArray(tk.fields) ? (tk.fields.find(f => /^(?:serialnumber|单号|工作项编号|编号)$/i.test(String(f?.k || '').trim()))?.v || '') : '';
              const ser = tk.externalId || fieldSer || '';
              const lbl = `${ser ? `[${ser}] ` : ''}${tk.title || tk.id}`;
              return `<option value="${esc(tk.id)}"${item.linkedTaskId === tk.id ? ' selected' : ''}>${esc(lbl)}</option>`;
            }).join('')}
          </select>
          <input type="text" class="native-input cr-link-serial-inp" id="crLinkSerialInp" value="${esc(item.linkedWorkitemSerial || '')}" placeholder="或输入云效单号（如 WTFP-1987）" />
        </div>
        <div class="cr-link-editor-acts">
          <button type="button" class="btn primary sm-mini-btn" data-cr-save-link="${esc(item.id)}"${isLinkSaving ? ' disabled' : ''}>${isLinkSaving ? '保存中…' : '保存关联'}</button>
          ${hasLink ? `<button type="button" class="btn sm-mini-btn" data-cr-clear-link="${esc(item.id)}"${isLinkSaving ? ' disabled' : ''}>取消关联</button>` : ''}
          <button type="button" class="btn sm-mini-btn" data-cr-cancel-link="1">关闭</button>
        </div>
      </div>` : '';

    if (!hasLink) {
      return `
        <div class="cr-linked-card is-empty">
          <div class="cr-linked-top">
            <span class="cr-linked-lbl">关联任务 / 需求</span>
            <span class="cr-muted">未匹配到需求单号或本地任务</span>
            <div class="cr-linked-acts">
              <button type="button" class="cr-link-btn" data-cr-toggle-link-edit="${esc(item.id)}">${isEditing ? '收起' : '+ 手动关联'}</button>
            </div>
          </div>
          ${editorHtml}
        </div>`;
    }

    const linkedTitle = String(item.linkedWorkitemTitle || '').trim();
    const linkedSerial = String(item.linkedWorkitemSerial || '').trim();
    const linkedUrl = String(item.linkedWorkitemUrl || item.linkedWorkitemURL || '').trim();
    const linkedSummary = cleanLinkedTaskPreview(item.linkedWorkitemSummary || '');
    const showDistinctTitle = Boolean(linkedTitle && linkedTitle.toUpperCase() !== linkedSerial.toUpperCase());
    const jumpTip = item.linkedTaskId
      ? '点击跳转到本地星舵任务'
      : (linkedUrl ? '点击打开云效原单' : '点击解析并跳转到关联需求');
    return `
      <div class="cr-linked-card">
        <div class="cr-linked-top">
          <span class="cr-linked-lbl">关联需求</span>
          ${linkedSerial ? `<button type="button" class="cr-mono-chip cr-linked-serial cr-linked-jump" data-cr-jump-linked="${esc(item.id)}" title="${esc(jumpTip)}">${esc(linkedSerial)}${!item.linkedTaskId ? ' ↗' : ''}</button>` : ''}
          ${showDistinctTitle
            ? `<button type="button" class="cr-linked-title cr-linked-jump-txt" data-cr-jump-linked="${esc(item.id)}" title="${esc(linkedTitle)} · ${esc(jumpTip)}">${esc(linkedTitle)}</button>`
            : (!linkedSerial ? `<button type="button" class="cr-linked-title cr-linked-jump-txt" data-cr-jump-linked="${esc(item.id)}" title="${esc(jumpTip)}">已关联任务</button>` : '')}
          <div class="cr-linked-acts">
            ${item.linkedTaskId ? `<button type="button" class="cr-link-btn" data-cr-open-linked-task="${esc(item.linkedTaskId)}">打开任务</button>` : ''}
            ${linkedUrl ? `<button type="button" class="cr-link-btn" data-cr-open-url="${esc(linkedUrl)}">原单 ↗</button>` : ''}
            <button type="button" class="cr-link-btn" data-cr-toggle-link-edit="${esc(item.id)}">${isEditing ? '收起' : '更改'}</button>
          </div>
        </div>
        ${linkedSummary ? `<div class="cr-linked-summary">${esc(linkedSummary)}</div>` : ''}
        ${editorHtml}
      </div>`;
  }

  const CR_SUBMIT_LABELS = {
    PASS: '已通过',
    NOT_PASS: '不通过',
    COMMENT_ONLY: '仅评论',
    DRAFT: '草稿',
  };

  function renderRoundVerdictPillsHTML(h, opts = {}) {
    const hFindings = Array.isArray(h?.findings) ? h.findings : [];
    const subCode = String(h?.submittedAs || '').trim();
    const subLabel = CR_SUBMIT_LABELS[subCode] || subCode;
    if (hFindings.length > 0) {
      const blockerCntH = hFindings.filter(f => f.severity === 'blocker').length;
      const sugCntH = hFindings.length - blockerCntH;
      const mainPill = opts.interactive
        ? `<button type="button" class="cr-pill cr-hist-toggle-pill ${h.verdict === 'pass' ? 'is-ok' : 'is-warn'}" data-cr-toggle-hist="${esc(opts.hKey || '')}" title="${opts.isCollapsed ? '点击展开该轮问题明细' : '点击收起该轮问题明细'}">
            <span>${hFindings.length} 处问题${blockerCntH > 0 && sugCntH > 0 ? `（${blockerCntH} 需修改 · ${sugCntH} 建议）` : ''}</span>
            <span class="cr-hist-chev" aria-hidden="true">${opts.isCollapsed ? '▸' : '▾'}</span>
          </button>`
        : `<span class="cr-pill ${h.verdict === 'pass' ? 'is-ok' : 'is-warn'}">${hFindings.length} 处问题</span>`;
      const subPill = subCode ? `<span class="cr-pill is-muted" title="${esc(subCode)}">${esc(subLabel)}</span>` : '';
      return `${mainPill}${subPill}`;
    }
    if (h?.verdict === 'pass') {
      if (subCode === 'PASS') {
        return `<span class="cr-pill is-ok" title="评审通过并已提交通过 (PASS)">✓ 已通过</span>`;
      }
      return `<span class="cr-pill is-ok">通过</span>${subCode ? `<span class="cr-pill is-muted" title="${esc(subCode)}">${esc(subLabel)}</span>` : ''}`;
    }
    return `<span class="cr-pill is-warn">0 处问题</span>${subCode ? `<span class="cr-pill is-muted" title="${esc(subCode)}">${esc(subLabel)}</span>` : ''}`;
  }

  function renderChangeBriefHTML(item, isWorking, mrDescHtml) {
    const linkedHtml = renderLinkedTaskCardHTML(item);
    const briefRaw = String(item.changeBrief || '').trim();
    const isGenBrief = Boolean(S.briefGeneratingIds[item.id]);
    const shortSha = item.headCommitSha ? String(item.headCommitSha).slice(0, 7) : '';
    let bodyHtml = '';
    if ((isWorking || isGenBrief) && !briefRaw) {
      bodyHtml = `
        <div class="cr-brief-card is-loading">
          <div class="cr-brief-hd">
            <span class="cr-section-lbl">改动解读</span>
            <span class="cr-pill is-accent"><span class="cr-spin-dot"></span>生成中</span>
          </div>
          <div class="cr-summary-placeholder">正在结合改动代码与关联需求生成改动解读…</div>
        </div>`;
    } else if (briefRaw) {
      const rendered = linkifyBriefFileRefs(renderMdSafe(briefRaw), item);
      bodyHtml = `
        <div class="cr-brief-card">
          <div class="cr-brief-hd">
            <span class="cr-section-lbl">改动解读</span>
            ${item.reviewRound > 0 ? `<span class="cr-pill is-accent">第 ${item.reviewRound} 轮 · 当前</span>` : ''}
            ${shortSha ? `<span class="cr-mono-chip">${esc(shortSha)}</span>` : ''}
            ${isGenBrief ? `<span class="cr-pill is-accent"><span class="cr-spin-dot"></span>更新中</span>` : ''}
            <div class="cr-brief-acts">
              <button type="button" class="cr-link-btn" data-cr-copy-brief="${esc(item.id)}">复制</button>
              ${!isWorking ? `<button type="button" class="cr-link-btn" data-cr-gen-brief="${esc(item.id)}"${isGenBrief ? ' disabled' : ''}>${isGenBrief ? '生成中…' : '重新生成'}</button>` : ''}
            </div>
          </div>
          <div class="cr-brief-body cr-md-body">${rendered}</div>
        </div>`;
    } else {
      bodyHtml = `
        <div class="cr-brief-card is-empty">
          <div class="cr-brief-hd">
            <span class="cr-section-lbl">改动解读</span>
          </div>
          <div class="cr-brief-empty-row">
            <span class="cr-muted">当前记录尚无改动解读</span>
            ${!isWorking ? `<button type="button" class="btn primary sm-mini-btn" data-cr-gen-brief="${esc(item.id)}"${isGenBrief ? ' disabled' : ''}>${isGenBrief ? '生成中…' : '生成改动解读'}</button>` : ''}
          </div>
        </div>`;
    }

    const curRoundNum = Number(item.reviewRound || 0);
    const pastBriefs = (Array.isArray(item.history) ? [...item.history].reverse() : [])
      .filter(h => String(h?.changeBrief || '').trim() && !(curRoundNum > 0 && Number(h.round) === curRoundNum && briefRaw));
    let histBriefsHtml = '';
    if (pastBriefs.length) {
      const isBriefRoundOpen = (h, idx) => {
        const k = `${item.id}:${h.round}`;
        return Object.prototype.hasOwnProperty.call(S.briefHistOpen, k) ? Boolean(S.briefHistOpen[k]) : idx === 0;
      };
      const allOpen = pastBriefs.every((h, idx) => isBriefRoundOpen(h, idx));
      histBriefsHtml = `
        <div class="cr-brief-hist-sec">
          <div class="cr-brief-hist-sec-hd">
            <span class="cr-section-lbl">历史轮次改动解读 (${pastBriefs.length})</span>
            <button type="button" class="cr-link-btn" data-cr-toggle-all-brief-hist="${esc(item.id)}">${allOpen ? '全部收起' : '全部展开'}</button>
          </div>
          <div class="cr-brief-hist-list">
            ${pastBriefs.map((h, idx) => {
              const hKey = `${item.id}:${h.round}`;
              const open = isBriefRoundOpen(h, idx);
              const previewTxt = stripMdPreview(h.summary || h.changeBrief || '');
              return `
                <div class="cr-brief-hist-card${open ? ' is-open' : ''}">
                  <div class="cr-brief-hist-hd">
                    <strong>第 ${h.round} 轮</strong>
                    ${h.commitSha ? `<span class="cr-mono-chip">${esc(String(h.commitSha).slice(0, 7))}</span>` : ''}
                    ${renderRoundVerdictPillsHTML(h, { interactive: false })}
                    <span class="cr-muted" style="margin-left:auto">${esc(relTime(h.reviewedAt))}</span>
                    <button type="button" class="cr-link-btn" data-cr-copy-hist-brief="${esc(String(h.round))}">复制</button>
                    <button type="button" class="cr-link-btn" data-cr-toggle-brief-hist="${esc(hKey)}">${open ? '收起 ▴' : '展开 ▾'}</button>
                  </div>
                  ${open
                    ? `<div class="cr-brief-body cr-brief-hist-body cr-md-body">${linkifyBriefFileRefs(renderMdSafe(h.changeBrief), item)}</div>`
                    : (previewTxt ? `<div class="cr-brief-hist-preview" data-cr-toggle-brief-hist="${esc(hKey)}">${esc(previewTxt)}</div>` : '')}
                </div>`;
            }).join('')}
          </div>
        </div>`;
    }
    return `${linkedHtml}${bodyHtml}${histBriefsHtml}${mrDescHtml || ''}`;
  }

  function renderDetailHTML(item) {
    const core = C();
    if (!item) {
      const stillLoading = !S.loaded || (S.loading && !S.items.length);
      return `
        <div class="cr-empty-stage">
          <div class="cr-empty-ico" aria-hidden="true">
            <svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><circle cx="18" cy="18" r="3"/><circle cx="6" cy="6" r="3"/><path d="M13 6h3a2 2 0 0 1 2 2v7"/><line x1="6" y1="9" x2="6" y2="21"/></svg>
          </div>
          <div class="cr-empty-title">${stillLoading ? '正在加载代码评审记录…' : (S.items.length ? '选择一条 MR 查看评审详情' : '暂无代码评审记录')}</div>
          ${stillLoading ? '' : `<div class="cr-empty-actions">
            ${S.listCollapsed ? '<button type="button" class="btn" data-cr-toggle-list-collapse="1">展开左侧列表</button>' : ''}
            <button type="button" class="btn primary" data-cr-open-trigger="1">+ 手动评审 MR</button>
            <button type="button" class="btn" data-cr-sync="1">${S.syncing ? '同步中…' : '同步指派给我的 MR'}</button>
          </div>`}
        </div>`;
    }

    const sm = STATUS_META[item.status] || { label: item.status || '未知', tone: 'muted' };
    const cfgCR = core?.ui?.snap?.settings?.codeReview || {};
    const curFmt = S.commentFormatOverride[item.id] || cfgCR.commentFormat || 'inline_and_summary';
    const findings = Array.isArray(item.findings) ? item.findings : [];
    const includedCnt = findings.filter(f => f.included !== false).length;
    const blockerCnt = findings.filter(f => f.included !== false && f.severity === 'blocker').length;
    const isWorking = item.status === 'queued' || item.status === 'reviewing';
    const canSubmit = !isWorking && item.status !== 'closed' && item.status !== 'passed';
    const isPublished = ['commented', 'passed', 'rejected'].includes(item.status);
    const isSumEditing = Boolean(S.summaryEditing[item.id]) || (!isPublished && !isWorking);
    const shortSha = item.headCommitSha ? String(item.headCommitSha).slice(0, 7) : '';

    const decisionButtonsHtml = renderDecisionButtonsHTML(item);

    const moreMenuHtml = S.menuOpenId === item.id ? `
      <div class="cr-more-menu" role="menu">
        ${canSubmit ? `<button type="button" data-cr-submit-draft="1">存为云效草稿</button>` : ''}
        ${canSubmit ? `<button type="button" data-cr-submit="NOT_PASS">提交不通过 (NOT_PASS)</button>` : ''}
        <button type="button" data-cr-dismiss="${esc(item.id)}">忽略此 MR</button>
        <button type="button" class="is-danger" data-cr-delete="${esc(item.id)}">删除本地记录</button>
      </div>` : '';

    const confirmBtnCls = S.pendingConfirm?.tone === 'danger' ? 'danger-solid' : (S.pendingConfirm?.tone === 'warn' ? 'warn-solid' : 'primary');
    const confirmBarHtml = S.pendingConfirm && S.pendingConfirm.itemId === item.id ? `
      <div class="cr-confirm-bar is-${esc(S.pendingConfirm.tone || 'primary')}" role="alertdialog" aria-label="${esc(S.pendingConfirm.title)}">
        <div class="cr-confirm-txt">
          <strong>${esc(S.pendingConfirm.title)}</strong>
          <span>${esc(S.pendingConfirm.note)}</span>
        </div>
        <div class="cr-confirm-acts">
          <button type="button" class="btn sm-mini-btn ${confirmBtnCls}" data-cr-confirm-action="1">确认执行</button>
          <button type="button" class="btn sm-mini-btn" data-cr-cancel-confirm="1">取消</button>
        </div>
      </div>` : '';

    const rerunBarHtml = S.rerunOpen ? `
      <div class="cr-rerun-bar">
        <input type="text" class="native-input" id="crRerunInput" value="${esc(S.rerunHint)}" placeholder="补充重评关注点（可选）" />
        <div class="cr-rerun-acts">
          <button type="button" class="btn primary sm-mini-btn" data-cr-confirm-rerun="${esc(item.id)}"${S.rerunningIds[item.id] ? ' disabled' : ''}>${S.rerunningIds[item.id] ? '提交中…' : '开始重评'}</button>
          <button type="button" class="btn sm-mini-btn" data-cr-toggle-rerun="1">取消</button>
        </div>
      </div>` : '';

    const riskAsideHtml = item.highRisk && Array.isArray(item.riskFlags) && item.riskFlags.length ? `
      <div class="cr-aside-sec cr-aside-card">
        <div class="cr-aside-lbl">
          <span>风险护栏</span>
          <span class="cr-aside-risk-cnt">${item.riskFlags.length} 项</span>
        </div>
        <div class="cr-risk-list">
          ${item.riskFlags.map(rf => `<div class="cr-risk-row"><span class="cr-risk-dot"></span><span>${esc(rf)}</span></div>`).join('')}
        </div>
      </div>` : '';

    const errorStripHtml = item.status === 'failed' && item.errorMsg ? `
      <div class="cr-err-strip">
        <span>⚠ ${esc(item.errorMsg)}</span>
      </div>` : '';

    const mrDescRaw = String(item.description || '').trim();
    const mrDescPreview = stripMdPreview(mrDescRaw);
    const mrDescOpen = Boolean(S.mrDescExpanded[item.id]);
    const mrDescHtml = mrDescRaw ? `
      <div class="cr-mr-desc-bar${mrDescOpen ? ' is-open' : ''}">
        <button type="button" class="cr-mr-desc-trigger" data-cr-toggle-desc="${esc(item.id)}" aria-expanded="${mrDescOpen ? 'true' : 'false'}">
          <span class="cr-mr-desc-chev" aria-hidden="true">${mrDescOpen ? '▾' : '▸'}</span>
          <span class="cr-mr-desc-lbl">MR 说明</span>
          ${!mrDescOpen ? `<span class="cr-mr-desc-preview">${esc(mrDescPreview)}</span>` : ''}
          <span class="cr-mr-desc-act">${mrDescOpen ? '收起' : '展开'}</span>
        </button>
        ${mrDescOpen ? `<div class="cr-mr-desc-body cr-md-body">${renderMdSafe(mrDescRaw)}</div>` : ''}
      </div>` : '';

    const allRounds = buildAllRoundsForItem(item);
    let tabBodyHtml = '';
    if (S.detailTab === 'brief') {
      tabBodyHtml = renderChangeBriefHTML(item, isWorking, mrDescHtml);
    } else if (S.detailTab === 'diff') {
      tabBodyHtml = renderDiffWorkbenchHTML(item, isWorking);
    } else if (S.detailTab === 'history') {
      const hist = allRounds;
      tabBodyHtml = hist.length
        ? `<div class="cr-hist-list">
            ${hist.map((h, hIdx) => {
              const hFindings = Array.isArray(h.findings) ? h.findings : [];
              const hKey = `${item.id}:${h.round}`;
              const isCollapsed = Object.prototype.hasOwnProperty.call(S.histCollapsed, hKey)
                ? Boolean(S.histCollapsed[hKey])
                : hIdx >= 3;
              const hFindingsHtml = hFindings.length && !isCollapsed ? `
                <div class="cr-hist-findings">
                  ${hFindings.map((f, fIdx) => {
                    const isBlocker = f.severity === 'blocker';
                    const isExcluded = f.included === false;
                    const locTxt = f.filePath ? `${f.filePath}${f.line > 0 ? ':' + f.line : ''}` : '全局';
                    const { fileName, shortDir, fullPath } = splitFindingPath(f.filePath);
                    const stateTags = [];
                    if (isExcluded) stateTags.push('<span class="cr-f-state">未勾选</span>');
                    if (f.published) stateTags.push('<span class="cr-f-state is-ok">已发</span>');
                    else if (f.isDraft) stateTags.push('<span class="cr-f-state is-draft">草稿</span>');
                    return `
                      <div class="cr-finding-card cr-hist-finding-card${isExcluded ? ' is-excluded' : ''}${isBlocker ? ' is-blocker' : ''}">
                        <div class="cr-finding-hd">
                          <span class="cr-sev-pill ${isBlocker ? 'is-blocker' : 'is-sug'}">${isBlocker ? '需修改' : '建议'}</span>
                          ${f.filePath
                            ? `<button type="button" class="cr-loc-btn" title="定位到当前变更 Diff · ${esc(fullPath)}${f.line > 0 ? ':' + f.line : ''}" data-cr-jump-hist-finding="${esc(String(h.round) + ':' + String(fIdx))}">
                                <span class="cr-loc-file">${esc(fileName)}</span>${f.line > 0 ? `<span class="cr-loc-line">:${f.line}</span>` : ''}${shortDir ? `<span class="cr-loc-dir">${esc(shortDir)}</span>` : ''}
                              </button>`
                            : `<span class="cr-loc-global">全局意见</span>`}
                          ${stateTags.length ? `<span class="cr-f-states">${stateTags.join('<span class="cr-dot-sep">·</span>')}</span>` : ''}
                          ${f.filePath ? `<div class="cr-finding-acts"><button type="button" class="cr-link-btn" title="复制位置" data-cr-copy-loc="${esc(locTxt)}">复制</button></div>` : ''}
                        </div>
                        <div class="cr-finding-body">
                          <div class="cr-finding-title">${esc(f.title || '')}</div>
                          ${f.detail && f.detail !== f.title ? `<div class="cr-finding-detail cr-md-body">${linkifyBriefFileRefs(renderMdSafe(f.detail), item)}</div>` : ''}
                          ${f.suggestion ? `<div class="cr-finding-sug cr-md-body"><strong>改法：</strong>${linkifyBriefFileRefs(renderMdSafe(f.suggestion), item)}</div>` : ''}
                        </div>
                      </div>`;
                  }).join('')}
                </div>` : '';
              return `
              <div class="cr-hist-card${h.isCurrent ? ' is-current' : ''}${hFindings.length && !isCollapsed ? ' is-expanded' : ''}">
                <div class="cr-hist-hd">
                  <strong>第 ${h.round} 轮</strong>
                  ${h.isCurrent ? '<span class="cr-pill is-accent">当前轮</span>' : ''}
                  ${h.commitSha ? `<span class="cr-mono-chip">${esc(String(h.commitSha).slice(0, 7))}</span>` : ''}
                  ${renderRoundVerdictPillsHTML(h, { interactive: true, hKey, isCollapsed })}
                  ${h.engine ? `<span class="cr-muted">${esc(h.engine)}</span>` : ''}
                  <span class="cr-muted" style="margin-left:auto">${esc(relTime(h.reviewedAt))}</span>
                </div>
                ${h.summary ? `<div class="cr-hist-sum cr-md-body">${linkifyBriefFileRefs(renderMdSafe(h.summary), item)}</div>` : ''}
                ${h.changeBrief ? `
                  <div class="cr-hist-brief-wrap">
                    <button type="button" class="cr-link-btn" data-cr-toggle-hist-brief="${esc(hKey)}">${S.histBriefOpen[hKey] ? '收起该轮改动解读 ▴' : '查看该轮改动解读 ▾'}</button>
                    ${S.histBriefOpen[hKey] ? `<div class="cr-brief-body cr-hist-brief-body cr-md-body">${linkifyBriefFileRefs(renderMdSafe(h.changeBrief), item)}</div>` : ''}
                  </div>` : ''}
                ${hFindingsHtml}
              </div>`;
            }).join('')}
          </div>`
        : '<div class="cr-empty-sub">暂无评审轮次记录</div>';
    } else {
      const ordered = getOrderedFindings(item);

      const addDraft = S.addingFinding && S.addingFinding.itemId === item.id ? S.addingFinding : null;
      const addFindingHtml = addDraft ? `
        <div class="cr-add-finding-box">
          <div class="cr-diff-ic-hd">
            <span class="cr-section-lbl">新增评审意见</span>
            <div class="cr-fmt-seg">
              <button type="button" class="${addDraft.severity === 'blocker' ? 'active' : ''}" data-cr-af-sev="blocker">需修改</button>
              <button type="button" class="${addDraft.severity !== 'blocker' ? 'active' : ''}" data-cr-af-sev="suggestion">建议</button>
            </div>
          </div>
          <div class="cr-af-loc-row">
            <input type="text" class="native-input" id="crAfFile" value="${esc(addDraft.filePath || '')}" placeholder="文件路径（可选，留空为全局意见）" />
            <input type="number" class="native-input cr-af-line" id="crAfLine" min="1" value="${esc(addDraft.line || '')}" placeholder="行号" />
          </div>
          <input type="text" class="native-input" id="crAfTitle" value="${esc(addDraft.title || '')}" placeholder="问题标题 *" />
          <textarea class="native-ta" id="crAfDetail" rows="2" placeholder="问题描述（支持 Markdown，可选）">${esc(addDraft.detail || '')}</textarea>
          <input type="text" class="native-input" id="crAfSug" value="${esc(addDraft.suggestion || '')}" placeholder="改法建议（可选）" />
          <div class="cr-diff-ic-acts">
            <button type="button" class="btn primary sm-mini-btn" data-cr-save-add-finding="1">加入意见列表</button>
            <button type="button" class="btn sm-mini-btn" data-cr-cancel-add-finding="1">取消</button>
          </div>
        </div>` : '';

      const findingsHtml = ordered.length
        ? `<div class="cr-findings-list">
            ${ordered.map(({ f, fIdx }) => {
              const inc = f.included !== false;
              const isBlocker = f.severity === 'blocker';
              const isEdit = S.editingFindingId === f.id;
              const locTxt = f.filePath ? `${f.filePath}${f.line > 0 ? ':' + f.line : ''}` : '全局';
              const { fileName, shortDir, fullPath } = splitFindingPath(f.filePath);
              const stateTags = [];
              if (curFmt === 'inline_and_summary') {
                stateTags.push(f.inlineValid
                  ? '<span class="cr-f-state is-inline">行内</span>'
                  : '<span class="cr-f-state" title="行号不在变更 hunk 内，提交时将自动合并进全局总结">合并全局</span>');
              }
              if (f.published) stateTags.push('<span class="cr-f-state is-ok">已发</span>');
              else if (f.isDraft) stateTags.push('<span class="cr-f-state is-draft">草稿</span>');
              return `
              <div class="cr-finding-card${inc ? '' : ' is-excluded'}${isBlocker ? ' is-blocker' : ''}${isEdit ? ' is-editing' : ''}">
                <div class="cr-finding-hd">
                  <label class="cr-chk-wrap" title="勾选后将随评审一起提交到云效">
                    <input type="checkbox" data-cr-toggle-finding="${fIdx}"${inc ? ' checked' : ''}${isWorking ? ' disabled' : ''} />
                  </label>
                  <span class="cr-sev-pill ${isBlocker ? 'is-blocker' : 'is-sug'}">${isBlocker ? '需修改' : '建议'}</span>
                  ${f.filePath
                    ? `<button type="button" class="cr-loc-btn" title="点击定位到变更 Diff · ${esc(fullPath)}${f.line > 0 ? ':' + f.line : ''}" data-cr-jump-finding="${fIdx}">
                        <span class="cr-loc-file">${esc(fileName)}</span>${f.line > 0 ? `<span class="cr-loc-line">:${f.line}</span>` : ''}${shortDir ? `<span class="cr-loc-dir">${esc(shortDir)}</span>` : ''}
                      </button>`
                    : `<span class="cr-loc-global">全局意见</span>`}
                  ${stateTags.length ? `<span class="cr-f-states">${stateTags.join('<span class="cr-dot-sep">·</span>')}</span>` : ''}
                  <div class="cr-finding-acts">
                    ${f.filePath ? `<button type="button" class="cr-link-btn" title="复制位置" data-cr-copy-loc="${esc(locTxt)}">复制</button>` : ''}
                    <button type="button" class="cr-link-btn" data-cr-edit-finding="${esc(f.id)}">${isEdit ? '完成' : '编辑'}</button>
                    <button type="button" class="cr-link-btn" data-cr-ignore-rule="${fIdx}" title="把这类问题记入当前仓库忽略规则，后续评审不再报">忽略此类</button>
                    ${!isWorking ? `<button type="button" class="cr-link-btn is-danger" data-cr-del-finding="${fIdx}" title="删除该条问题">删除</button>` : ''}
                  </div>
                </div>
                ${isEdit ? `
                  <div class="cr-finding-edit">
                    <div class="cr-edit-sev-row">
                      <div class="cr-fmt-seg">
                        <button type="button" class="${isBlocker ? 'active' : ''}" data-cr-edit-sev="blocker" data-cr-f-idx="${fIdx}">需修改</button>
                        <button type="button" class="${!isBlocker ? 'active' : ''}" data-cr-edit-sev="suggestion" data-cr-f-idx="${fIdx}">建议</button>
                      </div>
                      <button type="button" class="btn sm-mini-btn" style="margin-left:auto" data-cr-edit-finding="${esc(f.id)}">完成编辑</button>
                    </div>
                    <input type="text" class="native-input" data-cr-f-field="title" data-cr-f-idx="${fIdx}" value="${esc(f.title || '')}" placeholder="问题标题" />
                    <textarea class="native-ta" rows="2" data-cr-f-field="detail" data-cr-f-idx="${fIdx}" placeholder="问题描述">${esc(f.detail || '')}</textarea>
                    <input type="text" class="native-input" data-cr-f-field="suggestion" data-cr-f-idx="${fIdx}" value="${esc(f.suggestion || '')}" placeholder="改法建议（可选）" />
                  </div>` : `
                  <div class="cr-finding-body">
                    <div class="cr-finding-title">${esc(f.title || '')}</div>
                    ${f.detail && f.detail !== f.title ? `<div class="cr-finding-detail cr-md-body">${linkifyBriefFileRefs(renderMdSafe(f.detail), item)}</div>` : ''}
                    ${f.suggestion ? `<div class="cr-finding-sug cr-md-body"><strong>改法：</strong>${linkifyBriefFileRefs(renderMdSafe(f.suggestion), item)}</div>` : ''}
                  </div>`}
              </div>`;
            }).join('')}
          </div>`
        : (!isWorking && item.status !== 'failed' && item.verdict === 'pass'
          ? `<div class="cr-pass-card"><span class="cr-pass-ico">✓</span><div><strong>未发现需要修改的实质问题</strong>${item.highRisk ? '<span class="cr-muted" style="margin-left:8px">命中高风险护栏，请人工确认后通过</span>' : ''}</div></div>`
          : (isWorking ? '' : '<div class="cr-empty-sub">暂无具体问题条目</div>'));

      tabBodyHtml = `
        ${mrDescHtml}
        <div class="cr-findings-sec">
          <div class="cr-findings-sec-hd">
            <span class="cr-section-lbl">问题明细${findings.length ? ` (${includedCnt}/${findings.length})` : ''}</span>
            <div class="cr-batch-bar">
              ${findings.length && !isWorking ? `
                <button type="button" class="cr-link-btn" data-cr-batch-sel="all">全选</button>
                <button type="button" class="cr-link-btn" data-cr-batch-sel="blockers">仅需修改</button>
                <button type="button" class="cr-link-btn" data-cr-batch-sel="none">全不选</button>` : ''}
              ${!isWorking ? `<button type="button" class="btn sm-mini-btn" data-cr-open-add-finding="1">+ 添加意见</button>` : ''}
            </div>
          </div>
          ${addFindingHtml}
          ${findingsHtml}
        </div>`;
    }

    const isPassed = item.status === 'passed';
    const summaryInnerHtml = `
      <div class="cr-aside-lbl">
        <span>评审总结</span>
        ${isPublished && !isWorking ? `<button type="button" class="cr-link-btn" data-cr-toggle-sum-edit="${esc(item.id)}">${S.summaryEditing[item.id] ? '完成编辑' : '修改重发'}</button>` : ''}
      </div>
      ${isWorking
        ? `<div class="cr-summary-placeholder">正在生成自然评审意见…</div>`
        : (isSumEditing
          ? `<textarea class="native-ta cr-summary-ta" id="crSummaryTa" rows="6" data-cr-summary="${esc(item.id)}" placeholder="编辑将提交到云效的评审意见">${esc(item.summary || '')}</textarea>
             <div class="cr-aside-fmt-row">
               <span class="cr-muted">评论方式</span>
               <div class="cr-fmt-seg" role="tablist">
                 <button type="button" class="${curFmt === 'inline_and_summary' ? 'active' : ''}" data-cr-fmt="inline_and_summary">行内 + 总结</button>
                 <button type="button" class="${curFmt === 'global_only' ? 'active' : ''}" data-cr-fmt="global_only">仅全局</button>
               </div>
             </div>`
          : `<div class="cr-summary-prose cr-md-body">${item.summary ? linkifyBriefFileRefs(renderMdSafe(item.summary), item) : '<span class="cr-muted">暂无文字总结</span>'}</div>`)}
      ${item.writebackNote ? `<div class="cr-wb-note">${esc(item.writebackNote)}</div>` : ''}`;

    const summaryAsideHtml = `
      <div class="cr-aside-sec cr-aside-card">
        ${summaryInnerHtml}
      </div>`;

    const metaRows = [
      ['提交人', esc(item.authorName || '未知')],
      ['改动规模', `${item.changedFiles || 0} 文件 · <em class="cr-stat-add">+${item.addedLines || 0}</em> <em class="cr-stat-del">-${item.deletedLines || 0}</em>`],
    ];
    if (item.linkedWorkitemSerial || item.linkedWorkitemTitle) {
      const linkLbl = item.linkedWorkitemSerial || item.linkedWorkitemTitle;
      const linkValHtml = `<button type="button" class="cr-link-btn cr-mono-val" data-cr-jump-linked="${esc(item.id)}" title="${esc(item.linkedWorkitemTitle || linkLbl)}">${esc(linkLbl)}${!item.linkedTaskId ? ' ↗' : ''}</button>`;
      metaRows.push(['关联需求', linkValHtml]);
    }
    if (shortSha) metaRows.push(['PatchSet', `<span class="cr-mono-val">${item.patchSetCount ? `v${item.patchSetCount} · ` : ''}${esc(shortSha)}</span>`]);
    const reviewerHostName = resolveReviewerHostName(item);
    const headerHostHtml = reviewerHostName
      ? (isWorking
        ? renderReviewerHostBadgeHTML(item, { compact: true })
        : `<span class="cr-card-host-muted" title="${esc(`评审主机：${reviewerHostName}`)}">${esc(reviewerHostName)}</span>`)
      : '';
    if (reviewerHostName) {
      metaRows.push(['评审主机', `<span class="cr-kv-host" title="${esc(`评审主机：${reviewerHostName}`)}">${esc(reviewerHostName)}</span>`]);
    }
    if (item.engine) metaRows.push(['评审引擎', `${esc(item.engine)}${item.durationMs ? ` · ${esc(fmtDur(item.durationMs))}` : ''}`]);
    if (item.inspectedLocalRepo) metaRows.push(['本地核查', `已查 ${esc(item.inspectedLocalRepo)}`]);
    if (item.lastReviewedAt || item.updatedAt) metaRows.push(['更新时间', esc(relTime(item.lastReviewedAt || item.updatedAt))]);

    const wrapClasses = [
      'cr-detail-wrap',
      S.asideCollapsed ? 'is-aside-collapsed' : '',
      S.asideDrawerOpen ? 'is-aside-drawer-open' : '',
      S.detailTab === 'diff' ? 'is-diff-tab' : '',
    ].filter(Boolean).join(' ');

    const pubSummary = getPublishSummary(item);
    const submittedBannerHtml = pubSummary.isAlreadySubmitted && !isWorking ? `
      <div class="cr-submitted-banner ${pubSummary.isRejected ? 'is-rejected' : 'is-commented'}">
        <span class="cr-submitted-banner-main">
          <span class="cr-submitted-ico" aria-hidden="true">${pubSummary.isRejected ? '✕' : '✓'}</span>
          <span>${pubSummary.isRejected ? '已提交不通过' : '已发布意见到云效'}</span>
        </span>
        <span class="cr-submitted-meta">${esc(renderSubmittedBannerMetaText(item, pubSummary))}</span>
      </div>` : '';

    const asidePrimaryHtml = isPassed ? `
      <div class="cr-aside-sec cr-aside-card is-passed">
        <div class="cr-passed-banner">
          <span class="cr-passed-banner-main">
            <span class="cr-passed-ico" aria-hidden="true">✓</span>
            <span>已通过云效评审</span>
          </span>
          <div class="cr-more-wrap">
            <button type="button" class="cr-aside-more-btn" data-cr-more="${esc(item.id)}" title="更多操作" aria-label="更多操作">
              <svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>
            </button>
            ${moreMenuHtml}
          </div>
        </div>
        ${summaryInnerHtml}
        <div class="cr-decision-stack is-subtle">${decisionButtonsHtml}</div>
        ${confirmBarHtml}
        ${rerunBarHtml}
      </div>` : `
      <div class="cr-aside-sec cr-aside-card">
        <div class="cr-aside-lbl">
          <span>提交决策</span>
          <div class="cr-more-wrap">
            <button type="button" class="cr-aside-more-btn" data-cr-more="${esc(item.id)}" title="更多操作" aria-label="更多操作">
              <svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>
            </button>
            ${moreMenuHtml}
          </div>
        </div>
        ${submittedBannerHtml}
        <div class="cr-decision-stack">${decisionButtonsHtml}</div>
        ${confirmBarHtml}
        ${rerunBarHtml}
        ${errorStripHtml}
      </div>
      ${summaryAsideHtml}`;

    return `
      <div class="${wrapClasses}">
        <div class="cr-center-col">
          <div class="cr-center-hd">
            <div class="cr-center-top">
              <button type="button" class="btn sm-mini-btn cr-list-toggle-btn" data-cr-toggle-drawer="1" title="展开/收起 MR 列表">列表</button>
              <button type="button" class="cr-pane-toggle${S.listCollapsed ? '' : ' is-active'}" data-cr-toggle-list-collapse="1" title="${S.listCollapsed ? '展开左侧 MR 列表' : '收起左侧 MR 列表'}" aria-label="切换左侧列表">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="16" rx="2"/><line x1="9" y1="4" x2="9" y2="20"/></svg>
              </button>
              <span class="cr-hd-repo">${esc(item.repoName || item.repoId)}</span>
              <span class="cr-hd-num">#${esc(item.localId)}</span>
              <span class="cr-pill is-${sm.tone}">${sm.spin ? '<span class="cr-spin-dot"></span>' : ''}${esc(sm.label)}</span>
              ${headerHostHtml}
              ${item.sourceBranch || item.targetBranch ? `<span class="cr-hd-branch" title="${esc((item.sourceBranch || '?') + ' → ' + (item.targetBranch || '?'))}">${esc(item.sourceBranch || '?')} → ${esc(item.targetBranch || '?')}</span>` : ''}
              <div class="cr-center-top-r">
                ${item.url ? `<button type="button" class="cr-ext-link" data-cr-open-url="${esc(item.url)}">云效打开 ↗</button>` : ''}
                <button type="button" class="cr-pane-toggle cr-aside-toggle-btn${S.asideCollapsed ? '' : ' is-active'}" data-cr-toggle-aside-collapse="1" title="${S.asideCollapsed ? '展开右侧决策栏' : '收起右侧决策栏'}" aria-label="切换右侧决策栏">
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="16" rx="2"/><line x1="15" y1="4" x2="15" y2="20"/></svg>
                  <span class="cr-aside-toggle-lbl">决策栏</span>
                </button>
              </div>
            </div>
            <h3 class="cr-detail-title">${esc(item.title || item.displayTitle)}</h3>
            <div class="cr-detail-tabs">
              <button type="button" class="${S.detailTab === 'brief' ? 'active' : ''}" data-cr-tab="brief">改动解读</button>
              <button type="button" class="${S.detailTab === 'review' ? 'active' : ''}" data-cr-tab="review">评审意见${findings.length ? ` (${findings.length})` : ''}</button>
              <button type="button" class="${S.detailTab === 'diff' ? 'active' : ''}" data-cr-tab="diff">变更 Diff${item.changedFiles ? ` (${item.changedFiles})` : ''}</button>
              <button type="button" class="${S.detailTab === 'history' ? 'active' : ''}" data-cr-tab="history">历史轮次${allRounds.length ? ` (${allRounds.length})` : ''}</button>
            </div>
          </div>
          <div class="cr-detail-body${S.detailTab === 'diff' ? ' is-diff-mode' : ''}">${tabBodyHtml}</div>
        </div>
        <div class="cr-splitter cr-splitter-aside" data-cr-split="aside" role="separator" aria-orientation="vertical" title="拖拽调整右侧决策栏宽度（双击重置）"></div>
        <div class="cr-aside-backdrop" data-cr-close-aside-drawer="1"></div>
        <aside class="cr-aside-col">
          ${asidePrimaryHtml}
          ${riskAsideHtml}
          <div class="cr-aside-sec cr-aside-card">
            <div class="cr-aside-lbl"><span>MR 概览</span></div>
            <div class="cr-kv-list">
              ${metaRows.map(([k, v]) => `<div class="cr-kv"><span>${k}</span><span>${v}</span></div>`).join('')}
            </div>
          </div>
        </aside>
      </div>`;
  }

  function renderListCardsHTML(list, sel) {
    if (!list.length) {
      if (!S.loaded || S.loading) {
        return `<div class="cr-list-empty">正在加载评审记录…</div>`;
      }
      if (S.items.length && hasActiveListFilters()) {
        return `<div class="cr-list-empty">
          <div>当前筛选下没有匹配的 MR</div>
          <button type="button" class="btn sm-mini-btn cr-empty-reset-btn" data-cr-reset-filters="1">清除筛选</button>
        </div>`;
      }
      return `<div class="cr-list-empty">当前筛选下没有 MR</div>`;
    }
    return list.map(it => {
      const sm = STATUS_META[it.status] || { label: it.status, tone: 'muted' };
      const active = sel && sel.id === it.id;
      const isPassed = it.status === 'passed';
      const fList = Array.isArray(it.findings) ? it.findings : [];
      const fCnt = fList.length;
      const blkCnt = fList.filter(x => x.included !== false && x.severity === 'blocker').length;
      const liveHint = it.status === 'reviewing' && (it.progressText || it.stage) ? (it.progressText || it.stage) : '';
      const isLive = it.status === 'reviewing' || it.status === 'queued';
      const remoteHostName = resolveReviewerHostName(it);
      const remoteHostHtml = remoteHostName
        ? (isLive
          ? renderReviewerHostBadgeHTML(it, { compact: true })
          : `<span class="cr-card-host-muted" title="${esc(`评审主机：${remoteHostName}`)}">${esc(remoteHostName)}</span>`)
        : '';
      const stateHtml = isPassed
        ? `<span class="cr-row-state is-ok">✓ ${esc(sm.label)}</span>`
        : `<span class="cr-row-state is-${sm.tone}">${sm.spin ? '<span class="cr-spin-dot"></span>' : '<span class="cr-state-dot"></span>'}${esc(sm.label)}</span>`;
      return `
      <div class="cr-card${active ? ' active' : ''}${isPassed ? ' is-passed' : ''}" data-cr-select="${esc(it.id)}" role="button" tabindex="0">
        <div class="cr-card-top">
          <span class="cr-row-repo">${esc(it.repoName || it.repoId)}</span>
          <span class="cr-row-num">#${esc(it.localId)}</span>
          ${it.highRisk && !isPassed ? '<span class="cr-card-risk" title="命中高风险护栏">⚠</span>' : ''}
          ${stateHtml}
        </div>
        <div class="cr-card-title">${esc(it.title || it.displayTitle)}</div>
        ${liveHint ? `<div class="cr-card-stage">${esc(liveHint)}</div>` : ''}
        <div class="cr-card-meta">
          <span class="cr-card-author">${esc(it.authorName || '')}${it.targetBranch ? ` · ${esc(it.targetBranch)}` : ''}</span>
          ${remoteHostHtml}
          ${blkCnt > 0 ? `<span class="cr-card-blockers">${blkCnt} 需改</span>` : (fCnt > 0 ? `<span class="cr-card-issues">${fCnt} 问题</span>` : '')}
          <span class="cr-card-time">${esc(relTime(it.updatedAt || it.mrUpdatedAt))}</span>
        </div>
      </div>`;
    }).join('');
  }

  function computeCounts() {
    const base = baseFilteredItems();
    return {
      all: S.hideClosed ? base.filter(x => x.status !== 'closed' && x.status !== 'skipped').length : base.length,
      pending: base.filter(x => ['awaiting_confirm', 'draft_saved', 'failed'].includes(x.status)).length,
      active: base.filter(x => ['queued', 'reviewing'].includes(x.status)).length,
      issues: base.filter(x => x.verdict === 'issues' || ['commented', 'rejected'].includes(x.status)).length,
      passed: base.filter(x => x.status === 'passed').length,
    };
  }

  function renderListSyncRightHTML(list, hasClosed) {
    const parts = [];
    if (hasActiveFacetFilters()) {
      parts.push(`<span class="cr-sync-ts" data-cr-list-count="1">${list.length}/${S.items.length}</span>`);
    } else if (!(hasClosed && S.filter === 'all')) {
      parts.push(`<span class="cr-sync-ts" data-cr-list-count="1">${list.length} 项</span>`);
    }
    if (hasClosed && S.filter === 'all') {
      parts.push(`<button type="button" class="cr-mini-flt${S.hideClosed ? ' active' : ''}" data-cr-toggle-hide-closed="1" title="隐藏已关闭与已忽略的 MR">${S.hideClosed ? '已隐藏关闭' : '隐藏关闭'}</button>`);
    }
    if (hasActiveListFilters()) {
      parts.push(`<button type="button" class="cr-mini-flt cr-reset-flt-btn" data-cr-reset-filters="1" title="清空所有搜索与筛选条件">重置</button>`);
    }
    return parts.join('');
  }

  function renderFilterRowHTML(counts) {
    return [
      ['all', '全部'],
      ['pending', '待确认'],
      ['active', '进行中'],
      ['issues', '有问题'],
      ['passed', '已通过'],
    ].map(([k, lbl]) => `<button type="button" class="cr-filter-chip${S.filter === k ? ' active' : ''}${counts[k] === 0 && k !== 'all' ? ' is-zero' : ''}" data-cr-filter="${k}">${lbl}${counts[k] > 0 ? ` <span>${counts[k]}</span>` : ''}</button>`).join('');
  }

  function updateListDOM(preserveScroll = false) {
    const stage = document.getElementById('mainStage');
    if (!stage || !stage.querySelector('.cr-shell')) {
      rerenderIfActive(true);
      return;
    }
    const list = filteredItems();
    const sel = getSelectedItem();
    if (sel && sel.id !== S.selectedId) S.selectedId = sel.id;
    const filterRow = stage.querySelector('.cr-filter-row');
    if (filterRow) filterRow.innerHTML = renderFilterRowHTML(computeCounts());
    const listScroll = stage.querySelector('.cr-list-scroll');
    if (listScroll) {
      const prevScroll = preserveScroll ? listScroll.scrollTop : 0;
      const nextHtml = renderListCardsHTML(list, sel);
      if (listScroll.innerHTML !== nextHtml) {
        listScroll.innerHTML = nextHtml;
        if (preserveScroll && prevScroll > 0) listScroll.scrollTop = prevScroll;
      }
    }
    const hasClosed = S.items.some(x => x.status === 'closed' || x.status === 'skipped');
    const syncR = stage.querySelector('.cr-list-sync-r');
    if (syncR) syncR.innerHTML = renderListSyncRightHTML(list, hasClosed);
    const clearBtn = stage.querySelector('#crSearchClear');
    if (clearBtn) clearBtn.classList.toggle('is-hidden', !S.search);
    const authorSel = stage.querySelector('#crAuthorFilter');
    if (authorSel) authorSel.classList.toggle('is-active', Boolean(S.authorFilter));
    const timeSel = stage.querySelector('#crTimeFilter');
    if (timeSel) timeSel.classList.toggle('is-active', Boolean(S.timeFilter));
    const repoSel = stage.querySelector('#crRepoFilter');
    if (repoSel) repoSel.classList.toggle('is-active', Boolean(S.repoFilter));
    syncPanelSig();
  }

  function patchInlineComposerInDOM() {
    const box = document.querySelector('.cr-diff-box');
    if (!box) return false;
    box.querySelectorAll('[data-cr-inline-composer]').forEach(el => el.remove());
    const draft = S.inlineCommentDraft;
    if (!draft) return true;
    const normDraft = normDiffPath(draft.filePath).toLowerCase();
    const candidates = box.querySelectorAll(`.cr-diff-line[data-cr-diff-line="${draft.line}"]`);
    let targetLineEl = null;
    for (const el of candidates) {
      const ef = normDiffPath(el.dataset.crDiffFile || '').toLowerCase();
      if (!ef || ef === normDraft) { targetLineEl = el; break; }
    }
    if (!targetLineEl) return false;
    let anchor = targetLineEl;
    while (anchor.nextElementSibling && anchor.nextElementSibling.classList.contains('cr-diff-inline-finding')) {
      anchor = anchor.nextElementSibling;
    }
    anchor.insertAdjacentHTML('afterend', renderInlineComposerHTML(draft));
    return true;
  }

  function patchFileReviewedInDOM(cur, fp, isRev) {
    const wb = document.querySelector('.cr-diff-workbench');
    if (!wb) return false;
    const { files, reviewedSet, visibleFiles } = buildDiffTreeData(cur);
    const reviewedCount = files.filter(f => reviewedSet.has(normDiffPath(f.path))).length;
    const progEl = wb.querySelector('.cr-diff-progress-txt');
    if (progEl) {
      progEl.innerHTML = `已审 <strong>${reviewedCount}</strong> / ${files.length}${cur.changedFiles > files.length ? `（共 ${cur.changedFiles}）` : ''}`;
    }
    if (S.diffFileFilter === 'unreviewed') {
      updateDiffTreeDOM();
    } else {
      const row = wb.querySelector(`.cr-diff-tree-row[data-cr-select-diff-file="${CSS.escape(fp)}"]`);
      if (row) {
        row.classList.toggle('is-reviewed', isRev);
        const chk = row.querySelector('[data-cr-toggle-file-reviewed]');
        if (chk) {
          chk.checked = isRev;
          chk.title = isRev ? '取消已审标记' : '标记此文件已审';
        }
      }
    }
    const selPath = resolveDiffFileForItem(cur, S.selectedDiffFile[cur.id]);
    const markBtn = wb.querySelector('[data-cr-mark-file-next]');
    if (markBtn && selPath) {
      const selRev = reviewedSet.has(normDiffPath(selPath));
      const navList = visibleFiles.some(f => f.path === selPath) ? visibleFiles : files;
      const navIdx = navList.findIndex(f => f.path === selPath);
      const nextFile = navIdx >= 0 && navIdx < navList.length - 1 ? navList[navIdx + 1].path : '';
      const nextUnreviewed = navList.find((f, idx) => idx > navIdx && !reviewedSet.has(normDiffPath(f.path)))
        || navList.find(f => f.path !== selPath && !reviewedSet.has(normDiffPath(f.path)))
        || files.find(f => f.path !== selPath && !reviewedSet.has(normDiffPath(f.path)));
      markBtn.classList.toggle('is-reviewed-btn', selRev);
      markBtn.classList.toggle('cr-mark-rev-btn', !selRev);
      markBtn.dataset.crNextFile = nextUnreviewed ? nextUnreviewed.path : nextFile;
      markBtn.textContent = selRev ? '✓ 已审' : (nextUnreviewed ? '已审 · 下一个' : '标记已审');
    }
    return true;
  }

  function patchFindingIncludedInDOM(cur, idx, included) {
    const detailCol = document.querySelector('.cr-detail-col');
    if (!detailCol) return false;
    detailCol.querySelectorAll(`[data-cr-toggle-finding="${idx}"]`).forEach(chk => {
      chk.checked = included;
      const card = chk.closest('.cr-finding-card, .cr-diff-inline-finding');
      if (card) card.classList.toggle('is-excluded', !included);
    });
    const findings = Array.isArray(cur.findings) ? cur.findings : [];
    const includedCnt = findings.filter(f => f.included !== false).length;
    const secLbl = detailCol.querySelector('.cr-findings-sec-hd .cr-section-lbl');
    if (secLbl) secLbl.textContent = `问题明细${findings.length ? ` (${includedCnt}/${findings.length})` : ''}`;
    if (S.detailTab === 'diff') updateDiffTreeDOM();
    // Refresh only the decision buttons & submitted meta in the right aside (O(1), zero diff rebuild)
    const subMeta = detailCol.querySelector('.cr-submitted-meta');
    if (subMeta) {
      subMeta.textContent = renderSubmittedBannerMetaText(cur, getPublishSummary(cur));
    }
    const decStack = detailCol.querySelector('.cr-decision-stack');
    if (decStack) {
      decStack.innerHTML = renderDecisionButtonsHTML(cur);
    }
    return true;
  }

  function mountCodeReviewMdEditors(root) {
    const mount = C()?.mountUniversalMdEditor;
    if (!root || typeof mount !== 'function') return;
    const sumTa = root.querySelector('#crSummaryTa');
    if (sumTa) mount(sumTa, { minHeight: 150, maxHeight: 340, compact: true });
    const afDetail = root.querySelector('#crAfDetail');
    if (afDetail) mount(afDetail, { minHeight: 110, maxHeight: 260, compact: true });
    root.querySelectorAll('textarea[data-cr-f-field="detail"]').forEach(ta => {
      mount(ta, { minHeight: 110, maxHeight: 260, compact: true });
    });
  }

  function syncActiveCardInList(stage, selectedId) {
    const listScroll = stage?.querySelector('.cr-list-scroll');
    if (!listScroll) return;
    const prevActives = listScroll.querySelectorAll('.cr-card.active');
    prevActives.forEach(el => {
      if (!selectedId || el.dataset.crSelect !== selectedId) {
        el.classList.remove('active');
      }
    });
    if (selectedId) {
      const escId = (typeof CSS !== 'undefined' && typeof CSS.escape === 'function')
        ? CSS.escape(selectedId)
        : String(selectedId).replace(/["\\]/g, '\\$&');
      const target = listScroll.querySelector(`.cr-card[data-cr-select="${escId}"]`);
      if (target && !target.classList.contains('active')) {
        target.classList.add('active');
      }
    }
  }

  function computePanelSig() {
    return `${S.itemsVersion}|${S.loaded ? 1 : 0}|${(!S.loaded && S.loading) ? 1 : 0}|${S.syncing ? 1 : 0}|${S.selectedId}|${S.filter}|${S.repoFilter}|${S.authorFilter}|${S.timeFilter}|${S.dateFrom}|${S.dateTo}|${S.search}|${S.hideClosed ? 1 : 0}|${S.detailTab}|${S.triggerOpen ? 1 : 0}|${S.rerunOpen ? 1 : 0}|${S.editingFindingId}|${S.addingFinding ? 1 : 0}`;
  }

  function syncPanelSig() {
    S.lastPanelSig = computePanelSig();
  }

  function updateDetailDOM(opts = {}) {
    const stage = document.getElementById('mainStage');
    if (!stage || !stage.querySelector('.cr-shell')) {
      rerenderIfActive(true);
      return;
    }
    const sel = getSelectedItem();
    const detailCol = stage.querySelector('.cr-detail-col');
    const resetScroll = Boolean(opts && opts.resetScroll);
    if (detailCol) {
      let prevScroll = 0, prevAsideScroll = 0, prevTreeScroll = 0, prevDiffScroll = 0;
      if (!resetScroll) {
        const prevBody = detailCol.querySelector('.cr-detail-body');
        prevScroll = prevBody ? prevBody.scrollTop : 0;
        prevAsideScroll = detailCol.querySelector('.cr-aside-col')?.scrollTop || 0;
        prevTreeScroll = detailCol.querySelector('.cr-diff-tree-list')?.scrollTop || 0;
        prevDiffScroll = detailCol.querySelector('.cr-diff-viewer-body')?.scrollTop || 0;
      }
      detailCol.innerHTML = renderDetailHTML(sel);
      mountCodeReviewMdEditors(detailCol);
      if (!resetScroll) {
        const nextBody = detailCol.querySelector('.cr-detail-body');
        if (nextBody && prevScroll > 0) nextBody.scrollTop = prevScroll;
        const nextAside = detailCol.querySelector('.cr-aside-col');
        if (nextAside && prevAsideScroll > 0) nextAside.scrollTop = prevAsideScroll;
        const nextTree = detailCol.querySelector('.cr-diff-tree-list');
        if (nextTree && prevTreeScroll > 0) nextTree.scrollTop = prevTreeScroll;
        const nextDiff = detailCol.querySelector('.cr-diff-viewer-body');
        if (nextDiff && prevDiffScroll > 0) nextDiff.scrollTop = prevDiffScroll;
      }
    }
    // O(1) active card highlight without scanning all 200 cards or disturbing list scroll position
    syncActiveCardInList(stage, sel?.id || '');
    syncPanelSig();
    if (sel && S.detailTab === 'diff') {
      const hasFiles = Array.isArray(sel.files) && sel.files.length > 0;
      if (hasFiles) {
        const fp = resolveDiffFileForItem(sel, S.selectedDiffFile[sel.id]);
        if (fp) {
          const fk = diffFileCacheKey(sel, fp);
          if (!Object.prototype.hasOwnProperty.call(S.diffFileCache, fk) && !S.diffFileError[fk]) {
            ensureFileDiffLoaded(sel, fp);
          }
        }
      } else if (getCachedDiff(sel) === null && !S.diffError[diffCacheKey(sel)]) {
        ensureDiffLoaded(sel);
      }
    }
  }

  let activeSplit = null;

  function isEditingInsidePanel(stage) {
    if (activeSplit || S.pointerDownInPanel || (S.listScrollingUntil && Date.now() < S.listScrollingUntil) || S.editingFindingId || S.inlineCommentDraft || S.addingFinding || S.rerunOpen || S.triggerOpen || S.pendingConfirm || S.linkEditOpenId || (S.selectedId && (S.summaryEditing[S.selectedId] || S.linkSavingIds[S.selectedId] || S.briefGeneratingIds[S.selectedId]))) {
      return true;
    }
    const sel = window.getSelection?.();
    if (sel && !sel.isCollapsed && String(sel).trim() && stage && (stage.contains(sel.anchorNode) || stage.contains(sel.focusNode))) {
      return true;
    }
    const ae = document.activeElement;
    if (!ae || !stage || !stage.contains(ae)) return false;
    const tag = (ae.tagName || '').toUpperCase();
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || Boolean(ae.isContentEditable);
  }

  function flushPendingRefreshIfIdle() {
    if (!S.pendingRefresh || !isPanelActive()) return;
    const stage = document.getElementById('mainStage');
    if (stage && !isEditingInsidePanel(stage)) {
      S.pendingRefresh = false;
      renderPanel(stage, null, false);
    }
  }

  function resetAndSelectCard(nextId) {
    if (!nextId) return;
    const sameItem = S.selectedId === nextId;
    const hadTransient = Boolean(S.rerunOpen || S.pendingConfirm || S.menuOpenId || S.editingFindingId || S.addingFinding || S.inlineCommentDraft);
    S.selectedId = nextId;
    S.rerunOpen = false;
    S.pendingConfirm = null;
    S.menuOpenId = '';
    S.editingFindingId = '';
    S.addingFinding = null;
    S.inlineCommentDraft = null;
    S.listDrawerOpen = false;
    S.asideDrawerOpen = false;
    const stage = document.getElementById('mainStage');
    stage?.querySelector('.cr-workspace')?.classList.remove('is-drawer-open');
    if (sameItem && !hadTransient && stage?.querySelector('.cr-detail-col .cr-detail-wrap')) {
      return;
    }
    // Frame-0 paint-first: highlight clicked card immediately (<1ms) and coalesce rapid clicks onto 1 rAF.
    if (stage) syncActiveCardInList(stage, nextId);
    syncPanelSig();
    if (S.selectDetailRaf) {
      cancelAnimationFrame(S.selectDetailRaf);
      S.selectDetailRaf = 0;
    }
    S.selectDetailRaf = requestAnimationFrame(() => {
      S.selectDetailRaf = 0;
      if (!isPanelActive() || S.selectedId !== nextId) return;
      updateDetailDOM({ resetScroll: true });
      if (S.pendingRefresh) flushPendingRefreshIfIdle();
    });
  }

  function renderPanel(stage, snapArg, forceFull = false) {
    if (!stage) return;
    if (!S.loaded && !S.loading) {
      void loadReviews(false);
    }
    const core = C();
    const snap = snapArg || core?.ui?.snap;
    const stats = S.stats || snap?.codeReviewStats || {};
    const cfgCR = snap?.settings?.codeReview || {};
    const maxConc = stats.maxConcurrency || cfgCR.maxConcurrency || 2;
    const runCnt = Number(stats.runningCount || 0);
    const qCnt = Number(stats.queuedCount || 0);
    const selfHostId = String(snap?.syncStatus?.hostId || snap?.connectStatus?.hostId || '').trim().toLowerCase();
    const remoteRunCnt = S.items.filter(x => {
      if (x.status !== 'reviewing' && x.status !== 'queued') return false;
      const rid = String(x.reviewerHostId || '').trim().toLowerCase();
      return Boolean(rid && (!selfHostId || rid !== selfHostId));
    }).length;
    const concInnerHtml = `${(runCnt > 0 || remoteRunCnt > 0) ? '<span class="cr-spin-dot"></span>' : ''}${runCnt}/${maxConc}${qCnt > 0 ? ` · 排队 ${qCnt}` : ''}${remoteRunCnt > 0 ? ` · 远端 ${remoteRunCnt}` : ''}`;

    // Skip redundant full DOM rebuilds triggered by unrelated background task `state:changed` events.
    const panelSig = computePanelSig();
    if (!forceFull && stage.querySelector('.cr-shell') && S.lastPanelSig === panelSig) {
      const syncEl = stage.querySelector('.cr-list-sync-l');
      if (syncEl) {
        const nextBadge = stats.rateLimited
          ? `<span class="cr-pill is-warn">限流退避中</span>`
          : (stats.lastError
            ? `<span class="cr-pill is-err" title="${esc(stats.lastError)}">⚠ 同步异常</span>`
            : (stats.lastPollAt ? `<span class="cr-sync-ts">同步于 ${esc(relTime(stats.lastPollAt))}</span>` : '<span class="cr-sync-ts">自动同步已就绪</span>'));
        if (syncEl.innerHTML !== nextBadge) syncEl.innerHTML = nextBadge;
      }
      const concEl = stage.querySelector('.cr-conc-pill');
      if (concEl) {
        const concActive = runCnt > 0 || qCnt > 0 || remoteRunCnt > 0;
        concEl.classList.toggle('is-active', concActive);
        if (concEl.innerHTML !== concInnerHtml) concEl.innerHTML = concInnerHtml;
      }
      ensureElapsedTimer();
      return;
    }

    // Protect active typing / Chinese IME composition / open editors from background snapshot re-renders!
    if (!forceFull && stage.querySelector('.cr-shell') && isEditingInsidePanel(stage)) {
      S.pendingRefresh = true;
      if (S.listScrollingUntil && Date.now() < S.listScrollingUntil && !S.listScrollFlushTimer) {
        S.listScrollFlushTimer = setTimeout(() => {
          S.listScrollFlushTimer = null;
          if (S.pendingRefresh) flushPendingRefreshIfIdle();
        }, Math.max(80, S.listScrollingUntil - Date.now() + 40));
      }
      const concEl = stage.querySelector('.cr-conc-pill');
      if (concEl) {
        concEl.classList.toggle('is-active', runCnt > 0 || qCnt > 0 || remoteRunCnt > 0);
        concEl.innerHTML = concInnerHtml;
      }
      ensureElapsedTimer();
      return;
    }
    S.pendingRefresh = false;
    S.lastPanelSig = panelSig;

    const prevFocusedCardId = (document.activeElement?.classList?.contains('cr-card') && stage.contains(document.activeElement))
      ? (document.activeElement.dataset.crSelect || '')
      : '';
    const prevListScroll = stage.querySelector('.cr-list-scroll')?.scrollTop || 0;
    const prevDetailScroll = stage.querySelector('.cr-detail-body')?.scrollTop || 0;
    const prevAsideScroll = stage.querySelector('.cr-aside-col')?.scrollTop || 0;
    const prevTreeScroll = stage.querySelector('.cr-diff-tree-list')?.scrollTop || 0;
    const prevDiffScroll = stage.querySelector('.cr-diff-viewer-body')?.scrollTop || 0;
    const list = filteredItems();
    const sel = getSelectedItem();
    if (sel && sel.id !== S.selectedId) S.selectedId = sel.id;
    const counts = computeCounts();
    const repos = listUniqueReposWithCounts();
    const authors = listUniqueAuthorsWithCounts();
    const hasClosed = S.items.some(x => x.status === 'closed' || x.status === 'skipped');
    const authorOptionsHtml = [
      `<option value="">全部人${authors.length ? ` (${authors.length})` : ''}</option>`,
      ...(S.authorFilter && !authors.some(a => a.name === S.authorFilter)
        ? [`<option value="${esc(S.authorFilter)}" selected>${esc(S.authorFilter)}</option>`]
        : []),
      ...authors.map(a => `<option value="${esc(a.name)}"${S.authorFilter === a.name ? ' selected' : ''}>${esc(a.name)} (${a.count})</option>`),
    ].join('');
    const timeOptionsHtml = [
      ['', '全部时间'],
      ['today', '今天'],
      ['yesterday', '昨天'],
      ['3d', '近 3 天'],
      ['7d', '近 7 天'],
      ['30d', '近 30 天'],
      ['this_week', '本周'],
      ['this_month', '本月'],
      ['custom', '自定义日期…'],
    ].map(([val, lbl]) => `<option value="${val}"${S.timeFilter === val ? ' selected' : ''}>${lbl}</option>`).join('');
    const repoOptionsHtml = [
      `<option value="">全部仓库${repos.length ? ` (${repos.length})` : ''}</option>`,
      ...(S.repoFilter && !repos.some(r => r.name === S.repoFilter)
        ? [`<option value="${esc(S.repoFilter)}" selected>${esc(S.repoFilter)}</option>`]
        : []),
      ...repos.map(r => `<option value="${esc(r.name)}"${S.repoFilter === r.name ? ' selected' : ''}>${esc(r.name)} (${r.count})</option>`),
    ].join('');

    const localRepos = (snap?.settings?.repos || []).slice(0, 6);
    const triggerDrawerHtml = S.triggerOpen ? `
      <div class="cr-trigger-bar">
        <div class="cr-trigger-row">
          <input type="text" class="native-input" id="crTriggerInput" value="${esc(S.triggerInput)}" placeholder="粘贴云效 MR 链接，或输入 仓库名 #编号（如 bffoona #245）" />
          <button type="button" class="btn primary" data-cr-submit-trigger="1"${S.triggering ? ' disabled' : ''}>${S.triggering ? '提交中…' : '开始评审'}</button>
          <button type="button" class="btn" data-cr-open-trigger="0">取消</button>
        </div>
        ${localRepos.length ? `
          <div class="cr-trigger-repos">
            ${localRepos.map(r => `<button type="button" class="cr-repo-quick" data-cr-quick-repo="${esc(r.name)}">${esc(r.name)} #</button>`).join('')}
          </div>` : ''}
      </div>` : '';

    const statusBadgeHtml = stats.rateLimited
      ? `<span class="cr-pill is-warn">限流退避中</span>`
      : (stats.lastError
        ? `<span class="cr-pill is-err" title="${esc(stats.lastError)}">⚠ 同步异常</span>`
        : (stats.lastPollAt ? `<span class="cr-sync-ts">同步于 ${esc(relTime(stats.lastPollAt))}</span>` : ''));

    const wsClasses = [
      'cr-workspace',
      S.listDrawerOpen ? 'is-drawer-open' : '',
      S.listCollapsed ? 'is-list-collapsed' : '',
    ].filter(Boolean).join(' ');

    stage.innerHTML = `
      <div class="cr-shell" style="--cr-list-w:${S.listW}px;--cr-aside-w:${S.asideW}px;--cr-tree-w:${S.treeW}px">
        ${triggerDrawerHtml}
        <div class="${wsClasses}">
          <div class="cr-drawer-backdrop" data-cr-close-drawer="1"></div>
          <aside class="cr-list-col">
            <div class="cr-list-ctrl">
              <div class="cr-list-hd-top">
                <div class="cr-list-hd-l">
                  <h2 class="cr-title">代码评审</h2>
                  <span class="cr-conc-pill${runCnt > 0 || qCnt > 0 || remoteRunCnt > 0 ? ' is-active' : ''}" title="${remoteRunCnt > 0 ? `本机并发 ${runCnt}/${maxConc}，另有 ${remoteRunCnt} 项在远端主机评审中` : '独立代码评审并发池（可在评审设置中调整）'}">
                    ${concInnerHtml}
                  </span>
                </div>
                <div class="cr-list-hd-acts">
                  <button type="button" class="cr-hd-icon-btn is-accent" data-cr-open-trigger="1" title="手动评审 MR" aria-label="手动评审 MR">
                    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
                  </button>
                  <button type="button" class="cr-hd-icon-btn${S.syncing ? ' is-spinning' : ''}" data-cr-sync="1"${S.syncing ? ' disabled' : ''} title="同步指派给我的 MR" aria-label="同步 MR">
                    <svg width="13.5" height="13.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><polyline points="23 4 23 10 17 10"/><polyline points="1 20 1 14 7 14"/><path d="M3.51 9a9 9 0 0 1 14.85-3.36L23 10M1 14l4.64 4.36A9 9 0 0 0 20.49 15"/></svg>
                  </button>
                  <button type="button" class="cr-hd-icon-btn" data-cr-open-settings="1" title="代码评审设置" aria-label="代码评审设置">
                    <svg width="13.5" height="13.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9c.26.6.85 1 1.51 1H21a2 2 0 1 1 0 4h-.09c-.66 0-1.25.4-1.51 1z"/></svg>
                  </button>
                </div>
              </div>
              <div class="cr-list-sync-row">
                <div class="cr-list-sync-l">${statusBadgeHtml || '<span class="cr-sync-ts">自动同步已就绪</span>'}</div>
                <div class="cr-list-sync-r">${renderListSyncRightHTML(list, hasClosed)}</div>
              </div>
              <div class="cr-search-wrap">
                <svg class="cr-search-ico" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="8"/><line x1="21" y1="21" x2="16.65" y2="16.65"/></svg>
                <input type="text" class="native-input cr-search-inp" id="crSearchInput" value="${esc(S.search)}" placeholder="搜索人 / 仓库 / #编号 / 标题" />
                <button type="button" class="cr-search-clear${S.search ? '' : ' is-hidden'}" id="crSearchClear" data-cr-clear-search="1" title="清空搜索" aria-label="清空搜索">×</button>
              </div>
              <div class="cr-facet-row">
                <select class="native-sel cr-facet-sel${S.authorFilter ? ' is-active' : ''}" id="crAuthorFilter" title="按提交人筛选">${authorOptionsHtml}</select>
                <select class="native-sel cr-facet-sel${S.timeFilter ? ' is-active' : ''}" id="crTimeFilter" title="按更新时间筛选">${timeOptionsHtml}</select>
                ${repos.length >= 2 || S.repoFilter ? `<select class="native-sel cr-facet-sel${S.repoFilter ? ' is-active' : ''}" id="crRepoFilter" title="按仓库筛选">${repoOptionsHtml}</select>` : ''}
              </div>
              ${S.timeFilter === 'custom' ? `
                <div class="cr-date-range-row">
                  <input type="date" class="native-input cr-date-inp" id="crDateFrom" value="${esc(S.dateFrom)}" title="开始日期" aria-label="开始日期" />
                  <span class="cr-date-sep">至</span>
                  <input type="date" class="native-input cr-date-inp" id="crDateTo" value="${esc(S.dateTo)}" title="截止日期" aria-label="截止日期" />
                </div>` : ''}
              <div class="cr-filter-row">${renderFilterRowHTML(counts)}</div>
            </div>
            <div class="cr-list-scroll">${renderListCardsHTML(list, sel)}</div>
          </aside>
          <div class="cr-splitter cr-splitter-list" data-cr-split="list" role="separator" aria-orientation="vertical" title="拖拽调整左侧 MR 列表宽度（双击重置）"></div>
          <section class="cr-detail-col">${renderDetailHTML(sel)}</section>
        </div>
      </div>`;

    mountCodeReviewMdEditors(stage);

    const nextList = stage.querySelector('.cr-list-scroll');
    if (nextList && prevListScroll > 0) nextList.scrollTop = prevListScroll;
    const nextDetail = stage.querySelector('.cr-detail-body');
    if (nextDetail && prevDetailScroll > 0) nextDetail.scrollTop = prevDetailScroll;
    const nextAside = stage.querySelector('.cr-aside-col');
    if (nextAside && prevAsideScroll > 0) nextAside.scrollTop = prevAsideScroll;
    const nextTree = stage.querySelector('.cr-diff-tree-list');
    if (nextTree && prevTreeScroll > 0) nextTree.scrollTop = prevTreeScroll;
    const nextDiff = stage.querySelector('.cr-diff-viewer-body');
    if (nextDiff && prevDiffScroll > 0) nextDiff.scrollTop = prevDiffScroll;

    ensureElapsedTimer();

    if (S.triggerOpen) {
      const inp = stage.querySelector('#crTriggerInput');
      if (inp) { inp.focus(); inp.setSelectionRange(inp.value.length, inp.value.length); }
    } else if (prevFocusedCardId) {
      stage.querySelector(`.cr-card[data-cr-select="${CSS.escape(prevFocusedCardId)}"]`)?.focus({ preventScroll: true });
    }
    if (sel && S.detailTab === 'diff') {
      const hasFiles = Array.isArray(sel.files) && sel.files.length > 0;
      if (hasFiles) {
        const fp = resolveDiffFileForItem(sel, S.selectedDiffFile[sel.id]);
        if (fp) {
          const fk = diffFileCacheKey(sel, fp);
          if (!Object.prototype.hasOwnProperty.call(S.diffFileCache, fk) && !S.diffFileError[fk]) {
            ensureFileDiffLoaded(sel, fp);
          }
        }
      } else if (getCachedDiff(sel) === null && !S.diffError[diffCacheKey(sel)]) {
        ensureDiffLoaded(sel);
      }
    }
  }

  function rerenderIfActive(forceFull = true) {
    if (!isPanelActive()) return;
    const stage = document.getElementById('mainStage');
    if (stage) renderPanel(stage, null, forceFull);
  }

  // --- Settings Tab Renderer & Field Capture (invoked by app.js Settings Modal) ---

  function ensureDraftCR(cfg) {
    if (!cfg.codeReview || typeof cfg.codeReview !== 'object') {
      cfg.codeReview = {
        autoPollEnabled: true,
        pollIntervalSec: 60,
        maxConcurrency: 2,
        station: '',
        subAgent: '',
        model: '',
        effort: '',
        writebackMode: 'local_only',
        issueAction: 'comment_only',
        commentFormat: 'inline_and_summary',
        passCommentTemplate: '',
        skipSelfAuthored: true,
        skipDraftOrWip: false,
        onlyAfterEnabled: true,
        alibabaP3cEnabled: true,
        lookbackHours: 24,
        protectedBranches: ['main', 'master', 'release/prod', 'prod', 'production'],
        maxAutoPassLines: 400,
        maxAutoPassFiles: 15,
        sensitivePathKeywords: ['migration', '.sql', 'auth', 'security', 'payment', 'billing', 'apollo', 'prod', 'secret', 'permission'],
        includeRepos: [],
        excludeRepos: [],
        globalRules: '',
        repoRules: {},
      };
    }
    return cfg.codeReview;
  }

  function collectSuggestedModels(readyStations, stationId, subAgentId) {
    const out = [];
    const seen = new Set();
    const push = m => {
      const v = String(m || '').trim();
      if (!v || seen.has(v)) return;
      seen.add(v);
      out.push(v);
    };
    const st = readyStations.find(s => String(s.id) === String(stationId || ''));
    if (st) {
      const subs = Array.isArray(st.subAgents) ? st.subAgents : [];
      const sub = subs.find(a => String(a.id) === String(subAgentId || '')) || subs.find(a => a.default);
      if (sub && Array.isArray(sub.availableModels)) sub.availableModels.forEach(push);
      if (Array.isArray(st.availableModels)) st.availableModels.forEach(push);
    } else {
      readyStations.forEach(s => {
        (s.availableModels || []).forEach(push);
      });
    }
    return out.slice(0, 24);
  }

  function renderSettingsTab(cfg, stations) {
    const cr = ensureDraftCR(cfg);
    const readyStations = (stations || []).filter(s => s.ready);
    const curSt = readyStations.find(s => String(s.id) === String(cr.station || ''));
    const subAgents = (curSt && Array.isArray(curSt.subAgents)) ? curSt.subAgents : [];
    const suggestedModels = collectSuggestedModels(readyStations, cr.station, cr.subAgent);
    const repoRuleEntries = Object.entries(cr.repoRules || {}).filter(([, v]) => String(v || '').trim());
    const pollOpts = [
      [30, '每 30 秒'],
      [60, '每 1 分钟（推荐）'],
      [120, '每 2 分钟'],
      [300, '每 5 分钟'],
      [600, '每 10 分钟'],
      [0, '仅手动同步'],
    ];

    return `
      <div class="s-pane-hd">
        <div>
          <h4>云效代码评审</h4>
        </div>
        <span class="s-nav-badge is-ok">并发上限 ${Number(cr.maxConcurrency || 2)}</span>
      </div>

      <div class="s-card">
        <div class="s-grid-2">
          <div class="s-field">
            <label class="cr-sw-row" style="justify-content:flex-start;gap:7px;padding-top:20px;cursor:pointer">
              <input type="checkbox" id="setCrAutoPoll"${cr.autoPollEnabled !== false ? ' checked' : ''} />
              <span>自动轮询指派给我的云效 MR</span>
            </label>
          </div>
          <div class="s-field">
            <label><span>轮询频率</span></label>
            <select class="native-sel" id="setCrPollSec">
              ${pollOpts.map(([v, l]) => `<option value="${v}"${Number(cr.pollIntervalSec ?? 60) === v ? ' selected' : ''}>${l}</option>`).join('')}
            </select>
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>评审并发数 (1~8)</span></label>
            <input type="number" class="native-input" id="setCrMaxConc" min="1" max="8" value="${Number(cr.maxConcurrency || 2)}" />
          </div>
          <div class="s-field">
            <label><span>评审评论形式</span></label>
            <select class="native-sel" id="setCrCommentFmt">
              <option value="inline_and_summary"${(cr.commentFormat || 'inline_and_summary') === 'inline_and_summary' ? ' selected' : ''}>行内评论（精确到行）+ 全局总结</option>
              <option value="global_only"${cr.commentFormat === 'global_only' ? ' selected' : ''}>仅发一条全局评审意见</option>
            </select>
          </div>
        </div>
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="s-field">
          <label><span>自动回写尺度</span></label>
          <div class="cr-mode-grid">
            ${WRITEBACK_MODES.map(m => `
              <button type="button" class="cr-mode-card${(cr.writebackMode || 'local_only') === m.id ? ' active' : ''}" data-cr-set-wb="${m.id}">
                <strong>${esc(m.title)}</strong>
                <span>${esc(m.desc)}</span>
              </button>`).join('')}
          </div>
        </div>
        <div class="s-grid-2" style="margin-top:8px">
          <div class="s-field">
            <label><span>发现问题时的动作</span></label>
            <select class="native-sel" id="setCrIssueAct">
              <option value="comment_only"${(cr.issueAction || 'comment_only') === 'comment_only' ? ' selected' : ''}>仅发评论（不阻塞合并）</option>
              <option value="not_pass"${cr.issueAction === 'not_pass' ? ' selected' : ''}>提交不通过（NOT_PASS）</option>
            </select>
          </div>
          <div class="s-field">
            <label><span>通过口吻参考（可选）</span></label>
            <input type="text" class="native-input" id="setCrPassTpl" value="${esc(cr.passCommentTemplate || '')}" placeholder="例：改动清晰，边界和逻辑没问题，已通过。" />
          </div>
        </div>
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="${subAgents.length ? 's-grid-2' : 's-grid-3'}">
          <div class="s-field">
            <label><span>评审工位</span></label>
            <select class="native-sel" id="setCrStation">
              <option value=""${!cr.station ? ' selected' : ''}>自动选择就绪工位</option>
              ${readyStations.map(st => `<option value="${esc(st.id)}"${String(cr.station || '') === String(st.id) ? ' selected' : ''}>${esc(st.name || st.id)}</option>`).join('')}
            </select>
          </div>
          <div class="s-field">
            <label><span>模型</span></label>
            <input type="text" class="native-input" id="setCrModel" list="crModelDatalist" value="${esc(cr.model || '')}" placeholder="留空跟随默认，或下拉选择 / 手填" />
            <datalist id="crModelDatalist">
              ${suggestedModels.map(m => `<option value="${esc(m)}"></option>`).join('')}
            </datalist>
          </div>
          ${subAgents.length ? `</div><div class="s-grid-2" style="margin-top:10px">
          <div class="s-field">
            <label><span>宿主子体</span></label>
            <select class="native-sel" id="setCrSubAgent">
              <option value=""${!cr.subAgent ? ' selected' : ''}>跟随默认</option>
              ${subAgents.map(a => `<option value="${esc(a.id)}"${String(cr.subAgent || '') === String(a.id) ? ' selected' : ''}>${esc(a.name || a.id)}</option>`).join('')}
            </select>
          </div>` : ''}
          <div class="s-field">
            <label><span>思考深度</span></label>
            <select class="native-sel" id="setCrEffort">
              <option value=""${!cr.effort ? ' selected' : ''}>默认</option>
              <option value="low"${cr.effort === 'low' ? ' selected' : ''}>低</option>
              <option value="medium"${cr.effort === 'medium' ? ' selected' : ''}>中</option>
              <option value="high"${cr.effort === 'high' ? ' selected' : ''}>高</option>
            </select>
          </div>
        </div>
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="cr-guard-checks">
          <label class="cr-sw-row"><input type="checkbox" id="setCrSkipSelf"${cr.skipSelfAuthored !== false ? ' checked' : ''} /><span>跳过自己提的 MR</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setCrSkipWip"${Boolean(cr.skipDraftOrWip) ? ' checked' : ''} /><span>跳过 WIP / Draft 标题</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setCrOnlyAfter"${cr.onlyAfterEnabled !== false ? ' checked' : ''} /><span>仅接启用后新更新的 MR</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setCrAlibabaP3c"${cr.alibabaP3cEnabled !== false ? ' checked' : ''} /><span>内置阿里巴巴 Java 开发规约（P3C）核心检查</span></label>
        </div>
        <div class="s-grid-2" style="margin-top:8px">
          <div class="s-field">
            <label><span>高风险保护分支</span></label>
            <input type="text" class="native-input" id="setCrProtBranches" value="${esc((cr.protectedBranches || []).join(', '))}" placeholder="留空则不限制保护分支" />
          </div>
          <div class="s-field">
            <label><span>高风险敏感路径关键词</span></label>
            <input type="text" class="native-input" id="setCrSensPaths" value="${esc((cr.sensitivePathKeywords || []).join(', '))}" placeholder="留空则不限制敏感路径" />
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>自动 PASS 最大变更行数</span></label>
            <input type="number" class="native-input" id="setCrMaxLines" min="20" max="10000" value="${Number(cr.maxAutoPassLines || 400)}" />
          </div>
          <div class="s-field">
            <label><span>自动 PASS 最大变更文件数</span></label>
            <input type="number" class="native-input" id="setCrMaxFiles" min="1" max="500" value="${Number(cr.maxAutoPassFiles || 15)}" />
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>仅评审仓库</span></label>
            <input type="text" class="native-input" id="setCrIncRepos" value="${esc((cr.includeRepos || []).join(', '))}" placeholder="例：bffoona, community" />
          </div>
          <div class="s-field">
            <label><span>排除仓库</span></label>
            <input type="text" class="native-input" id="setCrExcRepos" value="${esc((cr.excludeRepos || []).join(', '))}" placeholder="例：legacy-demo" />
          </div>
        </div>
        <div class="s-field">
          <label><span>全局评审偏好与忽略规则</span></label>
          <textarea class="native-ta" id="setCrGlobalRules" rows="3" placeholder="例：\n- 新增 MySQL 查询必须核对索引命中情况\n- 忽略 Lombok 注解顺序和纯格式化差异">${esc(cr.globalRules || '')}</textarea>
        </div>
        ${repoRuleEntries.length ? `
          <div class="s-field" style="margin-top:8px">
            <label><span>已沉淀的仓库专项规则（${repoRuleEntries.length} 个仓库）</span></label>
            <div class="cr-repo-rules-list">
              ${repoRuleEntries.map(([repo, txt]) => `
                <div class="cr-repo-rule-item">
                  <span class="cr-repo-chip">${esc(repo)}</span>
                  <div class="cr-repo-rule-body">${esc(txt)}</div>
                  <button type="button" class="cr-link-btn" data-cr-del-repo-rule="${esc(repo)}" title="清空该仓库专项规则">移除</button>
                </div>`).join('')}
            </div>
          </div>` : ''}
      </div>`;
  }

  function captureSettingsTab(cfg) {
    if (!document.getElementById('setCrMaxConc') && !document.getElementById('setCrPollSec')) return;
    const cr = ensureDraftCR(cfg);
    const val = id => document.getElementById(id)?.value;
    const chk = id => document.getElementById(id)?.checked;
    const splitCSV = s => String(s || '').split(/[,，]/).map(x => x.trim()).filter(Boolean);

    if (document.getElementById('setCrAutoPoll')) cr.autoPollEnabled = Boolean(chk('setCrAutoPoll'));
    if (document.getElementById('setCrPollSec')) cr.pollIntervalSec = Number(val('setCrPollSec'));
    if (document.getElementById('setCrMaxConc')) cr.maxConcurrency = Math.max(1, Math.min(8, Number(val('setCrMaxConc')) || 2));
    if (document.getElementById('setCrCommentFmt')) cr.commentFormat = val('setCrCommentFmt') || 'inline_and_summary';
    if (document.getElementById('setCrIssueAct')) cr.issueAction = val('setCrIssueAct') || 'comment_only';
    if (document.getElementById('setCrPassTpl')) cr.passCommentTemplate = String(val('setCrPassTpl') || '').trim();
    if (document.getElementById('setCrStation')) cr.station = String(val('setCrStation') || '').trim();
    if (document.getElementById('setCrSubAgent')) cr.subAgent = String(val('setCrSubAgent') || '').trim();
    if (document.getElementById('setCrModel')) cr.model = String(val('setCrModel') || '').trim();
    if (document.getElementById('setCrEffort')) cr.effort = String(val('setCrEffort') || '').trim();
    if (document.getElementById('setCrSkipSelf')) cr.skipSelfAuthored = Boolean(chk('setCrSkipSelf'));
    if (document.getElementById('setCrSkipWip')) cr.skipDraftOrWip = Boolean(chk('setCrSkipWip'));
    if (document.getElementById('setCrOnlyAfter')) cr.onlyAfterEnabled = Boolean(chk('setCrOnlyAfter'));
    if (document.getElementById('setCrAlibabaP3c')) cr.alibabaP3cEnabled = Boolean(chk('setCrAlibabaP3c'));
    if (document.getElementById('setCrProtBranches')) cr.protectedBranches = splitCSV(val('setCrProtBranches'));
    if (document.getElementById('setCrSensPaths')) cr.sensitivePathKeywords = splitCSV(val('setCrSensPaths'));
    if (document.getElementById('setCrMaxLines')) cr.maxAutoPassLines = Math.max(20, Number(val('setCrMaxLines')) || 400);
    if (document.getElementById('setCrMaxFiles')) cr.maxAutoPassFiles = Math.max(1, Number(val('setCrMaxFiles')) || 15);
    if (document.getElementById('setCrIncRepos')) cr.includeRepos = splitCSV(val('setCrIncRepos'));
    if (document.getElementById('setCrExcRepos')) cr.excludeRepos = splitCSV(val('setCrExcRepos'));
    if (document.getElementById('setCrGlobalRules')) cr.globalRules = String(val('setCrGlobalRules') || '').trim();
  }

  // --- Event Delegation ---

  function bindEvents() {
    document.addEventListener('click', async e => {
      const t = e.target;
      if (!t || !t.closest) return;

      // Settings writeback mode card selection
      const wbBtn = t.closest('[data-cr-set-wb]');
      if (wbBtn && C()?.ui?.settingsDraft) {
        captureSettingsTab(C().ui.settingsDraft);
        const cr = ensureDraftCR(C().ui.settingsDraft);
        cr.writebackMode = wbBtn.dataset.crSetWb;
        window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        return;
      }

      // Remove a learned per-repo rule in Settings
      const delRuleBtn = t.closest('[data-cr-del-repo-rule]');
      if (delRuleBtn && C()?.ui?.settingsDraft) {
        captureSettingsTab(C().ui.settingsDraft);
        const cr = ensureDraftCR(C().ui.settingsDraft);
        if (cr.repoRules) delete cr.repoRules[delRuleBtn.dataset.crDelRepoRule];
        window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        return;
      }

      if (!isPanelActive()) return;

      // Close overflow menu on outside click WITHOUT tearing down DOM / focus!
      if (S.menuOpenId && !t.closest('.cr-more-wrap')) {
        S.menuOpenId = '';
        document.querySelectorAll('.cr-more-menu').forEach(el => el.remove());
      }

      if (t.closest('[data-cr-toggle-drawer]')) {
        S.listDrawerOpen = !S.listDrawerOpen;
        document.querySelector('.cr-workspace')?.classList.toggle('is-drawer-open', S.listDrawerOpen);
        return;
      }
      if (t.closest('[data-cr-close-drawer]')) {
        S.listDrawerOpen = false;
        document.querySelector('.cr-workspace')?.classList.remove('is-drawer-open');
        return;
      }
      if (t.closest('[data-cr-toggle-list-collapse]')) {
        S.listCollapsed = !S.listCollapsed;
        try { localStorage.setItem('starhelm_cr_list_collapsed', S.listCollapsed ? '1' : '0'); } catch (_) {}
        document.querySelector('.cr-workspace')?.classList.toggle('is-list-collapsed', S.listCollapsed);
        document.querySelectorAll('[data-cr-toggle-list-collapse]').forEach(btn => {
          btn.classList.toggle('is-active', !S.listCollapsed);
          btn.title = S.listCollapsed ? '展开左侧 MR 列表' : '收起左侧 MR 列表';
        });
        return;
      }
      if (t.closest('[data-cr-toggle-aside-collapse]')) {
        const wrap = document.querySelector('.cr-detail-wrap');
        if (window.innerWidth <= 1159) {
          S.asideDrawerOpen = !S.asideDrawerOpen;
          wrap?.classList.toggle('is-aside-drawer-open', S.asideDrawerOpen);
        } else {
          S.asideCollapsed = !S.asideCollapsed;
          try { localStorage.setItem('starhelm_cr_aside_collapsed', S.asideCollapsed ? '1' : '0'); } catch (_) {}
          wrap?.classList.toggle('is-aside-collapsed', S.asideCollapsed);
          document.querySelectorAll('[data-cr-toggle-aside-collapse]').forEach(btn => {
            btn.classList.toggle('is-active', !S.asideCollapsed);
            btn.title = S.asideCollapsed ? '展开右侧决策栏' : '收起右侧决策栏';
          });
        }
        return;
      }
      if (t.closest('[data-cr-close-aside-drawer]')) {
        S.asideDrawerOpen = false;
        document.querySelector('.cr-detail-wrap')?.classList.remove('is-aside-drawer-open');
        return;
      }
      const toggleSumEdit = t.closest('[data-cr-toggle-sum-edit]');
      if (toggleSumEdit) {
        const id = toggleSumEdit.dataset.crToggleSumEdit;
        if (id) {
          S.summaryEditing[id] = !S.summaryEditing[id];
          updateDetailDOM();
          if (S.summaryEditing[id]) {
            const ta = document.getElementById('crSummaryTa');
            if (ta) {
              ta.focus();
              if (ta.style.display !== 'none' && typeof ta.setSelectionRange === 'function') {
                ta.setSelectionRange(ta.value.length, ta.value.length);
              }
            }
          } else {
            flushPendingRefreshIfIdle();
          }
        }
        return;
      }
      if (t.closest('[data-cr-toggle-hide-closed]')) {
        S.hideClosed = !S.hideClosed;
        rerenderIfActive(true);
        return;
      }
      if (t.closest('[data-cr-clear-search]')) {
        S.search = '';
        clearTimeout(S.searchDebounceTimer);
        S.searchDebounceTimer = 0;
        const inp = document.getElementById('crSearchInput');
        if (inp) {
          inp.value = '';
          inp.focus();
        }
        updateListDOM();
        return;
      }
      if (t.closest('[data-cr-reset-filters]')) {
        S.search = '';
        S.authorFilter = '';
        S.timeFilter = '';
        S.dateFrom = '';
        S.dateTo = '';
        S.repoFilter = '';
        S.filter = 'all';
        S.hideClosed = false;
        clearTimeout(S.searchDebounceTimer);
        S.searchDebounceTimer = 0;
        rerenderIfActive(true);
        return;
      }
      const toggleDesc = t.closest('[data-cr-toggle-desc]');
      if (toggleDesc) {
        const id = toggleDesc.dataset.crToggleDesc;
        S.mrDescExpanded[id] = !S.mrDescExpanded[id];
        updateDetailDOM();
        return;
      }
      const stopBtn = t.closest('[data-cr-stop-review]');
      if (stopBtn) {
        await stopReview(stopBtn.dataset.crStopReview);
        return;
      }
      if (t.closest('[data-cr-confirm-action]')) {
        await executePendingConfirm();
        return;
      }
      if (t.closest('[data-cr-cancel-confirm]')) {
        S.pendingConfirm = null;
        updateDetailDOM();
        flushPendingRefreshIfIdle();
        return;
      }
      const batchSel = t.closest('[data-cr-batch-sel]');
      if (batchSel) {
        const cur = getSelectedItem();
        const mode = batchSel.dataset.crBatchSel;
        if (cur && Array.isArray(cur.findings)) {
          cur.findings.forEach(f => {
            if (mode === 'all') f.included = true;
            else if (mode === 'none') f.included = false;
            else if (mode === 'blockers') f.included = f.severity === 'blocker';
          });
          scheduleDraftSave(cur);
          updateDetailDOM();
        }
        return;
      }
      if (t.closest('[data-cr-open-add-finding]')) {
        const cur = getSelectedItem();
        if (cur) {
          S.addingFinding = { itemId: cur.id, severity: 'blocker', filePath: '', line: '', title: '', detail: '', suggestion: '' };
          updateDetailDOM();
          document.getElementById('crAfTitle')?.focus();
        }
        return;
      }
      const afSev = t.closest('[data-cr-af-sev]');
      if (afSev && S.addingFinding) {
        S.addingFinding.severity = afSev.dataset.crAfSev === 'suggestion' ? 'suggestion' : 'blocker';
        updateDetailDOM();
        return;
      }
      if (t.closest('[data-cr-cancel-add-finding]')) {
        S.addingFinding = null;
        updateDetailDOM();
        flushPendingRefreshIfIdle();
        return;
      }
      if (t.closest('[data-cr-save-add-finding]') && S.addingFinding) {
        const cur = getSelectedItem();
        const title = String(document.getElementById('crAfTitle')?.value || S.addingFinding.title || '').trim();
        const detail = String(document.getElementById('crAfDetail')?.value || S.addingFinding.detail || '').trim();
        const sug = String(document.getElementById('crAfSug')?.value || S.addingFinding.suggestion || '').trim();
        const fp = String(document.getElementById('crAfFile')?.value || S.addingFinding.filePath || '').trim();
        const ln = Math.max(0, Number(document.getElementById('crAfLine')?.value || S.addingFinding.line || 0) || 0);
        if (!title) {
          C()?.toast?.('请输入问题标题', 'warn');
          document.getElementById('crAfTitle')?.focus();
          return;
        }
        if (cur && cur.id === S.addingFinding.itemId) {
          if (!Array.isArray(cur.findings)) cur.findings = [];
          cur.findings.push({
            id: `crf_m_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
            severity: S.addingFinding.severity || 'blocker',
            filePath: fp,
            line: ln,
            title,
            detail: detail || title,
            suggestion: sug,
            included: true,
            inlineValid: Boolean(fp && ln > 0),
          });
          S.addingFinding = null;
          scheduleDraftSave(cur);
          C()?.toast?.('已添加到评审意见列表');
          updateDetailDOM();
        }
        return;
      }
      const editSev = t.closest('[data-cr-edit-sev]');
      if (editSev) {
        const cur = getSelectedItem();
        const idx = Number(editSev.dataset.crFIdx);
        if (cur?.findings?.[idx]) {
          cur.findings[idx].severity = editSev.dataset.crEditSev === 'suggestion' ? 'suggestion' : 'blocker';
          scheduleDraftSave(cur);
          updateDetailDOM();
        }
        return;
      }

      const selCard = t.closest('[data-cr-select]');
      if (selCard) {
        resetAndSelectCard(selCard.dataset.crSelect);
        return;
      }
      const flt = t.closest('[data-cr-filter]');
      if (flt) {
        S.filter = flt.dataset.crFilter || 'all';
        updateListDOM();
        updateDetailDOM();
        return;
      }
      const tab = t.closest('[data-cr-tab]');
      if (tab) {
        S.detailTab = tab.dataset.crTab || 'review';
        updateDetailDOM({ resetScroll: true });
        return;
      }
      const toggleHist = t.closest('[data-cr-toggle-hist]');
      if (toggleHist) {
        const key = toggleHist.dataset.crToggleHist || '';
        const cur = getSelectedItem();
        if (key && cur) {
          const allRounds = buildAllRoundsForItem(cur);
          const hIdx = allRounds.findIndex(h => `${cur.id}:${h.round}` === key);
          const curCollapsed = Object.prototype.hasOwnProperty.call(S.histCollapsed, key)
            ? Boolean(S.histCollapsed[key])
            : hIdx >= 3;
          S.histCollapsed[key] = !curCollapsed;
          updateDetailDOM();
        }
        return;
      }
      const toggleHistBrief = t.closest('[data-cr-toggle-hist-brief]');
      if (toggleHistBrief) {
        const key = toggleHistBrief.dataset.crToggleHistBrief || '';
        if (key) {
          S.histBriefOpen[key] = !S.histBriefOpen[key];
          updateDetailDOM();
        }
        return;
      }
      const toggleBriefHist = t.closest('[data-cr-toggle-brief-hist]');
      if (toggleBriefHist) {
        const key = toggleBriefHist.dataset.crToggleBriefHist || '';
        const cur = getSelectedItem();
        if (key && cur) {
          const curRoundNum = Number(cur.reviewRound || 0);
          const briefRaw = String(cur.changeBrief || '').trim();
          const pastBriefs = (Array.isArray(cur.history) ? [...cur.history].reverse() : [])
            .filter(h => String(h?.changeBrief || '').trim() && !(curRoundNum > 0 && Number(h.round) === curRoundNum && briefRaw));
          const idx = pastBriefs.findIndex(h => `${cur.id}:${h.round}` === key);
          const curOpen = Object.prototype.hasOwnProperty.call(S.briefHistOpen, key) ? Boolean(S.briefHistOpen[key]) : idx === 0;
          S.briefHistOpen[key] = !curOpen;
          updateDetailDOM();
        }
        return;
      }
      const toggleAllBriefHist = t.closest('[data-cr-toggle-all-brief-hist]');
      if (toggleAllBriefHist) {
        const cur = getSelectedItem();
        if (cur) {
          const curRoundNum = Number(cur.reviewRound || 0);
          const briefRaw = String(cur.changeBrief || '').trim();
          const pastBriefs = (Array.isArray(cur.history) ? [...cur.history].reverse() : [])
            .filter(h => String(h?.changeBrief || '').trim() && !(curRoundNum > 0 && Number(h.round) === curRoundNum && briefRaw));
          const allOpen = pastBriefs.every((h, idx) => {
            const k = `${cur.id}:${h.round}`;
            return Object.prototype.hasOwnProperty.call(S.briefHistOpen, k) ? Boolean(S.briefHistOpen[k]) : idx === 0;
          });
          pastBriefs.forEach(h => { S.briefHistOpen[`${cur.id}:${h.round}`] = !allOpen; });
          updateDetailDOM();
        }
        return;
      }
      const copyHistBrief = t.closest('[data-cr-copy-hist-brief]');
      if (copyHistBrief) {
        const core = C();
        const cur = getSelectedItem();
        const roundNum = Number(copyHistBrief.dataset.crCopyHistBrief || 0);
        const rec = (cur?.history || []).find(h => Number(h.round) === roundNum);
        if (rec?.changeBrief) {
          const ok = await core?.copyTextSafe?.(rec.changeBrief);
          if (ok) core?.toast?.(`已复制第 ${roundNum} 轮改动解读`);
        }
        return;
      }
      const openLinkedTaskBtn = t.closest('[data-cr-open-linked-task]');
      if (openLinkedTaskBtn) {
        const taskId = openLinkedTaskBtn.dataset.crOpenLinkedTask || '';
        if (taskId) {
          C()?.jumpToTask?.(taskId);
        }
        return;
      }
      const jumpLinkedBtn = t.closest('[data-cr-jump-linked]');
      if (jumpLinkedBtn) {
        const core = C();
        const rid = jumpLinkedBtn.dataset.crJumpLinked || '';
        const cur = S.items.find(x => x.id === rid) || getSelectedItem();
        if (!cur) return;
        if (cur.linkedTaskId) {
          core?.jumpToTask?.(cur.linkedTaskId);
          return;
        }
        const curLinkedUrl = String(cur.linkedWorkitemUrl || cur.linkedWorkitemURL || '').trim();
        if (curLinkedUrl) {
          core?.callBackend?.('openExternalURL', { url: curLinkedUrl }).catch(err => {
            core?.toast?.('打开云效链接失败：' + (err?.message || err), 'warn');
          });
          return;
        }
        if (cur.linkedWorkitemSerial && !S.linkSavingIds[cur.id]) {
          S.linkSavingIds[cur.id] = true;
          core?.toast?.(`正在查询 ${cur.linkedWorkitemSerial}…`);
          try {
            const res = await core.callBackend('linkCodeReviewTask', {
              id: cur.id,
              taskId: '',
              workitemSerial: cur.linkedWorkitemSerial,
            });
            if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
            applyStats(res?.stats);
            if (S.selectedId === cur.id) updateDetailDOM();
            const updated = res?.item || S.items.find(x => x.id === cur.id);
            const updatedUrl = String(updated?.linkedWorkitemUrl || updated?.linkedWorkitemURL || '').trim();
            if (updated?.linkedTaskId) {
              core?.jumpToTask?.(updated.linkedTaskId);
            } else if (updatedUrl) {
              core?.callBackend?.('openExternalURL', { url: updatedUrl }).catch(err => {
                core?.toast?.('打开云效链接失败：' + (err?.message || err), 'warn');
              });
            } else {
              core?.toast?.(`未在云效或本地任务中找到 ${cur.linkedWorkitemSerial} 的链接`, 'warn');
            }
          } catch (err) {
            core?.toast?.('查询关联需求失败：' + (err?.message || err), 'warn');
          } finally {
            delete S.linkSavingIds[cur.id];
            flushPendingRefreshIfIdle();
          }
        }
        return;
      }
      const toggleLinkEditBtn = t.closest('[data-cr-toggle-link-edit]');
      if (toggleLinkEditBtn) {
        const rid = toggleLinkEditBtn.dataset.crToggleLinkEdit || '';
        S.linkEditOpenId = S.linkEditOpenId === rid ? '' : rid;
        updateDetailDOM();
        return;
      }
      if (t.closest('[data-cr-cancel-link]')) {
        S.linkEditOpenId = '';
        updateDetailDOM();
        return;
      }
      const saveLinkBtn = t.closest('[data-cr-save-link]');
      if (saveLinkBtn) {
        const core = C();
        const rid = saveLinkBtn.dataset.crSaveLink || '';
        if (!rid || S.linkSavingIds[rid]) return;
        const taskId = String(document.getElementById('crLinkTaskSel')?.value || '').trim();
        const serial = String(document.getElementById('crLinkSerialInp')?.value || '').trim();
        S.linkSavingIds[rid] = true;
        updateDetailDOM();
        try {
          const res = await core.callBackend('linkCodeReviewTask', { id: rid, taskId, workitemSerial: serial });
          if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
          applyStats(res?.stats);
          if (S.linkEditOpenId === rid) S.linkEditOpenId = '';
          core?.toast?.(taskId || serial ? '已更新关联需求，点击「重新生成」即可纳入上下文' : '已取消关联');
        } catch (err) {
          core?.toast?.('关联失败：' + (err?.message || err), 'warn');
        } finally {
          delete S.linkSavingIds[rid];
          if (S.selectedId === rid) updateDetailDOM();
          flushPendingRefreshIfIdle();
        }
        return;
      }
      const clearLinkBtn = t.closest('[data-cr-clear-link]');
      if (clearLinkBtn) {
        const core = C();
        const rid = clearLinkBtn.dataset.crClearLink || '';
        if (!rid || S.linkSavingIds[rid]) return;
        S.linkSavingIds[rid] = true;
        updateDetailDOM();
        try {
          const res = await core.callBackend('linkCodeReviewTask', { id: rid, taskId: '', workitemSerial: '' });
          if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
          applyStats(res?.stats);
          if (S.linkEditOpenId === rid) S.linkEditOpenId = '';
          core?.toast?.('已取消关联');
        } catch (err) {
          core?.toast?.('操作失败：' + (err?.message || err), 'warn');
        } finally {
          delete S.linkSavingIds[rid];
          if (S.selectedId === rid) updateDetailDOM();
          flushPendingRefreshIfIdle();
        }
        return;
      }
      const copyBriefBtn = t.closest('[data-cr-copy-brief]');
      if (copyBriefBtn) {
        const core = C();
        const cur = getSelectedItem();
        if (cur?.changeBrief) {
          const ok = await core?.copyTextSafe?.(cur.changeBrief);
          if (ok) core?.toast?.('已复制改动解读');
        }
        return;
      }
      const genBriefBtn = t.closest('[data-cr-gen-brief]');
      if (genBriefBtn) {
        const core = C();
        const rid = genBriefBtn.dataset.crGenBrief || '';
        if (!rid || S.briefGeneratingIds[rid]) return;
        const targetItem = S.items.find(x => x.id === rid);
        const tag = targetItem ? `${targetItem.repoName || ''} #${targetItem.localId || ''}`.trim() : '';
        S.briefGeneratingIds[rid] = true;
        updateDetailDOM();
        core?.toast?.(tag ? `正在生成改动解读（${tag}）…` : '正在生成改动解读…');
        try {
          const res = await core.callBackend('generateCodeReviewBrief', { id: rid });
          if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
          applyStats(res?.stats);
          core?.toast?.(tag ? `改动解读已生成（${tag}）` : '改动解读已生成');
        } catch (err) {
          core?.toast?.('生成改动解读失败：' + (err?.message || err), 'warn');
        } finally {
          delete S.briefGeneratingIds[rid];
          if (isPanelActive()) {
            updateListDOM();
            if (S.selectedId === rid) updateDetailDOM();
          }
          flushPendingRefreshIfIdle();
        }
        return;
      }
      const quickRerunBtn = t.closest('[data-cr-quick-rerun]');
      if (quickRerunBtn) {
        const core = C();
        const rid = quickRerunBtn.dataset.crQuickRerun || '';
        if (!rid || S.rerunningIds[rid]) return;
        S.rerunningIds[rid] = true;
        updateDetailDOM();
        try {
          const res = await core.callBackend('rerunCodeReview', { id: rid, extraInstruction: '' });
          delete S.editedAfterSubmit[rid];
          if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
          applyStats(res?.stats);
          core?.toast?.('已加入重评队列，完成后将自动生成改动解读');
        } catch (err) {
          core?.toast?.('触发重评失败：' + (err?.message || err), 'warn');
        } finally {
          delete S.rerunningIds[rid];
          if (isPanelActive()) {
            updateListDOM();
            if (S.selectedId === rid) updateDetailDOM();
          }
          flushPendingRefreshIfIdle();
        }
        return;
      }
      const jumpFileBtn = t.closest('[data-cr-jump-file]');
      if (jumpFileBtn) {
        const cur = getSelectedItem();
        const fp = jumpFileBtn.dataset.crJumpFile || '';
        const ln = Math.max(0, Number(jumpFileBtn.dataset.crJumpLine || 0) || 0);
        if (cur && fp) {
          const targetFile = resolveDiffFileForItem(cur, fp) || fp;
          S.selectedDiffFile[cur.id] = targetFile;
          S.pendingDiffJump = { filePath: targetFile, line: ln };
          S.diffExpanded[cur.id] = true;
          S.detailTab = 'diff';
          updateDetailDOM();
          const fKey = diffFileCacheKey(cur, targetFile);
          if (Object.prototype.hasOwnProperty.call(S.diffFileCache, fKey)) {
            flushPendingDiffJump();
          } else {
            ensureFileDiffLoaded(cur, targetFile);
          }
        }
        return;
      }
      const jumpHistFinding = t.closest('[data-cr-jump-hist-finding]');
      if (jumpHistFinding) {
        const cur = getSelectedItem();
        const raw = String(jumpHistFinding.dataset.crJumpHistFinding || '');
        const sep = raw.indexOf(':');
        if (cur && sep > 0) {
          const roundNum = Number(raw.slice(0, sep));
          const fIdx = Number(raw.slice(sep + 1));
          const hRec = buildAllRoundsForItem(cur).find(h => Number(h.round) === roundNum);
          const f = hRec?.findings?.[fIdx];
          if (f?.filePath) {
            const targetFile = resolveDiffFileForItem(cur, f.filePath) || f.filePath;
            S.selectedDiffFile[cur.id] = targetFile;
            S.pendingDiffJump = { filePath: targetFile, line: f.line || 0 };
            S.diffExpanded[cur.id] = true;
            S.detailTab = 'diff';
            updateDetailDOM();
            const fKey = diffFileCacheKey(cur, targetFile);
            if (Object.prototype.hasOwnProperty.call(S.diffFileCache, fKey)) {
              flushPendingDiffJump();
            } else {
              ensureFileDiffLoaded(cur, targetFile);
            }
          }
        }
        return;
      }
      const jumpFinding = t.closest('[data-cr-jump-finding]');
      if (jumpFinding) {
        const cur = getSelectedItem();
        const f = cur?.findings?.[Number(jumpFinding.dataset.crJumpFinding)];
        if (cur && f?.filePath) {
          const targetFile = resolveDiffFileForItem(cur, f.filePath) || f.filePath;
          S.selectedDiffFile[cur.id] = targetFile;
          S.pendingDiffJump = { filePath: targetFile, line: f.line || 0 };
          S.diffExpanded[cur.id] = true;
          S.detailTab = 'diff';
          updateDetailDOM();
          const fKey = diffFileCacheKey(cur, targetFile);
          if (Object.prototype.hasOwnProperty.call(S.diffFileCache, fKey)) {
            flushPendingDiffJump();
          } else {
            ensureFileDiffLoaded(cur, targetFile);
          }
        }
        return;
      }
      const toggleFileRev = t.closest('[data-cr-toggle-file-reviewed]');
      if (toggleFileRev) {
        e.stopPropagation();
        const cur = getSelectedItem();
        if (cur) {
          const fp = toggleFileRev.dataset.crToggleFileReviewed;
          const isRev = Boolean(toggleFileRev.checked);
          setFileReviewed(cur, fp, isRev);
          if (!patchFileReviewedInDOM(cur, fp, isRev)) updateDetailDOM();
        }
        return;
      }
      const selDiffFile = t.closest('[data-cr-select-diff-file]');
      if (selDiffFile && !selDiffFile.disabled) {
        const cur = getSelectedItem();
        const fp = selDiffFile.dataset.crSelectDiffFile;
        if (cur && fp) {
          S.selectedDiffFile[cur.id] = fp;
          S.inlineCommentDraft = null;
          updateDetailDOM();
          const vb = document.querySelector('.cr-diff-viewer-body');
          if (vb) vb.scrollTop = 0;
          ensureFileDiffLoaded(cur, fp);
        }
        return;
      }
      const markNextBtn = t.closest('[data-cr-mark-file-next]');
      if (markNextBtn) {
        const cur = getSelectedItem();
        const fp = markNextBtn.dataset.crMarkFileNext;
        const nextFp = markNextBtn.dataset.crNextFile;
        if (cur && fp) {
          const wasReviewed = getReviewedFilesSet(cur).has(normDiffPath(fp));
          setFileReviewed(cur, fp, !wasReviewed);
          if (!wasReviewed && nextFp) {
            S.selectedDiffFile[cur.id] = nextFp;
            S.inlineCommentDraft = null;
          }
          updateDetailDOM();
          if (!wasReviewed && nextFp) {
            const vb = document.querySelector('.cr-diff-viewer-body');
            if (vb) vb.scrollTop = 0;
            ensureFileDiffLoaded(cur, nextFp);
          }
        }
        return;
      }
      const diffFltBtn = t.closest('[data-cr-diff-flt]');
      if (diffFltBtn) {
        S.diffFileFilter = diffFltBtn.dataset.crDiffFlt || 'all';
        updateDetailDOM();
        return;
      }
      const retryFileDiff = t.closest('[data-cr-retry-file-diff]');
      if (retryFileDiff) {
        const cur = getSelectedItem();
        const fp = retryFileDiff.dataset.crRetryFileDiff;
        if (cur && fp) {
          const fk = diffFileCacheKey(cur, fp);
          delete S.diffFileCache[fk];
          delete S.diffFileError[fk];
          ensureFileDiffLoaded(cur, fp);
        }
        return;
      }
      const retryDiff = t.closest('[data-cr-retry-diff]');
      if (retryDiff) {
        const cur = getSelectedItem();
        if (cur) {
          const key = diffCacheKey(cur);
          delete S.diffCache[key];
          delete S.diffError[key];
          ensureDiffLoaded(cur);
        }
        return;
      }
      const expandFileDiff = t.closest('[data-cr-expand-file-diff]');
      if (expandFileDiff) {
        S.diffFileExpanded[expandFileDiff.dataset.crExpandFileDiff] = true;
        updateDetailDOM();
        return;
      }
      const openLineCmt = t.closest('[data-cr-open-line-comment]');
      if (openLineCmt) {
        const cur = getSelectedItem();
        const lineNo = Number(openLineCmt.dataset.crOpenLineComment || 0);
        const fp = openLineCmt.dataset.crCommentFile || (cur ? S.selectedDiffFile[cur.id] : '');
        if (cur && fp && lineNo > 0) {
          S.inlineCommentDraft = {
            itemId: cur.id,
            filePath: fp,
            line: lineNo,
            severity: 'blocker',
            title: '',
            suggestion: '',
          };
          if (!patchInlineComposerInDOM()) updateDetailDOM();
          document.getElementById('crLineCommentTitle')?.focus();
        }
        return;
      }
      const icSev = t.closest('[data-cr-ic-sev]');
      if (icSev && S.inlineCommentDraft) {
        const nextSev = icSev.dataset.crIcSev === 'suggestion' ? 'suggestion' : 'blocker';
        S.inlineCommentDraft.severity = nextSev;
        const comp = icSev.closest('[data-cr-inline-composer]');
        if (comp) {
          comp.querySelectorAll('[data-cr-ic-sev]').forEach(btn => {
            btn.classList.toggle('active', btn.dataset.crIcSev === nextSev);
          });
        } else {
          updateDetailDOM();
        }
        document.getElementById('crLineCommentTitle')?.focus();
        return;
      }
      if (t.closest('[data-cr-cancel-line-comment]')) {
        S.inlineCommentDraft = null;
        if (!patchInlineComposerInDOM()) updateDetailDOM();
        flushPendingRefreshIfIdle();
        return;
      }
      if (t.closest('[data-cr-save-line-comment]') && S.inlineCommentDraft) {
        const cur = getSelectedItem();
        const draft = S.inlineCommentDraft;
        const txt = String(document.getElementById('crLineCommentTitle')?.value || draft.title || '').trim();
        const sug = String(document.getElementById('crLineCommentSug')?.value || draft.suggestion || '').trim();
        if (!txt) {
          C()?.toast?.('请输入评审意见内容', 'warn');
          document.getElementById('crLineCommentTitle')?.focus();
          return;
        }
        if (cur && cur.id === draft.itemId) {
          if (!Array.isArray(cur.findings)) cur.findings = [];
          cur.findings.push({
            id: `crf_m_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
            severity: draft.severity || 'blocker',
            filePath: draft.filePath,
            line: draft.line,
            title: txt,
            detail: txt,
            suggestion: sug,
            included: true,
            inlineValid: true,
          });
          S.inlineCommentDraft = null;
          scheduleDraftSave(cur);
          C()?.toast?.('已添加行内意见，确认后可在顶部提交到云效');
          updateDetailDOM();
        }
        return;
      }
      const delFinding = t.closest('[data-cr-del-finding]');
      if (delFinding) {
        const cur = getSelectedItem();
        const fIdx = Number(delFinding.dataset.crDelFinding);
        if (cur && Array.isArray(cur.findings) && cur.findings[fIdx]) {
          cur.findings.splice(fIdx, 1);
          scheduleDraftSave(cur);
          updateDetailDOM();
        }
        return;
      }
      const jumpFile = t.closest('[data-cr-jump-file]');
      if (jumpFile) {
        const cur = getSelectedItem();
        if (cur) {
          S.selectedDiffFile[cur.id] = jumpFile.dataset.crJumpFile;
          S.pendingDiffJump = { filePath: jumpFile.dataset.crJumpFile, line: 0 };
          S.diffExpanded[cur.id] = true;
          updateDetailDOM();
          ensureFileDiffLoaded(cur, jumpFile.dataset.crJumpFile);
        }
        return;
      }
      const expandDiff = t.closest('[data-cr-expand-diff]');
      if (expandDiff) {
        S.diffExpanded[expandDiff.dataset.crExpandDiff] = true;
        updateDetailDOM();
        return;
      }
      if (t.closest('[data-cr-sync]')) {
        await syncReviews();
        return;
      }
      const trigBtn = t.closest('[data-cr-open-trigger]');
      if (trigBtn) {
        S.triggerOpen = trigBtn.dataset.crOpenTrigger === '1' ? !S.triggerOpen : false;
        rerenderIfActive(true);
        return;
      }
      const quickRepo = t.closest('[data-cr-quick-repo]');
      if (quickRepo) {
        S.triggerInput = `${quickRepo.dataset.crQuickRepo} #`;
        const inp = document.getElementById('crTriggerInput');
        if (inp) {
          inp.value = S.triggerInput;
          inp.focus();
          inp.setSelectionRange(inp.value.length, inp.value.length);
        } else {
          rerenderIfActive(true);
        }
        return;
      }
      if (t.closest('[data-cr-submit-trigger]')) {
        await triggerManualMR();
        return;
      }
      if (t.closest('[data-cr-open-settings]')) {
        const core = C();
        if (core?.ui) core.ui.settingsTab = 'codereview';
        core?.openSettingsModal?.('codereview');
        return;
      }
      const openUrl = t.closest('[data-cr-open-url]');
      if (openUrl) {
        const url = openUrl.dataset.crOpenUrl;
        if (url) {
          C()?.callBackend?.('openExternalURL', { url }).catch(err => {
            C()?.toast?.('打开云效链接失败：' + (err?.message || err), 'warn');
          });
        }
        return;
      }
      const fmtBtn = t.closest('[data-cr-fmt]');
      if (fmtBtn) {
        const cur = getSelectedItem();
        if (cur) {
          S.commentFormatOverride[cur.id] = fmtBtn.dataset.crFmt;
          updateDetailDOM();
        }
        return;
      }
      const moreBtn = t.closest('[data-cr-more]');
      if (moreBtn) {
        const id = moreBtn.dataset.crMore;
        S.menuOpenId = S.menuOpenId === id ? '' : id;
        updateDetailDOM();
        return;
      }
      if (t.closest('[data-cr-toggle-rerun]')) {
        S.rerunOpen = !S.rerunOpen;
        S.rerunHint = '';
        updateDetailDOM();
        if (S.rerunOpen) document.getElementById('crRerunInput')?.focus();
        return;
      }
      const confirmRerun = t.closest('[data-cr-confirm-rerun]');
      if (confirmRerun) {
        const id = confirmRerun.dataset.crConfirmRerun;
        if (!id || S.rerunningIds[id]) return;
        cancelPendingDraftSave(id);
        const hint = document.getElementById('crRerunInput')?.value || S.rerunHint || '';
        S.rerunningIds[id] = true;
        confirmRerun.disabled = true;
        S.rerunOpen = false;
        S.rerunHint = '';
        updateDetailDOM();
        try {
          const res = await C().callBackend('rerunCodeReview', { id, extraInstruction: hint.trim() });
          delete S.editedAfterSubmit[id];
          if (Array.isArray(res?.items)) commitItemsFromMutation(res.items);
          applyStats(res?.stats);
          C()?.toast?.('已重新加入评审队列');
        } catch (err) {
          const humanize = window.StarHelmCore?.humanizeErrorText;
          const msg = typeof humanize === 'function' ? humanize(err) : (err?.message || err);
          C()?.toast?.('重评失败：' + msg, 'warn');
        } finally {
          delete S.rerunningIds[id];
          if (confirmRerun.isConnected) confirmRerun.disabled = false;
          if (isPanelActive()) {
            updateListDOM();
            if (S.selectedId === id) updateDetailDOM();
          }
          flushPendingRefreshIfIdle();
        }
        return;
      }
      const submitBtn = t.closest('[data-cr-submit]');
      if (submitBtn) {
        S.menuOpenId = '';
        const cur = getSelectedItem();
        if (cur) requestActionConfirm(cur, submitBtn.dataset.crSubmit);
        return;
      }
      if (t.closest('[data-cr-submit-draft]')) {
        S.menuOpenId = '';
        const cur = getSelectedItem();
        if (cur) await submitReview(cur, 'COMMENT_ONLY', true);
        return;
      }
      const dismissBtn = t.closest('[data-cr-dismiss]');
      if (dismissBtn) {
        S.menuOpenId = '';
        const cur = S.items.find(x => x.id === dismissBtn.dataset.crDismiss) || getSelectedItem();
        if (cur) requestActionConfirm(cur, 'dismiss');
        return;
      }
      const delBtn = t.closest('[data-cr-delete]');
      if (delBtn) {
        S.menuOpenId = '';
        const cur = S.items.find(x => x.id === delBtn.dataset.crDelete) || getSelectedItem();
        if (cur) requestActionConfirm(cur, 'delete');
        return;
      }
      const editF = t.closest('[data-cr-edit-finding]');
      if (editF) {
        const fid = editF.dataset.crEditFinding;
        S.editingFindingId = S.editingFindingId === fid ? '' : fid;
        updateDetailDOM();
        if (!S.editingFindingId) flushPendingRefreshIfIdle();
        return;
      }
      const ignBtn = t.closest('[data-cr-ignore-rule]');
      if (ignBtn) {
        const cur = getSelectedItem();
        const f = cur?.findings?.[Number(ignBtn.dataset.crIgnoreRule)];
        if (cur && f) {
          const rule = `忽略此类提示：${f.title || f.detail}`;
          try {
            const res = await C().callBackend('addCodeReviewRule', { repoKey: cur.repoName || '', ruleLine: rule });
            if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
            f.included = false;
            scheduleDraftSave(cur);
            C()?.toast?.(`已加入 ${cur.repoName || '全局'} 忽略规则`);
            updateDetailDOM();
          } catch (err) { C()?.toast?.('添加规则失败：' + (err?.message || err), 'warn'); }
        }
        return;
      }
      const copyLoc = t.closest('[data-cr-copy-loc]');
      if (copyLoc) {
        C()?.copyTextSafe?.(copyLoc.dataset.crCopyLoc);
        C()?.toast?.(`已复制 ${copyLoc.dataset.crCopyLoc}`);
      }
    });

    document.addEventListener('compositionstart', e => {
      if (e.target?.id === 'crSearchInput') S.searchComposing = true;
      if (e.target?.id === 'crDiffFileSearch') S.diffFileSearchComposing = true;
    });
    document.addEventListener('compositionend', e => {
      if (e.target?.id === 'crSearchInput') {
        S.searchComposing = false;
        S.search = e.target.value;
        clearTimeout(S.searchDebounceTimer);
        S.searchDebounceTimer = 0;
        updateListDOM();
      }
      if (e.target?.id === 'crDiffFileSearch') {
        S.diffFileSearchComposing = false;
        S.diffFileSearch = e.target.value;
        clearTimeout(S.diffSearchDebounceTimer);
        S.diffSearchDebounceTimer = 0;
        updateDiffTreeDOM();
      }
    });

    document.addEventListener('input', e => {
      const t = e.target;
      if (!t || !isPanelActive()) return;
      if (t.id === 'crSearchInput') {
        S.search = t.value;
        const clearBtn = document.getElementById('crSearchClear');
        if (clearBtn) clearBtn.classList.toggle('is-hidden', !S.search);
        if (!S.searchComposing) {
          clearTimeout(S.searchDebounceTimer);
          S.searchDebounceTimer = setTimeout(() => {
            S.searchDebounceTimer = 0;
            updateListDOM();
          }, 140);
        }
        return;
      }
      if (t.id === 'crDiffFileSearch') {
        S.diffFileSearch = t.value;
        if (!S.diffFileSearchComposing) {
          clearTimeout(S.diffSearchDebounceTimer);
          S.diffSearchDebounceTimer = setTimeout(() => {
            S.diffSearchDebounceTimer = 0;
            updateDiffTreeDOM();
          }, 140);
        }
        return;
      }
      if (S.addingFinding) {
        if (t.id === 'crAfFile') { S.addingFinding.filePath = t.value; return; }
        if (t.id === 'crAfLine') { S.addingFinding.line = t.value; return; }
        if (t.id === 'crAfTitle') { S.addingFinding.title = t.value; return; }
        if (t.id === 'crAfDetail') { S.addingFinding.detail = t.value; return; }
        if (t.id === 'crAfSug') { S.addingFinding.suggestion = t.value; return; }
      }
      if (t.id === 'crLineCommentTitle' && S.inlineCommentDraft) {
        S.inlineCommentDraft.title = t.value;
        return;
      }
      if (t.id === 'crLineCommentSug' && S.inlineCommentDraft) {
        S.inlineCommentDraft.suggestion = t.value;
        return;
      }
      if (t.id === 'crTriggerInput') {
        S.triggerInput = t.value;
        return;
      }
      if (t.id === 'crRerunInput') {
        S.rerunHint = t.value;
        return;
      }
      if (t.matches('[data-cr-summary]')) {
        const cur = getSelectedItem();
        if (cur && cur.id === t.dataset.crSummary) {
          cur.summary = t.value;
          if (cur.status === 'commented' || cur.status === 'rejected') {
            S.editedAfterSubmit[cur.id] = `${cur.reviewRound || 0}|${cur.submittedAt || ''}`;
          }
          scheduleDraftSave(cur);
        }
        return;
      }
      if (t.matches('[data-cr-f-field]')) {
        const cur = getSelectedItem();
        const idx = Number(t.dataset.crFIdx);
        const field = t.dataset.crFField;
        if (cur?.findings?.[idx]) {
          cur.findings[idx][field] = t.value;
          scheduleDraftSave(cur);
        }
      }
    });

    document.addEventListener('change', e => {
      const t = e.target;
      if (!t) return;
      if ((t.id === 'setCrStation' || t.id === 'setCrSubAgent') && C()?.ui?.settingsDraft) {
        captureSettingsTab(C().ui.settingsDraft);
        if (t.id === 'setCrStation') C().ui.settingsDraft.codeReview.subAgent = '';
        window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        return;
      }
      if (t.id === 'crRepoFilter' && isPanelActive()) {
        S.repoFilter = t.value || '';
        const nextList = filteredItems();
        if (nextList.length && !nextList.some(x => x.id === S.selectedId)) {
          S.selectedId = nextList[0].id;
        }
        updateListDOM();
        updateDetailDOM();
        return;
      }
      if (t.id === 'crAuthorFilter' && isPanelActive()) {
        S.authorFilter = t.value || '';
        const nextList = filteredItems();
        if (nextList.length && !nextList.some(x => x.id === S.selectedId)) {
          S.selectedId = nextList[0].id;
        }
        updateListDOM();
        updateDetailDOM();
        return;
      }
      if (t.id === 'crTimeFilter' && isPanelActive()) {
        const prev = S.timeFilter;
        S.timeFilter = t.value || '';
        if (S.timeFilter === 'custom' && !S.dateFrom && !S.dateTo) {
          const todayYmd = formatLocalDateYMD(Date.now());
          S.dateFrom = todayYmd;
          S.dateTo = todayYmd;
        }
        const nextList = filteredItems();
        if (nextList.length && !nextList.some(x => x.id === S.selectedId)) {
          S.selectedId = nextList[0].id;
        }
        if (prev === 'custom' || S.timeFilter === 'custom') {
          rerenderIfActive(true);
        } else {
          updateListDOM();
          updateDetailDOM();
        }
        return;
      }
      if ((t.id === 'crDateFrom' || t.id === 'crDateTo') && isPanelActive()) {
        if (t.id === 'crDateFrom') S.dateFrom = t.value || '';
        else S.dateTo = t.value || '';
        const nextList = filteredItems();
        if (nextList.length && !nextList.some(x => x.id === S.selectedId)) {
          S.selectedId = nextList[0].id;
        }
        updateListDOM();
        updateDetailDOM();
        return;
      }
      if (t.matches('[data-cr-toggle-finding]') && isPanelActive()) {
        const cur = getSelectedItem();
        const idx = Number(t.dataset.crToggleFinding);
        if (cur?.findings?.[idx]) {
          const inc = Boolean(t.checked);
          cur.findings[idx].included = inc;
          scheduleDraftSave(cur);
          if (!patchFindingIncludedInDOM(cur, idx, inc)) updateDetailDOM();
        }
      }
    });

    document.addEventListener('focusout', () => {
      if (!isPanelActive() || !S.pendingRefresh) return;
      setTimeout(() => flushPendingRefreshIfIdle(), 120);
    });

    document.addEventListener('selectionchange', () => {
      if (!isPanelActive() || !S.pendingRefresh) return;
      const sel = window.getSelection?.();
      if (sel && !sel.isCollapsed && String(sel).trim()) return;
      clearTimeout(S.selectionFlushTimer);
      S.selectionFlushTimer = setTimeout(() => {
        S.selectionFlushTimer = 0;
        flushPendingRefreshIfIdle();
      }, 120);
    });

    // Interactive panel splitters (left MR queue, right decision aside, diff file tree)
    const finishSplitDrag = () => {
      if (!activeSplit) return;
      const { kind, spec, shell, handle, rafId, pendingW, moved, pointerId } = activeSplit;
      if (rafId) cancelAnimationFrame(rafId);
      if (moved) {
        const finalW = pendingW;
        if (shell?.isConnected) shell.style.setProperty(spec.cssVar, `${finalW}px`);
        if (kind === 'list') S.listW = finalW;
        else if (kind === 'aside') S.asideW = finalW;
        else if (kind === 'tree') S.treeW = finalW;
        try { localStorage.setItem(spec.key, String(finalW)); } catch (_) {}
      }
      handle?.classList?.remove('is-dragging');
      if (pointerId != null) {
        try { handle?.releasePointerCapture?.(pointerId); } catch (_) {}
      }
      document.body.classList.remove('is-cr-resizing');
      activeSplit = null;
      flushPendingRefreshIfIdle();
    };
    // Protect in-flight pointer presses inside the Code Review panel so background reloads
    // never replace a button between pointerdown and click!
    const releasePointerGuard = () => {
      if (!S.pointerDownInPanel) return;
      S.pointerDownInPanel = false;
      if (S.pendingRefresh) {
        setTimeout(() => flushPendingRefreshIfIdle(), 0);
      }
    };
    const markPanelScrolling = () => {
      S.listScrollingUntil = Date.now() + 420;
      if (!S.pendingRefresh) return;
      clearTimeout(S.listScrollFlushTimer);
      S.listScrollFlushTimer = setTimeout(() => {
        S.listScrollFlushTimer = null;
        if (S.pendingRefresh) flushPendingRefreshIfIdle();
      }, 450);
    };
    const isCrScrollTarget = el => Boolean(
      el?.classList?.contains?.('cr-list-scroll')
      || el?.classList?.contains?.('cr-detail-body')
      || el?.classList?.contains?.('cr-aside-col')
      || el?.classList?.contains?.('cr-diff-viewer-body')
    );
    document.addEventListener('scroll', e => {
      if (!isPanelActive()) return;
      if (isCrScrollTarget(e.target)) markPanelScrolling();
    }, { capture: true, passive: true });
    document.addEventListener('wheel', e => {
      if (!isPanelActive()) return;
      if (e.target?.closest?.('.cr-list-scroll, .cr-detail-body, .cr-aside-col, .cr-diff-viewer-body')) markPanelScrolling();
    }, { passive: true });
    document.addEventListener('pointerdown', e => {
      if (!isPanelActive() || e.button !== 0) return;
      if (e.target?.closest?.('.cr-shell')) {
        S.pointerDownInPanel = true;
      }
      const handle = e.target?.closest?.('[data-cr-split]');
      if (!handle) return;
      const kind = handle.dataset.crSplit;
      const spec = CR_SPLIT_LIMITS[kind];
      const shell = handle.closest('.cr-shell');
      if (!spec || !shell) return;
      if (activeSplit) finishSplitDrag();
      e.preventDefault();
      // Measure actual rendered pane width & container cap once on pointerdown (zero layout thrash in pointermove, no narrow-viewport dead zone)
      const targetEl = kind === 'list'
        ? shell.querySelector('.cr-list-col')
        : (kind === 'aside' ? shell.querySelector('.cr-aside-col') : handle.closest('.cr-diff-workbench')?.querySelector('.cr-diff-tree'));
      const renderedW = targetEl ? Math.round(targetEl.getBoundingClientRect().width) : 0;
      const savedW = kind === 'list' ? S.listW : (kind === 'aside' ? S.asideW : S.treeW);
      const startW = renderedW >= spec.min ? renderedW : savedW;
      const refContainerW = kind === 'tree'
        ? (handle.closest('.cr-diff-workbench')?.clientWidth || shell.clientWidth)
        : shell.clientWidth;
      const maxCap = Math.min(spec.max, Math.max(spec.min, Math.round(refContainerW * (kind === 'tree' ? 0.42 : 0.45))));
      activeSplit = { kind, spec, shell, handle, startX: e.clientX, startW, curW: startW, maxCap, rafId: 0, pendingW: startW, moved: false, pointerId: e.pointerId };
      handle.classList.add('is-dragging');
      document.body.classList.add('is-cr-resizing');
      try { handle.setPointerCapture(e.pointerId); } catch (_) {}
    });
    document.addEventListener('pointermove', e => {
      if (!activeSplit) return;
      if (!activeSplit.shell?.isConnected || !isPanelActive() || (e.buttons & 1) === 0) {
        finishSplitDrag();
        return;
      }
      const { kind, spec, startX, startW, maxCap } = activeSplit;
      const dx = e.clientX - startX;
      if (dx === 0 && !activeSplit.moved) return;
      const raw = kind === 'aside' ? (startW - dx) : (startW + dx);
      const next = Math.max(spec.min, Math.min(maxCap, Math.round(raw)));
      if (next !== activeSplit.pendingW) {
        activeSplit.moved = true;
        activeSplit.pendingW = next;
        if (!activeSplit.rafId) {
          const dragRef = activeSplit;
          dragRef.rafId = requestAnimationFrame(() => {
            if (activeSplit !== dragRef || !dragRef.shell?.isConnected) return;
            dragRef.rafId = 0;
            dragRef.curW = dragRef.pendingW;
            dragRef.shell.style.setProperty(dragRef.spec.cssVar, `${dragRef.curW}px`);
          });
        }
      }
    }, { passive: true });
    document.addEventListener('pointerup', () => { finishSplitDrag(); releasePointerGuard(); });
    document.addEventListener('pointercancel', () => { finishSplitDrag(); releasePointerGuard(); });
    window.addEventListener('blur', () => { finishSplitDrag(); releasePointerGuard(); });
    document.addEventListener('dblclick', e => {
      if (!isPanelActive()) return;
      const handle = e.target?.closest?.('[data-cr-split]');
      if (!handle) return;
      const kind = handle.dataset.crSplit;
      const spec = CR_SPLIT_LIMITS[kind];
      const shell = handle.closest('.cr-shell');
      if (!spec || !shell) return;
      if (kind === 'list') S.listW = spec.def;
      else if (kind === 'aside') S.asideW = spec.def;
      else if (kind === 'tree') S.treeW = spec.def;
      shell.style.setProperty(spec.cssVar, `${spec.def}px`);
      try { localStorage.setItem(spec.key, String(spec.def)); } catch (_) {}
    });

    document.addEventListener('keydown', e => {
      if (e.isComposing || e.keyCode === 229) return;
      if (window.StarHelmCore?.getTopOpenModal?.()) return;
      if (!isPanelActive()) return;
      const t = e.target;
      if (e.key === 'Enter' && t?.id === 'crTriggerInput') {
        e.preventDefault();
        triggerManualMR();
        return;
      }
      if (e.key === 'Enter' && t?.id === 'crRerunInput') {
        e.preventDefault();
        const cur = getSelectedItem();
        if (cur) document.querySelector(`[data-cr-confirm-rerun="${CSS.escape(cur.id)}"]`)?.click();
        return;
      }
      if ((e.key === 'Enter' || e.key === ' ') && t?.classList?.contains('cr-card')) {
        e.preventDefault();
        resetAndSelectCard(t.dataset.crSelect || S.selectedId);
        return;
      }
      if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && t?.classList?.contains('cr-card')) {
        e.preventDefault();
        const list = filteredItems();
        const idx = list.findIndex(x => x.id === t.dataset.crSelect);
        const nextIdx = e.key === 'ArrowDown' ? Math.min(list.length - 1, idx + 1) : Math.max(0, idx - 1);
        if (list[nextIdx] && nextIdx !== idx) {
          resetAndSelectCard(list[nextIdx].id);
          document.querySelector(`.cr-card[data-cr-select="${CSS.escape(S.selectedId)}"]`)?.focus();
        }
        return;
      }
      if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && (t?.id === 'crLineCommentTitle' || t?.id === 'crLineCommentSug')) {
        e.preventDefault();
        document.querySelector('[data-cr-save-line-comment]')?.click();
        return;
      }
      const inEditable = t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.tagName === 'SELECT' || t.isContentEditable);
      if (!inEditable && !e.ctrlKey && !e.metaKey && !e.altKey && S.detailTab === 'diff') {
        if (e.key === '[') {
          const prevBtn = document.querySelector('.cr-diff-viewer-acts [data-cr-select-diff-file]:first-child');
          if (prevBtn && !prevBtn.disabled) { e.preventDefault(); prevBtn.click(); return; }
        }
        if (e.key === ']') {
          const nextBtn = document.querySelector('.cr-diff-viewer-acts [data-cr-select-diff-file]:nth-child(2)');
          if (nextBtn && !nextBtn.disabled) { e.preventDefault(); nextBtn.click(); return; }
        }
        if (e.key === 'v') {
          const markBtn = document.querySelector('[data-cr-mark-file-next]');
          if (markBtn) { e.preventDefault(); markBtn.click(); return; }
        }
      }
      if (e.key === 'Escape') {
        if (S.pendingConfirm) { S.pendingConfirm = null; updateDetailDOM(); flushPendingRefreshIfIdle(); return; }
        if (S.inlineCommentDraft) {
          const hasDraftText = Boolean(
            String(S.inlineCommentDraft.title || '').trim() ||
            String(S.inlineCommentDraft.suggestion || '').trim()
          );
          if (hasDraftText) {
            e.preventDefault();
            if (window.StarHelmCore?.openConfirmDialog) {
              if (S.discardConfirming) return;
              S.discardConfirming = true;
              window.StarHelmCore.openConfirmDialog({
                title: '放弃行内评论草稿？',
                message: '当前行内评论已有未保存内容，关闭后内容将会丢失。',
                confirmText: '放弃草稿',
                cancelText: '继续编辑',
                tone: 'warn',
              }).then(ok => {
                S.discardConfirming = false;
                if (!ok) return;
                S.inlineCommentDraft = null;
                if (!patchInlineComposerInDOM()) updateDetailDOM();
                flushPendingRefreshIfIdle();
              }).catch(() => { S.discardConfirming = false; });
              return;
            }
            const now = Date.now();
            if (S.escDiscardArmedKey !== 'inline' || now - S.escDiscardArmedAt > 2500) {
              S.escDiscardArmedKey = 'inline';
              S.escDiscardArmedAt = now;
              C()?.toast?.('行内评论尚未保存，再按一次 Esc 放弃草稿', 'warn');
              return;
            }
          }
          S.escDiscardArmedKey = '';
          S.escDiscardArmedAt = 0;
          S.inlineCommentDraft = null;
          if (!patchInlineComposerInDOM()) updateDetailDOM();
          flushPendingRefreshIfIdle();
          return;
        }
        if (S.addingFinding) {
          const hasFindingText = Boolean(
            String(S.addingFinding.title || '').trim() ||
            String(S.addingFinding.detail || '').trim() ||
            String(S.addingFinding.suggestion || '').trim()
          );
          if (hasFindingText) {
            e.preventDefault();
            if (window.StarHelmCore?.openConfirmDialog) {
              if (S.discardConfirming) return;
              S.discardConfirming = true;
              window.StarHelmCore.openConfirmDialog({
                title: '放弃新建评审意见？',
                message: '当前表单已有未保存内容，关闭后内容将会丢失。',
                confirmText: '放弃草稿',
                cancelText: '继续编辑',
                tone: 'warn',
              }).then(ok => {
                S.discardConfirming = false;
                if (!ok) return;
                S.addingFinding = null;
                updateDetailDOM();
                flushPendingRefreshIfIdle();
              }).catch(() => { S.discardConfirming = false; });
              return;
            }
            const now = Date.now();
            if (S.escDiscardArmedKey !== 'finding' || now - S.escDiscardArmedAt > 2500) {
              S.escDiscardArmedKey = 'finding';
              S.escDiscardArmedAt = now;
              C()?.toast?.('新建意见尚未保存，再按一次 Esc 放弃草稿', 'warn');
              return;
            }
          }
          S.escDiscardArmedKey = '';
          S.escDiscardArmedAt = 0;
          S.addingFinding = null;
          updateDetailDOM();
          flushPendingRefreshIfIdle();
          return;
        }
        if (S.triggerOpen) { S.triggerOpen = false; rerenderIfActive(true); return; }
        if (S.rerunOpen) { S.rerunOpen = false; updateDetailDOM(); flushPendingRefreshIfIdle(); return; }
        if (S.menuOpenId) { S.menuOpenId = ''; document.querySelectorAll('.cr-more-menu').forEach(el => el.remove()); return; }
        if (S.editingFindingId) { S.editingFindingId = ''; updateDetailDOM(); flushPendingRefreshIfIdle(); return; }
        if (S.asideDrawerOpen) { S.asideDrawerOpen = false; document.querySelector('.cr-detail-wrap')?.classList.remove('is-aside-drawer-open'); return; }
        if (S.listDrawerOpen) { S.listDrawerOpen = false; document.querySelector('.cr-workspace')?.classList.remove('is-drawer-open'); }
      }
    });
  }

  let initialized = false;
  window.StarHelmCodeReview = {
    init() {
      if (initialized) return;
      initialized = true;
      bindEvents();
    },
    preload() {
      if (S.loaded) return Promise.resolve();
      return loadReviews(false);
    },
    onActivate() {
      const wasDirty = Boolean(S.dirty);
      S.dirty = false;
      if (!S.loaded || wasDirty || Date.now() - (S.lastLoadedAt || 0) > 30000) {
        loadReviews(!S.loaded);
      }
      const lastPollMs = S.stats?.lastPollAt ? Date.parse(S.stats.lastPollAt) : 0;
      if (!S.syncing && (!lastPollMs || Date.now() - lastPollMs > 30000)) {
        const core = C();
        if (core?.callBackend) {
          const verBefore = S.itemsVersion;
          core.callBackend('syncCodeReviews', {}).then(res => {
            if (res?.stats) applyStats(res.stats);
            if (Array.isArray(res?.items) && S.itemsVersion === verBefore) {
              S.items = mergeItemsPreservingDrafts(res.items);
              S.loaded = true;
              S.lastLoadedAt = Date.now();
              if (!S.selectedId && S.items.length) {
                S.selectedId = S.items[0].id;
              } else if (S.selectedId && !S.items.some(x => x.id === S.selectedId)) {
                S.selectedId = S.items[0]?.id || '';
              }
              rerenderIfActive(false);
            } else if (isPanelActive()) {
              loadReviews(false);
            }
          }).catch(() => {});
        }
      }
    },
    onBackendEvent(payload) {
      if (payload && typeof payload === 'object' && payload.stats) {
        applyStats(payload.stats);
      }
      // When Code Review panel is NOT open, avoid background 200-item listCodeReviews storms;
      // mark dirty so onActivate() fetches fresh items on demand.
      if (!isPanelActive()) {
        S.dirty = true;
        return;
      }
      // Avoid tearing down the panel DOM right after a local mutation RPC that already applied fresh items.
      if (S.lastMutationAt && Date.now() - S.lastMutationAt < 800) return;
      clearTimeout(S.eventDebounceTimer);
      S.eventDebounceTimer = setTimeout(() => {
        S.eventDebounceTimer = null;
        if (isPanelActive()) loadReviews(false);
        else S.dirty = true;
      }, 220);
    },
    renderPanel(stage, snap) {
      renderPanel(stage, snap, false);
    },
    getSelectedItem() {
      return S.items.find(i => i.id === S.selectedId) || null;
    },
    selectItem(id) {
      if (!id) return;
      S.selectedId = id;
      if (isPanelActive()) renderPanel(C().$('#mainStage'), C().ui?.snap, false);
    },
    renderSettingsTab,
    captureSettingsTab,
  };
  if (window.StarHelmCore) {
    window.StarHelmCodeReview.init();
  }
})();
