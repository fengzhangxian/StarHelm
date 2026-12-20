import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { Linking, Platform } from 'react-native';
import { isBareImageUrl, isProxyImageUrl, parseLocalFileRef, resolveRelativeToBaseDir } from '../utils/fileRef';

export type PreviewFileKind = 'image' | 'html' | 'markdown' | 'diff' | 'code' | 'binary';

export interface PreviewFilePayload {
  kind: PreviewFileKind;
  name: string;
  localPath?: string;
  mimeType?: string;
  size?: number;
  lang?: string;
  content?: string;
  dataUrl?: string;
  dataBase64?: string;
  truncated?: boolean;
}

export interface ActivePreviewState {
  title: string;
  subtitle?: string;
  taskId?: string;
  baseDir?: string;
  sourceTarget?: string;
  mode?: 'image' | 'file' | 'html';
  proxyRetried?: boolean;
  loading: boolean;
  loadingText?: string;
  error?: string;
  payload?: PreviewFilePayload;
}

export type PreviewRPCCall = <T = unknown>(
  action: string,
  payload?: Record<string, unknown>,
) => Promise<T>;

export interface PreviewActionsContextValue {
  online: boolean;
  defaultTaskId: string;
  resolveImageUri: (
    target: string,
    taskId?: string,
    thumb?: boolean,
    forceProxy?: boolean,
    baseDir?: string,
  ) => Promise<string | null>;
  openFilePreview: (path: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => void;
  openImagePreview: (target: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => void;
  openPendingConnectionPreview: (opts: {
    target: string;
    mode: 'image' | 'file';
    title?: string;
    taskId?: string;
    baseDir?: string;
    loadingText?: string;
  }) => void;
  failPendingConnectionPreview: (target: string, errorMessage: string) => void;
  retryActivePreview: () => void;
  retryActiveImageWithProxy: () => void;
  openHtmlPreview: (html: string, title?: string) => void;
  closePreview: () => void;
}

interface PreviewContextValue extends PreviewActionsContextValue {
  activePreview: ActivePreviewState | null;
}

const DEFAULT_PREVIEW_ACTIONS: PreviewActionsContextValue = {
  online: false,
  defaultTaskId: '',
  resolveImageUri: async () => null,
  openFilePreview: () => {},
  openImagePreview: () => {},
  openPendingConnectionPreview: () => {},
  failPendingConnectionPreview: () => {},
  retryActivePreview: () => {},
  retryActiveImageWithProxy: () => {},
  openHtmlPreview: () => {},
  closePreview: () => {},
};

const PreviewActionsContext = createContext<PreviewActionsContextValue>(DEFAULT_PREVIEW_ACTIONS);
const PreviewModalStateContext = createContext<ActivePreviewState | null>(null);

const MAX_CACHE = 80;
const MAX_CONCURRENT_IMG_RPCS = 3;

function formatPreviewSubtitle(raw?: string): string | undefined {
  const s = String(raw || '').trim();
  if (!s) return undefined;
  if (/^dingtalk-media:\/\//i.test(s)) return '钉钉图片附件';
  if (/^dingtalk-file:\/\//i.test(s)) return '钉钉文件附件';
  if (/^source-media:/i.test(s)) return '来源文件附件';
  if (/^data:image\//i.test(s)) return '内嵌图片';
  if (/^file:\/\//i.test(s)) return '本机缓存图片';
  return s;
}

export async function checkLocalPhoneFileExists(uri: string): Promise<boolean> {
  if (Platform.OS === 'web') return false;
  if (!/^file:\/\//i.test(String(uri || '').trim())) return false;
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const FileSystem = require('expo-file-system');
    if (typeof FileSystem?.getInfoAsync !== 'function') return false;
    const info = await FileSystem.getInfoAsync(uri);
    return Boolean(info?.exists);
  } catch {
    return false;
  }
}

function shortHash(s: string): string {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return (h >>> 0).toString(16);
}

/**
 * On Android/iOS native, materializes large base64 data URLs (>140KB, non-SVG) into cacheDirectory
 * so Fresco/UIImage decodes directly from disk without multi-MB bridge decode glitches.
 */
async function materializeImageDataUrlIfLarge(dataUrl: string, cacheKey: string): Promise<string> {
  if (Platform.OS === 'web') return dataUrl;
  if (!dataUrl || dataUrl.length < 140_000) return dataUrl;
  const m = dataUrl.match(/^data:image\/([a-z0-9.+-]+);base64,([\s\S]+)$/i);
  if (!m) return dataUrl;
  const sub = m[1].toLowerCase();
  if (sub.includes('svg')) return dataUrl; // SVGs render via WebView directly
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const FileSystem = require('expo-file-system');
    const dir: string = FileSystem.cacheDirectory;
    if (!dir) return dataUrl;
    const ext = sub === 'jpeg' ? 'jpg' : sub.replace(/[^a-z0-9]/g, '') || 'png';
    const fileUri = `${dir}sh_img_${shortHash(cacheKey)}.${ext}`;
    await FileSystem.writeAsStringAsync(fileUri, m[2], { encoding: FileSystem.EncodingType.Base64 });
    return fileUri;
  } catch {
    return dataUrl;
  }
}

function deleteMaterializedTempImage(uri?: string | null) {
  if (Platform.OS === 'web') return;
  const trimmed = String(uri || '').trim();
  if (!trimmed || !/^file:\/\//i.test(trimmed) || !trimmed.includes('sh_img_')) return;
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const FileSystem = require('expo-file-system');
    if (typeof FileSystem?.deleteAsync === 'function') {
      void FileSystem.deleteAsync(trimmed, { idempotent: true }).catch(() => {});
    }
  } catch {
    // Best-effort cleanup
  }
}

export interface PreviewCacheSweepFS {
  cacheDirectory: string | null | undefined;
  readDirectoryAsync: (dirUri: string) => Promise<string[]>;
  getInfoAsync: (
    fileUri: string,
    opts?: { size?: boolean },
  ) => Promise<{
    exists: boolean;
    isDirectory?: boolean;
    size?: number;
    modificationTime?: number;
  }>;
  deleteAsync: (fileUri: string, opts?: { idempotent?: boolean }) => Promise<void>;
}

export interface SweepPreviewCacheOptions {
  fs?: PreviewCacheSweepFS;
  nowMs?: number;
  maxAgeMs?: number;
  maxFiles?: number;
  maxTotalBytes?: number;
}

export interface SweepPreviewCacheResult {
  scanned: number;
  deleted: number;
  kept: number;
  freedBytes: number;
}

const PREVIEW_CACHE_MAX_AGE_MS = 24 * 60 * 60 * 1000;
const PREVIEW_CACHE_MAX_FILES = 40;
const PREVIEW_CACHE_MAX_BYTES = 30 * 1024 * 1024;
const PREVIEW_CACHE_FILE_PREFIXES = ['sh_img_', 'sh_exp_'] as const;

function isManagedPreviewCacheFile(name: string): boolean {
  return PREVIEW_CACHE_FILE_PREFIXES.some(prefix => name.startsWith(prefix));
}

/**
 * Prunes stale StarHelm preview/export cache files (`sh_img_*` and `sh_exp_*`) in `cacheDirectory`:
 * removes files older than 24h and trims remaining files newest-first beyond 40 files or 30 MB total.
 * Unrelated files in `cacheDirectory` are never touched; individual filesystem errors are ignored.
 */
export async function sweepStalePreviewCacheFiles(
  opts?: SweepPreviewCacheOptions,
): Promise<SweepPreviewCacheResult> {
  const empty: SweepPreviewCacheResult = { scanned: 0, deleted: 0, kept: 0, freedBytes: 0 };
  if (!opts?.fs && Platform.OS === 'web') return empty;

  let fsApi: PreviewCacheSweepFS | null = opts?.fs ?? null;
  if (!fsApi) {
    try {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      fsApi = require('expo-file-system') as PreviewCacheSweepFS;
    } catch {
      return empty;
    }
  }
  const rawDir = fsApi?.cacheDirectory;
  if (
    !rawDir ||
    typeof fsApi.readDirectoryAsync !== 'function' ||
    typeof fsApi.getInfoAsync !== 'function' ||
    typeof fsApi.deleteAsync !== 'function'
  ) {
    return empty;
  }

  const cacheDir = rawDir.endsWith('/') ? rawDir : `${rawDir}/`;
  const nowMs = typeof opts?.nowMs === 'number' && Number.isFinite(opts.nowMs) ? opts.nowMs : Date.now();
  const maxAgeMs =
    typeof opts?.maxAgeMs === 'number' && opts.maxAgeMs >= 0
      ? opts.maxAgeMs
      : PREVIEW_CACHE_MAX_AGE_MS;
  const maxFiles =
    typeof opts?.maxFiles === 'number' && opts.maxFiles >= 0
      ? Math.floor(opts.maxFiles)
      : PREVIEW_CACHE_MAX_FILES;
  const maxTotalBytes =
    typeof opts?.maxTotalBytes === 'number' && opts.maxTotalBytes >= 0
      ? Math.floor(opts.maxTotalBytes)
      : PREVIEW_CACHE_MAX_BYTES;

  let entries: string[];
  try {
    entries = await fsApi.readDirectoryAsync(cacheDir);
  } catch {
    return empty;
  }

  const candidates = entries.filter(name => typeof name === 'string' && isManagedPreviewCacheFile(name));
  if (candidates.length === 0) return empty;

  interface CacheFileEntry {
    name: string;
    uri: string;
    mtimeMs: number;
    size: number;
  }

  const fresh: CacheFileEntry[] = [];
  const toDelete: Array<{ uri: string; size: number }> = [];
  let scanned = 0;

  for (const name of candidates) {
    const uri = `${cacheDir}${name}`;
    try {
      const info = await fsApi.getInfoAsync(uri, { size: true });
      if (!info?.exists || info.isDirectory) continue;
      scanned++;
      const size =
        typeof info.size === 'number' && Number.isFinite(info.size) && info.size > 0 ? info.size : 0;
      const rawMtime =
        typeof info.modificationTime === 'number' && Number.isFinite(info.modificationTime)
          ? info.modificationTime
          : 0;
      const mtimeMs = rawMtime > 1e12 ? rawMtime : rawMtime * 1000;
      if (rawMtime > 0 && nowMs - mtimeMs > maxAgeMs) {
        toDelete.push({ uri, size });
      } else {
        fresh.push({ name, uri, mtimeMs, size });
      }
    } catch {
      // Ignore individual stat errors gracefully
    }
  }

  fresh.sort((a, b) => {
    if (b.mtimeMs !== a.mtimeMs) return b.mtimeMs - a.mtimeMs;
    return b.name.localeCompare(a.name);
  });

  let keptCount = 0;
  let keptBytes = 0;
  for (const item of fresh) {
    const overCount = keptCount >= maxFiles;
    const overSize = keptBytes + item.size > maxTotalBytes;
    if (overCount || overSize) {
      toDelete.push({ uri: item.uri, size: item.size });
    } else {
      keptCount++;
      keptBytes += item.size;
    }
  }

  let deleted = 0;
  let freedBytes = 0;
  for (const item of toDelete) {
    try {
      await fsApi.deleteAsync(item.uri, { idempotent: true });
      deleted++;
      freedBytes += item.size;
    } catch {
      // Ignore individual delete errors gracefully
    }
  }

  return {
    scanned,
    deleted,
    kept: keptCount,
    freedBytes,
  };
}

export function PreviewProvider({
  callRpc,
  online,
  defaultTaskId = '',
  children,
}: {
  callRpc: PreviewRPCCall | null;
  online: boolean;
  defaultTaskId?: string;
  children: React.ReactNode;
}) {
  const [activePreview, setActivePreview] = useState<ActivePreviewState | null>(null);
  const activePreviewRef = useRef<ActivePreviewState | null>(null);
  const reqSeqRef = useRef(0);
  const imgCacheRef = useRef<Map<string, string>>(new Map());
  const inFlightRef = useRef<Map<string, Promise<string | null>>>(new Map());
  const activeImgJobsRef = useRef(0);
  const imgQueueRef = useRef<Array<() => void>>([]);

  useEffect(() => {
    if (Platform.OS === 'web') return;
    const timer = setTimeout(() => {
      void sweepStalePreviewCacheFiles().catch(() => {});
    }, 2000);
    return () => clearTimeout(timer);
  }, []);

  const setPreviewState = useCallback((next: ActivePreviewState | null) => {
    activePreviewRef.current = next;
    setActivePreview(next);
  }, []);

  const runBoundedImgJob = useCallback(async <T,>(fn: () => Promise<T>): Promise<T> => {
    if (activeImgJobsRef.current >= MAX_CONCURRENT_IMG_RPCS) {
      await new Promise<void>(resolve => {
        imgQueueRef.current.push(resolve);
      });
    }
    activeImgJobsRef.current++;
    try {
      return await fn();
    } finally {
      activeImgJobsRef.current--;
      const next = imgQueueRef.current.shift();
      if (next) next();
    }
  }, []);

  const putCache = (key: string, val: string) => {
    const cache = imgCacheRef.current;
    const prevVal = cache.get(key);
    if (prevVal !== undefined) {
      cache.delete(key);
    } else if (cache.size >= MAX_CACHE) {
      const oldest = cache.keys().next().value;
      if (oldest) {
        const evictedVal = cache.get(oldest);
        cache.delete(oldest);
        if (evictedVal && evictedVal !== val) {
          let stillReferenced = false;
          for (const v of cache.values()) {
            if (v === evictedVal) {
              stillReferenced = true;
              break;
            }
          }
          if (!stillReferenced) {
            deleteMaterializedTempImage(evictedVal);
          }
        }
      }
    }
    cache.set(key, val);
    if (prevVal && prevVal !== val) {
      let stillReferenced = false;
      for (const v of cache.values()) {
        if (v === prevVal) {
          stillReferenced = true;
          break;
        }
      }
      if (!stillReferenced) {
        deleteMaterializedTempImage(prevVal);
      }
    }
  };

  const resolveImageUri = useCallback(
    async (
      rawTarget: string,
      taskId?: string,
      thumb = true,
      forceProxy = false,
      baseDir?: string,
    ): Promise<string | null> => {
      const target = String(rawTarget || '').trim().replace(/^<|>$/g, '');
      if (!target) return null;
      if (/^data:image\//i.test(target)) return target;

      // Local phone cache/picked file URI (no desktop RPC needed if it exists on this device)
      if (/^file:\/\//i.test(target) && (await checkLocalPhoneFileExists(target))) {
        return target;
      }

      // Direct public HTTPS image URL (unless caller asks to proxy via desktop after direct load failed)
      if (!forceProxy && /^https?:\/\//i.test(target) && !isProxyImageUrl(target)) {
        return target;
      }

      const tid = taskId || defaultTaskId || '';
      const bd = (baseDir || '').trim();
      const cacheKey = `${tid}|${bd}|${thumb ? 't' : 'f'}|${forceProxy ? 'p' : 'd'}|${target}`;
      const hit = imgCacheRef.current.get(cacheKey);
      if (hit) return hit;

      const existing = inFlightRef.current.get(cacheKey);
      if (existing) return existing;

      if (!callRpc || !online) return null;

      const prom = runBoundedImgJob(async (): Promise<string | null> => {
        for (let attempt = 0; attempt < 2; attempt++) {
          try {
            let dataUrl = '';
            if (target.startsWith('source-media:')) {
              const mediaId = target.slice('source-media:'.length);
              const res = await callRpc<{ dataUrl?: string }>('mobile.previewSourceMedia', {
                taskId: tid,
                mediaId,
                thumb,
              });
              dataUrl = res?.dataUrl || '';
            } else if (forceProxy || isProxyImageUrl(target)) {
              const res = await callRpc<{ dataUrl?: string }>('mobile.previewInlineImage', {
                taskId: tid,
                url: target,
                thumb,
              });
              dataUrl = res?.dataUrl || '';
            } else {
              const ref = parseLocalFileRef(target);
              const resolvedPath = bd ? resolveRelativeToBaseDir(ref.filePart, bd) : ref.filePart;
              const res = await callRpc<{ dataUrl?: string }>('mobile.previewLocalImage', {
                taskId: tid,
                path: resolvedPath,
                baseDir: bd || undefined,
                thumb,
              });
              dataUrl = res?.dataUrl || '';
            }
            if (dataUrl) {
              const usableUri = await materializeImageDataUrlIfLarge(dataUrl, cacheKey);
              putCache(cacheKey, usableUri);
              return usableUri;
            }
          } catch {
            if (attempt === 0) {
              await new Promise(r => setTimeout(r, 450));
              continue;
            }
          }
        }
        return null;
      }).finally(() => {
        inFlightRef.current.delete(cacheKey);
      });

      inFlightRef.current.set(cacheKey, prom);
      return prom;
    },
    [callRpc, online, defaultTaskId, runBoundedImgJob],
  );

  const openImagePreview = useCallback(
    (rawTarget: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => {
      const target = String(rawTarget || '').trim();
      if (!target) return;
      const seq = ++reqSeqRef.current;
      const tid = opts?.taskId || defaultTaskId || '';
      const bd = (opts?.baseDir || '').trim();
      const ref = parseLocalFileRef(target);
      const title = opts?.title || ref.baseName || '图片预览';

      if (/^data:image\//i.test(target) || (/^https?:\/\//i.test(target) && !isProxyImageUrl(target))) {
        setPreviewState({
          title,
          subtitle: /^data:/i.test(target) ? '' : target,
          taskId: tid,
          baseDir: bd,
          sourceTarget: target,
          mode: 'image',
          proxyRetried: false,
          loading: false,
          payload: { kind: 'image', name: title, dataUrl: target },
        });
        return;
      }

      const cleanSub = formatPreviewSubtitle(/^file:\/\//i.test(target) ? target : ref.filePart);
      setPreviewState({
        title,
        subtitle: cleanSub,
        taskId: tid,
        baseDir: bd,
        sourceTarget: target,
        mode: 'image',
        proxyRetried: false,
        loading: true,
      });

      const loadViaRpc = () => {
        void resolveImageUri(target, tid, false, false, bd).then(uri => {
          if (reqSeqRef.current !== seq) return;
          if (uri) {
            setPreviewState({
              title,
              subtitle: cleanSub,
              taskId: tid,
              baseDir: bd,
              sourceTarget: target,
              mode: 'image',
              proxyRetried: false,
              loading: false,
              payload: { kind: 'image', name: title, localPath: ref.filePart, dataUrl: uri },
            });
          } else {
            setPreviewState({
              title,
              subtitle: cleanSub,
              taskId: tid,
              baseDir: bd,
              sourceTarget: target,
              mode: 'image',
              proxyRetried: true,
              loading: false,
              error: online ? '无法加载图片，文件可能已移动或格式不支持' : '桌面端当前离线，无法拉取本地图片',
            });
          }
        });
      };

      // Support phone-local file:// cache/picked images directly without desktop RPC
      if (/^file:\/\//i.test(target)) {
        void checkLocalPhoneFileExists(target).then(exists => {
          if (reqSeqRef.current !== seq) return;
          if (exists) {
            setPreviewState({
              title,
              subtitle: cleanSub,
              taskId: tid,
              baseDir: bd,
              sourceTarget: target,
              mode: 'image',
              proxyRetried: false,
              loading: false,
              payload: { kind: 'image', name: title, dataUrl: target },
            });
            return;
          }
          loadViaRpc();
        });
        return;
      }

      loadViaRpc();
    },
    [resolveImageUri, online, defaultTaskId, setPreviewState],
  );

  const retryActiveImageWithProxy = useCallback(() => {
    const cur = activePreviewRef.current;
    if (!cur || cur.proxyRetried || !cur.sourceTarget) return;
    const target = cur.sourceTarget;
    if (!/^https?:\/\//i.test(target)) {
      setPreviewState({
        ...cur,
        loading: false,
        proxyRetried: true,
        error: '图片加载失败，文件可能已损坏或格式不受支持',
      });
      return;
    }
    if (!online || !callRpc) {
      setPreviewState({
        ...cur,
        loading: false,
        proxyRetried: true,
        error: '桌面端当前离线，无法通过桌面端代理加载该图片',
      });
      return;
    }
    const seq = ++reqSeqRef.current;
    const tid = cur.taskId || defaultTaskId || '';
    const bd = cur.baseDir || '';
    setPreviewState({ ...cur, loading: true, loadingText: '正在通过桌面端代理加载图片…', proxyRetried: true, error: undefined });
    void resolveImageUri(target, tid, false, true, bd).then(uri => {
      if (reqSeqRef.current !== seq) return;
      const latest = activePreviewRef.current;
      if (!latest || latest.sourceTarget !== target) return;
      if (uri) {
        setPreviewState({
          ...latest,
          loading: false,
          loadingText: undefined,
          error: undefined,
          proxyRetried: true,
          payload: { kind: 'image', name: latest.title, dataUrl: uri },
        });
      } else {
        setPreviewState({
          ...latest,
          loading: false,
          loadingText: undefined,
          proxyRetried: true,
          error: '图片加载失败（桌面端代理拉取未成功）',
        });
      }
    });
  }, [online, callRpc, defaultTaskId, resolveImageUri, setPreviewState]);

  const openFilePreview = useCallback(
    (rawPath: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => {
      const cleaned = String(rawPath || '').trim();
      if (!cleaned) return;
      const tid = opts?.taskId || defaultTaskId || '';
      const bd = (opts?.baseDir || '').trim();

      // Handle http(s) URLs cleanly: direct/proxy images go to image preview; other URLs open externally
      if (/^https?:\/\//i.test(cleaned)) {
        if (isBareImageUrl(cleaned) || parseLocalFileRef(cleaned).isImage) {
          openImagePreview(cleaned, { title: opts?.title, taskId: tid, baseDir: bd });
          return;
        }
        void Linking.openURL(cleaned).catch(e => {
          const seq = ++reqSeqRef.current;
          if (reqSeqRef.current !== seq) return;
          setPreviewState({
            title: opts?.title || '外部链接',
            subtitle: cleaned,
            taskId: tid,
            baseDir: bd,
            sourceTarget: cleaned,
            mode: 'file',
            loading: false,
            error: `无法打开外部链接：${e instanceof Error ? e.message : String(e)}`,
          });
        });
        return;
      }

      if (/^(?:data:image\/|dingtalk-media:\/\/)/i.test(cleaned)) {
        openImagePreview(cleaned, { title: opts?.title, taskId: tid, baseDir: bd });
        return;
      }

      const isRemoteSourceRef = /^(?:source-media:|dingtalk-file:\/\/)/i.test(cleaned);
      const ref = parseLocalFileRef(cleaned);
      if (!isRemoteSourceRef && ref.isImage) {
        const imgTarget = /^file:\/\//i.test(cleaned) ? cleaned : ref.filePart;
        openImagePreview(imgTarget, { title: opts?.title || ref.baseName, taskId: tid, baseDir: bd });
        return;
      }

      const seq = ++reqSeqRef.current;
      const resolvedPath = isRemoteSourceRef ? cleaned : bd ? resolveRelativeToBaseDir(ref.filePart, bd) : ref.filePart;
      const title =
        opts?.title ||
        (isRemoteSourceRef
          ? cleaned.startsWith('dingtalk-file://')
            ? '钉钉文件'
            : '来源文件'
          : ref.linePart
            ? `${ref.baseName}:${ref.linePart}`
            : ref.baseName) ||
        '文件预览';
      const subtitle = formatPreviewSubtitle(resolvedPath);

      if (!callRpc || !online) {
        setPreviewState({
          title,
          subtitle,
          taskId: tid,
          baseDir: bd,
          sourceTarget: cleaned,
          mode: 'file',
          loading: false,
          error: '桌面端当前离线，无法读取文件内容',
        });
        return;
      }

      setPreviewState({
        title,
        subtitle,
        taskId: tid,
        baseDir: bd,
        sourceTarget: cleaned,
        mode: 'file',
        loading: true,
      });

      void callRpc<PreviewFilePayload>('mobile.previewLocalFile', {
        path: resolvedPath,
        taskId: tid,
        baseDir: bd || undefined,
        thumb: false,
      })
        .then(async res => {
          if (reqSeqRef.current !== seq) return;
          let finalPayload = res;
          if (res?.kind === 'image' && res.dataUrl) {
            const usableUri = await materializeImageDataUrlIfLarge(res.dataUrl, `file|${tid}|${resolvedPath}`);
            if (reqSeqRef.current !== seq) return;
            if (usableUri !== res.dataUrl) {
              finalPayload = { ...res, dataUrl: usableUri };
            }
          }
          setPreviewState({
            title: finalPayload?.name || title,
            subtitle: finalPayload?.localPath || subtitle,
            taskId: tid,
            baseDir: bd,
            sourceTarget: cleaned,
            mode: 'file',
            loading: false,
            payload: finalPayload,
          });
        })
        .catch(e => {
          if (reqSeqRef.current !== seq) return;
          setPreviewState({
            title,
            subtitle,
            taskId: tid,
            baseDir: bd,
            sourceTarget: cleaned,
            mode: 'file',
            loading: false,
            error: e instanceof Error ? e.message : String(e),
          });
        });
    },
    [callRpc, online, defaultTaskId, openImagePreview, setPreviewState],
  );

  const openPendingConnectionPreview = useCallback(
    (opts: {
      target: string;
      mode: 'image' | 'file';
      title?: string;
      taskId?: string;
      baseDir?: string;
      loadingText?: string;
    }) => {
      const target = String(opts.target || '').trim();
      if (!target) return;
      ++reqSeqRef.current;
      const ref = parseLocalFileRef(target);
      const fallbackTitle = opts.mode === 'image' ? ref.baseName || '图片预览' : ref.baseName || '文件预览';
      setPreviewState({
        title: opts.title || fallbackTitle,
        subtitle: formatPreviewSubtitle(target),
        taskId: opts.taskId || defaultTaskId || '',
        baseDir: (opts.baseDir || '').trim(),
        sourceTarget: target,
        mode: opts.mode,
        loading: true,
        loadingText: opts.loadingText || '正在连接桌面端…',
      });
    },
    [defaultTaskId, setPreviewState],
  );

  const failPendingConnectionPreview = useCallback(
    (target: string, errorMessage: string) => {
      const cur = activePreviewRef.current;
      if (!cur || !cur.loading || cur.sourceTarget !== target) return;
      setPreviewState({
        ...cur,
        loading: false,
        loadingText: undefined,
        error: errorMessage,
      });
    },
    [setPreviewState],
  );

  const retryActivePreview = useCallback(() => {
    const cur = activePreviewRef.current;
    if (!cur?.sourceTarget) return;
    if (cur.mode === 'image') {
      openImagePreview(cur.sourceTarget, {
        title: cur.title,
        taskId: cur.taskId,
        baseDir: cur.baseDir,
      });
    } else {
      openFilePreview(cur.sourceTarget, {
        title: cur.title,
        taskId: cur.taskId,
        baseDir: cur.baseDir,
      });
    }
  }, [openImagePreview, openFilePreview]);

  const openHtmlPreview = useCallback(
    (html: string, title = 'HTML 预览') => {
      ++reqSeqRef.current;
      setPreviewState({
        title,
        mode: 'html',
        loading: false,
        payload: {
          kind: 'html',
          name: title,
          mimeType: 'text/html',
          content: html,
        },
      });
    },
    [setPreviewState],
  );

  const closePreview = useCallback(() => {
    ++reqSeqRef.current;
    setPreviewState(null);
  }, [setPreviewState]);

  const actionsValue = useMemo<PreviewActionsContextValue>(
    () => ({
      online,
      defaultTaskId,
      resolveImageUri,
      openFilePreview,
      openImagePreview,
      openPendingConnectionPreview,
      failPendingConnectionPreview,
      retryActivePreview,
      retryActiveImageWithProxy,
      openHtmlPreview,
      closePreview,
    }),
    [
      online,
      defaultTaskId,
      resolveImageUri,
      openFilePreview,
      openImagePreview,
      openPendingConnectionPreview,
      failPendingConnectionPreview,
      retryActivePreview,
      retryActiveImageWithProxy,
      openHtmlPreview,
      closePreview,
    ],
  );

  return (
    <PreviewActionsContext.Provider value={actionsValue}>
      <PreviewModalStateContext.Provider value={activePreview}>
        {children}
      </PreviewModalStateContext.Provider>
    </PreviewActionsContext.Provider>
  );
}

export function usePreviewActions(): PreviewActionsContextValue {
  return useContext(PreviewActionsContext);
}

export function usePreviewModalState(): ActivePreviewState | null {
  return useContext(PreviewModalStateContext);
}

export function usePreview(): PreviewContextValue {
  const actions = useContext(PreviewActionsContext);
  const activePreview = useContext(PreviewModalStateContext);
  return useMemo(() => ({ ...actions, activePreview }), [actions, activePreview]);
}
