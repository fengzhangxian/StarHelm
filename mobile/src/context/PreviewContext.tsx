import React, { createContext, useCallback, useContext, useMemo, useRef, useState } from 'react';
import { Platform } from 'react-native';
import { isProxyImageUrl, parseLocalFileRef, resolveRelativeToBaseDir } from '../utils/fileRef';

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
  proxyRetried?: boolean;
  loading: boolean;
  error?: string;
  payload?: PreviewFilePayload;
}

export type PreviewRPCCall = <T = unknown>(
  action: string,
  payload?: Record<string, unknown>,
) => Promise<T>;

interface PreviewContextValue {
  online: boolean;
  defaultTaskId: string;
  activePreview: ActivePreviewState | null;
  resolveImageUri: (
    target: string,
    taskId?: string,
    thumb?: boolean,
    forceProxy?: boolean,
    baseDir?: string,
  ) => Promise<string | null>;
  openFilePreview: (path: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => void;
  openImagePreview: (target: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => void;
  retryActiveImageWithProxy: () => void;
  openHtmlPreview: (html: string, title?: string) => void;
  closePreview: () => void;
}

const PreviewContext = createContext<PreviewContextValue>({
  online: false,
  defaultTaskId: '',
  activePreview: null,
  resolveImageUri: async () => null,
  openFilePreview: () => {},
  openImagePreview: () => {},
  retryActiveImageWithProxy: () => {},
  openHtmlPreview: () => {},
  closePreview: () => {},
});

const MAX_CACHE = 80;
const MAX_CONCURRENT_IMG_RPCS = 3;

function formatPreviewSubtitle(raw?: string): string | undefined {
  const s = String(raw || '').trim();
  if (!s) return undefined;
  if (/^dingtalk-media:\/\//i.test(s)) return '钉钉图片附件';
  if (/^dingtalk-file:\/\//i.test(s)) return '钉钉文件附件';
  if (/^data:image\//i.test(s)) return '内嵌图片';
  return s;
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
  const imgCacheRef = useRef<Map<string, string>>(new Map());
  const inFlightRef = useRef<Map<string, Promise<string | null>>>(new Map());
  const activeImgJobsRef = useRef(0);
  const imgQueueRef = useRef<Array<() => void>>([]);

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
    if (cache.size >= MAX_CACHE) {
      const oldest = cache.keys().next().value;
      if (oldest) cache.delete(oldest);
    }
    cache.set(key, val);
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
      const tid = opts?.taskId || defaultTaskId || '';
      const bd = (opts?.baseDir || '').trim();
      const ref = parseLocalFileRef(target);
      const title = opts?.title || ref.baseName || '图片预览';

      if (/^data:image\//i.test(target) || (/^https?:\/\//i.test(target) && !isProxyImageUrl(target))) {
        setActivePreview({
          title,
          subtitle: /^data:/i.test(target) ? '' : target,
          taskId: tid,
          baseDir: bd,
          sourceTarget: target,
          proxyRetried: false,
          loading: false,
          payload: { kind: 'image', name: title, dataUrl: target },
        });
        return;
      }

      const cleanSub = formatPreviewSubtitle(ref.filePart);
      setActivePreview({
        title,
        subtitle: cleanSub,
        taskId: tid,
        baseDir: bd,
        sourceTarget: target,
        proxyRetried: false,
        loading: true,
      });

      void resolveImageUri(target, tid, false, false, bd).then(uri => {
        if (uri) {
          setActivePreview({
            title,
            subtitle: cleanSub,
            taskId: tid,
            baseDir: bd,
            sourceTarget: target,
            proxyRetried: false,
            loading: false,
            payload: { kind: 'image', name: title, localPath: ref.filePart, dataUrl: uri },
          });
        } else {
          setActivePreview({
            title,
            subtitle: cleanSub,
            taskId: tid,
            baseDir: bd,
            sourceTarget: target,
            proxyRetried: true,
            loading: false,
            error: online ? '无法加载图片，文件可能已移动或格式不支持' : '桌面端当前离线，无法拉取本地图片',
          });
        }
      });
    },
    [resolveImageUri, online, defaultTaskId],
  );

  const retryActiveImageWithProxy = useCallback(() => {
    setActivePreview(cur => {
      if (!cur || cur.proxyRetried || !cur.sourceTarget || !online) return cur;
      const target = cur.sourceTarget;
      if (!/^https?:\/\//i.test(target)) return cur;
      const tid = cur.taskId || defaultTaskId || '';
      const bd = cur.baseDir || '';
      void resolveImageUri(target, tid, false, true, bd).then(uri => {
        setActivePreview(latest => {
          if (!latest || latest.sourceTarget !== target) return latest;
          if (uri) {
            return {
              ...latest,
              loading: false,
              error: undefined,
              proxyRetried: true,
              payload: { kind: 'image', name: latest.title, dataUrl: uri },
            };
          }
          return {
            ...latest,
            loading: false,
            proxyRetried: true,
            error: '图片加载失败（桌面端代理拉取未成功）',
          };
        });
      });
      return { ...cur, loading: true, proxyRetried: true, error: undefined };
    });
  }, [online, defaultTaskId, resolveImageUri]);

  const openFilePreview = useCallback(
    (rawPath: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => {
      const cleaned = String(rawPath || '').trim();
      if (!cleaned) return;
      const tid = opts?.taskId || defaultTaskId || '';
      const bd = (opts?.baseDir || '').trim();

      // DingTalk file references cannot be read directly from local disk until extracted
      if (cleaned.startsWith('dingtalk-file://')) {
        setActivePreview({
          title: opts?.title || '钉钉附件',
          subtitle: cleaned,
          taskId: tid,
          loading: false,
          error: '该钉钉附件暂请在桌面端点击打开并提取到本地后预览',
        });
        return;
      }

      const ref = parseLocalFileRef(cleaned);
      if (ref.isImage) {
        openImagePreview(ref.filePart, { title: opts?.title || ref.baseName, taskId: tid, baseDir: bd });
        return;
      }

      const resolvedPath = bd ? resolveRelativeToBaseDir(ref.filePart, bd) : ref.filePart;
      const title = opts?.title || (ref.linePart ? `${ref.baseName}:${ref.linePart}` : ref.baseName) || '文件预览';
      setActivePreview({
        title,
        subtitle: resolvedPath,
        taskId: tid,
        baseDir: bd,
        loading: true,
      });

      if (!callRpc || !online) {
        setActivePreview({
          title,
          subtitle: resolvedPath,
          taskId: tid,
          loading: false,
          error: '桌面端当前离线，无法读取文件内容',
        });
        return;
      }

      void callRpc<PreviewFilePayload>('mobile.previewLocalFile', {
        path: resolvedPath,
        taskId: tid,
        baseDir: bd || undefined,
        thumb: false,
      })
        .then(res => {
          setActivePreview({
            title: res?.name || title,
            subtitle: res?.localPath || resolvedPath,
            taskId: tid,
            baseDir: bd,
            loading: false,
            payload: res,
          });
        })
        .catch(e => {
          setActivePreview({
            title,
            subtitle: resolvedPath,
            taskId: tid,
            loading: false,
            error: e instanceof Error ? e.message : String(e),
          });
        });
    },
    [callRpc, online, defaultTaskId, openImagePreview],
  );

  const openHtmlPreview = useCallback((html: string, title = 'HTML 预览') => {
    setActivePreview({
      title,
      loading: false,
      payload: {
        kind: 'html',
        name: title,
        mimeType: 'text/html',
        content: html,
      },
    });
  }, []);

  const closePreview = useCallback(() => {
    setActivePreview(null);
  }, []);

  const value = useMemo<PreviewContextValue>(
    () => ({
      online,
      defaultTaskId,
      activePreview,
      resolveImageUri,
      openFilePreview,
      openImagePreview,
      retryActiveImageWithProxy,
      openHtmlPreview,
      closePreview,
    }),
    [
      online,
      defaultTaskId,
      activePreview,
      resolveImageUri,
      openFilePreview,
      openImagePreview,
      retryActiveImageWithProxy,
      openHtmlPreview,
      closePreview,
    ],
  );

  return <PreviewContext.Provider value={value}>{children}</PreviewContext.Provider>;
}

export function usePreview(): PreviewContextValue {
  return useContext(PreviewContext);
}
