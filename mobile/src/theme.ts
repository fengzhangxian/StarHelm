export interface ThemePalette {
  mode: 'dark' | 'light';
  bg: string;
  bgGradient: [string, string, string];
  orb1: string;
  orb2: string;
  orb3: string;
  card: string;
  sub: string;
  glassBg: string;
  glassBgStrong: string;
  glassBorder: string;
  glassHighlight: string;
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
  accentGlow: string;
  ok: string;
  okSoft: string;
  warn: string;
  warnSoft: string;
  err: string;
  errSoft: string;
}

export const DARK_THEME: ThemePalette = {
  mode: 'dark',
  bg: '#05070D',
  bgGradient: ['#070B16', '#05070D', '#070B16'],
  orb1: 'rgba(48, 102, 255, 0.18)',
  orb2: 'rgba(84, 92, 240, 0.12)',
  orb3: 'rgba(20, 168, 228, 0.10)',
  card: 'rgba(14, 19, 32, 0.86)',
  sub: 'rgba(255, 255, 255, 0.06)',
  glassBg: 'rgba(13, 18, 30, 0.78)',
  glassBgStrong: 'rgba(15, 21, 35, 0.90)',
  glassBorder: 'rgba(255, 255, 255, 0.13)',
  glassHighlight: 'rgba(255, 255, 255, 0.30)',
  blurTint: 'dark',
  blurIntensity: 18,
  border: 'rgba(255, 255, 255, 0.10)',
  text1: '#FFFFFF',
  text2: '#B4C2DC',
  text3: '#7786A3',
  accent: '#4676FF',
  accent2: '#2B56E8',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(70, 118, 255, 0.18)',
  accentGlow: 'rgba(70, 118, 255, 0.32)',
  ok: '#34D399',
  okSoft: 'rgba(16, 185, 129, 0.16)',
  warn: '#FBBF24',
  warnSoft: 'rgba(245, 158, 11, 0.16)',
  err: '#FB7185',
  errSoft: 'rgba(244, 63, 94, 0.16)',
};

export const LIGHT_THEME: ThemePalette = {
  mode: 'light',
  bg: '#F4F7FC',
  bgGradient: ['#F7F9FE', '#F1F5FC', '#F6F9FE'],
  orb1: 'rgba(59, 130, 246, 0.12)',
  orb2: 'rgba(129, 140, 248, 0.10)',
  orb3: 'rgba(56, 189, 248, 0.09)',
  card: 'rgba(255, 255, 255, 0.92)',
  sub: 'rgba(15, 23, 42, 0.045)',
  glassBg: 'rgba(255, 255, 255, 0.86)',
  glassBgStrong: 'rgba(255, 255, 255, 0.95)',
  glassBorder: 'rgba(15, 23, 42, 0.08)',
  glassHighlight: 'rgba(255, 255, 255, 1)',
  blurTint: 'light',
  blurIntensity: 24,
  border: 'rgba(15, 23, 42, 0.08)',
  text1: '#0B1220',
  text2: '#3B4860',
  text3: '#71809A',
  accent: '#2563EB',
  accent2: '#1D4ED8',
  accentFg: '#FFFFFF',
  accentSoft: 'rgba(37, 99, 235, 0.10)',
  accentGlow: 'rgba(37, 99, 235, 0.22)',
  ok: '#059669',
  okSoft: 'rgba(5, 150, 105, 0.12)',
  warn: '#D97706',
  warnSoft: 'rgba(217, 119, 6, 0.12)',
  err: '#E11D48',
  errSoft: 'rgba(225, 29, 72, 0.11)',
};

export const RADIUS = {
  sm: 12,
  md: 16,
  lg: 22,
  xl: 28,
  pill: 999,
};
