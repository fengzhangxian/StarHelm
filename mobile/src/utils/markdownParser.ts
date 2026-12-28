import {
  isBareImageUrl,
  isDirectImageUrl,
  isLikelyLocalFilePath,
  isProxyImageUrl,
  parseLocalFileRef,
} from './fileRef.ts';

export type InlineToken =
  | { type: 'text'; text: string }
  | { type: 'code'; code: string }
  | { type: 'bold'; children: InlineToken[] }
  | { type: 'italic'; children: InlineToken[] }
  | { type: 'strike'; children: InlineToken[] }
  | { type: 'link'; label: InlineToken[]; href: string }
  | { type: 'file'; label: string; path: string; line?: string; isHtml: boolean; isImage: boolean }
  | { type: 'image'; alt: string; target: string; speculative?: boolean }
  | { type: 'mention'; text: string };

export interface MarkdownListItem {
  text: string;
  checked?: boolean;
  num?: string;
  sub?: MarkdownListItem[];
}

export type MarkdownBlock =
  | { type: 'heading'; level: number; text: string }
  | { type: 'code'; lang: string; code: string }
  | { type: 'quote'; blocks: MarkdownBlock[] }
  | { type: 'list'; ordered: boolean; items: MarkdownListItem[] }
  | { type: 'table'; headers: string[]; rows: string[][] }
  | { type: 'image'; alt: string; target: string }
  | { type: 'hr' }
  | { type: 'paragraph'; text: string };

/**
 * Restores newlines in flattened single-line Markdown summaries (mirrors desktop `normalizeFlattenedMarkdown`).
 */
