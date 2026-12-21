import { Platform } from 'react-native';
import * as FileSystem from 'expo-file-system';
import * as Sharing from 'expo-sharing';
import * as MediaLibrary from 'expo-media-library';
import type { PreviewFilePayload } from '../context/PreviewContext';

const MAX_EXPORT_FILENAME_LEN = 80;

export function sanitizeFileName(raw: string, fallback = 'starhelm-file'): string {
  const cleaned = String(raw || '')
    .replace(/[\\/:*?"<>|\r\n\0]+/g, '_')
    .trim();
  if (!cleaned || cleaned === '.' || cleaned === '..' || /^\.+$/.test(cleaned)) {
    return fallback;
  }
  if (cleaned.length <= MAX_EXPORT_FILENAME_LEN) {
    return cleaned;
  }
  const dotIdx = cleaned.lastIndexOf('.');
  const hasExt = dotIdx > 0 && dotIdx < cleaned.length - 1;
  const ext = hasExt ? cleaned.slice(dotIdx) : '';
  if (ext && ext.length <= 12 && ext.length < MAX_EXPORT_FILENAME_LEN) {
    const maxStemLen = MAX_EXPORT_FILENAME_LEN - ext.length;
    const stem =
      cleaned.slice(0, maxStemLen).replace(/\.+$/, '') ||
      fallback.slice(0, maxStemLen);
    return `${stem}${ext}`;
  }
  return cleaned.slice(0, MAX_EXPORT_FILENAME_LEN);
}

function isPrivateOrBlockedIpv4(octets: [number, number, number, number]): boolean {
  const [a, b] = octets;
  if (a === 0) return true; // 0.0.0.0/8 unspecified
  if (a === 10) return true; // 10.0.0.0/8 RFC1918
  if (a === 100 && b >= 64 && b <= 127) return true; // 100.64.0.0/10 CGNAT
  if (a === 127) return true; // 127.0.0.0/8 loopback
  if (a === 169 && b === 254) return true; // 169.254.0.0/16 link-local / metadata
  if (a === 172 && b >= 16 && b <= 31) return true; // 172.16.0.0/12 RFC1918
  if (a === 192 && b === 168) return true; // 192.168.0.0/16 RFC1918
  if (a >= 224) return true; // 224.0.0.0/4 multicast & 240.0.0.0/4 reserved
  return false;
}

function parseIpv4Octets(host: string): [number, number, number, number] | null {
  const m = host.match(/^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/);
  if (!m) return null;
  const nums = [Number(m[1]), Number(m[2]), Number(m[3]), Number(m[4])];
  if (nums.some(n => !Number.isInteger(n) || n < 0 || n > 255)) return null;
  return [nums[0], nums[1], nums[2], nums[3]];
}

function parseIpv4Number(part: string): number | null {
  if (!part) return null;
  let radix = 10;
  let digits = part;
  if (digits.length >= 2 && (digits.startsWith('0x') || digits.startsWith('0X'))) {
    radix = 16;
    digits = digits.slice(2);
  } else if (digits.length >= 2 && digits.startsWith('0')) {
    radix = 8;
    digits = digits.slice(1);
  }
  if (!digits) return null;
  if (radix === 16 && !/^[0-9a-f]+$/i.test(digits)) return null;
  if (radix === 8 && !/^[0-7]+$/.test(digits)) return null;
  if (radix === 10 && !/^\d+$/.test(digits)) return null;
  let val = 0;
  for (let i = 0; i < digits.length; i++) {
    const d = parseInt(digits[i], radix);
    val = val * radix + d;
    if (val > 0xffffffff) return null;
  }
  return val;
}

function isNumericIpv4Candidate(host: string): boolean {
  if (!host || host.includes(':')) return false;
  const parts = host.split('.');
  let hasNonEmpty = false;
  let allNumericLike = true;
  for (const part of parts) {
    if (part === '') continue;
    hasNonEmpty = true;
    if (!/^(?:0x[0-9a-f]*|\d+)$/i.test(part)) {
      allNumericLike = false;
      break;
    }
  }
  if (!hasNonEmpty) return false;
  if (allNumericLike) return true;
  const lastPart = parts[parts.length - 1];
  return Boolean(lastPart && /^(?:0x[0-9a-f]+|\d+)$/i.test(lastPart));
}

export function parseFlexibleIpv4Octets(host: string): [number, number, number, number] | null {
  if (!host || host.includes(':')) return null;
  const parts = host.split('.');
  if (parts.length < 1 || parts.length > 4) return null;
  const nums: number[] = [];
  for (const part of parts) {
    const parsed = parseIpv4Number(part);
    if (parsed === null) return null;
    nums.push(parsed);
  }
  for (let i = 0; i < nums.length - 1; i++) {
    if (nums[i] > 255) return null;
  }
  const last = nums[nums.length - 1];
  const maxLastExclusive = Math.pow(256, 5 - nums.length);
  if (last >= maxLastExclusive) return null;
  let ipv4 = last;
  for (let i = 0; i < nums.length - 1; i++) {
    ipv4 += nums[i] * Math.pow(256, 3 - i);
  }
  return [
    (ipv4 >>> 24) & 0xff,
    (ipv4 >>> 16) & 0xff,
    (ipv4 >>> 8) & 0xff,
    ipv4 & 0xff,
  ];
}

function parseIpv6Groups(rawIp: string): number[] | null {
  const clean = rawIp.split('%')[0].toLowerCase();
  if (!clean) return null;

  let expanded = clean;
  if (clean.includes('.')) {
    const lastColon = clean.lastIndexOf(':');
    if (lastColon < 0) return null;
    const v4 = parseIpv4Octets(clean.slice(lastColon + 1));
    if (!v4) return null;
    const hi = ((v4[0] << 8) | v4[1]).toString(16);
    const lo = ((v4[2] << 8) | v4[3]).toString(16);
    expanded = `${clean.slice(0, lastColon + 1)}${hi}:${lo}`;
  }

  const doubleColonParts = expanded.split('::');
  if (doubleColonParts.length > 2) return null;

  let rawGroups: string[];
  if (doubleColonParts.length === 2) {
    const left = doubleColonParts[0] ? doubleColonParts[0].split(':') : [];
    const right = doubleColonParts[1] ? doubleColonParts[1].split(':') : [];
    const missing = 8 - (left.length + right.length);
    if (missing < 1) return null;
    rawGroups = [...left, ...Array<string>(missing).fill('0'), ...right];
  } else {
    rawGroups = expanded.split(':');
    if (rawGroups.length !== 8) return null;
  }

  const groups: number[] = [];
  for (const part of rawGroups) {
    if (!/^[0-9a-f]{1,4}$/.test(part)) return null;
    groups.push(parseInt(part, 16));
  }
  return groups;
}

function isPrivateOrBlockedIpv6(groups: number[]): boolean {
  const [g0, g1, g2, g3, g4, g5, g6, g7] = groups;
  const allZeroPrefix = g0 === 0 && g1 === 0 && g2 === 0 && g3 === 0 && g4 === 0;
  // :: (unspecified) and ::1 (loopback)
  if (allZeroPrefix && g5 === 0 && g6 === 0 && (g7 === 0 || g7 === 1)) return true;
  // fe80::/10 link-local
  if ((g0 & 0xffc0) === 0xfe80) return true;
  // fc00::/7 ULA
  if ((g0 & 0xfe00) === 0xfc00) return true;
  // ff00::/8 multicast
  if ((g0 & 0xff00) === 0xff00) return true;
  // ::ffff:0:0/96 IPv4-mapped IPv6
  if (allZeroPrefix && g5 === 0xffff) {
    return isPrivateOrBlockedIpv4([(g6 >> 8) & 0xff, g6 & 0xff, (g7 >> 8) & 0xff, g7 & 0xff]);
  }
  // ::0:0/96 IPv4-compatible IPv6
  if (allZeroPrefix && g5 === 0 && (g6 !== 0 || g7 > 1)) {
    return isPrivateOrBlockedIpv4([(g6 >> 8) & 0xff, g6 & 0xff, (g7 >> 8) & 0xff, g7 & 0xff]);
  }
  // 64:ff9b::/96 NAT64 well-known prefix
  if (g0 === 0x0064 && g1 === 0xff9b && g2 === 0 && g3 === 0 && g4 === 0 && g5 === 0) {
    return isPrivateOrBlockedIpv4([(g6 >> 8) & 0xff, g6 & 0xff, (g7 >> 8) & 0xff, g7 & 0xff]);
  }
  // 64:ff9b:1::/48 Local-Use NAT64 (RFC 8215)
  if (g0 === 0x0064 && g1 === 0xff9b && g2 === 0x0001) return true;
  // 2002::/16 6to4 (RFC 3056)
  if (g0 === 0x2002) return true;
  // 2001:0000::/32 Teredo (RFC 4380)
  if (g0 === 0x2001 && g1 === 0x0000) return true;
  // 0100::/64 Discard-Only (RFC 6666)
  if (g0 === 0x0100 && g1 === 0 && g2 === 0 && g3 === 0) return true;
  return false;
}

export function validateSafeRemoteExportUrl(rawUrl: string): string {
  const trimmed = String(rawUrl || '').trim();
  if (!trimmed) {
    throw new Error('无效的远程导出地址');
  }
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    throw new Error('无效的远程导出地址');
  }
  if (parsed.protocol !== 'https:') {
    throw new Error('仅允许导出 HTTPS 远程地址');
  }
  if (parsed.username || parsed.password) {
    throw new Error('远程导出地址不允许包含认证凭据');
  }

  const rawHost = parsed.hostname.toLowerCase().replace(/\.+$/, '');
  const host = rawHost.startsWith('[') && rawHost.endsWith(']') ? rawHost.slice(1, -1) : rawHost;
  if (!host) {
    throw new Error('远程导出地址缺少有效主机名');
  }

  if (
    host === 'localhost' ||
    host.endsWith('.localhost') ||
    host.endsWith('.local') ||
    host.endsWith('.internal')
  ) {
    throw new Error('禁止导出本机或内网域名地址');
  }

  if (host.includes(':')) {
    const groups = parseIpv6Groups(host);
    if (!groups || isPrivateOrBlockedIpv6(groups)) {
      throw new Error('禁止导出内网、回环或保留 IPv6 地址');
    }
    return parsed.toString();
  }

  if (isNumericIpv4Candidate(host)) {
    const ipv4 = parseFlexibleIpv4Octets(host);
    if (!ipv4) {
      throw new Error('无效的远程导出主机名');
    }
    if (isPrivateOrBlockedIpv4(ipv4)) {
      throw new Error('禁止导出内网、回环或保留 IP 地址');
    }
    return parsed.toString();
  }

  return parsed.toString();
}

function guessExtFromMime(mime?: string): string {
  const m = String(mime || '').toLowerCase();
  if (m.includes('png')) return '.png';
  if (m.includes('jpeg') || m.includes('jpg')) return '.jpg';
  if (m.includes('webp')) return '.webp';
  if (m.includes('gif')) return '.gif';
  if (m.includes('svg')) return '.svg';
  if (m.includes('html')) return '.html';
  if (m.includes('markdown')) return '.md';
  if (m.includes('json')) return '.json';
  if (m.includes('pdf')) return '.pdf';
  if (m.includes('text/')) return '.txt';
  return '';
}

function parseDataUrl(dataUrl: string): { mime: string; base64: string } | null {
  const m = String(dataUrl || '').match(/^data:([^;]+);base64,([\s\S]+)$/i);
  if (!m) return null;
  return { mime: m[1].trim(), base64: m[2].trim() };
}

export const EXPORT_TEMP_PREFIX = 'sh_exp_';
const EXPORT_DOWNLOAD_TIMEOUT_MS = 25_000;

async function downloadFileWithTimeout(
  url: string,
  fileUri: string,
  timeoutMs = EXPORT_DOWNLOAD_TIMEOUT_MS,
): Promise<FileSystem.FileSystemDownloadResult> {
  const effectiveTimeout = Math.max(1, Math.floor(timeoutMs));
  const resumable = FileSystem.createDownloadResumable(url, fileUri);
  let timer: ReturnType<typeof setTimeout> | null = null;
  let timedOut = false;

  const timeoutPromise = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      timedOut = true;
      reject(new Error(`下载图片超时（超过 ${Math.ceil(effectiveTimeout / 1000)} 秒）`));
      void resumable.cancelAsync().catch(() => {});
    }, effectiveTimeout);
  });

  try {
    const dl = await Promise.race([resumable.downloadAsync(), timeoutPromise]);
    if (timedOut) {
      throw new Error(`下载图片超时（超过 ${Math.ceil(effectiveTimeout / 1000)} 秒）`);
    }
    if (!dl || typeof dl.status !== 'number' || dl.status < 200 || dl.status >= 300) {
      const code = dl?.status;
      throw new Error(code ? `下载图片失败（HTTP ${code}）` : '下载图片失败或已取消');
    }
    return dl;
  } catch (err) {
    await FileSystem.deleteAsync(fileUri, { idempotent: true }).catch(() => {});
    throw err;
  } finally {
    if (timer) clearTimeout(timer);
  }
}

