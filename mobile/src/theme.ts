import type { ThemeId, ThemePreference } from './types';

export const HAIRLINE = 0.5;

export interface MermaidThemeTokens {
  bg: string;
  fg: string;
  nodeBg: string;
  nodeBorder: string;
  lineColor: string;
  secondaryBg: string;
}

export interface ThemePalette {
  id: ThemeId;
  name: string;
  tagline: string;
  mode: 'dark' | 'light';
  muted?: boolean;
  bg: string;
  bgGradient: [string, string, string];
  orb1: string;
  orb2: string;
  orb3: string;
  card: string;
  sub: string;
  codeBg: string;
  codeText: string;
  codeBlockBg: string;
  codeBlockText: string;
  mentionBg: string;
  mentionText: string;
  termBg: string;
  termRawBg: string;
  termText: string;
  diffBg: string;
  glassBg: string;
  glassBgStrong: string;
  glassBorder: string;
  glassHighlight: string;
  railBg: string;
  modalBg: string;
  backdropOverlay: string;
  shadowColor: string;
  blurTint: 'dark' | 'light';
  blurIntensity: number;
  border: string;
  text1: string;
  text2: string;
  text3: string;
  accent: string;
  accent2: string;
  accentFg: string;
  accentSoft: string;
  accentBorder: string;
  accentGlow: string;
  ok: string;
  okSoft: string;
  okBorder: string;
  warn: string;
  warnSoft: string;
  warnBorder: string;
  err: string;
  errSoft: string;
  errBorder: string;
  mermaid: MermaidThemeTokens;
}

/**
 * 1. 星曜曜黑（默认深色 · T3 Code / Orca 风格）
 */
export const DARK_THEME: ThemePalette = {
  id: 'obsidian',
  name: '星曜曜黑',
  tagline: '曜石深灰 · 柔靛微光',
  mode: 'dark',
  muted: true,
  bg: '#0B0D13',
  bgGradient: ['#0F1320', '#0B0D13', '#0D1019'],
  orb1: 'rgba(122, 155, 255, 0.26)',
  orb2: 'rgba(130, 120, 220, 0.18)',
  orb3: 'rgba(86, 180, 211, 0.13)',
  card: 'rgba(20, 23, 33, 0.66)',
  sub: 'rgba(255, 255, 255, 0.065)',
  codeBg: 'rgba(138, 168, 255, 0.052)',
  codeText: '#BBD0FF',
  codeBlockBg: 'rgba(8, 11, 18, 0.78)',
  codeBlockText: '#D6DFEE',
  mentionBg: 'rgba(148, 163, 184, 0.14)',
  mentionText: '#C9D3E4',
  termBg: 'rgba(12, 15, 24, 0.72)',
  termRawBg: 'rgba(8, 10, 16, 0.90)',
  termText: '#CBD5E5',
  diffBg: 'rgba(9, 12, 20, 0.80)',
  glassBg: 'rgba(19, 22, 33, 0.60)',
  glassBgStrong: 'rgba(22, 26, 39, 0.76)',
  glassBorder: 'rgba(255, 255, 255, 0.085)',
  glassHighlight: 'rgba(255, 255, 255, 0.14)',
  railBg: 'rgba(17, 21, 32, 0.64)',
  modalBg: '#151925',
  backdropOverlay: 'rgba(4, 7, 15, 0.66)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 28,
  border: 'rgba(255, 255, 255, 0.052)',
  text1: '#EAEFF7',
  text2: '#A8B3C7',
  text3: '#8694AE',
  accent: '#7A9BFF',
  accent2: '#5B7FF0',
  accentFg: '#0B1120',
  accentSoft: 'rgba(122, 155, 255, 0.13)',
  accentBorder: 'rgba(122, 155, 255, 0.28)',
  accentGlow: 'rgba(122, 155, 255, 0.24)',
  ok: '#56C997',
  okSoft: 'rgba(86, 201, 151, 0.12)',
  okBorder: 'rgba(86, 201, 151, 0.25)',
  warn: '#E3B464',
  warnSoft: 'rgba(227, 180, 100, 0.12)',
  warnBorder: 'rgba(227, 180, 100, 0.26)',
  err: '#E67A8B',
  errSoft: 'rgba(230, 122, 139, 0.12)',
  errBorder: 'rgba(230, 122, 139, 0.26)',
  mermaid: {
    bg: '#0F131D',
    fg: '#EAEFF7',
    nodeBg: '#1B2132',
    nodeBorder: '#4F6699',
    lineColor: '#8BA0C8',
    secondaryBg: '#151A28',
  },
};

/**
 * 2. 森屿极光（深松绿黑 · 翡翠极光）
 */
const MIDNIGHT_EMERALD: ThemePalette = {
  id: 'midnight_emerald',
  name: '森屿极光',
  tagline: '深松绿影 · 翡翠微光',
  mode: 'dark',
  bg: '#07110E',
  bgGradient: ['#0B1B16', '#07110E', '#091613'],
  orb1: 'rgba(79, 209, 165, 0.26)',
  orb2: 'rgba(45, 168, 178, 0.19)',
  orb3: 'rgba(110, 231, 183, 0.13)',
  card: 'rgba(13, 27, 23, 0.66)',
  sub: 'rgba(205, 255, 236, 0.065)',
  codeBg: 'rgba(110, 231, 183, 0.05)',
  codeText: '#A4E8CF',
  codeBlockBg: 'rgba(5, 14, 11, 0.80)',
  codeBlockText: '#CDEEE2',
  mentionBg: 'rgba(110, 231, 183, 0.12)',
  mentionText: '#B7E4D4',
  termBg: 'rgba(9, 20, 16, 0.74)',
  termRawBg: 'rgba(5, 12, 10, 0.90)',
  termText: '#C5E3D8',
  diffBg: 'rgba(6, 15, 12, 0.80)',
  glassBg: 'rgba(13, 26, 22, 0.60)',
  glassBgStrong: 'rgba(15, 31, 26, 0.76)',
  glassBorder: 'rgba(167, 243, 208, 0.09)',
  glassHighlight: 'rgba(167, 243, 208, 0.15)',
  railBg: 'rgba(11, 24, 20, 0.65)',
  modalBg: '#0E1E19',
  backdropOverlay: 'rgba(3, 10, 8, 0.66)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 28,
  border: 'rgba(167, 243, 208, 0.055)',
  text1: '#E6F5EF',
  text2: '#9EBDB2',
  text3: '#7EA195',
  accent: '#4FD1A5',
  accent2: '#31AE86',
  accentFg: '#051A13',
  accentSoft: 'rgba(79, 209, 165, 0.13)',
  accentBorder: 'rgba(79, 209, 165, 0.30)',
  accentGlow: 'rgba(79, 209, 165, 0.24)',
  ok: '#6EE7B7',
  okSoft: 'rgba(110, 231, 183, 0.12)',
  okBorder: 'rgba(110, 231, 183, 0.26)',
  warn: '#E5BD6A',
  warnSoft: 'rgba(229, 189, 106, 0.12)',
  warnBorder: 'rgba(229, 189, 106, 0.26)',
  err: '#EC828F',
  errSoft: 'rgba(236, 130, 143, 0.12)',
  errBorder: 'rgba(236, 130, 143, 0.26)',
  mermaid: {
    bg: '#091612',
    fg: '#E6F5EF',
    nodeBg: '#122821',
    nodeBorder: '#3B8A70',
    lineColor: '#76B59F',
    secondaryBg: '#0E201A',
  },
};

