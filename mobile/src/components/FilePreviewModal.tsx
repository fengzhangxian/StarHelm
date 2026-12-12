import React, { useEffect, useState } from 'react';
import {
  ActivityIndicator,
  Dimensions,
  Image,
  Modal,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { Ionicons } from '@expo/vector-icons';
import { usePreview } from '../context/PreviewContext';
import { GlassSurface } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import { DiffCodeView } from './AgentOutputView';
import { formatFileSize } from '../utils/fileRef';
import { RADIUS, type ThemePalette } from '../theme';

const MONO = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

// Lazy-require react-native-webview on native platforms so web builds & Node tests stay clean
let NativeWebView: React.ComponentType<{
  source: { html: string; baseUrl?: string };
  style?: object;
  originWhitelist?: string[];
  javaScriptEnabled?: boolean;
  domStorageEnabled?: boolean;
  scalesPageToFit?: boolean;
  setBuiltInZoomControls?: boolean;
  setDisplayZoomControls?: boolean;
}> | null = null;

if (Platform.OS !== 'web') {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const mod = require('react-native-webview');
    NativeWebView = mod?.WebView || mod?.default || null;
  } catch {
    NativeWebView = null;
  }
}

function injectResponsiveViewport(html: string): string {
  const src = String(html || '');
  if (/<meta[^>]+name=["']viewport["']/i.test(src)) return src;
  const vp = '<meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=5.0" />';
  if (/<head[^>]*>/i.test(src)) {
    return src.replace(/<head([^>]*)>/i, `<head$1>${vp}`);
  }
  if (/<html[^>]*>/i.test(src)) {
    return src.replace(/<html([^>]*)>/i, `<html$1><head>${vp}</head>`);
  }
  return `<!doctype html><html><head><meta charset="utf-8" />${vp}<style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;margin:14px;line-height:1.6;}</style></head><body>${src}</body></html>`;
}

export function FilePreviewModal({ theme }: { theme: ThemePalette }) {
  const { activePreview, closePreview } = usePreview();
  const [viewMode, setViewMode] = useState<'render' | 'source'>('render');
  const [zoom, setZoom] = useState<1 | 2 | 3>(1);

  useEffect(() => {
    setViewMode('render');
    setZoom(1);
  }, [activePreview?.title, activePreview?.subtitle]);

  if (!activePreview) return null;

  const { title, subtitle, loading, error, payload } = activePreview;
  const canToggleSource = payload?.kind === 'html' || payload?.kind === 'markdown';
  const win = Dimensions.get('window');

  return (
    <Modal
      visible={Boolean(activePreview)}
      animationType="slide"
      presentationStyle="fullScreen"
      onRequestClose={closePreview}
    >
      <View style={[styles.root, { backgroundColor: theme.bg }]}>
        <SafeAreaView style={styles.safe} edges={['top', 'bottom']}>
          {/* Top Bar */}
          <View style={[styles.nav, { borderBottomColor: theme.border }]}>
            <Pressable onPress={closePreview} hitSlop={10}>
              <GlassSurface theme={theme} strong radius={RADIUS.pill}>
                <View style={styles.closePill}>
                  <Ionicons name="close" size={17} color={theme.text1} />
                  <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>关闭</Text>
                </View>
              </GlassSurface>
            </Pressable>

            <View style={styles.titleCol}>
              <Text style={[styles.title, { color: theme.text1 }]} numberOfLines={1}>
                {title}
              </Text>
              {subtitle ? (
                <Text style={[styles.subtitle, { color: theme.text3 }]} numberOfLines={1}>
                  {subtitle}
                  {payload?.size ? ` · ${formatFileSize(payload.size)}` : ''}
                </Text>
              ) : null}
            </View>

            {canToggleSource ? (
              <Pressable
                onPress={() => setViewMode(m => (m === 'render' ? 'source' : 'render'))}
                hitSlop={8}
              >
                <GlassSurface theme={theme} radius={RADIUS.pill}>
                  <View style={styles.modePill}>
                    <Ionicons
                      name={viewMode === 'render' ? 'code-slash-outline' : 'eye-outline'}
                      size={14}
                      color={theme.accent}
                    />
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>
                      {viewMode === 'render' ? '源码' : '预览'}
                    </Text>
                  </View>
                </GlassSurface>
              </Pressable>
            ) : payload?.kind === 'image' ? (
              <Pressable
                onPress={() => setZoom(z => (z === 1 ? 2 : z === 2 ? 3 : 1))}
                hitSlop={8}
              >
                <GlassSurface theme={theme} radius={RADIUS.pill}>
                  <View style={styles.modePill}>
                    <Ionicons name="search-outline" size={14} color={theme.accent} />
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>{zoom}x</Text>
                  </View>
                </GlassSurface>
              </Pressable>
            ) : (
              <View style={{ width: 64 }} />
            )}
          </View>

          {/* Content Area */}
          {loading ? (
            <View style={styles.center}>
              <ActivityIndicator size="large" color={theme.accent} />
              <Text style={{ color: theme.text3, fontSize: 13.5, marginTop: 12 }}>
                正在从桌面端安全读取文件…
              </Text>
            </View>
          ) : error ? (
            <View style={styles.center}>
              <View style={[styles.errIcon, { backgroundColor: theme.errSoft }]}>
                <Ionicons name="alert-circle-outline" size={28} color={theme.err} />
              </View>
              <Text style={[styles.errTxt, { color: theme.text2 }]}>{error}</Text>
            </View>
          ) : !payload ? (
            <View style={styles.center}>
              <Text style={{ color: theme.text3, fontSize: 13.5 }}>暂无可预览内容</Text>
            </View>
          ) : payload.kind === 'image' && payload.dataUrl ? (
            <ScrollView
              style={styles.flex1}
              contentContainerStyle={styles.imgScrollContent}
              maximumZoomScale={4}
              minimumZoomScale={1}
              showsVerticalScrollIndicator={false}
            >
              <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                <Image
                  source={{ uri: payload.dataUrl }}
                  style={{
                    width: (win.width - 24) * zoom,
                    height: (win.height - 150) * zoom,
                  }}
                  resizeMode="contain"
                />
              </ScrollView>
            </ScrollView>
          ) : payload.kind === 'html' && viewMode === 'render' ? (
            <View style={styles.flex1}>
              {payload.truncated && (
                <View style={[styles.truncBar, { backgroundColor: theme.warnSoft }]}>
                  <Text style={{ color: theme.warn, fontSize: 12 }}>
                    HTML 体积较大，已截取前 1.5 MB 进行预览
                  </Text>
                </View>
              )}
              {Platform.OS === 'web' ? (
                <View style={styles.flex1}>
                  {React.createElement('iframe', {
                    srcDoc: injectResponsiveViewport(payload.content || ''),
                    sandbox: 'allow-scripts',
                    style: { width: '100%', height: '100%', border: 'none', backgroundColor: '#fff' },
                  })}
                </View>
              ) : NativeWebView ? (
                <NativeWebView
                  source={{ html: injectResponsiveViewport(payload.content || ''), baseUrl: '' }}
                  originWhitelist={['*']}
                  javaScriptEnabled
                  domStorageEnabled
                  scalesPageToFit
                  setBuiltInZoomControls
                  setDisplayZoomControls={false}
                  style={styles.webview}
                />
              ) : (
                <ScrollView contentContainerStyle={styles.padBody}>
                  <Text style={{ color: theme.warn, fontSize: 13, marginBottom: 10 }}>
                    当前运行环境未加载 WebView，已切换源码视图：
                  </Text>
                  <Text style={[styles.codeTxt, { color: theme.text2 }]} selectable>
                    {payload.content || ''}
                  </Text>
                </ScrollView>
              )}
            </View>
          ) : payload.kind === 'markdown' && viewMode === 'render' ? (
            <ScrollView contentContainerStyle={styles.padBody} showsVerticalScrollIndicator={false}>
              {payload.truncated && (
                <View style={[styles.truncBar, { backgroundColor: theme.warnSoft, marginBottom: 12 }]}>
                  <Text style={{ color: theme.warn, fontSize: 12 }}>文件较大，仅展示前 512 KB</Text>
                </View>
              )}
              <MarkdownView theme={theme} content={payload.content || ''} />
            </ScrollView>
          ) : payload.kind === 'diff' ? (
            <ScrollView contentContainerStyle={styles.padBody} showsVerticalScrollIndicator={false}>
              <DiffCodeView theme={theme} diff={payload.content || ''} maxLines={500} />
            </ScrollView>
          ) : payload.kind === 'binary' ? (
            <View style={styles.center}>
              <View style={[styles.errIcon, { backgroundColor: theme.sub }]}>
                <Ionicons name="document-outline" size={28} color={theme.text2} />
              </View>
              <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700', marginTop: 10 }}>
                {payload.name}
              </Text>
              <Text style={{ color: theme.text3, fontSize: 12.5, marginTop: 4 }}>
                {payload.mimeType || '二进制文件'}
                {payload.size ? ` · ${formatFileSize(payload.size)}` : ''}
              </Text>
              <Text style={{ color: theme.text3, fontSize: 12, marginTop: 8, textAlign: 'center', paddingHorizontal: 28 }}>
                该格式暂不支持移动端直接渲染，请在桌面端打开查看
              </Text>
            </View>
          ) : (
            <ScrollView style={styles.flex1} showsVerticalScrollIndicator>
              {payload.truncated && (
                <View style={[styles.truncBar, { backgroundColor: theme.warnSoft }]}>
                  <Text style={{ color: theme.warn, fontSize: 12 }}>文件较大，仅展示前 512 KB</Text>
                </View>
              )}
              <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                <View style={styles.codeWrap}>
                  {(payload.content || '').split('\n').slice(0, 1200).map((ln, idx) => (
                    <View key={idx} style={styles.codeRow}>
                      <Text style={[styles.lnNum, { color: theme.text3 }]}>{idx + 1}</Text>
                      <Text style={[styles.codeTxt, { color: theme.text1 }]} selectable>
                        {ln || ' '}
                      </Text>
                    </View>
                  ))}
                </View>
              </ScrollView>
            </ScrollView>
          )}
        </SafeAreaView>
      </View>
    </Modal>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  safe: { flex: 1 },
  flex1: { flex: 1 },
  nav: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 14,
    paddingVertical: 10,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  closePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 10,
    paddingVertical: 6,
  },
  modePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 6,
  },
  titleCol: { flex: 1, alignItems: 'center' },
  title: { fontSize: 14.5, fontWeight: '700' },
  subtitle: { fontSize: 11, marginTop: 1 },
  center: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    padding: 28,
  },
  errIcon: {
    width: 54,
    height: 54,
    borderRadius: 27,
    alignItems: 'center',
    justifyContent: 'center',
    marginBottom: 10,
  },
  errTxt: { fontSize: 13.5, lineHeight: 20, textAlign: 'center' },
  imgScrollContent: {
    flexGrow: 1,
    alignItems: 'center',
    justifyContent: 'center',
    padding: 12,
  },
  webview: { flex: 1, backgroundColor: '#FFFFFF' },
  padBody: { padding: 16, paddingBottom: 40 },
  truncBar: { paddingHorizontal: 14, paddingVertical: 7 },
  codeWrap: { paddingVertical: 12, paddingHorizontal: 10 },
  codeRow: { flexDirection: 'row', alignItems: 'flex-start' },
  lnNum: {
    width: 40,
    textAlign: 'right',
    paddingRight: 10,
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 19,
    opacity: 0.6,
  },
  codeTxt: {
    fontFamily: MONO,
    fontSize: 12,
    lineHeight: 19,
  },
});
