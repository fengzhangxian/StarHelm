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
  let s = String(raw || '').trim();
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
  }
  return s;
}

export function extractExt(filePath: string): string {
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

  const slash = Math.max(cleaned.lastIndexOf('/'), cleaned.lastIndexOf('\\'));
  const baseName = slash >= 0 ? cleaned.slice(slash + 1) : cleaned;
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
  // Unix absolute path: /Users/... /home/... /tmp/... /var/...
  if (/^\/(?:Users|home|tmp|var|opt|etc|srv|mnt|Volumes|app|workspace|data)\//i.test(filePart)) return true;
  // Relative path with directory separator (e.g. docs/plan.md, internal/app/service.go:120, ./report.html)
  if (/^(?:\.\.?[\\/])?[A-Za-z0-9_\u4e00-\u9fa5.-]+[\\/][^\s<>"]+/.test(filePart)) return true;
  // Standalone filename with unambiguous previewable extension (e.g. report.html, shot.png, README.md, service.go:12)
  if (/^[A-Za-z0-9_\u4e00-\u9fa5][A-Za-z0-9_\u4e00-\u9fa5.-]*\.[A-Za-z0-9]{2,8}$/.test(filePart)) {
    // Reject obvious domain-like strings such as node.js? No, node.js is valid; reject bare TLD domains like example.com (not in KNOWN_FILE_EXTS anyway)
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