/**
 * 3. 琥珀黑金（暖炭黑曜 · 深夜护眼暖金）
 */
const AMBER_NOIR: ThemePalette = {
  id: 'amber_noir',
  name: '琥珀黑金',
  tagline: '暖炭黑曜 · 温润琥珀',
  mode: 'dark',
  bg: '#110E0B',
  bgGradient: ['#1A140F', '#110E0B', '#15110D'],
  orb1: 'rgba(229, 169, 85, 0.25)',
  orb2: 'rgba(196, 122, 68, 0.17)',
  orb3: 'rgba(245, 208, 142, 0.12)',
  card: 'rgba(28, 23, 19, 0.66)',
  sub: 'rgba(255, 236, 209, 0.065)',
  codeBg: 'rgba(229, 169, 85, 0.054)',
  codeText: '#F0CFA0',
  codeBlockBg: 'rgba(12, 9, 7, 0.80)',
  codeBlockText: '#EBDEC9',
  mentionBg: 'rgba(229, 185, 130, 0.13)',
  mentionText: '#DFC7A7',
  termBg: 'rgba(19, 15, 12, 0.75)',
  termRawBg: 'rgba(12, 10, 8, 0.90)',
  termText: '#DED1BF',
  diffBg: 'rgba(14, 11, 9, 0.80)',
  glassBg: 'rgba(27, 22, 18, 0.61)',
  glassBgStrong: 'rgba(33, 27, 21, 0.77)',
  glassBorder: 'rgba(255, 226, 184, 0.088)',
  glassHighlight: 'rgba(255, 226, 184, 0.145)',
  railBg: 'rgba(25, 20, 16, 0.66)',
  modalBg: '#1E1813',
  backdropOverlay: 'rgba(10, 7, 4, 0.66)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 28,
  border: 'rgba(255, 226, 184, 0.055)',
  text1: '#F4EDE3',
  text2: '#BDB09F',
  text3: '#9C8E7C',
  accent: '#E5A955',
  accent2: '#C98A36',
  accentFg: '#1A1208',
  accentSoft: 'rgba(229, 169, 85, 0.14)',
  accentBorder: 'rgba(229, 169, 85, 0.30)',
  accentGlow: 'rgba(229, 169, 85, 0.24)',
  ok: '#7AC792',
  okSoft: 'rgba(122, 199, 146, 0.12)',
  okBorder: 'rgba(122, 199, 146, 0.26)',
  warn: '#F0BD68',
  warnSoft: 'rgba(240, 189, 104, 0.13)',
  warnBorder: 'rgba(240, 189, 104, 0.28)',
  err: '#E57F7F',
  errSoft: 'rgba(229, 127, 127, 0.12)',
  errBorder: 'rgba(229, 127, 127, 0.26)',
  mermaid: {
    bg: '#14100D',
    fg: '#F4EDE3',
    nodeBg: '#251E17',
    nodeBorder: '#9A7240',
    lineColor: '#C2A378',
    secondaryBg: '#1D1712',
  },
};

/**
 * 4. 东京暮紫（深靛夜色 · 暮樱薰衣草紫）
 */
const TOKYO_DUSK: ThemePalette = {
  id: 'tokyo_dusk',
  name: '东京暮紫',
  tagline: '深靛夜幕 · 暮樱紫韵',
  mode: 'dark',
  bg: '#0E101E',
  bgGradient: ['#16162E', '#0E101E', '#121326'],
  orb1: 'rgba(168, 139, 255, 0.28)',
  orb2: 'rgba(110, 168, 254, 0.19)',
  orb3: 'rgba(232, 121, 180, 0.14)',
  card: 'rgba(24, 26, 44, 0.66)',
  sub: 'rgba(224, 218, 255, 0.07)',
  codeBg: 'rgba(182, 164, 255, 0.054)',
  codeText: '#CFC6FF',
  codeBlockBg: 'rgba(10, 11, 22, 0.80)',
  codeBlockText: '#DDD8F8',
  mentionBg: 'rgba(168, 139, 255, 0.14)',
  mentionText: '#D2C5FF',
  termBg: 'rgba(14, 16, 30, 0.75)',
  termRawBg: 'rgba(9, 10, 20, 0.90)',
  termText: '#CFD2EE',
  diffBg: 'rgba(11, 12, 24, 0.80)',
  glassBg: 'rgba(22, 24, 42, 0.60)',
  glassBgStrong: 'rgba(27, 29, 51, 0.76)',
  glassBorder: 'rgba(202, 192, 255, 0.095)',
  glassHighlight: 'rgba(202, 192, 255, 0.155)',
  railBg: 'rgba(20, 22, 39, 0.65)',
  modalBg: '#191B30',
  backdropOverlay: 'rgba(6, 7, 18, 0.66)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 28,
  border: 'rgba(202, 192, 255, 0.06)',
  text1: '#EEEBFF',
  text2: '#B5B4D6',
  text3: '#9393BA',
  accent: '#9A7BFA',
  accent2: '#724FE6',
  accentFg: '#120B24',
  accentSoft: 'rgba(168, 139, 255, 0.15)',
  accentBorder: 'rgba(168, 139, 255, 0.30)',
  accentGlow: 'rgba(168, 139, 255, 0.26)',
  ok: '#64D2A4',
  okSoft: 'rgba(100, 210, 164, 0.12)',
  okBorder: 'rgba(100, 210, 164, 0.25)',
  warn: '#E8BC70',
  warnSoft: 'rgba(232, 188, 112, 0.12)',
  warnBorder: 'rgba(232, 188, 112, 0.25)',
  err: '#EE7CA0',
  errSoft: 'rgba(238, 124, 160, 0.13)',
  errBorder: 'rgba(238, 124, 160, 0.28)',
  mermaid: {
    bg: '#121426',
    fg: '#EEEBFF',
    nodeBg: '#1F223D',
    nodeBorder: '#7161B8',
    lineColor: '#9E96CC',
    secondaryBg: '#181A30',
  },
};

