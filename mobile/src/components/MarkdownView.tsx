import React from 'react';
import {
  Linking,
  Platform,
  ScrollView,
  StyleSheet,
  Text,
  View,
  type TextStyle,
} from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { RADIUS, type ThemePalette } from '../theme';

interface MarkdownViewProps {
  theme: ThemePalette;
  content?: string | null;
  compact?: boolean;
}

type Block =
  | { type: 'heading'; level: number; text: string }
  | { type: 'code'; lang: string; code: string }
  | { type: 'quote'; lines: string[] }
  | { type: 'list'; ordered: boolean; items: Array<{ text: string; checked?: boolean; num?: string }> }
  | { type: 'table'; headers: string[]; rows: string[][] }
  | { type: 'hr' }
  | { type: 'paragraph'; text: string };

const MONO = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

function parseBlocks(raw: string): Block[] {
  const lines = raw.replace(/\r\n/g, '\n').split('\n');
  const blocks: Block[] = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    const trimmed = line.trim();

    if (!trimmed) {
      i++;
      continue;
    }

    // Fenced code block
    const fenceMatch = trimmed.match(/^```([\w.+-]*)/);
    if (fenceMatch) {
      const lang = fenceMatch[1] || '';
      const codeLines: string[] = [];
      i++;
      while (i < lines.length && !lines[i].trim().startsWith('```')) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      blocks.push({ type: 'code', lang, code: codeLines.join('\n') });
      continue;
    }

    // Horizontal rule
    if (/^(-{3,}|\*{3,}|_{3,})$/.test(trimmed)) {
      blocks.push({ type: 'hr' });
      i++;
      continue;
    }

    // Heading
    const headMatch = trimmed.match(/^(#{1,4})\s+(.+)$/);
    if (headMatch) {
      blocks.push({ type: 'heading', level: headMatch[1].length, text: headMatch[2].trim() });
      i++;
      continue;
    }

    // Blockquote
    if (trimmed.startsWith('>')) {
      const qLines: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith('>')) {
        qLines.push(lines[i].trim().replace(/^>\s?/, ''));
        i++;
      }
      blocks.push({ type: 'quote', lines: qLines });
      continue;
    }

    // Markdown table (header | separator | rows)
    if (
      trimmed.includes('|') &&
      i + 1 < lines.length &&
      /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1].trim())
    ) {
      const splitRow = (r: string) =>
        r
          .trim()
          .replace(/^\|/, '')
          .replace(/\|$/, '')
          .split('|')
          .map(c => c.trim());
      const headers = splitRow(trimmed);
      i += 2;
      const rows: string[][] = [];
      while (i < lines.length && lines[i].trim().includes('|') && lines[i].trim() !== '') {
        rows.push(splitRow(lines[i]));
        i++;
      }
      blocks.push({ type: 'table', headers, rows });
      continue;
    }

    // Unordered or checklist item
    if (/^[-*+]\s+/.test(trimmed)) {
      const items: Array<{ text: string; checked?: boolean }> = [];
      while (i < lines.length && /^[-*+]\s+/.test(lines[i].trim())) {
        const body = lines[i].trim().replace(/^[-*+]\s+/, '');
        const chk = body.match(/^\[(x|X| )\]\s+(.*)$/);
        if (chk) {
          items.push({ text: chk[2], checked: chk[1].toLowerCase() === 'x' });
        } else {
          items.push({ text: body });
        }
        i++;
      }
      blocks.push({ type: 'list', ordered: false, items });
      continue;
    }

    // Ordered list
    if (/^\d+[.)]\s+/.test(trimmed)) {
      const items: Array<{ text: string; num?: string }> = [];
      while (i < lines.length && /^\d+[.)]\s+/.test(lines[i].trim())) {
        const m = lines[i].trim().match(/^(\d+)[.)]\s+(.*)$/);
        if (m) items.push({ num: m[1], text: m[2] });
        i++;
      }
      blocks.push({ type: 'list', ordered: true, items });
      continue;
    }

    // Paragraph (join contiguous plain lines)
    const pLines: string[] = [trimmed];
    i++;
    while (i < lines.length) {
      const next = lines[i].trim();
      if (
        !next ||
        next.startsWith('```') ||
        /^#{1,4}\s+/.test(next) ||
        next.startsWith('>') ||
        /^[-*+]\s+/.test(next) ||
        /^\d+[.)]\s+/.test(next) ||
        /^(-{3,}|\*{3,}|_{3,})$/.test(next)
      ) {
        break;
      }
      pLines.push(next);
      i++;
    }
    blocks.push({ type: 'paragraph', text: pLines.join('\n') });
  }

  return blocks;
}

/**
 * Renders inline Markdown spans: **bold**, *italic*, ~~strike~~, `code`, [label](url).
 */
