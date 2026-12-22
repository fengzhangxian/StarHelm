export interface ParsedLocalFileRef {
  raw: string;
  filePart: string;
  linePart: string;
  baseName: string;
  ext: string;
  isImage: boolean;
  isHtml: boolean;
  isMarkdown: boolean;
}

const IMAGE_EXTS = new Set([
  '.png',
  '.jpg',
  '.jpeg',
  '.webp',
  '.gif',
  '.bmp',
  '.svg',
  '.ico',
  '.avif',
]);

const HTML_EXTS = new Set(['.html', '.htm']);
const MD_EXTS = new Set(['.md', '.mdx', '.markdown']);

const KNOWN_FILE_EXTS = new Set([
  ...IMAGE_EXTS,
  ...HTML_EXTS,
  ...MD_EXTS,
  '.go',
  '.ts',
  '.tsx',
  '.js',
  '.jsx',
  '.mjs',
  '.cjs',
  '.java',
  '.kt',
  '.kts',
  '.py',
  '.rs',
  '.c',
  '.h',
  '.cpp',
  '.cc',
  '.hpp',
  '.cs',
  '.swift',
  '.dart',
  '.rb',
  '.php',
  '.json',
  '.jsonl',
  '.yaml',
  '.yml',
  '.xml',
  '.sql',
  '.css',
  '.scss',
  '.less',
  '.vue',
  '.svelte',
  '.sh',
  '.bash',
  '.zsh',
  '.ps1',
  '.toml',
  '.ini',
  '.conf',
  '.properties',
  '.cfg',
  '.csv',
  '.tsv',
  '.txt',
  '.log',
  '.diff',
  '.patch',
  '.pdf',
  '.doc',
  '.docx',
  '.xls',
  '.xlsx',
  '.ppt',
  '.pptx',
  '.zip',
  '.tar',
  '.gz',
  '.env',
  '.gradle',
]);

