import type { ThemeId, ThemePreference } from './types';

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
  bg: '#0B0D13',
  bgGradient: ['#0F1320', '#0B0D13', '#0D1019'],
  orb1: 'rgba(122, 155, 255, 0.14)',
  orb2: 'rgba(130, 120, 220, 0.09)',
  orb3: 'rgba(86, 180, 211, 0.06)',
  card: 'rgba(20, 23, 33, 0.88)',
  sub: 'rgba(255, 255, 255, 0.055)',
  codeBg: 'rgba(138, 168, 255, 0.055)',
  codeText: '#BBD0FF',
  codeBlockBg: 'rgba(8, 11, 18, 0.84)',
  codeBlockText: '#D6DFEE',
  mentionBg: 'rgba(148, 163, 184, 0.13)',
  mentionText: '#C9D3E4',
  termBg: 'rgba(12, 15, 24, 0.78)',
  termRawBg: 'rgba(8, 10, 16, 0.92)',
  termText: '#CBD5E5',
  diffBg: 'rgba(9, 12, 20, 0.86)',
  glassBg: 'rgba(19, 22, 31, 0.84)',
  glassBgStrong: 'rgba(23, 27, 39, 0.94)',
  glassBorder: 'rgba(255, 255, 255, 0.085)',
  glassHighlight: 'rgba(255, 255, 255, 0.14)',
  railBg: 'rgba(17, 21, 32, 0.80)',
  backdropOverlay: 'rgba(4, 7, 15, 0.62)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 18,
  border: 'rgba(255, 255, 255, 0.075)',
  text1: '#EAEFF7',
  text2: '#A8B3C7',
  text3: '#6E7A90',
  accent: '#7A9BFF',
  accent2: '#5B7FF0',
  accentFg: '#FFFFFF',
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
  orb1: 'rgba(79, 209, 165, 0.14)',
  orb2: 'rgba(45, 168, 178, 0.10)',
  orb3: 'rgba(110, 231, 183, 0.06)',
  card: 'rgba(13, 27, 23, 0.88)',
  sub: 'rgba(205, 255, 236, 0.055)',
  codeBg: 'rgba(110, 231, 183, 0.052)',
  codeText: '#A4E8CF',
  codeBlockBg: 'rgba(5, 14, 11, 0.86)',
  codeBlockText: '#CDEEE2',
  mentionBg: 'rgba(110, 231, 183, 0.11)',
  mentionText: '#B7E4D4',
  termBg: 'rgba(9, 20, 16, 0.80)',
  termRawBg: 'rgba(5, 12, 10, 0.93)',
  termText: '#C5E3D8',
  diffBg: 'rgba(6, 15, 12, 0.86)',
  glassBg: 'rgba(13, 26, 22, 0.84)',
  glassBgStrong: 'rgba(16, 32, 27, 0.94)',
  glassBorder: 'rgba(167, 243, 208, 0.10)',
  glassHighlight: 'rgba(167, 243, 208, 0.16)',
  railBg: 'rgba(11, 24, 20, 0.82)',
  backdropOverlay: 'rgba(3, 10, 8, 0.65)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 18,
  border: 'rgba(167, 243, 208, 0.085)',
  text1: '#E6F5EF',
  text2: '#9EBDB2',
  text3: '#65857A',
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
  orb1: 'rgba(229, 169, 85, 0.14)',
  orb2: 'rgba(196, 122, 68, 0.09)',
  orb3: 'rgba(245, 208, 142, 0.06)',
  card: 'rgba(28, 23, 19, 0.88)',
  sub: 'rgba(255, 236, 209, 0.055)',
  codeBg: 'rgba(229, 169, 85, 0.058)',
  codeText: '#F0CFA0',
  codeBlockBg: 'rgba(12, 9, 7, 0.86)',
  codeBlockText: '#EBDEC9',
  mentionBg: 'rgba(229, 185, 130, 0.12)',
  mentionText: '#DFC7A7',
  termBg: 'rgba(19, 15, 12, 0.82)',
  termRawBg: 'rgba(12, 10, 8, 0.93)',
  termText: '#DED1BF',
  diffBg: 'rgba(14, 11, 9, 0.86)',
  glassBg: 'rgba(27, 22, 18, 0.85)',
  glassBgStrong: 'rgba(34, 28, 22, 0.95)',
  glassBorder: 'rgba(255, 226, 184, 0.095)',
  glassHighlight: 'rgba(255, 226, 184, 0.16)',
  railBg: 'rgba(25, 20, 16, 0.84)',
  backdropOverlay: 'rgba(10, 7, 4, 0.65)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 18,
  border: 'rgba(255, 226, 184, 0.08)',
  text1: '#F4EDE3',
  text2: '#BDB09F',
  text3: '#857766',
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
  orb1: 'rgba(168, 139, 255, 0.16)',
  orb2: 'rgba(110, 168, 254, 0.10)',
  orb3: 'rgba(232, 121, 180, 0.07)',
  card: 'rgba(24, 26, 44, 0.88)',
  sub: 'rgba(224, 218, 255, 0.06)',
  codeBg: 'rgba(182, 164, 255, 0.058)',
  codeText: '#CFC6FF',
  codeBlockBg: 'rgba(10, 11, 22, 0.86)',
  codeBlockText: '#DDD8F8',
  mentionBg: 'rgba(168, 139, 255, 0.13)',
  mentionText: '#D2C5FF',
  termBg: 'rgba(14, 16, 30, 0.82)',
  termRawBg: 'rgba(9, 10, 20, 0.93)',
  termText: '#CFD2EE',
  diffBg: 'rgba(11, 12, 24, 0.86)',
  glassBg: 'rgba(22, 24, 42, 0.85)',
  glassBgStrong: 'rgba(28, 30, 52, 0.94)',
  glassBorder: 'rgba(202, 192, 255, 0.11)',
  glassHighlight: 'rgba(202, 192, 255, 0.18)',
  railBg: 'rgba(20, 22, 39, 0.82)',
  backdropOverlay: 'rgba(6, 7, 18, 0.64)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 18,
  border: 'rgba(202, 192, 255, 0.09)',
  text1: '#EEEBFF',
  text2: '#B1B0D0',
  text3: '#76769B',
  accent: '#A88BFF',
  accent2: '#8766F2',
  accentFg: '#FFFFFF',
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
  bg: '#0D0E10',
  bgGradient: ['#141518', '#0D0E10', '#111214'],
  orb1: 'rgba(214, 220, 230, 0.08)',
  orb2: 'rgba(160, 166, 178, 0.06)',
  orb3: 'rgba(120, 126, 136, 0.04)',
  card: 'rgba(24, 25, 29, 0.90)',
  sub: 'rgba(255, 255, 255, 0.055)',
  codeBg: 'rgba(255, 255, 255, 0.048)',
  codeText: '#D7DCE4',
  codeBlockBg: 'rgba(10, 11, 13, 0.88)',
  codeBlockText: '#DFE2E7',
  mentionBg: 'rgba(255, 255, 255, 0.09)',
  mentionText: '#D5D9E0',
  termBg: 'rgba(15, 16, 19, 0.84)',
  termRawBg: 'rgba(10, 11, 13, 0.94)',
  termText: '#D3D7DD',
  diffBg: 'rgba(12, 13, 15, 0.88)',
  glassBg: 'rgba(23, 24, 28, 0.86)',
  glassBgStrong: 'rgba(29, 31, 36, 0.95)',
  glassBorder: 'rgba(255, 255, 255, 0.09)',
  glassHighlight: 'rgba(255, 255, 255, 0.16)',
  railBg: 'rgba(22, 23, 27, 0.84)',
  backdropOverlay: 'rgba(0, 0, 0, 0.66)',
  shadowColor: '#000000',
  blurTint: 'dark',
  blurIntensity: 18,
  border: 'rgba(255, 255, 255, 0.08)',
  text1: '#F1F3F6',
  text2: '#A8ADB8',
  text3: '#727782',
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
  bg: '#F4F6FA',
  bgGradient: ['#F8FAFF', '#F2F5FB', '#F6F9FE'],
  orb1: 'rgba(74, 114, 232, 0.11)',
  orb2: 'rgba(129, 140, 248, 0.08)',
  orb3: 'rgba(56, 189, 248, 0.07)',
  card: 'rgba(255, 255, 255, 0.94)',
  sub: 'rgba(15, 23, 42, 0.045)',
  codeBg: 'rgba(37, 99, 235, 0.048)',
  codeText: '#2A4A8A',
  codeBlockBg: 'rgba(15, 23, 42, 0.045)',
  codeBlockText: '#1E293B',
  mentionBg: 'rgba(71, 85, 105, 0.09)',
  mentionText: '#334155',
  termBg: 'rgba(248, 250, 252, 0.92)',
  termRawBg: '#111622',
  termText: '#D2DCEB',
  diffBg: 'rgba(15, 23, 42, 0.04)',
  glassBg: 'rgba(255, 255, 255, 0.88)',
  glassBgStrong: 'rgba(255, 255, 255, 0.96)',
  glassBorder: 'rgba(15, 23, 42, 0.08)',
  glassHighlight: 'rgba(255, 255, 255, 0.95)',
  railBg: 'rgba(255, 255, 255, 0.86)',
  backdropOverlay: 'rgba(15, 23, 42, 0.42)',
  shadowColor: '#476499',
  blurTint: 'light',
  blurIntensity: 24,
  border: 'rgba(15, 23, 42, 0.08)',
  text1: '#111827',
  text2: '#425066',
  text3: '#74829A',
  accent: '#4A72E8',
  accent2: '#3B61D6',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(74, 114, 232, 0.10)',
  accentBorder: 'rgba(74, 114, 232, 0.24)',
  accentGlow: 'rgba(74, 114, 232, 0.20)',
  ok: '#1F9D6B',
  okSoft: 'rgba(31, 157, 107, 0.10)',
  okBorder: 'rgba(31, 157, 107, 0.22)',
  warn: '#C88518',
  warnSoft: 'rgba(200, 133, 24, 0.10)',
  warnBorder: 'rgba(200, 133, 24, 0.22)',
  err: '#D24960',
  errSoft: 'rgba(210, 73, 96, 0.10)',
  errBorder: 'rgba(210, 73, 96, 0.22)',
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
  bg: '#F6F1E7',
  bgGradient: ['#FAF6EE', '#F4EEE2', '#F7F2E8'],
  orb1: 'rgba(180, 105, 62, 0.11)',
  orb2: 'rgba(217, 159, 98, 0.09)',
  orb3: 'rgba(166, 130, 96, 0.07)',
  card: 'rgba(253, 250, 244, 0.94)',
  sub: 'rgba(68, 49, 32, 0.055)',
  codeBg: 'rgba(146, 92, 42, 0.055)',
  codeText: '#6F441E',
  codeBlockBg: 'rgba(68, 49, 32, 0.05)',
  codeBlockText: '#3A2B1F',
  mentionBg: 'rgba(180, 105, 62, 0.10)',
  mentionText: '#7C4B2C',
  termBg: 'rgba(251, 247, 240, 0.94)',
  termRawBg: '#1C1713',
  termText: '#E8DEC8',
  diffBg: 'rgba(68, 49, 32, 0.045)',
  glassBg: 'rgba(253, 250, 244, 0.88)',
  glassBgStrong: 'rgba(255, 252, 247, 0.96)',
  glassBorder: 'rgba(92, 69, 46, 0.11)',
  glassHighlight: 'rgba(255, 253, 248, 0.96)',
  railBg: 'rgba(252, 248, 240, 0.88)',
  backdropOverlay: 'rgba(38, 28, 18, 0.44)',
  shadowColor: '#7C6248',
  blurTint: 'light',
  blurIntensity: 22,
  border: 'rgba(92, 69, 46, 0.10)',
  text1: '#2B2118',
  text2: '#5B4B3C',
  text3: '#8B7B6B',
  accent: '#B4693E',
  accent2: '#98532C',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(180, 105, 62, 0.11)',
  accentBorder: 'rgba(180, 105, 62, 0.25)',
  accentGlow: 'rgba(180, 105, 62, 0.20)',
  ok: '#2E8B63',
  okSoft: 'rgba(46, 139, 99, 0.11)',
  okBorder: 'rgba(46, 139, 99, 0.24)',
  warn: '#B9781A',
  warnSoft: 'rgba(185, 120, 26, 0.11)',
  warnBorder: 'rgba(185, 120, 26, 0.24)',
  err: '#C44B58',
  errSoft: 'rgba(196, 75, 88, 0.10)',
  errBorder: 'rgba(196, 75, 88, 0.24)',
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
  bg: '#EFF5F2',
  bgGradient: ['#F4FAF7', '#ECF3EF', '#F1F7F4'],
  orb1: 'rgba(35, 133, 109, 0.11)',
  orb2: 'rgba(56, 168, 148, 0.08)',
  orb3: 'rgba(110, 194, 174, 0.07)',
  card: 'rgba(249, 253, 251, 0.94)',
  sub: 'rgba(18, 56, 46, 0.05)',
  codeBg: 'rgba(22, 118, 92, 0.052)',
  codeText: '#195848',
  codeBlockBg: 'rgba(18, 56, 46, 0.045)',
  codeBlockText: '#193B32',
  mentionBg: 'rgba(35, 133, 109, 0.10)',
  mentionText: '#1E6453',
  termBg: 'rgba(245, 250, 248, 0.94)',
  termRawBg: '#0E1A17',
  termText: '#CCE3DA',
  diffBg: 'rgba(18, 56, 46, 0.04)',
  glassBg: 'rgba(249, 253, 251, 0.88)',
  glassBgStrong: 'rgba(252, 255, 253, 0.96)',
  glassBorder: 'rgba(24, 72, 58, 0.095)',
  glassHighlight: 'rgba(255, 255, 255, 0.96)',
  railBg: 'rgba(248, 252, 250, 0.88)',
  backdropOverlay: 'rgba(12, 34, 28, 0.44)',
  shadowColor: '#3B6E60',
  blurTint: 'light',
  blurIntensity: 24,
  border: 'rgba(24, 72, 58, 0.09)',
  text1: '#122620',
  text2: '#3D5C53',
  text3: '#6B887E',
  accent: '#23856D',
  accent2: '#1A6E59',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(35, 133, 109, 0.11)',
  accentBorder: 'rgba(35, 133, 109, 0.25)',
  accentGlow: 'rgba(35, 133, 109, 0.20)',
  ok: '#1F9465',
  okSoft: 'rgba(31, 148, 101, 0.11)',
  okBorder: 'rgba(31, 148, 101, 0.23)',
  warn: '#BD811A',
  warnSoft: 'rgba(189, 129, 26, 0.10)',
  warnBorder: 'rgba(189, 129, 26, 0.23)',
  err: '#CA4A5C',
  errSoft: 'rgba(202, 74, 92, 0.10)',
  errBorder: 'rgba(202, 74, 92, 0.23)',
  mermaid: {
    bg: '#F8FCFA',
    fg: '#122620',
    nodeBg: '#E9F3EE',
    nodeBorder: '#5CA591',
    lineColor: '#487668',
    secondaryBg: '#E1EFE8',
  },
};

export const THEMES: Record<ThemeId, ThemePalette> = {
  obsidian: DARK_THEME,
  midnight_emerald: MIDNIGHT_EMERALD,
  amber_noir: AMBER_NOIR,
  tokyo_dusk: TOKYO_DUSK,
  graphite_mono: GRAPHITE_MONO,
  frost_glass: LIGHT_THEME,
  warm_paper: WARM_PAPER,
  sage_mist: SAGE_MIST,
};

export const DARK_THEME_LIST: ThemePalette[] = [
  DARK_THEME,
  MIDNIGHT_EMERALD,
  AMBER_NOIR,
  TOKYO_DUSK,
  GRAPHITE_MONO,
];

export const LIGHT_THEME_LIST: ThemePalette[] = [
  LIGHT_THEME,
  WARM_PAPER,
  SAGE_MIST,
];

export const ALL_THEME_IDS: ThemeId[] = [
  'obsidian',
  'midnight_emerald',
  'amber_noir',
  'tokyo_dusk',
  'graphite_mono',
  'frost_glass',
  'warm_paper',
  'sage_mist',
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