/**
 * Materializes a preview payload (image dataUrl/https, HTML, Markdown, code, or base64 binary)
 * into a local cache file URI suitable for sharing or saving.
 */
async function materializePayloadToCache(
  payload: PreviewFilePayload,
  titleFallback: string,
): Promise<{
  uri: string;
  fileName: string;
  mimeType: string;
  isBase64: boolean;
  isTempFile: boolean;
  rawBase64?: string;
  rawText?: string;
}> {
  const cacheDir = FileSystem.cacheDirectory || FileSystem.documentDirectory;
  if (!cacheDir) throw new Error('无法访问本机缓存目录');

  let mimeType = payload.mimeType || 'application/octet-stream';
  let fileName = sanitizeFileName(payload.name || titleFallback);

  if (payload.kind === 'image' && payload.dataUrl) {
    const parsed = parseDataUrl(payload.dataUrl);
    if (parsed) {
      mimeType = parsed.mime || mimeType;
      if (!/\.[a-z0-9]{2,5}$/i.test(fileName)) {
        fileName += guessExtFromMime(mimeType) || '.png';
      }
      const uri = `${cacheDir}${EXPORT_TEMP_PREFIX}${Date.now()}_${fileName}`;
      await FileSystem.writeAsStringAsync(uri, parsed.base64, {
        encoding: FileSystem.EncodingType.Base64,
      });
      return { uri, fileName, mimeType, isBase64: true, isTempFile: true, rawBase64: parsed.base64 };
    }
    if (/^file:\/\//i.test(payload.dataUrl)) {
      const info = await FileSystem.getInfoAsync(payload.dataUrl);
      if (!info.exists) {
        throw new Error('本地缓存图片不存在或已被清理，请重新打开预览');
      }
      if (!/\.[a-z0-9]{2,5}$/i.test(fileName)) {
        const uriExt = payload.dataUrl.match(/\.([a-z0-9]{2,5})(?:[?#]|$)/i)?.[1];
        fileName += uriExt ? `.${uriExt.toLowerCase()}` : guessExtFromMime(mimeType) || '.png';
      }
      if (mimeType === 'application/octet-stream') {
        const lower = fileName.toLowerCase();
        if (lower.endsWith('.jpg') || lower.endsWith('.jpeg')) mimeType = 'image/jpeg';
        else if (lower.endsWith('.webp')) mimeType = 'image/webp';
        else if (lower.endsWith('.gif')) mimeType = 'image/gif';
        else if (lower.endsWith('.svg')) mimeType = 'image/svg+xml';
        else mimeType = 'image/png';
      }
      return { uri: payload.dataUrl, fileName, mimeType, isBase64: true, isTempFile: false };
    }
    if (/^https?:\/\//i.test(payload.dataUrl)) {
      const safeUrl = validateSafeRemoteExportUrl(payload.dataUrl);
      if (!/\.[a-z0-9]{2,5}$/i.test(fileName)) {
        fileName += '.png';
      }
      const uri = `${cacheDir}${EXPORT_TEMP_PREFIX}${Date.now()}_${fileName}`;
      const dl = await downloadFileWithTimeout(safeUrl, uri, EXPORT_DOWNLOAD_TIMEOUT_MS);
      return { uri: dl.uri, fileName, mimeType: mimeType || 'image/png', isBase64: true, isTempFile: true };
    }
  }

  if (payload.dataBase64) {
    if (!/\.[a-z0-9]{2,5}$/i.test(fileName)) {
      fileName += guessExtFromMime(mimeType);
    }
    const uri = `${cacheDir}${EXPORT_TEMP_PREFIX}${Date.now()}_${fileName}`;
    await FileSystem.writeAsStringAsync(uri, payload.dataBase64, {
      encoding: FileSystem.EncodingType.Base64,
    });
    return { uri, fileName, mimeType, isBase64: true, isTempFile: true, rawBase64: payload.dataBase64 };
  }

  if (typeof payload.content === 'string') {
    if (!/\.[a-z0-9]{2,5}$/i.test(fileName)) {
      fileName +=
        payload.kind === 'html'
          ? '.html'
          : payload.kind === 'markdown'
            ? '.md'
            : payload.kind === 'diff'
              ? '.diff'
              : '.txt';
    }
    if (mimeType === 'application/octet-stream') {
      mimeType =
        payload.kind === 'html'
          ? 'text/html'
          : payload.kind === 'markdown'
            ? 'text/markdown'
            : 'text/plain';
    }
    const uri = `${cacheDir}${EXPORT_TEMP_PREFIX}${Date.now()}_${fileName}`;
    await FileSystem.writeAsStringAsync(uri, payload.content, {
      encoding: FileSystem.EncodingType.UTF8,
    });
    return { uri, fileName, mimeType, isBase64: false, isTempFile: true, rawText: payload.content };
  }

  throw new Error('该文件体积较大或无可用本地字节，暂无法导出');
}

function guessIosUtiFromMime(mime?: string, fileName?: string): string | undefined {
  const m = String(mime || '').toLowerCase();
  const f = String(fileName || '').toLowerCase();
  if (m.includes('png') || f.endsWith('.png')) return 'public.png';
  if (m.includes('jpeg') || m.includes('jpg') || f.endsWith('.jpg') || f.endsWith('.jpeg')) return 'public.jpeg';
  if (m.includes('gif') || f.endsWith('.gif')) return 'com.compuserve.gif';
  if (m.includes('svg') || f.endsWith('.svg')) return 'public.svg-image';
  if (m.includes('webp') || f.endsWith('.webp')) return 'org.webmproject.webp';
  if (m.includes('html') || f.endsWith('.html') || f.endsWith('.htm')) return 'public.html';
  if (m.includes('markdown') || f.endsWith('.md')) return 'net.daringfireball.markdown';
  if (m.includes('json') || f.endsWith('.json')) return 'public.json';
  if (m.includes('pdf') || f.endsWith('.pdf')) return 'com.adobe.pdf';
  if (m.startsWith('text/')) return 'public.plain-text';
  return undefined;
}

/**
 * Shares an image or any previewed file to other installed apps via native OS Share Sheet.
 */
export async function sharePreviewPayload(payload: PreviewFilePayload, titleFallback: string): Promise<void> {
  if (Platform.OS === 'web') {
    await savePreviewPayloadLocally(payload, titleFallback);
    return;
  }
  const available = await Sharing.isAvailableAsync();
  if (!available) {
    throw new Error('当前设备不支持系统分享面板');
  }
  const mat = await materializePayloadToCache(payload, titleFallback);
  try {
    await Sharing.shareAsync(mat.uri, {
      mimeType: mat.mimeType,
      UTI: Platform.OS === 'ios' ? guessIosUtiFromMime(mat.mimeType, mat.fileName) : undefined,
      dialogTitle: `分享 ${mat.fileName}`,
    });
  } catch (err) {
    if (mat.isTempFile) {
      await FileSystem.deleteAsync(mat.uri, { idempotent: true }).catch(() => {});
    }
    throw err;
  }
}

/**
 * Saves an image directly to the phone's Photo Gallery, or saves any file to a user-chosen
 * local folder (Android SAF Downloads/Documents) / iOS Files Share Sheet / Web download.
 */
export async function savePreviewPayloadLocally(
  payload: PreviewFilePayload,
  titleFallback: string,
): Promise<string> {
  if (Platform.OS === 'web') {
    const fileName = sanitizeFileName(payload.name || titleFallback);
    let href = '';
    if (payload.dataUrl) {
      href = payload.dataUrl;
    } else if (payload.dataBase64) {
      href = `data:${payload.mimeType || 'application/octet-stream'};base64,${payload.dataBase64}`;
    } else if (typeof payload.content === 'string') {
      href = `data:${payload.mimeType || 'text/plain'};charset=utf-8,${encodeURIComponent(payload.content)}`;
    }
    if (!href) throw new Error('无可保存内容');
    const a = document.createElement('a');
    a.href = href;
    a.download = fileName;
    a.click();
    return `已触发下载：${fileName}`;
  }

  const mat = await materializePayloadToCache(payload, titleFallback);
  const tempUri = mat.isTempFile ? mat.uri : null;
  let preserveForShareSheet = false;

  try {
    // Images -> save directly to system Photo Album / Gallery
    // (SVG is not supported by iOS PHPhotoLibrary / Android MediaStore, so route SVG via OS Share Sheet / Files)
    const isSvg =
      /svg/i.test(mat.mimeType) || /\.svg$/i.test(mat.fileName);
    if (payload.kind === 'image' && !isSvg) {
      const perm = await MediaLibrary.requestPermissionsAsync(true);
      if (!perm.granted) {
        throw new Error('未授予相册写入权限，请在系统设置中允许保存图片');
      }
      await MediaLibrary.saveToLibraryAsync(mat.uri);
      return `已保存到手机相册：${mat.fileName}`;
    }

    // Android non-image files -> StorageAccessFramework lets user pick Downloads / Documents directly
    if (Platform.OS === 'android' && FileSystem.StorageAccessFramework) {
      const perm = await FileSystem.StorageAccessFramework.requestDirectoryPermissionsAsync();
      if (!perm.granted) {
        throw new Error('已取消选择保存目录');
      }
      const createdUri = await FileSystem.StorageAccessFramework.createFileAsync(
        perm.directoryUri,
        mat.fileName,
        mat.mimeType || 'application/octet-stream',
      );
      if (mat.isBase64) {
        const b64 =
          mat.rawBase64 ||
          (await FileSystem.readAsStringAsync(mat.uri, { encoding: FileSystem.EncodingType.Base64 }));
        await FileSystem.writeAsStringAsync(createdUri, b64, {
          encoding: FileSystem.EncodingType.Base64,
        });
      } else {
        await FileSystem.writeAsStringAsync(createdUri, mat.rawText ?? '', {
          encoding: FileSystem.EncodingType.UTF8,
        });
      }
      return `已保存到本机：${mat.fileName}`;
    }

    // iOS -> native Share Sheet ("Save to Files"): keep temp file alive during share sheet;
    // startup preview cache sweep cleans up old sh_exp_* files asynchronously.
    const available = await Sharing.isAvailableAsync();
    if (available) {
      await Sharing.shareAsync(mat.uri, {
        mimeType: mat.mimeType,
        UTI: Platform.OS === 'ios' ? guessIosUtiFromMime(mat.mimeType, mat.fileName) : undefined,
        dialogTitle: `保存 ${mat.fileName}`,
      });
      preserveForShareSheet = true;
      return `请在系统面板选择「存储到文件」：${mat.fileName}`;
    }

    preserveForShareSheet = true;
    return `已缓存到应用目录：${mat.fileName}`;
  } finally {
    if (tempUri && !preserveForShareSheet) {
      await FileSystem.deleteAsync(tempUri, { idempotent: true }).catch(() => {});
    }
  }
}
