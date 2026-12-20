import { Platform } from 'react-native';
import * as FileSystem from 'expo-file-system';
import * as Sharing from 'expo-sharing';
import * as MediaLibrary from 'expo-media-library';
import type { PreviewFilePayload } from '../context/PreviewContext';

function sanitizeFileName(raw: string, fallback = 'starhelm-file'): string {
  const cleaned = String(raw || '')
    .replace(/[\\/:*?"<>|\r\n]+/g, '_')
    .trim();
  return cleaned || fallback;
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
      if (!/\.[a-z0-9]{2,5}$/i.test(fileName)) {
        fileName += '.png';
      }
      const uri = `${cacheDir}${EXPORT_TEMP_PREFIX}${Date.now()}_${fileName}`;
      const dl = await downloadFileWithTimeout(payload.dataUrl, uri, EXPORT_DOWNLOAD_TIMEOUT_MS);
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
  await Sharing.shareAsync(mat.uri, {
    mimeType: mat.mimeType,
    UTI: Platform.OS === 'ios' ? guessIosUtiFromMime(mat.mimeType, mat.fileName) : undefined,
    dialogTitle: `分享 ${mat.fileName}`,
  });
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
      preserveForShareSheet = true;
      await Sharing.shareAsync(mat.uri, {
        mimeType: mat.mimeType,
        UTI: Platform.OS === 'ios' ? guessIosUtiFromMime(mat.mimeType, mat.fileName) : undefined,
        dialogTitle: `保存 ${mat.fileName}`,
      });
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