/**
 * 5. 石墨极简（纯中性石墨 · 低饱和建筑感单色秩序）
 */
const GRAPHITE_MONO: ThemePalette = {
  id: 'graphite_mono',
  name: '石墨极简',
  tagline: '中性石墨 · 极简素银',
  mode: 'dark',
  muted: true,
  bg: '#0D0E10',
  bgGradient: ['#141518', '#0D0E10', '#111214'],
  orb1: 'rgba(214, 220, 230, 0.18)',
  orb2: 'rgba(160, 166, 178, 0.13)',
  orb3: 'rgba(120, 126, 136, 0.09)',
  card: 'rgba(24, 25, 29, 0.68)',
  sub: 'rgba(255, 255, 255, 0.065)',
  codeBg: 'rgba(255, 255, 255, 0.048)',
  codeText: '#D7DCE4',
  codeBlockBg: 'rgba(10, 11, 13, 0.82)',
  codeBlockText: '#DFE2E7',
  mentionBg: 'rgba(255, 255, 255, 0.10)',
  mentionText: '#D5D9E0',
  termBg: 'rgba(15, 16, 19, 0.76)',
  termRawBg: 'rgba(10, 11, 13, 0.91)',
  termText: '#D3D7DD',
  diffBg: 'rgba(12, 13, 15, 0.82)',
  glassBg: 'rgba(23, 24, 28, 0.62)',
  glassBgStrong: 'rgba(29, 31, 36, 0.78)',
  glassBorder: 'rgba(255, 255, 255, 0.082)',
  glassHighlight: 'rgba(255, 255, 255, 0.14)',
  railBg: 'rgba(22, 23, 27, 0.66)',
  modalBg: '#1B1D22',
  backdropOverlay: 'rgba(0, 0, 0, 0.66)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 28,
  border: 'rgba(255, 255, 255, 0.052)',
  text1: '#F1F3F6',
  text2: '#A8ADB8',
  text3: '#8B909C',
  accent: '#D8DDE6',
  accent2: '#B5BCC8',
  accentFg: '#101216',
  accentSoft: 'rgba(216, 221, 230, 0.13)',
  accentBorder: 'rgba(216, 221, 230, 0.28)',
  accentGlow: 'rgba(216, 221, 230, 0.20)',
  ok: '#68C496',
  okSoft: 'rgba(104, 196, 150, 0.12)',
  okBorder: 'rgba(104, 196, 150, 0.24)',
  warn: '#DFB66C',
  warnSoft: 'rgba(223, 182, 108, 0.12)',
  warnBorder: 'rgba(223, 182, 108, 0.24)',
  err: '#DE7B88',
  errSoft: 'rgba(222, 123, 136, 0.12)',
  errBorder: 'rgba(222, 123, 136, 0.24)',
  mermaid: {
    bg: '#121316',
    fg: '#F1F3F6',
    nodeBg: '#202227',
    nodeBorder: '#585D68',
    lineColor: '#989FA9',
    secondaryBg: '#191B1F',
  },
};

/**
 * 6. 晨雾琉璃（默认浅色 · Apple 冰雾蓝白琉璃）
 */
export const LIGHT_THEME: ThemePalette = {
  id: 'frost_glass',
  name: '晨雾琉璃',
  tagline: '澄净雾白 · 钴蓝琉璃',
  mode: 'light',
  muted: true,
  bg: '#F4F6FA',
  bgGradient: ['#F8FAFF', '#F2F5FB', '#F6F9FE'],
  orb1: 'rgba(74, 114, 232, 0.22)',
  orb2: 'rgba(129, 140, 248, 0.16)',
  orb3: 'rgba(56, 189, 248, 0.13)',
  card: 'rgba(255, 255, 255, 0.74)',
  sub: 'rgba(15, 23, 42, 0.05)',
  codeBg: 'rgba(37, 99, 235, 0.045)',
  codeText: '#2A4A8A',
  codeBlockBg: 'rgba(15, 23, 42, 0.048)',
  codeBlockText: '#1E293B',
  mentionBg: 'rgba(71, 85, 105, 0.10)',
  mentionText: '#334155',
  termBg: 'rgba(248, 250, 252, 0.84)',
  termRawBg: '#111622',
  termText: '#D2DCEB',
  diffBg: 'rgba(15, 23, 42, 0.045)',
  glassBg: 'rgba(255, 255, 255, 0.70)',
  glassBgStrong: 'rgba(255, 255, 255, 0.84)',
  glassBorder: 'rgba(15, 23, 42, 0.15)',
  glassHighlight: 'rgba(255, 255, 255, 0.66)',
  railBg: 'rgba(255, 255, 255, 0.74)',
  modalBg: '#FFFFFF',
  backdropOverlay: 'rgba(15, 23, 42, 0.48)',
  shadowColor: '#476499',
  blurTint: 'light',
  blurIntensity: 32,
  border: 'rgba(15, 23, 42, 0.12)',
  text1: '#111827',
  text2: '#425066',
  text3: '#5E6B82',
  accent: '#3B63D9',
  accent2: '#2E54C7',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(59, 99, 217, 0.10)',
  accentBorder: 'rgba(59, 99, 217, 0.24)',
  accentGlow: 'rgba(59, 99, 217, 0.20)',
  ok: '#167A52',
  okSoft: 'rgba(22, 122, 82, 0.10)',
  okBorder: 'rgba(22, 122, 82, 0.24)',
  warn: '#8F5E12',
  warnSoft: 'rgba(143, 94, 18, 0.10)',
  warnBorder: 'rgba(143, 94, 18, 0.24)',
  err: '#C2384F',
  errSoft: 'rgba(194, 56, 79, 0.10)',
  errBorder: 'rgba(194, 56, 79, 0.22)',
  mermaid: {
    bg: '#FFFFFF',
    fg: '#111827',
    nodeBg: '#F3F6FC',
    nodeBorder: '#94A8D8',
    lineColor: '#5B6B8A',
    secondaryBg: '#EBF0FA',
  },
};

/**
 * 7. 素笺暖纸（低蓝光护眼米白纸感 · 陶土暖棕）
 */
