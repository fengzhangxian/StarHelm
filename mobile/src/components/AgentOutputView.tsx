import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { Platform, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassSpinner } from './LiquidGlass';
import { InlineMarkdownText, MarkdownView } from './MarkdownView';
import {
  segmentTerminalOutput,
  type TerminalChecklistItem,
  type TerminalSegment,
} from '../utils/markdownParser';
import {
  buildAgentConversationGroups,
  classifyStep,
  hasBlockMarkdown,
  stripAnsiLite,
  type CleanedStep,
  type ConversationItem,
} from '../utils/agentSteps';
import {
  getSyntaxTokenColor,
  parseAndHighlightDiff,
  type ParsedDiffLine,
  type SyntaxSpan,
} from '../utils/syntaxHighlight';
import { useTaskScreen } from '../utils/liveStreamStore';
import { RADIUS, type ThemePalette } from '../theme';
import type { TaskStep } from '../types';

const MONO = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

export function stripAnsi(raw: string): string {
  return stripAnsiLite(raw);
}

export const TERMINAL_PARSE_MAX_CHARS = 32768;

/**
 * Slices large terminal snapshots to at most the trailing `maxChars` characters,
 * aligned forward to the next newline boundary so ANSI/Markdown parsing never starts
 * mid-line or exceeds the 32 KB parser LRU cache cap.
 */
export function sliceTerminalTailForParse(
  text: string,
  maxChars = TERMINAL_PARSE_MAX_CHARS,
): string {
  if (!text || maxChars <= 0) return '';
  if (text.length <= maxChars) return text;
  const start = text.length - maxChars;
  if (start > 0 && text.charCodeAt(start - 1) === 10) {
    return text.slice(start);
  }
  const nextNl = text.indexOf('\n', start);
  if (nextNl !== -1 && nextNl + 1 < text.length) {
    return text.slice(nextNl + 1);
  }
  return text.slice(start);
}

const DIFF_PAGE_STEP = 150;
const DIFF_EXPAND_ALL_MAX_REMAINING = 300;
const LIVE_SNIPPET_TAIL_CHARS = 8192;
const ALL_STEPS_PAGE_SIZE = 40;
const CONV_INITIAL_LIMIT = 8;
const CONV_PAGE_STEP = 20;
const ACCORDION_PAGE_SIZE = 25;

export interface DiffInlineFinding {
  index: number;
  severity: string;
  title: string;
  detail?: string;
  suggestion?: string;
  included?: boolean;
  line?: number;
}

export interface DiffCodeViewProps {
  theme: ThemePalette;
  diff: string;
  maxLines?: number;
  filePath?: string;
  highlightLine?: number;
  findingsByLine?: Record<number, DiffInlineFinding[]>;
  onPressLine?: (lineNo: number, codeText: string) => void;
  onPressFinding?: (findingIndex: number) => void;
  onHighlightLineLayout?: (y: number) => void;
}

function renderDiffSyntaxSpans(
  tokens: SyntaxSpan[] | undefined,
  fallbackText: string,
  mode: 'dark' | 'light',
): React.ReactNode {
  if (!tokens || tokens.length === 0) {
    return fallbackText || ' ';
  }
  return tokens.map((sp, i) => {
    if (!sp.kind) return sp.text;
    const tokStyle = getSyntaxTokenColor(sp.kind, mode);
    return (
      <Text key={i} style={tokStyle}>
        {sp.text}
      </Text>
    );
  });
}

function formatFindingSeverity(severity: string): {
  label: string;
  tone: 'err' | 'warn' | 'accent';
} {
  const s = String(severity || '').trim().toLowerCase();
  if (s === 'blocker' || s === 'critical' || s === 'high' || s === 'error' || s === 'p0') {
    return { label: s === 'blocker' ? '阻塞' : s === 'critical' ? '严重' : '高危', tone: 'err' };
  }
  if (s === 'warn' || s === 'warning' || s === 'medium' || s === 'major' || s === 'p1') {
    return { label: '警告', tone: 'warn' };
  }
  if (s === 'suggestion' || s === 'low' || s === 'minor' || s === 'nit' || s === 'p2') {
    return { label: '建议', tone: 'accent' };
  }
  return { label: severity || '建议', tone: 'accent' };
}

/**
 * Syntax-highlighted unified Diff renderer with dual line numbers, file/hunk strips,
 * highlight jump support, interactive line gutter, and inline review finding cards.
 */