export function cleanFileUri(raw: string): string {
  let s = String(raw || '').trim().replace(/^<|>$/g, '').trim();
  if (!s) return '';
  if (/^file:\/\//i.test(s)) {
    s = s.replace(/^file:\/\//i, '');
    try {
      s = decodeURIComponent(s);
    } catch {
      // keep raw if malformed percent encoding
    }
    if (/^\/[A-Za-z]:/.test(s)) {
      s = s.slice(1);
    }
    return s;
  }
  // Decode percent-encoded local paths (e.g. `images/%E6%88%AA%E5%9B%BE%201.png` from Obsidian/Typora/VS Code)
  if (!/^(?:https?|data|dingtalk-media|dingtalk-file|source-media):/i.test(s) && /%[0-9A-Fa-f]{2}/.test(s)) {
    try {
      s = decodeURIComponent(s);
    } catch {
      // keep raw if literal '%' sequence
    }
  }
  return s;
}

export function getParentDir(filePath?: string | null): string {
  const s = cleanFileUri(String(filePath || ''));
  if (!s) return '';
  const trimmed = s.replace(/[\\/]+$/, '');
  const idx = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'));
  if (idx <= 0) return '';
  // Keep Windows drive root e.g. `D:\`
  if (idx === 2 && /^[A-Za-z]:/.test(trimmed)) return trimmed.slice(0, 3);
  return trimmed.slice(0, idx);
}

export function isAbsoluteLocalPath(p: string): boolean {
  const s = String(p || '').trim();
  return /^[A-Za-z]:[\\/]/.test(s) || s.startsWith('/');
}

/**
 * Resolves a relative local path (e.g. `./images/a.png`, `../shots/b.png`, `arch.png`)
 * against the parent directory of the currently opened Markdown/HTML file.
 */
export function resolveRelativeToBaseDir(rawPath: string, baseDir?: string | null): string {
  const cleaned = cleanFileUri(rawPath);
  if (!cleaned || !baseDir) return cleaned;
  if (/^(?:https?|data|dingtalk-media|dingtalk-file|source-media):/i.test(cleaned)) {
    return cleaned;
  }
  if (isAbsoluteLocalPath(cleaned)) return cleaned;

  const base = cleanFileUri(baseDir).replace(/[\\/]+$/, '');
  if (!base) return cleaned;
  const isWin = /^[A-Za-z]:/.test(base) || base.includes('\\');
  const normBase = base.replace(/\\/g, '/');
  const normRel = cleaned.replace(/\\/g, '/');

  let prefix = '';
  let baseParts: string[] = [];
  if (/^[A-Za-z]:/.test(normBase)) {
    prefix = normBase.slice(0, 2);
    baseParts = normBase.slice(2).split('/').filter(Boolean);
  } else if (normBase.startsWith('/')) {
    prefix = '/';
    baseParts = normBase.slice(1).split('/').filter(Boolean);
  } else {
    baseParts = normBase.split('/').filter(Boolean);
  }

  for (const seg of normRel.split('/')) {
    if (!seg || seg === '.') continue;
    if (seg === '..') {
      if (baseParts.length > 0) baseParts.pop();
    } else {
      baseParts.push(seg);
    }
  }

  if (prefix === '/') {
    return '/' + baseParts.join('/');
  }
  if (prefix) {
    return isWin ? `${prefix}\\${baseParts.join('\\')}` : `${prefix}/${baseParts.join('/')}`;
  }
  return baseParts.join(isWin ? '\\' : '/');
}

export function extractExt(filePath?: string | null): string {
  if (!filePath || typeof filePath !== 'string') return '';
  const clean = filePath.split(/[?#]/)[0];
  const slash = Math.max(clean.lastIndexOf('/'), clean.lastIndexOf('\\'));
  const base = slash >= 0 ? clean.slice(slash + 1) : clean;
  const dot = base.lastIndexOf('.');
  if (dot <= 0) return '';
  return base.slice(dot).toLowerCase();
}

export function isImageExt(ext: string): boolean {
  return IMAGE_EXTS.has(ext.toLowerCase());
}

export function isHtmlExt(ext: string): boolean {
  return HTML_EXTS.has(ext.toLowerCase());
}

export function isMarkdownExt(ext: string): boolean {
  return MD_EXTS.has(ext.toLowerCase());
}

export function parseLocalFileRef(raw: string): ParsedLocalFileRef {
  let cleaned = cleanFileUri(raw);
  let linePart = '';
  const isRemoteScheme = /^(?:https?|data|dingtalk-media|dingtalk-file|source-media):/i.test(cleaned);

  if (!isRemoteScheme) {
    // Match #L12-L34 or #L12
    const hashLine = cleaned.match(/#L(\d+(?:-L?\d+)?)$/i);
    if (hashLine) {
      linePart = hashLine[1].replace(/L/gi, '');
      cleaned = cleaned.slice(0, hashLine.index);
    } else {
      // Strip query/hash
      cleaned = cleaned.replace(/[?#].*$/, '');
      // Match trailing :123 or :123-145 or :123:45 (avoiding Windows drive C:)
      const colonLine = cleaned.match(/:(\d+(?:[-:]\d+)?)$/);
      if (colonLine && (colonLine.index || 0) > 2) {
        linePart = colonLine[1];
        cleaned = cleaned.slice(0, colonLine.index);
      }
    }
  }

  const baseSource = isRemoteScheme ? cleaned.replace(/[?#].*$/, '') : cleaned;
  const slash = Math.max(baseSource.lastIndexOf('/'), baseSource.lastIndexOf('\\'));
  const baseName = slash >= 0 ? baseSource.slice(slash + 1) : baseSource;
  const ext = extractExt(baseName);

  return {
    raw,
    filePart: cleaned,
    linePart,
    baseName: baseName || cleaned,
    ext,
    isImage: isImageExt(ext),
    isHtml: isHtmlExt(ext),
    isMarkdown: isMarkdownExt(ext),
  };
}

const BRAND_JS_RE =
  /^(?:node|next|nuxt|vue|react|angular|svelte|express|nest|three|chart|d3|p5|anime|gsap|highlight|prism|marked|mermaid|socket|electron|tauri|expo|vite|webpack|rollup|esbuild|babel|eslint|prettier|jest|vitest|cypress|playwright|dayjs|moment|lodash|axios|redux|zustand|tailwind|bootstrap|jquery|alpine|solid|qwik|astro|remix|gatsby|strapi|prisma|drizzle|sequelize|mongoose|typeorm)\.js$/i;

export function isLikelyLocalFilePath(raw: string): boolean {
  const s = String(raw || '').trim();
  if (!s || s.length > 360 || /[\r\n]/.test(s)) return false;
  if (/^(?:https?|mailto|tel|javascript|data|dingtalk-media|dingtalk-file|starhelm):/i.test(s)) {
    return false;
  }
  if (/^file:\/\//i.test(s)) return true;

  const { filePart, ext } = parseLocalFileRef(s);
  if (!ext || !KNOWN_FILE_EXTS.has(ext)) return false;

  // Windows absolute path: C:\... or D:/...
  if (/^[A-Za-z]:[\\/]/.test(filePart)) return true;
  // Unix absolute path: real host paths only (exclude /app/ and /data/ which collide with REST API routes!)
  if (/^\/(?:Users|home|tmp|var|opt|etc|srv|mnt|Volumes|workspace)\//i.test(filePart)) return true;
  // Relative path with directory separator (e.g. docs/plan.md, internal/app/service.go:120, ./report.html)
  if (/^(?:\.\.?[\\/])?[A-Za-z0-9_\u4e00-\u9fa5.-]+[\\/][^\s<>"]+/.test(filePart)) return true;
  // Standalone filename with unambiguous previewable extension (excluding JS framework/library names like Node.js)
  if (/^[A-Za-z0-9_\u4e00-\u9fa5][A-Za-z0-9_\u4e00-\u9fa5.-]*\.[A-Za-z0-9]{2,8}$/.test(filePart)) {
    if (BRAND_JS_RE.test(filePart)) return false;
    return true;
  }
  return false;
}

export function isProxyImageUrl(url: string): boolean {
  const u = String(url || '').trim();
  if (/^dingtalk-media:\/\//i.test(u)) return true;
  if (/^https?:\/\//i.test(u)) {
    return /devops\.aliyun\.com|fileIdentifier=|dida365\.com|ticktick\.com|aliyuncs\.com|dingtalk\.com|alicdn\.com/i.test(
      u,
    );
  }
  return false;
}

/**
 * Returns true ONLY when a bare URL in prose is genuinely an image resource
 * (never turns Yunxiao workitem webpages or DingTalk Alidocs links into broken image boxes!).
 */
export function isBareImageUrl(url: string): boolean {
  const u = String(url || '').trim();
  if (/^dingtalk-media:\/\//i.test(u) || /^data:image\//i.test(u)) return true;
  if (!/^https?:\/\//i.test(u)) return false;
  if (isDirectImageUrl(u)) return true;
  // Yunxiao workitem inline image proxy endpoint explicitly carries fileIdentifier=
  if (/devops\.aliyun\.com\/projex\/api\/workitem\/file\/url\?[^\s]*fileIdentifier=/i.test(u)) {
    return true;
  }
  return false;
}

export function isDirectImageUrl(url: string): boolean {
  const u = String(url || '').trim();
  if (/^data:image\//i.test(u)) return true;
  if (!/^https?:\/\//i.test(u)) return false;
  const clean = u.split(/[?#]/)[0];
  return isImageExt(extractExt(clean));
}

export function formatFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / 1024 / 1024).toFixed(2)} MB`;
}