const WARM_PAPER: ThemePalette = {
  id: 'warm_paper',
  name: '素笺暖纸',
  tagline: '温润米纸 · 陶土墨棕',
  mode: 'light',
  muted: true,
  bg: '#F6F1E7',
  bgGradient: ['#FAF6EE', '#F4EEE2', '#F7F2E8'],
  orb1: 'rgba(180, 105, 62, 0.20)',
  orb2: 'rgba(217, 159, 98, 0.16)',
  orb3: 'rgba(166, 130, 96, 0.12)',
  card: 'rgba(253, 250, 244, 0.76)',
  sub: 'rgba(68, 49, 32, 0.058)',
  codeBg: 'rgba(146, 92, 42, 0.048)',
  codeText: '#6F441E',
  codeBlockBg: 'rgba(68, 49, 32, 0.055)',
  codeBlockText: '#3A2B1F',
  mentionBg: 'rgba(180, 105, 62, 0.11)',
  mentionText: '#7C4B2C',
  termBg: 'rgba(251, 247, 240, 0.85)',
  termRawBg: '#1C1713',
  termText: '#E8DEC8',
  diffBg: 'rgba(68, 49, 32, 0.05)',
  glassBg: 'rgba(253, 250, 244, 0.72)',
  glassBgStrong: 'rgba(255, 252, 247, 0.84)',
  glassBorder: 'rgba(92, 69, 46, 0.16)',
  glassHighlight: 'rgba(255, 253, 248, 0.66)',
  railBg: 'rgba(252, 248, 240, 0.75)',
  modalBg: '#FFFDF8',
  backdropOverlay: 'rgba(38, 28, 18, 0.48)',
  shadowColor: '#7C6248',
  blurTint: 'light',
  blurIntensity: 32,
  border: 'rgba(92, 69, 46, 0.13)',
  text1: '#2B2118',
  text2: '#5B4B3C',
  text3: '#706050',
  accent: '#A45A30',
  accent2: '#894822',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(164, 90, 48, 0.11)',
  accentBorder: 'rgba(164, 90, 48, 0.25)',
  accentGlow: 'rgba(164, 90, 48, 0.20)',
  ok: '#167A52',
  okSoft: 'rgba(22, 122, 82, 0.11)',
  okBorder: 'rgba(22, 122, 82, 0.25)',
  warn: '#8F5E12',
  warnSoft: 'rgba(143, 94, 18, 0.11)',
  warnBorder: 'rgba(143, 94, 18, 0.25)',
  err: '#B83C4B',
  errSoft: 'rgba(184, 60, 75, 0.10)',
  errBorder: 'rgba(184, 60, 75, 0.24)',
  mermaid: {
    bg: '#FCF9F2',
    fg: '#2B2118',
    nodeBg: '#F4ECDF',
    nodeBorder: '#B98C66',
    lineColor: '#7C6552',
    secondaryBg: '#EFE5D5',
  },
};

/**
 * 8. 青瓷竹雾（清雅淡青玉 · 东方墨绿）
 */
const SAGE_MIST: ThemePalette = {
  id: 'sage_mist',
  name: '青瓷竹雾',
  tagline: '淡青玉雾 · 青瓷墨绿',
  mode: 'light',
  muted: true,
  bg: '#EFF5F2',
  bgGradient: ['#F4FAF7', '#ECF3EF', '#F1F7F4'],
  orb1: 'rgba(35, 133, 109, 0.21)',
  orb2: 'rgba(56, 168, 148, 0.16)',
  orb3: 'rgba(110, 194, 174, 0.12)',
  card: 'rgba(249, 253, 251, 0.75)',
  sub: 'rgba(18, 56, 46, 0.055)',
  codeBg: 'rgba(22, 118, 92, 0.046)',
  codeText: '#195848',
  codeBlockBg: 'rgba(18, 56, 46, 0.05)',
  codeBlockText: '#193B32',
  mentionBg: 'rgba(35, 133, 109, 0.11)',
  mentionText: '#1E6453',
  termBg: 'rgba(245, 250, 248, 0.85)',
  termRawBg: '#0E1A17',
  termText: '#CCE3DA',
  diffBg: 'rgba(18, 56, 46, 0.045)',
  glassBg: 'rgba(249, 253, 251, 0.71)',
  glassBgStrong: 'rgba(252, 255, 253, 0.84)',
  glassBorder: 'rgba(24, 72, 58, 0.15)',
  glassHighlight: 'rgba(255, 255, 255, 0.66)',
  railBg: 'rgba(248, 252, 250, 0.74)',
  modalBg: '#FCFFFD',
  backdropOverlay: 'rgba(12, 34, 28, 0.48)',
  shadowColor: '#3B6E60',
  blurTint: 'light',
  blurIntensity: 32,
  border: 'rgba(24, 72, 58, 0.12)',
  text1: '#122620',
  text2: '#3D5C53',
  text3: '#557268',
  accent: '#23856D',
  accent2: '#1A6E59',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(35, 133, 109, 0.11)',
  accentBorder: 'rgba(35, 133, 109, 0.25)',
  accentGlow: 'rgba(35, 133, 109, 0.20)',
  ok: '#167A52',
  okSoft: 'rgba(22, 122, 82, 0.11)',
  okBorder: 'rgba(22, 122, 82, 0.24)',
  warn: '#8F5E12',
  warnSoft: 'rgba(143, 94, 18, 0.10)',
  warnBorder: 'rgba(143, 94, 18, 0.24)',
  err: '#BA3C4F',
  errSoft: 'rgba(186, 60, 79, 0.10)',
  errBorder: 'rgba(186, 60, 79, 0.23)',
  mermaid: {
    bg: '#F8FCFA',
    fg: '#122620',
    nodeBg: '#E9F3EE',
    nodeBorder: '#5CA591',
    lineColor: '#487668',
    secondaryBg: '#E1EFE8',
  },
};

interface MutedDarkSeed {
  id: ThemeId;
  name: string;
  tagline: string;
  bg: string;
  bgGradient: [string, string, string];
  surfaceRgb: string;
  deepRgb: string;
  tintRgb: string;
  accent: string;
  accent2: string;
  accentRgb: string;
  orb2Rgb: string;
  orb3Rgb: string;
  text1: string;
  text2: string;
  text3: string;
  codeText: string;
  mentionText: string;
  mermaidBg: string;
  mermaidNodeBg: string;
  mermaidNodeBorder: string;
  mermaidLineColor: string;
  mermaidSecondaryBg: string;
}

function rgbTripletToHex(rgb: string, fallback: string): string {
  const parts = rgb.split(',').map(v => Number(v.trim()));
  if (parts.length !== 3 || parts.some(n => !Number.isFinite(n))) return fallback;
  return (
    '#' +
    parts
      .map(n => Math.max(0, Math.min(255, Math.round(n))).toString(16).padStart(2, '0'))
      .join('')
      .toUpperCase()
  );
}