export const DiffCodeView = React.memo(function DiffCodeView({
  theme,
  diff,
  maxLines = 220,
  filePath,
  highlightLine,
  findingsByLine,
  onPressLine,
  onPressFinding,
  onHighlightLineLayout,
}: DiffCodeViewProps) {
  const parsedLines = useMemo(
    () => parseAndHighlightDiff(stripAnsi(diff), filePath),
    [diff, filePath],
  );

  const computeRequiredLimit = useCallback(
    (base: number) => {
      if (!highlightLine || highlightLine <= 0) return base;
      const idx = parsedLines.findIndex(
        ln => ln.newLine === highlightLine || (ln.kind === 'del' && ln.oldLine === highlightLine),
      );
      if (idx >= 0 && idx + 20 > base) {
        return Math.min(parsedLines.length, idx + 40);
      }
      return base;
    },
    [highlightLine, parsedLines],
  );

  const [visibleLimit, setVisibleLimit] = useState(() => computeRequiredLimit(maxLines));
  useEffect(() => {
    setVisibleLimit(computeRequiredLimit(maxLines));
  }, [diff, maxLines, highlightLine, computeRequiredLimit]);

  const remaining = Math.max(0, parsedLines.length - visibleLimit);
  const truncated = remaining > 0;
  const shown = useMemo(
    () => (truncated ? parsedLines.slice(0, visibleLimit) : parsedLines),
    [truncated, parsedLines, visibleLimit],
  );
  const nextBatchSize = Math.min(DIFF_PAGE_STEP, remaining);
  const isDark = theme.mode === 'dark';

  const renderDiffRow = useCallback(
    (ln: ParsedDiffLine, idx: number) => {
      if (ln.kind === 'file') {
        return (
          <View
            key={idx}
            style={[
              styles.diffFileStrip,
              {
                backgroundColor: theme.sub,
                borderBottomColor: theme.border,
              },
            ]}
          >
            <Text style={[styles.diffFileLine, { color: theme.text1 }]} selectable>
              {ln.raw || ' '}
            </Text>
          </View>
        );
      }

      if (ln.kind === 'hunk') {
        return (
          <View
            key={idx}
            style={[
              styles.diffHunkStrip,
              {
                backgroundColor: theme.accentSoft,
              },
            ]}
          >
            <Text style={[styles.diffHunkLine, { color: theme.accent }]} selectable>
              {ln.raw || ' '}
            </Text>
          </View>
        );
      }

      const isAdd = ln.kind === 'add';
      const isDel = ln.kind === 'del';
      const isHighlighted = Boolean(highlightLine && ln.newLine === highlightLine);
      const rowBg = isHighlighted
        ? isDark
          ? 'rgba(245, 158, 11, 0.22)'
          : 'rgba(245, 158, 11, 0.16)'
        : isAdd
          ? isDark
            ? 'rgba(34, 197, 94, 0.11)'
            : 'rgba(22, 163, 74, 0.10)'
          : isDel
            ? isDark
              ? 'rgba(239, 68, 68, 0.11)'
              : 'rgba(220, 38, 38, 0.09)'
            : 'transparent';

      const gutterNum = isDel ? ln.oldLine : (ln.newLine ?? ln.oldLine);
      const gutterStr = typeof gutterNum === 'number' && gutterNum > 0 ? String(gutterNum) : '';
      const canCommentLine = Boolean(onPressLine && typeof ln.newLine === 'number' && ln.newLine > 0);
      const signColor = isAdd ? theme.ok : isDel ? theme.err : theme.text3;
      const lineFindings =
        findingsByLine && typeof ln.newLine === 'number' && ln.newLine > 0
          ? findingsByLine[ln.newLine]
          : undefined;

      return (
        <View
          key={idx}
          onLayout={
            isHighlighted && onHighlightLineLayout
              ? e => onHighlightLineLayout(e.nativeEvent.layout.y)
              : undefined
          }
        >
          <View
            style={[
              styles.diffCodeRow,
              { backgroundColor: rowBg },
              isHighlighted && {
                borderLeftWidth: 2.5,
                borderLeftColor: theme.warn,
              },
            ]}
          >
            {canCommentLine ? (
              <Pressable
                accessibilityLabel={`第 ${ln.newLine} 行添加评论`}
                onPress={() => {
                  Haptics.selectionAsync().catch(() => {});
                  onPressLine?.(ln.newLine as number, ln.code);
                }}
                style={({ pressed }) => [
                  styles.diffGutter,
                  styles.diffGutterInteractive,
                  {
                    borderRightColor: theme.border,
                    backgroundColor: pressed ? theme.accentSoft : 'transparent',
                  },
                ]}
              >
                <Text style={[styles.diffGutterPlus, { color: theme.accent }]}>+</Text>
                <Text
                  style={[
                    styles.diffGutterTxt,
                    { color: isHighlighted ? theme.warn : theme.text3 },
                  ]}
                >
                  {gutterStr}
                </Text>
              </Pressable>
            ) : (
              <View
                style={[
                  styles.diffGutter,
                  onPressLine ? styles.diffGutterInteractive : null,
                  { borderRightColor: theme.border },
                ]}
              >
                {onPressLine ? (
                  <Text style={[styles.diffGutterPlus, { opacity: 0 }]} aria-hidden>
                    +
                  </Text>
                ) : null}
                <Text
                  style={[
                    styles.diffGutterTxt,
                    { color: isHighlighted ? theme.warn : theme.text3 },
                  ]}
                >
                  {gutterStr}
                </Text>
              </View>
            )}

            <Text style={[styles.diffSign, { color: signColor }]}>{ln.sign || ' '}</Text>

            <Text
              style={[
                styles.diffLine,
                { color: theme.codeBlockText },
              ]}
              selectable
            >
              {renderDiffSyntaxSpans(ln.tokens, ln.code, theme.mode)}
            </Text>
          </View>

          {lineFindings && lineFindings.length > 0 && (
            <View style={styles.diffFindingsWrap}>
              {lineFindings.map((f, fi) => {
                const sev = formatFindingSeverity(f.severity);
                const sevColor =
                  sev.tone === 'err'
                    ? theme.err
                    : sev.tone === 'warn'
                      ? theme.warn
                      : theme.accent;
                const sevBg =
                  sev.tone === 'err'
                    ? theme.errSoft
                    : sev.tone === 'warn'
                      ? theme.warnSoft
                      : theme.accentSoft;
                const sevBorder =
                  sev.tone === 'err'
                    ? theme.errBorder
                    : sev.tone === 'warn'
                      ? theme.warnBorder
                      : theme.accentBorder;
                const snippet = (f.detail || f.suggestion || '').trim();
                const isExcluded = f.included === false;
                return (
                  <Pressable
                    key={`${f.index}_${fi}`}
                    disabled={!onPressFinding}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      onPressFinding?.(f.index);
                    }}
                    style={({ pressed }) => [
                      styles.diffFindingCard,
                      {
                        backgroundColor: theme.card,
                        borderColor: sevBorder,
                        borderLeftColor: sevColor,
                        opacity: isExcluded ? 0.56 : pressed ? 0.8 : 1,
                      },
                    ]}
                  >
                    <View style={styles.diffFindingHead}>
                      <View style={[styles.diffFindingPill, { backgroundColor: sevBg }]}>
                        <Text style={[styles.diffFindingPillTxt, { color: sevColor }]}>
                          {sev.label}
                        </Text>
                      </View>
                      <Text
                        style={[styles.diffFindingTitle, { color: theme.text1 }]}
                        numberOfLines={2}
                      >
                        {f.title}
                      </Text>
                      {onPressFinding ? (
                        <Ionicons name="chevron-forward" size={13} color={theme.text3} />
                      ) : null}
                    </View>
                    {snippet ? (
                      <Text
                        style={[styles.diffFindingSnippet, { color: theme.text2 }]}
                        numberOfLines={2}
                      >
                        {snippet}
                      </Text>
                    ) : null}
                  </Pressable>
                );
              })}
            </View>
          )}
        </View>
      );
    },
    [theme, isDark, highlightLine, findingsByLine, onPressLine, onPressFinding, onHighlightLineLayout],
  );

  return (
    <View
      style={[
        styles.diffWrap,
        {
          backgroundColor: theme.diffBg,
          borderColor: theme.border,
        },
      ]}
    >
      <ScrollView
        horizontal
        nestedScrollEnabled
        showsHorizontalScrollIndicator
        persistentScrollbar
        contentContainerStyle={{ minWidth: '100%' }}
      >
        <View style={styles.diffInner}>
          {shown.map((ln, idx) => renderDiffRow(ln, idx))}
        </View>
      </ScrollView>
      {truncated && (
        <View style={[styles.moreBarRow, { borderTopColor: theme.border }]}>
          <Pressable
            style={styles.moreBarBtn}
            onPress={() => setVisibleLimit(prev => prev + DIFF_PAGE_STEP)}
          >
            <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
              {remaining <= DIFF_PAGE_STEP
                ? `展开剩余 ${remaining} 行`
                : `继续加载 ${nextBatchSize} 行（剩余 ${remaining} 行）`}
            </Text>
          </Pressable>
          {remaining <= DIFF_EXPAND_ALL_MAX_REMAINING && remaining > DIFF_PAGE_STEP && (
            <Pressable
              style={[styles.moreBarSecondaryBtn, { borderLeftColor: theme.border }]}
              onPress={() => setVisibleLimit(parsedLines.length)}
            >
              <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>
                展开全部
              </Text>
            </Pressable>
          )}
        </View>
      )}
    </View>
  );
});