export function normalizeFlattenedMarkdown(raw: string): string {
  const s = String(raw || '').replace(/\r\n/g, '\n');
  if (!s || s.includes('\n')) return s;
  if (!/(?:^|\s)(?:#{1,6}\s|---\s|\*\*\s|•\s|\d+\.\s)/.test(s)) return s;
  return s
    .replace(/\s+---\s+/g, '\n\n---\n\n')
    .replace(/\s+(#{1,6}\s+)/g, '\n\n$1')
    .replace(/^(#{1,6}\s+[^\s]{1,28})\s{2,}(.+)$/, '$1\n\n$2')
    .replace(/\s+[-•]\s+(?=[`*\[A-Za-z\u4e00-\u9fa5])/g, '\n- ');
}

function normalizeInlineHtml(src: string): string {
  if (!src.includes('<')) return src;
  return src
    .replace(/<img\b([^>]*?)\/?>/gi, (full, attrs) => {
      const srcM = String(attrs || '').match(/\bsrc\s*=\s*(?:"([^"]+)"|'([^']+)'|([^\s>]+))/i);
      const url = (srcM?.[1] || srcM?.[2] || srcM?.[3] || '').trim();
      if (!url) return full;
      const altM = String(attrs || '').match(/\balt\s*=\s*(?:"([^"]*)"|'([^']*)')/i);
      const alt = (altM?.[1] || altM?.[2] || '图片').trim();
      return `![${alt}](${url})`;
    })
    .replace(/<br\s*\/?>/gi, '\n')
    .replace(/<(?:strong|b)>([\s\S]*?)<\/(?:strong|b)>/gi, '**$1**')
    .replace(/<(?:em|i)>([\s\S]*?)<\/(?:em|i)>/gi, '*$1*')
    .replace(/<(?:del|s)>([\s\S]*?)<\/(?:del|s)>/gi, '~~$1~~')
    .replace(/<code>([^<\n]+)<\/code>/gi, '`$1`')
    .replace(/<a\s+[^>]*href=["']([^"']+)["'][^>]*>([\s\S]*?)<\/a>/gi, '[$2]($1)');
}

function isMdTableSepLine(line: string): boolean {
  const t = line.trim();
  if (!t || !t.includes('-')) return false;
  return /^\|?\s*:?-{2,}:?\s*(?:\|\s*:?-{2,}:?\s*)+\|?$/.test(t) || /^\|?\s*:?-{2,}:?\s*\|$/.test(t);
}

function splitTableRow(rawRow: string): string[] {
  const s = rawRow.trim().replace(/^\|/, '').replace(/(^|[^\\])\|$/, '$1');
  const cells: string[] = [];
  let cur = '';
  let inCode = false;
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (ch === '\\' && s[i + 1] === '|') {
      cur += '|';
      i++;
      continue;
    }
    if (ch === '`') inCode = !inCode;
    if (ch === '|' && !inCode) {
      cells.push(cur.trim());
      cur = '';
    } else {
      cur += ch;
    }
  }
  cells.push(cur.trim());
  return cells;
}

function indentWidth(line: string): number {
  const m = line.match(/^(\s*)/);
  return m ? m[1].replace(/\t/g, '  ').length : 0;
}

/**
 * Extracts the pure URL or local file path from a Markdown image destination `(...)`,
 * handling `<path with spaces.png>`, optional trailing titles (`"title"` / `'title'`), and surrounding whitespace.
 */
export function cleanMarkdownImageTarget(raw: string): string {
  const s = String(raw || '').trim();
  if (!s) return '';
  if (s.startsWith('<')) {
    const gt = s.indexOf('>');
    if (gt > 1) return s.slice(1, gt).trim();
  }
  // Strip optional Markdown title: `path/to/img.png "title"` or `path/to/img.png 'title'`
  const m = s.match(/^(.+?)\s+(?:"[^"]*"|'[^']*')\s*$/);
  if (m && m[1]) {
    return m[1].trim();
  }
  return s;
}

const STANDALONE_IMG_RE =
  /^!\[([^\]]{0,240})\]\((?:<([^>\n]+)>|([^()\n]*(?:\([^()\n]*\)[^()\n]*)*))\)$/;
const STANDALONE_WIKI_IMG_RE = /^!\[\[([^\]|\n]+?)(?:\|([^\]\n]*))?\]\]$/;
const STANDALONE_HTML_IMG_RE =
  /^<img\b[^>]*\bsrc\s*=\s*(?:"([^"]+)"|'([^']+)'|([^\s>]+))[^>]*\/?>$/i;
const STANDALONE_DT_IMG_RE = /^\[([^\]]*?(?:图片|image|\.png|\.jpe?g|\.webp|\.gif)[^\]]*)\]\(\s*mediaId\s*=\s*([^)\s]+)\s*\)$/i;
const STANDALONE_BARE_IMG_RE = /^`?((?:file:\/\/\/|[A-Za-z]:[\\/]|\/(?:Users|home|tmp|var|opt|Volumes)\/)[^\s<>`"]+\.(?:png|jpe?g|webp|gif|bmp|svg|avif))`?$/i;
const INTERNAL_DT_ANCHOR_LINE_RE = /^dingtalk:[A-Za-z0-9+/=_-]+:[A-Za-z0-9+/=_-]+$/;

function parseListItemText(raw: string): MarkdownListItem {
  const chk = raw.match(/^\[([ xX])\]\s+([\s\S]*)$/);
  if (chk) {
    return { text: chk[2], checked: chk[1].toLowerCase() === 'x' };
  }
  return { text: raw };
}

const MAX_PARSER_CACHE_INPUT_LEN = 32768;
const MD_BLOCKS_CACHE_CAP = 256;
const INLINE_TOKENS_CACHE_CAP = 512;
const STRIP_PREVIEW_CACHE_CAP = 512;
const TERM_SEGMENTS_CACHE_CAP = 256;

const mdBlocksCache = new Map<string, MarkdownBlock[]>();
const inlineTokensCache = new Map<string, InlineToken[]>();
const stripPreviewCache = new Map<string, string>();
const termSegmentsCache = new Map<string, TerminalSegment[]>();

function lruGet<V>(cache: Map<string, V>, key: string): V | undefined {
  const hit = cache.get(key);
  if (hit === undefined) return undefined;
  cache.delete(key);
  cache.set(key, hit);
  return hit;
}

function lruSet<V>(cache: Map<string, V>, key: string, value: V, maxSize: number): void {
  if (cache.has(key)) {
    cache.delete(key);
  } else if (cache.size >= maxSize) {
    const oldest = cache.keys().next().value;
    if (oldest !== undefined) cache.delete(oldest);
  }
  cache.set(key, value);
}

const MOBILE_DOC_FENCE_LANGS = new Set(['markdown', 'md', 'mdx', 'rmd', 'text', 'txt', 'plain', 'plaintext']);

interface ParsedFenceOpen {
  indent: number;
  ch: string;
  len: number;
  lang: string;
}

interface ParsedFenceClose {
  indent: number;
  ch: string;
  len: number;
}

function leadingFenceIndent(s: string): number {
  let w = 0;
  for (let k = 0; k < s.length; k++) {
    const c = s.charCodeAt(k);
    if (c === 32) w++;
    else if (c === 9) w += 4;
    else break;
  }
  return w;
}

function parseMobileFenceOpen(ln: string): ParsedFenceOpen | null {
  const m = ln.match(/^(\s*)(`{3,}|~{3,})([^`~]*)$/);
  if (!m) return null;
  const lang = m[3].trim().split(/\s+/)[0].replace(/[^a-zA-Z0-9_+#.-]/g, '');
  return { indent: leadingFenceIndent(m[1]), ch: m[2][0], len: m[2].length, lang };
}

function parseMobileFenceClose(ln: string): ParsedFenceClose | null {
  const m = ln.match(/^([ \t]*)(`{3,}|~{3,})[ \t]*$/);
  if (!m) return null;
  return { indent: leadingFenceIndent(m[1]), ch: m[2][0], len: m[2].length };
}

function hasMobileNetFenceClosers(lines: string[], startIdx: number, ch: string, minLen: number, need: number): boolean {
  if (need <= 0) return true;
  let bal = 0;
  for (let k = startIdx; k < lines.length; k++) {
    const cm = parseMobileFenceClose(lines[k]);
    if (cm) {
      if (cm.ch === ch && cm.len >= minLen) {
        bal++;
        if (bal >= need) return true;
      }
      continue;
    }
    const om = parseMobileFenceOpen(lines[k]);
    if (om && om.lang && om.ch === ch && om.len >= minLen) bal--;
  }
  return false;
}

export function parseMarkdownBlocks(raw: string, opts?: { skipCache?: boolean }): MarkdownBlock[] {
  const cacheKey = String(raw || '');
  const useCache = !opts?.skipCache && cacheKey.length <= MAX_PARSER_CACHE_INPUT_LEN;
  if (useCache) {
    const cached = lruGet(mdBlocksCache, cacheKey);
    if (cached) return cached;
  }
  const normalized = normalizeFlattenedMarkdown(cacheKey).replace(
    /\[([^\]]*)\]\s*\n\s*\(\s*((?:mediaId|fileId)\s*=\s*[^)\s]+)\s*\)/gi,
    '[$1]($2)',
  );
  const lines = normalized.split('\n');
  const blocks: MarkdownBlock[] = [];
  let i = 0;

  const isUL = (s: string) => /^\s*[-*+•]\s+/.test(s);
  const isOL = (s: string) => /^\s*\d+[.)]\s+/.test(s);

  while (i < lines.length) {
    const line = lines[i];
    const trimmed = line.trim();

    if (!trimmed) {
      i++;
      continue;
    }

    // Hide internal DingTalk sync anchor IDs (e.g. dingtalk:cid...:msg...) just like Desktop UI
    if (INTERNAL_DT_ANCHOR_LINE_RE.test(trimmed)) {
      i++;
      continue;
    }

    // Fenced code block (``` or ```` or ~~~), supporting nested same-length fences inside ```markdown / indented blocks
    const fenceOpen = parseMobileFenceOpen(line);
    if (fenceOpen) {
      const fenceChar = fenceOpen.ch;
      const fenceLen = fenceOpen.len;
      const lang = fenceOpen.lang;
      const isDoc = MOBILE_DOC_FENCE_LANGS.has(lang.toLowerCase());
      const nested: { ch: string; len: number; indent: number }[] = [];
      const codeLines: string[] = [];
      i++;
      while (i < lines.length) {
        const curLn = lines[i];
        const cm = parseMobileFenceClose(curLn);
        if (cm && cm.ch === fenceChar && cm.len >= fenceLen) {
          if (nested.length > 0) {
            const top = nested[nested.length - 1];
            if (cm.ch === top.ch && cm.len >= top.len && hasMobileNetFenceClosers(lines, i + 1, fenceChar, fenceLen, nested.length)) {
              nested.pop();
              codeLines.push(curLn);
              i++;
              continue;
            }
            i++;
            break;
          }
          if (cm.indent > fenceOpen.indent && hasMobileNetFenceClosers(lines, i + 1, fenceChar, fenceLen, 2)) {
            nested.push({ ch: cm.ch, len: cm.len, indent: cm.indent });
            codeLines.push(curLn);
            i++;
            continue;
          }
          i++;
          break;
        }
        const om = parseMobileFenceOpen(curLn);
        if (om && om.lang && om.ch === fenceChar && om.len >= fenceLen && (isDoc || om.indent > fenceOpen.indent)) {
          if (hasMobileNetFenceClosers(lines, i + 1, fenceChar, fenceLen, nested.length + 2)) {
            nested.push({ ch: om.ch, len: om.len, indent: om.indent });
          }
        }
        codeLines.push(curLn);
        i++;
      }
      const hasNonBlankCode = codeLines.some(l => l.trim() !== '');
      if (lang || hasNonBlankCode) {
        blocks.push({ type: 'code', lang, code: codeLines.join('\n') });
      }
      continue;
    }

    // Horizontal rule
    if (/^([-*_])\1{2,}$/.test(trimmed)) {
      blocks.push({ type: 'hr' });
      i++;
      continue;
    }

    // Heading (# .. ######)
    const headMatch = trimmed.match(/^(#{1,6})\s+(.+?)\s*#*$/);
    if (headMatch) {
      blocks.push({ type: 'heading', level: headMatch[1].length, text: headMatch[2].trim() });
      i++;
      continue;
    }

    // Standalone image block: ![alt](target), ![[obsidian.png]], <img src="...">, [图片消息](mediaId=...), or standalone local image path
    const imgMatch = trimmed.match(STANDALONE_IMG_RE);
    const imgTarget = cleanMarkdownImageTarget(imgMatch?.[2] || imgMatch?.[3] || '');
    if (imgMatch && imgTarget) {
      blocks.push({ type: 'image', alt: imgMatch[1].trim() || '图片', target: imgTarget });
      i++;
      continue;
    }
    const wikiImgMatch = trimmed.match(STANDALONE_WIKI_IMG_RE);
    if (wikiImgMatch && wikiImgMatch[1]) {
      const target = wikiImgMatch[1].trim();
      const alias = (wikiImgMatch[2] || '').trim();
      const ref = parseLocalFileRef(target);
      if (ref.isImage || /\.(?:png|jpe?g|webp|gif|bmp|svg|ico|avif)$/i.test(target)) {
        const alt = alias && !/^\d+(?:x\d+)?$/i.test(alias) ? alias : ref.baseName || '图片';
        blocks.push({ type: 'image', alt, target });
        i++;
        continue;
      }
    }
    const htmlImgMatch = trimmed.match(STANDALONE_HTML_IMG_RE);
    if (htmlImgMatch) {
      const url = (htmlImgMatch[1] || htmlImgMatch[2] || htmlImgMatch[3] || '').trim();
      const altM = trimmed.match(/\balt\s*=\s*(?:"([^"]*)"|'([^']*)')/i);
      const alt = (altM?.[1] || altM?.[2] || '图片').trim();
      if (url) {
        blocks.push({ type: 'image', alt, target: url });
        i++;
        continue;
      }
    }
    const dtImgMatch = trimmed.match(STANDALONE_DT_IMG_RE);
    if (dtImgMatch && dtImgMatch[2]) {
      blocks.push({
        type: 'image',
        alt: dtImgMatch[1].trim() || '钉钉图片',
        target: `dingtalk-media://${dtImgMatch[2].trim()}`,
      });
      i++;
      continue;
    }
    const bareImgMatch = trimmed.match(STANDALONE_BARE_IMG_RE);
    if (bareImgMatch && bareImgMatch[1]) {
      const ref = parseLocalFileRef(bareImgMatch[1]);
      blocks.push({ type: 'image', alt: ref.baseName, target: ref.filePart });
      i++;
      continue;
    }

    // Blockquote (recursive inner blocks!)
    if (trimmed.startsWith('>')) {
      const qLines: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith('>')) {
        qLines.push(lines[i].trim().replace(/^>\s?/, ''));
        i++;
      }
      blocks.push({ type: 'quote', blocks: parseMarkdownBlocks(qLines.join('\n'), opts) });
      continue;
    }

    // Markdown GFM table
    if (trimmed.includes('|') && i + 1 < lines.length && isMdTableSepLine(lines[i + 1])) {
      const headers = splitTableRow(trimmed);
      i += 2;
      const rows: string[][] = [];
      while (i < lines.length && lines[i].trim().includes('|') && lines[i].trim() !== '') {
        rows.push(splitTableRow(lines[i]));
        i++;
      }
      blocks.push({ type: 'table', headers, rows });
      continue;
    }

    // Ordered or unordered list with nested sub-items
    if (isUL(line) || isOL(line)) {
      const ordered = isOL(line);
      const baseIndent = indentWidth(line);
      const items: MarkdownListItem[] = [];

      while (i < lines.length) {
        const cur = lines[i];
        const ct = cur.trim();
        if (!ct) break;
        const ind = indentWidth(cur);

        if (ordered && isOL(cur) && ind <= baseIndent + 1) {
          const m = ct.match(/^(\d+)[.)]\s+([\s\S]*)$/);
          if (m) {
            const it = parseListItemText(m[2]);
            it.num = m[1];
            it.sub = [];
            items.push(it);
          }
          i++;
        } else if (!ordered && isUL(cur) && ind <= baseIndent + 1) {
          const it = parseListItemText(ct.replace(/^[-*+•]\s+/, ''));
          it.sub = [];
          items.push(it);
          i++;
        } else if ((isUL(cur) || isOL(cur)) && ind > baseIndent + 1 && items.length > 0) {
          const subRaw = ct.replace(/^(?:[-*+•]|\d+[.)])\s+/, '');
          const subIt = parseListItemText(subRaw);
          if (isOL(cur)) {
            const nm = ct.match(/^(\d+)[.)]\s+/);
            if (nm) subIt.num = nm[1];
          }
          items[items.length - 1].sub!.push(subIt);
          i++;
        } else {
          break;
        }
      }
      blocks.push({ type: 'list', ordered, items });
      continue;
    }

    // Paragraph (stop cleanly at any block starter including table & standalone image!)
    const pLines: string[] = [trimmed];
    i++;
    while (i < lines.length) {
      const nextRaw = lines[i];
      const next = nextRaw.trim();
      if (
        !next ||
        /^(`{3,}|~{3,})/.test(next) ||
        /^#{1,6}\s+/.test(next) ||
        next.startsWith('>') ||
        isUL(nextRaw) ||
        isOL(nextRaw) ||
        /^([-*_])\1{2,}$/.test(next) ||
        STANDALONE_IMG_RE.test(next) ||
        STANDALONE_HTML_IMG_RE.test(next) ||
        STANDALONE_DT_IMG_RE.test(next) ||
        STANDALONE_BARE_IMG_RE.test(next) ||
        INTERNAL_DT_ANCHOR_LINE_RE.test(next) ||
        (next.includes('|') && i + 1 < lines.length && isMdTableSepLine(lines[i + 1]))
      ) {
        break;
      }
      pLines.push(next);
      i++;
    }
    blocks.push({ type: 'paragraph', text: pLines.join('\n') });
  }

  if (useCache) {
    lruSet(mdBlocksCache, cacheKey, blocks, MD_BLOCKS_CACHE_CAP);
  }
  return blocks;
}

/**
 * Matches a balanced parenthesis URL/path inside `(...)` starting at `startIdx` (index of `(`).
 */
function matchBalancedParens(src: string, startIdx: number): number {
  if (src[startIdx] !== '(') return -1;
  let depth = 0;
  for (let i = startIdx; i < src.length; i++) {
    const ch = src[i];
    if (ch === '\n') return -1;
    if (ch === '(') depth++;
    else if (ch === ')') {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

/**
 * Matches closing `]` for `[` starting at `startIdx`, skipping nested `[...]` and inline `` `...` ``.
 */
function matchBracketLabel(src: string, startIdx: number): number {
  if (src[startIdx] !== '[') return -1;
  let depth = 0;
  let inCode = false;
  for (let i = startIdx; i < src.length; i++) {
    const ch = src[i];
    if (ch === '\n') return -1;
    if (ch === '\\' && i + 1 < src.length) {
      i++;
      continue;
    }
    if (ch === '`') {
      inCode = !inCode;
      continue;
    }
    if (inCode) continue;
    if (ch === '[') depth++;
    else if (ch === ']') {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

const BARE_URL_STICKY_RE = /https?:\/\/[^\s<>)"'\]，。；！？、（）【】《》\u4e00-\u9fa5]+/y;
const BARE_WIN_PATH_STICKY_RE = /[A-Za-z]:[\\/][^\s<>`"'()[\]{},;，；。！？]+/y;
const BARE_UNIX_PATH_STICKY_RE = /\/(?:Users|home|tmp|var|opt|Volumes|workspace)\/[^\s<>`"'()[\]{},;，；。！？]+/y;
const BARE_REL_PATH_STICKY_RE = /(?:\.\.?[\\/])?(?:[A-Za-z0-9_\u4e00-\u9fa5.-]+[\\/])+[A-Za-z0-9_\u4e00-\u9fa5.-]+\.[A-Za-z0-9]{1,8}(?::\d+(?:[-:]\d+)?)?(?:#L\d+(?:-L?\d+)?)?/y;
const DINGTALK_PLAIN_FILE_STICKY_RE = /\[(?:文件|附件)\][ \t]+([^\r\n\s](?:[^\r\n]{0,160}?[^\r\n\s])?)[ \t]+fileId[:：=][ \t]*([A-Za-z0-9@$_=+/\-.]+)/y;
const DINGTALK_PLAIN_MEDIA_STICKY_RE = /\[(图片|视频|语音)(?:消息)?\][ \t]*(?:([^\r\n\s](?:[^\r\n]{0,100}?[^\r\n\s])?)[ \t]+)?mediaId[:：=][ \t]*([A-Za-z0-9@$_=+/\-.]+)/y;
const MENTION_STICKY_RE = /@[\u4e00-\u9fa5A-Za-z0-9_.-]{1,24}/y;

function execStickyAt(re: RegExp, text: string, idx: number): RegExpExecArray | null {
  re.lastIndex = idx;
  return re.exec(text);
}

function hasPathSepBeforeBreak(text: string, start: number): boolean {
  const limit = Math.min(text.length, start + 128);
  for (let k = start; k < limit; k++) {
    const c = text.charCodeAt(k);
    if (c === 47 || c === 92) return true; // '/' or '\\'
    if (c <= 32 || c === 40 || c === 41 || c === 91 || c === 93 || c === 60 || c === 62 || c === 96 || c === 34 || c === 39) {
      return false;
    }
  }
  return false;
}

/**
 * Full recursive inline Markdown tokenizer.
 * Properly handles nested formatting like `**完成 `foo.go` 修复**`, `[**doc.md**](file:///...)`,
 * `__bold__`, `*italic*`, `~~strike~~`, inline images, DingTalk media/file tokens, bare URLs,
 * and clickable local file/HTML/image paths.
 */
export function parseInlineTokens(raw: string, depth = 0, opts?: { skipCache?: boolean }): InlineToken[] {
  const rawStr = String(raw || '');
  const useCache = !opts?.skipCache && depth === 0 && rawStr.length <= MAX_PARSER_CACHE_INPUT_LEN;
  if (useCache) {
    const cached = lruGet(inlineTokensCache, rawStr);
    if (cached) return cached;
  }
  const text = depth === 0 ? normalizeInlineHtml(rawStr) : rawStr;
  const hasPathSep = text.includes('/') || text.includes('\\');
  const tokens: InlineToken[] = [];
  let buf = '';
  let i = 0;

  const flushText = () => {
    if (buf) {
      tokens.push({ type: 'text', text: buf });
      buf = '';
    }
  };

  while (i < text.length) {
    const ch = text[i];

    // Escaped markdown punctuation (\*, \_, \[, \], \`, \\)
    if (ch === '\\' && i + 1 < text.length && /[\\`*_{}[\]()#+\-.!~|]/.test(text[i + 1])) {
      buf += text[i + 1];
      i += 2;
      continue;
    }

    // Inline code span `...` (or ``...``)
    if (ch === '`') {
      let ticks = 1;
      while (text[i + ticks] === '`') ticks++;
      const delim = '`'.repeat(ticks);
      const end = text.indexOf(delim, i + ticks);
      if (end > i + ticks) {
        const inner = text.slice(i + ticks, end);
        if (!inner.includes('\n')) {
          flushText();
          const trimmedCode = inner.trim();
          if (isLikelyLocalFilePath(trimmedCode)) {
            const ref = parseLocalFileRef(trimmedCode);
            const hasPathSep =
              /[\\/]/.test(ref.filePart) ||
              /^file:\/\//i.test(trimmedCode) ||
              /^[A-Za-z]:/.test(ref.filePart);
            // Bare example image filenames in backticks (e.g. `data.png`, `avatar.webp` in API specs)
            // are prose/code identifiers, NOT real local image attachments!
            if (ref.isImage && !hasPathSep) {
              tokens.push({ type: 'code', code: inner });
            } else {
              tokens.push({
                type: 'file',
                label: ref.linePart ? `${ref.baseName}:${ref.linePart}` : ref.baseName,
                path: ref.filePart,
                line: ref.linePart || undefined,
                isHtml: ref.isHtml,
                isImage: ref.isImage,
              });
            }
          } else {
            tokens.push({ type: 'code', code: inner });
          }
          i = end + ticks;
          continue;
        }
      }
    }

    // Inline Obsidian wiki-image ![[path.png]] or ![[path.png|500]]
    if (ch === '!' && text[i + 1] === '[' && text[i + 2] === '[') {
      const endWiki = text.indexOf(']]', i + 3);
      if (endWiki > i + 3) {
        const inner = text.slice(i + 3, endWiki);
        const [rawTgt, rawAlias = ''] = inner.split('|');
        const target = rawTgt.trim();
        const ref = parseLocalFileRef(target);
        if (target && (ref.isImage || /\.(?:png|jpe?g|webp|gif|bmp|svg|ico|avif)$/i.test(target))) {
          const alias = rawAlias.trim();
          const alt = alias && !/^\d+(?:x\d+)?$/i.test(alias) ? alias : ref.baseName || '图片';
          flushText();
          tokens.push({ type: 'image', alt, target });
          i = endWiki + 2;
          continue;
        }
      }
    }

    // Inline image ![alt](target)
    if (ch === '!' && text[i + 1] === '[') {
      const rb = matchBracketLabel(text, i + 1);
      if (rb > i + 1 && text[rb + 1] === '(') {
        const rp = matchBalancedParens(text, rb + 1);
        if (rp > rb + 1) {
          const alt = text.slice(i + 2, rb).trim();
          const target = cleanMarkdownImageTarget(text.slice(rb + 2, rp));
          if (target) {
            flushText();
            tokens.push({ type: 'image', alt: alt || '图片', target });
            i = rp + 1;
            continue;
          }
        }
      }
    }

    // Plain DingTalk file/media token `[文件] name fileId: xxx` or `[图片] mediaId: xxx`
    if (ch === '[') {
      const fm = execStickyAt(DINGTALK_PLAIN_FILE_STICKY_RE, text, i);
      if (fm) {
        flushText();
        const fname = fm[1].trim();
        const fid = fm[2].trim().replace(/[.,;。，；)\]]+$/, '');
        const ref = parseLocalFileRef(fname);
        tokens.push({
          type: 'file',
          label: fname || '钉钉文件',
          path: `dingtalk-file://fileId:${fid}`,
          isHtml: ref.isHtml,
          isImage: false,
        });
        i += fm[0].length;
        continue;
      }
      const mm = execStickyAt(DINGTALK_PLAIN_MEDIA_STICKY_RE, text, i);
      if (mm) {
        flushText();
        const kindLbl = mm[1];
        const mid = mm[3].trim().replace(/[.,;。，；)\]]+$/, '');
        if (kindLbl === '图片') {
          tokens.push({ type: 'image', alt: '钉钉图片', target: `dingtalk-media://${mid}` });
        } else {
          tokens.push({
            type: 'file',
            label: (mm[2] || '').trim() || `钉钉${kindLbl}`,
            path: `dingtalk-file://mediaId:${mid}`,
            isHtml: false,
            isImage: false,
          });
        }
        i += mm[0].length;
        continue;
      }

      // Markdown link [label](target) (including DingTalk mediaId=/fileId= and file:/// and local paths)
      const rb = matchBracketLabel(text, i);
      if (rb > i && text[rb + 1] === '(') {
        const rp = matchBalancedParens(text, rb + 1);
        if (rp > rb + 1) {
          const rawLabel = text.slice(i + 1, rb);
          const rawTarget = cleanMarkdownImageTarget(text.slice(rb + 2, rp));
          if (rawTarget) {
            flushText();
            // DingTalk inline mediaId=/fileId=
            const dtM = rawTarget.match(/^(mediaId|fileId)\s*=\s*(\S+)$/i);
            if (dtM) {
              const idType = dtM[1].toLowerCase();
              const resId = dtM[2];
              const lowLbl = rawLabel.toLowerCase();
              if (
                idType === 'mediaid' &&
                (rawLabel.includes('图片') || lowLbl.includes('image') || /\.(png|jpe?g|gif|webp|bmp|svg)$/i.test(lowLbl))
              ) {
                tokens.push({ type: 'image', alt: rawLabel.trim() || '钉钉图片', target: `dingtalk-media://${resId}` });
              } else {
                const ref = parseLocalFileRef(rawLabel.trim());
                tokens.push({
                  type: 'file',
                  label: rawLabel.trim() || '钉钉附件',
                  path: `dingtalk-file://${dtM[1]}:${resId}`,
                  isHtml: ref.isHtml,
                  isImage: false,
                });
              }
            } else if (/^https?:\/\//i.test(rawTarget)) {
              const lowLbl = rawLabel.trim().toLowerCase();
              const looksImgLabel =
                lowLbl === 'image' ||
                rawLabel.includes('图片') ||
                rawLabel.includes('截图') ||
                /\.(png|jpe?g|webp|gif|bmp|svg|avif)$/i.test(lowLbl);
              if (isDirectImageUrl(rawTarget) || (isProxyImageUrl(rawTarget) && looksImgLabel)) {
                tokens.push({
                  type: 'image',
                  alt: rawLabel.trim() || '图片',
                  target: rawTarget,
                  speculative: !isProxyImageUrl(rawTarget),
                });
              } else {
                tokens.push({
                  type: 'link',
                  label: depth < 3 ? parseInlineTokens(rawLabel, depth + 1) : [{ type: 'text', text: rawLabel }],
                  href: rawTarget,
                });
              }
            } else if (isLikelyLocalFilePath(rawTarget)) {
              const ref = parseLocalFileRef(rawTarget);
              const cleanLabel = rawLabel.replace(/`/g, '').trim();
              const shortLbl =
                cleanLabel && cleanLabel.length <= 48 && !/[\\/]/.test(cleanLabel)
                  ? cleanLabel
                  : ref.linePart
                    ? `${ref.baseName}:${ref.linePart}`
                    : ref.baseName;
              tokens.push({
                type: 'file',
                label: shortLbl,
                path: ref.filePart,
                line: ref.linePart || undefined,
                isHtml: ref.isHtml,
                isImage: ref.isImage,
              });
            } else {
              tokens.push({
                type: 'link',
                label: depth < 3 ? parseInlineTokens(rawLabel, depth + 1) : [{ type: 'text', text: rawLabel }],
                href: rawTarget,
              });
            }
            i = rp + 1;
            continue;
          }
        }
      }
    }

    // Bold **...** (allows inner code/links/single asterisks!)
    if (ch === '*' && text[i + 1] === '*' && text[i + 2] && !/\s/.test(text[i + 2]) && depth < 4) {
      const end = findClosingDelimiter(text, i + 2, '**');
      if (end > i + 2) {
        flushText();
        const inner = text.slice(i + 2, end);
        tokens.push({ type: 'bold', children: parseInlineTokens(inner, depth + 1) });
        i = end + 2;
        continue;
      }
    }

    // Bold __...__ (word-boundary safe so V2026__idx.sql & __init__.py never trigger!)
    if (
      ch === '_' &&
      text[i + 1] === '_' &&
      text[i + 2] &&
      !/\s/.test(text[i + 2]) &&
      (i === 0 || !/[A-Za-z0-9_]/.test(text[i - 1])) &&
      depth < 4
    ) {
      const end = findClosingDelimiter(text, i + 2, '__');
      if (end > i + 2 && (end + 2 >= text.length || !/[A-Za-z0-9_]/.test(text[end + 2]))) {
        flushText();
        const inner = text.slice(i + 2, end);
        tokens.push({ type: 'bold', children: parseInlineTokens(inner, depth + 1) });
        i = end + 2;
        continue;
      }
    }

    // Strikethrough ~~...~~
    if (ch === '~' && text[i + 1] === '~' && text[i + 2] && !/\s/.test(text[i + 2]) && depth < 4) {
      const end = findClosingDelimiter(text, i + 2, '~~');
      if (end > i + 2) {
        flushText();
        const inner = text.slice(i + 2, end);
        tokens.push({ type: 'strike', children: parseInlineTokens(inner, depth + 1) });
        i = end + 2;
        continue;
      }
    }

    // Italic *...* (single asterisk, word-boundary safe)
    if (
      ch === '*' &&
      text[i + 1] !== '*' &&
      text[i + 1] &&
      !/\s/.test(text[i + 1]) &&
      (i === 0 || !/[*\w]/.test(text[i - 1])) &&
      depth < 4
    ) {
      const end = findClosingSingleStar(text, i + 1);
      if (end > i + 1) {
        flushText();
        const inner = text.slice(i + 1, end);
        tokens.push({ type: 'italic', children: parseInlineTokens(inner, depth + 1) });
        i = end + 1;
        continue;
      }
    }

    // Bare https:// URL (ONLY convert to image when URL is genuinely an image resource!)
    if ((ch === 'h' || ch === 'H') && text[i + 1] === 't' && (i === 0 || /[\s(>：:，,（]/.test(text[i - 1]))) {
      const um = execStickyAt(BARE_URL_STICKY_RE, text, i);
      if (um) {
        let url = um[0].replace(/[.,;。，；）)]+$/, '');
        if (url.length > 8) {
          flushText();
          if (isBareImageUrl(url)) {
            tokens.push({
              type: 'image',
              alt: '图片',
              target: url,
              speculative: !isProxyImageUrl(url),
            });
          } else {
            tokens.push({ type: 'link', label: [{ type: 'text', text: url }], href: url });
          }
          i += url.length;
          continue;
        }
      }
    }

    // Bare local file path (D:\...\report.html, /Users/.../shot.png, docs/plan.md, internal/app/service.go:42)
    if (hasPathSep && (i === 0 || /[\s(>：:，,（"']/.test(text[i - 1]))) {
      const pm =
        (/[A-Za-z]/.test(ch) && text[i + 1] === ':' ? execStickyAt(BARE_WIN_PATH_STICKY_RE, text, i) : null) ||
        (ch === '/' ? execStickyAt(BARE_UNIX_PATH_STICKY_RE, text, i) : null) ||
        (/[A-Za-z0-9_.]/.test(ch) && hasPathSepBeforeBreak(text, i)
          ? execStickyAt(BARE_REL_PATH_STICKY_RE, text, i)
          : null);
      if (pm) {
        const cand = pm[0].replace(/[.,;。，；）)]+$/, '');
        if (isLikelyLocalFilePath(cand)) {
          flushText();
          const ref = parseLocalFileRef(cand);
          if (ref.isImage) {
            tokens.push({ type: 'image', alt: ref.baseName, target: ref.filePart, speculative: true });
          } else {
            tokens.push({
              type: 'file',
              label: ref.linePart ? `${ref.baseName}:${ref.linePart}` : ref.baseName,
              path: ref.filePart,
              line: ref.linePart || undefined,
              isHtml: ref.isHtml,
              isImage: false,
            });
          }
          i += cand.length;
          continue;
        }
      }
    }

    // @mention
    if (ch === '@' && (i === 0 || /[\s(>：:，,。；;（]/.test(text[i - 1]))) {
      const mm = execStickyAt(MENTION_STICKY_RE, text, i);
      if (mm) {
        flushText();
        tokens.push({ type: 'mention', text: mm[0] });
        i += mm[0].length;
        continue;
      }
    }

    buf += ch;
    i++;
  }

  flushText();
  if (useCache) {
    lruSet(inlineTokensCache, rawStr, tokens, INLINE_TOKENS_CACHE_CAP);
  }
  return tokens;
}

function findClosingDelimiter(src: string, start: number, delim: string): number {
  let inCode = false;
  for (let i = start; i <= src.length - delim.length; i++) {
    const ch = src[i];
    if (ch === '\n') return -1;
    if (ch === '\\' && i + 1 < src.length) {
      i++;
      continue;
    }
    if (ch === '`') {
      inCode = !inCode;
      continue;
    }
    if (inCode) continue;
    if (src.startsWith(delim, i) && i > start && !/\s/.test(src[i - 1])) {
      return i;
    }
  }
  return -1;
}

function findClosingSingleStar(src: string, start: number): number {
  let inCode = false;
  for (let i = start; i < src.length; i++) {
    const ch = src[i];
    if (ch === '\n') return -1;
    if (ch === '\\' && i + 1 < src.length) {
      i++;
      continue;
    }
    if (ch === '`') {
      inCode = !inCode;
      continue;
    }
    if (inCode) continue;
    if (ch === '*' && src[i + 1] !== '*' && src[i - 1] !== '*' && !/\s/.test(src[i - 1])) {
      if (i + 1 >= src.length || !/[*\w]/.test(src[i + 1])) {
        return i;
      }
    }
  }
  return -1;
}

function visualTextUnits(raw: string): number {
  const plain = stripMarkdownPreview(raw).replace(/\s+/g, ' ').trim();
  let units = 0;
  for (let i = 0; i < plain.length; i++) {
    const cp = plain.charCodeAt(i);
    // CJK / full-width glyphs occupy roughly 1.75x Latin char width
    units += cp > 0x2e7f ? 1.75 : 1;
  }
  return units;
}

interface TableWidthCacheEntry {
  rows: string[][];
  fontScale: number;
  minTableWidth: number;
  widths: number[];
}

const tableColWidthsCache = new WeakMap<string[], TableWidthCacheEntry[]>();

/**
 * Computes deterministic, synchronized column widths (in dp) so every header cell and body cell
 * in column `ci` shares the exact same pixel width — preventing row-to-row column drift in React Native.
 */
export function computeTableColumnWidths(
  headers: string[],
  rows: string[][],
  fontScale = 100,
  minTableWidth = 310,
): number[] {
  const colCount = headers.length;
  if (colCount === 0) return [];
  const entries = tableColWidthsCache.get(headers);
  if (entries) {
    for (let i = 0; i < entries.length; i++) {
      const e = entries[i];
      if (e.rows === rows && e.fontScale === fontScale && e.minTableWidth === minTableWidth) {
        return e.widths;
      }
    }
  }
  const scale = Math.max(0.85, Math.min(1.3, (Number(fontScale) || 100) / 100));

  const rawWidths = headers.map((h, ci) => {
    const headerUnits = visualTextUnits(h);
    let maxBodyUnits = 0;
    for (const r of rows) {
      const u = visualTextUnits(r[ci] || '');
      if (u > maxBodyUnits) maxBodyUnits = u;
    }
    const peak = Math.max(headerUnits, maxBodyUnits);
    let base: number;
    if (peak <= 8) {
      base = Math.max(76, Math.round(peak * 8.5 + 24));
    } else if (peak <= 18) {
      base = Math.min(168, Math.max(108, Math.round(peak * 7.8 + 26)));
    } else if (peak <= 34) {
      base = Math.min(220, Math.max(160, Math.round(peak * 6.4 + 28)));
    } else {
      base = 244;
    }
    // Never narrow a column below what its header reasonably needs to avoid awkward 1-char header wraps
    const headerFloor = Math.min(164, Math.max(76, Math.round(headerUnits * 8.2 + 24)));
    return Math.round(Math.max(base, headerFloor) * scale);
  });

  // If the entire table is narrower than a typical phone card, distribute extra width proportionally
  const sum = rawWidths.reduce((a, b) => a + b, 0);
  const result =
    sum > 0 && sum < minTableWidth
      ? rawWidths.map(w => Math.round(w * (minTableWidth / sum)))
      : rawWidths;
  const list = entries || [];
  if (list.length >= 6) list.shift();
  list.push({ rows, fontScale, minTableWidth, widths: result });
  if (!entries) tableColWidthsCache.set(headers, list);
  return result;
}

/**
 * Strips all Markdown syntax cleanly for compact 2-line preview snippets on list cards.
 */
export function stripMarkdownPreview(raw?: string | null): string {
  const input = String(raw || '');
  if (!input) return '';
  if (input.length <= MAX_PARSER_CACHE_INPUT_LEN) {
    const cached = lruGet(stripPreviewCache, input);
    if (cached !== undefined) return cached;
  }
  const result = input
    .replace(/\r\n/g, '\n')
    .replace(/```[\s\S]*?```/g, '[代码]')
    .replace(/~~~[\s\S]*?~~~/g, '[代码]')
    .replace(/!\[([^\]]*)\]\([^)]+\)/g, (_, alt) => (alt?.trim() ? `[图片:${alt.trim()}]` : '[图片]'))
    .replace(/\[([^\]]*)\]\(\s*(?:mediaId|fileId)\s*=\s*[^)\s]+\s*\)/gi, (_, lbl) => {
      const l = String(lbl || '').trim();
      return l ? `[${l.replace(/消息$/, '')}]` : '[附件]';
    })
    .replace(/\[(?:文件|附件)\][ \t]+([^\r\n]+?)[ \t]+fileId[:：=]\s*\S+/gi, '[文件:$1]')
    .replace(/\[(图片|视频|语音)(?:消息)?\][^\r\n]*mediaId[:：=]\s*\S+/gi, '[$1]')
    .replace(/<br\s*\/?>/gi, ' ')
    .replace(/<\/?(?:strong|b|em|i|code|del|s|a)(?:\s+[^>]*)?>/gi, '')
    .replace(/^#{1,6}\s+/gm, '')
    .replace(/^>\s?/gm, '')
    .replace(/^([-*_])\1{2,}$/gm, '')
    .replace(/^[ \t]*\|?[ \t]*:?-{2,}:?[ \t]*(?:\|[ \t]*:?-{2,}:?[ \t]*)+\|?[ \t]*$/gm, '')
    .replace(/^[ \t]*\|(.+)\|[ \t]*$/gm, (_, row) =>
      String(row)
        .split('|')
        .map(c => c.trim())
        .filter(Boolean)
        .join(' · '),
    )
    .replace(/^\s*[-*+•]\s+\[[ xX]\]\s+/gm, '· ')
    .replace(/^\s*[-*+•]\s+/gm, '· ')
    .replace(/`([^`\n]+)`/g, '$1')
    .replace(/\*\*([^*\n]+)\*\*/g, '$1')
    .replace(/(^|[^A-Za-z0-9_])__([^_\n]+)__(?![A-Za-z0-9_])/g, '$1$2')
    .replace(/~~([^~\n]+)~~/g, '$1')
    .replace(/(^|[^*\w])\*([^*\n]+)\*(?![*\w])/g, '$1$2')
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/\[([^\]]+)\]\([^)]*$/g, '$1')
    .replace(/\[([^\]\n]{2,120})(?:\.\.\.|…)?$/g, '$1')
    .replace(/\\([\\`*_{}[\]()#+\-.!~|])/g, '$1')
    .replace(/\s*\n+\s*/g, ' ')
    .replace(/\s{2,}/g, ' ')
    .trim();
  if (input.length <= MAX_PARSER_CACHE_INPUT_LEN) {
    lruSet(stripPreviewCache, input, result, STRIP_PREVIEW_CACHE_CAP);
  }
  return result;
}

export interface TerminalChecklistItem {
  state: 'done' | 'active' | 'pending';
  text: string;
}

export interface TerminalToolDetailItem {
  name: string;
  target?: string;
}

export type TerminalSegment =
  | { type: 'prompt'; text: string }
  | { type: 'activity'; kind: 'thought' | 'tool' | 'error' | 'ok'; text: string; details?: TerminalToolDetailItem[] }
  | { type: 'checklist'; title: string; items: TerminalChecklistItem[] }
  | { type: 'diff'; text: string }
  | { type: 'markdown'; text: string };

const TERM_GLYPH_SPINNER_RE = /^(?:[\u2801-\u28FF✶✻✽✢✳◐◑◒◓◌]\s+\S|[•*◦]\s+(?:\S.{0,80}(?:…|\.{2,})\s*\((?:(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b|[^)]*(?:tokens?|thinking|esc to))|(?:Working|Thinking|Running|Exploring|Reading|Editing|Searching|Planning|Executing|Waiting)\b[^。！？]{0,80}(?:\(\s*(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b|\.{2,}|…)|\S.{0,80}\(\s*(?:\d+h\s*)?(?:\d+m\s*)?\d+s\s*[·•]\s*esc to interrupt))/i;
const TERM_BARE_ACTIVITY_RE = /^(?:(?:Called|Calling)\s+\d+\s+(?:MCP\s+)?tools?\b|(?:Calling|Using)\s+(?:MCP\s+)?tools?\b|Thought\s+for\s+\d|Ran\s+\(|Explored\s+(?:\d+\s+file|[\w./\\~-]+\/[\w./\\~-]*)|Read\s+\d+\s+file|(?:Edited|Wrote|Created|Updated|Deleted)\s+(?:[\w./\\~-]+\/[\w./\\~-]*|[^\s`'"()[\]{}]+\.[a-zA-Z0-9]{1,8}(?=[\s,;:]|$))|Searched\s+(?:\d+\s+|for\s+(?:["'`]|\d+\s+patterns?\b)|[\w./\\~-]+\/)|(?:Searching|Reading|Editing|Writing|Exploring|Executing)\s+(?:\d+\s+(?:files?|matches?|tools?|commands?)|[\w./\\~-]+\/[\w./\\~-]*|\(|`[^`]+`|\S+(?:\.{2,}|…))|…\s*\d+\s+more\s+actions?)/;
const TERM_BULLET_TOOL_CALL_RE = /^[●○◯•◦▸▾]\s+(?:[A-Z][A-Za-z0-9_.-]*(?:\s*-\s*[A-Za-z0-9_.-]+)?(?:\s*\(MCP\))?\(|[a-z][A-Za-z0-9_.-]*\s*-\s*[A-Za-z0-9_.-]+(?:\s*\(MCP\))?\(|[a-z][A-Za-z0-9_.-]*\s*\(MCP\)\(|mcp__[A-Za-z0-9_.-]+\(|(?:Thought\s+for\s+\d|(?:Called|Calling)\s+\d+\s+(?:MCP\s+)?tools?\b|(?:Calling|Using)\s+(?:MCP\s+)?tools?\b|Ran\s+(?:\(|\S)|Explored\s+(?:\d+\s+file|[\w./\\~-]+\/[\w./\\~-]*|\S)|Read\s+\d+\s+file|(?:Edited|Wrote|Created|Updated|Deleted)\s+(?:[\w./\\~-]+\/[\w./\\~-]*|[^\s`'"()[\]{}]+\.[a-zA-Z0-9]{1,8}(?=[\s,;:]|$))|Searched\s+(?:\d+\s+|for\s+(?:["'`]|\d+\s+patterns?\b)|[\w./\\~-]+\/)|(?:Searching|Reading|Editing|Writing|Exploring|Executing|Running|Thinking|Waiting|Fetching|Checking|Building|Testing|Installing)\s*(?:\.{2,}|…|\(|\d+\s+|\s+(?:[\w./\\~-]+\/[\w./\\~-]*|`[^`]+`|\S+(?:\.{2,}|…)))))/;
const TERM_SUB_TREE_RE = /^[⎿└├│╰∟]\s+/;
const TERM_STATUS_CHROME_RE = /^(?:[─━═▀▄█▌▐░▒▓\s]{3,}$|[╭╮╰╯┌┐└┘├┤┬┴┼─│┃\s]+$|[❯›>$#\s│┃]+$|[⏵▸]{1,2}\s+.*\(shift\+tab\b|\(?(?:\?\s+for\s+shortcuts|esc\s+to\s+(?:cancel|interrupt)|ctrl\+\w+\s+to\s+|shift\+tab\s+to\s+|press\s+(?:esc|ctrl\+c)\s+again|double-tap\s+esc))/i;
const TERM_CLI_HINT_SUFFIX_RE = /\s*\((?:ctrl\+\w+\s+to\s+expand|esc\s+to\s+(?:cancel|interrupt)[^)]*|shift\+tab[^)]*)\)\s*/gi;
const TERM_SECRET_ASSIGN_RE = /(\b[A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|PASSWD|API_KEY|ACCESS_KEY|AUTH)[A-Z0-9_]*\s*=\s*['"]?)([^'"\s;,)]{6,})(['"]?)/gi;
const TERM_CHECKLIST_HDR_RE = /^(?:[⋮⋯\u2800-\u28FF░▒▓:•●○\s]*?)(\d+\s*\/\s*\d+\s+(?:steps?|tasks?|items?)\b.*)$/i;
const TERM_CHECKLIST_ITEM_RE = /^(?:[└├│╰∟]\s*)*([✓✔☑●◉○◯□☐\u2801-\u28FF✶✻✽✢✳◐◑◒◓◌✗✘×])\s+(.+)$/;

function isTerminalActivityStart(tr: string): boolean {
  return (
    TERM_GLYPH_SPINNER_RE.test(tr) ||
    TERM_BULLET_TOOL_CALL_RE.test(tr) ||
    TERM_BARE_ACTIVITY_RE.test(tr)
  );
}

export function redactTerminalSecrets(raw: string): string {
  return String(raw || '').replace(TERM_SECRET_ASSIGN_RE, '$1***$3');
}

/**
 * Detects CLI bottom status-bar / powerline quota-meter / garbled glyph footer rows
 * (e.g. Antigravity `🤖 Gemini 4 Neon (High)`, `💾 ··· 440.5K/1.0M (42.0%) >200k`,
 * `⏳ ··· 93.4% 剩余 | 🔄 重置: 3h 38m`) so they never pollute mobile terminal output.
 */
function isTerminalStatusFooterLine(tr: string): boolean {
  if (!tr) return false;
  if (TERM_STATUS_CHROME_RE.test(tr)) return true;
  if (/queued follow-up inputs|shift\+(?:←|<-)\s+to\s+answer|^permissions:\s+(?:yolo|full-auto|auto|read-only|workspace-write|danger-full-access)(?:\s+mode)?$/i.test(tr)) return true;
  // Powerline PUA glyphs or garbled box glyphs (`⬟`/`⬠`/`召`/`囱`) flanking emoji status lines
  const strippedGlyphs = tr.replace(/[\uE000-\uF8FF⬟⬠⮀⮂]/g, '').trim();
  if (!strippedGlyphs) return true;
  if (/(?:🤖|💾|⏳|📅|🔋)/.test(tr) && (/[⬟⬠召囱\uE000-\uF8FF]/.test(tr) || /剩余|重置:|\/\d+(?:\.\d+)?[KM]\b|>\d+k\b/i.test(tr))) {
    return true;
  }
  // Context/quota progress bar lines with dotted meters or reset countdowns
  if (/\d+(?:\.\d+)?[KM]\s*\/\s*\d+(?:\.\d+)?[KM]\s*\(\d+(?:\.\d+)?%\)/i.test(tr)) return true;
  if (/\d+(?:\.\d+)?%\s*剩余\s*(?:\||｜)/.test(tr)) return true;
  if (/重置[:：]\s*\d+[hmd]/i.test(tr) && /(?:·\s*·|•\s*•|剩余|🔄)/.test(tr)) return true;
  if (/^[⬟⬠召囱\uE000-\uF8FF\s]*🤖?\s*(?:Gemini|Claude|GPT|Codex|o3|o4)\s+[\w.()-]+(?:\s+\((?:High|Medium|Low|Max)\))?[⬟⬠召囱\uE000-\uF8FF\s]*$/i.test(tr)) {
    return true;
  }
  return false;
}

const B64_ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';

function decodeBase64UrlUtf8(b64url: string): string {
  const b64 = b64url.replace(/-/g, '+').replace(/_/g, '/');
  const bytes: number[] = [];
  let buf = 0;
  let bits = 0;
  for (let i = 0; i < b64.length; i++) {
    const ch = b64[i];
    if (ch === '=') break;
    const val = B64_ALPHABET.indexOf(ch);
    if (val < 0) continue;
    buf = (buf << 6) | val;
    bits += 6;
    if (bits >= 8) {
      bits -= 8;
      bytes.push((buf >> bits) & 0xff);
    }
  }
  if (typeof TextDecoder !== 'undefined') {
    return new TextDecoder('utf-8').decode(new Uint8Array(bytes));
  }
  let pct = '';
  for (let i = 0; i < bytes.length; i++) {
    pct += '%' + bytes[i].toString(16).padStart(2, '0');
  }
  return decodeURIComponent(pct);
}

function stripTerminalAnsiLine(s: string): string {
  if (s.indexOf('\x1b') === -1 && s.indexOf('\x07') === -1) return s;
  return s
    .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, '')
    .replace(/\x1b\[[0-9:;<=>?]*[ -/]*[@-~]/g, '')
    .replace(/\x1b[()#%][A-Za-z0-9]|\x1b[=>M78c]/g, '')
    .replace(/[\x1b\x07]/g, '');
}

function extractOscToolDetails(rawLine: string): { line: string; details?: TerminalToolDetailItem[] } {
  const start = rawLine.indexOf('\x1b]777;sh-tools:');
  if (start < 0) {
    return { line: stripTerminalAnsiLine(rawLine) };
  }
  const end = rawLine.indexOf('\x07', start);
  if (end < 0) {
    return { line: stripTerminalAnsiLine(rawLine) };
  }
  const b64 = rawLine.slice(start + 15, end);
  let details: TerminalToolDetailItem[] | undefined;
  try {
    const arr = JSON.parse(decodeBase64UrlUtf8(b64));
    if (Array.isArray(arr) && arr.length > 0) {
      const parsed: TerminalToolDetailItem[] = [];
      for (const it of arr) {
        const name = String(it?.n || it?.name || '').trim();
        const target = String(it?.t || it?.target || '').trim();
        if (name) parsed.push(target ? { name, target } : { name });
      }
      if (parsed.length > 0) details = parsed;
    }
  } catch {
    // ignore malformed OSC payloads
  }
  const stripped = stripTerminalAnsiLine(rawLine.slice(0, start) + rawLine.slice(end + 1));
  return { line: stripped, details };
}

/**
 * Lightweight cross-turn pre-sanitizer mirroring desktop `computeCrossTurnSanitizeKeepMask`,
 * so mobile renders cleanly even when connected to an older remote desktop host.
 */
function sanitizeTerminalLinesCrossTurn(
  rawLines: string[],
  detailsByLine: Array<TerminalToolDetailItem[] | undefined>,
): { lines: string[]; details: Array<TerminalToolDetailItem[] | undefined> } {
  const n = rawLines.length;
  if (!n) return { lines: [], details: [] };
  const norm = (s: string) => s.replace(/\u00a0/g, ' ').trim();
  const isPrompt = (tr: string) =>
    /^(?:[>❯›]\s+\S|›\S)/.test(tr) && !/^›\s*Ask Codex to do anything\b/i.test(tr) && tr.length >= 3;
  const isSynthImg = (tr: string) =>
    /^[>❯›]\s+\[Image(?::\s*(?:original\s+\d+x\d+|source:)|\s*#\d+|\s+")[^\]]*\]$/i.test(tr);
  const isSynthMetaStart = (tr: string) =>
    /^[>❯›]\s+(?:Base directory for this skill:|The following is a <SYSTEM_MESSAGE>|<(?:environment_context|turn_aborted|permissions instructions|collaboration_mode|SYSTEM_MESSAGE|CONTEXT_SUMMARY|subagent_notification|skills_instructions|apps_instructions|developer_instructions|memory_context|real_time_context)>)/i.test(tr);
  const isSummarizedTool = (tr: string) => /^[●•]\s+(?:Called\s+\d+\s+tool\(s\)|Explored\s+\d+\s+files?)/i.test(tr);
  const isCompletedTimer = (tr: string) => /^[·•*✢✳✶✻✽]\s+[A-Za-z][A-Za-z-]{2,24}\s+for\s+(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b/i.test(tr);
  const isRawToolHead = (arr: string[], idx: number, tr: string, allowGeneric: boolean): boolean => {
    // Claude Code raw PTY tool dumps (`● Write(...)`, `● Thinking for ...`, `Thought for 1m 4s, searched for...`, `● Skill(...)`)
    if (/^(?:[●○•◦▸▾]\s+)?(?:Thinking\s+for\s+\d|Thought\s+for\s+\d+(?:[smh]\s*)+,|(?:Read|Write|Edit|Update|Bash|Glob|Grep|Agent|Task|Skill|WebFetch|WebSearch|ToolSearch|NotebookEdit)\s*\(|mcp__[A-Za-z0-9_.-]+\()/i.test(tr)) {
      return true;
    }
    if (!allowGeneric) {
      return false;
    }
    if (/^[●○•◦▸▾]\s+(?:Thought\s+for\s+\d|Worked\s+for\s+\d|(?:Ran|Explored|Edited|Read|Searched|Wrote|Created|Updated|Deleted|Listed|Called|Used|Reading|Writing|Editing|Searching|Exploring|Calling|Running|Listing|Executing)\s+\S)/i.test(tr)) {
      return true;
    }
    if (/^(?:Thought\s+for\s+\d|Worked\s+for\s+\d|(?:Called|Calling)\s+\d+\s+(?:MCP\s+)?tools?\b|Ran\s*\(|(?:Explored|Read|Searched)\s+\d+\s+(?:files?|matches?|patterns?)\b|…\s*\d+\s+more\s+actions?)/i.test(tr)) {
      return true;
    }
    if (!isPrompt(tr) && !/[。！？]/.test(tr) && /\s·\s+(?:(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b|.*(?:…|\.{3}))$/.test(tr)) {
      return true;
    }
    if (!isPrompt(tr) && !tr.startsWith('#') && !tr.startsWith('|') && !tr.startsWith('│')) {
      for (let q = idx + 1; q < arr.length; q++) {
        const qt = norm(arr[q]);
        if (!qt) continue;
        return /^[⎿└]/.test(qt);
      }
    }
    return false;
  };
  const skipRedundantTools = (arr: string[], startIdx: number, allowGeneric: boolean): number => {
    let m = startIdx;
    let inTool = false;
    while (m < arr.length) {
      const rawM = arr[m] || '';
      const mt = norm(rawM);
      if (!mt) { m++; continue; }
      if (isPrompt(mt)) break;
      if (TERM_GLYPH_SPINNER_RE.test(mt) || isCompletedTimer(mt)) { m++; continue; }
      if (isRawToolHead(arr, m, mt, allowGeneric)) { inTool = true; m++; continue; }
      if (inTool) {
        const plainM = rawM.replace(/\u00a0/g, ' ');
        if (/^(?:[⎿└├╰∟]\s|\d+\s+\S|…\s*\+\d+\s+lines?|\(ctrl\+\w+\s+to\s+)/i.test(mt) ||
            /^(?:  |\t)/.test(plainM) ||
            (mt.length <= 120 && !/[\u4e00-\u9fff。！？：]/.test(mt) && !mt.startsWith('#') && !mt.startsWith('- ') && !mt.startsWith('│'))) {
          m++;
          continue;
        }
        inTool = false;
      }
      break;
    }
    return m;
  };

  // Pass 1: strip synthetic meta prompts & duplicate PTY blockquotes
  const p1Lines: string[] = [];
  const p1Details: Array<TerminalToolDetailItem[] | undefined> = [];
  for (let i = 0; i < n; i++) {
    const raw = rawLines[i];
    const tr = norm(raw);
    if (isSynthImg(tr)) continue;
    if (isSynthMetaStart(tr)) {
      let p = i + 1;
      while (p < n) {
        const rawP = rawLines[p].replace(/\u00a0/g, ' ');
        if (!rawP.trim() || /^ {2,}/.test(rawP)) { p++; continue; }
        break;
      }
      i = p - 1;
      continue;
    }
    const isDupQuoteCand =
      /^[▏▎▍▌▋▊]\s+\S/.test(tr) ||
      /^\s{2,}>\s+\S/.test(raw.replace(/\u00a0/g, ' ')) ||
      (/^│\s+\S/.test(tr) && tr.indexOf('│', 1) < 0 && !tr.includes('|'));
    if (isDupQuoteCand) {
      const bqBody = tr.replace(/^[│┃║>▏▎▍▌▋▊]\s+/, '').replace(/\s+/g, '');
      if (bqBody.length >= 10) {
        let dup = false;
        for (let b = Math.max(0, p1Lines.length - 40); b < p1Lines.length; b++) {
          const prevTr = norm(p1Lines[b]);
          if (!/^[│┃║>▏▎▍▌▋▊]\s+\S/.test(prevTr)) continue;
          const prevBq = prevTr.replace(/^[│┃║>▏▎▍▌▋▊]\s+/, '').replace(/\s+/g, '');
          if (prevBq && (prevBq === bqBody || prevBq.includes(bqBody) || (bqBody.length >= 20 && prevBq.includes(bqBody.slice(0, 20))))) {
            dup = true;
            break;
          }
        }
        if (dup) continue;
      }
    }
    p1Lines.push(raw);
    p1Details.push(detailsByLine[i]);
  }

  // Pass 2: cross-turn duplicate prompt & redundant PTY tool dump collapse
  const collectSpan = (startIdx: number) => {
    const firstTr = norm(p1Lines[startIdx]);
    const parts = [firstTr.replace(/^(?:[>❯›]\s+|›(?=\S))/, '').trim()];
    let endIdx = startIdx + 1;
    while (endIdx < p1Lines.length) {
      const nt = norm(p1Lines[endIdx]);
      if (!nt || isPrompt(nt) || isCompletedTimer(nt) || /^[●○✓✔▸▾▏▎▍▌▋▊\u2800-\u28FF]/.test(nt) || /^(?:Thought\s+for\s+\d|Thinking\s+for\s+\d|Worked\s+for\s+\d|\(ctrl\+\w+\s+to\s+)/i.test(nt)) break;
      parts.push(nt);
      endIdx++;
    }
    return { endIdx, key: parts.join('').replace(/\s+/g, '') };
  };

  const outLines: string[] = [];
  const outDetails: Array<TerminalToolDetailItem[] | undefined> = [];
  for (let k = 0; k < p1Lines.length; k++) {
    const tr = norm(p1Lines[k]);
    if (isPrompt(tr)) {
      const span1 = collectSpan(k);
      let j = span1.endIdx;
      let onlyTransient = true;
      let sawTool = false;
      let steps = 0;
      while (j < p1Lines.length && steps < 48) {
        const jt = norm(p1Lines[j]);
        if (!jt) { j++; steps++; continue; }
        if (isPrompt(jt)) break;
        if (isSummarizedTool(jt)) { sawTool = true; j++; steps++; continue; }
        if (TERM_GLYPH_SPINNER_RE.test(jt) || isCompletedTimer(jt)) { j++; steps++; continue; }
        onlyTransient = false;
        break;
      }
      if (onlyTransient && j < p1Lines.length && isPrompt(norm(p1Lines[j]))) {
        const span2 = collectSpan(j);
        const same = Boolean(span1.key && span2.key && (
          span1.key === span2.key ||
          (span1.key.length >= 6 && span2.key.startsWith(span1.key)) ||
          (span2.key.length >= 6 && span1.key.startsWith(span2.key)) ||
          (span1.key.length >= 12 && span2.key.length >= 12 && span1.key.slice(0, 12) === span2.key.slice(0, 12))
        ));
        if (same && (!sawTool || span1.key.length >= 16)) {
          const keepEnd = sawTool ? j : span1.endIdx;
          for (let p = k; p < keepEnd; p++) {
            if (isCompletedTimer(norm(p1Lines[p]))) continue;
            outLines.push(p1Lines[p]);
            outDetails.push(p1Details[p]);
          }
          k = skipRedundantTools(p1Lines, span2.endIdx, true) - 1;
          continue;
        }
      }
    }
    outLines.push(p1Lines[k]);
    outDetails.push(p1Details[k]);
    if (isSummarizedTool(tr)) {
      let peek = k + 1;
      while (peek < p1Lines.length && !norm(p1Lines[peek])) peek++;
      if (peek < p1Lines.length && isRawToolHead(p1Lines, peek, norm(p1Lines[peek]), false)) {
        k = skipRedundantTools(p1Lines, peek, false) - 1;
      }
    }
  }
  return { lines: outLines, details: outDetails };
}

/**
 * Segments live terminal text (ANSI-stripped or containing StarHelm OSC tool metadata)
 * into clean semantic blocks so agent Markdown output renders cleanly on mobile.
 */
export function segmentTerminalOutput(
  cleanText: string,
  opts?: { skipCache?: boolean },
): TerminalSegment[] {
  const input = String(cleanText || '');
  const useCache = !opts?.skipCache && input.length <= MAX_PARSER_CACHE_INPUT_LEN;
  if (useCache) {
    const cached = lruGet(termSegmentsCache, input);
    if (cached) return cached;
  }
  const rawLines = input.replace(/\r\n/g, '\n').split('\n');
  const startIdx = Math.max(0, rawLines.length - 260);
  const slicedRaw = startIdx > 0 ? rawLines.slice(startIdx) : rawLines;
  const extractedLines: string[] = new Array(slicedRaw.length);
  const extractedDetails: Array<TerminalToolDetailItem[] | undefined> = new Array(slicedRaw.length);
  for (let idx = 0; idx < slicedRaw.length; idx++) {
    const ex = extractOscToolDetails(slicedRaw[idx]);
    extractedLines[idx] = ex.line;
    extractedDetails[idx] = ex.details;
  }
  const sanitized = sanitizeTerminalLinesCrossTurn(extractedLines, extractedDetails);
  const lines = sanitized.lines;
  const lineDetails = sanitized.details;
  const segs: TerminalSegment[] = [];
  let mdBuf: string[] = [];
  let diffBuf: string[] = [];
  let diffHasHunk = false;
  let inFence = false;
  let fenceChar = '';
  let fenceLen = 0;
  let fenceIndent = 0;
  let fenceLang = '';
  let fenceIsDoc = false;
  const fenceNested: { ch: string; len: number; indent: number; lang: string }[] = [];

  const isDiffMetaLine = (tr: string): boolean =>
    tr.startsWith('index ') ||
    tr.startsWith('new file mode ') ||
    tr.startsWith('deleted file mode ') ||
    tr.startsWith('old mode ') ||
    tr.startsWith('new mode ') ||
    tr.startsWith('old file mode ') ||
    tr.startsWith('similarity index ') ||
    tr.startsWith('dissimilarity index ') ||
    tr.startsWith('rename from ') ||
    tr.startsWith('rename to ') ||
    tr.startsWith('copy from ') ||
    tr.startsWith('copy to ') ||
    tr.startsWith('Binary files ') ||
    tr.startsWith('--- ') ||
    tr.startsWith('+++ ');

  const isStrongDiffFollowLine = (nextLn: string): boolean => {
    const nextTr = nextLn.trim();
    if (!nextTr) return false;
    if (
      isTerminalStatusFooterLine(nextTr) ||
      /^[❯›]\s+\S/.test(nextTr) ||
      /^●\s+/.test(nextTr) ||
      isTerminalActivityStart(nextTr) ||
      TERM_CHECKLIST_HDR_RE.test(nextTr)
    ) {
      return false;
    }
    // Reject bare Markdown horizontal rules (`---`) and single-space Markdown bullets (`- item`)
    // while keeping `-code`, `-  indented`, `-\tindented`, `-- bullet`, `- * jsdoc`, and `--- a/file`.
    if (/^---[ \t]*$/.test(nextLn) || (/^-[ ][^ \t]/.test(nextLn) && !nextLn.startsWith('- *'))) {
      return false;
    }
    return (
      nextLn.startsWith('+') ||
      nextLn.startsWith('-') ||
      nextLn.startsWith('@@') ||
      nextLn.startsWith('\\ No newline') ||
      nextTr.startsWith('diff --git ') ||
      nextTr.startsWith('=== FILE:')
    );
  };

  const evalDiffContinuation = (
    ln: string,
    tr: string,
    hasHunk: boolean,
    nextLn: string | undefined,
  ): { ok: boolean; nextHasHunk: boolean } => {
    const isDiffStarter = tr.startsWith('diff --git ') || tr.startsWith('=== FILE:');
    if (isDiffStarter) return { ok: true, nextHasHunk: false };
    // Blank context line inside an active unified diff hunk: single space `' '` (standard git diff)
    // or PTY-trimmed blank line immediately followed by a strong diff continuation line (`+`/`-`/`@@`).
    if (!tr) {
      if (hasHunk && (ln === ' ' || (nextLn !== undefined && isStrongDiffFollowLine(nextLn)))) {
        return { ok: true, nextHasHunk: true };
      }
      return { ok: false, nextHasHunk: hasHunk };
    }
    const isNonDiffLine =
      isTerminalStatusFooterLine(tr) ||
      /^[❯›]\s+\S/.test(tr) ||
      /^●\s+/.test(tr) ||
      isTerminalActivityStart(tr) ||
      TERM_CHECKLIST_HDR_RE.test(tr) ||
      (!hasHunk && ln.startsWith('- ') && !ln.startsWith('--- '));
    if (isNonDiffLine) return { ok: false, nextHasHunk: hasHunk };
    const ok =
      ln.startsWith('+') ||
      ln.startsWith('-') ||
      ln.startsWith('@@') ||
      ln.startsWith(' ') ||
      ln.startsWith('\\ No newline') ||
      isDiffMetaLine(tr);
    return { ok, nextHasHunk: ln.startsWith('@@') ? true : hasHunk };
  };

  // Pre-scan lines dropped before the 260-line window so fence and diff parity stay exact
  // even when a fenced code block or unified diff spans across the top of the window.
  let preInDiff = false;
  let preDiffHasHunk = false;
  let preDiffHeader = '';
  for (let p = 0; p < startIdx; p++) {
    const pln = rawLines[p];
    const ptr = pln.trim();
    if (inFence) {
      const cm = parseMobileFenceClose(pln);
      if (cm && cm.ch === fenceChar && cm.len >= fenceLen) {
        if (fenceNested.length > 0) {
          const top = fenceNested[fenceNested.length - 1];
          if (cm.ch === top.ch && cm.len >= top.len && hasMobileNetFenceClosers(rawLines, p + 1, fenceChar, fenceLen, fenceNested.length)) {
            fenceNested.pop();
          } else {
            inFence = false;
            fenceNested.length = 0;
          }
        } else if (cm.indent > fenceIndent && hasMobileNetFenceClosers(rawLines, p + 1, fenceChar, fenceLen, 2)) {
          fenceNested.push({ ch: cm.ch, len: cm.len, indent: cm.indent, lang: '' });
        } else {
          inFence = false;
        }
      } else {
        const om = parseMobileFenceOpen(pln);
        if (om && om.lang && om.ch === fenceChar && om.len >= fenceLen && (fenceIsDoc || om.indent > fenceIndent)) {
          if (hasMobileNetFenceClosers(rawLines, p + 1, fenceChar, fenceLen, fenceNested.length + 2)) {
            fenceNested.push({ ch: om.ch, len: om.len, indent: om.indent, lang: om.lang });
          }
        }
      }
      continue;
    }
    if (preInDiff) {
      const d = evalDiffContinuation(pln, ptr, preDiffHasHunk, rawLines[p + 1]);
      if (d.ok) {
        if (ptr.startsWith('diff --git ') || ptr.startsWith('=== FILE:')) {
          preDiffHeader = pln;
        }
        preDiffHasHunk = d.nextHasHunk;
        continue;
      }
      preInDiff = false;
      preDiffHasHunk = false;
      preDiffHeader = '';
    }
    if (ptr.startsWith('diff --git ') || ptr.startsWith('=== FILE:')) {
      preInDiff = true;
      preDiffHasHunk = false;
      preDiffHeader = pln;
      continue;
    }
    const om = parseMobileFenceOpen(pln);
    if (om && (om.lang || hasMobileNetFenceClosers(rawLines, p + 1, om.ch, om.len, 1))) {
      inFence = true;
      fenceChar = om.ch;
      fenceLen = om.len;
      fenceIndent = om.indent;
      fenceLang = om.lang;
      fenceIsDoc = MOBILE_DOC_FENCE_LANGS.has(om.lang.toLowerCase());
      fenceNested.length = 0;
    }
  }
  if (inFence) {
    mdBuf.push(`${' '.repeat(fenceIndent)}${fenceChar.repeat(fenceLen)}${fenceLang}`);
    for (const nf of fenceNested) {
      mdBuf.push(`${' '.repeat(nf.indent)}${nf.ch.repeat(nf.len)}${nf.lang}`);
    }
  } else if (
    preInDiff &&
    lines.length > 0 &&
    evalDiffContinuation(lines[0], lines[0].trim(), preDiffHasHunk, lines[1]).ok
  ) {
    const firstTr = lines[0].trim();
    if (preDiffHeader && !firstTr.startsWith('diff --git ') && !firstTr.startsWith('=== FILE:')) {
      diffBuf.push(preDiffHeader);
    }
    diffHasHunk = preDiffHasHunk;
  }

  const flushMd = () => {
    const joined = mdBuf.join('\n').replace(/^(?:[ \t]*\n)+/, '').trimEnd();
    if (joined.trim()) segs.push({ type: 'markdown', text: joined });
    mdBuf = [];
  };
  const flushDiff = () => {
    const joined = diffBuf.join('\n').trimEnd();
    if (joined) segs.push({ type: 'diff', text: joined });
    diffBuf = [];
    diffHasHunk = false;
  };

  const countParenBalance = (s: string): number => {
    let bal = 0;
    for (let k = 0; k < s.length; k++) {
      const ch = s.charCodeAt(k);
      if (ch === 40) bal++;
      else if (ch === 41) bal--;
    }
    return bal;
  };

  for (let i = 0; i < lines.length; i++) {
    const ln = lines[i];
    const tr = ln.trim();

    if (inFence) {
      mdBuf.push(ln);
      const cm = parseMobileFenceClose(ln);
      if (cm && cm.ch === fenceChar && cm.len >= fenceLen) {
        if (fenceNested.length > 0) {
          const top = fenceNested[fenceNested.length - 1];
          if (cm.ch === top.ch && cm.len >= top.len && hasMobileNetFenceClosers(lines, i + 1, fenceChar, fenceLen, fenceNested.length)) {
            fenceNested.pop();
          } else {
            inFence = false;
            fenceNested.length = 0;
          }
        } else if (cm.indent > fenceIndent && hasMobileNetFenceClosers(lines, i + 1, fenceChar, fenceLen, 2)) {
          fenceNested.push({ ch: cm.ch, len: cm.len, indent: cm.indent, lang: '' });
        } else {
          inFence = false;
        }
        continue;
      }
      const om = parseMobileFenceOpen(ln);
      if (om && om.lang && om.ch === fenceChar && om.len >= fenceLen && (fenceIsDoc || om.indent > fenceIndent)) {
        if (hasMobileNetFenceClosers(lines, i + 1, fenceChar, fenceLen, fenceNested.length + 2)) {
          fenceNested.push({ ch: om.ch, len: om.len, indent: om.indent, lang: om.lang });
        }
      }
      continue;
    }

    // Active unified diff continuation MUST be evaluated before fenced code detection so
    // `.md` diff context lines like ` ```ts ` never break the diff or invert fence parity.
    if (diffBuf.length > 0) {
      const d = evalDiffContinuation(ln, tr, diffHasHunk, lines[i + 1]);
      if (d.ok) {
        diffHasHunk = d.nextHasHunk;
        diffBuf.push(ln);
        continue;
      }
      flushDiff();
    }

    // Fenced code block opening -> stays inside markdown segment.
    // Guard against orphaned bare closers (` ``` ` from a 32 KB cut) with no matching closer ahead.
    const fm = parseMobileFenceOpen(ln);
    if (fm) {
      if (!fm.lang && !hasMobileNetFenceClosers(lines, i + 1, fm.ch, fm.len, 1)) {
        continue;
      }
      inFence = true;
      fenceChar = fm.ch;
      fenceLen = fm.len;
      fenceIndent = fm.indent;
      fenceLang = fm.lang;
      fenceIsDoc = MOBILE_DOC_FENCE_LANGS.has(fm.lang.toLowerCase());
      fenceNested.length = 0;
      mdBuf.push(ln);
      continue;
    }

    // Drop pure box-drawing chrome dividers, empty input frames, and CLI quota/model status footers
    if (tr && isTerminalStatusFooterLine(tr)) {
      continue;
    }

    // Start of a new unified diff block
    if (tr.startsWith('diff --git ') || tr.startsWith('=== FILE:')) {
      flushMd();
      diffBuf.push(ln);
      diffHasHunk = false;
      continue;
    }

    // Native execution step checklist block (`::: 0/5 steps · ...` + `└ ● ...` / `○ ...` / `✓ ...`)
    const chkHdr = tr.match(TERM_CHECKLIST_HDR_RE);
    if (chkHdr) {
      const ratioM = chkHdr[1].match(/^(\d+)\s*\/\s*(\d+)/);
      const expectedTotal = ratioM ? parseInt(ratioM[2], 10) : 0;
      const titleParts = [chkHdr[1].replace(TERM_CLI_HINT_SUFFIX_RE, ' ').trim()];
      const chkItems: TerminalChecklistItem[] = [];
      let j = i + 1;
      let headerEndIdx = i;
      while (j < lines.length) {
        const nextRaw = lines[j];
        const nextTr = nextRaw.trim();
        if (!nextTr) {
          // Stop on blank line so normal agent prose (`● ...`) after a collapsed or partial
          // checklist is never swallowed into the checklist card.
          break;
        }
        if (isTerminalStatusFooterLine(nextTr)) {
          // Stop on horizontal dividers / CLI status chrome so post-divider prose is never bridged into the checklist.
          break;
        }
        const im = nextTr.match(TERM_CHECKLIST_ITEM_RE);
        if (im) {
          // Do not swallow top-level tool calls, standalone CLI spinners, or bare `● ` prose
          // when there is no tree prefix (`└`/`│`).
          const itemBody = im[2].trim();
          const hasNextChecklistSibling =
            j + 1 < lines.length && /^[└├│╰∟\s]*[✓✔☑○◯□☐]/.test(lines[j + 1].trim());
          if (
            !TERM_SUB_TREE_RE.test(nextTr) &&
            (TERM_BULLET_TOOL_CALL_RE.test(nextTr) ||
              (expectedTotal > 0 && chkItems.length >= expectedTotal) ||
              (TERM_GLYPH_SPINNER_RE.test(nextTr) &&
                (/\((?:esc\s+to\s+(?:cancel|interrupt)|ctrl\+\w+\s+to\s+expand)/i.test(nextTr) ||
                  TERM_BARE_ACTIVITY_RE.test(itemBody))) ||
              (chkItems.length === 0 && im[1] === '●' && !hasNextChecklistSibling))
          ) {
            break;
          }
          const glyph = im[1];
          const state: 'done' | 'active' | 'pending' =
            glyph === '✓' || glyph === '✔' || glyph === '☑'
              ? 'done'
              : glyph === '●' || glyph === '◉' || /[\u2801-\u28FF✶✻✽✢✳◐◑◒◓◌]/.test(glyph)
                ? 'active'
                : 'pending';
          chkItems.push({ state, text: redactTerminalSecrets(itemBody) });
          j++;
          continue;
        }
        // Indented continuation line of the previous checklist item (e.g. 80-col PTY wrap)
        if (
          chkItems.length > 0 &&
          /^\s{2,}/.test(nextRaw) &&
          !/^[└├│╰∟]/.test(nextTr) &&
          !/^(?:#{1,6}\s|```|~~~|❯|›|diff --git |=== FILE:|>\s|\||[-*+]\s|\d+[.)]\s|[-*_─━═]{3,}$)/.test(nextTr) &&
          !isTerminalActivityStart(nextTr) &&
          !TERM_CHECKLIST_HDR_RE.test(nextTr)
        ) {
          const lastItem = chkItems[chkItems.length - 1];
          const sep = /[(/\\._:-]$/.test(lastItem.text) ? '' : ' ';
          lastItem.text = redactTerminalSecrets(`${lastItem.text}${sep}${nextTr}`);
          j++;
          continue;
        }
        // Remaining active/pending checklist item whose leading spinner/bullet glyph was stripped by PTY
        if (
          chkItems.length > 0 &&
          expectedTotal > 0 &&
          chkItems.length < expectedTotal &&
          nextTr.length <= 140 &&
          !/^(?:#{1,6}\s|```|~~~|❯|›|diff --git |=== FILE:|>\s|\||[-*+]\s|\d+[.)]\s|[-*_─━═]{3,}$)/.test(nextTr) &&
          !isTerminalActivityStart(nextTr) &&
          !TERM_CHECKLIST_HDR_RE.test(nextTr)
        ) {
          const hasActive = chkItems.some(it => it.state === 'active');
          chkItems.push({ state: hasActive ? 'pending' : 'active', text: redactTerminalSecrets(nextTr) });
          j++;
          continue;
        }
        // Wrapped subtitle right after header before items begin (only while header is still open)
        const curTitleJoined = titleParts.join(' ');
        const headerLooksOpen =
          countParenBalance(curTitleJoined) > 0 ||
          /[(,]$/.test(curTitleJoined) ||
          /^\(?ctrl\+\w+\s+to\s+expand|^expand\)/i.test(nextTr);
        const lookaheadTr = j + 1 < lines.length ? lines[j + 1].trim() : '';
        const lookaheadIm = lookaheadTr ? lookaheadTr.match(TERM_CHECKLIST_ITEM_RE) : null;
        const lookaheadIsRealItem = Boolean(
          lookaheadIm &&
            (TERM_SUB_TREE_RE.test(lookaheadTr) ||
              (!TERM_BULLET_TOOL_CALL_RE.test(lookaheadTr) &&
                !(TERM_GLYPH_SPINNER_RE.test(lookaheadTr) && TERM_BARE_ACTIVITY_RE.test(lookaheadIm[2].trim())) &&
                lookaheadIm[1] !== '●')),
        );
        if (
          chkItems.length === 0 &&
          !isTerminalActivityStart(nextTr) &&
          !TERM_CHECKLIST_HDR_RE.test(nextTr) &&
          !/^(?:#{1,6}\s|```|~~~|❯|›|●\s+|>\s|\||[-*+]\s|\d+[.)]\s)/.test(nextTr) &&
          titleParts.length < 3 &&
          (headerLooksOpen || lookaheadIsRealItem)
        ) {
          titleParts.push(nextTr);
          headerEndIdx = j;
          j++;
          continue;
        }
        break;
      }
      if (chkItems.length > 0) {
        flushMd();
        const cleanedTitle = redactTerminalSecrets(
          titleParts
            .join(' ')
            .replace(TERM_CLI_HINT_SUFFIX_RE, ' ')
            .replace(/\s{2,}/g, ' ')
            .trim(),
        );
        segs.push({ type: 'checklist', title: cleanedTitle, items: chkItems });
        i = j - 1;
        continue;
      }
      // Collapsed checklist status line (`4/5 steps · Calling MCP tool... 3s` without expanded item lines):
      // join any wrapped continuation lines and render cleanly as a compact tool activity row.
      const collapsedCombined = titleParts.reduce((acc, part) => {
        if (!acc) return part;
        const noSpace =
          /[(/\\_:-]$/.test(acc) ||
          (/(?<!\.)\.$/.test(acc) && /^[A-Za-z0-9_]/.test(part));
        return `${acc}${noSpace ? '' : ' '}${part}`;
      }, '');
      const collapsedTitle = collapsedCombined
        .replace(TERM_CLI_HINT_SUFFIX_RE, ' ')
        .replace(TERM_SECRET_ASSIGN_RE, '$1***$3')
        .replace(/\s{2,}/g, ' ')
        .trim();
      if (collapsedTitle) {
        flushMd();
        segs.push({ type: 'activity', kind: 'tool', text: collapsedTitle });
        i = headerEndIdx;
        continue;
      }
    }

    // User prompt line (`❯ ...` / `› ...` / Codex zero-space `›任务：...` / top-level SSOT `> ...`)
    const trNorm = tr.replace(/\u00a0/g, ' ');
    const isTopLevelPrompt =
      /^(?:[❯›]\s+\S|›\S)/.test(trNorm) ||
      (/^>\s+\S/.test((lines[i] || '').replace(/\u00a0/g, ' ')) && !/^>\s+(?:`|\*\*|\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]|>)/.test(trNorm));
    if (isTopLevelPrompt && !/^›\s*Ask Codex to do anything\b/i.test(trNorm)) {
      const promptBody = trNorm.replace(/^(?:[>❯›]\s+|›(?=\S))/, '').replace(TERM_CLI_HINT_SUFFIX_RE, '').trim();
      if (promptBody && !isTerminalStatusFooterLine(promptBody)) {
        flushMd();
        segs.push({ type: 'prompt', text: promptBody });
      }
      continue;
    }

    // Agent tool/thought activity line (spinner glyph, bullet tool call, or bare activity).
    // Join PTY-wrapped continuation lines when parentheses remain unbalanced (e.g.
    // `Calling 1 MCP tool (magpie/\nyunxiao__...) (ctrl+o to\nexpand)`).
    if (isTerminalActivityStart(tr)) {
      flushMd();
      const rowDetails = lineDetails[i];
      let combined = tr;
      let consumedCont = 0;
      while (
        consumedCont < 3 &&
        i + 1 < lines.length &&
        (countParenBalance(combined) > 0 || /[(,]$/.test(combined))
      ) {
        const nextTr = lines[i + 1].trim();
        if (
          !nextTr ||
          isTerminalStatusFooterLine(nextTr) ||
          isTerminalActivityStart(nextTr) ||
          TERM_CHECKLIST_HDR_RE.test(nextTr) ||
          TERM_CHECKLIST_ITEM_RE.test(nextTr) ||
          TERM_SUB_TREE_RE.test(nextTr) ||
          /^(?:#{1,6}\s|`{3,}|~{3,}|diff --git |=== FILE:|●\s+|[❯›]\s+\S|[-*+]\s|\d+[.)]\s|>\s|\|)/.test(nextTr)
        ) {
          break;
        }
        const sep = /[(/\\._:-]$/.test(combined) ? '' : ' ';
        combined = `${combined}${sep}${nextTr}`;
        i++;
        consumedCont++;
      }
      const body = combined
        .replace(/^[●○◯•◦▸▾◌◐◑◒◓\u2801-\u28FF✶✻✽✢✳]\s+/, '')
        .replace(TERM_CLI_HINT_SUFFIX_RE, ' ')
        .replace(TERM_SECRET_ASSIGN_RE, '$1***$3')
        .replace(/\s{2,}/g, ' ')
        .trim();
      const kind: 'thought' | 'tool' | 'error' | 'ok' = /^Thought|^Thinking|^正在思考/i.test(body)
        ? 'thought'
        : /\b(error|failed|fatal|panic)\b/i.test(body)
          ? 'error'
          : 'tool';
      segs.push(rowDetails && rowDetails.length > 0 ? { type: 'activity', kind, text: body, details: rowDetails } : { type: 'activity', kind, text: body });
      continue;
    }

    // Sub-tree output line immediately following an activity line (e.g. `└ Interrupted...` or `└ 12 lines`)
    if (TERM_SUB_TREE_RE.test(tr) && segs.length > 0 && segs[segs.length - 1].type === 'activity' && mdBuf.length === 0) {
      const prev = segs[segs.length - 1];
      if (prev.type === 'activity') {
        const subClean = tr
          .replace(TERM_CLI_HINT_SUFFIX_RE, ' ')
          .replace(TERM_SECRET_ASSIGN_RE, '$1***$3')
          .trim();
        prev.text = `${prev.text}\n${subClean}`;
        continue;
      }
    }

    // Strip leading CLI bullet glyph (`● ` at col 0 used by Claude/Codex before prose paragraphs/headings)
    if (/^●\s+/.test(tr)) {
      mdBuf.push(ln.replace(/^(\s*)●\s+/, '$1'));
      continue;
    }

    mdBuf.push(ln);
  }

  flushDiff();
  flushMd();
  if (useCache) {
    lruSet(termSegmentsCache, input, segs, TERM_SEGMENTS_CACHE_CAP);
  }
  return segs;
}