function createMutedDarkTheme(s: MutedDarkSeed): ThemePalette {
  return {
    id: s.id,
    name: s.name,
    tagline: s.tagline,
    mode: 'dark',
    muted: true,
    bg: s.bg,
    bgGradient: s.bgGradient,
    orb1: `rgba(${s.accentRgb}, 0.16)`,
    orb2: `rgba(${s.orb2Rgb}, 0.11)`,
    orb3: `rgba(${s.orb3Rgb}, 0.08)`,
    card: `rgba(${s.surfaceRgb}, 0.68)`,
    sub: `rgba(${s.tintRgb}, 0.062)`,
    codeBg: `rgba(${s.accentRgb}, 0.056)`,
    codeText: s.codeText,
    codeBlockBg: `rgba(${s.deepRgb}, 0.80)`,
    codeBlockText: s.text1,
    mentionBg: `rgba(${s.accentRgb}, 0.13)`,
    mentionText: s.mentionText,
    termBg: `rgba(${s.deepRgb}, 0.74)`,
    termRawBg: `rgba(${s.deepRgb}, 0.90)`,
    termText: s.text2,
    diffBg: `rgba(${s.deepRgb}, 0.80)`,
    glassBg: `rgba(${s.surfaceRgb}, 0.62)`,
    glassBgStrong: `rgba(${s.surfaceRgb}, 0.78)`,
    glassBorder: `rgba(${s.tintRgb}, 0.086)`,
    glassHighlight: `rgba(${s.tintRgb}, 0.14)`,
    railBg: `rgba(${s.surfaceRgb}, 0.66)`,
    modalBg: rgbTripletToHex(s.surfaceRgb, '#151925'),
    backdropOverlay: `rgba(${s.deepRgb}, 0.66)`,
    shadowColor: '#000000',
    blurTint: 'dark',
    blurIntensity: 28,
    border: `rgba(${s.tintRgb}, 0.055)`,
    text1: s.text1,
    text2: s.text2,
    text3: s.text3,
    accent: s.accent,
    accent2: s.accent2,
    accentFg: '#0E1117',
    accentSoft: `rgba(${s.accentRgb}, 0.14)`,
    accentBorder: `rgba(${s.accentRgb}, 0.28)`,
    accentGlow: `rgba(${s.accentRgb}, 0.20)`,
    ok: '#6FB394',
    okSoft: 'rgba(111, 179, 148, 0.12)',
    okBorder: 'rgba(111, 179, 148, 0.25)',
    warn: '#CCA86E',
    warnSoft: 'rgba(204, 168, 110, 0.12)',
    warnBorder: 'rgba(204, 168, 110, 0.25)',
    err: '#CC7E88',
    errSoft: 'rgba(204, 126, 136, 0.12)',
    errBorder: 'rgba(204, 126, 136, 0.25)',
    mermaid: {
      bg: s.mermaidBg,
      fg: s.text1,
      nodeBg: s.mermaidNodeBg,
      nodeBorder: s.mermaidNodeBorder,
      lineColor: s.mermaidLineColor,
      secondaryBg: s.mermaidSecondaryBg,
    },
  };
}

interface MutedLightSeed {
  id: ThemeId;
  name: string;
  tagline: string;
  bg: string;
  bgGradient: [string, string, string];
  cardRgb: string;
  inkRgb: string;
  accent: string;
  accent2: string;
  accentRgb: string;
  orb2Rgb: string;
  orb3Rgb: string;
  shadowColor: string;
  text1: string;
  text2: string;
  text3: string;
  codeText: string;
  mentionText: string;
  termRawBg: string;
  termText: string;
  mermaidBg: string;
  mermaidNodeBg: string;
  mermaidNodeBorder: string;
  mermaidLineColor: string;
  mermaidSecondaryBg: string;
}

function createMutedLightTheme(s: MutedLightSeed): ThemePalette {
  return {
    id: s.id,
    name: s.name,
    tagline: s.tagline,
    mode: 'light',
    muted: true,
    bg: s.bg,
    bgGradient: s.bgGradient,
    orb1: `rgba(${s.accentRgb}, 0.14)`,
    orb2: `rgba(${s.orb2Rgb}, 0.10)`,
    orb3: `rgba(${s.orb3Rgb}, 0.07)`,
    card: `rgba(${s.cardRgb}, 0.76)`,
    sub: `rgba(${s.inkRgb}, 0.052)`,
    codeBg: `rgba(${s.accentRgb}, 0.048)`,
    codeText: s.codeText,
    codeBlockBg: `rgba(${s.inkRgb}, 0.048)`,
    codeBlockText: s.text1,
    mentionBg: `rgba(${s.accentRgb}, 0.10)`,
    mentionText: s.mentionText,
    termBg: `rgba(${s.cardRgb}, 0.85)`,
    termRawBg: s.termRawBg,
    termText: s.termText,
    diffBg: `rgba(${s.inkRgb}, 0.045)`,
    glassBg: `rgba(${s.cardRgb}, 0.72)`,
    glassBgStrong: `rgba(${s.cardRgb}, 0.85)`,
    glassBorder: `rgba(${s.inkRgb}, 0.15)`,
    glassHighlight: 'rgba(255, 255, 255, 0.66)',
    railBg: `rgba(${s.cardRgb}, 0.75)`,
    modalBg: rgbTripletToHex(s.cardRgb, '#FFFFFF'),
    backdropOverlay: `rgba(${s.inkRgb}, 0.48)`,
    shadowColor: s.shadowColor,
    blurTint: 'light',
    blurIntensity: 32,
    border: `rgba(${s.inkRgb}, 0.12)`,
    text1: s.text1,
    text2: s.text2,
    text3: s.text3,
    accent: s.accent,
    accent2: s.accent2,
    accentFg: '#FFFFFF',
    accentSoft: `rgba(${s.accentRgb}, 0.11)`,
    accentBorder: `rgba(${s.accentRgb}, 0.24)`,
    accentGlow: `rgba(${s.accentRgb}, 0.18)`,
    ok: '#167A52',
    okSoft: 'rgba(22, 122, 82, 0.10)',
    okBorder: 'rgba(22, 122, 82, 0.24)',
    warn: '#8F5E12',
    warnSoft: 'rgba(143, 94, 18, 0.10)',
    warnBorder: 'rgba(143, 94, 18, 0.24)',
    err: '#AD4554',
    errSoft: 'rgba(173, 69, 84, 0.10)',
    errBorder: 'rgba(173, 69, 84, 0.22)',
    mermaid: {
      bg: s.mermaidBg,
      fg: s.text1,
      nodeBg: s.mermaidNodeBg,
      nodeBorder: s.mermaidNodeBorder,
      lineColor: s.mermaidLineColor,
      secondaryBg: s.mermaidSecondaryBg,
    },
  };
}

// ── 8 New Low-Saturation Morandi / Architectural Dark Themes ─────────────────

