import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  ALL_THEME_IDS,
  DARK_THEME_LIST,
  LIGHT_THEME_LIST,
  THEMES,
  isValidThemePreference,
  resolveTheme,
} from '../src/theme.ts';
import type { ThemeId } from '../src/types.ts';

function parseHexRgb(hex: string): [number, number, number] {
  const clean = hex.replace('#', '').trim();
  assert.equal(clean.length, 6, `expected 6-digit hex color, got ${hex}`);
  return [
    parseInt(clean.slice(0, 2), 16),
    parseInt(clean.slice(2, 4), 16),
    parseInt(clean.slice(4, 6), 16),
  ];
}

function relativeLuminance(hex: string): number {
  const [r, g, b] = parseHexRgb(hex).map(v => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrastRatio(hexA: string, hexB: string): number {
  const l1 = relativeLuminance(hexA);
  const l2 = relativeLuminance(hexB);
  const hi = Math.max(l1, l2);
  const lo = Math.min(l1, l2);
  return (hi + 0.05) / (lo + 0.05);
}

function parseRgbaAlpha(rgba: string): number {
  const m = rgba.match(/^rgba\(\s*\d+\s*,\s*\d+\s*,\s*\d+\s*,\s*([0-9.]+)\s*\)$/i);
  assert.ok(m, `expected rgba() string, got ${rgba}`);
  return Number(m[1]);
}

const NEW_DARK_IDS: ThemeId[] = [
  'morandi_mist',
  'cedar_ash',
  'warm_taupe',
  'smoky_lavender',
  'ink_pewter',
  'clay_umber',
  'olive_slate',
  'deep_fjord',
];

const NEW_LIGHT_IDS: ThemeId[] = [
  'oat_linen',
  'mist_celadon',
  'cloud_slate',
  'ash_rose',
  'stone_alabaster',
  'wisteria_fog',
  'reed_sage',
  'parchment_clay',
];

const LEGACY_IDS: ThemeId[] = [
  'obsidian',
  'midnight_emerald',
  'amber_noir',
  'tokyo_dusk',
  'graphite_mono',
  'frost_glass',
  'warm_paper',
  'sage_mist',
];

describe('Mobile 24-theme curated library', () => {
  it('registers 24 themes (13 dark, 11 light, 21 low-saturation) with defaults first', () => {
    assert.equal(ALL_THEME_IDS.length, 24);
    assert.equal(Object.keys(THEMES).length, 24);
    assert.equal(DARK_THEME_LIST.length, 13);
    assert.equal(LIGHT_THEME_LIST.length, 11);

    assert.equal(DARK_THEME_LIST[0].id, 'obsidian');
    assert.equal(LIGHT_THEME_LIST[0].id, 'frost_glass');

    const mutedThemes = Object.values(THEMES).filter(t => t.muted);
    assert.equal(mutedThemes.length, 21);

    for (const id of [...LEGACY_IDS, ...NEW_DARK_IDS, ...NEW_LIGHT_IDS]) {
      assert.equal(isValidThemePreference(id), true, `expected ${id} valid`);
      assert.equal(resolveTheme(id, 'dark').id, id);
    }
    assert.equal(resolveTheme('system', 'dark').id, 'obsidian');
    assert.equal(resolveTheme('system', 'light').id, 'frost_glass');
    assert.equal(resolveTheme('dark', 'light').id, 'obsidian');
    assert.equal(resolveTheme('light', 'dark').id, 'frost_glass');
    assert.equal(isValidThemePreference('nonexistent_theme'), false);
  });

  it('meets WCAG AA contrast and refined glass border specs across all 16 new Morandi themes', () => {
    for (const id of [...NEW_DARK_IDS, ...NEW_LIGHT_IDS]) {
      const t = THEMES[id];
      assert.equal(t.muted, true, `${id} should be marked muted`);

      const cText1 = contrastRatio(t.text1, t.bg);
      const cText2 = contrastRatio(t.text2, t.bg);
      const cText3 = contrastRatio(t.text3, t.bg);
      const cAccent = contrastRatio(t.accentFg, t.accent);

      assert.ok(cText1 >= 12.0, `${id} text1 contrast ${cText1.toFixed(2)} < 12`);
      assert.ok(cText2 >= 6.5, `${id} text2 contrast ${cText2.toFixed(2)} < 6.5`);
      assert.ok(cText3 >= 4.5, `${id} text3 contrast ${cText3.toFixed(2)} < 4.5`);
      assert.ok(cAccent >= 4.5, `${id} accentFg/accent contrast ${cAccent.toFixed(2)} < 4.5`);

      const gbAlpha = parseRgbaAlpha(t.glassBorder);
      const bAlpha = parseRgbaAlpha(t.border);
      if (t.mode === 'dark') {
        assert.ok(gbAlpha >= 0.08 && gbAlpha <= 0.095, `${id} dark glassBorder alpha ${gbAlpha}`);
        assert.ok(bAlpha >= 0.05 && bAlpha <= 0.06, `${id} dark border alpha ${bAlpha}`);
        assert.equal(t.accentFg, '#0E1117', `${id} dark accentFg should be dark ink`);
      } else {
        assert.ok(gbAlpha >= 0.14 && gbAlpha <= 0.16, `${id} light glassBorder alpha ${gbAlpha}`);
        assert.ok(bAlpha >= 0.11 && bAlpha <= 0.13, `${id} light border alpha ${bAlpha}`);
        assert.equal(t.accentFg, '#FFFFFF', `${id} light accentFg should be white`);
        assert.ok(contrastRatio(t.ok, t.bg) >= 4.5, `${id} light ok contrast < 4.5`);
        assert.ok(contrastRatio(t.warn, t.bg) >= 4.5, `${id} light warn contrast < 4.5`);
      }
    }
  });
});
