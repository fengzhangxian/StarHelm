import type { FontPreset, FontScale, TypographyPrefs } from './types';

export interface FontPresetMeta {
  id: FontPreset;
  label: string;
  tagline: string;
  sample: string;
}

export interface FontScaleMeta {
  value: FontScale;
  label: string;
  shortLabel: string;
}

export const DEFAULT_TYPOGRAPHY: TypographyPrefs = {
  fontPreset: 'modern',
  fontScale: 100,
};

export const FONT_PRESET_LIST: FontPresetMeta[] = [
  { id: 'modern', label: '系统黑体', tagline: '推荐 · 中英均衡', sample: '星舵 StarHelm 123' },
  { id: 'compact', label: '精炼紧凑', tagline: '高密度信息排版', sample: '星舵 StarHelm 123' },
  { id: 'serif', label: '优雅宋体', tagline: '书卷长文阅读', sample: '星舵 StarHelm 123' },
  { id: 'mono', label: '极客等宽', tagline: '代码终端一体', sample: '星舵 StarHelm 123' },
];

export const FONT_SCALE_LIST: FontScaleMeta[] = [
  { value: 92, label: '紧凑 92%', shortLabel: '92%' },
  { value: 100, label: '标准 100%', shortLabel: '100%' },
  { value: 108, label: '舒适 108%', shortLabel: '108%' },
  { value: 116, label: '大号 116%', shortLabel: '116%' },
];

export function normalizeFontPreset(raw: unknown): FontPreset {
  const s = String(raw || '').trim().toLowerCase();
  if (s === 'modern' || s === 'compact' || s === 'serif' || s === 'mono') return s;
  // Compatibility aliases with desktop StarHelm presets
  if (s === 'yahei') return 'compact';
  if (s === 'pure_mono') return 'mono';
  return 'modern';
}

export function normalizeFontScale(raw: unknown): FontScale {
  const n = Number(raw);
  if (n === 92 || n === 100 || n === 108 || n === 116) return n;
  return 100;
}

export function normalizeTypographyPrefs(raw?: Partial<TypographyPrefs> | null): TypographyPrefs {
  return {
    fontPreset: normalizeFontPreset(raw?.fontPreset),
    fontScale: normalizeFontScale(raw?.fontScale),
  };
}

export function resolvePlatformFontFamily(
  preset: FontPreset,
  platformOS: string,
): string | undefined {
  if (preset === 'modern') {
    return undefined; // Native OS sans-serif keeps full bold/medium weight fidelity across OEM ROMs
  }
  if (platformOS === 'ios') {
    switch (preset) {
      case 'compact':
        return 'AvenirNextCondensed-Regular';
      case 'serif':
        return 'Songti SC';
      case 'mono':
        return 'Menlo';
    }
  }
  if (platformOS === 'web') {
    switch (preset) {
      case 'compact':
        return '-apple-system, BlinkMacSystemFont, "PingFang SC", "Microsoft YaHei UI", sans-serif';
      case 'serif':
        return '"Noto Serif SC", "Source Han Serif SC", "Songti SC", Georgia, serif';
      case 'mono':
        return '"SF Mono", Menlo, "JetBrains Mono", "Cascadia Code", Consolas, monospace';
    }
  }
  // Android native font families built into AOSP/OEM builds
  switch (preset) {
    case 'compact':
      return 'sans-serif-condensed';
    case 'serif':
      return 'serif';
    case 'mono':
      return 'monospace';
  }
}

export function resolveCssFontFamily(preset: FontPreset): string {
  switch (preset) {
    case 'serif':
      return '"Noto Serif SC", "Source Han Serif SC", "Songti SC", Georgia, serif';
    case 'mono':
      return '"SF Mono", Menlo, "JetBrains Mono", "Cascadia Code", Consolas, monospace';
    case 'compact':
      return '"Roboto Condensed", "PingFang SC", "Noto Sans SC", -apple-system, sans-serif';
    default:
      return '-apple-system, BlinkMacSystemFont, "SF Pro Text", "Noto Sans SC", "PingFang SC", Roboto, sans-serif';
  }
}

const ICON_FONT_RE =
  /ionicons|material|feather|fontawesome|antdesign|entypo|octicons|evilicons|foundation|simple-line|zocial|glyph/i;