const MORANDI_MIST: ThemePalette = createMutedDarkTheme({
  id: 'morandi_mist',
  name: '莫兰迪雾蓝',
  tagline: '雾蓝灰岩 · 静谧松弛',
  bg: '#14171D',
  bgGradient: ['#191D26', '#14171D', '#161A21'],
  surfaceRgb: '28, 32, 41',
  deepRgb: '14, 17, 23',
  tintRgb: '220, 230, 245',
  accent: '#7A90A8',
  accent2: '#647A92',
  accentRgb: '122, 144, 168',
  orb2Rgb: '108, 124, 152',
  orb3Rgb: '130, 154, 166',
  text1: '#E9EDF2',
  text2: '#A8B1BE',
  text3: '#8791A0',
  codeText: '#B7C8DC',
  mentionText: '#C1CFDF',
  mermaidBg: '#171B22',
  mermaidNodeBg: '#222834',
  mermaidNodeBorder: '#576B82',
  mermaidLineColor: '#8B9EB3',
  mermaidSecondaryBg: '#1C212B',
});

const CEDAR_ASH: ThemePalette = createMutedDarkTheme({
  id: 'cedar_ash',
  name: '雪松烟灰',
  tagline: '雪松灰绿 · 沉静林雾',
  bg: '#151917',
  bgGradient: ['#1A201D', '#151917', '#171C19'],
  surfaceRgb: '28, 34, 31',
  deepRgb: '15, 19, 17',
  tintRgb: '220, 238, 228',
  accent: '#7D9B8C',
  accent2: '#668475',
  accentRgb: '125, 155, 140',
  orb2Rgb: '105, 134, 122',
  orb3Rgb: '138, 158, 144',
  text1: '#E9EFEA',
  text2: '#A7B5AE',
  text3: '#86968E',
  codeText: '#B8D0C3',
  mentionText: '#C2D6CB',
  mermaidBg: '#181D1B',
  mermaidNodeBg: '#222A26',
  mermaidNodeBorder: '#597466',
  mermaidLineColor: '#8CA498',
  mermaidSecondaryBg: '#1D2420',
});

const WARM_TAUPE: ThemePalette = createMutedDarkTheme({
  id: 'warm_taupe',
  name: '暖褐灰岩',
  tagline: '暖褐岩灰 · 柔沙温润',
  bg: '#191715',
  bgGradient: ['#211E1B', '#191715', '#1C1A17'],
  surfaceRgb: '35, 32, 29',
  deepRgb: '19, 17, 15',
  tintRgb: '240, 232, 222',
  accent: '#A8937E',
  accent2: '#8F7B67',
  accentRgb: '168, 147, 126',
  orb2Rgb: '146, 126, 108',
  orb3Rgb: '160, 144, 128',
  text1: '#EFECE8',
  text2: '#B6AEA5',
  text3: '#958D84',
  codeText: '#D5C6B6',
  mentionText: '#DCD0C3',
  mermaidBg: '#1C1A18',
  mermaidNodeBg: '#292521',
  mermaidNodeBorder: '#7C6C5C',
  mermaidLineColor: '#AE9E8E',
  mermaidSecondaryBg: '#23201C',
});

const SMOKY_LAVENDER: ThemePalette = createMutedDarkTheme({
  id: 'smoky_lavender',
  name: '烟岚暮紫',
  tagline: '烟岚灰紫 · 柔雾暮色',
  bg: '#17161D',
  bgGradient: ['#1E1C26', '#17161D', '#1A1921'],
  surfaceRgb: '33, 31, 41',
  deepRgb: '17, 16, 23',
  tintRgb: '232, 226, 245',
  accent: '#958BA8',
  accent2: '#7D7391',
  accentRgb: '149, 139, 168',
  orb2Rgb: '126, 122, 154',
  orb3Rgb: '156, 138, 160',
  text1: '#ECEAF2',
  text2: '#AFAAB9',
  text3: '#8E899B',
  codeText: '#C8C0D8',
  mentionText: '#D1CADE',
  mermaidBg: '#1B1922',
  mermaidNodeBg: '#272432',
  mermaidNodeBorder: '#6D6580',
  mermaidLineColor: '#9E96B0',
  mermaidSecondaryBg: '#211E2A',
});

const INK_PEWTER: ThemePalette = createMutedDarkTheme({
  id: 'ink_pewter',
  name: '松烟锡灰',
  tagline: '松烟素灰 · 冷锡秩序',
  bg: '#131518',
  bgGradient: ['#181B1F', '#131518', '#15181C'],
  surfaceRgb: '27, 30, 35',
  deepRgb: '13, 15, 18',
  tintRgb: '226, 232, 240',
  accent: '#8C98A6',
  accent2: '#74808E',
  accentRgb: '140, 152, 166',
  orb2Rgb: '118, 128, 140',
  orb3Rgb: '132, 142, 154',
  text1: '#EBEEF2',
  text2: '#A8B0BA',
  text3: '#87909B',
  codeText: '#C3CCD6',
  mentionText: '#CCD4DD',
  mermaidBg: '#16191D',
  mermaidNodeBg: '#21252B',
  mermaidNodeBorder: '#636E7A',
  mermaidLineColor: '#95A0AC',
  mermaidSecondaryBg: '#1B1F24',
});

const CLAY_UMBER: ThemePalette = createMutedDarkTheme({
  id: 'clay_umber',
  name: '赤陶沉灰',
  tagline: '赤陶灰褐 · 暖窑静雅',
  bg: '#1A1615',
  bgGradient: ['#231D1B', '#1A1615', '#1E1918'],
  surfaceRgb: '37, 31, 29',
  deepRgb: '20, 16, 15',
  tintRgb: '242, 230, 226',
  accent: '#AD8378',
  accent2: '#946C61',
  accentRgb: '173, 131, 120',
  orb2Rgb: '150, 118, 108',
  orb3Rgb: '164, 134, 122',
  text1: '#F0EAE8',
  text2: '#B8ACA8',
  text3: '#978A86',
  codeText: '#DBBCB3',
  mentionText: '#E2C6BE',
  mermaidBg: '#1E1918',
  mermaidNodeBg: '#2C2422',
  mermaidNodeBorder: '#826158',
  mermaidLineColor: '#B59288',
  mermaidSecondaryBg: '#251E1C',
});

const OLIVE_SLATE: ThemePalette = createMutedDarkTheme({
  id: 'olive_slate',
  name: '橄榄青石',
  tagline: '橄榄石板 · 苔雾舒缓',
  bg: '#161915',
  bgGradient: ['#1C201A', '#161915', '#181C17'],
  surfaceRgb: '30, 34, 28',
  deepRgb: '16, 19, 15',
  tintRgb: '230, 238, 224',
  accent: '#8E9C78',
  accent2: '#768462',
  accentRgb: '142, 156, 120',
  orb2Rgb: '122, 136, 108',
  orb3Rgb: '146, 154, 126',
  text1: '#ECEFE9',
  text2: '#ACB4A5',
  text3: '#8B9484',
  codeText: '#C5D0B4',
  mentionText: '#CFD8C0',
  mermaidBg: '#191D18',
  mermaidNodeBg: '#242A22',
  mermaidNodeBorder: '#687458',
  mermaidLineColor: '#9AA687',
  mermaidSecondaryBg: '#1E231C',
});

