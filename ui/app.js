(() => {
  const THEMES = [
    { id: 'carbon-slate',   name: '碳灰靛蓝', mode: 'dark',  bg: '#12141a', rail: '#181b23', c: '#6384f8' },
    { id: 'graphite-ice',   name: '石墨晴蓝', mode: 'dark',  bg: '#0d1622', rail: '#121e2e', c: '#38bdf8' },
    { id: 'obsidian-mono',  name: '黑曜单色', mode: 'dark',  bg: '#0a0a0c', rail: '#101013', c: '#e2e5ec' },
    { id: 'charcoal-amber', name: '炭黑琥珀', mode: 'dark',  bg: '#1a1410', rail: '#231b15', c: '#f0a33a' },
    { id: 'nord-steel',     name: '北欧冷钢', mode: 'dark',  bg: '#1e2533', rail: '#252e40', c: '#7cc4fa' },
    { id: 'pine-dark',      name: '深松墨绿', mode: 'dark',  bg: '#0d1c17', rail: '#12261f', c: '#34d399' },
    { id: 'plum-carbon',    name: '烟紫深灰', mode: 'dark',  bg: '#1a1426', rail: '#231b33', c: '#a78bfa' },
    { id: 'porcelain',      name: '极简瓷白', mode: 'light', bg: '#ffffff', rail: '#f2f5fa', c: '#2563eb' },
    { id: 'mica-cool',      name: '云母浅蓝', mode: 'light', bg: '#ecf4fc', rail: '#e0ecf8', c: '#0284c7' },
    { id: 'paper-warm',     name: '暖纸米白', mode: 'light', bg: '#f8f2e8', rail: '#efe6d8', c: '#c25e0a' },
    { id: 'silver-mono',    name: '银灰纯素', mode: 'light', bg: '#f1f3f6', rail: '#e6e9ef', c: '#1f242d' },
    { id: 'sage-light',     name: '青灰薄雾', mode: 'light', bg: '#ecf5f0', rail: '#dfede5', c: '#0f766e' },
  ];

  const ui = {
    snap: null,
    selectedId: '',
    activePanel: 'tasks',
    canvasMode: 'focus',
    rawView: false,
    srcFilter: 'all',
    catFilter: 'all',
    timeFilter: 'all',
    prioFilter: 'all',
    reqFilter: 'all',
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
    knownTaskIds: null, // Set of previously seen task IDs for detecting newly arrived inbox tasks
    lastSidebarSig: '', // Fingerprint of sidebar state+tasks to skip no-op re-renders
    lastSidebarCoreSig: '', // Fingerprint excluding inbox additions (enables surgical fly-in DOM insert)
    lastSidebarInboxIds: [], // Ordered inbox task IDs from previous sidebar render
    lastPillsSig: '',
    lastFilterOptSig: '',
    lastFocusSig: '',
    composerStaged: {}, // taskId -> [{ name, mimeType, dataBase64, previewUrl }]
    cpModalTaskId: '',
    cpSelectedOpts: [],
    cpStaged: [],
    cpDismissed: new Set(),
    cpRiskArmed: false,
    dtReplyTaskId: '',
    dtReplyMode: 'group',
    dtReplyStyle: 'professional',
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
    cpSelectedByTask: {},
    cpStagedByTask: {},
  };
  document.addEventListener('compositionstart', () => { ui.imeComposing = true; }, true);
  document.addEventListener('compositionend', () => { ui.imeComposing = false; }, true);
  const isInlineTextEditing = () => {
    if (ui.imeComposing) return true;
    if (document.querySelector('.inline-title-input:not([data-saving="1"]), .inline-kv-ta:not([data-saving="1"])')) return true;
    const aid = document.activeElement?.id || '';
    return aid === 'liveModel' || aid === 'liveEffort' || aid === 'liveMode' || aid === 'liveSandbox' || aid === 'rwStationSel';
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
    if (!(key in ui.mediaPreviewCache)) {
      ui.mediaPreviewOrder.push(key);
      while (ui.mediaPreviewOrder.length > 30) {
        const oldKey = ui.mediaPreviewOrder.shift();
        delete ui.mediaPreviewCache[oldKey];
      }
    }
    ui.mediaPreviewCache[key] = val;
  }
  const fmt = sec => `${String(Math.floor((sec||0)/60)).padStart(2,'0')}:${String((sec||0)%60).padStart(2,'0')}`;
  const fmtBytes = b => !b ? '' : b < 1024 ? `${b} B` : b < 1048576 ? `${(b/1024).toFixed(1)} KB` : `${(b/1048576).toFixed(1)} MB`;
  const parseCode = s => esc(s).replace(/`([^`]+)`/g, '<code class="inline-code">$1</code>');

  // Lightweight, XSS-safe Markdown Renderer (headings, bold/italic/strike, nested lists, code blocks, tables, hr, links, in-place images)
  function renderMdInline(raw) {
    let s = esc(raw);
    const codeTokens = [];
    s = s.replace(/`([^`\n]+)`/g, (_, code) => {
      const idx = codeTokens.push(`<code class="md-code">${code}</code>`) - 1;
      return `\u0000CODE${idx}\u0000`;
    });
    // Inline images ![alt](url) -> keep right in original text position; proxy auth-gated/platform URLs through fast thumbnail cache!
    const imgTokens = [];
    s = s.replace(/!\[([^\]]*)\]\((https?:\/\/[^\s)]+)\)/g, (_, alt, url) => {
      const cleanAlt = alt || '图片';
      const rawUrl = url.replace(/&amp;/g, '&');
      const needsProxy = /devops\.aliyun\.com|fileIdentifier=|dida365\.com|ticktick\.com|aliyuncs\.com/i.test(rawUrl);
      let html;
      if (needsProxy) {
        const key = `${ui.selectedId}:${rawUrl}`;
        const cached = ui.mediaPreviewCache[key];
        const src = safeImgSrc(cached?.dataUrl || '');
        html = `<span class="md-img-wrap" data-open-inline-url="${url}" data-inline-alt="${cleanAlt}" data-inline-task="${esc(ui.selectedId)}" title="点击放大查看（支持缩放/旋转/拖动）"><img data-inline-img="${url}" src="${esc(src)}" alt="${cleanAlt}" style="${src ? '' : 'display:none'}" /><span class="md-img-loading" style="${src ? 'display:none' : ''}">${ICONS.image}<span>加载图片中...</span></span><span class="md-img-cap"><span>${cleanAlt}</span><span>点击放大</span></span></span>`;
      } else {
        const safeU = esc(safeImgSrc(rawUrl));
        html = safeU
          ? `<span class="md-img-wrap" data-lb-src="${safeU}" data-lb-title="${cleanAlt}" title="点击放大查看（支持缩放/旋转/拖动）"><img src="${safeU}" alt="${cleanAlt}" /><span class="md-img-cap"><span>${cleanAlt}</span><span>点击放大</span></span></span>`
          : cleanAlt;
      }
      const idx = imgTokens.push(html) - 1;
      return `\u0000IMG${idx}\u0000`;
    });
    // Tokenize Markdown links [label](https://...) BEFORE bare URL linking so nested <a> tags can never happen
    const linkTokens = [];
    s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, lbl, url) => {
      const idx = linkTokens.push(`<a class="md-link" href="#" data-open-url="${url}">${lbl}</a>`) - 1;
      return `\u0000LINK${idx}\u0000`;
    });
    // Bare https:// links (not already tokenized)
    s = s.replace(/(^|[\s(>：:])((?:https?:\/\/)[^\s<)"'\u0000]+)/g, (_, pre, url) =>
      `${pre}<a class="md-link" href="#" data-open-url="${url}">${url}</a>`);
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

  function hydrateInlineImages() {
    document.querySelectorAll('.md-img-wrap[data-open-inline-url]').forEach(wrap => {
      const rawUrl = wrap.dataset.openInlineUrl;
      const taskId = wrap.dataset.inlineTask || ui.selectedId;
      if (!rawUrl || !taskId) return;
      const key = `${taskId}:${rawUrl}`;
      const img = wrap.querySelector('img[data-inline-img]');
      const ph = wrap.querySelector('.md-img-loading');
      if (ui.mediaPreviewCache[key]?.dataUrl) {
        const s = safeImgSrc(ui.mediaPreviewCache[key].dataUrl);
        if (img && s) { img.src = s; img.style.display = 'block'; }
        if (ph) ph.style.display = 'none';
        return;
      }
      if (ui.mediaPreviewPending.has(key)) return;
      ui.mediaPreviewPending.add(key);
      callBackend('previewInlineImage', { taskId, url: rawUrl, thumb: true })
        .then(res => {
          ui.mediaPreviewPending.delete(key);
          const s = safeImgSrc(res?.dataUrl || '');
          if (s) {
            cacheMediaPreview(key, res);
            document.querySelectorAll(`.md-img-wrap[data-open-inline-url]`).forEach(w => {
              if (w.dataset.openInlineUrl !== rawUrl) return;
              const im = w.querySelector('img[data-inline-img]');
              const ld = w.querySelector('.md-img-loading');
              if (im) { im.src = s; im.style.display = 'block'; }
              if (ld) ld.style.display = 'none';
            });
          }
        })
        .catch(() => {
          ui.mediaPreviewPending.delete(key);
          const span = ph?.querySelector('span');
          if (span) span.textContent = '加载失败，点击重试';
        });
    });
  }

  function renderMarkdown(rawText) {
    const src = String(rawText ?? '').replace(/\r\n/g, '\n');
    if (!src.trim()) return '';
    const lines = src.split('\n');
    const out = [];
    let i = 0;
    while (i < lines.length) {
      const ln = lines[i];
      const trim = ln.trim();
      if (!trim) { i++; continue; }

      // Fenced code block ```
      if (trim.startsWith('```')) {
        const lang = trim.slice(3).trim().replace(/[^a-zA-Z0-9_+#.-]/g, '');
        const buf = [];
        i++;
        while (i < lines.length && !lines[i].trim().startsWith('```')) {
          buf.push(lines[i]);
          i++;
        }
        if (i < lines.length) i++;
        out.push(`<pre class="md-pre"${lang ? ` data-lang="${esc(lang)}"` : ''}><code>${esc(buf.join('\n'))}</code></pre>`);
        continue;
      }

      // Horizontal rule --- or ***
      if (/^([-*_])\1{2,}$/.test(trim)) {
        out.push('<hr />');
        i++;
        continue;
      }

      // Headings # .. ####
      const hm = trim.match(/^(#{1,4})\s+(.+)$/);
      if (hm) {
        const lvl = hm[1].length;
        out.push(`<h${lvl}>${renderMdInline(hm[2].trim())}</h${lvl}>`);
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
        out.push(`<blockquote>${bq.map(renderMdInline).join('<br />')}</blockquote>`);
        continue;
      }

      // Markdown table
      if (trim.includes('|') && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1].trim())) {
        const splitRow = r => r.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map(c => c.trim());
        const headers = splitRow(ln);
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].trim().includes('|') && lines[i].trim() !== '') {
          rows.push(splitRow(lines[i]));
          i++;
        }
        out.push(`<table class="md-table"><thead><tr>${headers.map(h => `<th>${renderMdInline(h)}</th>`).join('')}</tr></thead><tbody>${rows.map(r => `<tr>${headers.map((_, ci) => `<td>${renderMdInline(r[ci] || '')}</td>`).join('')}</tr>`).join('')}</tbody></table>`);
        continue;
      }

      // Ordered or unordered list (supports nested - items inside numbered lists!)
      const isOL = s => /^\s*\d+\.\s+/.test(s);
      const isUL = s => /^\s*[-*+]\s+/.test(s);
      if (isOL(ln) || isUL(ln)) {
        const rootTag = isOL(ln) ? 'ol' : 'ul';
        const items = [];
        while (i < lines.length) {
          const cur = lines[i];
          if (!cur.trim()) break;
          if (rootTag === 'ol' && isOL(cur)) {
            items.push({ text: cur.replace(/^\s*\d+\.\s+/, ''), sub: [] });
            i++;
          } else if (rootTag === 'ol' && isUL(cur) && items.length) {
            items[items.length - 1].sub.push(cur.replace(/^\s*[-*+]\s+/, ''));
            i++;
          } else if (rootTag === 'ul' && isUL(cur)) {
            items.push({ text: cur.replace(/^\s*[-*+]\s+/, ''), sub: [] });
            i++;
          } else {
            break;
          }
        }
        const htmlItems = items.map(it => {
          const subHtml = it.sub.length ? `<ul>${it.sub.map(sub => `<li>${renderMdInline(sub)}</li>`).join('')}</ul>` : '';
          return `<li>${renderMdInline(it.text)}${subHtml}</li>`;
        }).join('');
        out.push(`<${rootTag}>${htmlItems}</${rootTag}>`);
        continue;
      }

      // Paragraph (accumulate consecutive plain lines)
      const para = [];
      while (i < lines.length) {
        const cur = lines[i];
        const ct = cur.trim();
        if (!ct || ct.startsWith('```') || /^([-*_])\1{2,}$/.test(ct) || /^(#{1,4})\s+/.test(ct) || ct.startsWith('>') || isOL(cur) || isUL(cur)) break;
        para.push(renderMdInline(ct));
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

  function toast(msg) {
    document.querySelectorAll('.toast').forEach(x => x.remove());
    const el = document.createElement('div');
    el.className = 'toast';
    el.textContent = msg;
    document.body.appendChild(el);
    setTimeout(() => { el.style.opacity = '0'; el.style.transition = 'opacity .18s'; setTimeout(() => el.remove(), 180); }, 2400);
  }

  async function runGuardedAction(key, btn, fn) {
    if (ui.inFlightActions.has(key)) return;
    ui.inFlightActions.add(key);
    const prevDisabled = btn ? btn.disabled : false;
    if (btn) btn.disabled = true;
    try {
      return await fn();
    } finally {
      ui.inFlightActions.delete(key);
      if (btn && btn.isConnected) btn.disabled = prevDisabled;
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

  function contrastFg(hex) {
    const r = parseInt(hex.slice(1, 3), 16), g = parseInt(hex.slice(3, 5), 16), b = parseInt(hex.slice(5, 7), 16);
    const luma = (0.299 * r + 0.587 * g + 0.114 * b) / 255;
    return luma > 0.62 ? '#111318' : '#ffffff';
  }

  const THEME_TOKENS = {
    'carbon-slate':   { bgRgb:'18,20,26',    railRgb:'24,27,35',    panelRgb:'21,24,31',    elevRgb:'30,34,44',    accent:'#6384f8', accentRgb:'99,132,248',  accentFg:'#ffffff', glow:'0.11', t1:'#edf0f7', t2:'#a0a8ba', t3:'#6c7487', line:'rgba(205,218,248,0.09)', lineHi:'rgba(205,218,248,0.17)', hover:'rgba(255,255,255,0.05)', sel:'rgba(99,132,248,0.16)' },
    'graphite-ice':   { bgRgb:'13,22,34',    railRgb:'18,30,46',    panelRgb:'16,26,40',    elevRgb:'23,37,56',    accent:'#38bdf8', accentRgb:'56,189,248',  accentFg:'#071724', glow:'0.13', t1:'#e9f4ff', t2:'#95b5d4', t3:'#5e80a3', line:'rgba(148,210,255,0.11)', lineHi:'rgba(148,210,255,0.20)', hover:'rgba(148,210,255,0.06)', sel:'rgba(56,189,248,0.17)' },
    'obsidian-mono':  { bgRgb:'10,10,12',    railRgb:'16,16,19',    panelRgb:'13,13,16',    elevRgb:'23,23,27',    accent:'#e2e5ec', accentRgb:'226,229,236', accentFg:'#0d0e11', glow:'0.06', t1:'#f2f3f5', t2:'#9ea2ab', t3:'#646872', line:'rgba(255,255,255,0.08)', lineHi:'rgba(255,255,255,0.16)', hover:'rgba(255,255,255,0.05)', sel:'rgba(255,255,255,0.12)' },
    'charcoal-amber': { bgRgb:'26,20,16',    railRgb:'35,27,21',    panelRgb:'31,24,19',    elevRgb:'43,34,27',    accent:'#f0a33a', accentRgb:'240,163,58',  accentFg:'#1a1207', glow:'0.13', t1:'#f5efe6', t2:'#c4b29c', t3:'#8c7a64', line:'rgba(255,214,158,0.11)', lineHi:'rgba(255,214,158,0.20)', hover:'rgba(255,214,158,0.06)', sel:'rgba(240,163,58,0.17)' },
    'nord-steel':     { bgRgb:'30,37,51',    railRgb:'37,46,64',    panelRgb:'34,42,58',    elevRgb:'44,54,74',    accent:'#7cc4fa', accentRgb:'124,196,250', accentFg:'#0d1624', glow:'0.13', t1:'#eaf1fa', t2:'#a5b8d4', t3:'#7287a8', line:'rgba(176,206,245,0.12)', lineHi:'rgba(176,206,245,0.22)', hover:'rgba(176,206,245,0.06)', sel:'rgba(124,196,250,0.18)' },
    'pine-dark':      { bgRgb:'13,28,23',    railRgb:'18,38,31',    panelRgb:'16,33,27',    elevRgb:'23,47,39',    accent:'#34d399', accentRgb:'52,211,153',  accentFg:'#061a12', glow:'0.13', t1:'#e8f6f0', t2:'#95bda9', t3:'#5f8a75', line:'rgba(134,239,192,0.11)', lineHi:'rgba(134,239,192,0.20)', hover:'rgba(134,239,192,0.06)', sel:'rgba(52,211,153,0.17)' },
    'plum-carbon':    { bgRgb:'26,20,38',    railRgb:'35,27,51',    panelRgb:'31,24,45',    elevRgb:'43,34,63',    accent:'#a78bfa', accentRgb:'167,139,250', accentFg:'#150c26', glow:'0.14', t1:'#f1edfb', t2:'#b5a7d6', t3:'#7e6fa6', line:'rgba(196,175,255,0.12)', lineHi:'rgba(196,175,255,0.22)', hover:'rgba(196,175,255,0.06)', sel:'rgba(167,139,250,0.18)' },
    'porcelain':      { bgRgb:'255,255,255', railRgb:'242,245,250', panelRgb:'248,250,253', elevRgb:'255,255,255', accent:'#2563eb', accentRgb:'37,99,235',   accentFg:'#ffffff', glow:'0.08', t1:'#141821', t2:'#4f5769', t3:'#80889b', line:'rgba(15,23,42,0.09)',    lineHi:'rgba(15,23,42,0.16)',    hover:'rgba(15,23,42,0.045)',   sel:'rgba(37,99,235,0.11)' },
    'mica-cool':      { bgRgb:'236,244,252', railRgb:'224,236,248', panelRgb:'231,240,250', elevRgb:'247,251,255', accent:'#0284c7', accentRgb:'2,132,199',   accentFg:'#ffffff', glow:'0.11', t1:'#102033', t2:'#415b75', t3:'#6d89a6', line:'rgba(14,74,126,0.11)',   lineHi:'rgba(14,74,126,0.20)',   hover:'rgba(14,74,126,0.05)',   sel:'rgba(2,132,199,0.13)' },
    'paper-warm':     { bgRgb:'248,242,232', railRgb:'239,230,216', panelRgb:'244,237,225', elevRgb:'253,249,242', accent:'#c25e0a', accentRgb:'194,94,10',   accentFg:'#ffffff', glow:'0.11', t1:'#291e14', t2:'#665340', t3:'#94806b', line:'rgba(120,74,30,0.12)',   lineHi:'rgba(120,74,30,0.22)',   hover:'rgba(120,74,30,0.05)',   sel:'rgba(194,94,10,0.13)' },
    'silver-mono':    { bgRgb:'241,243,246', railRgb:'230,233,239', panelRgb:'236,238,243', elevRgb:'250,251,253', accent:'#1f242d', accentRgb:'31,36,45',    accentFg:'#ffffff', glow:'0.05', t1:'#16191f', t2:'#505663', t3:'#7e8594', line:'rgba(24,28,36,0.10)',    lineHi:'rgba(24,28,36,0.19)',    hover:'rgba(24,28,36,0.045)',   sel:'rgba(31,36,45,0.10)' },
    'sage-light':     { bgRgb:'236,245,240', railRgb:'223,237,229', panelRgb:'230,241,235', elevRgb:'247,252,249', accent:'#0f766e', accentRgb:'15,118,110',  accentFg:'#ffffff', glow:'0.11', t1:'#102620', t2:'#3f6358', t3:'#6d9186', line:'rgba(15,94,76,0.11)',    lineHi:'rgba(15,94,76,0.20)',    hover:'rgba(15,94,76,0.05)',    sel:'rgba(15,118,110,0.13)' },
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
    reply:   '<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>',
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
    const fontPreset = FONT_PRESETS[cfg.fontPreset] ? cfg.fontPreset : 'modern';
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
    root.dataset.theme = th.id;
    root.dataset.mode = th.mode;
    root.dataset.fontPreset = fontPreset;
    root.dataset.blur = cfg.glassEnabled ? (cfg.blurStrength || 'standard') : 'off';
    root.dataset.motion = cfg.motionLevel || 'full';

    const tk = THEME_TOKENS[th.id] || THEME_TOKENS['carbon-slate'];
    const fontPair = FONT_PRESETS[fontPreset] || FONT_PRESETS.modern;
    const fontSans = fontPair.sans;
    const fontMono = fontPair.mono;
    const scaleNum = [92, 100, 108, 116].includes(Number(cfg.fontScale)) ? Number(cfg.fontScale) : 100;

    let accentHex = tk.accent, accentRgb = tk.accentRgb, accentFg = tk.accentFg, selRgba = tk.sel;
    if (cfg.customAccent && /^#[0-9a-fA-F]{6}$/.test(cfg.customAccent)) {
      accentHex = cfg.customAccent;
      accentRgb = `${parseInt(accentHex.slice(1,3),16)},${parseInt(accentHex.slice(3,5),16)},${parseInt(accentHex.slice(5,7),16)}`;
      accentFg = contrastFg(accentHex);
      selRgba = `rgba(${accentRgb}, ${th.mode === 'light' ? '0.13' : '0.17'})`;
    }
    try {
      localStorage.setItem('starhelm_boot_theme', th.id);
      localStorage.setItem('starhelm_boot_mode', th.mode);
      localStorage.setItem('starhelm_boot_motion', cfg.motionLevel || 'full');
      localStorage.setItem('starhelm_boot_accent', accentHex);
      localStorage.setItem('starhelm_boot_bg', `rgb(${tk.stage})`);
    } catch {}

    const rawOp = typeof cfg.glassOpacity === 'number' ? cfg.glassOpacity : 72;
    const glassEnabled = Boolean(cfg.glassEnabled && (cfg.blurStrength || 'standard') !== 'off');
    const op = glassEnabled ? Math.max(0, Math.min(100, rawOp)) / 100 : 1;
    const isLight = th.mode === 'light';
    const lowGlass = glassEnabled && rawOp < 45;

    // Smooth perceptual curve: 0% stays truly 0.00 pure Windows 11 DWM Acrylic, while 15%-50% preserves crisp frosted contrast over any wallpaper!
    const pStage = Math.pow(op, isLight ? 0.26 : 0.36);
    const pChrome = Math.pow(op, isLight ? 0.28 : 0.38);
    const stageOp = glassEnabled ? pStage : 1;
    const chromeOp = glassEnabled ? (op === 0 ? 0.14 : Math.min(1, pChrome * 0.92 + 0.08)) : 1;
    const stageHiOp = glassEnabled ? (op === 0 ? 0.12 : Math.min(1, pStage * 0.90 + 0.10)) : 1;
    const cardOp = glassEnabled ? Math.min(1, pChrome * 0.62 + (isLight ? 0.38 : 0.30)) : 0.94;
    const outOp = glassEnabled ? Math.min(1, pChrome * 0.56 + (isLight ? 0.44 : 0.36)) : 0.96;
    const subOp = glassEnabled ? Math.min(1, pChrome * 0.52 + (isLight ? 0.36 : 0.26)) : 0.88;
    const inputOp = glassEnabled ? Math.min(1, pChrome * 0.54 + (isLight ? 0.42 : 0.32)) : 0.94;
    const modalOp = glassEnabled ? Math.min(1, pChrome * 0.20 + (isLight ? 0.80 : 0.78)) : 1;
    const barOp = glassEnabled ? (op === 0 ? 0.12 : Math.min(1, pChrome * 0.84 + 0.08)) : 0.96;
    const glowA = Number(tk.glow) || 0.11;

    // Crisp boosted contrast text at low opacity (zero smudgy text-shadow!)
    const t1 = lowGlass ? (isLight ? '#0d111a' : '#f4f8ff') : tk.t1;
    const t2 = lowGlass ? (isLight ? '#2a3344' : '#ccd8ea') : tk.t2;
    const t3 = lowGlass ? (isLight ? '#4a556a' : '#9eb0ca') : tk.t3;
    const lineC = lowGlass ? (isLight ? 'rgba(15,23,42,0.14)' : 'rgba(215,232,255,0.15)') : tk.line;
    const lineHiC = lowGlass ? (isLight ? 'rgba(15,23,42,0.24)' : 'rgba(215,232,255,0.25)') : tk.lineHi;
    const textShadow = 'none';

    const surfRail = `rgba(${tk.railRgb}, ${chromeOp.toFixed(3)})`;
    const surfStage = `rgba(${tk.bgRgb}, ${stageOp.toFixed(3)})`;
    const surfStageHi = `rgba(${tk.bgRgb}, ${stageHiOp.toFixed(3)})`;
    const surfPanel = `rgba(${tk.panelRgb}, ${chromeOp.toFixed(3)})`;
    const surfBar = `rgba(${tk.panelRgb}, ${barOp.toFixed(3)})`;
    const surfModal = `rgba(${tk.elevRgb}, ${modalOp.toFixed(3)})`;
    const surfNav = `rgba(${tk.railRgb}, ${modalOp.toFixed(3)})`;
    const surfModalFt = `rgba(${tk.panelRgb}, ${modalOp.toFixed(3)})`;
    const surfCard = `rgba(${tk.panelRgb}, ${cardOp.toFixed(3)})`;
    const surfOut = `rgba(${tk.elevRgb}, ${outOp.toFixed(3)})`;
    const surfSub = `rgba(${tk.bgRgb}, ${subOp.toFixed(3)})`;
    const surfInput = `rgba(${tk.bgRgb}, ${inputOp.toFixed(3)})`;
    const surfSolid = `rgb(${tk.elevRgb})`;
    const appGlow = `radial-gradient(920px 440px at 14% 0%, rgba(${accentRgb}, ${glowA.toFixed(3)}), transparent 66%), radial-gradient(760px 380px at 90% 100%, rgba(${accentRgb}, ${(glowA * 0.65).toFixed(3)}), transparent 68%)`;
    const accentSoft = `rgba(${accentRgb}, ${isLight ? '0.14' : '0.18'})`;
    const accentBorder = `rgba(${accentRgb}, ${isLight ? '0.34' : '0.38'})`;
    const accentTopLine = `rgba(${accentRgb}, ${isLight ? '0.26' : '0.32'})`;

    // Re-inserting a concrete <style> sheet clears Blink/WebView2's MatchedPropertiesCache so EVERY static & open-modal element updates immediately!
    setThemeStyleSheet(`:root, html[data-theme="${th.id}"] {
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
  --surf-bar: ${surfBar};
  --surf-modal: ${surfModal};
  --surf-nav: ${surfNav};
  --surf-modal-ft: ${surfModalFt};
  --surf-card: ${surfCard};
  --surf-out: ${surfOut};
  --surf-sub: ${surfSub};
  --surf-input: ${surfInput};
  --surf-elev-solid: ${surfSolid};
  --app-glow: ${appGlow};
  --accent-soft: ${accentSoft};
  --accent-border: ${accentBorder};
  --accent-top-line: ${accentTopLine};
  --scroll-thumb: rgba(${accentRgb}, 0.24);
  --scroll-thumb-hi: rgba(${accentRgb}, 0.44);
}
html, body { color: ${t1}; font-family: ${fontSans}; text-shadow: ${textShadow}; }
.app-shell { background: ${appGlow}; }
.titlebar, .nav-rail, .sidebar, .statusbar { background: ${surfRail}; border-color: ${lineC}; }
.titlebar { box-shadow: inset 0 1px 0 ${accentTopLine}; }
.main-stage { background: ${surfStage}; }
.session-bar { background: ${surfBar}; }
.inspector, .composer-bar { background: ${surfPanel}; }
.m-pane { background: ${surfStageHi}; }
.modal-box, .dock-sheet, .action-card, .toast, .incoming-toast { background: ${surfModal}; }
.settings-nav { background: ${surfNav}; }
.modal-ft, .it-ft { background: ${surfModalFt}; }
.step-tool, .kv-table, .raw-log, .ws-bay, .qbay-card, .comment-card, .prov-pill, .cp-opt-item, .staged-chip, .media-img-card, .media-file-card, .dash-kpi-card, .dash-card, .about-hero, .about-upd-card { background: ${surfCard}; }
.step-out { background: ${surfOut}; }
.step-think, .step-diff, .pf-brief, .ord-item, .probe-card, .ws-rig, .ws-live-box, .ws-hatch, .prov-strip, .dws-status-bar, .dt-group-results, .cp-ctx-box, .cp-drop-zone, .media-img-box, .md-body blockquote, .md-body pre.md-pre, .md-body code.md-code, .md-body table.md-table th, .dash-chart-tip, .dash-bar-track, .about-kv-item, .about-notes-box { background: ${surfSub}; }
.cmd-trigger, .seg-native, .sb-search, .sb-ico-btn:not(.active):not(:hover), .sb-sort-opt:not(.active), .sb-dir-btn, .sb-mini-sel, .composer-box, .native-input, .native-ta, .native-sel, .md-editor-shell { background: ${surfInput}; }
.native-sel option, .sb-mini-sel option { background-color: ${surfSolid}; color: ${t1}; }`);
  }

  function saveDrafts() {
    const steer = $('#steerInput');
    if (steer && ui.selectedId) ui.drafts['steer:' + ui.selectedId] = steer.value;
    const cpInp = $('#cpAnswerInput');
    if (cpInp && ui.selectedId) ui.drafts['cp:' + ui.selectedId] = cpInp.value;
    const wbInp = $('#wbEditInput');
    if (wbInp && ui.selectedId) ui.drafts['wb:' + ui.selectedId] = wbInp.value;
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
  }

  function captureFocusState() {
    const el = document.activeElement;
    if (!el || !el.id || !el.closest('#mainStage')) return null;
    return {
      id: el.id,
      start: typeof el.selectionStart === 'number' ? el.selectionStart : null,
      end: typeof el.selectionEnd === 'number' ? el.selectionEnd : null,
    };
  }

  function restoreFocusState(st) {
    if (!st) return;
    const el = document.getElementById(st.id);
    if (!el) return;
    el.focus({ preventScroll: true });
    if (st.start !== null && typeof el.setSelectionRange === 'function') {
      try { el.setSelectionRange(st.start, st.end ?? st.start); } catch {}
    }
  }

  function setSnapshot(snap) {
    if (!snap) return;
    // Monotonic bump so any older in-flight refreshSnapshot() never overwrites direct RPC results.
    ui.snapSeq++;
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
    // Prune stale per-task caches, multi-MB staged buffers & drafts so long sessions stay memory-bounded
    for (const tid of Object.keys(ui.taskMetaCache)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.taskMetaCache[tid];
    }
    for (const tid of Object.keys(ui.metaSeq)) {
      if (!ui.knownTaskIds.has(tid)) delete ui.metaSeq[tid];
    }
    for (const tid of Object.keys(ui.composerStaged)) {
      const tk = taskById.get(tid);
      if (!tk || tk.st === 'done' || tk.st === 'cancelled' || tk.st === 'archived' || tk.st === 'review') {
        delete ui.composerStaged[tid];
      }
    }
    for (const tid of Object.keys(ui.cpStagedByTask)) {
      const tk = taskById.get(tid);
      if (!tk || !tk.activeCheckpoint) {
        delete ui.cpStagedByTask[tid];
        delete ui.cpSelectedByTask[tid];
      }
    }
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
        } else if ((prefix === 'steer' || prefix === 'cp' || prefix === 'cpmodal' || prefix === 'rw') && (tk.st === 'done' || tk.st === 'archived' || tk.st === 'cancelled')) {
          delete ui.drafts[k];
        }
      }
    }
    for (const tid of [...ui.cpDismissed]) {
      const tk = taskById.get(tid);
      if (!tk || (tk.st !== 'needs_me' && tk.st !== 'paused')) ui.cpDismissed.delete(tid);
    }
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

    const focusState = captureFocusState();
    saveDrafts();
    ui.snap = snap;
    applyAppearance(snap.settings);
    if (!ui.selectedId || !snap.tasks.some(t => t.id === ui.selectedId)) {
      const pref = snap.tasks.find(t => t.st === 'needs_me' || t.st === 'review' || t.st === 'running') || snap.tasks.find(t => t.st !== 'archived');
      ui.selectedId = pref ? pref.id : '';
    }
    ui.batchChecked = ui.batchChecked.filter(id => snap.tasks.some(t => t.id === id && t.st === 'inbox'));
    renderAll(prevTasks.length > 0);
    restoreFocusState(focusState);

    // Sync open #checkpointModal if the underlying task was aborted, closed, or resolved externally
    if ($('#checkpointModal')?.classList.contains('open') && ui.cpModalTaskId) {
      const curCpTask = taskById.get(ui.cpModalTaskId);
      if (!curCpTask || !curCpTask.activeCheckpoint || (curCpTask.st !== 'needs_me' && curCpTask.st !== 'paused')) {
        const nextWaiting = (snap.tasks || []).find(x => (x.st === 'needs_me' || x.st === 'paused') && x.activeCheckpoint);
        if (nextWaiting) {
          openCheckpointModal(nextWaiting.id);
        } else {
          ui.cpModalTaskId = '';
          $('#checkpointModal').classList.remove('open');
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

  async function refreshSnapshot() {
    const seq = ++ui.snapSeq;
    try {
      const snap = await callBackend('snapshot');
      if (seq !== ui.snapSeq) return;
      setSnapshot(snap);
      const readyCnt = (snap?.stations || []).filter(s => s.ready).length;
      dismissBootSplash(`已就绪 · ${readyCnt} 个本地工位在线`);
    } catch (err) {
      console.error(err);
      dismissBootSplash('连接初始化完成');
    }
  }

  function computeSelectedTaskSig(t) {
    if (!t) return '';
    const cmtSig = (t.comments || []).map(c => `${c.id}:${(c.content || '').length}:${(c.content || '').slice(-16)}`).join('|');
    const stSig = (ui.snap?.stations || []).map(s => `${s.id}:${s.ready ? 1 : 0}:${s.ver || ''}`).join(',');
    const attSig = (t.attachments || []).map(a => `${a.id}:${a.delivered ? 1 : 0}`).join(',');
    const fileSig = (t.files || []).map(f => `${f.name}:${f.add || ''}:${f.del || ''}`).join('|');
    const lastStep = t.steps?.length ? t.steps[t.steps.length - 1] : null;
    return JSON.stringify([
      t.id, t.st, t.title, t.description, t.priority, t.due, t.startAt, t.progress,
      t.sourceStatus, t.sourceAssignee, t.sourceRequester, t.sourceChannel, t.sourceCreatedAt,
      t.sourceChanged ? 1 : 0, t.sourceUpdateMsg || '',
      t.extraNotes, t.phase, t.stalled, t.writebackStatus, t.writebackError || '', t.lastError || '',
      t.bay || '', t.bayName || '', t.sessionId || '', t.detachable ? 1 : 0,
      t.workspacePath || '', t.repo || '', t.branchName || '',
      t.mode || '', t.model || '', t.effort || '', t.sandbox || '',
      t.summary, t.verifyResult, fileSig,
      cmtSig, t.sourceMedia?.length || 0, attSig, stSig,
      t.steps?.length || 0, lastStep ? `${lastStep.id || ''}:${lastStep.ts || ''}:${lastStep.title || ''}` : '',
      t.activeCheckpoint?.id || '', t.tags?.join(',') || ''
    ]);
  }

  // Extensible Multi-Panel Registry (Built-in Core Panels + Future Plugin Panels)
  const CORE_PANEL_IDS = new Set(['tasks', 'matrix', 'dashboard']);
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
        const cnt = (snap?.tasks || []).filter(t => t.st === 'running').length;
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
    if (ui.dockPreviewOpen) closeDockOverlay();
    saveDrafts();
    closeSidebarPopovers();
    ui.activePanel = panel.id;
    ui.canvasMode = panel.canvasMode || panel.id;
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
    renderNavRail();

    const curPanel = getActivePanel();
    const wsEl = $('#workspace');
    if (wsEl) wsEl.classList.toggle('no-task-sidebar', !curPanel.hasTaskSidebar);

    const readyCnt = (stations || []).filter(s => s.ready).length;
    $('#dockReadyTxt').innerHTML = `<i class="s-dot ${readyCnt ? 'ok' : 'warn'}" style="margin-right:6px"></i>${readyCnt}/${(stations||[]).length} 个工位在线 · 拖起或点选派发`;

    // Bottom status bar source health (click any source indicator to jump directly to its Settings tab!)
    $('#sbSourceStatus').innerHTML = (sources || []).map(src => {
      const dot = src.ready ? 'ok' : 'err';
      const ts = src.lastSuccessAt ? ` · 最近成功 ${new Date(src.lastSuccessAt).toTimeString().slice(0, 8)}` : '';
      const title = (src.detail || src.reason || '') + ts + '（点击打开配置）';
      const tab = src.id === 'dida365' ? 'dida' : src.id === 'yunxiao' ? 'yunxiao' : 'dingtalk';
      return `<button class="st-btn" data-open-stab="${tab}" title="${esc(title)}" style="display:inline-flex;align-items:center;gap:5px"><i class="s-dot ${dot}"></i>${esc(src.name)}</button>`;
    }).join('');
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
      renderSidebar();
    }

    if (curPanel.id === 'matrix') {
      ui.lastFocusSig = '';
      renderMatrix();
    } else if (curPanel.id === 'tasks') {
      clearMatrixConnectors();
      const cur = (ui.snap.tasks || []).find(x => x.id === ui.selectedId);
      const nextFocusSig = `${ui.canvasMode}|${ui.rawView}|${computeSelectedTaskSig(cur)}`;
      if (!isIncrementalRefresh || (nextFocusSig !== ui.lastFocusSig && !isInlineTextEditing())) {
        ui.lastFocusSig = nextFocusSig;
        renderFocus();
      }
    } else if (curPanel.id === 'dashboard') {
      clearMatrixConnectors();
      ui.lastFocusSig = '';
      if (!isIncrementalRefresh || !$('#dashWrap')) {
        renderDashboard();
      }
      if (isIncrementalRefresh && Date.now() - ui.dashLastFetchedAt > 1500) {
        loadDashboardStats(true);
      }
    } else {
      clearMatrixConnectors();
      ui.lastFocusSig = '';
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
  }

  function parseTaskTimeMs(str, fallbackIso) {
    const s = String(str || '').trim();
    const now = new Date();
    const dayMs = 86400000;
    if (s) {
      const mRel = s.match(/^(今日|今天|明日|明天|昨日|昨天)(?:\s*(\d{1,2}):(\d{2}))?/);
      if (mRel) {
        const d = new Date(now.getFullYear(), now.getMonth(), now.getDate(), Number(mRel[2] || 9), Number(mRel[3] || 0), 0, 0);
        if (mRel[1] === '明日' || mRel[1] === '明天') d.setTime(d.getTime() + dayMs);
        else if (mRel[1] === '昨日' || mRel[1] === '昨天') d.setTime(d.getTime() - dayMs);
        return d.getTime();
      }
      const mFull = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2}))?/);
      if (mFull) {
        return new Date(Number(mFull[1]), Number(mFull[2]) - 1, Number(mFull[3]), Number(mFull[4] || 0), Number(mFull[5] || 0), 0, 0).getTime();
      }
      const mShort = s.match(/^(\d{1,2})-(\d{1,2})(?:\s*(\d{1,2}):(\d{2}))?/);
      if (mShort) {
        let yr = now.getFullYear();
        const cand = new Date(yr, Number(mShort[1]) - 1, Number(mShort[2]), Number(mShort[3] || 0), Number(mShort[4] || 0), 0, 0);
        if (fallbackIso) {
          const fb = Date.parse(fallbackIso);
          if (!Number.isNaN(fb)) {
            const fbY = new Date(fb).getFullYear();
            if (Math.abs(fbY - yr) <= 1 && Math.abs(cand.getTime() - fb) > 180 * dayMs) {
              cand.setFullYear(fbY);
            }
          }
        } else if (cand.getTime() - now.getTime() > dayMs) {
          // Cross-year short timestamp (e.g. viewing Dec comment in Jan) belongs to previous year
          cand.setFullYear(yr - 1);
        }
        return cand.getTime();
      }
      const parsed = Date.parse(s);
      if (!Number.isNaN(parsed)) return parsed;
    }
    if (fallbackIso) {
      const fb = Date.parse(fallbackIso);
      if (!Number.isNaN(fb)) return fb;
    }
    return 0;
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

    const activeCnt = [ui.timeFilter !== 'all', ui.prioFilter !== 'all', ui.reqFilter !== 'all', ui.catFilter !== 'all'].filter(Boolean).length;
    const badge = $('#sbFilterBadge');
    const toggleBtn = $('#btnSbFilterToggle');
    if (badge) { badge.textContent = String(activeCnt); badge.style.display = activeCnt > 0 ? 'inline-flex' : 'none'; }
    if (toggleBtn) toggleBtn.classList.toggle('active', ui.filterPanelOpen || activeCnt > 0);
    if ($('#sbFilterPanel')) $('#sbFilterPanel').classList.toggle('open', ui.filterPanelOpen);
  }

  function matchSidebarFilter(t) {
    if (ui.srcFilter !== 'all' && t.source !== ui.srcFilter) return false;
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

  function sortSidebarTasks(list) {
    const dir = ui.sortDir === 'asc' ? 1 : -1;
    return [...list].sort((a, b) => {
      if (ui.sortBy === 'priority') {
        const diff = (a.priority || 0) - (b.priority || 0);
        if (diff !== 0) return diff * dir;
        return (taskCreatedMs(b) - taskCreatedMs(a));
      }
      if (ui.sortBy === 'time_created') {
        const ta = taskCreatedMs(a), tb = taskCreatedMs(b);
        if (ta !== tb) return (ta - tb) * dir;
        return (b.priority || 0) - (a.priority || 0);
      }
      if (ui.sortBy === 'time_due') {
        const da = taskDueMs(a), db = taskDueMs(b);
        if (da && !db) return -1;
        if (!da && db) return 1;
        if (da !== db) return (da - db) * dir;
        return (b.priority || 0) - (a.priority || 0);
      }
      if (ui.sortBy === 'requester') {
        const ra = String(a.sourceRequester || 'zzz').trim();
        const rb = String(b.sourceRequester || 'zzz').trim();
        if (ra === 'zzz' && rb !== 'zzz') return 1;
        if (rb === 'zzz' && ra !== 'zzz') return -1;
        const cmp = ra.localeCompare(rb, 'zh-CN');
        if (cmp !== 0) return cmp * dir;
        return taskCreatedMs(b) - taskCreatedMs(a);
      }
      if (ui.sortBy === 'title') {
        return String(a.title || '').localeCompare(String(b.title || ''), 'zh-CN') * dir;
      }
      const pDiff = (a.priority || 0) - (b.priority || 0);
      if (pDiff !== 0) return pDiff * dir;
      const da = taskDueMs(a), db = taskDueMs(b);
      if (da && !db) return -1;
      if (!da && db) return 1;
      if (da !== db) return (da - db) * (dir === -1 ? 1 : -1);
      return (taskCreatedMs(a) - taskCreatedMs(b)) * dir;
    });
  }

  function sidebarTaskDigest(t) {
    const lastStep = t.steps?.length ? t.steps[t.steps.length - 1].title : '';
    return [
      t.id, t.st, t.title, t.source, t.srcLbl, t.sourceRequester, t.sourceChannel,
      t.sourceProject, t.sourceCategory, t.dingTalkCat, t.priority, t.due, t.sourceCreatedAt,
      t.bayName, t.phase, t.stalled ? 1 : 0, t.writebackStatus, t.queueOrder,
      t.steps?.length || 0, lastStep
    ].join('\u001f');
  }

  function renderSidebar() {
    const tasks = ui.snap.tasks || [];
    renderSidebarSourcePills();
    syncSidebarFilterOptions(tasks);

    const attn    = sortSidebarTasks(tasks.filter(t => (t.st === 'needs_me' || t.st === 'paused' || t.st === 'review') && matchSidebarFilter(t)));
    const active  = tasks.filter(t => (t.st === 'running' || t.st === 'queued') && matchSidebarFilter(t));
    const inbox   = sortSidebarTasks(tasks.filter(t => t.st === 'inbox' && matchSidebarFilter(t)));
    const history = sortSidebarTasks(tasks.filter(t => (t.st === 'done' || t.st === 'failed' || t.st === 'cancelled') && matchSidebarFilter(t)));

    // Fingerprint guard: if periodic sync returned identical visible sidebar data & UI state, skip ALL DOM mutations!
    const uiStatePart = [
      ui.selectedId, ui.canvasMode, ui.srcFilter, ui.catFilter, ui.timeFilter,
      ui.prioFilter, ui.reqFilter, ui.sortBy, ui.sortDir, ui.searchQuery,
      ui.showHistory ? 1 : 0, ui.batchChecked.join(',')
    ].join('|');
    const corePart = uiStatePart + '||' + [
      attn.map(sidebarTaskDigest).join('\n'),
      active.map(sidebarTaskDigest).join('\n'),
      history.map(sidebarTaskDigest).join('\n'),
      `dws:${ui.snap.settings?.dingTalkMode || 'native_dws'}:${ui.snap.dwsStatus?.ready ? 1 : 0}:${ui.snap.dwsStatus?.path ? 1 : 0}:${ui.dwsOnboardDismissed ? 1 : 0}`
    ].join('##');
    const fullSig = corePart + '##' + inbox.map(sidebarTaskDigest).join('\n');
    if (fullSig === ui.lastSidebarSig) return;

    const nonArchTotal = tasks.filter(t => t.st !== 'archived').length;
    const totalMatched = attn.length + active.length + inbox.length + history.length;
    const sumEl = $('#sbFilterSummary');
    if (sumEl) {
      sumEl.textContent = totalMatched === nonArchTotal
        ? `共 ${nonArchTotal} 条任务`
        : `已筛出 ${totalMatched} / ${nonArchTotal} 条任务`;
    }

    const rowHTML = (t, animDelayMs) => {
      const sel = t.id === ui.selectedId && ui.canvasMode === 'focus' ? 'selected' : '';
      const chkIdx = ui.batchChecked.indexOf(t.id);
      const checked = chkIdx !== -1;
      const dotCls = t.st === 'needs_me' ? 'warn pulse' : t.st === 'paused' ? 'warn' : t.st === 'review' ? 'ok' : t.st === 'running' ? (t.stalled ? 'warn pulse' : 'run pulse') : t.st === 'failed' ? 'err' : 'muted';
      const rightTxt = t.st === 'needs_me' ? '卡点' : t.st === 'paused' ? '已暂停' : t.st === 'review' ? '待验收' : t.st === 'queued' ? '排队'
        : t.st === 'running' ? (t.stalled ? '停滞' : fmt(t.sec))
        : t.st === 'failed' ? '失败' : t.st === 'cancelled' ? '已取消' : t.st === 'done' ? (t.writebackStatus === 'failed' ? '回写失败' : '完成')
        : (t.due || t.sourceCreatedAt || '');
      const b = srcBadge(t);
      const subTxt = t.st === 'inbox' ? b.sub : `${t.bayName || b.sub} · ${t.steps?.length ? t.steps[t.steps.length - 1].title : (t.phase || ST_LBL[t.st] || t.st)}`;
      const isToday = t.st === 'inbox' && String(rightTxt).includes('今日');
      const lead = t.st === 'inbox'
        ? `<button class="chk-box ${checked ? 'on' : ''}" data-chk="${esc(t.id)}" title="勾选批量派发">${checked ? chkIdx + 1 : ''}</button>`
        : `<i class="s-dot ${dotCls}"></i>`;
      const queuedList = active.filter(x => x.st === 'queued');
      const qIdx = t.st === 'queued' ? queuedList.findIndex(x => x.id === t.id) : -1;
      const qControls = qIdx !== -1 && queuedList.length > 1
        ? `<span style="display:inline-flex;gap:2px;margin-left:4px"><button class="sb-mini-act" data-qup="${esc(t.id)}" ${qIdx === 0 ? 'disabled' : ''} title="排队前移" style="padding:0 3px">↑</button><button class="sb-mini-act" data-qdn="${esc(t.id)}" ${qIdx === queuedList.length - 1 ? 'disabled' : ''} title="排队后移" style="padding:0 3px">↓</button></span>`
        : '';
      const prioDot = t.priority >= 4
        ? `<i class="ri-prio-dot p-hi" title="高优先级"></i>`
        : t.priority >= 2
          ? `<i class="ri-prio-dot p-md" title="中优先级"></i>`
          : t.priority === 1
            ? `<i class="ri-prio-dot p-lo" title="低优先级"></i>`
            : '';
      const isUrgentCp = t.st === 'needs_me';
      const isFresh = ui.freshIds.has(t.id);
      const delayStyle = isFresh && animDelayMs ? ` style="animation-delay:${animDelayMs}ms"` : '';
      return `
        <div class="row-item ${sel} ${checked ? 'is-checked' : ''} ${isUrgentCp ? 'is-urgent-cp' : ''} ${isFresh ? 'is-fresh' : ''}"${delayStyle} ${t.st === 'inbox' ? `data-drag="${esc(t.id)}"` : ''} data-select="${esc(t.id)}">
          <div class="ri-top">
            <div class="ri-left">${lead}<span class="ri-title" title="${esc(t.title)}">${esc(t.title)}</span></div>
          </div>
          <div class="ri-meta">
            <span class="ri-meta-l">${prioDot}<span class="ri-src-pill ${b.cls}">${b.tag}</span><span class="ri-sub" data-sub="${esc(t.id)}">${esc(subTxt)}</span></span>
            ${rightTxt ? `<span class="ri-time ${isToday ? 'is-today' : ''}" ${t.st === 'running' ? `data-tm="${esc(t.id)}"` : ''} style="${t.st === 'needs_me' || t.stalled ? 'color:var(--warn)' : t.st === 'review' ? 'color:var(--ok)' : (t.st === 'failed' || t.writebackStatus === 'failed') ? 'color:var(--danger)' : ''}">${esc(rightTxt)}${qControls}</span>` : ''}
          </div>
        </div>`;
    };

    // Surgical fly-in insertion: when ONLY new inbox tasks arrived (existing rows unchanged), insert ONLY the new nodes with FLIP slide + fly-in!
    const inboxGroup = $('#sbInboxGroup');
    const prevIds = ui.lastSidebarInboxIds || [];
    const prevSet = new Set(prevIds);
    const nextIds = inbox.map(t => t.id);
    const addedTasks = inbox.filter(t => !prevSet.has(t.id));
    const existingPreserved = prevIds.length > 0 && addedTasks.length > 0
      && nextIds.length === prevIds.length + addedTasks.length
      && prevIds.every(id => nextIds.includes(id));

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
        inbox.forEach((t, idx) => {
          if (prevSet.has(t.id)) return;
          ui.freshIds.add(t.id);
          const tmp = document.createElement('div');
          tmp.innerHTML = rowHTML(t, stagger * 70).trim();
          const node = tmp.firstElementChild;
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

        // Smooth FLIP slide-down for existing sibling cards shifted downward
        existingRows.forEach(el => {
          const oldTop = beforeRects.get(el);
          const newTop = el.getBoundingClientRect().top;
          const dy = oldTop - newTop;
          if (Math.abs(dy) > 1) {
            el.style.transition = 'none';
            el.style.transform = `translateY(${dy}px)`;
            requestAnimationFrame(() => {
              el.style.transition = 'transform 0.34s cubic-bezier(0.22, 1, 0.36, 1)';
              el.style.transform = '';
              setTimeout(() => { el.style.transition = ''; }, 360);
            });
          }
        });

        ui.lastSidebarSig = fullSig;
        ui.lastSidebarCoreSig = corePart;
        ui.lastSidebarInboxIds = nextIds;
        if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
        return;
      }
    }

    ui.lastSidebarSig = fullSig;
    ui.lastSidebarCoreSig = corePart;
    ui.lastSidebarInboxIds = nextIds;

    const allChecked = inbox.length > 0 && inbox.every(t => ui.batchChecked.includes(t.id));
    $('#sbScroll').classList.toggle('has-batch', ui.batchChecked.length > 0);
    const dwsSt = ui.snap?.dwsStatus || null;
    const needDwsSetup = (ui.snap?.settings?.dingTalkMode || 'native_dws') === 'native_dws' && dwsSt && !dwsSt.ready && !ui.dwsOnboardDismissed;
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
    let freshStagger = 0;
    $('#sbScroll').innerHTML = `
      ${dwsBannerHTML}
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
            <button class="sb-mini-act" id="btnToggleHistory">${ui.showHistory ? '收起' : '展开'}</button>
          </div>
          ${ui.showHistory ? history.map(t => rowHTML(t, 0)).join('') : ''}
        </div>` : ''}`;

    const host = $('#batchPillHost');
    if (ui.batchChecked.length >= 2) {
      host.innerHTML = `
        <div class="batch-drag-bar" data-drag-batch="1" title="按住向右拖起，进入工位坞并补充说明">
          <strong><span class="batch-cnt">${ui.batchChecked.length}</span><span>拖起派发至工位</span></strong>
          <div style="display:flex;gap:4px">
            <button class="btn primary" id="btnOpenBatchNow" style="height:22px;padding:0 8px;font-size:11px">派发</button>
            <button class="icon-btn" id="btnClearBatch" style="width:22px;height:22px;font-size:11px">✕</button>
          </div>
        </div>`;
    } else {
      host.innerHTML = '';
    }
    if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
  }

  function renderOneStepHTML(s, isLiveCur) {
    const liveCur = isLiveCur ? '<span class="blink-cur"></span>' : '';
    let body = '';
    if (s.kind === 'THINK') body = `<div class="step-think">${esc(s.title)}${liveCur}</div>`;
    else if (s.kind === 'USER') body = `<div class="step-user">${esc(s.title)}</div>`;
    else if (s.kind === 'OUT') body = `<div class="step-out">${renderMarkdown(s.title)}${liveCur}</div>`;
    else if (s.kind === 'SYSTEM') body = `<div class="step-sys">${esc(s.title)}</div>`;
    else {
      const diff = s.diff ? `<div class="step-diff">${s.diff.split('\n').map(l => l.startsWith('+') ? `<span class="d-add">${esc(l)}</span>` : l.startsWith('-') ? `<span class="d-del">${esc(l)}</span>` : esc(l)).join('\n')}</div>` : '';
      body = `<div class="step-tool"><div class="step-tool-hd"><span class="step-k">${esc(s.kind)}</span><span>${esc(s.title)}${liveCur}</span></div>${diff}</div>`;
    }
    return `<div class="step-row"><span class="step-ts">${esc(s.ts)}</span><div>${body}</div></div>`;
  }

  function renderStepsHTML(t) {
    const steps = t.steps || [];
    if (!steps.length) return `<div style="font-size:12px;color:var(--text-3)">等待智能体输出首条进展...</div>`;
    if (ui.rawView) {
      return `<div class="raw-log">${esc(steps.map(s => `[${s.ts}] [${s.kind}] ${s.title}${s.raw ? '\n' + s.raw : ''}`).join('\n'))}${t.st === 'running' ? ' ▍' : ''}</div>`;
    }
    return steps.map((s, idx) => renderOneStepHTML(s, idx === steps.length - 1 && t.st === 'running')).join('');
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
    if (ui.mediaPreviewCache[key] || ui.mediaPreviewPending.has(key)) return;
    ui.mediaPreviewPending.add(key);
    callBackend('previewSourceMedia', { taskId, mediaId: media.id, thumb: true })
      .then(res => {
        ui.mediaPreviewPending.delete(key);
        if (res?.dataUrl) {
          cacheMediaPreview(key, res);
          const img = document.querySelector(`img[data-sm-thumb="${CSS.escape(key)}"]`);
          if (img) {
            img.src = res.dataUrl;
            img.style.display = 'block';
            const ph = img.parentElement?.querySelector('.media-img-ph');
            if (ph) ph.style.display = 'none';
          }
        }
      })
      .catch(() => {
        ui.mediaPreviewPending.delete(key);
        const img = document.querySelector(`img[data-sm-thumb="${CSS.escape(key)}"]`);
        const ph = img?.parentElement?.querySelector('.media-img-ph span');
        if (ph) ph.textContent = '点击重试加载';
      });
  }

  function renderSourceMediaSection(t) {
    // Only show standalone attachments (never duplicate images already rendered inline in description/comments!)
    const list = taskSourceMediaList(t).filter(m => !m.inline);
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

  function taskCommentsList(t) {
    const meta = ui.taskMetaCache[t.id];
    const raw = (meta && Array.isArray(meta.comments)) ? meta.comments : (t.comments || []);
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
        const url = node.getAttribute('data-open-inline-url') || node.getAttribute('data-lb-src') || img?.getAttribute('data-inline-img') || img?.getAttribute('src') || '';
        const alt = node.getAttribute('data-inline-alt') || node.getAttribute('data-lb-title') || img?.getAttribute('alt') || '图片';
        return url ? `![${alt}](${url})` : '';
      }
      if (node.classList?.contains('md-img-loading') || node.classList?.contains('md-img-cap')) return '';
      if (tag === 'br') return '\n';
      if (tag === 'hr') return '\n---\n';
      if (tag === 'img') {
        const alt = node.getAttribute('alt') || '图片';
        const src = node.getAttribute('data-inline-img') || node.getAttribute('src') || '';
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
      if (tag === 'h1' || tag === 'h2' || tag === 'h3' || tag === 'h4') {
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
                            : `<div class="md-wysiwyg is-edit${ui.editingComment.content.trim() ? '' : ' is-empty'}" id="cmtEditWysiwyg" contenteditable="true" data-placeholder="输入评论内容...">${ui.editingComment.content.trim() ? renderMarkdown(ui.editingComment.content) : ''}</div>`}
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
                      </div>` : `<div class="comment-body">${renderMarkdown(c.content)}</div>`}
                  </div>`;
              }).join('')
            : `<div style="font-size:11.5px;color:var(--text-3);padding:4px 2px">${loading ? '正在拉取原平台评论历史...' : '暂无评论或备注记录，可直接在下方添加。'}</div>`}
        </div>
        <div class="comment-composer-wrap">
          <div id="cmtMentionMenu" class="mention-popover" role="listbox" aria-label="选择要提及的成员"></div>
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
                : `<div class="md-wysiwyg${draft.trim() ? '' : ' is-empty'}" id="taskCommentWysiwyg" contenteditable="true" data-placeholder="${esc(mainPh)}">${draft.trim() ? renderMarkdown(draft) : ''}</div>`}
              <button class="btn primary" data-add-comment="${esc(t.id)}" style="height:32px;flex-shrink:0">${replyCtx ? '发送回复' : '发表评论'}</button>
            </div>
          </div>
        </div>
      </div>`;
  }

  // @Mention autocomplete state & controller for Yunxiao comments
  const mentionState = { open: false, taskId: '', start: -1, end: -1, query: '', items: [], activeIdx: 0 };
  const MENTION_COLORS = ['#3b82f6', '#8b5cf6', '#06b6d4', '#10b981', '#f59e0b', '#ec4899', '#6366f1'];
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
  function closeMentionMenu() {
    mentionState.open = false;
    mentionState.items = [];
    mentionState.activeIdx = 0;
    const menu = $('#cmtMentionMenu');
    if (menu) { menu.classList.remove('open'); menu.innerHTML = ''; }
  }
  function renderMentionPopover() {
    const menu = $('#cmtMentionMenu');
    if (!menu || !mentionState.open) return;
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
          const activeId = document.activeElement?.id || '';
          const editingActive = isInlineTextEditing() || activeId === 'taskCommentInput' || activeId === 'taskCommentWysiwyg' || activeId === 'cmtEditInput' || activeId === 'cmtEditWysiwyg' || activeId === 'steerInput' || activeId === 'cpAnswerInput' || activeId === 'wbEditInput' || activeId === 'rwFeedbackInput' || activeId === 'liveModel' || activeId === 'liveEffort' || activeId === 'liveMode' || activeId === 'liveSandbox';
          if (ui.selectedId === taskId && ui.canvasMode === 'focus' && !editingActive) {
            saveDrafts();
            renderFocus();
          }
        }
      })
      .catch(() => { if (ui.metaSeq[taskId] === seq) ui.taskMetaLoading.delete(taskId); });
  }

  function renderStagedChips(list, scope) {
    if (!list || !list.length) return '';
    return `<div class="staged-strip">${list.map((it, idx) => `
      <div class="staged-chip">
        ${it.previewUrl ? `<img class="staged-thumb" src="${it.previewUrl}" data-lb-src="${it.previewUrl}" data-lb-title="${esc(it.name)}" alt="${esc(it.name)}" />` : ICONS.clip}
        <span class="staged-name" title="${esc(it.name)}">${esc(it.name)}</span>
        <button class="staged-rm" data-rm-staged="${scope}" data-rm-idx="${idx}" title="移除">✕</button>
      </div>`).join('')}</div>`;
  }

  function renderAttachmentsList(t) {
    const atts = t.attachments || [];
    if (!atts.length) return `<div style="font-size:11.5px;color:var(--text-3)">暂未附加文件（支持 Ctrl+V 贴截图或拖入文件）</div>`;
    return atts.map(a => {
      const isImg = isImageAttachment(a);
      const label = isImg
        ? `<button class="att-thumb-btn" data-preview-att="${esc(a.id)}" data-preview-task="${esc(t.id)}" data-preview-path="${esc(a.storedPath || '')}" title="点击预览截图">${ICONS.image}${esc(a.name)}</button>`
        : `<button class="att-thumb-btn" data-open-local-file="${esc(a.storedPath || '')}" title="使用本地默认工具打开">${ICONS.clip}${esc(a.name)}</button>`;
      return `<div class="file-row" title="${esc(a.storedPath)}">${label}<span style="display:inline-flex;gap:6px;align-items:center"><button class="sb-mini-act" data-open-local-file="${esc(a.storedPath || '')}" style="padding:0 5px">打开</button><span>${a.delivered ? '已交付' : '待交付'}</span></span></div>`;
    }).join('');
  }

  function renderFocus() {
    const tasks = ui.snap.tasks || [];
    const t = tasks.find(x => x.id === ui.selectedId);
    if (!t) {
      $('#mainStage').innerHTML = `<div style="margin:auto;text-align:center;color:var(--text-3);display:flex;flex-direction:column;gap:10px;align-items:center">
        <div>当前没有选中的任务</div>
        <div style="display:flex;gap:8px"><button class="btn" id="btnEmptySync">同步来源</button><button class="btn primary" id="btnEmptyNew">新建本地临时任务</button></div>
      </div>`;
      return;
    }

    ensureTaskMeta(t.id, false);
    const isDt = t.source === 'dingtalk_dida';
    const canClose = t.st !== 'done' && t.st !== 'archived' && t.st !== 'cancelled';

    if (t.st === 'inbox') {
      const stations = ui.snap.stations || [];
      const quickBaysHtml = stations.map((s, idx) => `
        <button class="qbay-card" data-quick-bay="${esc(s.id)}" ${s.ready ? '' : 'disabled'} title="${esc(s.ready ? `选择 ${s.name} 进入补充信息并派发` : (s.reason || '工位未就绪'))}">
          <div class="qbay-top"><span>0${idx + 1} · ${esc(s.ver || '离线')}</span><i class="s-dot ${s.ready ? 'ok' : 'err'}"></i></div>
          <div class="qbay-name">${esc(s.name)}</div>
          <div class="qbay-desc">${esc(s.ready ? (s.capabilityNote || s.role || '本地引擎就绪') : (s.reason || '未检测到安装'))}</div>
          <div class="qbay-cta">${s.ready ? '补充信息并派发 →' : '不可用'}</div>
        </button>`).join('');
      const provSkip = new Set(['来源群聊', '提出人', '提出时间', '来源项目', '来源清单', '处理人', '创建人', '创建时间']);
      const bodyFields = (t.fields || []).filter(f => !provSkip.has(f.k));
      const displayFields = bodyFields.length ? bodyFields : [{ k: '描述', v: t.description || '无额外描述' }];
      $('#mainStage').innerHTML = `
        <div class="session-bar">
          <div class="sb-title-wrap">
            <span class="sb-tag">${esc(t.srcLbl)}</span>
            <span class="sb-title is-editable" data-inline-edit="title" data-inline-task="${esc(t.id)}" title="${esc(t.title)}（双击直接修改标题）">${esc(t.title)}</span>
          </div>
          <div class="sb-actions">
            <button class="btn" data-dt-reply="${esc(t.id)}" title="通过钉钉回复并支持 AI 多风格润色">${ICONS.reply}${isDt ? '回复钉钉' : '钉钉回复'}</button>
            <button class="btn" data-open-close-task="${esc(t.id)}">${ICONS.check}关闭</button>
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
                      return `<div class="kv-tr"><dt>${esc(f.k)}</dt><dd${isDesc ? ` class="kv-inline-dd" data-inline-edit="description" data-inline-task="${esc(t.id)}" title="双击直接编辑描述"` : ''}>${renderMarkdown(f.v)}</dd></div>`;
                    }).join('')}
                    ${t.latestProgress ? `<div class="kv-tr"><dt>最新进展</dt><dd>${renderMarkdown(t.latestProgress)}</dd></div>` : ''}
                    <div class="kv-tr"><dt>本地备注</dt><dd class="kv-inline-dd ${t.extraNotes ? '' : 'is-empty-hint'}" data-inline-edit="extraNotes" data-inline-task="${esc(t.id)}" title="双击直接编辑本地备注">${t.extraNotes ? renderMarkdown(t.extraNotes) : '双击添加本地备注…'}</dd></div>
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
              <div class="quick-bays">${quickBaysHtml}</div>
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
      hydrateInlineImages();
      return;
    }

    const tagCls = t.st === 'needs_me' || t.st === 'paused' || t.stalled ? 'warn' : t.st === 'review' || t.st === 'done' ? 'ok' : t.st === 'failed' ? 'err' : '';
    const sourceBanner = t.sourceChanged ? `
      <div class="banner-strip">
        <span><i class="s-dot warn" style="margin-right:6px"></i>${esc(t.sourceUpdateMsg || '来源侧有新进展')}</span>
        <button class="btn" data-sync-upd="${esc(t.id)}" style="height:23px;font-size:11px">一键同步增量给智能体</button>
      </div>` : '';

    const isDesktopBay = t.bay === 'orca' || t.bay === 't3code';
    const isOrcaChatSession = t.bay === 'orca' && String(t.sessionId || '').startsWith('orca_session_id:');
    const desktopOpenLabel = t.bay === 'orca' ? '在 Orca 桌面端查看会话' : '在 T3 Code 桌面端打开';
    const desktopSyncBtn = isDesktopBay && t.sessionId ? `<button class="btn" data-sync-desktop="${esc(t.id)}" title="从桌面端拉取最新回复、文件改动或继续追踪新对话">同步桌面端</button>` : '';
    const desktopOpenBtn = isDesktopBay ? `<button class="btn primary" data-open-desktop="${esc(t.id)}" title="直接在桌面客户端中打开并继续对话">${ICONS.ext}${desktopOpenLabel}</button>` : '';

    let callout = '';
    if (t.st === 'needs_me' || t.st === 'paused') {
      const cp = t.activeCheckpoint;
      const cpDraft = ui.drafts['cp:' + t.id] || '';
      const opts = cp?.options?.length ? cp.options : ['继续执行', '仅保留本地改动，不推送'];
      callout = `
        <div class="action-card warn">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
            <h4><i class="s-dot warn"></i>${t.st === 'paused' ? '超时已暂停（补答后自动重新排队恢复）' : esc(cp?.title || '智能体需要你拍板')}</h4>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${isDesktopBay ? `<button class="btn" data-open-desktop="${esc(t.id)}" style="height:26px;font-size:11.5px">${ICONS.ext}在桌面端处理</button>` : ''}
              ${isDesktopBay && t.sessionId ? `<button class="btn" data-sync-desktop="${esc(t.id)}" style="height:26px;font-size:11.5px">同步桌面端</button>` : ''}
              <button class="btn primary" data-open-cp-modal="${esc(t.id)}" style="height:26px;font-size:11.5px">打开居中决策弹窗（支持贴图/拖文件/多选）</button>
            </div>
          </div>
          <p>${parseCode(cp?.prompt || '请补充回复以继续推进当前任务。')}</p>
          ${cp?.command ? `<div class="step-diff" style="border-radius:6px;border:1px solid var(--line)">${esc(cp.command)}</div>` : ''}
          <div style="display:flex;gap:6px;flex-wrap:wrap">
            ${opts.map(opt => {
              const isRisk = cp?.highRisk && opt.includes('放行');
              const armed = isRisk && ui.pushArmedId === `${t.id}:${cp?.id || ''}:${opt}`;
              return `<button class="btn ${isRisk ? 'primary' : ''}" data-cp-opt="${esc(t.id)}" data-opt="${esc(opt)}" data-risk="${isRisk ? '1' : '0'}">${armed ? '再次点击确认放行' : esc(opt)}</button>`;
            }).join('')}
          </div>
          <div style="display:flex;gap:6px">
            <input id="cpAnswerInput" type="text" class="native-input" value="${esc(cpDraft)}" placeholder="或直接输入文字回复智能体..." />
            <button class="btn primary" data-cp-send="${esc(t.id)}">提交回复</button>
          </div>
        </div>`;
    } else if (t.st === 'review') {
      const wbDraft = ui.drafts['wb:' + t.id] ?? (t.wb || '');
      const rwDraft = ui.drafts['rw:' + t.id] || '';
      const canWB = t.source !== 'local' || (t.subtasks && t.subtasks.length > 0);
      const readyStations = (ui.snap.stations || []).filter(s => s.ready);
      callout = `
        <div class="action-card ok">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
            <h4><i class="s-dot ok"></i>执行完毕 · 人工验收与确认回写</h4>
            ${isDesktopBay ? `<div style="display:flex;gap:6px;flex-wrap:wrap">${t.sessionId ? `<button class="btn" data-sync-desktop="${esc(t.id)}" style="height:25px;font-size:11.5px">同步桌面端最新进展</button>` : ''}<button class="btn" data-open-desktop="${esc(t.id)}" style="height:25px;font-size:11.5px">${ICONS.ext}在桌面端继续聊</button></div>` : ''}
          </div>
          <p>${esc(t.summary || '智能体已报告完成，请核对改动和验证输出。')}</p>
          ${t.verifyResult ? `<div style="font-size:11.5px;color:var(--text-2)">验证结果：${esc(t.verifyResult)}</div>` : ''}
          ${canWB ? `
            <div style="display:flex;flex-direction:column;gap:4px">
              <label style="font-size:11px;color:var(--text-3)">回写内容预览（提交前可编辑，兼容滴答【完成】规范）</label>
              <textarea id="wbEditInput" class="native-ta" style="min-height:50px">${esc(wbDraft)}</textarea>
            </div>` : ''}
          <div style="display:flex;gap:7px;flex-wrap:wrap">
            ${canWB ? `<button class="btn primary" data-accept="${esc(t.id)}" data-wb="1">验收并回写来源</button>` : ''}
            <button class="btn ${!canWB ? 'primary' : ''}" data-accept="${esc(t.id)}" data-wb="0">仅本地完成</button>
            <button class="btn" data-dt-reply="${esc(t.id)}">${ICONS.reply}AI 润色并回复钉钉</button>
          </div>
          <div style="display:flex;gap:6px;padding-top:6px;border-top:1px solid var(--line);flex-wrap:wrap">
            <input id="rwFeedbackInput" type="text" class="native-input" style="flex:1;min-width:180px" value="${esc(rwDraft)}" placeholder="如需退回重做，填写修改意见..." />
            <select id="rwStationSel" class="native-sel" style="width:130px;height:28px;font-size:11.5px">
              <option value="">沿用当前工位</option>
              ${readyStations.map(s => `<option value="${esc(s.id)}">换 ${esc(s.name)}</option>`).join('')}
            </select>
            <button class="btn" data-rework="${esc(t.id)}">退回重做</button>
          </div>
        </div>`;
    } else if (t.st === 'done' && t.writebackStatus === 'failed') {
      const wbDraft = ui.drafts['wb:' + t.id] ?? (t.wb || '');
      callout = `
        <div class="action-card err">
          <h4><i class="s-dot err"></i>回写失败 · 请恢复网络后重试（已做幂等保护）</h4>
          <p>${esc(t.writebackError || '来源回写失败')}</p>
          <textarea id="wbEditInput" class="native-ta" style="min-height:48px">${esc(wbDraft)}</textarea>
          <div><button class="btn primary" data-retry-wb="${esc(t.id)}">重试回写</button></div>
        </div>`;
    } else if (t.st === 'failed' || t.st === 'cancelled') {
      callout = `
        <div class="action-card ${t.st === 'failed' ? 'err' : ''}">
          <h4>${t.st === 'failed' ? '任务异常中断' : '任务已人工中止'}</h4>
          <p>${esc(t.lastError || '工作目录与中间产物已保留，可重新派发、换工位重跑或归档。')}</p>
          <div style="display:flex;gap:7px">
            <button class="btn primary" data-redispatch="${esc(t.id)}">重新派发 / 换工位</button>
            <button class="btn" data-archive="${esc(t.id)}">归档</button>
          </div>
        </div>`;
    }

    const steerDraft = ui.drafts['steer:' + t.id] || '';
    const stagedList = ui.composerStaged[t.id] || [];
    const files = t.files || [];
    const atts = t.attachments || [];

    $('#mainStage').innerHTML = `
      <div class="session-bar">
        <div class="sb-title-wrap">
          <i class="s-dot ${t.st === 'needs_me' || t.stalled ? 'warn pulse' : t.st === 'review' ? 'ok' : t.st === 'running' ? 'run pulse' : 'muted'}"></i>
          <span class="sb-title is-editable" data-inline-edit="title" data-inline-task="${esc(t.id)}" title="${esc(t.title)}（双击直接修改标题）">${esc(t.title)}</span>
          <span class="sb-tag ${tagCls}">${esc(t.bayName || t.srcLbl)} · ${esc(t.stalled ? '疑似停滞 >10m' : (t.phase || ST_LBL[t.st] || t.st))}</span>
        </div>
        <div class="sb-actions">
          ${desktopOpenBtn}
          ${desktopSyncBtn}
          <button class="btn" data-dt-reply="${esc(t.id)}" title="通过钉钉回复消息（AI 润色）">${ICONS.reply}回复钉钉</button>
          ${canClose ? `<button class="btn" data-open-close-task="${esc(t.id)}">${ICONS.check}关闭</button>` : ''}
          <div class="seg-native">
            <button class="${!ui.rawView ? 'active' : ''}" data-rv="0">步骤流</button>
            <button class="${ui.rawView ? 'active' : ''}" data-rv="1">原文</button>
          </div>
          ${t.st === 'queued' ? `<button class="btn" data-withdraw="${esc(t.id)}">撤回</button>` : ''}
          ${t.st === 'running' || t.st === 'needs_me' || t.st === 'paused' ? `<button class="btn danger" data-abort="${esc(t.id)}">中止</button>` : ''}
          ${t.st === 'done' && (t.writebackStatus === 'none' || t.writebackStatus === 'succeeded') ? `<button class="btn" data-archive="${esc(t.id)}">归档</button>` : ''}
        </div>
      </div>
      ${sourceBanner}
      <div class="focus-grid">
        <div class="stream-col">
          <div class="stream-scroll" id="streamScroll">
            <div style="margin-bottom:10px">${renderProvenanceStrip(t)}</div>
            <div class="stream-inner" id="traceSpine">${renderStepsHTML(t)}</div>
            <div>${callout}</div>
            <div style="margin-top:14px">${renderSourceMediaSection(t)}</div>
            <div style="margin-top:14px">${renderCommentsSection(t)}</div>
          </div>
          ${t.st === 'running' || t.st === 'needs_me' || t.st === 'queued' || t.st === 'paused' ? (() => {
            const stInfo = (ui.snap.stations || []).find(x => x.id === t.bay) || {};
            const liveModels = stInfo.availableModels || [];
            const curMode = t.mode || 'autonomous_local';
            const canHot = t.st === 'running' && t.detachable && !!t.sessionId && (t.bay === 'claude' || t.bay === 'agy');
            const isDesktopActive = isDesktopBay && (t.st === 'running' || t.st === 'needs_me');
            const paramsBarHtml = isDesktopActive
              ? `<div class="live-params-bar" id="liveParamsBar">
                  <span class="live-param-lbl">运行参数</span>
                  <span class="sb-tag" style="font-family:var(--font-mono)">模型：${esc(t.model || '桌面端默认')}</span>
                  ${t.effort ? `<span class="sb-tag">推理：${esc(EFFORT_LBL[t.effort] || t.effort)}</span>` : ''}
                  <span style="font-size:11px;color:var(--text-3)">桌面端会话运行中 · 如需切换模型请直接在桌面端操作</span>
                  <button class="btn live-param-ctl" data-open-desktop="${esc(t.id)}" style="margin-left:auto">${ICONS.ext}在桌面端切换</button>
                </div>`
              : `<div class="live-params-bar" id="liveParamsBar">
                  <span class="live-param-lbl">运行参数</span>
                  <input class="native-input live-param-ctl" id="liveModel" list="liveModelList" value="${esc(t.model || '')}" placeholder="${t.bay === 't3code' ? '留空跟随 T3 默认' : '默认模型'}" style="width:150px;font-family:var(--font-mono)" title="修改模型（可直接输入或下拉选择）" />
                  <datalist id="liveModelList">${liveModels.map(m => `<option value="${esc(m)}"></option>`).join('')}</datalist>
                  <select class="native-sel live-param-ctl" id="liveEffort" style="width:92px" title="推理强度">
                    ${[['','推理:默认'],['low','推理:低'],['medium','推理:中'],['high','推理:高'],['xhigh','推理:极高'],['max','推理:最大']].map(([v,l]) => `<option value="${v}" ${(t.effort||'')===v?'selected':''}>${l}</option>`).join('')}
                  </select>
                  ${isDesktopBay ? `<span class="sb-tag" title="Orca / T3 Code 桌面端由原生应用管理审批与沙箱">桌面端原生审批</span>` : `
                  <select class="native-sel live-param-ctl" id="liveMode" style="width:128px" title="审批模式">
                    ${[['autonomous_local','自主执行(免审批)'],['editable','半自动(高危卡点)'],['readonly','只读规划']].map(([v,l]) => `<option value="${v}" ${curMode===v?'selected':''}>${l}</option>`).join('')}
                  </select>
                  <select class="native-sel live-param-ctl" id="liveSandbox" style="width:88px" title="终端沙箱">
                    ${[['','沙箱:默认'],['off','沙箱:关'],['on','沙箱:开']].map(([v,l]) => `<option value="${v}" ${(t.sandbox||'')===v?'selected':''}>${l}</option>`).join('')}
                  </select>`}
                  <button class="btn live-param-ctl" id="btnApplyRunCfg" data-apply-now="0" title="保存参数，下一轮对话或续跑生效">下轮生效</button>
                  ${canHot ? `<button class="btn primary live-param-ctl" id="btnHotApplyRunCfg" data-apply-now="1" title="保留会话上下文并立即按新参数重启当前轮次">立即热切</button>` : ''}
                </div>`;
            const composerHtml = t.st === 'paused' ? '' : isOrcaChatSession
              ? `<div class="banner-strip" style="margin-top:6px;border-radius:6px">
                  <span>该 Orca Chat 会话需在桌面端内继续对话（星舵仍会自动同步完成状态）。</span>
                  <button class="btn primary" data-open-desktop="${esc(t.id)}" style="height:24px;font-size:11px">${ICONS.ext}在 Orca 桌面端继续聊</button>
                </div>`
              : `${renderStagedChips(stagedList, 'composer')}
                <div class="composer-box">
                  <button class="icon-btn" data-pick-att="${esc(t.id)}" title="附加本地文件到只读隔离目录">${ICONS.clip}</button>
                  <button class="icon-btn" data-att-txt="${esc(t.id)}" title="粘贴文本片段或链接作为只读附件">${ICONS.edit}</button>
                  <input id="steerInput" type="text" value="${esc(steerDraft)}" placeholder="补充指令、Ctrl+V 直接粘贴截图、或拖入文件（Enter 发送给 ${esc(t.bayName || '智能体')}）..." />
                  <button class="btn primary" id="btnSteer" style="height:24px;padding:0 10px">发送${stagedList.length ? `（含 ${stagedList.length} 附件）` : ''}</button>
                </div>`;
            return `<div class="composer-bar" id="liveComposerBar" data-drop-scope="composer">${paramsBarHtml}${composerHtml}</div>`;
          })() : ''}
        </div>
        <aside class="inspector">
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
            ${isDesktopBay && t.st !== 'inbox' ? `<button class="btn primary" data-open-desktop="${esc(t.id)}" style="height:27px;font-size:11.5px;margin-top:4px;justify-content:center">${ICONS.ext}${desktopOpenLabel}</button>` : ''}
            ${isDesktopBay && t.sessionId ? `<button class="btn" data-sync-desktop="${esc(t.id)}" style="height:26px;font-size:11.5px;margin-top:4px;justify-content:center">同步桌面端最新进展</button>` : ''}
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
          </div>
        </aside>
      </div>`;

    const sc = $('#streamScroll');
    if (sc) {
      if (ui._lastStreamTaskId !== t.id || ui._wasStreamNearBottom !== false) {
        sc.scrollTop = sc.scrollHeight;
      } else if (typeof ui._lastStreamScrollTop === 'number') {
        sc.scrollTop = ui._lastStreamScrollTop;
      }
      ui._lastStreamTaskId = t.id;
      sc.onscroll = () => {
        ui._lastStreamScrollTop = sc.scrollTop;
        ui._wasStreamNearBottom = (sc.scrollHeight - sc.scrollTop - sc.clientHeight) < 48;
      };
    }
    hydrateInlineImages();
  }

  let matrixLinksRaf = 0;
  function clearMatrixConnectors() {
    const svg = $('#matrixLinksSvg');
    if (svg) svg.innerHTML = '';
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
      return;
    }
    const ws = svg.parentElement;
    if (!ws) return;
    const wsRect = ws.getBoundingClientRect();
    const sbEl = $('#sbScroll');
    const sbRect = sbEl ? sbEl.getBoundingClientRect() : null;
    const stageEl = $('#mainStage');
    const stageRect = stageEl ? stageEl.getBoundingClientRect() : null;
    const panes = [...document.querySelectorAll('#mainStage .m-pane[data-zoom]')];
    if (!panes.length) { svg.innerHTML = ''; return; }
    const allowSpark = document.documentElement.dataset.motion === 'full' && document.documentElement.dataset.winHidden !== 'true';

    const defs = [
      `<filter id="mlGlowFilter" x="-30%" y="-30%" width="160%" height="160%"><feGaussianBlur stdDeviation="3" result="blur"/><feMerge><feMergeNode in="blur"/><feMergeNode in="SourceGraphic"/></feMerge></filter>`
    ];
    const groups = [];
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

      // Clip left row against sidebar viewport & right pane against mainStage viewport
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

    svg.setAttribute('viewBox', `0 0 ${Math.round(wsRect.width)} ${Math.round(wsRect.height)}`);
    svg.innerHTML = `<defs>${defs.join('')}</defs>${groups.join('')}`;
    lastMatrixHotTid = '';
  }

  function renderMatrix() {
    const list = (ui.snap.tasks || []).filter(t => t.st === 'needs_me' || t.st === 'running' || t.st === 'review' || t.st === 'paused').slice(0, 4);
    if (!list.length) {
      $('#mainStage').innerHTML = `<div style="margin:auto;color:var(--text-3)">当前没有运行中或待处理任务</div>`;
      clearMatrixConnectors();
      return;
    }
    $('#mainStage').innerHTML = `
      <div class="matrix-wrap" id="matrixWrap">
        ${list.map(t => `
          <div class="m-pane" data-zoom="${esc(t.id)}" data-st="${esc(t.st)}">
            <div class="m-pane-hd">
              <div style="display:flex;align-items:center;gap:7px;min-width:0">
                <i class="s-dot ${t.st === 'needs_me' || t.stalled ? 'warn pulse' : t.st === 'paused' ? 'warn' : t.st === 'review' ? 'ok' : 'run pulse'}"></i>
                <strong style="font-size:12.5px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis">${esc(t.title)}</strong>
              </div>
              <div style="display:flex;align-items:center;gap:5px;flex-shrink:0">
                ${(t.bay === 'orca' || t.bay === 't3code') ? `<button class="sb-mini-act" data-open-desktop="${esc(t.id)}" title="在桌面端打开此会话">桌面端</button>` : ''}
                <span class="sb-tag">${esc(t.bayName || t.srcLbl)}</span>
              </div>
            </div>
            <div class="m-pane-body">
              ${(t.steps || []).slice(-6).map((s, i, a) => `<div><span style="color:var(--text-3)">[${esc(s.kind)}]</span> ${esc(s.title)}${i === a.length - 1 && t.st === 'running' ? '<span class="blink-cur"></span>' : ''}</div>`).join('')}
            </div>
            <div class="m-pane-ft"><span>${esc(t.repo || t.srcLbl)}</span><span>点击聚焦 →</span></div>
          </div>`).join('')}
      </div>`;
    $('#matrixWrap')?.addEventListener('scroll', scheduleMatrixLinks, { passive: true });
    scheduleMatrixLinks();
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
      const showLbl = idx === 0 || idx === n - 1 || idx % labelStep === 0;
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

  function renderDashboard() {
    const stage = $('#mainStage');
    if (!stage) return;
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
              ${it.summary ? `<span class="dash-feed-sum">${esc(it.summary)}</span>` : ''}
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
            <span>汇总任务吞吐、待办积压与智能体耗时 · 更新于 ${esc(stats.generatedAt || '')}</span>
          </div>
          <div class="dash-hd-r">
            <div class="seg-native" id="dashRangeSeg">
              ${[7, 14, 30].map(d => `<button type="button" class="${ui.dashDays === d ? 'active' : ''}" data-dash-days="${d}">近 ${d} 天</button>`).join('')}
            </div>
            <button type="button" class="btn" id="btnDashCopySummary" style="height:26px;font-size:11.5px">复制今日摘要</button>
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

  // Monochrome Architectural Hardware Line Diagrams for 4-Bay Workstation Dock
  function getRigSVG(id) {
    if (id === 'claude') return `<svg viewBox="0 0 220 92" fill="none"><line x1="20" y1="76" x2="200" y2="76" stroke="currentColor" stroke-opacity="0.22" stroke-width="1.2"/><rect x="42" y="18" width="96" height="48" rx="4" class="rig-fill"/><rect x="42" y="18" width="96" height="48" rx="4" class="rig-accent" stroke-width="1.3"/><path d="M84 66V75M72 75H108" stroke="currentColor" stroke-opacity="0.45" stroke-width="1.3"/><rect x="145" y="26" width="34" height="40" rx="4" class="rig-fill"/><rect x="145" y="26" width="34" height="40" rx="4" class="rig-accent" stroke-opacity="0.7" stroke-width="1.2"/><path d="M52 30H78M52 38H102M58 46H92M52 54H72" stroke="currentColor" stroke-opacity="0.6" stroke-width="2" stroke-linecap="round"/><rect x="78" y="51.5" width="5" height="5" fill="currentColor" fill-opacity="0.85"/></svg>`;
    if (id === 'orca') return `<svg viewBox="0 0 220 92" fill="none"><path d="M26 46H194" stroke="currentColor" stroke-opacity="0.25" stroke-width="1.2"/><path d="M52 46C70 46 76 26 96 26H188" class="rig-accent" stroke-width="1.3"/><path d="M52 46C70 46 76 66 96 66H182" class="rig-accent" stroke-opacity="0.7" stroke-width="1.3"/><rect x="116" y="16" width="58" height="19" rx="4" class="rig-fill"/><rect x="116" y="16" width="58" height="19" rx="4" class="rig-accent" stroke-width="1.2"/><rect x="124" y="37" width="60" height="19" rx="4" class="rig-fill"/><rect x="124" y="37" width="60" height="19" rx="4" class="rig-accent" stroke-width="1.3"/><rect x="116" y="58" width="58" height="19" rx="4" class="rig-fill"/><rect x="116" y="58" width="58" height="19" rx="4" class="rig-accent" stroke-opacity="0.7" stroke-width="1.2"/><path d="M30 52C36 37 48 25 60 25C56 35 60 40 72 46C63 52 50 54 38 54L30 52Z" class="rig-fill"/><path d="M30 52C36 37 48 25 60 25C56 35 60 40 72 46C63 52 50 54 38 54L30 52Z" class="rig-accent" stroke-width="1.4" stroke-linejoin="round"/></svg>`;
    if (id === 'agy') return `<svg viewBox="0 0 220 92" fill="none"><rect x="38" y="16" width="120" height="58" rx="5" class="rig-fill"/><rect x="38" y="16" width="120" height="58" rx="5" class="rig-accent" stroke-width="1.3"/><line x1="38" y1="28" x2="158" y2="28" stroke="currentColor" stroke-opacity="0.28" stroke-width="1"/><rect x="46" y="35" width="44" height="30" rx="3" stroke="currentColor" stroke-opacity="0.35" stroke-width="1.1"/><rect x="96" y="35" width="52" height="13" rx="3" stroke="currentColor" stroke-opacity="0.5" stroke-width="1.1"/><circle cx="122" cy="41.5" r="7" class="rig-accent" stroke-dasharray="2.5 2.5" stroke-width="1.2"/><circle cx="122" cy="41.5" r="2" fill="currentColor"/><rect x="166" y="26" width="20" height="38" rx="4" class="rig-accent" stroke-opacity="0.65" stroke-width="1.2"/></svg>`;
    return `<svg viewBox="0 0 220 92" fill="none"><rect x="34" y="16" width="152" height="40" rx="5" class="rig-fill"/><rect x="34" y="16" width="152" height="40" rx="5" class="rig-accent" stroke-width="1.3"/><path d="M44 38H74L82 24L92 48L102 31L110 38H142L149 28L156 44L163 38H176" class="rig-accent" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/><path d="M66 56V68M110 56V68M154 56V68" stroke="currentColor" stroke-opacity="0.35" stroke-width="1.2"/><rect x="46" y="67" width="40" height="12" rx="6" class="rig-accent" stroke-width="1.1"/><rect x="90" y="67" width="40" height="12" rx="6" class="rig-accent" stroke-width="1.1"/><rect x="134" y="67" width="40" height="12" rx="6" class="rig-accent" stroke-width="1.1"/></svg>`;
  }

  function openDockOverlay(dragIds, isPreview) {
    if (!ui.snap) return;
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

    const baysHtml = (ui.snap.stations || []).map((s, idx) => {
      const bayTasks = (ui.snap.tasks || []).filter(t => (t.st === 'running' || t.st === 'needs_me') && t.bay === s.id);
      const hasWarn = bayTasks.some(t => t.st === 'needs_me');
      const dotCls = !s.ready ? 'err' : hasWarn ? 'warn' : bayTasks.length ? 'run' : 'ok';
      const badgeTxt = !s.ready ? '未就绪' : hasWarn ? '卡点' : bayTasks.length ? `${bayTasks.length} 运行中` : '空闲';
      const curTask = bayTasks[0];
      const liveHtml = !s.ready
        ? `<div class="ws-live-box"><div class="ws-live-meta"><span style="color:var(--danger)">禁止投放</span></div><div class="ws-live-title" title="${esc(s.reason)}">${esc(s.reason || '未检测到该工位')}</div></div>`
        : curTask
          ? `<div class="ws-live-box"><div class="ws-live-meta"><span>${esc(curTask.phase || '执行中')}</span><span>${fmt(curTask.sec)}</span></div><div class="ws-live-title">${esc(curTask.title)}</div></div>`
          : `<div class="ws-live-box"><div class="ws-live-meta"><span>空闲待命</span><span style="color:var(--ok)">立即可用</span></div><div class="ws-live-title" style="color:var(--text-3)">${esc(s.capabilityNote || s.effectivePath || '就绪可派发')}</div></div>`;

      const dropZone = !s.ready
        ? `<div class="ws-drop-single" style="opacity:0.6">不可用 · 请在设置中重检</div>`
        : isMulti
          ? `<div class="ws-drop-dual">
               <div class="ws-hatch" data-pod-bay="${s.id}" data-hatch="merge"><strong><span>合并一次做完</span><em>占 1 槽</em></strong><small>同会话按序执行 · 共享上下文</small></div>
               <div class="ws-hatch" data-pod-bay="${s.id}" data-hatch="split"><strong><span>拆成独立任务</span><em>并行/排队</em></strong><small>独立工作区 · 超槽自动排队</small></div>
             </div>`
          : `<div class="ws-drop-single">${isPreview ? (previewBatch ? `点击批量派发 ${ui.batchChecked.length} 项 →` : selTask ? `点击派发当前待办 →` : '拖入待办至此工位') : `松手进入 ${esc(s.name)} 补充确认`}</div>`;

      const clickable = previewCanClick && s.ready;
      return `
        <div class="ws-bay ${s.ready ? '' : 'is-unready'} ${clickable ? 'is-clickable' : ''}" data-launch-pod="${s.id}" data-ready="${s.ready ? '1' : '0'}" ${clickable ? `data-dock-pick="${s.id}"` : ''} style="--stagger:${idx * 28}ms">
          <div class="ws-bay-top"><span>0${idx + 1}</span><span class="ws-bay-st"><i class="s-dot ${dotCls}"></i>${badgeTxt}</span></div>
          <div class="ws-rig">${getRigSVG(s.id)}</div>
          <div>
            <div class="ws-name-line"><strong>${esc(s.name)}</strong><span>${esc(s.ver || '-')}</span></div>
            <div class="ws-desc">${esc(s.role || '')}</div>
          </div>
          ${liveHtml}
          ${dropZone}
        </div>`;
    }).join('');

    const ov = $('#dockOverlay');
    ov.innerHTML = `
      <div class="dock-sheet">
        <div class="dock-hd">
          <div class="dock-hd-l"><i class="s-dot ${isPreview ? 'ok' : 'run pulse'}"></i><span>${esc(headTitle)}</span></div>
          <div class="dock-hd-r">
            <span id="dockLiveTarget" style="color:var(--accent);font-weight:600"></span>
            <span>全局槽位 ${ui.snap.usedSlots}/${ui.snap.maxSlots}</span>
            ${isPreview ? `<button class="icon-btn" id="btnCloseDockPreview">✕</button>` : ''}
          </div>
        </div>
        <div class="dock-grid">${baysHtml}</div>
        <div class="dock-ft">
          <span>选择或拖入任意就绪工位后不会直接开始，一律先弹出「派发前补充信息」确认</span>
          <span>${isPreview ? '点击空白处或按 Esc 关闭' : '松手在弹窗外或按 Esc 取消'}</span>
        </div>
      </div>`;
    ov.classList.add('open');
    ov.setAttribute('aria-hidden', 'false');
  }

  function closeDockOverlay() {
    ui.dockPreviewOpen = false;
    $('#dockOverlay').classList.remove('open');
    $('#dockOverlay').setAttribute('aria-hidden', 'true');
  }

  function applyStationDefaultsToDispatch(stationId, taskFallback) {
    const ov = (ui.snap?.settings?.stationOverrides || {})[stationId] || {};
    const st = (ui.snap?.stations || []).find(s => s.id === stationId) || {};
    const dl = $('#pfModelList');
    if (dl) dl.innerHTML = (st.availableModels || []).map(m => `<option value="${esc(m)}"></option>`).join('');
    const modeSel = $('#pfMode');
    if (modeSel) modeSel.value = taskFallback?.mode || ov.defaultMode || 'autonomous_local';
    const modelInp = $('#pfModel');
    if (modelInp) modelInp.value = taskFallback?.model || ov.defaultModel || '';
    const effortSel = $('#pfEffort');
    if (effortSel) effortSel.value = taskFallback?.effort || ov.defaultEffort || '';
    const sbSel = $('#pfSandbox');
    if (sbSel) sbSel.value = taskFallback?.sandbox || ov.defaultSandbox || '';
  }

  // Unified Dispatch Preflight Modal
  function openDispatchModal(ids, bayId, presetStrategy) {
    const uniq = [...new Set(ids || [])];
    const valid = uniq.filter(id => (ui.snap?.tasks || []).some(t => t.id === id && (t.st === 'inbox' || t.st === 'failed' || t.st === 'cancelled' || t.st === 'paused')));
    if (!valid.length) return;
    const firstTask = (ui.snap.tasks || []).find(t => t.id === valid[0]);
    const preferredBay = bayId || firstTask?.bay || 'claude';
    const readyStation = (ui.snap.stations || []).find(s => s.id === preferredBay && s.ready) || (ui.snap.stations || []).find(s => s.ready) || (ui.snap.stations || [])[0];
    ui.pfOrder = [...valid];
    ui.pfBay = readyStation ? readyStation.id : 'claude';
    if (presetStrategy === 'merge' || presetStrategy === 'split') ui.pfStrategy = presetStrategy;
    $('#pfNote').value = '';
    // Reset repo & runtime params on each fresh open so previous task's choices never leak across stations!
    const repoSel = $('#pfRepo');
    if (repoSel) repoSel.value = '';
    applyStationDefaultsToDispatch(ui.pfBay, firstTask?.bay === ui.pfBay ? firstTask : null);
    renderDispatchModal(firstTask?.repoPath || '');
    $('#dispatchModal').classList.add('open');
    setTimeout(() => $('#pfNote')?.focus(), 50);
  }

  function renderDispatchModal(forceRepoVal) {
    const stations = ui.snap.stations || [];
    const st = stations.find(s => s.id === ui.pfBay) || stations[0] || { id: 'claude', name: 'Claude Code', ready: false };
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
    $('#pfBayPills').innerHTML = stations.map(s => `<button class="pf-bay ${s.id === st.id ? 'active' : ''}" data-pf-bay="${s.id}" ${s.ready ? '' : 'disabled title="' + esc(s.reason || '未就绪') + '"'}>${esc(s.name)}</button>`).join('');

    const firstTask = (ui.snap.tasks || []).find(t => t.id === ui.pfOrder[0]);
    const hintStr = ((firstTask?.sourceProject || '') + ' ' + (firstTask?.title || '')).toLowerCase();
    const repos = [...(ui.snap.settings?.repos || [])].sort((a, b) => {
      const aMatch = hintStr && (hintStr.includes(a.name.toLowerCase()) || a.name.toLowerCase().includes(hintStr.trim())) ? 1 : 0;
      const bMatch = hintStr && (hintStr.includes(b.name.toLowerCase()) || b.name.toLowerCase().includes(hintStr.trim())) ? 1 : 0;
      return bMatch - aMatch;
    });
    const repoSel = $('#pfRepo');
    const prevVal = forceRepoVal || repoSel.value;
    repoSel.innerHTML = [
      ...repos.map(r => `<option value="${esc(r.path)}" data-git="${r.isGit ? '1' : '0'}">${esc(r.name)} (${esc(r.path)}) · ${r.isGit ? 'Git worktree 隔离' : '非代码目录'}</option>`),
      `<option value="__noncode__" data-git="0">非代码任务 · 自动创建独立任务工作目录</option>`
    ].join('');
    if (prevVal && [...repoSel.options].some(o => o.value === prevVal)) repoSel.value = prevVal;
    else if (firstTask && !firstTask.isCodeTask && firstTask.source !== 'yunxiao') repoSel.value = '__noncode__';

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
             ${descMd ? `<div class="pf-brief-c">${renderMarkdown(descMd)}</div>` : ''}
           </div>`
        : '';
      hydrateInlineImages();
      confirmBtn.textContent = !st.ready ? `${st.name} 未就绪` : `确认并启动 ${st.name} →`;
    }
    const allAtts = [];
    for (const tid of ui.pfOrder) {
      const tk = (ui.snap.tasks || []).find(x => x.id === tid);
      (tk?.attachments || []).forEach(a => allAtts.push(a));
    }
    $('#pfAttachList').innerHTML = allAtts.map(a => `<span class="att-pill">📎 ${esc(a.name)}</span>`).join('');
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
      $('#dispatchModal').classList.remove('open');
      dispatchedIds.forEach(did => { delete ui.drafts['wb:' + did]; });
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
    if (tab) ui.settingsTab = tab;
    ui.settingsDraft = JSON.parse(JSON.stringify(ui.snap.settings));
    $('#settingsModal').classList.add('open');
    renderSettingsModal();
  }

  function closeSettingsModal() {
    $('#settingsModal').classList.remove('open');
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
    if ($('#setMaxConc')) d.maxConcurrency = Math.max(1, Math.min(12, Number($('#setMaxConc').value) || 4));
    if ($('#setSyncMin')) d.syncIntervalMin = Math.max(1, Math.min(60, Number($('#setSyncMin').value) || 5));
    if ($('#setRetDays')) d.retentionDays = Math.max(1, Math.min(365, Number($('#setRetDays').value) || 30));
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
    // Stations tab fields
    document.querySelectorAll('[data-ov-path]').forEach(inp => {
      const sid = inp.dataset.ovPath;
      const val = inp.value.trim();
      const argsEl = document.querySelector(`[data-ov-args="${CSS.escape(sid)}"]`);
      const portEl = document.querySelector(`[data-ov-port="${CSS.escape(sid)}"]`);
      const modelEl = document.querySelector(`[data-ov-model="${CSS.escape(sid)}"]`);
      const effortEl = document.querySelector(`[data-ov-effort="${CSS.escape(sid)}"]`);
      const modeEl = document.querySelector(`[data-ov-mode="${CSS.escape(sid)}"]`);
      const sbEl = document.querySelector(`[data-ov-sandbox="${CSS.escape(sid)}"]`);
      const cArgs = argsEl ? argsEl.value.trim() : '';
      const cPort = portEl ? (Number(portEl.value) || 0) : 0;
      const dModel = modelEl ? modelEl.value.trim() : '';
      const dEffort = effortEl ? effortEl.value.trim() : '';
      const dMode = modeEl ? modeEl.value.trim() : '';
      const dSb = sbEl ? sbEl.value.trim() : '';
      d.stationOverrides = d.stationOverrides || {};
      if (val || cArgs || cPort > 0 || dModel || dEffort || dMode || dSb) {
        d.stationOverrides[sid] = {
          stationId: sid,
          customPath: val,
          customArgs: cArgs,
          customPort: cPort,
          defaultModel: dModel,
          defaultEffort: dEffort,
          defaultMode: dMode,
          defaultSandbox: dSb,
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

    const navItem = (id, label, badgeHtml) => `
      <button class="s-nav-item ${ui.settingsTab === id ? 'active' : ''}" data-stab="${id}">
        <span class="s-nav-l">${label}</span>
        ${badgeHtml || ''}
      </button>`;

    $('#settingsNav').innerHTML = `
      <div class="s-nav-group">来源与凭据</div>
      ${navItem('dida', `<i class="s-dot ${didaSrc.ready ? 'ok' : 'err'}"></i>滴答清单`, `<span class="s-nav-badge">${didaSrc.ready ? '在线' : '待授权'}</span>`)}
      ${navItem('yunxiao', `<i class="s-dot ${yxSrc.ready ? 'ok' : 'err'}"></i>云效`, `<span class="s-nav-badge">${yxSrc.ready ? '在线' : '异常'}</span>`)}
      ${navItem('dingtalk', `<i class="s-dot ${dtSrc.ready ? 'ok' : 'err'}"></i>钉钉`, `<span class="s-nav-badge">${dtSrc.ready ? '正常' : '未就绪'}</span>`)}
      <div class="s-nav-group">工位与桌面</div>
      ${navItem('stations', '智能体工位', `<span class="s-nav-badge">${readyStCnt}/${stations.length}</span>`)}
      ${navItem('appearance', '外观与主题', '')}
      ${navItem('system', '调度与系统', '')}
      <div class="s-nav-group">版本与开源</div>
      ${navItem('about', '关于与更新', ui.updateInfo?.hasUpdate ? `<span class="s-nav-badge" style="background:rgba(var(--warn-rgb),0.18);color:var(--warn)">新版本</span>` : (ui.appInfo?.version ? `<span class="s-nav-badge">v${esc(ui.appInfo.version)}</span>` : ''))}`;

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
                .then(list => { ui.yxStatusesLoading = false; if (Array.isArray(list) && list.length) { ui.yxStatusesCatalog = list; if ($('#settingsModal')?.classList.contains('open') && ui.settingsTab === 'yunxiao') renderSettingsModal(); } })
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
          : !dwsReady ? '钉钉账号尚未扫码授权（请点下方扫码登录）'
          : (rt?.lastError ? '钉钉直收待检查' : (rt?.running ? (rt.inActiveTime ? '星舵钉钉直收运行中（当前在生效时段）' : '星舵钉钉直收待命（当前非生效时段）') : '星舵钉钉直收已就绪')))
        : (dtSrc.ready ? '钉钉 MCP 连通正常' : '钉钉 MCP 待检查');
      const rtDetail = isNative
        ? (!dwsInstalled ? '当前电脑未检测到 dws.exe，可点下方「一键下载安装 dws」自动从官方镜像安装并引导扫码。'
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
            <strong><i class="s-dot ${rtOk ? 'ok' : 'err'}" style="margin-right:6px"></i>${esc(rtTitle)}</strong>
            <span style="font-family:var(--font-mono);font-size:11px;color:var(--text-3)">${esc(dwsSt?.version ? `${modeLbl} · ${dwsSt.version}` : modeLbl)}</span>
          </div>
          <div style="color:var(--text-2);font-size:11.5px;line-height:1.5">${esc(rtDetail)}</div>
          ${isNative ? `
            <div style="display:flex;flex-wrap:wrap;gap:6px;padding-top:4px">
              ${!dwsInstalled ? `<button class="btn primary" type="button" id="btnInstallDWS" ${ui.dwsInstalling ? 'disabled' : ''} style="height:26px;font-size:11.5px">${ui.dwsInstalling ? '正在下载安装 dws...' : '一键下载安装 dws'}</button>` : ''}
              ${dwsInstalled && !dwsReady ? `<button class="btn primary" type="button" id="btnLoginDWS" ${ui.dwsLoggingIn ? 'disabled' : ''} style="height:26px;font-size:11.5px">${ui.dwsLoggingIn ? '等待浏览器扫码...' : '扫码登录钉钉'}</button>` : ''}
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
            <span>用于判定消息的星舵智能体</span>
            <select class="native-sel" id="setDtAgent" style="height:28px;font-size:11.5px;width:280px">
              <option value="" ${!cfg.dingTalkAgentStation ? 'selected' : ''}>自动选择（Claude / Codex / Agy / API）</option>
              <option value="claude" ${cfg.dingTalkAgentStation === 'claude' ? 'selected' : ''}>Claude Code</option>
              <option value="codex" ${cfg.dingTalkAgentStation === 'codex' ? 'selected' : ''}>Codex CLI</option>
              <option value="agy" ${cfg.dingTalkAgentStation === 'agy' ? 'selected' : ''}>Antigravity CLI</option>
              <option value="api" ${cfg.dingTalkAgentStation === 'api' ? 'selected' : ''}>自定义润色 API</option>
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
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>本地智能体工位与默认运行参数</h4>
            <p>可为每个智能体预设默认模型、推理强度、审批模式与沙箱；派发弹窗默认继承，执行中也可随时修改。</p>
          </div>
          <button class="btn" id="btnReprobe" style="flex-shrink:0">重新检测</button>
        </div>
        ${stations.map(s => {
          const ov = (cfg.stationOverrides || {})[s.id] || {};
          const dlId = `stModels_${s.id}`;
          const models = s.availableModels || [];
          const dMode = ov.defaultMode || 'autonomous_local';
          return `<div class="probe-card">
            <div style="display:flex;justify-content:space-between;align-items:center">
              <strong><i class="s-dot ${s.ready ? 'ok' : 'err'}" style="margin-right:6px"></i>${esc(s.name)} <span style="font-family:var(--font-mono);color:var(--text-3);font-weight:400">${esc(s.ver || '')}</span></strong>
              ${s.overridden ? `<button class="sb-mini-act" data-reset-ov="${s.id}">恢复自动识别</button>` : `<span style="font-size:11px;color:var(--text-3)">自动识别</span>`}
            </div>
            <div style="color:var(--text-3);font-size:11px">${esc(s.ready ? (s.capabilityNote || s.effectivePath) : (s.reason + (s.fixHint ? ' · ' + s.fixHint : '')))}</div>
            <div class="station-param-grid">
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">默认模型</span>
                <input class="native-input" style="height:26px;font-size:11.5px;font-family:var(--font-mono)" list="${dlId}" data-ov-model="${s.id}" value="${esc(ov.defaultModel || '')}" placeholder="留空跟随 CLI 默认" />
                <datalist id="${dlId}">${models.map(m => `<option value="${esc(m)}"></option>`).join('')}</datalist>
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">默认推理强度</span>
                <select class="native-sel" style="height:26px;font-size:11.5px" data-ov-effort="${s.id}">
                  ${[['','跟随默认'],['low','低 (low)'],['medium','中 (medium)'],['high','高 (high)'],['xhigh','极高 (xhigh)'],['max','最大 (max)']].map(([v,l]) => `<option value="${v}" ${(ov.defaultEffort||'')===v?'selected':''}>${l}</option>`).join('')}
                </select>
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">默认审批模式</span>
                <select class="native-sel" style="height:26px;font-size:11.5px" data-ov-mode="${s.id}">
                  ${[['autonomous_local','自主执行（跳过审批）'],['editable','半自动可改（高危卡点）'],['readonly','只读规划']].map(([v,l]) => `<option value="${v}" ${dMode===v?'selected':''}>${l}</option>`).join('')}
                </select>
              </div>
              <div style="display:flex;flex-direction:column;gap:3px">
                <span style="font-size:10.5px;color:var(--text-3)">终端沙箱</span>
                <select class="native-sel" style="height:26px;font-size:11.5px" data-ov-sandbox="${s.id}">
                  ${[['','跟随模式'],['off','关闭'],['on','强制开启']].map(([v,l]) => `<option value="${v}" ${(ov.defaultSandbox||'')===v?'selected':''}>${l}</option>`).join('')}
                </select>
              </div>
            </div>
            <input class="native-input" style="height:28px;font-size:11.5px;font-family:var(--font-mono)" data-ov-path="${s.id}" value="${esc(ov.customPath || '')}" placeholder="手工覆写可执行路径（留空则自动识别）" />
            <div style="display:flex;gap:6px">
              <input class="native-input" style="flex:1;height:26px;font-size:11.5px;font-family:var(--font-mono)" data-ov-args="${s.id}" value="${esc(ov.customArgs || '')}" placeholder="附加启动参数（可选，如 --agent antigravity）" />
              <input class="native-input" type="number" style="width:86px;height:26px;font-size:11.5px;font-family:var(--font-mono)" data-ov-port="${s.id}" value="${ov.customPort || ''}" placeholder="端口" />
            </div>
          </div>`;
        }).join('')}`;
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
            <div style="display:flex;align-items:center;gap:10px">
              <button class="sw ${cfg.glassEnabled ? 'on' : ''}" id="setGlass"></button>
              <div class="seg-native">${[['off','关'],['soft','Mica'],['standard','Acrylic 标准'],['rich','Acrylic 浓郁']].map(([k,l]) => `<button class="${cfg.blurStrength===k?'active':''}" data-set-blur="${k}">${l}</button>`).join('')}</div>
            </div>
          </div>
          <div class="s-row"><span>背景不透明度 <strong id="setOpLbl" style="font-family:var(--font-mono)">${cfg.glassOpacity ?? 72}%</strong></span>
            <div style="display:flex;align-items:center;gap:12px">
              <input type="range" id="setOpSlider" min="0" max="100" value="${cfg.glassOpacity ?? 72}" style="width:170px;accent-color:var(--accent)" />
              <div class="seg-native">${[['full','完整动效'],['reduced','精简'],['off','关']].map(([k,l]) => `<button class="${cfg.motionLevel===k?'active':''}" data-set-motion="${k}">${l}</button>`).join('')}</div>
            </div>
          </div>
        </div>
        <div class="s-sec">
          <h4><span>精选主题（深色 7 套 / 浅色 5 套）</span><div style="display:flex;gap:6px;align-items:center"><span style="font-size:11px;font-weight:400;color:var(--text-3)">强调色</span><input type="color" id="setAccentPick" value="${esc(cfg.customAccent || activeTh.c)}" style="width:26px;height:20px;border:none;background:none;cursor:pointer" /><button class="sb-mini-act" id="btnResetAccent">还原默认</button></div></h4>
          <div class="theme-group-lbl">深色系</div>
          <div class="theme-grid">${darkThemes.map(swHTML).join('')}</div>
          <div class="theme-group-lbl">浅色系</div>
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
    } else if (ui.settingsTab === 'system') {
      pane = `
        <div class="s-pane-hd">
          <div>
            <h4>调度策略、安全写隔离与托盘自启</h4>
            <p>控制并发槽位上限、来源系统写权限隔离边界、免打扰时段与系统托盘驻留行为。</p>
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
        </div>
        <div class="s-sec">
          <h4>声音通知与事件音效</h4>
          ${(() => {
            const soundOpts = [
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
              ${renderSoundRow('收到新任务提示音', 'setSoundIncoming', cfg.soundIncoming || 'pop', 'incoming')}
              ${renderSoundRow('任务完成 / 待验收提示音', 'setSoundCompleted', cfg.soundCompleted || 'success', 'completed')}
              ${renderSoundRow('待我处理 / 异常中断提示音', 'setSoundAttention', cfg.soundAttention || 'alert', 'attention')}
            `;
          })()}
        </div>
        <div class="s-sec">
          <h4>通知免打扰、新待办提示与托盘自启</h4>
          <div class="s-row"><span>新待办右下角提示自动消失时长（秒，默认 5，0=手动关闭）</span><input type="number" id="setIncomingToastSec" min="0" max="60" value="${cfg.incomingToastSec ?? 5}" class="native-input" style="width:84px;height:28px" /></div>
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
          ${upd?.releaseNotes ? `<div class="about-notes-box md-body">${renderMarkdown(upd.releaseNotes)}</div>` : ''}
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

  async function saveCurrentSettings(mutate) {
    const seq = ++ui.saveSeq;
    const modalOpen = $('#settingsModal').classList.contains('open');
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
      if (seq !== ui.saveSeq) return;
      if ($('#settingsModal').classList.contains('open')) {
        ui.settingsDraft = JSON.parse(JSON.stringify(snap.settings));
      } else {
        ui.settingsDraft = null;
      }
      setSnapshot(snap);
      if ($('#settingsModal').classList.contains('open')) renderSettingsModal();
    } catch (err) {
      toast('保存设置失败：' + (err?.message || err));
    }
  }

  // Silky Pointer-Events Physics Drag Engine
  const drag = { pending:false, active:false, startX:0, startY:0, tx:0, ty:0, cx:0, cy:0, scale:1, tScale:1, rot:0, ids:[], rect:null, els:[], floatEl:null, raf:0, bay:null, hatch:null };
  let suppressClick = false;

  function makeFloat(ids) {
    const first = (ui.snap.tasks || []).find(x => x.id === ids[0]);
    const multi = ids.length >= 2;
    const w = document.createElement('div');
    w.className = 'drag-float';
    w.innerHTML = `${multi ? '<div class="df-back l2"></div><div class="df-back l1"></div>' : ''}<div class="df-card"><div class="df-top"><span>${multi ? '批量任务组' : esc(first?.srcLbl || '待派发')}</span>${multi ? `<span class="df-cnt">×${ids.length}</span>` : ''}</div><div class="df-title">${multi ? `${esc(first?.title || '')} 等 ${ids.length} 项` : esc(first?.title || '')}</div><div class="df-sub" id="dfSub">拖入就绪工位，松手后补充信息</div></div>`;
    document.body.appendChild(w);
    return w;
  }

  function hitTest(px, py) {
    let bay = null, hatch = null;
    document.querySelectorAll('#dockOverlay .ws-bay').forEach(el => {
      const r = el.getBoundingClientRect();
      const inside = px >= r.left && px <= r.right && py >= r.top && py <= r.bottom;
      const ready = el.dataset.ready === '1';
      el.classList.toggle('is-target', inside && ready);
      if (inside && ready) bay = el.dataset.launchPod;
      el.querySelectorAll('.ws-hatch').forEach(h => {
        const hr = h.getBoundingClientRect();
        const inH = inside && ready && px >= hr.left && px <= hr.right && py >= hr.top && py <= hr.bottom;
        h.classList.toggle('hatch-hot', inH);
        if (inH) hatch = h.dataset.hatch;
      });
    });
    drag.bay = bay; drag.hatch = hatch; drag.tScale = bay ? 0.92 : 1;
    if (drag.floatEl) {
      const st = (ui.snap.stations || []).find(s => s.id === bay);
      drag.floatEl.classList.toggle('is-locked', Boolean(bay));
      const hint = st ? (drag.ids.length >= 2 ? (hatch === 'split' ? `→ ${st.name} · 拆成独立任务` : `→ ${st.name} · 合并一次做完`) : `→ ${st.name} · 松手补充信息再启动`) : '';
      const sub = drag.floatEl.querySelector('#dfSub');
      if (sub) sub.textContent = hint || '拖入就绪工位，松手后补充信息';
      const lt = $('#dockLiveTarget');
      if (lt) lt.textContent = hint;
    }
  }

  function tick() {
    if (!drag.active || !drag.floatEl) return;
    const w = drag.floatEl.offsetWidth || 236, h = drag.floatEl.offsetHeight || 66;
    let ax = drag.tx, ay = Math.max(46, drag.ty - h - 16), hideShort = false;
    if (drag.bay) {
      const bayEl = document.querySelector(`#dockOverlay .ws-bay[data-launch-pod="${CSS.escape(drag.bay)}"]`);
      const sheetEl = document.querySelector('#dockOverlay .dock-sheet');
      if (bayEl) {
        const br = bayEl.getBoundingClientRect();
        const sr = sheetEl ? sheetEl.getBoundingClientRect() : br;
        ax = br.left + br.width * 0.5;
        const neededTop = sr.top - h - (drag.ids.length >= 2 ? 22 : 12);
        if (neededTop < 44) { hideShort = true; ay = sr.top - 8; } else ay = neededTop;
      }
    }
    drag.floatEl.style.opacity = hideShort ? '0' : '1';
    const dx = ax - drag.cx, dy = ay - drag.cy;
    drag.cx += dx * 0.28; drag.cy += dy * 0.28;
    drag.scale += (drag.tScale - drag.scale) * 0.24;
    drag.rot += (Math.max(-7, Math.min(7, dx * 0.18)) - drag.rot) * 0.26;
    drag.floatEl.style.transform = `translate3d(${(drag.cx - w * 0.5).toFixed(1)}px, ${drag.cy.toFixed(1)}px, 0) rotate(${drag.rot.toFixed(2)}deg) scale(${drag.scale.toFixed(3)})`;
    drag.raf = requestAnimationFrame(tick);
  }

  function finishDrag(cancel) {
    if (drag.finishTimer) { clearTimeout(drag.finishTimer); drag.finishTimer = 0; }
    if (!drag.pending && !drag.active) return;
    const wasActive = drag.active, bay = cancel ? null : drag.bay, hatch = cancel ? null : drag.hatch;
    const ids = [...drag.ids], fl = drag.floatEl, orig = drag.rect, els = [...drag.els];
    cancelAnimationFrame(drag.raf);
    drag.pending = drag.active = false; drag.floatEl = null; drag.ids = []; drag.els = []; drag.bay = drag.hatch = null;
    document.body.classList.remove('is-pointer-dragging');
    if (!wasActive) return;
    suppressClick = true; setTimeout(() => suppressClick = false, 60);

    if (bay && fl && !document.querySelector('.modal-layer.open')) {
      const target = document.querySelector(`#dockOverlay .ws-bay[data-launch-pod="${CSS.escape(bay)}"]`);
      if (target) {
        const r = target.getBoundingClientRect();
        fl.style.transition = 'transform 0.20s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.18s ease';
        fl.style.transform = `translate3d(${(r.left + r.width/2 - (fl.offsetWidth||236)/2).toFixed(1)}px, ${(r.top + r.height/2 - 33).toFixed(1)}px, 0) scale(0.3)`;
        fl.style.opacity = '0';
      }
      drag.finishTimer = setTimeout(() => { drag.finishTimer = 0; fl.remove(); els.forEach(x => x.classList.remove('drag-origin-ghost')); closeDockOverlay(); openDispatchModal(ids, bay, hatch || 'merge'); }, 205);
    } else if (fl) {
      closeDockOverlay();
      fl.style.transition = 'transform 0.22s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.18s ease';
      if (orig) fl.style.transform = `translate3d(${orig.left.toFixed(1)}px, ${orig.top.toFixed(1)}px, 0) scale(0.95)`;
      fl.style.opacity = '0';
      setTimeout(() => { fl.remove(); els.forEach(x => x.classList.remove('drag-origin-ghost')); }, 220);
    }
  }

  document.addEventListener('pointerdown', e => {
    if (drag.finishTimer) { clearTimeout(drag.finishTimer); drag.finishTimer = 0; }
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
      drag.active = true; ui.dockPreviewOpen = false;
      document.body.classList.add('is-pointer-dragging');
      drag.els.forEach(x => x.classList.add('drag-origin-ghost'));
      drag.floatEl = makeFloat(drag.ids);
      drag.cx = drag.tx = e.clientX; drag.ty = e.clientY; drag.cy = Math.max(46, e.clientY - 82);
      drag.scale = 0.94; drag.tScale = 1; drag.rot = 0;
      openDockOverlay(drag.ids, false);
      hitTest(e.clientX, e.clientY);
      drag.raf = requestAnimationFrame(tick);
      return;
    }
    drag.tx = e.clientX; drag.ty = e.clientY;
    hitTest(e.clientX, e.clientY);
  });
  document.addEventListener('pointerup', () => finishDrag(false));
  document.addEventListener('pointercancel', () => finishDrag(true));
  window.addEventListener('blur', () => finishDrag(true));

  // Global Click Delegation
  document.addEventListener('click', async e => {
    if (suppressClick) return;
    if ((ui.sortPanelOpen || ui.filterPanelOpen) && !e.target.closest('.sb-filter-bar')) {
      closeSidebarPopovers();
    }
    const id = e.target.id;

    if (id === 'btnPeekDock' || e.target.closest('#btnRailDock')) { ui.dockPreviewOpen ? closeDockOverlay() : (ui.dockPreviewOpen = true, openDockOverlay([], true)); return; }
    if (id === 'btnCloseDockPreview' || (id === 'dockOverlay' && ui.dockPreviewOpen)) { closeDockOverlay(); return; }
    const panelBtn = e.target.closest('[data-panel]');
    if (panelBtn) { activatePanel(panelBtn.dataset.panel); return; }
    const dashDaysBtn = e.target.closest('[data-dash-days]');
    if (dashDaysBtn) {
      const nextDays = Number(dashDaysBtn.dataset.dashDays) || 7;
      if (nextDays !== ui.dashDays) {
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
    if (id === 'btnDashCopySummary') {
      const txt = buildDashboardSummaryText(ui.dashStats);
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
      toast(copied ? '已复制今日任务摘要' : '复制失败，请检查剪贴板权限');
      return;
    }
    const dashTask = e.target.closest('[data-dash-open-task]');
    if (dashTask) {
      const tid = dashTask.dataset.dashOpenTask;
      const item = (ui.snap?.tasks || []).find(x => x.id === tid);
      if (item && (item.st === 'done' || item.st === 'failed' || item.st === 'cancelled')) {
        ui.showHistory = true;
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
    if (id === 'btnSyncNow' || id === 'btnEmptySync' || id === 'btnSettingsSync') {
      await runGuardedAction('syncSources', e.target, async () => {
        toast('正在同步滴答与云效...');
        try { setSnapshot(await callBackend('syncSources')); toast('来源同步完成'); }
        catch (err) { toast('来源同步失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnReprobe') {
      await runGuardedAction('refreshProbes', e.target, async () => {
        toast('正在重新探测本机智能体与来源...');
        try { setSnapshot(await callBackend('refreshProbes')); toast('环境探测已刷新'); }
        catch (err) { toast('环境探测失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnNewLocal' || id === 'btnEmptyNew') { $('#nlTitle').value = ''; $('#nlDesc').value = ''; if ($('#nlDue')) $('#nlDue').value = ''; if ($('#nlPrio')) $('#nlPrio').value = '0'; if ($('#nlTarget')) $('#nlTarget').value = 'local'; $('#newLocalModal').classList.add('open'); setTimeout(() => $('#nlTitle').focus(), 40); return; }
    if (id === 'closeNewLocal' || id === 'cancelNewLocal') { $('#newLocalModal').classList.remove('open'); return; }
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
          $('#newLocalModal').classList.remove('open');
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
    if (id === 'closeEditTask' || id === 'cancelEditTask') { $('#editTaskModal').classList.remove('open'); return; }
    if (id === 'confirmEditTask' && ui.editTaskId) {
      await runGuardedAction('editTask:' + ui.editTaskId, $('#confirmEditTask'), async () => {
        try {
          const meta = ui.editTaskMeta;
          const statusSel = $('#etStatus');
          const statusId = statusSel && !statusSel.disabled ? statusSel.value : '';
          const statusName = statusSel && !statusSel.disabled && statusSel.selectedOptions[0] ? statusSel.selectedOptions[0].textContent : '';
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
          $('#editTaskModal').classList.remove('open');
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
      if (t) {
        ui.closeTaskId = t.id;
        $('#ctNote').value = '';
        $('#ctSubtitle').textContent = t.source === 'local' ? '将此本地任务直接标记为已完成' : `将直接完成并可同步关闭原平台（${t.srcLbl}）任务`;
        $('#ctRemoteWrap').style.display = t.source === 'local' ? 'none' : 'flex';
        $('#ctSyncRemote').checked = true;
        $('#closeTaskModal').classList.add('open');
        setTimeout(() => $('#ctNote').focus(), 40);
      }
      return;
    }
    if (id === 'closeCloseTask' || id === 'cancelCloseTask') { $('#closeTaskModal').classList.remove('open'); return; }
    if (id === 'confirmCloseTask' && ui.closeTaskId) {
      const tid = ui.closeTaskId;
      await runGuardedAction('lifecycle:' + tid, $('#confirmCloseTask'), async () => {
        try {
          const snap = await callBackend('closeTask', {
            taskId: tid,
            note: $('#ctNote').value,
            syncRemote: Boolean($('#ctSyncRemote')?.checked),
          });
          $('#closeTaskModal').classList.remove('open');
          setSnapshot(snap);
          toast('任务已完成并关闭');
        } catch (err) { toast('关闭失败：' + (err?.message || err)); }
      });
      return;
    }

    const refMeta = e.target.closest('[data-refresh-meta]');
    if (refMeta) { ensureTaskMeta(refMeta.dataset.refreshMeta, true); renderFocus(); return; }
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
      try {
        const res = await callBackend('editTaskComment', { taskId: tid, commentId: cid, content });
        ui.editingComment = null;
        ui.cmtSourceEdit = false;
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
      try {
        const res = await callBackend('addTaskComment', {
          taskId: tid,
          content,
          replyToId: rctx?.commentId || '',
          replyToAuthor: rctx?.author || '',
          replyToSnippet: rctx?.snippet || '',
        });
        if ($('#taskCommentInput')) $('#taskCommentInput').value = '';
        if ($('#taskCommentWysiwyg')) { $('#taskCommentWysiwyg').innerHTML = ''; syncWysiwygEmptyClass($('#taskCommentWysiwyg')); }
        ui.drafts['cmt:' + tid] = '';
        ui.replyingComment = null;
        if (ui.taskMetaCache[tid] && res?.comment) {
          ui.taskMetaCache[tid].comments = [res.comment, ...(ui.taskMetaCache[tid].comments || [])];
        }
        if (res?.snapshot) setSnapshot(res.snapshot);
        renderFocus();
        setTimeout(() => {
          document.querySelector('.comments-list')?.scrollIntoView({ behavior: 'smooth', block: ui.cmtSortDesc !== false ? 'start' : 'end' });
        }, 40);
        toast(rctx ? `已回复 @${rctx.author} 并同步` : '评论已发布并同步');
      } catch (err) { toast('发表评论失败：' + (err?.message || err)); }
      return;
    }

    const dtBtn = e.target.closest('[data-dt-reply]');
    if (dtBtn) { openDingTalkReplyModal(dtBtn.dataset.dtReply); return; }
    if (id === 'closeDtReply' || id === 'cancelDtReply') { $('#dingTalkReplyModal').classList.remove('open'); return; }
    if (id === 'btnReprobeDws') { refreshDwsStatus(); return; }
    const dtModeBtn = e.target.closest('[data-dt-mode]');
    if (dtModeBtn) {
      ui.dtReplyMode = dtModeBtn.dataset.dtMode;
      $('#dtTargetModeSeg').querySelectorAll('button').forEach(b => b.classList.toggle('active', b === dtModeBtn));
      const t = (ui.snap.tasks || []).find(x => x.id === ui.dtReplyTaskId);
      $('#dtTargetLbl').textContent = ui.dtReplyMode === 'dm' ? '单聊收件人姓名 / 花名' : '目标群聊名称 / 会话 ID';
      $('#btnDtSearchGroup').style.display = ui.dtReplyMode === 'dm' ? 'none' : 'inline-flex';
      if (t) {
        $('#dtTargetInput').value = ui.dtReplyMode === 'dm' ? (t.sourceRequester || '') : (t.sourceChannel || t.dingTalkAnchor || '');
      }
      return;
    }
    const dtStyleBtn = e.target.closest('[data-dt-style]');
    if (dtStyleBtn) {
      ui.dtReplyStyle = dtStyleBtn.dataset.dtStyle;
      $('#dtStylePills').querySelectorAll('button').forEach(b => b.classList.toggle('active', b === dtStyleBtn));
      $('#dtStylePills').querySelectorAll('button').forEach(b => b.classList.toggle('on', b === dtStyleBtn));
      if (ui.dtReplyStyle !== 'custom') runDingTalkPolish();
      else $('#dtCustomPrompt')?.focus();
      return;
    }
    if (id === 'btnDtPolish') { runDingTalkPolish(); return; }
    if (id === 'btnDtSearchGroup') {
      const q = ($('#dtTargetInput')?.value || '').trim() || '群';
      const box = $('#dtGroupResults');
      box.style.display = 'flex';
      box.innerHTML = '<span style="font-size:11px;color:var(--text-3)">正在通过 dws 搜索群聊...</span>';
      try {
        const list = await callBackend('searchDingTalkGroups', { query: q });
        if (!list || !list.length) {
          box.innerHTML = '<span style="font-size:11px;color:var(--text-3)">未搜到匹配群聊，可尝试更短关键词或直接手填群名</span>';
        } else {
          box.innerHTML = list.map(g => `<button class="chip-toggle" data-pick-dt-group="${esc(g.id || g.name)}" data-pick-dt-name="${esc(g.name)}">${esc(g.name)}${g.memberCount ? ` (${g.memberCount}人)` : ''}</button>`).join('');
        }
      } catch (err) {
        box.innerHTML = `<span style="font-size:11px;color:var(--warn)">${esc(err?.message || err)}</span>`;
      }
      return;
    }
    const pickGrp = e.target.closest('[data-pick-dt-group]');
    if (pickGrp) {
      $('#dtTargetInput').value = pickGrp.dataset.pickDtName || pickGrp.dataset.pickDtGroup;
      $('#dtGroupResults').style.display = 'none';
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
      const btn = $('#btnDtSend');
      btn.disabled = true; btn.textContent = '发送中...';
      try {
        const res = await callBackend('sendDingTalkReply', {
          taskId: ui.dtReplyTaskId,
          targetMode: ui.dtReplyMode,
          target,
          content,
          aiTag: Boolean($('#dtAiTag')?.checked),
        });
        $('#dingTalkReplyModal').classList.remove('open');
        toast(res?.message || (res?.sent ? '已发送到钉钉' : '已复制回复并打开钉钉'));
        refreshSnapshot();
      } catch (err) {
        toast('发送失败：' + (err?.message || err));
      } finally {
        btn.disabled = false;
        btn.textContent = ui.dwsStatus?.ready ? '确认发送到钉钉' : '复制并打开钉钉';
      }
      return;
    }

    const openCpBtn = e.target.closest('[data-open-cp-modal]');
    if (openCpBtn) { openCheckpointModal(openCpBtn.dataset.openCpModal); return; }
    if (id === 'closeCpModal' || id === 'btnCpDefer') {
      if (ui.cpModalTaskId) ui.cpDismissed.add(ui.cpModalTaskId);
      $('#checkpointModal').classList.remove('open');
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
      if (rmSt.dataset.rmStaged === 'cp' && ui.cpModalTaskId) {
        const list = ui.cpStagedByTask[ui.cpModalTaskId] || [];
        list.splice(idx, 1);
        ui.cpStagedByTask[ui.cpModalTaskId] = list;
        renderCheckpointModalBody(true);
      } else if (ui.selectedId && ui.composerStaged[ui.selectedId]) {
        saveDrafts();
        ui.composerStaged[ui.selectedId].splice(idx, 1);
        renderFocus();
      }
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
      if (ui.mediaPreviewCache[key]?.dataUrl) {
        const tc = ui.mediaPreviewCache[key];
        openLightbox(tc.name || alt, tc.dataUrl, tc.localPath, tid, '');
      } else {
        toast('正在加载原图...');
      }
      try {
        const res = await callBackend('previewInlineImage', { taskId: tid, url: rawUrl, thumb: false });
        if (res?.dataUrl) {
          cacheMediaPreview(fullKey, res);
          if (!ui.mediaPreviewCache[key]) cacheMediaPreview(key, res);
          const im = inlImg.querySelector('img[data-inline-img]');
          const ld = inlImg.querySelector('.md-img-loading');
          if (im) { im.src = res.dataUrl; im.style.display = 'block'; }
          if (ld) ld.style.display = 'none';
          openLightbox(res.name || alt, res.dataUrl, res.localPath, tid, '', true);
        }
      } catch (err) { toast('图片加载失败：' + (err?.message || err)); }
      return;
    }
    const smImg = e.target.closest('[data-open-sm-img]');
    if (smImg) {
      const tid = smImg.dataset.smTask, mid = smImg.dataset.openSmImg;
      const key = `${tid}:${mid}`;
      const fullKey = `${key}:full`;
      const fullCached = ui.mediaPreviewCache[fullKey];
      if (fullCached?.dataUrl) {
        openLightbox(fullCached.name || '图片预览', fullCached.dataUrl, fullCached.localPath, tid, mid);
        return;
      }
      const thumbCached = ui.mediaPreviewCache[key];
      if (thumbCached?.dataUrl) {
        openLightbox(thumbCached.name || '图片预览', thumbCached.dataUrl, thumbCached.localPath, tid, mid);
      } else {
        toast('正在加载原图...');
      }
      const lbReqSeq = ++ui.lbSeq;
      try {
        const res = await callBackend('previewSourceMedia', { taskId: tid, mediaId: mid, thumb: false });
        if (res?.dataUrl) {
          cacheMediaPreview(fullKey, res);
          if (!ui.mediaPreviewCache[key]) cacheMediaPreview(key, res);
          if (lbReqSeq === ui.lbSeq && $('#imageLightboxModal')?.classList.contains('open')) {
            openLightbox(res.name || '图片预览', res.dataUrl, res.localPath, tid, mid, true);
          }
        }
      } catch (err) { toast('图片加载失败：' + (err?.message || err)); }
      return;
    }
    const smOpen = e.target.closest('[data-open-source-media]');
    if (smOpen) {
      const tid = smOpen.dataset.smTask, mid = smOpen.dataset.openSourceMedia;
      toast('正在准备并用本地工具打开附件...');
      try {
        const res = await callBackend('openSourceMedia', { taskId: tid, mediaId: mid });
        toast(`已用本地工具打开：${res?.name || '附件'}`);
      } catch (err) { toast('打开附件失败：' + (err?.message || err)); }
      return;
    }
    const openLoc = e.target.closest('[data-open-local-file]');
    if (openLoc) {
      try {
        await callBackend('openLocalFile', { path: openLoc.dataset.openLocalFile });
      } catch (err) { toast('打开本地文件失败：' + (err?.message || err)); }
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
    if (id === 'closeLightbox') { $('#imageLightboxModal').classList.remove('open'); return; }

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
    if (id === 'btnSbResetFilters') {
      ui.searchQuery = ''; ui.timeFilter = 'all'; ui.prioFilter = 'all'; ui.reqFilter = 'all'; ui.catFilter = 'all';
      if ($('#sbSearch')) $('#sbSearch').value = '';
      renderSidebar(); return;
    }
    const sf = e.target.closest('[data-sf]');
    if (sf) { ui.srcFilter = sf.dataset.sf; ui.catFilter = 'all'; ui.reqFilter = 'all'; renderSidebar(); return; }
    const chk = e.target.closest('[data-chk]');
    if (chk) { e.stopPropagation(); const tid = chk.dataset.chk, i = ui.batchChecked.indexOf(tid); i === -1 ? ui.batchChecked.push(tid) : ui.batchChecked.splice(i, 1); renderSidebar(); return; }
    if (id === 'btnSelectAllInbox') {
      const visible = (ui.snap.tasks||[]).filter(t => t.st === 'inbox' && matchSidebarFilter(t)).map(t => t.id);
      const allSel = visible.length > 0 && visible.every(v => ui.batchChecked.includes(v));
      ui.batchChecked = allSel ? ui.batchChecked.filter(v => !visible.includes(v)) : [...new Set([...ui.batchChecked, ...visible])];
      renderSidebar(); return;
    }
    if (id === 'btnClearBatch') { ui.batchChecked = []; renderSidebar(); return; }
    if (id === 'btnOpenBatchNow') { openDispatchModal(ui.batchChecked, 'claude', 'merge'); return; }
    if (id === 'btnOpenPreflightSingle') { openDispatchModal([ui.selectedId], 'claude'); return; }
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
    if (id === 'btnPfAttach' && ui.pfOrder[0]) {
      await runGuardedAction('pickAtt:' + ui.pfOrder[0], $('#btnPfAttach'), async () => {
        try {
          const r = await callBackend('pickAndAttachFile', { taskId: ui.pfOrder[0] });
          if (r?.snapshot) { setSnapshot(r.snapshot); renderDispatchModal(); }
        } catch (err) { toast('附加失败：' + (err?.message || err)); }
      });
      return;
    }
    if (id === 'btnPfAttachText' && ui.pfOrder[0]) { ui.attachTextTaskId = ui.pfOrder[0]; ui.attachTextRefreshPf = true; $('#atName').value = ''; $('#atContent').value = ''; $('#attachTextModal').classList.add('open'); setTimeout(() => $('#atContent').focus(), 40); return; }
    if (id === 'closeAttachText' || id === 'cancelAttachText') { $('#attachTextModal').classList.remove('open'); return; }
    if (id === 'confirmAttachText' && ui.attachTextTaskId) {
      if (ui.inFlightActions.has('attachText')) return;
      ui.inFlightActions.add('attachText');
      const btn = $('#confirmAttachText');
      if (btn) btn.disabled = true;
      try {
        const r = await callBackend('attachText', { taskId: ui.attachTextTaskId, name: $('#atName').value.trim(), content: $('#atContent').value });
        $('#attachTextModal').classList.remove('open');
        if (r?.snapshot) { setSnapshot(r.snapshot); if (ui.attachTextRefreshPf) renderDispatchModal(); toast(`已保存只读附件：${r.attachment?.name || ''}`); }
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
      $('#atName').value = ''; $('#atContent').value = ''; $('#attachTextModal').classList.add('open');
      setTimeout(() => $('#atContent').focus(), 40); return;
    }

    const pfb = e.target.closest('[data-pf-bay]'); if (pfb) { ui.pfBay = pfb.dataset.pfBay; applyStationDefaultsToDispatch(ui.pfBay, null); renderDispatchModal(); return; }
    const bs = e.target.closest('[data-bstrat]'); if (bs) { ui.pfStrategy = bs.dataset.bstrat; renderDispatchModal(); return; }
    const ou = e.target.closest('[data-ou]'); if (ou) { const i = +ou.dataset.ou; if (i > 0) { [ui.pfOrder[i-1], ui.pfOrder[i]] = [ui.pfOrder[i], ui.pfOrder[i-1]]; renderDispatchModal(); } return; }
    const od = e.target.closest('[data-od]'); if (od) { const i = +od.dataset.od; if (i < ui.pfOrder.length - 1) { [ui.pfOrder[i+1], ui.pfOrder[i]] = [ui.pfOrder[i], ui.pfOrder[i+1]]; renderDispatchModal(); } return; }
    const or = e.target.closest('[data-or]'); if (or) { ui.pfOrder.splice(+or.dataset.or, 1); ui.pfOrder.length ? renderDispatchModal() : $('#dispatchModal').classList.remove('open'); return; }
    const qn = e.target.closest('[data-qnote]'); if (qn) { const ta = $('#pfNote'); ta.value = ta.value.trim() ? `${ta.value.trim()}\n${qn.dataset.qnote}` : qn.dataset.qnote; ta.focus(); return; }

    const sel = e.target.closest('[data-select]');
    if (sel) {
      const tid = sel.dataset.select, item = ui.snap.tasks.find(x => x.id === tid);
      if (item?.st === 'inbox' && (e.ctrlKey || e.metaKey)) { const i = ui.batchChecked.indexOf(tid); i === -1 ? ui.batchChecked.push(tid) : ui.batchChecked.splice(i, 1); renderSidebar(); return; }
      ui.pushArmedId = ''; ui.selectedId = tid; activatePanel('tasks'); return;
    }
    const odDeskEarly = e.target.closest('[data-open-desktop]');
    if (odDeskEarly) {
      e.stopPropagation();
      const tid = odDeskEarly.dataset.openDesktop;
      await runGuardedAction('openDesktop:' + tid, odDeskEarly, async () => {
        try { await callBackend('openInDesktopApp', { taskId: tid }); toast('已切换到对应桌面客户端'); }
        catch (err) { toast('打开桌面端失败：' + (err?.message || err)); }
      });
      return;
    }
    const syncDeskEarly = e.target.closest('[data-sync-desktop]');
    if (syncDeskEarly) {
      e.stopPropagation();
      const tid = syncDeskEarly.dataset.syncDesktop;
      await runGuardedAction('syncDesktop:' + tid, syncDeskEarly, async () => {
        const origTxt = syncDeskEarly.textContent;
        syncDeskEarly.textContent = '同步中...';
        try {
          const res = await callBackend('syncDesktopSession', { taskId: tid });
          if (res?.snapshot) setSnapshot(res.snapshot);
          toast(res?.hint || '已同步桌面端最新进展');
        } catch (err) {
          toast('同步桌面端失败：' + (err?.message || err));
        } finally {
          if (syncDeskEarly.isConnected) syncDeskEarly.textContent = origTxt;
        }
      });
      return;
    }
    if (id === 'btnCpOpenDesktop' && ui.cpModalTaskId) {
      const tid = ui.cpModalTaskId;
      await runGuardedAction('openDesktop:' + tid, $('#btnCpOpenDesktop'), async () => {
        try { await callBackend('openInDesktopApp', { taskId: tid }); toast('已切换到对应桌面客户端'); }
        catch (err) { toast('打开桌面端失败：' + (err?.message || err)); }
      });
      return;
    }
    const zm = e.target.closest('[data-zoom]'); if (zm) { ui.pushArmedId = ''; ui.selectedId = zm.dataset.zoom; activatePanel('tasks'); return; }
    const cm = e.target.closest('[data-cm]'); if (cm) { activatePanel(cm.dataset.cm); return; }
    const rv = e.target.closest('[data-rv]'); if (rv) { saveDrafts(); ui.rawView = rv.dataset.rv === '1'; renderFocus(); return; }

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
      try {
        const snap = await callBackend('sendSteer', payload);
        // Clear DOM input BEFORE setSnapshot() so saveDrafts() does not re-capture the already-sent text!
        if (inp) inp.value = '';
        delete ui.drafts['steer:' + tid];
        delete ui.composerStaged[tid];
        setSnapshot(snap);
        if (staged.length) toast(`已发送补充内容（含 ${staged.length} 个只读附件）`);
      } catch (err) {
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
      await runGuardedAction('pickAtt:' + tid, pa, async () => {
        try {
          const res = await callBackend('pickAndAttachFile', { taskId: tid });
          if (res?.snapshot) { setSnapshot(res.snapshot); if (res.attachment) toast(`已附加只读文件：${res.attachment.name}`); }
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
    const odDir = e.target.closest('[data-open-dir]');
    if (odDir) { try { await callBackend('openFolder', { path: odDir.dataset.openDir }); } catch (err) { toast(err?.message || String(err)); } return; }
    const ouUrl = e.target.closest('[data-open-url]'); if (ouUrl) { try { await callBackend('openExternalURL', { url: ouUrl.dataset.openUrl }); } catch (err) { toast(err?.message || String(err)); } return; }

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
          setSnapshot(await callBackend('replyCheckpoint', { taskId: tid, answer: cpo.dataset.opt }));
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
      await runGuardedAction('lifecycle:' + tid, acc, async () => {
        const wbInp = $('#wbEditInput');
        const note = wbInp?.value || '';
        try {
          const res = await callBackend('reviewAccept', { taskId: tid, writeback: acc.dataset.wb === '1', note });
          if (wbInp) wbInp.value = '';
          delete ui.drafts['wb:' + tid];
          if (res?.snapshot) setSnapshot(res.snapshot);
          toast(res?.hint || (acc.dataset.wb === '1' ? '已验收并完成回写' : '已标记仅本地完成'));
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
          delete ui.drafts['wb:' + tid];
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
        try { setSnapshot(await callBackend('withdrawQueued', { taskId: tid })); toast('已撤回至待派发'); }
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
      await runGuardedAction('lifecycle:' + tid, ar, async () => {
        try { setSnapshot(await callBackend('archiveTask', { taskId: tid })); toast('已归档'); }
        catch (err) { toast(err?.message || String(err)); }
      });
      return;
    }

    // Settings modal navigation & actions
    const openStab = e.target.closest('[data-open-stab]');
    if (openStab) { openSettingsModal(openStab.dataset.openStab); return; }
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
      const btn = $('#btnSyncDtNow');
      if (btn) { btn.disabled = true; btn.textContent = '巡检中...'; }
      try {
        await saveCurrentSettings();
        const r = await callBackend('syncDingTalkNow');
        if (r?.snapshot) setSnapshot(r.snapshot);
        renderSettingsModal();
        toast(r?.created > 0 ? `钉钉巡检完成：新增 ${r.created} 条待办` : '钉钉巡检完成：暂无新的待办');
      } catch (err) { toast('钉钉巡检失败：' + (err?.message || err)); }
      finally { const b = $('#btnSyncDtNow'); if (b) { b.disabled = false; b.textContent = '立即拉取巡检'; } }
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
      ui.yxStatusesLoading = true;
      renderSettingsModal();
      callBackend('fetchYunxiaoStatuses', { force: true })
        .then(list => {
          ui.yxStatusesLoading = false;
          if (Array.isArray(list) && list.length) { ui.yxStatusesCatalog = list; toast(`已刷新 ${list.length} 个云效工作流状态`); }
          renderSettingsModal();
        })
        .catch(() => { ui.yxStatusesLoading = false; renderSettingsModal(); });
      return;
    }
    if (id === 'btnDidaOAuth') {
      await saveCurrentSettings();
      toast('已打开浏览器，请在滴答清单页面点击授权...');
      try {
        const snap = await callBackend('startDidaOAuth');
        ui.settingsDraft = JSON.parse(JSON.stringify(snap.settings));
        setSnapshot(snap);
        renderSettingsModal();
        toast('滴答清单授权成功，已完成同步！');
      } catch (err) {
        toast('滴答授权未完成：' + (err?.message || err));
      }
      return;
    }
    if (id === 'btnClearDidaTok') { await saveCurrentSettings(c => { c.didaToken = ''; c.hasDidaToken = false; c.didaTokenExpiresAt = ''; }); toast('已清除滴答令牌'); return; }
    if (id === 'btnClearYxTok') { await saveCurrentSettings(c => { c.yunxiaoToken = ''; c.hasYunxiaoToken = false; }); toast('已清除云效令牌'); return; }
    const testSrc = e.target.closest('[data-test-src]');
    if (testSrc) {
      await saveCurrentSettings();
      toast('正在测试连接...');
      try {
        const res = await callBackend('testSourceConnection', { sourceId: testSrc.dataset.testSrc });
        toast(res?.ready ? `连接成功：${res.detail || '就绪'}` : `连接未就绪：${res?.reason || '请检查端点与令牌'}`);
        await refreshSnapshot();
        if ($('#settingsModal').classList.contains('open')) renderSettingsModal();
      } catch (err) {
        toast('测试失败：' + (err?.message || err));
      }
      return;
    }

    const setTh = e.target.closest('[data-set-th]');
    if (setTh) {
      const t = THEMES.find(x => x.id === setTh.dataset.setTh);
      if (t) {
        await saveCurrentSettings(c => { c.themeId = t.id; c.colorMode = t.mode; c.customAccent = ''; });
        toast(`已切换全局主题：${t.name}`);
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
    const rstOv = e.target.closest('[data-reset-ov]'); if (rstOv) { const snap = await callBackend('resetStationOverride', { stationId: rstOv.dataset.resetOv }); ui.settingsDraft = JSON.parse(JSON.stringify(snap.settings)); setSnapshot(snap); renderSettingsModal(); toast('已恢复自动识别'); return; }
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
    if (id === 'setDnd') { await saveCurrentSettings(c => { c.dndEnabled = !c.dndEnabled; }); return; }
    if (id === 'setAuto') { await saveCurrentSettings(c => { c.autostartEnabled = !c.autostartEnabled; }); return; }
    if (id === 'setAutoSilent') { await saveCurrentSettings(c => { c.autostartSilent = !c.autostartSilent; }); return; }
    if (id === 'setCloseTray') { await saveCurrentSettings(c => { c.closeToTray = !c.closeToTray; }); return; }
    if (id === 'setMinTray') { await saveCurrentSettings(c => { c.minimizeToTray = !c.minimizeToTray; }); return; }
    if (id === 'btnResetAccent') { await saveCurrentSettings(c => { c.customAccent = ''; }); return; }
    if (id === 'btnSaveSettings') { await saveCurrentSettings(); toast('设置已保存并立即生效'); return; }
    if (id === 'btnCleanupWs' || id === 'sbRetentionBtn') {
      await runGuardedAction('cleanupWorkspaces', e.target, async () => {
        try { const r = await callBackend('cleanupWorkspaces'); if (r?.snapshot) setSnapshot(r.snapshot); toast(`已清理 ${r?.removed || 0} 个过期任务目录`); }
        catch (err) { toast(err?.message || String(err)); }
      });
      return;
    }

    const ci = e.target.closest('[data-ci]');
    if (ci) { const acts = $('#cmdList')._acts || []; $('#cmdModal').classList.remove('open'); acts[+ci.dataset.ci]?.run(); }
  });

  // Live slider, accent input, WYSIWYG toolbar focus preservation & Yunxiao @mention autocomplete
  document.addEventListener('mousedown', e => {
    const pick = e.target.closest('[data-pick-mention]');
    if (pick) {
      e.preventDefault();
      insertMentionMember(Number(pick.dataset.pickMention));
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
  });
  $('#attachTextModal').onclick = e => { if (e.target === $('#attachTextModal')) $('#attachTextModal').classList.remove('open'); };
  $('#editTaskModal').onclick = e => { if (e.target === $('#editTaskModal')) $('#editTaskModal').classList.remove('open'); };
  if (window.matchMedia) {
    window.matchMedia('(prefers-color-scheme: light)').addEventListener('change', () => {
      if (ui.snap?.settings?.colorMode === 'system') applyAppearance(ui.snap.settings);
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
  $('#settingsModal').onclick = e => { if (e.target === $('#settingsModal')) closeSettingsModal(); };
  $('#closeDispatchModal').onclick = $('#cancelDispatch').onclick = () => $('#dispatchModal').classList.remove('open');
  $('#confirmDispatch').onclick = submitDispatch;
  $('#dispatchModal').onclick = e => { if (e.target === $('#dispatchModal')) $('#dispatchModal').classList.remove('open'); };

  async function openQuitPrompt() {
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
    $('#quitModal').classList.add('open');
  }
  $('#qCancel').onclick = () => $('#quitModal').classList.remove('open');
  $('#qKeep').onclick = () => callBackend('confirmQuit', { keepDetachable: true });
  $('#qAbort').onclick = () => callBackend('confirmQuit', { keepDetachable: false });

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
        stSel.innerHTML = statuses.map(s => `<option value="${esc(s.id)}">${esc(s.name)}</option>`).join('');
        const curStLbl = formatSourceStatus(t.sourceStatus, t);
        const match = (prevPicked && statuses.find(s => s.id === prevPicked)) || statuses.find(s => s.id === t.sourceStatusId || s.id === t.sourceStatus || s.name === t.sourceStatus || s.name === curStLbl);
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
    $('#editTaskModal').classList.add('open');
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

  async function refreshDwsStatus() {
    const el = $('#dtDwsText');
    if (el) el.innerHTML = '<i class="s-dot muted" style="margin-right:6px"></i>正在检测本机 dws 通道...';
    try {
      const st = await callBackend('probeDWS');
      ui.dwsStatus = st;
      if (st?.ready) {
        if (el) el.innerHTML = `<i class="s-dot ok" style="margin-right:6px"></i><strong>dws 直发通道就绪</strong> · ${esc(st.corpName || '已登录钉钉')}${st.version ? ` (${esc(st.version)})` : ''}`;
        if ($('#btnDtSend')) $('#btnDtSend').textContent = '确认发送到钉钉';
      } else {
        if (el) el.innerHTML = `<i class="s-dot warn" style="margin-right:6px"></i>${esc(st?.reason || '未检测到 dws，将自动复制并打开钉钉')}`;
        if ($('#btnDtSend')) $('#btnDtSend').textContent = '复制并打开钉钉';
      }
    } catch (err) {
      if (el) el.innerHTML = `<i class="s-dot warn" style="margin-right:6px"></i>检测失败，将使用复制并打开钉钉回退`;
      if ($('#btnDtSend')) $('#btnDtSend').textContent = '复制并打开钉钉';
    }
  }

  function openDingTalkReplyModal(taskId) {
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    ui.dtReplyTaskId = taskId || '';
    const hasGroup = Boolean(t?.sourceChannel && t.source === 'dingtalk_dida');
    ui.dtReplyMode = hasGroup ? 'group' : (t?.sourceRequester ? 'dm' : 'group');
    ui.dtReplyStyle = 'professional';
    $('#dtTargetModeSeg').querySelectorAll('button').forEach(b => b.classList.toggle('active', b.dataset.dtMode === ui.dtReplyMode));
    $('#dtStylePills').querySelectorAll('button').forEach(b => b.classList.toggle('on', b.dataset.dtStyle === ui.dtReplyStyle));
    $('#dtTargetLbl').textContent = ui.dtReplyMode === 'dm' ? '单聊收件人姓名 / 花名' : '目标群聊名称 / 会话 ID';
    $('#btnDtSearchGroup').style.display = ui.dtReplyMode === 'dm' ? 'none' : 'inline-flex';
    $('#dtTargetInput').value = ui.dtReplyMode === 'dm'
      ? (t?.sourceRequester || '')
      : (t?.sourceChannel || t?.dingTalkAnchor || '');
    $('#dtGroupResults').style.display = 'none';
    $('#dtCustomPrompt').value = '';
    $('#dtPolishEngine').textContent = '';
    $('#dtAiTag').checked = false;
    $('#dtReplyText').value = t?.summary || t?.wb || '';
    $('#dtReplySub').textContent = t ? `针对「${t.title}」起草或润色钉钉回复，确认后再发送` : '起草并润色钉钉回复';
    $('#dingTalkReplyModal').classList.add('open');
    refreshDwsStatus();
    setTimeout(() => $('#dtReplyText').focus(), 40);
  }

  async function runDingTalkPolish() {
    const seq = ++ui.polishSeq;
    const reqTaskId = ui.dtReplyTaskId;
    const btn = $('#btnDtPolish');
    const engEl = $('#dtPolishEngine');
    if (btn) { btn.disabled = true; btn.textContent = '润色中...'; }
    if (engEl) engEl.textContent = 'AI 正在润色...';
    try {
      const res = await callBackend('polishDingTalkReply', {
        taskId: reqTaskId,
        draft: $('#dtReplyText').value,
        style: ui.dtReplyStyle,
        customPrompt: $('#dtCustomPrompt').value,
        target: $('#dtTargetInput').value,
      });
      if (seq !== ui.polishSeq || ui.dtReplyTaskId !== reqTaskId || !$('#dingTalkReplyModal')?.classList.contains('open')) return;
      if (res?.reply) $('#dtReplyText').value = res.reply;
      if (engEl) engEl.textContent = res?.engine ? `已润色 · ${res.engine}（${res.styleLabel || ''}）` : '润色完成';
    } catch (err) {
      if (seq !== ui.polishSeq) return;
      if (engEl) engEl.textContent = '';
      toast('润色失败：' + (err?.message || err));
    } finally {
      if (seq === ui.polishSeq && btn) { btn.disabled = false; btn.textContent = 'AI 一键润色'; }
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
    $('#checkpointModal').classList.add('open');
  }

  function renderCheckpointModalBody(preserveCurrentDom) {
    const t = (ui.snap?.tasks || []).find(x => x.id === ui.cpModalTaskId);
    const cp = t?.activeCheckpoint;
    if (!t || !cp) { ui.cpModalTaskId = ''; $('#checkpointModal').classList.remove('open'); return; }
    const cpDeskBtn = $('#btnCpOpenDesktop');
    if (cpDeskBtn) {
      const isDesk = t.bay === 'orca' || t.bay === 't3code';
      cpDeskBtn.style.display = isDesk ? 'inline-flex' : 'none';
      cpDeskBtn.textContent = t.bay === 'orca' ? '在 Orca 桌面端查看' : '在 T3 Code 桌面端查看';
    }
    const recentSteps = (t.steps || []).slice(-4);
    const files = t.files || [];
    const opts = (cp.options && cp.options.length) ? cp.options : ['继续执行', '仅保留本地改动，不推送'];
    const curSel = ui.cpSelectedByTask[t.id] || [];
    const curStaged = ui.cpStagedByTask[t.id] || [];
    const savedText = preserveCurrentDom && $('#cpModalAnswer') ? $('#cpModalAnswer').value : (ui.drafts['cpmodal:' + t.id] || '');
    $('#cpModalBody').innerHTML = `
      <div class="cp-ctx-box">
        <div class="cp-ctx-hd">
          <span>上下文信息（帮助快速判断）</span>
          <span style="font-weight:400;color:var(--text-3)">${esc([t.srcLbl, t.sourceRequester ? '提出人：' + t.sourceRequester : '', t.sourceChannel ? '来源：' + t.sourceChannel : ''].filter(Boolean).join(' · '))}</span>
        </div>
        ${t.description ? `<div style="font-size:11.8px;color:var(--text-2);line-height:1.45;max-height:54px;overflow:hidden">${esc(t.description.slice(0, 220))}${t.description.length > 220 ? '...' : ''}</div>` : ''}
        ${recentSteps.length ? `<div class="cp-ctx-steps">${recentSteps.map(s => `<div><span style="font-family:var(--font-mono);margin-right:6px">[${esc(s.ts)}]</span><strong>${esc(s.kind)}</strong> ${esc(s.title)}</div>`).join('')}</div>` : ''}
        ${files.length ? `<div style="display:flex;gap:5px;flex-wrap:wrap">${files.slice(0, 6).map(f => `<span class="att-pill">${esc(f.name)} ${esc(f.add)} ${esc(f.del)}</span>`).join('')}</div>` : ''}
      </div>

      <div class="cp-prompt-box">
        <p>${parseCode(cp.prompt || '请补充决定或材料以继续推进当前任务。')}</p>
        ${cp.command ? `<div class="step-diff" style="border-radius:6px;border:1px solid var(--line)">${esc(cp.command)}</div>` : ''}
      </div>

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
      </div>

      <div class="s-field">
        <label><span>补充文字说明（可选）</span></label>
        <textarea id="cpModalAnswer" class="native-ta" style="min-height:66px" placeholder="输入额外说明、约束、或者直接 Ctrl+V 粘贴截图...">${esc(savedText)}</textarea>
      </div>

      <div class="cp-drop-zone" id="cpDropZone" data-drop-scope="cp">
        <div class="cp-drop-hint">
          <span>支持拖拽本地文件到此处，或按 <strong>Ctrl+V</strong> 直接粘贴剪贴板截图（只读隔离交付）</span>
          <button class="btn" type="button" data-cp-pick-file="1" style="height:24px;font-size:11.5px">${ICONS.clip}选择文件</button>
          <input type="file" id="cpFilePicker" multiple style="display:none" />
        </div>
        ${renderStagedChips(curStaged, 'cp')}
      </div>`;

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
    if (!t || !cp) { ui.cpModalTaskId = ''; $('#checkpointModal').classList.remove('open'); return; }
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
      $('#checkpointModal').classList.remove('open');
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
        const isImg = mime.startsWith('image/');
        const name = file.name && file.name !== 'image.png' ? file.name : (fallbackName || `screenshot-${new Date().toTimeString().slice(0,8).replace(/:/g,'')}.png`);
        resolve({ name, mimeType: mime, dataBase64: dataUrl, previewUrl: isImg ? dataUrl : '' });
      };
      reader.onerror = () => reject(new Error('读取文件失败'));
      reader.readAsDataURL(file);
    });
  }

  async function addFilesToStaged(fileList, scope) {
    const targetTid = scope === 'cp' ? ui.cpModalTaskId : ui.selectedId;
    if (!targetTid) return;
    const items = [];
    for (const f of fileList) {
      try { items.push(await readFileAsStaged(f)); }
      catch (err) { toast(err?.message || String(err)); }
    }
    if (!items.length) return;
    if (scope === 'cp') {
      ui.cpStagedByTask[targetTid] = [...(ui.cpStagedByTask[targetTid] || []), ...items];
      if (ui.cpModalTaskId === targetTid) renderCheckpointModalBody(true);
      toast(`已添加 ${items.length} 个决策附件`);
    } else {
      ui.composerStaged[targetTid] = [...(ui.composerStaged[targetTid] || []), ...items];
      if (ui.selectedId === targetTid) {
        saveDrafts();
        renderFocus();
      }
      toast(`已暂存 ${items.length} 个附件（点击发送一并交付）`);
    }
  }

  // Global Paste Listener: sanitize rich HTML in WYSIWYG comment editors, or attach screenshots in Checkpoint / Live Composer
  document.addEventListener('paste', async e => {
    const inWysiwyg = e.target?.closest?.('.md-wysiwyg');
    if (inWysiwyg) {
      const plain = e.clipboardData?.getData('text/plain');
      if (typeof plain === 'string' && plain.length) {
        e.preventDefault();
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
    const inCp = $('#checkpointModal')?.classList.contains('open');
    if (inCp) {
      e.preventDefault();
      await addFilesToStaged(files, 'cp');
      return;
    }
    const anyModal = document.querySelector('.modal-layer.open');
    const activeEl = document.activeElement;
    const inOtherField = activeEl && !activeEl.closest?.('#liveComposerBar') && (activeEl.tagName === 'INPUT' || activeEl.tagName === 'TEXTAREA' || activeEl.isContentEditable);
    if (!anyModal && !inOtherField && ui.selectedId && $('#liveComposerBar')) {
      e.preventDefault();
      await addFilesToStaged(files, 'composer');
    }
  });

  // HTML5 Drag & Drop onto Live Composer Bar or Checkpoint Modal Drop Zone
  document.addEventListener('dragover', e => {
    const dz = e.target.closest?.('[data-drop-scope]');
    if (!dz) return;
    e.preventDefault();
    dz.classList.add('is-drop-over');
  });
  document.addEventListener('dragleave', e => {
    const dz = e.target.closest?.('[data-drop-scope]');
    if (dz && !dz.contains(e.relatedTarget)) dz.classList.remove('is-drop-over');
  });
  document.addEventListener('drop', async e => {
    const dz = e.target.closest?.('[data-drop-scope]');
    if (!dz) return;
    e.preventDefault();
    dz.classList.remove('is-drop-over');
    const files = [...(e.dataTransfer?.files || [])];
    if (files.length) await addFilesToStaged(files, dz.dataset.dropScope);
  });

  // Bottom-Right Incoming Task Notification Toast with Customizable Auto-Dismiss & Fly-To-Inbox Pulse (zero full sidebar re-render!)
  function markTasksFresh(ids) {
    ids.forEach(id => {
      const el = document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(id)}"]`);
      if (el) {
        el.classList.remove('is-arrive-pulse');
        void el.offsetWidth;
        el.classList.add('is-arrive-pulse');
        setTimeout(() => el.classList.remove('is-arrive-pulse'), 1500);
      }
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
        <button class="icon-btn" data-it-close="1" style="width:20px;height:20px;font-size:11px" title="收起并进入左侧收件箱">✕</button>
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
        <span style="font-size:11px;color:var(--text-3)">${sec > 0 ? `${sec}s 后自动进入左侧收件箱` : '手动收起进入左侧收件箱'}</span>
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
    let lastTick = performance.now();
    let timerId = 0;
    card._cleanup = () => { closed = true; if (timerId) cancelAnimationFrame(timerId); };

    const dismiss = (openFirst) => {
      if (closed) return;
      closed = true;
      if (timerId) cancelAnimationFrame(timerId);
      const ids = tasks.map(x => x.id);
      if (openFirst) {
        ui.selectedId = first.id;
        activatePanel('tasks');
      }
      card.classList.add('leaving');
      markTasksFresh(ids);
      setTimeout(() => card.remove(), 380);
    };

    card.addEventListener('mouseenter', () => { paused = true; });
    card.addEventListener('mouseleave', () => { paused = false; lastTick = performance.now(); });
    card.addEventListener('click', ev => {
      if (ev.target.closest('[data-it-open]')) { dismiss(true); return; }
      if (ev.target.closest('[data-it-close]')) { dismiss(false); return; }
    });

    if (sec > 0) {
      const bar = card.querySelector('.it-progress-bar');
      const totalMs = sec * 1000;
      const step = now => {
        if (closed) return;
        if (!paused) {
          remainingMs -= (now - lastTick);
          if (bar) bar.style.width = `${Math.max(0, (remainingMs / totalMs) * 100)}%`;
          if (remainingMs <= 0) { dismiss(false); return; }
        }
        lastTick = now;
        timerId = requestAnimationFrame(step);
      };
      timerId = requestAnimationFrame(step);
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
      setTimeout(() => card.remove(), 360);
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
    $('#cmdModal').classList.add('open'); $('#cmdInput').value = '';
    cmdActiveIdx = 0;
    const upd = () => {
      const q = $('#cmdInput').value.trim().toLowerCase();
      const acts = [
        { lbl: '立即同步滴答清单与云效来源', run: () => $('#btnSyncNow').click() },
        { lbl: '重新探测 4 个本地智能体工位', run: () => callBackend('refreshProbes').then(setSnapshot) },
        { lbl: '新建本地临时待办', run: () => $('#btnNewLocal').click() },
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
  $('#cmdModal').onclick = e => { if (e.target === $('#cmdModal')) $('#cmdModal').classList.remove('open'); };
  $('#imageLightboxModal').onclick = e => { if (e.target === $('#imageLightboxModal')) $('#imageLightboxModal').classList.remove('open'); };
  $('#newLocalModal').onclick = e => { if (e.target === $('#newLocalModal')) $('#newLocalModal').classList.remove('open'); };
  $('#closeTaskModal').onclick = e => { if (e.target === $('#closeTaskModal')) $('#closeTaskModal').classList.remove('open'); };
  $('#dingTalkReplyModal').onclick = e => { if (e.target === $('#dingTalkReplyModal')) $('#dingTalkReplyModal').classList.remove('open'); };

  // Interactive Lightbox Controller (Wheel Zoom, Drag-to-Pan, Rotate, 1:1 Actual Size, Double-Click)
  const lbState = { scale: 1, rot: 0, tx: 0, ty: 0, actual: false, dragging: false, sx: 0, sy: 0, bx: 0, by: 0 };
  function applyLbTransform() {
    const img = $('#lbImg');
    if (!img) return;
    img.style.maxWidth = lbState.actual ? 'none' : '92%';
    img.style.maxHeight = lbState.actual ? 'none' : '92%';
    img.style.transform = `translate(${lbState.tx}px, ${lbState.ty}px) scale(${lbState.scale}) rotate(${lbState.rot}deg)`;
    const lbl = $('#lbZoomLbl');
    if (lbl) lbl.textContent = `${Math.round(lbState.scale * 100)}%`;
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
    ui.lbMeta = { localPath: localPath || '', taskId: taskId || '', mediaId: mediaId || '' };
    $('#lbTitle').textContent = title || '图片预览';
    const img = $('#lbImg');
    img.onload = () => {
      const dims = $('#lbDims');
      if (dims && img.naturalWidth) dims.textContent = `${img.naturalWidth} × ${img.naturalHeight} px`;
    };
    img.src = src;
    if (!keepTransform) lbResetView();
    const canOpenLocal = Boolean(localPath || (taskId && mediaId));
    $('#lbOpenLocal').style.display = canOpenLocal ? 'inline-flex' : 'none';
    $('#lbOpenDir').style.display = localPath ? 'inline-flex' : 'none';
    $('#imageLightboxModal').classList.add('open');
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
      applyLbTransform();
    });
    const endPan = () => {
      if (!lbState.dragging) return;
      lbState.dragging = false;
      vp.classList.remove('is-panning');
    };
    vp.addEventListener('pointerup', endPan);
    vp.addEventListener('pointercancel', endPan);
  })();

  document.addEventListener('keydown', e => {
    if ($('#imageLightboxModal')?.classList.contains('open')) {
      if (e.key === 'Escape') { $('#imageLightboxModal').classList.remove('open'); return; }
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
    // Focus trap inside the topmost open modal
    if (e.key === 'Tab') {
      const openModals = [...document.querySelectorAll('.modal-layer.open')];
      const topModal = openModals[openModals.length - 1];
      if (topModal) {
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
    }
    // Command Palette ArrowUp/ArrowDown/Enter keyboard navigation
    if ($('#cmdModal')?.classList.contains('open')) {
      const acts = $('#cmdList')?._acts || [];
      if (e.key === 'ArrowDown' && acts.length) { e.preventDefault(); cmdActiveIdx = (cmdActiveIdx + 1) % acts.length; renderCmdItems(); return; }
      if (e.key === 'ArrowUp' && acts.length) { e.preventDefault(); cmdActiveIdx = (cmdActiveIdx - 1 + acts.length) % acts.length; renderCmdItems(); return; }
      if (e.key === 'Enter' && acts.length) { e.preventDefault(); $('#cmdModal').classList.remove('open'); acts[cmdActiveIdx]?.run(); return; }
    }
    const inMainCmt = e.target.id === 'taskCommentInput' || e.target.id === 'taskCommentWysiwyg';
    const inEditCmt = e.target.id === 'cmtEditInput' || e.target.id === 'cmtEditWysiwyg';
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
    if (e.key === 'Enter' && e.target.id === 'steerInput' && !e.isComposing && e.keyCode !== 229) { e.preventDefault(); $('#btnSteer')?.click(); return; }
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && inMainCmt) {
      closeMentionMenu();
      e.preventDefault(); document.querySelector(`[data-add-comment="${CSS.escape(ui.selectedId)}"]`)?.click(); return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      // Match Escape topmost-first stacking so nested attachTextModal always takes precedence over checkpointModal/dispatchModal
      const ctrlEnterStack = [
        ['attachTextModal', () => $('#confirmAttachText')?.click()],
        ['closeTaskModal', () => $('#confirmCloseTask')?.click()],
        ['checkpointModal', () => submitCheckpointModal()],
        ['dingTalkReplyModal', () => $('#btnDtSend')?.click()],
        ['newLocalModal', () => $('#confirmNewLocal')?.click()],
        ['dispatchModal', () => submitDispatch()],
      ];
      for (const [mid, fn] of ctrlEnterStack) {
        if ($('#' + mid)?.classList.contains('open')) { e.preventDefault(); fn(); return; }
      }
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); $('#openCmd').click(); return; }
    if ((e.ctrlKey || e.metaKey) && e.key === ',') { e.preventDefault(); openSettingsModal(); return; }
    const inField = e.target && (e.target.tagName === 'INPUT' || e.target.tagName === 'TEXTAREA' || e.target.tagName === 'SELECT' || e.target.isContentEditable);
    const anyModal = document.querySelector('.modal-layer.open') || ui.dockPreviewOpen;
    if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && !inField && !anyModal) {
      if (e.key === '1') { e.preventDefault(); activatePanel('tasks'); return; }
      if (e.key === '2') { e.preventDefault(); activatePanel('matrix'); return; }
      if (e.key === '3') { e.preventDefault(); activatePanel('dashboard'); return; }
    }
    if (e.key === 'Escape') {
      if (drag.active || drag.finishTimer) { finishDrag(true); return; }
      if ($('#inlineEditPop')?.classList.contains('open')) { closeInlinePop(); return; }
      if (ui.sortPanelOpen || ui.filterPanelOpen) { closeSidebarPopovers(); return; }
      if (ui.dockPreviewOpen) { closeDockOverlay(); return; }
      // Close ONLY the single topmost modal layer so nested modals (e.g. attachText inside dispatch) never wipe parent input
      const stack = ['attachTextModal', 'closeTaskModal', 'quitModal', 'cmdModal', 'checkpointModal', 'dingTalkReplyModal', 'newLocalModal', 'editTaskModal', 'dispatchModal', 'settingsModal'];
      for (const mid of stack) {
        const el = $('#' + mid);
        if (!el || !el.classList.contains('open')) continue;
        if (mid === 'checkpointModal') {
          if (ui.cpModalTaskId) ui.cpDismissed.add(ui.cpModalTaskId);
          el.classList.remove('open');
        } else if (mid === 'settingsModal') {
          closeSettingsModal();
        } else {
          el.classList.remove('open');
        }
        return;
      }
      return;
    }
    // Keyboard triage (↑/↓ switch sidebar task, Enter dispatches selected inbox task)
    if (!inField && !anyModal && ui.canvasMode === 'focus') {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        const rows = [...document.querySelectorAll('#sbScroll .row-item[data-select]')];
        if (!rows.length) return;
        e.preventDefault();
        const curIdx = rows.findIndex(r => r.dataset.select === ui.selectedId);
        const nextIdx = e.key === 'ArrowDown' ? Math.min(rows.length - 1, curIdx + 1) : Math.max(0, curIdx <= 0 ? 0 : curIdx - 1);
        const targetRow = rows[nextIdx];
        if (targetRow && targetRow.dataset.select !== ui.selectedId) {
          closeMentionMenu(); saveDrafts(); ui.selectedId = targetRow.dataset.select; renderAll();
          document.querySelector(`#sbScroll .row-item[data-select="${CSS.escape(ui.selectedId)}"]`)?.scrollIntoView({ block: 'nearest' });
        }
      } else if (e.key === 'Enter' && ui.selectedId) {
        const cur = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
        if (cur && cur.st === 'inbox') { e.preventDefault(); openDispatchModal([cur.id], 'claude'); }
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
    handle.addEventListener('pointerdown', e => {
      if (e.button !== 0) return;
      resizing = true;
      document.body.classList.add('is-resizing-rail');
      handle.setPointerCapture?.(e.pointerId);
      e.preventDefault();
    });
    document.addEventListener('pointermove', e => {
      if (!resizing) return;
      const scale = Number(getComputedStyle(document.documentElement).getPropertyValue('--font-scale')) || 1;
      const navW = $('#navRail')?.getBoundingClientRect().width || 56;
      lastBase = Math.round(Math.max(240, Math.min(460, (e.clientX - navW) / scale)));
      document.documentElement.style.setProperty('--rail-base', lastBase + 'px');
      if (ui.canvasMode === 'matrix') scheduleMatrixLinks();
    });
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

  async function saveInlineTaskPatch(taskId, patch) {
    const t = (ui.snap?.tasks || []).find(x => x.id === taskId);
    if (!t) return false;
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
      statusId: patch.statusId !== undefined ? patch.statusId : (t.sourceStatusId || ''),
      statusName: patch.statusName !== undefined ? patch.statusName : (t.sourceStatus || ''),
      progress: patch.progress !== undefined ? patch.progress : (t.progress || 0),
      hasProgress: patch.hasProgress !== undefined ? patch.hasProgress : false,
    };
    try {
      const res = await callBackend('editTask', req);
      if (res?.snapshot) setSnapshot(res.snapshot);
      if (res?.syncError) toast('已本地保存，远端同步失败：' + res.syncError);
      else toast(t.source === 'local' ? '已保存修改' : '已保存并双向同步');
      return true;
    } catch (err) {
      toast('保存失败：' + (err?.message || err));
      return false;
    }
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
      let opts = (meta?.statuses || []).map(s => ({ id: s.id, name: s.name }));
      if (!opts.length) {
        if (t.source === 'dida365' || t.source === 'dingtalk_dida') {
          opts = [{ id: 'undone', name: '未完成' }, { id: 'completed', name: '已完成' }, { id: 'abandoned', name: '已放弃' }];
        } else if (t.source === 'local') {
          opts = [{ id: 'inbox', name: '待派发' }, { id: 'done', name: '已完成' }, { id: 'cancelled', name: '已中止' }];
        }
      }
      if (!opts.length) {
        pop.innerHTML = `<div class="inline-pop-hd"><span>切换状态</span></div><div style="font-size:11.5px;color:var(--text-3);padding:4px 2px">暂无可切换工作流状态</div>`;
        positionInlinePop(pop, anchorEl);
        return;
      }
      pop.innerHTML = `<div class="inline-pop-hd"><span>切换状态</span><small>${t.source === 'local' ? '本地' : '双向同步'}</small></div>
        <div class="inline-pop-list">${opts.map(o => {
          const curStLbl = formatSourceStatus(t.sourceStatus, t);
          const active = o.id === t.sourceStatusId || o.id === t.sourceStatus || o.name === t.sourceStatus || o.name === curStLbl;
          return `<button type="button" class="inline-pop-opt ${active ? 'active' : ''}" data-pick-st-id="${esc(o.id)}" data-pick-st-name="${esc(o.name)}"><span>${esc(o.name)}</span>${active ? '<span>✓</span>' : ''}</button>`;
        }).join('')}</div>`;
      positionInlinePop(pop, anchorEl);
      pop.querySelectorAll('[data-pick-st-id]').forEach(btn => {
        btn.onclick = () => {
          closeInlinePop();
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
          } else if (ev.key === 'Escape') { closeInlinePop(); }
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
      const nowD = new Date();
      const todayStr = formatLocalYMD(nowD);
      const tmrD = new Date(nowD.getFullYear(), nowD.getMonth(), nowD.getDate() + 1);
      const tmrStr = formatLocalYMD(tmrD);
      pop.innerHTML = `<div class="inline-pop-hd"><span>修改截止时间</span></div>
        <input class="native-input" id="inlineDueInput" style="height:28px;font-size:12px" value="${esc(t.due || '')}" placeholder="YYYY-MM-DD 或 YYYY-MM-DD HH:MM" />
        <div style="display:flex;gap:5px;flex-wrap:wrap">
          <button type="button" class="btn" data-quick-due="${todayStr}" style="height:24px;padding:0 8px;font-size:11px">今日</button>
          <button type="button" class="btn" data-quick-due="${tmrStr}" style="height:24px;padding:0 8px;font-size:11px">明日</button>
          <button type="button" class="btn" data-quick-due="" style="height:24px;padding:0 8px;font-size:11px">清除</button>
          <button type="button" class="btn primary" id="inlineDueSave" style="height:24px;padding:0 9px;font-size:11px;margin-left:auto">保存</button>
        </div>`;
      positionInlinePop(pop, anchorEl);
      const inp = $('#inlineDueInput');
      if (inp) {
        inp.focus(); inp.select();
        inp.onkeydown = ev => {
          if (ev.isComposing || ev.keyCode === 229) return;
          if (ev.key === 'Enter') { ev.preventDefault(); closeInlinePop(); saveInlineTaskPatch(taskId, { due: inp.value.trim() }); }
          else if (ev.key === 'Escape') closeInlinePop();
        };
      }
      pop.querySelectorAll('[data-quick-due]').forEach(b => {
        b.onclick = () => { closeInlinePop(); saveInlineTaskPatch(taskId, { due: b.dataset.quickDue }); };
      });
      $('#inlineDueSave').onclick = () => { closeInlinePop(); saveInlineTaskPatch(taskId, { due: ($('#inlineDueInput')?.value || '').trim() }); };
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
          if (ev.key === 'Enter') { ev.preventDefault(); commit(); } else if (ev.key === 'Escape') closeInlinePop();
        };
      }
      $('#inlineTagsSave').onclick = commit;
    }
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
        else if (ev.key === 'Escape') { ev.preventDefault(); finish(false); }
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
        else if (ev.key === 'Escape') { ev.preventDefault(); cancel(); }
      };
    }
  });

  // Close inline popover when outer containers scroll (keep open while scrolling inside popover list itself)
  document.addEventListener('scroll', e => {
    if ($('#inlineEditPop')?.classList.contains('open') && !e.target?.closest?.('#inlineEditPop')) {
      closeInlinePop();
    }
  }, true);

  // Matrix Link Hover Sync (deduped) & Scroll/Resize Recalculation
  let lastMatrixHotTid = '';
  function setMatrixHotTid(tid) {
    if (tid === lastMatrixHotTid) return;
    lastMatrixHotTid = tid;
    document.querySelectorAll('#matrixLinksSvg .ml-link-g').forEach(g => g.classList.toggle('is-hot', Boolean(tid && g.dataset.linkTask === tid)));
    document.querySelectorAll('#mainStage .m-pane[data-zoom]').forEach(p => p.classList.toggle('is-link-hot', Boolean(tid && p.dataset.zoom === tid)));
  }
  $('#sbScroll')?.addEventListener('scroll', () => { if (ui.canvasMode === 'matrix') scheduleMatrixLinks(); }, { passive: true });
  window.addEventListener('resize', () => {
    closeInlinePop();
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
      refreshSnapshot().then(() => showIncomingToast(payload.tasks, payload.timeoutSec));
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
      const editingCmtNow = isInlineTextEditing() || activeId === 'cmtEditInput' || activeId === 'cmtEditWysiwyg' || activeId === 'taskCommentInput' || activeId === 'taskCommentWysiwyg' || activeId === 'steerInput' || activeId === 'cpAnswerInput' || activeId === 'wbEditInput' || activeId === 'rwFeedbackInput' || activeId === 'liveModel' || activeId === 'liveEffort' || activeId === 'liveMode' || activeId === 'liveSandbox';
      if (ui.canvasMode === 'focus' && ui.selectedId === tid && !editingCmtNow) {
        saveDrafts();
        renderFocus();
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
          toast('另有智能体触发卡点待确认，可点击弹窗顶部编号切换');
          return;
        }
        if (document.querySelector('.modal-layer.open')) {
          toast('智能体触发卡点待确认，关闭当前弹窗后可立即处理');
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
      else { clearTimeout(refreshTimer); refreshSnapshot(); if (ui.canvasMode === 'matrix') scheduleMatrixLinks(); }
      return;
    }
    if (event === 'window:filedrop' && payload?.paths?.length) {
      const targetId = $('#dispatchModal')?.classList.contains('open') && ui.pfOrder[0]
        ? ui.pfOrder[0]
        : ($('#checkpointModal')?.classList.contains('open') && ui.cpModalTaskId ? ui.cpModalTaskId : ui.selectedId);
      if (!targetId) return;
      callBackend('attachFilePaths', { taskId: targetId, paths: payload.paths })
        .then(r => {
          if (r?.snapshot) {
            setSnapshot(r.snapshot);
            if ($('#dispatchModal')?.classList.contains('open')) renderDispatchModal();
            toast(`已拖入 ${payload.paths.length} 个只读附件`);
          }
        })
        .catch(err => toast('拖入附件失败：' + (err?.message || err)));
      return;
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
        if (subEl) subEl.textContent = `${t.bayName || t.srcLbl} · ${payload.title}`;
        if (ui.canvasMode === 'focus' && ui.selectedId === t.id) {
          if (wasStalled) {
            const tagEl = document.querySelector('#mainStage .session-bar .sb-tag');
            if (tagEl) { tagEl.classList.remove('warn'); tagEl.textContent = `${t.bayName || t.srcLbl} · ${t.phase || ST_LBL[t.st] || t.st}`; }
            const dotEl = document.querySelector('#mainStage .session-bar .s-dot');
            if (dotEl && t.st === 'running') { dotEl.className = 's-dot run pulse'; }
          }
          const sc = $('#streamScroll');
          const nearBottom = !sc || (sc.scrollHeight - sc.scrollTop - sc.clientHeight < 48);
          const spine = $('#traceSpine');
          if (spine) {
            if (ui.rawView) {
              const rawEl = spine.querySelector('.raw-log');
              if (rawEl) {
                rawEl.textContent = t.steps.map(s => `[${s.ts}] [${s.kind}] ${s.title}${s.raw ? '\n' + s.raw : ''}`).join('\n') + (t.st === 'running' ? ' ▍' : '');
              } else {
                spine.innerHTML = renderStepsHTML(t);
              }
            } else {
              spine.querySelectorAll('.blink-cur').forEach(c => c.remove());
              if (t.steps.length === 1) spine.innerHTML = renderOneStepHTML(payload, t.st === 'running');
              else spine.insertAdjacentHTML('beforeend', renderOneStepHTML(payload, t.st === 'running'));
              while (spine.children.length > 150) spine.firstElementChild.remove();
            }
          }
          ui.lastFocusSig = `${ui.canvasMode}|${ui.rawView}|${computeSelectedTaskSig(t)}`;
          if (sc && nearBottom) sc.scrollTop = sc.scrollHeight;
        } else if (ui.canvasMode === 'matrix') {
          // Incremental DOM update inside matrix pane: preserves scroll & avoids resetting SVG SMIL animations
          const bodyEl = document.querySelector(`#mainStage .m-pane[data-zoom="${CSS.escape(t.id)}"] .m-pane-body`);
          if (bodyEl) {
            bodyEl.innerHTML = (t.steps || []).slice(-6).map((s, i, a) => `<div><span style="color:var(--text-3)">[${esc(s.kind)}]</span> ${esc(s.title)}${i === a.length - 1 && t.st === 'running' ? '<span class="blink-cur"></span>' : ''}</div>`).join('');
          } else {
            const top4 = (ui.snap.tasks || []).filter(x => x.st === 'needs_me' || x.st === 'running' || x.st === 'review' || x.st === 'paused').slice(0, 4);
            if (top4.some(x => x.id === t.id)) renderMatrix();
          }
        }
        return;
      }
    }
    if (document.documentElement.dataset.winHidden === 'true') return;
    clearTimeout(refreshTimer);
    refreshTimer = setTimeout(refreshSnapshot, 180);
  };

  setInterval(() => {
    if (document.documentElement.dataset.winHidden === 'true') return;
    $('#sbClock').textContent = new Date().toTimeString().slice(0, 5);
    (ui.snap?.tasks || []).forEach(t => {
      if (t.st === 'running') {
        t.sec = (t.sec || 0) + 1;
        document.querySelectorAll(`[data-tm="${CSS.escape(t.id)}"]`).forEach(el => { if (!t.stalled) el.textContent = fmt(t.sec); });
      }
    });
  }, 1000);

  window.addEventListener('focus', () => {
    if (ui.pendingRefreshTaskId) {
      const tid = ui.pendingRefreshTaskId;
      ui.pendingRefreshTaskId = '';
      ensureTaskMeta(tid, true);
    }
  });

  refreshSnapshot();
  loadAppInfo();
  // Quiet background update check 5s after boot (never blocks UI or shows errors when offline)
  setTimeout(() => { if (!ui.updateInfo) runCheckUpdate(true); }, 5000);
})();
