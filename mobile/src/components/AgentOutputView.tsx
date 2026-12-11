import React, { useState } from 'react';
import { Platform, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { MarkdownView } from './MarkdownView';
import { RADIUS, type ThemePalette } from '../theme';
import type { TaskStep } from '../types';

const MONO = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

/**
 * Strips ANSI escape sequences (colors, cursor movement, OSC titles) from raw agent terminal output
 * so mobile screens render clean, comfortable typography instead of escape noise.
 */
export function stripAnsi(raw: string): string {
  return String(raw || '')
    .replace(/\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)/g, '')
    .replace(/\u001b\[[0-9;?]*[ -/]*[@-~]/g, '')
    .replace(/\u001b[@-Z\\-_]/g, '')
    .replace(/\r\n/g, '\n')
    .replace(/\r/g, '\n');
}

function stepMeta(kindRaw: string): {
  label: string;
  icon: keyof typeof Ionicons.glyphMap;
  tone: 'accent' | 'ok' | 'warn' | 'err' | 'muted';
} {
  const k = (kindRaw || '').toLowerCase();
  if (k.includes('err') || k.includes('fail')) {
    return { label: '异常', icon: 'alert-circle-outline', tone: 'err' };
  }
  if (k.includes('diff') || k.includes('edit') || k.includes('file') || k.includes('write')) {
    return { label: '改动', icon: 'code-slash-outline', tone: 'ok' };
  }
  if (k.includes('cmd') || k.includes('shell') || k.includes('exec') || k.includes('bash') || k.includes('run')) {
    return { label: '命令', icon: 'terminal-outline', tone: 'warn' };
  }
  if (k.includes('think') || k.includes('plan')) {
    return { label: '思考', icon: 'sparkles-outline', tone: 'muted' };
  }
  if (k.includes('tool') || k.includes('search') || k.includes('read')) {
    return { label: '工具', icon: 'construct-outline', tone: 'accent' };
  }
  if (k.includes('user')) {
    return { label: '指令', icon: 'person-outline', tone: 'accent' };
  }
  if (k.includes('assistant') || k.includes('reply') || k.includes('msg') || k.includes('summary') || k.includes('done')) {
    return { label: '输出', icon: 'chatbubble-ellipses-outline', tone: 'accent' };
  }
  return { label: kindRaw || '进度', icon: 'ellipse-outline', tone: 'muted' };
}

/**
 * Color-coded unified Diff renderer with clean file headers and line highlights.
 */
export function DiffCodeView({
  theme,
  diff,
  maxLines = 220,
}: {
  theme: ThemePalette;
  diff: string;
  maxLines?: number;
}) {
  const [expanded, setExpanded] = useState(false);
  const lines = stripAnsi(diff).split('\n');
  const truncated = !expanded && lines.length > maxLines;
  const shown = truncated ? lines.slice(0, maxLines) : lines;

  return (
    <View
      style={[
        styles.diffWrap,
        {
          backgroundColor: theme.mode === 'dark' ? 'rgba(6, 9, 18, 0.78)' : 'rgba(15, 23, 42, 0.045)',
          borderColor: theme.border,
        },
      ]}
    >
      <ScrollView horizontal showsHorizontalScrollIndicator={false}>
        <View style={styles.diffInner}>
          {shown.map((ln, idx) => {
            const isFile = ln.startsWith('=== FILE:') || ln.startsWith('diff --git') || ln.startsWith('+++ ') || ln.startsWith('--- ');
            const isHunk = ln.startsWith('@@');
            const isAdd = !isFile && (ln.startsWith('+') || /^L\d+:\s*\+/.test(ln));
            const isDel = !isFile && (ln.startsWith('-') || /^L\d+:\s*-/.test(ln));

            return (
              <Text
                key={idx}
                style={[
                  styles.diffLine,
                  {
                    color: isFile
                      ? theme.text1
                      : isHunk
                        ? theme.accent
                        : isAdd
                          ? theme.ok
                          : isDel
                            ? theme.err
                            : theme.text2,
                    fontWeight: isFile ? '700' : '400',
                    backgroundColor: isFile
                      ? theme.sub
                      : isAdd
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
          })}
        </View>
      </ScrollView>
      {truncated && (
        <Pressable
          style={[styles.moreBar, { borderTopColor: theme.border }]}
          onPress={() => setExpanded(true)}
        >
          <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
            展开剩余 {lines.length - maxLines} 行
          </Text>
        </Pressable>
      )}
    </View>
  );
}

/**
 * Rich Agent Step Timeline: renders AI messages in Markdown, diffs with syntax coloring,
 * and collapsible raw details for a comfortable mobile reading experience.
 */
export function AgentStepTimeline({
  theme,
  steps,
}: {
  theme: ThemePalette;
  steps: TaskStep[];
}) {
  const [openRaw, setOpenRaw] = useState<Record<number, boolean>>({});

  if (!steps || steps.length === 0) {
    return <Text style={{ color: theme.text3, fontSize: 13 }}>暂无进度记录</Text>;
  }

  const toneColor = (tone: 'accent' | 'ok' | 'warn' | 'err' | 'muted') => {
    switch (tone) {
      case 'ok':
        return { fg: theme.ok, bg: theme.okSoft };
      case 'warn':
        return { fg: theme.warn, bg: theme.warnSoft };
      case 'err':
        return { fg: theme.err, bg: theme.errSoft };
      case 'accent':
        return { fg: theme.accent, bg: theme.accentSoft };
      default:
        return { fg: theme.text2, bg: theme.sub };
    }
  };

  return (
    <View style={styles.timeline}>
      {steps.slice(-40).map((st, idx) => {
        const meta = stepMeta(st.kind);
        const c = toneColor(meta.tone);
        const cleanRaw = st.raw ? stripAnsi(st.raw).trim() : '';
        const hasLongRaw = cleanRaw.length > 0 && cleanRaw !== (st.title || '').trim();
        const isRawOpen = Boolean(openRaw[idx]);

        return (
          <View
            key={st.id || idx}
            style={[styles.stepItem, idx > 0 && { borderTopColor: theme.border, borderTopWidth: StyleSheet.hairlineWidth }]}
          >
            <View style={styles.stepHead}>
              <View style={[styles.stepPill, { backgroundColor: c.bg }]}>
                <Ionicons name={meta.icon} size={12} color={c.fg} />
                <Text style={{ color: c.fg, fontSize: 11, fontWeight: '700' }}>{meta.label}</Text>
              </View>
              {st.ts ? (
                <Text style={[styles.stepTs, { color: theme.text3 }]}>{st.ts}</Text>
              ) : null}
              {hasLongRaw && (
                <Pressable
                  style={{ marginLeft: 'auto' }}
                  onPress={() => setOpenRaw(prev => ({ ...prev, [idx]: !prev[idx] }))}
                  hitSlop={8}
                >
                  <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                    {isRawOpen ? '收起详情' : '查看输出'}
                  </Text>
                </Pressable>
              )}
            </View>

            {st.title ? <MarkdownView theme={theme} content={st.title} compact /> : null}

            {st.diff ? <DiffCodeView theme={theme} diff={st.diff} maxLines={80} /> : null}

            {hasLongRaw && isRawOpen && (
              <View style={[styles.rawWell, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <MarkdownView theme={theme} content={cleanRaw} compact />
              </View>
            )}
          </View>
        );
      })}
    </View>
  );
}

/**
 * Clean, ANSI-stripped Agent Terminal Output view with comfortable line spacing and subtle section styling.
 */
export function AgentTerminalView({
  theme,
  text,
  loading,
}: {
  theme: ThemePalette;
  text: string;
  loading: boolean;
}) {
  const clean = stripAnsi(text).trim();
  if (loading) {
    return (
      <View style={[styles.termWrap, { backgroundColor: 'rgba(6, 9, 18, 0.78)', borderColor: theme.border }]}>
        <Text style={[styles.termHint, { color: theme.text3 }]}>正在加载实时输出…</Text>
      </View>
    );
  }
  if (!clean) {
    return (
      <View style={[styles.termWrap, { backgroundColor: 'rgba(6, 9, 18, 0.78)', borderColor: theme.border }]}>
        <Text style={[styles.termHint, { color: theme.text3 }]}>暂无终端输出</Text>
      </View>
    );
  }

  const lines = clean.split('\n').slice(-180);
  return (
    <View style={[styles.termWrap, { backgroundColor: 'rgba(6, 9, 18, 0.82)', borderColor: theme.border }]}>
      <ScrollView horizontal showsHorizontalScrollIndicator={false}>
        <View style={styles.termInner}>
          {lines.map((ln, idx) => {
            const isErr = /\b(error|failed|panic|exception|fatal)\b/i.test(ln);
            const isOk = /(^|\s)(PASS|✓|✔|SUCCESS|OK)\b/.test(ln);
            const isPrompt = /^[•●▸>$#]\s/.test(ln.trim());
            return (
              <Text
                key={idx}
                style={[
                  styles.termLine,
                  {
                    color: isErr
                      ? '#FDA4AF'
                      : isOk
                        ? '#6EE7B7'
                        : isPrompt
                          ? '#93C5FD'
                          : '#D8E2F3',
                    fontWeight: isPrompt ? '600' : '400',
                  },
                ]}
                selectable
              >
                {ln || ' '}
              </Text>
            );
          })}
        </View>
      </ScrollView>
    </View>
  );
}

const styles = StyleSheet.create({
  timeline: { gap: 2 },
  stepItem: { paddingVertical: 10, gap: 7 },
  stepHead: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  stepPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  stepTs: { fontSize: 11, fontVariant: ['tabular-nums'] },
  rawWell: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 11,
    marginTop: 2,
  },
  diffWrap: {
    borderRadius: RADIUS.md,
    borderWidth: 1,
    overflow: 'hidden',
  },
  diffInner: { paddingVertical: 8 },
  diffLine: {
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 18,
    paddingHorizontal: 10,
  },
  moreBar: {
    alignItems: 'center',
    paddingVertical: 9,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  termWrap: {
    borderRadius: RADIUS.md,
    borderWidth: 1,
    overflow: 'hidden',
  },
  termInner: { padding: 12 },
  termHint: { padding: 14, fontSize: 12.5 },
  termLine: {
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 18.5,
  },
});