const DEEP_FJORD: ThemePalette = createMutedDarkTheme({
  id: 'deep_fjord',
  name: '峡湾静蓝',
  tagline: '深湾青灰 · 冰雾静流',
  bg: '#12181D',
  bgGradient: ['#171F26', '#12181D', '#141B21'],
  surfaceRgb: '24, 33, 40',
  deepRgb: '12, 18, 23',
  tintRgb: '216, 234, 244',
  accent: '#6F96A6',
  accent2: '#597F8F',
  accentRgb: '111, 150, 166',
  orb2Rgb: '94, 130, 146',
  orb3Rgb: '118, 148, 156',
  text1: '#E7EEF2',
  text2: '#A3B3BC',
  text3: '#82949F',
  codeText: '#B0CCD8',
  mentionText: '#BDD5E0',
  mermaidBg: '#151C22',
  mermaidNodeBg: '#1F2A33',
  mermaidNodeBorder: '#4F707E',
  mermaidLineColor: '#81A3B1',
  mermaidSecondaryBg: '#1A232A',
});

// ── 8 New Low-Saturation Morandi / Architectural Light Themes ────────────────

const OAT_LINEN: ThemePalette = createMutedLightTheme({
  id: 'oat_linen',
  name: '燕麦亚麻',
  tagline: '燕麦织纹 · 温润亚麻',
  bg: '#F4F1EA',
  bgGradient: ['#F8F5EF', '#F2EEE6', '#F5F2EB'],
  cardRgb: '252, 250, 245',
  inkRgb: '68, 58, 46',
  accent: '#7C6D5C',
  accent2: '#66594A',
  accentRgb: '124, 109, 92',
  orb2Rgb: '156, 140, 120',
  orb3Rgb: '140, 126, 108',
  shadowColor: '#766858',
  text1: '#26211B',
  text2: '#544B41',
  text3: '#6C6257',
  codeText: '#5F5142',
  mentionText: '#655748',
  termRawBg: '#1A1714',
  termText: '#E2DBD0',
  mermaidBg: '#FAF8F3',
  mermaidNodeBg: '#F1ECE2',
  mermaidNodeBorder: '#A39483',
  mermaidLineColor: '#6D6153',
  mermaidSecondaryBg: '#EAE3D7',
});

const MIST_CELADON: ThemePalette = createMutedLightTheme({
  id: 'mist_celadon',
  name: '青瓷烟雨',
  tagline: '淡青雾釉 · 烟雨静心',
  bg: '#EFF3F1',
  bgGradient: ['#F4F8F6', '#ECF1EF', '#F1F5F3'],
  cardRgb: '249, 252, 251',
  inkRgb: '34, 58, 52',
  accent: '#4F776C',
  accent2: '#3F6359',
  accentRgb: '79, 119, 108',
  orb2Rgb: '104, 142, 132',
  orb3Rgb: '124, 156, 146',
  shadowColor: '#4E7268',
  text1: '#1A2623',
  text2: '#445752',
  text3: '#5C6F69',
  codeText: '#385C52',
  mentionText: '#3E6258',
  termRawBg: '#121A18',
  termText: '#D2E2DC',
  mermaidBg: '#F8FBF9',
  mermaidNodeBg: '#EBF1EE',
  mermaidNodeBorder: '#7BA095',
  mermaidLineColor: '#4F6E65',
  mermaidSecondaryBg: '#E3ECE8',
});

const CLOUD_SLATE: ThemePalette = createMutedLightTheme({
  id: 'cloud_slate',
  name: '云雾灰蓝',
  tagline: '云灰石板 · 淡墨灰蓝',
  bg: '#EFF2F6',
  bgGradient: ['#F4F7FA', '#ECEFF4', '#F1F4F8'],
  cardRgb: '250, 252, 255',
  inkRgb: '36, 52, 70',
  accent: '#526D8A',
  accent2: '#425A74',
  accentRgb: '82, 109, 138',
  orb2Rgb: '112, 136, 162',
  orb3Rgb: '130, 150, 172',
  shadowColor: '#506882',
  text1: '#1B232D',
  text2: '#475363',
  text3: '#606C7D',
  codeText: '#3B536D',
  mentionText: '#425B76',
  termRawBg: '#131820',
  termText: '#D2DCE8',
  mermaidBg: '#F8FAFD',
  mermaidNodeBg: '#EBF0F6',
  mermaidNodeBorder: '#829BB6',
  mermaidLineColor: '#52677F',
  mermaidSecondaryBg: '#E3EAF2',
});

const ASH_ROSE: ThemePalette = createMutedLightTheme({
  id: 'ash_rose',
  name: '干枯玫瑰',
  tagline: '雾粉宣白 · 干枯玫瑰',
  bg: '#F5F0F0',
  bgGradient: ['#F9F5F5', '#F2ECEC', '#F6F1F1'],
  cardRgb: '253, 250, 250',
  inkRgb: '68, 46, 50',
  accent: '#8F626A',
  accent2: '#774F56',
  accentRgb: '143, 98, 106',
  orb2Rgb: '166, 126, 132',
  orb3Rgb: '154, 124, 128',
  shadowColor: '#825F65',
  text1: '#281F21',
  text2: '#57484B',
  text3: '#706063',
  codeText: '#6F4850',
  mentionText: '#754E56',
  termRawBg: '#1C1617',
  termText: '#E6D9DB',
  mermaidBg: '#FBF8F8',
  mermaidNodeBg: '#F2EAEA',
  mermaidNodeBorder: '#B48D94',
  mermaidLineColor: '#7B5B61',
  mermaidSecondaryBg: '#EBE1E2',
});

const STONE_ALABASTER: ThemePalette = createMutedLightTheme({
  id: 'stone_alabaster',
  name: '石灰雪石',
  tagline: '建筑雪石 · 素净中性',
  bg: '#F3F3F1',
  bgGradient: ['#F8F8F6', '#F0F0EE', '#F4F4F2'],
  cardRgb: '252, 252, 250',
  inkRgb: '44, 48, 54',
  accent: '#575D66',
  accent2: '#454B53',
  accentRgb: '87, 93, 102',
  orb2Rgb: '124, 129, 136',
  orb3Rgb: '148, 152, 156',
  shadowColor: '#5B6068',
  text1: '#1E2024',
  text2: '#4B4F56',
  text3: '#656970',
  codeText: '#3F444C',
  mentionText: '#474C54',
  termRawBg: '#151618',
  termText: '#D8DBE0',
  mermaidBg: '#FAFAFA',
  mermaidNodeBg: '#EFEFED',
  mermaidNodeBorder: '#8D929A',
  mermaidLineColor: '#5A5F67',
  mermaidSecondaryBg: '#E7E7E4',
});