const MONO_FONT_RE = /mono|menlo|courier|consolas|jetbrains|cascadia|fira\s*code/i;

export function isIconFontFamily(fontFamily?: string): boolean {
  return Boolean(fontFamily && ICON_FONT_RE.test(fontFamily));
}

export function isMonospaceFontFamily(fontFamily?: string): boolean {
  return Boolean(fontFamily && MONO_FONT_RE.test(fontFamily));
}

export interface FlatTextStyleLike {
  fontFamily?: string;
  fontSize?: number;
  lineHeight?: number;
}

/**
 * Pure style transformer used by the global React Native Text/TextInput typography hook.
 * - Never touches vector icon fonts (Ionicons, MaterialIcons, etc.)
 * - Preserves explicit monospace code/terminal fonts while still scaling their size & lineHeight
 * - Only scales fontSize/lineHeight when explicitly declared so nested <Text> spans inherit parent scale cleanly
 */
export function transformTextStyleForTypography(
  flat: FlatTextStyleLike | null | undefined,
  prefs: TypographyPrefs,
  platformOS: string,
): FlatTextStyleLike | null {
  if (flat?.fontFamily && isIconFontFamily(flat.fontFamily)) {
    return null;
  }

  const scale = prefs.fontScale / 100;
  const targetFamily = resolvePlatformFontFamily(prefs.fontPreset, platformOS);
  const patch: FlatTextStyleLike = {};
  let changed = false;

  if (targetFamily && !isMonospaceFontFamily(flat?.fontFamily)) {
    if (flat?.fontFamily !== targetFamily) {
      patch.fontFamily = targetFamily;
      changed = true;
    }
  }

  if (scale !== 1) {
    if (typeof flat?.fontSize === 'number' && Number.isFinite(flat.fontSize) && flat.fontSize > 0) {
      patch.fontSize = Math.round(flat.fontSize * scale * 10) / 10;
      changed = true;
    }
    if (typeof flat?.lineHeight === 'number' && Number.isFinite(flat.lineHeight) && flat.lineHeight > 0) {
      patch.lineHeight = Math.round(flat.lineHeight * scale * 10) / 10;
      changed = true;
    }
  }

  return changed ? patch : null;
}

let activeTypography: TypographyPrefs = { ...DEFAULT_TYPOGRAPHY };
let patchInstalled = false;

export function getGlobalTypography(): TypographyPrefs {
  return activeTypography;
}

export function setGlobalTypography(prefs: TypographyPrefs): void {
  activeTypography = normalizeTypographyPrefs(prefs);
}

/**
 * Installs a single idempotent wrapper on React Native's Text and TextInput forwardRef renderers
 * so every screen, modal, Markdown block, and terminal view obeys the user's font preset and scale.
 * Pass `dataSet={{ skipTypography: '1' }}` or `__skipTypography` on preview specimens to opt out.
 */
export function installGlobalTypographyPatch(): void {
  if (patchInstalled) return;
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const RN = require('react-native');
    const { Platform, StyleSheet, Text, TextInput } = RN;
    if (!Platform || !StyleSheet) return;

    const wrapComponent = (Comp: unknown) => {
      const target = Comp as {
        render?: (props: Record<string, unknown>, ref: unknown) => unknown;
        __starhelmTypoPatched?: boolean;
      } | null;
      if (!target || typeof target.render !== 'function' || target.__starhelmTypoPatched) return;
      const origRender = target.render;
      target.render = function patchedRender(this: unknown, props: Record<string, unknown>, ref: unknown) {
        if (props && !props.__skipTypography) {
          const prefs = activeTypography;
          if (prefs.fontPreset !== 'modern' || prefs.fontScale !== 100) {
            const flat = StyleSheet.flatten(props.style) as FlatTextStyleLike | undefined;
            const patch = transformTextStyleForTypography(flat, prefs, Platform.OS);
            if (patch) {
              return origRender.call(
                this,
                { ...props, style: [props.style, patch] },
                ref,
              );
            }
          }
        }
        return origRender.call(this, props, ref);
      };
      target.__starhelmTypoPatched = true;
    };

    wrapComponent(Text);
    wrapComponent(TextInput);
    patchInstalled = true;
  } catch {
    // Non-RN environments (e.g. Node unit tests) safely skip patching.
  }
}
