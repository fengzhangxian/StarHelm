import React, { createContext, useCallback, useContext, useMemo, useRef, useState } from 'react';
import { isProxyImageUrl, parseLocalFileRef } from '../utils/fileRef';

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
  resolveImageUri: (target: string, taskId?: string, thumb?: boolean, forceProxy?: boolean) => Promise<string | null>;
  openFilePreview: (path: string, opts?: { title?: string; taskId?: string }) => void;
  openImagePreview: (target: string, opts?: { title?: string; taskId?: string }) => void;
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
  openHtmlPreview: () => {},
  closePreview: () => {},
});

const MAX_CACHE = 80;
const MAX_CONCURRENT_IMG_RPCS = 2;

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
    async (rawTarget: string, taskId?: string, thumb = true, forceProxy = false): Promise<string | null> => {
      const target = String(rawTarget || '').trim().replace(/^<|>$/g, '');
      if (!target) return null;
      if (/^data:image\//i.test(target)) return target;

      // Direct public HTTPS image URL (unless caller asks to proxy via desktop after direct load failed)
      if (!forceProxy && /^https?:\/\//i.test(target) && !isProxyImageUrl(target)) {
        return target;
      }

      const tid = taskId || defaultTaskId || '';
      const cacheKey = `${tid}|${thumb ? 't' : 'f'}|${forceProxy ? 'p' : 'd'}|${target}`;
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
              const res = await callRpc<{ dataUrl?: string }>('mobile.previewLocalImage', {
                taskId: tid,
                path: ref.filePart,
                thumb,
              });
              dataUrl = res?.dataUrl || '';
            }
            if (dataUrl) {
              putCache(cacheKey, dataUrl);
              return dataUrl;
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
    (rawTarget: string, opts?: { title?: string; taskId?: string }) => {
      const target = String(rawTarget || '').trim();
      if (!target) return;
      const ref = parseLocalFileRef(target);
      const title = opts?.title || ref.baseName || '图片预览';

      if (/^data:image\//i.test(target) || (/^https?:\/\//i.test(target) && !isProxyImageUrl(target))) {
        setActivePreview({
          title,
          subtitle: /^data:/i.test(target) ? '' : target,
          loading: false,
          payload: { kind: 'image', name: title, dataUrl: target },
        });
        return;
      }

      setActivePreview({
        title,
        subtitle: ref.filePart,
        loading: true,
      });

      void resolveImageUri(target, opts?.taskId, false).then(uri => {
        if (uri) {
          setActivePreview({
            title,
            subtitle: ref.filePart,
            loading: false,
            payload: { kind: 'image', name: title, localPath: ref.filePart, dataUrl: uri },
          });
        } else {
          setActivePreview({
            title,
            subtitle: ref.filePart,
            loading: false,
            error: online ? '无法加载图片，文件可能已移动或格式不支持' : '桌面端当前离线，无法拉取本地图片',
          });
        }
      });
    },
    [resolveImageUri, online],
  );

  const openFilePreview = useCallback(
    (rawPath: string, opts?: { title?: string; taskId?: string }) => {
      const cleaned = String(rawPath || '').trim();
      if (!cleaned) return;

      // DingTalk file references cannot be read directly from local disk until extracted
      if (cleaned.startsWith('dingtalk-file://')) {
        setActivePreview({
          title: opts?.title || '钉钉附件',
          subtitle: cleaned,
          loading: false,
          error: '该钉钉附件暂请在桌面端点击打开并提取到本地后预览',
        });
        return;
      }

      const ref = parseLocalFileRef(cleaned);
      if (ref.isImage) {
        openImagePreview(ref.filePart, { title: opts?.title || ref.baseName, taskId: opts?.taskId });
        return;
      }

      const title = opts?.title || (ref.linePart ? `${ref.baseName}:${ref.linePart}` : ref.baseName) || '文件预览';
      setActivePreview({
        title,
        subtitle: ref.filePart,
        loading: true,
      });

      if (!callRpc || !online) {
        setActivePreview({
          title,
          subtitle: ref.filePart,
          loading: false,
          error: '桌面端当前离线，无法读取文件内容',
        });
        return;
      }

      const tid = opts?.taskId || defaultTaskId || '';
      void callRpc<PreviewFilePayload>('mobile.previewLocalFile', {
        path: ref.filePart,
        taskId: tid,
        thumb: false,
      })
        .then(res => {
          setActivePreview({
            title: res?.name || title,
            subtitle: res?.localPath || ref.filePart,
            loading: false,
            payload: res,
          });
        })
        .catch(e => {
          setActivePreview({
            title,
            subtitle: ref.filePart,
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
      openHtmlPreview,
      closePreview,
    ],
  );

  return <PreviewContext.Provider value={value}>{children}</PreviewContext.Provider>;
}

export function usePreview(): PreviewContextValue {
  return useContext(PreviewContext);
}