const WISTERIA_FOG: ThemePalette = createMutedLightTheme({
  id: 'wisteria_fog',
  name: '紫藤薄雾',
  tagline: '薄雾淡藕 · 紫藤灰韵',
  bg: '#F3F1F6',
  bgGradient: ['#F7F5FA', '#EFEDF3', '#F4F2F7'],
  cardRgb: '252, 250, 254',
  inkRgb: '52, 44, 68',
  accent: '#6E6287',
  accent2: '#5A4F71',
  accentRgb: '110, 98, 135',
  orb2Rgb: '138, 126, 162',
  orb3Rgb: '146, 136, 164',
  shadowColor: '#695F7E',
  text1: '#221F2A',
  text2: '#4F495C',
  text3: '#686275',
  codeText: '#53486A',
  mentionText: '#5A4F72',
  termRawBg: '#17151E',
  termText: '#DDD8E8',
  mermaidBg: '#FAF9FC',
  mermaidNodeBg: '#EFECF4',
  mermaidNodeBorder: '#9A90B0',
  mermaidLineColor: '#665D7A',
  mermaidSecondaryBg: '#E7E3EE',
});

const REED_SAGE: ThemePalette = createMutedLightTheme({
  id: 'reed_sage',
  name: '芦苇浅绿',
  tagline: '芦苇雾白 · 淡草灰绿',
  bg: '#F1F4EE',
  bgGradient: ['#F6F8F3', '#EEF2EA', '#F2F5EF'],
  cardRgb: '250, 252, 248',
  inkRgb: '44, 58, 38',
  accent: '#5F7554',
  accent2: '#4D6143',
  accentRgb: '95, 117, 84',
  orb2Rgb: '124, 144, 114',
  orb3Rgb: '138, 154, 128',
  shadowColor: '#5B6E52',
  text1: '#1E251B',
  text2: '#4B5746',
  text3: '#626F5C',
  codeText: '#475A3E',
  mentionText: '#4E6244',
  termRawBg: '#151A13',
  termText: '#D7E2D2',
  mermaidBg: '#F9FBF7',
  mermaidNodeBg: '#EDF2E9',
  mermaidNodeBorder: '#8BA080',
  mermaidLineColor: '#5A6D51',
  mermaidSecondaryBg: '#E5ECE0',
});

const PARCHMENT_CLAY: ThemePalette = createMutedLightTheme({
  id: 'parchment_clay',
  name: '陶土宣纸',
  tagline: '古宣暖白 · 淡釉赤陶',
  bg: '#F5EFE9',
  bgGradient: ['#F9F4EE', '#F2EBE4', '#F6F0EA'],
  cardRgb: '253, 250, 246',
  inkRgb: '68, 48, 38',
  accent: '#8C6352',
  accent2: '#755041',
  accentRgb: '140, 99, 82',
  orb2Rgb: '166, 128, 112',
  orb3Rgb: '154, 124, 110',
  shadowColor: '#805E50',
  text1: '#29201C',
  text2: '#594A43',
  text3: '#716159',
  codeText: '#6C4A3C',
  mentionText: '#725042',
  termRawBg: '#1C1613',
  termText: '#E6DAD3',
  mermaidBg: '#FBF8F4',
  mermaidNodeBg: '#F2EAE3',
  mermaidNodeBorder: '#B38E7E',
  mermaidLineColor: '#7B5C4E',
  mermaidSecondaryBg: '#EBE1D8',
});

export const THEMES: Record<ThemeId, ThemePalette> = {
  obsidian: DARK_THEME,
  midnight_emerald: MIDNIGHT_EMERALD,
  amber_noir: AMBER_NOIR,
  tokyo_dusk: TOKYO_DUSK,
  graphite_mono: GRAPHITE_MONO,
  morandi_mist: MORANDI_MIST,
  cedar_ash: CEDAR_ASH,
  warm_taupe: WARM_TAUPE,
  smoky_lavender: SMOKY_LAVENDER,
  ink_pewter: INK_PEWTER,
  clay_umber: CLAY_UMBER,
  olive_slate: OLIVE_SLATE,
  deep_fjord: DEEP_FJORD,
  frost_glass: LIGHT_THEME,
  warm_paper: WARM_PAPER,
  sage_mist: SAGE_MIST,
  oat_linen: OAT_LINEN,
  mist_celadon: MIST_CELADON,
  cloud_slate: CLOUD_SLATE,
  ash_rose: ASH_ROSE,
  stone_alabaster: STONE_ALABASTER,
  wisteria_fog: WISTERIA_FOG,
  reed_sage: REED_SAGE,
  parchment_clay: PARCHMENT_CLAY,
};

export const DARK_THEME_LIST: ThemePalette[] = [
  DARK_THEME,
  MORANDI_MIST,
  CEDAR_ASH,
  WARM_TAUPE,
  SMOKY_LAVENDER,
  INK_PEWTER,
  CLAY_UMBER,
  OLIVE_SLATE,
  DEEP_FJORD,
  GRAPHITE_MONO,
  MIDNIGHT_EMERALD,
  AMBER_NOIR,
  TOKYO_DUSK,
];

export const LIGHT_THEME_LIST: ThemePalette[] = [
  LIGHT_THEME,
  OAT_LINEN,
  MIST_CELADON,
  CLOUD_SLATE,
  ASH_ROSE,
  STONE_ALABASTER,
  WISTERIA_FOG,
  REED_SAGE,
  PARCHMENT_CLAY,
  WARM_PAPER,
  SAGE_MIST,
];

export const ALL_THEME_IDS: ThemeId[] = [
  ...DARK_THEME_LIST.map(t => t.id),
  ...LIGHT_THEME_LIST.map(t => t.id),
];

export function isValidThemePreference(raw: string | null): raw is ThemePreference {
  if (!raw) return false;
  if (raw === 'system' || raw === 'dark' || raw === 'light') return true;
  return (ALL_THEME_IDS as string[]).includes(raw);
}

export function resolveTheme(
  pref: ThemePreference,
  sysScheme: 'dark' | 'light' | null | undefined,
): ThemePalette {
  if (pref === 'system') {
    return sysScheme === 'light' ? LIGHT_THEME : DARK_THEME;
  }
  if (pref === 'dark') return DARK_THEME;
  if (pref === 'light') return LIGHT_THEME;
  return THEMES[pref] || DARK_THEME;
}

export const RADIUS = {
  sm: 10,
  md: 14,
  lg: 18,
  xl: 24,
  pill: 999,
};