function compactStepIcon(step: CleanedStep): keyof typeof Ionicons.glyphMap {
  const k = (step.rawKind || '').toLowerCase();
  if (step.role === 'error') return 'alert-circle-outline';
  if (step.role === 'diff') return 'code-slash-outline';
  if (step.role === 'user') return 'person-outline';
  if (step.role === 'assistant') return 'sparkles-outline';
  if (k.includes('cmd') || k.includes('shell') || k.includes('exec')) return 'terminal-outline';
  if (k.includes('think') || k.includes('plan')) return 'bulb-outline';
  if (k.includes('sys') || k.includes('init')) return 'ellipse-outline';
  return 'construct-outline';
}

function CompactProcessRow({
  theme,
  step,
  taskId,
}: {
  theme: ThemePalette;
  step: CleanedStep;
  taskId?: string;
}) {
  const [open, setOpen] = useState(false);
  const hasDetail = Boolean(step.raw && step.raw !== step.title);
  const bodyText = step.title || step.label;
  const useBlockMd = step.role === 'assistant' || hasBlockMarkdown(bodyText);
  const iconColor =
    step.role === 'error'
      ? theme.err
      : step.role === 'diff'
        ? theme.ok
        : step.role === 'assistant'
          ? theme.accent
          : theme.text3;

  return (
    <View style={styles.procRowWrap}>
      {/* Compact top meta header so body underneath spans 100% full width (no left/right column squeeze!) */}
      <Pressable
        disabled={!hasDetail && !step.diff}
        onPress={() => setOpen(v => !v)}
        style={styles.procMetaRow}
      >
        <View style={styles.procMetaLeft}>
          <Ionicons name={compactStepIcon(step)} size={12.5} color={iconColor} />
          <Text
            style={[
              styles.procLbl,
              { color: step.role === 'assistant' ? theme.accent : step.role === 'error' ? theme.err : theme.text3 },
            ]}
          >
            {step.label}
          </Text>
        </View>
        <View style={styles.procMetaRight}>
          {step.ts ? <Text style={[styles.procTs, { color: theme.text3 }]}>{step.ts}</Text> : null}
          {hasDetail && (
            <Ionicons
              name={open ? 'chevron-up' : 'chevron-down'}
              size={13}
              color={theme.text3}
            />
          )}
        </View>
      </Pressable>

      <View style={styles.procBody}>
        {useBlockMd ? (
          <MarkdownView theme={theme} content={bodyText} compact taskId={taskId} />
        ) : (
          <InlineMarkdownText
            theme={theme}
            content={bodyText}
            taskId={taskId}
            style={{ color: step.role === 'error' ? theme.err : theme.text2, fontSize: 12.5, lineHeight: 18.5 }}
            selectable
          />
        )}
      </View>

      {open && hasDetail && (
        <View style={[styles.rawWell, { backgroundColor: theme.sub, borderColor: theme.border }]}>
          <MarkdownView theme={theme} content={step.raw} compact taskId={taskId} />
        </View>
      )}
    </View>
  );
}