function renderInline(text: string, theme: ThemePalette, baseStyle: TextStyle): React.ReactNode[] {
  const tokenRe = /(`[^`\n]+`|\*\*[^*\n]+\*\*|~~[^~\n]+~~|\[[^\]\n]+\]\([^)\s]+\)|\*[^*\n]+\*)/g;
  const nodes: React.ReactNode[] = [];
  let last = 0;
  let key = 0;
  let m: RegExpExecArray | null;

  while ((m = tokenRe.exec(text)) !== null) {
    if (m.index > last) {
      nodes.push(text.slice(last, m.index));
    }
    const tok = m[0];
    if (tok.startsWith('`') && tok.endsWith('`')) {
      nodes.push(
        <Text
          key={key++}
          style={[
            baseStyle,
            {
              fontFamily: MONO,
              fontSize: (baseStyle.fontSize || 14) - 1,
              color: theme.accent,
              backgroundColor: theme.accentSoft,
            },
          ]}
        >
          {` ${tok.slice(1, -1)} `}
        </Text>,
      );
    } else if (tok.startsWith('**') && tok.endsWith('**')) {
      nodes.push(
        <Text key={key++} style={[baseStyle, { fontWeight: '700', color: theme.text1 }]}>
          {tok.slice(2, -2)}
        </Text>,
      );
    } else if (tok.startsWith('~~') && tok.endsWith('~~')) {
      nodes.push(
        <Text
          key={key++}
          style={[baseStyle, { textDecorationLine: 'line-through', color: theme.text3 }]}
        >
          {tok.slice(2, -2)}
        </Text>,
      );
    } else if (tok.startsWith('*') && tok.endsWith('*')) {
      nodes.push(
        <Text key={key++} style={[baseStyle, { fontStyle: 'italic' }]}>
          {tok.slice(1, -1)}
        </Text>,
      );
    } else if (tok.startsWith('[')) {
      const lm = tok.match(/^\[([^\]]+)\]\(([^)]+)\)$/);
      if (lm) {
        const [, label, href] = lm;
        nodes.push(
          <Text
            key={key++}
            style={[baseStyle, { color: theme.accent, textDecorationLine: 'underline' }]}
            onPress={() => {
              if (/^https?:\/\//i.test(href)) {
                void Linking.openURL(href).catch(() => {});
              }
            }}
          >
            {label}
          </Text>,
        );
      } else {
        nodes.push(tok);
      }
    }
    last = m.index + tok.length;
  }

  if (last < text.length) {
    nodes.push(text.slice(last));
  }
  return nodes;
}

/**
 * Strips Markdown formatting tokens for clean 2-line preview snippets on list cards.
 */
export function stripMarkdownPreview(raw?: string | null): string {
  return String(raw || '')
    .replace(/```[\s\S]*?```/g, '[代码]')
    .replace(/^#{1,6}\s+/gm, '')
    .replace(/^>\s?/gm, '')
    .replace(/^[-*+]\s+\[[ xX]\]\s+/gm, '· ')
    .replace(/^[-*+]\s+/gm, '· ')
    .replace(/`([^`]+)`/g, '$1')
    .replace(/\*\*([^*]+)\*\*/g, '$1')
    .replace(/~~([^~]+)~~/g, '$1')
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/\s*\n+\s*/g, ' ')
    .trim();
}