function ProcessAccordion({
  theme,
  steps,
  summary,
  ts,
  taskId,
}: {
  theme: ThemePalette;
  steps: CleanedStep[];
  summary: string;
  ts: string;
  taskId?: string;
}) {
  const [expanded, setExpanded] = useState(false);
  const [visibleCount, setVisibleCount] = useState(ACCORDION_PAGE_SIZE);

  useEffect(() => {
    setVisibleCount(ACCORDION_PAGE_SIZE);
  }, [taskId]);

  const hiddenCount = Math.max(0, steps.length - visibleCount);
  const visibleSteps = hiddenCount > 0 ? steps.slice(0, visibleCount) : steps;

  return (
    <View style={[styles.accBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
      <Pressable
        onPress={() => {
          Haptics.selectionAsync().catch(() => {});
          setExpanded(v => !v);
        }}
        style={styles.accHead}
      >
        <Ionicons
          name={expanded ? 'chevron-down' : 'chevron-forward'}
          size={13.5}
          color={theme.text3}
        />
        <Ionicons name="layers-outline" size={13} color={theme.text3} />
        <Text style={[styles.accTitle, { color: theme.text2 }]} numberOfLines={1}>
          {summary}
        </Text>
        {ts ? <Text style={[styles.procTs, { color: theme.text3 }]}>{ts}</Text> : null}
      </Pressable>

      {expanded && (
        <View style={[styles.accBody, { borderTopColor: theme.border }]}>
          {visibleSteps.map((s, idx) => (
            <CompactProcessRow key={`${s.id}_${idx}`} theme={theme} step={s} taskId={taskId} />
          ))}
          {hiddenCount > 0 && (
            <Pressable
              onPress={() => setVisibleCount(prev => prev + ACCORDION_PAGE_SIZE)}
              style={[
                styles.earlierBtn,
                { backgroundColor: theme.card, borderColor: theme.border, marginTop: 2 },
              ]}
            >
              <Ionicons name="chevron-down-outline" size={13} color={theme.accent} />
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                {`展开更多（剩余 ${hiddenCount} 步）`}
              </Text>
            </Pressable>
          )}
        </View>
      )}
    </View>
  );
}

/**
 * T3 Code / Orca-style Unified Agent Workbench Card:
 * Combines「精简对话」(default — collapses noisy init/tool runs, highlights prompts & conclusions),
 * 「全部步骤」(compact vertical timeline), and「实时终端」(Markdown-rendered terminal) in one card.
 */
export const AgentWorkbenchCard = React.memo(function AgentWorkbenchCard({
  theme,
  steps,
  screenText,
  loadingScreen,
  isRunning = false,
  lastScreenUpdatedAt,
  taskId,
  remoteScreenOffline = false,
  remoteOwnerOnline = false,
  remoteScreenError,
  onRequestTerminal,
}: {
  theme: ThemePalette;
  steps: TaskStep[];
  screenText: string;
  loadingScreen: boolean;
  isRunning?: boolean;
  lastScreenUpdatedAt?: number;
  taskId?: string;
  remoteScreenOffline?: boolean;
  remoteOwnerOnline?: boolean;
  remoteScreenError?: string;
  onRequestTerminal: () => void;
}) {
  const [tab, setTab] = useState<'clean' | 'all' | 'term'>('clean');
  const [convVisibleLimit, setConvVisibleLimit] = useState(CONV_INITIAL_LIMIT);
  const [allVisibleLimit, setAllVisibleLimit] = useState(ALL_STEPS_PAGE_SIZE);

  useEffect(() => {
    setConvVisibleLimit(CONV_INITIAL_LIMIT);
    setAllVisibleLimit(ALL_STEPS_PAGE_SIZE);
  }, [taskId]);

  const liveScreen = useTaskScreen();
  const hasLiveMatch = Boolean(
    taskId && liveScreen.taskId === taskId && liveScreen.updatedAt !== undefined,
  );
  const effectiveScreenText = hasLiveMatch ? liveScreen.text || screenText : screenText;
  const effectiveLastUpdatedAt = hasLiveMatch ? liveScreen.updatedAt : lastScreenUpdatedAt;

  const convItems = useMemo(() => buildAgentConversationGroups(steps || []), [steps]);
  const allSteps = useMemo(() => (steps || []).map((st, idx) => classifyStep(st, idx)).filter(s => s.title || s.diff || s.raw), [steps]);

  // Extract a clean live streaming snippet from screenText only when viewing 「精简对话」 while running
  const liveStreamSnippet = useMemo(() => {
    if (tab !== 'clean' || !isRunning || !effectiveScreenText) return '';
    const tailSlice =
      effectiveScreenText.length > LIVE_SNIPPET_TAIL_CHARS
        ? effectiveScreenText.slice(-LIVE_SNIPPET_TAIL_CHARS)
        : effectiveScreenText;
    const cleaned = stripAnsi(tailSlice).trim();
    if (!cleaned) return '';
    const segs = segmentTerminalOutput(cleaned);
    const tailParts: string[] = [];
    for (let i = segs.length - 1; i >= 0 && tailParts.length < 2; i--) {
      const s = segs[i];
      if (s.type === 'markdown' && s.text.trim()) {
        tailParts.unshift(s.text.trim());
      } else if (s.type === 'activity' && s.text.trim()) {
        tailParts.unshift(`> ${s.text.trim()}`);
      } else if (s.type === 'checklist' && s.items.length > 0) {
        tailParts.unshift(
          s.items
            .slice(-5)
            .map(it => `${it.state === 'done' ? '- [x]' : '- [ ]'} ${it.text}`)
            .join('\n'),
        );
      }
    }
    const merged = tailParts.join('\n\n').trim();
    if (!merged) return '';
    return merged.length > 700 ? `…${merged.slice(-700)}` : merged;
  }, [tab, isRunning, effectiveScreenText]);

  const convHiddenCount = Math.max(0, convItems.length - convVisibleLimit);
  const visibleConv: ConversationItem[] =
    convHiddenCount > 0 ? convItems.slice(-convVisibleLimit) : convItems;
  const allHiddenCount = Math.max(0, allSteps.length - allVisibleLimit);
  const visibleAllSteps = allHiddenCount > 0 ? allSteps.slice(-allVisibleLimit) : allSteps;

  const switchTab = (next: 'clean' | 'all' | 'term') => {
    Haptics.selectionAsync().catch(() => {});
    setTab(next);
    if (next === 'term') onRequestTerminal();
  };

  return (
    <View style={styles.wbWrap}>
      {/* Compact 3-mode sub-switcher (~32dp) */}
      <View style={[styles.wbSegTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
        {(
          [
            ['clean', '精简对话'],
            ['all', `全部步骤${allSteps.length ? ` (${allSteps.length})` : ''}`],
            ['term', '实时终端'],
          ] as Array<['clean' | 'all' | 'term', string]>
        ).map(([k, lbl]) => {
          const active = tab === k;
          return (
            <Pressable
              key={k}
              onPress={() => switchTab(k)}
              style={[
                styles.wbSegBtn,
                active && { backgroundColor: theme.accentSoft },
              ]}
            >
              <Text
                style={{
                  color: active ? theme.accent : theme.text3,
                  fontSize: 11.5,
                  fontWeight: active ? '700' : '600',
                }}
                numberOfLines={1}
              >
                {lbl}
              </Text>
            </Pressable>
          );
        })}
      </View>

      {remoteScreenOffline ? (
        <View
          style={[
            styles.runningHintRow,
            { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder },
          ]}
        >
          <Ionicons
            name={remoteOwnerOnline ? 'link-outline' : 'cloud-offline-outline'}
            size={15}
            color={theme.warn}
          />
          <View style={{ flex: 1, gap: 2 }}>
            <Text style={{ color: theme.warn, fontSize: 12, fontWeight: '700' }}>
              {remoteOwnerOnline
                ? '归属电脑在线 · 未建立直连隧道（展示同步快照）'
                : '归属电脑离线，展示最近同步快照'}
            </Text>
            {remoteScreenError ? (
              <Text style={{ color: theme.text2, fontSize: 11 }} numberOfLines={2}>
                {remoteScreenError}
              </Text>
            ) : null}
          </View>
        </View>
      ) : null}

      {tab === 'term' ? (
        <AgentTerminalView
          theme={theme}
          text={effectiveScreenText}
          loading={loadingScreen}
          isRunning={isRunning}
          lastUpdatedAt={effectiveLastUpdatedAt}
          remoteScreenOffline={remoteScreenOffline}
          remoteOwnerOnline={remoteOwnerOnline}
          onRefresh={onRequestTerminal}
          taskId={taskId}
        />
      ) : tab === 'clean' ? (
        convItems.length === 0 && !isRunning ? (
          <Text style={{ color: theme.text3, fontSize: 13, paddingVertical: 6 }}>暂无智能体执行记录</Text>
        ) : (
          <View style={styles.convList}>
            {convHiddenCount > 0 && (
              <Pressable
                onPress={() => setConvVisibleLimit(prev => prev + CONV_PAGE_STEP)}
                style={[styles.earlierBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
              >
                <Ionicons name="time-outline" size={13} color={theme.accent} />
                <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                  {convHiddenCount <= CONV_PAGE_STEP
                    ? `展开更早 ${convHiddenCount} 条对话与过程`
                    : `加载更早 ${Math.min(CONV_PAGE_STEP, convHiddenCount)} 条对话与过程（剩余 ${convHiddenCount} 条）`}
                </Text>
              </Pressable>
            )}

            {visibleConv.map((item, idx) => {
              const absIdx = convHiddenCount + idx;
              if (item.type === 'process_group') {
                return (
                  <ProcessAccordion
                    key={`pg_${absIdx}`}
                    theme={theme}
                    steps={item.steps}
                    summary={item.summary}
                    ts={item.ts}
                    taskId={taskId}
                  />
                );
              }
              if (item.type === 'user') {
                return (
                  <View
                    key={`u_${item.step.id}_${absIdx}`}
                    style={[
                      styles.userBubble,
                      {
                        backgroundColor: theme.accentSoft,
                        borderLeftColor: theme.accent,
                      },
                    ]}
                  >
                    <View style={styles.bubbleMeta}>
                      <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>我的指令</Text>
                      {item.step.ts ? <Text style={[styles.procTs, { color: theme.text3 }]}>{item.step.ts}</Text> : null}
                    </View>
                    <MarkdownView theme={theme} content={item.step.title} compact taskId={taskId} />
                  </View>
                );
              }
              if (item.type === 'error') {
                return (
                  <View
                    key={`e_${item.step.id}_${absIdx}`}
                    style={[styles.errBubble, { backgroundColor: theme.errSoft, borderColor: theme.errBorder }]}
                  >
                    <View style={styles.bubbleMeta}>
                      <Text style={{ color: theme.err, fontSize: 11, fontWeight: '700' }}>执行异常</Text>
                      {item.step.ts ? <Text style={[styles.procTs, { color: theme.text3 }]}>{item.step.ts}</Text> : null}
                    </View>
                    <MarkdownView theme={theme} content={item.step.raw || item.step.title} compact taskId={taskId} />
                  </View>
                );
              }
              if (item.type === 'diff') {
                return (
                  <View key={`d_${item.step.id}_${absIdx}`} style={{ gap: 6 }}>
                    <View style={styles.bubbleMeta}>
                      <Text style={{ color: theme.ok, fontSize: 11.5, fontWeight: '700' }}>
                        代码改动{item.step.title ? ` · ${item.step.title}` : ''}
                      </Text>
                      {item.step.ts ? <Text style={[styles.procTs, { color: theme.text3 }]}>{item.step.ts}</Text> : null}
                    </View>
                    <DiffCodeView theme={theme} diff={item.step.diff} maxLines={90} />
                  </View>
                );
              }
              const body =
                item.step.raw && item.step.raw.length > item.step.title.length
                  ? item.step.raw
                  : item.step.title;
              return (
                <View key={`a_${item.step.id}_${absIdx}`} style={styles.assistantBlock}>
                  <View style={styles.bubbleMeta}>
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 5 }}>
                      <Ionicons name="sparkles-outline" size={12.5} color={theme.accent} />
                      <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '700' }}>智能体回复</Text>
                    </View>
                    {item.step.ts ? <Text style={[styles.procTs, { color: theme.text3 }]}>{item.step.ts}</Text> : null}
                  </View>
                  <MarkdownView theme={theme} content={body} compact taskId={taskId} />
                </View>
              );
            })}

            {isRunning && (
              <View style={{ gap: 8 }}>
                {liveStreamSnippet ? (
                  <View style={[styles.liveStreamBox, { backgroundColor: theme.sub, borderColor: theme.accentBorder }]}>
                    <View style={styles.bubbleMeta}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 5 }}>
                        <View style={[styles.liveDot, { backgroundColor: theme.ok }]} />
                        <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>实时输出</Text>
                      </View>
                      <Pressable onPress={() => switchTab('term')} hitSlop={6}>
                        <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>查看完整终端 →</Text>
                      </Pressable>
                    </View>
                    <MarkdownView theme={theme} content={liveStreamSnippet} compact taskId={taskId} />
                  </View>
                ) : null}
                <View style={[styles.runningHintRow, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                  <GlassSpinner theme={theme} size={18} />
                  <Text style={{ flex: 1, color: theme.text1, fontSize: 12.5, fontWeight: '600' }}>
                    {liveStreamSnippet ? '智能体持续输出中…' : '智能体正在思考与执行中…'}
                  </Text>
                  <Pressable
                    onPress={() => switchTab('term')}
                    style={[styles.runningTermPill, { backgroundColor: theme.card, borderColor: theme.accentBorder }]}
                  >
                    <Ionicons name="terminal-outline" size={12} color={theme.accent} />
                    <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>实时终端</Text>
                  </Pressable>
                </View>
              </View>
            )}
          </View>
        )
      ) : allSteps.length === 0 ? (
        <Text style={{ color: theme.text3, fontSize: 13, paddingVertical: 6 }}>暂无步骤记录</Text>
      ) : (
        <View style={styles.allList}>
          {allHiddenCount > 0 && (
            <Pressable
              onPress={() => setAllVisibleLimit(prev => prev + ALL_STEPS_PAGE_SIZE)}
              style={[
                styles.earlierBtn,
                { backgroundColor: theme.sub, borderColor: theme.border, marginBottom: 6 },
              ]}
            >
              <Ionicons name="time-outline" size={13} color={theme.accent} />
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                {`加载更早 ${Math.min(ALL_STEPS_PAGE_SIZE, allHiddenCount)} 条（剩余 ${allHiddenCount} 条）`}
              </Text>
            </Pressable>
          )}
          {visibleAllSteps.map((s, idx) => (
            <View
              key={`${s.id}_${allHiddenCount + idx}`}
              style={[
                styles.allRow,
                idx > 0 && { borderTopColor: theme.border, borderTopWidth: StyleSheet.hairlineWidth },
              ]}
            >
              <CompactProcessRow theme={theme} step={s} taskId={taskId} />
              {s.diff ? <DiffCodeView theme={theme} diff={s.diff} maxLines={60} /> : null}
            </View>
          ))}
        </View>
      )}
    </View>
  );
});

type ActivitySeg = Extract<TerminalSegment, { type: 'activity' }>;

type GroupedTerminalItem =
  | { type: 'activity_group'; items: ActivitySeg[] }
  | Exclude<TerminalSegment, { type: 'activity' }>;

function groupTerminalSegments(segs: TerminalSegment[]): GroupedTerminalItem[] {
  const out: GroupedTerminalItem[] = [];
  let actBuf: ActivitySeg[] = [];
  const flushAct = () => {
    if (actBuf.length > 0) {
      out.push({ type: 'activity_group', items: actBuf });
      actBuf = [];
    }
  };
  for (const s of segs) {
    if (s.type === 'activity') {
      actBuf.push(s);
    } else {
      flushAct();
      out.push(s);
    }
  }
  flushAct();
  return out;
}

function TerminalActivityLine({
  theme,
  seg,
  taskId,
}: {
  theme: ThemePalette;
  seg: ActivitySeg;
  taskId?: string;
}) {
  const [expanded, setExpanded] = useState(false);
  const isLong = seg.text.length > 100 || seg.text.includes('\n');
  const fg =
    seg.kind === 'error'
      ? theme.err
      : seg.kind === 'thought'
        ? theme.text3
        : theme.accent;
  const icon: keyof typeof Ionicons.glyphMap =
    seg.kind === 'error'
      ? 'alert-circle-outline'
      : seg.kind === 'thought'
        ? 'sparkles-outline'
        : 'terminal-outline';

  return (
    <Pressable
      disabled={!isLong}
      onPress={() => setExpanded(v => !v)}
      style={styles.termActCompactRow}
    >
      <Ionicons name={icon} size={13} color={fg} style={{ marginTop: 2.5 }} />
      <View style={{ flex: 1 }}>
        <InlineMarkdownText
          theme={theme}
          content={seg.text}
          taskId={taskId}
          numberOfLines={!expanded && isLong ? 2 : undefined}
          style={{
            color: seg.kind === 'error' ? theme.err : seg.kind === 'thought' ? theme.text3 : theme.text2,
            fontSize: 12,
            lineHeight: 17.5,
          }}
          selectable={expanded}
        />
      </View>
      {isLong && (
        <Ionicons
          name={expanded ? 'chevron-up' : 'chevron-down'}
          size={12.5}
          color={theme.text3}
          style={{ marginTop: 2.5 }}
        />
      )}
    </Pressable>
  );
}

function TerminalActivityGroup({
  theme,
  items,
  taskId,
}: {
  theme: ThemePalette;
  items: ActivitySeg[];
  taskId?: string;
}) {
  const [expanded, setExpanded] = useState(items.length <= 3);
  const collapsible = items.length > 3;
  const isExpanded = !collapsible || expanded;
  const errCount = items.filter(x => x.kind === 'error').length;
  const shown = isExpanded
    ? items
    : items.filter((it, idx) => it.kind === 'error' || idx === items.length - 1);
  const hiddenCnt = items.length - shown.length;

  return (
    <View style={[styles.termActGroup, { backgroundColor: theme.sub, borderColor: theme.border }]}>
      {collapsible && (
        <Pressable
          onPress={() => {
            Haptics.selectionAsync().catch(() => {});
            setExpanded(v => !v);
          }}
          style={[
            styles.termActGroupHead,
            shown.length > 0 && { borderBottomColor: theme.border, borderBottomWidth: StyleSheet.hairlineWidth },
          ]}
        >
          <Ionicons name={isExpanded ? 'chevron-down' : 'chevron-forward'} size={13} color={theme.text3} />
          <Ionicons name="layers-outline" size={12.5} color={theme.text3} />
          <Text style={{ flex: 1, color: theme.text2, fontSize: 11.5, fontWeight: '600' }} numberOfLines={1}>
            {isExpanded
              ? `执行过程（共 ${items.length} 项）`
              : `已折叠 ${hiddenCnt} 项工具与思考${errCount > 0 ? ` · 含 ${errCount} 项异常` : ''}`}
          </Text>
          <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>
            {isExpanded ? '收起' : '展开'}
          </Text>
        </Pressable>
      )}

      <View style={styles.termActGroupBody}>
        {shown.map((seg, i) => (
          <View
            key={i}
            style={
              i > 0
                ? { borderTopColor: theme.border, borderTopWidth: StyleSheet.hairlineWidth, paddingTop: 6 }
                : undefined
            }
          >
            <TerminalActivityLine theme={theme} seg={seg} taskId={taskId} />
          </View>
        ))}
      </View>
    </View>
  );
}

function TerminalChecklistCard({
  theme,
  title,
  items,
}: {
  theme: ThemePalette;
  title: string;
  items: TerminalChecklistItem[];
}) {
  const doneCnt = items.filter(x => x.state === 'done').length;
  const cleanTitle = title.replace(/^\d+\s*\/\s*\d+\s+(?:steps?|tasks?|items?)\s*[·•:\-—]?\s*/i, '').trim() || '执行步骤';
  return (
    <View style={[styles.chkCard, { backgroundColor: theme.sub, borderColor: theme.accentBorder }]}>
      <View style={[styles.chkHead, { borderBottomColor: theme.border }]}>
        <Ionicons name="list-outline" size={13.5} color={theme.accent} />
        <Text style={{ flex: 1, color: theme.text1, fontSize: 12, fontWeight: '600' }} numberOfLines={2}>
          {cleanTitle}
        </Text>
        <View style={[styles.chkBadge, { backgroundColor: theme.accentSoft }]}>
          <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>
            {doneCnt}/{items.length}
          </Text>
        </View>
      </View>
      <View style={styles.chkBody}>
        {items.map((it, idx) => {
          const isDone = it.state === 'done';
          const isActive = it.state === 'active';
          return (
            <View key={idx} style={styles.chkRow}>
              <Ionicons
                name={isDone ? 'checkmark-circle' : isActive ? 'ellipse' : 'ellipse-outline'}
                size={isActive ? 11 : 14}
                color={isDone ? theme.ok : isActive ? theme.accent : theme.text3}
                style={{ marginTop: isActive ? 4 : 2 }}
              />
              <Text
                style={{
                  flex: 1,
                  color: isActive ? theme.text1 : isDone ? theme.text3 : theme.text2,
                  fontSize: 12.5,
                  lineHeight: 18,
                  fontWeight: isActive ? '600' : '400',
                  textDecorationLine: isDone ? 'line-through' : 'none',
                }}
              >
                {it.text}
              </Text>
            </View>
          );
        })}
      </View>
    </View>
  );
}

function fmtTimeClock(ms?: number): string {
  if (!ms) return '';
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

/**
 * Markdown-aware Agent Live Terminal renderer:
 * - Default「阅读视图」: renders Markdown headings, lists, checklists, tables, code blocks, diffs,
 *   compact grouped tool activity, inline images, and clickable file/HTML pills with CLI chrome stripped.
 * - Optional「纯文本」: shows classic horizontal-scroll monospace terminal output.
 */
export const AgentTerminalView = React.memo(function AgentTerminalView({
  theme,
  text,
  loading,
  isRunning = false,
  lastUpdatedAt,
  remoteScreenOffline = false,
  remoteOwnerOnline = false,
  onRefresh,
  taskId,
}: {
  theme: ThemePalette;
  text: string;
  loading: boolean;
  isRunning?: boolean;
  lastUpdatedAt?: number;
  remoteScreenOffline?: boolean;
  remoteOwnerOnline?: boolean;
  onRefresh?: () => void;
  taskId?: string;
}) {
  const [mode, setMode] = useState<'rich' | 'raw'>('rich');
  const clean = useMemo(
    () => stripAnsi(sliceTerminalTailForParse(text)).trim(),
    [text],
  );
  const groupedSegments = useMemo(
    () => (mode === 'rich' && clean ? groupTerminalSegments(segmentTerminalOutput(clean)) : []),
    [mode, clean],
  );
  const rawLines = useMemo(
    () => (mode === 'raw' && clean ? clean.split('\n').slice(-180) : []),
    [mode, clean],
  );

  if (loading && !clean) {
    return (
      <View
        style={[
          styles.termWrap,
          {
            backgroundColor: theme.termBg,
            borderColor: theme.border,
          },
        ]}
      >
        <Text style={[styles.termHint, { color: theme.text3 }]}>正在加载实时输出…</Text>
      </View>
    );
  }
  if (!clean) {
    return (
      <View
        style={[
          styles.termWrap,
          {
            backgroundColor: theme.termBg,
            borderColor: theme.border,
          },
        ]}
      >
        <View style={[styles.termBar, { borderBottomColor: theme.border }]}>
          <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '600' }}>
            {isRunning ? '等待智能体输出…' : '暂无终端输出'}
          </Text>
          {onRefresh && (
            <Pressable onPress={onRefresh} hitSlop={8}>
              <Ionicons name="refresh-outline" size={15} color={theme.accent} />
            </Pressable>
          )}
        </View>
        <Text style={[styles.termHint, { color: theme.text3 }]}>
          {isRunning ? '连接正常，有新输出时会自动推送显示' : '当前任务暂无实时终端快照'}
        </Text>
      </View>
    );
  }

  const clockStr = fmtTimeClock(lastUpdatedAt);

  return (
    <View
      style={[
        styles.termWrap,
        {
          backgroundColor: mode === 'raw' ? theme.termRawBg : theme.termBg,
          borderColor: theme.border,
        },
      ]}
    >
      <View style={[styles.termBar, { borderBottomColor: theme.border }]}>
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
          {remoteScreenOffline ? (
            <Ionicons
              name={remoteOwnerOnline ? 'link-outline' : 'cloud-offline-outline'}
              size={13}
              color={theme.warn}
            />
          ) : isRunning ? (
            <View style={[styles.liveDot, { backgroundColor: theme.ok }]} />
          ) : null}
          <Text
            style={{
              color: remoteScreenOffline ? theme.warn : isRunning ? theme.ok : theme.text3,
              fontSize: 11.5,
              fontWeight: '600',
            }}
            numberOfLines={1}
          >
            {remoteScreenOffline
              ? `最近同步快照${clockStr ? ` · ${clockStr}` : ''}`
              : isRunning
                ? `实时同步${clockStr ? ` · ${clockStr}` : ''}`
                : clockStr
                  ? `更新于 ${clockStr}`
                  : '终端记录'}
          </Text>
        </View>
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
          {onRefresh && (
            <Pressable
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onRefresh();
              }}
              style={[styles.termRefreshBtn, { backgroundColor: theme.sub }]}
              hitSlop={6}
            >
              <Ionicons name="refresh-outline" size={13} color={theme.text2} />
            </Pressable>
          )}
          <View style={[styles.termSeg, { backgroundColor: theme.sub }]}>
            <Pressable
              onPress={() => setMode('rich')}
              style={[styles.termSegBtn, mode === 'rich' && { backgroundColor: theme.accentSoft }]}
            >
              <Text style={{ color: mode === 'rich' ? theme.accent : theme.text3, fontSize: 11, fontWeight: '700' }}>
                阅读视图
              </Text>
            </Pressable>
            <Pressable
              onPress={() => setMode('raw')}
              style={[styles.termSegBtn, mode === 'raw' && { backgroundColor: theme.accentSoft }]}
            >
              <Text style={{ color: mode === 'raw' ? theme.accent : theme.text3, fontSize: 11, fontWeight: '700' }}>
                纯文本
              </Text>
            </Pressable>
          </View>
        </View>
      </View>

      {mode === 'rich' ? (
        <View style={styles.richTermBody}>
          {groupedSegments.map((seg, idx) => {
            if (seg.type === 'prompt') {
              return (
                <View key={idx} style={[styles.termPromptBox, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                  <Ionicons name="chevron-forward" size={13} color={theme.accent} style={{ marginTop: 3 }} />
                  <View style={{ flex: 1 }}>
                    <InlineMarkdownText
                      theme={theme}
                      content={seg.text}
                      taskId={taskId}
                      style={{ color: theme.text1, fontSize: 13, fontWeight: '600', lineHeight: 19 }}
                      selectable
                    />
                  </View>
                </View>
              );
            }
            if (seg.type === 'activity_group') {
              return <TerminalActivityGroup key={`${taskId || ''}_${idx}`} theme={theme} items={seg.items} taskId={taskId} />;
            }
            if (seg.type === 'checklist') {
              return <TerminalChecklistCard key={idx} theme={theme} title={seg.title} items={seg.items} />;
            }
            if (seg.type === 'diff') {
              return <DiffCodeView key={idx} theme={theme} diff={seg.text} maxLines={90} />;
            }
            return <MarkdownView key={idx} theme={theme} content={seg.text} compact taskId={taskId} />;
          })}
        </View>
      ) : (
        <ScrollView
          horizontal
          nestedScrollEnabled
          showsHorizontalScrollIndicator
          persistentScrollbar
          contentContainerStyle={{ minWidth: '100%' }}
        >
          <View style={styles.termInner}>
            {rawLines.map((ln, idx) => {
              const isErr = /\b(error|failed|panic|exception|fatal)\b/i.test(ln);
              const isOk = /(^|\s)(PASS|✓|✔|SUCCESS|OK)\b/.test(ln);
              const isPrompt = /^[•●▸>$#❯]\s/.test(ln.trim());
              return (
                <Text
                  key={idx}
                  style={[
                    styles.termLine,
                    {
                      color: isErr
                        ? theme.err
                        : isOk
                          ? theme.ok
                          : isPrompt
                            ? theme.accent
                            : theme.termText,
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
      )}
    </View>
  );
});

const styles = StyleSheet.create({
  wbWrap: { gap: 10 },
  wbSegTrack: {
    flexDirection: 'row',
    alignItems: 'center',
    height: 32,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 2,
    gap: 2,
  },
  wbSegBtn: {
    flex: 1,
    height: 27,
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 6,
    borderRadius: RADIUS.sm,
  },
  convList: { gap: 9 },
  earlierBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
    paddingVertical: 8,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  liveStreamBox: {
    paddingHorizontal: 11,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 6,
  },
  runningHintRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 11,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  runningTermPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 4.5,
    borderRadius: RADIUS.pill,
  },
  accBox: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  accHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 8.5,
  },
  accTitle: { flex: 1, fontSize: 12.5, fontWeight: '500' },
  accBody: {
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 6,
    paddingVertical: 7,
    gap: 8,
  },
  procRowWrap: { gap: 4 },
  procMetaRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  procMetaLeft: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
  },
  procMetaRight: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
  },
  procBody: {
    width: '100%',
  },
  procLbl: { fontSize: 11.5, fontWeight: '600' },
  procTs: { fontSize: 10.5, fontVariant: ['tabular-nums'] },
  userBubble: {
    borderLeftWidth: 2.5,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 9,
    gap: 5,
  },
  errBubble: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 9,
    gap: 5,
  },
  assistantBlock: {
    gap: 5,
    paddingVertical: 2,
  },
  bubbleMeta: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  allList: { gap: 2 },
  allRow: { paddingVertical: 6, gap: 6 },
  rawWell: {
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 7,
    paddingVertical: 7,
  },
  diffWrap: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  diffInner: { paddingVertical: 6, minWidth: '100%' },
  diffFileStrip: {
    paddingHorizontal: 10,
    paddingVertical: 4.5,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  diffFileLine: {
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 17,
    fontWeight: '700',
  },
  diffHunkStrip: {
    paddingHorizontal: 10,
    paddingVertical: 3.5,
    marginTop: 2,
  },
  diffHunkLine: {
    fontFamily: MONO,
    fontSize: 11,
    lineHeight: 16.5,
    fontWeight: '600',
  },
  diffCodeRow: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    minHeight: 19,
  },
  diffGutter: {
    minWidth: 38,
    paddingHorizontal: 6,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'flex-end',
    gap: 2,
    borderRightWidth: StyleSheet.hairlineWidth,
    alignSelf: 'stretch',
  },
  diffGutterInteractive: {
    minWidth: 42,
  },
  diffGutterPlus: {
    fontFamily: MONO,
    fontSize: 9.5,
    fontWeight: '700',
    opacity: 0.62,
  },
  diffGutterTxt: {
    fontFamily: MONO,
    fontSize: 10.5,
    lineHeight: 19,
    textAlign: 'right',
    fontVariant: ['tabular-nums'],
    opacity: 0.72,
  },
  diffSign: {
    width: 15,
    textAlign: 'center',
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 19,
    fontWeight: '700',
  },
  diffLine: {
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 19,
    paddingRight: 12,
    paddingLeft: 2,
  },
  diffFindingsWrap: {
    paddingLeft: 44,
    paddingRight: 10,
    paddingVertical: 5,
    gap: 6,
  },
  diffFindingCard: {
    maxWidth: 300,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    borderLeftWidth: 3,
    paddingHorizontal: 9,
    paddingVertical: 7,
    gap: 4,
  },
  diffFindingHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  diffFindingPill: {
    paddingHorizontal: 6,
    paddingVertical: 1.5,
    borderRadius: RADIUS.pill,
  },
  diffFindingPillTxt: {
    fontSize: 10,
    fontWeight: '700',
  },
  diffFindingTitle: {
    flex: 1,
    fontSize: 12,
    fontWeight: '600',
    lineHeight: 16.5,
  },
  diffFindingSnippet: {
    fontSize: 11.5,
    lineHeight: 16,
  },
  moreBar: {
    alignItems: 'center',
    paddingVertical: 9,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  moreBarRow: {
    flexDirection: 'row',
    alignItems: 'center',
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  moreBarBtn: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 9,
    paddingHorizontal: 10,
  },
  moreBarSecondaryBtn: {
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 9,
    paddingHorizontal: 14,
    borderLeftWidth: StyleSheet.hairlineWidth,
  },
  termWrap: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  termBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 11,
    paddingVertical: 7,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  termSeg: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    padding: 2,
    gap: 2,
  },
  termSegBtn: {
    paddingHorizontal: 9,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  richTermBody: {
    paddingHorizontal: 8,
    paddingVertical: 10,
    gap: 9,
  },
  termPromptBox: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 8,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  termActGroup: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  termActGroupHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 7,
  },
  termActGroupBody: {
    paddingHorizontal: 9,
    paddingVertical: 7,
    gap: 6,
  },
  termActCompactRow: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 6,
  },
  chkCard: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  chkHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 10,
    paddingVertical: 8,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  chkBadge: {
    paddingHorizontal: 7,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
  },
  chkBody: {
    paddingHorizontal: 10,
    paddingVertical: 8,
    gap: 6,
  },
  chkRow: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 7,
  },
  liveDot: {
    width: 6.5,
    height: 6.5,
    borderRadius: 3.5,
  },
  termRefreshBtn: {
    width: 24,
    height: 24,
    borderRadius: 12,
    alignItems: 'center',
    justifyContent: 'center',
  },
  termInner: { padding: 12, minWidth: '100%' },
  termHint: { padding: 14, fontSize: 12.5 },
  termLine: {
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 18.5,
  },
});