export function MarkdownView({ theme, content, compact = false }: MarkdownViewProps) {
  const src = String(content || '').trim();
  if (!src) return null;

  const blocks = parseBlocks(src);
  const bodySize = compact ? 13 : 14;
  const bodyLH = compact ? 19.5 : 22;
  const baseText: TextStyle = { color: theme.text2, fontSize: bodySize, lineHeight: bodyLH };

  return (
    <View style={[styles.wrap, compact && { gap: 7 }]}>
      {blocks.map((b, idx) => {
        if (b.type === 'hr') {
          return <View key={idx} style={[styles.hr, { backgroundColor: theme.border }]} />;
        }

        if (b.type === 'heading') {
          const sz = b.level === 1 ? 18 : b.level === 2 ? 16 : b.level === 3 ? 14.5 : 13.5;
          return (
            <Text
              key={idx}
              style={[
                styles.heading,
                { color: theme.text1, fontSize: sz, lineHeight: sz + 7, marginTop: idx === 0 ? 0 : 4 },
              ]}
              selectable
            >
              {renderInline(b.text, theme, { color: theme.text1, fontSize: sz, fontWeight: '700' })}
            </Text>
          );
        }

        if (b.type === 'code') {
          const isDiff = b.lang.toLowerCase() === 'diff';
          return (
            <View
              key={idx}
              style={[
                styles.codeCard,
                {
                  backgroundColor: theme.mode === 'dark' ? 'rgba(6, 9, 18, 0.78)' : 'rgba(15, 23, 42, 0.06)',
                  borderColor: theme.border,
                },
              ]}
            >
              {b.lang ? (
                <View style={[styles.codeHead, { borderBottomColor: theme.border }]}>
                  <Text style={[styles.codeLang, { color: theme.text3 }]}>{b.lang}</Text>
                </View>
              ) : null}
              <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                <View style={styles.codeBody}>
                  {isDiff ? (
                    b.code.split('\n').map((ln, li) => {
                      const isAdd = ln.startsWith('+') && !ln.startsWith('+++');
                      const isDel = ln.startsWith('-') && !ln.startsWith('---');
                      const isHunk = ln.startsWith('@@');
                      return (
                        <Text
                          key={li}
                          style={[
                            styles.codeTxt,
                            {
                              color: isAdd
                                ? theme.ok
                                : isDel
                                  ? theme.err
                                  : isHunk
                                    ? theme.accent
                                    : theme.text2,
                              backgroundColor: isAdd
                                ? theme.okSoft
                                : isDel
                                  ? theme.errSoft
                                  : 'transparent',
                            },
                          ]}
                          selectable
                        >
                          {ln || ' '}
                        </Text>
                      );
                    })
                  ) : (
                    <Text
                      style={[
                        styles.codeTxt,
                        { color: theme.mode === 'dark' ? '#DCE6FA' : '#1E293B' },
                      ]}
                      selectable
                    >
                      {b.code}
                    </Text>
                  )}
                </View>
              </ScrollView>
            </View>
          );
        }

        if (b.type === 'quote') {
          return (
            <View
              key={idx}
              style={[
                styles.quoteBox,
                {
                  borderLeftColor: theme.accent,
                  backgroundColor: theme.accentSoft,
                },
              ]}
            >
              <Text style={[baseText, { color: theme.text1 }]} selectable>
                {renderInline(b.lines.join('\n'), theme, { ...baseText, color: theme.text1 })}
              </Text>
            </View>
          );
        }

        if (b.type === 'list') {
          return (
            <View key={idx} style={styles.listBox}>
              {b.items.map((it, li) => (
                <View key={li} style={styles.listRow}>
                  {typeof it.checked === 'boolean' ? (
                    <Ionicons
                      name={it.checked ? 'checkbox' : 'square-outline'}
                      size={15}
                      color={it.checked ? theme.ok : theme.text3}
                      style={{ marginTop: 3 }}
                    />
                  ) : b.ordered ? (
                    <Text style={[styles.listNum, { color: theme.accent }]}>{it.num}.</Text>
                  ) : (
                    <View style={[styles.bulletDot, { backgroundColor: theme.accent }]} />
                  )}
                  <Text
                    style={[
                      baseText,
                      styles.listTxt,
                      it.checked && { color: theme.text1 },
                    ]}
                    selectable
                  >
                    {renderInline(it.text, theme, baseText)}
                  </Text>
                </View>
              ))}
            </View>
          );
        }

        if (b.type === 'table') {
          return (
            <ScrollView
              key={idx}
              horizontal
              showsHorizontalScrollIndicator={false}
              style={[styles.tableScroll, { borderColor: theme.border }]}
            >
              <View>
                <View style={[styles.tableRow, { backgroundColor: theme.sub }]}>
                  {b.headers.map((h, hi) => (
                    <Text key={hi} style={[styles.tableCell, styles.tableHeadTxt, { color: theme.text1, borderColor: theme.border }]}>
                      {h}
                    </Text>
                  ))}
                </View>
                {b.rows.map((r, ri) => (
                  <View key={ri} style={[styles.tableRow, { borderTopColor: theme.border, borderTopWidth: StyleSheet.hairlineWidth }]}>
                    {b.headers.map((_, ci) => (
                      <Text key={ci} style={[styles.tableCell, { color: theme.text2, borderColor: theme.border }]}>
                        {r[ci] || ''}
                      </Text>
                    ))}
                  </View>
                ))}
              </View>
            </ScrollView>
          );
        }

        return (
          <Text key={idx} style={baseText} selectable>
            {renderInline(b.text, theme, baseText)}
          </Text>
        );
      })}
    </View>
  );
}

const styles = StyleSheet.create({
  wrap: { gap: 9 },
  hr: { height: StyleSheet.hairlineWidth, marginVertical: 4 },
  heading: { fontWeight: '700', letterSpacing: -0.25 },
  codeCard: {
    borderRadius: RADIUS.md,
    borderWidth: 1,
    overflow: 'hidden',
  },
  codeHead: {
    paddingHorizontal: 12,
    paddingVertical: 5,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  codeLang: {
    fontSize: 11,
    fontWeight: '600',
    fontFamily: MONO,
    textTransform: 'lowercase',
  },
  codeBody: { padding: 12 },
  codeTxt: {
    fontFamily: MONO,
    fontSize: 12,
    lineHeight: 18,
  },
  quoteBox: {
    borderLeftWidth: 3,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 12,
    paddingVertical: 9,
  },
  listBox: { gap: 6 },
  listRow: { flexDirection: 'row', alignItems: 'flex-start', gap: 9 },
  bulletDot: { width: 5.5, height: 5.5, borderRadius: 3, marginTop: 8.5 },
  listNum: { fontSize: 13, fontWeight: '700', minWidth: 18, marginTop: 1, fontVariant: ['tabular-nums'] },
  listTxt: { flex: 1 },
  tableScroll: { borderRadius: RADIUS.md, borderWidth: 1 },
  tableRow: { flexDirection: 'row' },
  tableCell: {
    minWidth: 96,
    maxWidth: 220,
    paddingHorizontal: 10,
    paddingVertical: 7,
    fontSize: 12.5,
    lineHeight: 18,
  },
  tableHeadTxt: { fontWeight: '700' },
});
